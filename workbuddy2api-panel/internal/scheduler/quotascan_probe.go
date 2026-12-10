// quotascan_probe.go 主动配额扫描的执行侧（登记与节流在 internal/quotascan）。
//
// 与 windowprobe.go 的关系：两者都用「一次最小对话请求」当探针，但问的问题不同。
// 窗口探针问「到点了，这条线开新窗了吗」，扫描问「这条线现在满没满」。
//
// 复用：windowProbeBody 构造请求体、fireWindowProbe 发请求并解析（它已经处理了
// 上游把限流塞进 200 SSE 帧的情况，抄一遍只会多一份要维护的解析）。
//
// 刻意不做的事：不碰 NoteError / NoteSuccess / 熔断 / 权重。扫描是旁路观测，
// 它的一次失败不代表账号坏。唯一写回的池状态是「额度满 → 模型级冷却 + 登记窗口」，
// 那和真实请求撞 429 时的处置完全一致。
package scheduler

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/quotascan"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

const (
	// quotaScanGap 同一轮内两条线之间的间隔。串行 + 间隔：扫描是后台行为，不该
	// 和真实请求抢上游，也不该在日志里连成一片。
	quotaScanGap = 1 * time.Second
	// quotaScanBatchPause 扫过一批之后的冷却。比 idle 短（说明还有活要干），
	// 但绝不是 0：同一轮里可能还有别的到期线，立刻回去等于把上游打穿。
	quotaScanBatchPause = 30 * time.Second
	// quotaScanIdle 没有到期线时的巡检间隔。到期时刻精确到秒没意义（周期以小时
	// 计），用固定间隔轮询足够，也免得为它维护一套「最近到期」索引。
	quotaScanIdle = 5 * time.Minute
	// quotaScanBase 撞到额度满但上游没给重置时刻时，模型冷却取多长。
	quotaScanBase = 10 * time.Minute
)

// StartQuotaScan 启动主动扫描循环（独立 goroutine，ctx 取消即停）。
//
// interval<=0 表示关闭（配置里 quota_scan_enabled=false 时 main 传 0）：
// 此时循环仍然起，但每轮什么都不做——保持"热改配置无需重启"的能力。
func (s *Scheduler) StartQuotaScan(ctx context.Context) {
	if s.cfg.Pool == nil || s.cfg.Upstream == nil || s.cfg.QuotaScan == nil {
		return
	}
	go func() {
		for {
			n := s.RunQuotaScanOnce(ctx)
			// 不论这轮扫了多少条，都要等一会儿再进下一轮。
			//
			// 曾经的写法是「扫过就 continue」——那会变成死循环：一批线扫完
			// next_due 只推到一个周期之后，但同一轮里若还有别的到期线，立刻
			// 回去又能取到新的，于是一秒钟几百次打上游。扫描是后台旁路，
			// 宁可慢一轮，也不能把上游打穿。
			wait := quotaScanIdle
			if n > 0 {
				wait = quotaScanBatchPause
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

// RunQuotaScanOnce 处理一轮到期的扫描目标，返回实际发出的探针数。
//
// 面板「立即扫描」与测试用；正常路径由 StartQuotaScan 驱动。
func (s *Scheduler) RunQuotaScanOnce(ctx context.Context) int {
	rec := s.cfg.QuotaScan
	if rec == nil || s.cfg.Pool == nil || s.cfg.Upstream == nil {
		return 0
	}
	interval := time.Duration(s.quotaScanInterval.Load())
	if interval <= 0 {
		return 0 // 功能关闭
	}

	now := time.Now()
	// 先把当前应扫的目标灌进状态机（新账号、新用过的模型会进来）。
	// Seed 幂等：已存在的行走 next_due 不变，重启/改配置不重置进度。
	targets := s.cfg.Pool.QuotaScanTargets(s.cfg.QuotaScanModels, s.cfg.QuotaScanMaxPerAcct, now)
	seed := make([]quotascan.Row, 0, len(targets))
	for _, t := range targets {
		seed = append(seed, quotascan.Row{UID: t.UID, Model: t.Model, Realm: t.Realm})
	}
	rec.Seed(seed)

	due := rec.Due(func(uid, model string) bool {
		return s.cfg.Pool.QuotaScanBlocked(uid, model, now) != ""
	})
	if len(due) == 0 {
		return 0
	}

	sent := 0
	for i, row := range due {
		if ctx.Err() != nil {
			return sent
		}
		if i > 0 {
			select {
			case <-ctx.Done():
				return sent
			case <-time.After(quotaScanGap):
			}
		}
		if s.probeQuotaLine(ctx, row) {
			sent++
		}
	}
	return sent
}

// probeQuotaLine 扫一条线并把结论写回状态机与池。返回是否真的发出了上游请求。
func (s *Scheduler) probeQuotaLine(ctx context.Context, row quotascan.Row) bool {
	rec := s.cfg.QuotaScan
	p := s.cfg.Pool

	// 发请求前用窗口探针那套闸门再确认一次：Seed 与 Due 之间可能过了几分钟，
	// 账号可能刚被停用/刚进冷却。
	if why := p.QuotaScanBlocked(row.UID, row.Model, time.Now()); why != "" {
		rec.Record(row.UID, row.Model, quotascan.ResultTransient, "blocked:"+why, time.Time{})
		return false
	}

	// 复用窗口探针的发送逻辑（含 200 SSE 里的限流帧解析）。
	opened, limited, resetAt, detail := s.fireWindowProbe(ctx, pool.ModelWindow{
		UID: row.UID, Model: row.Model,
	})
	if ctx.Err() != nil {
		// 停机打断：不代表任何上游结论，什么都不写，留给下次。
		return true
	}

	switch {
	case opened:
		// 通了：这条线还活着。**不清冷却**——扫描成功只证明现在能打，
		// 不证明之前记下的那轮限额已经过去（可能刚被并发请求撞上新一轮）。
		rec.Record(row.UID, row.Model, quotascan.ResultOK, "", time.Time{})
		return true
	case limited && !resetAt.IsZero():
		// 撞到额度满且上游给了重置时刻：照真实 429 的处置办——记模型级冷却 +
		// 登记窗口，让窗口探针到点去开新窗。
		p.CooldownSoftForModel(row.UID, quotaScanBase, resetAt, row.Model, detail)
		p.ScheduleModelWindow(row.UID, row.Model, resetAt, true, time.Now())
		rec.Record(row.UID, row.Model, quotascan.ResultQuota, detail, resetAt)
		log.Printf("INFO: [quotascan] %s 的 %s 额度已满，重置 %s（已登记窗口）",
			shortUID(row.UID), row.Model, resetAt.Format("2006-01-02 15:04:05"))
		return true
	case limited:
		// 限流但没给时刻：不知道等多久，按额度满处理但只短暂冷却。
		p.CooldownSoftForModel(row.UID, quotaScanBase, time.Time{}, row.Model, detail)
		rec.Record(row.UID, row.Model, quotascan.ResultQuota, detail, time.Time{})
		log.Printf("INFO: [quotascan] %s 的 %s 仍在限流（无重置时刻）",
			shortUID(row.UID), row.Model)
		return true
	default:
		// 网络/解析/5xx/401：**绝不写冷却**。这类失败只说明这次没问出来。
		// detail 形如 "HTTP 401: ..."（见 fireWindowProbe）。带空格匹配而不是裸
		// "401"，否则 body 里的 "14012" 之类会被误判成鉴权失败。
		kind := quotascan.ResultTransient
		if strings.Contains(detail, "HTTP 401") || strings.Contains(detail, "HTTP 403") {
			kind = quotascan.ResultDenied
		}
		rec.Record(row.UID, row.Model, kind, detail, time.Time{})
		return true
	}
}


// SetQuotaScanInterval 热改扫描周期（0 = 关闭）。仿 SetBalanceInterval。
func (s *Scheduler) SetQuotaScanInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.quotaScanInterval.Store(int64(d))
	if s.cfg.QuotaScan != nil {
		s.cfg.QuotaScan.SetParams(d, s.cfg.QuotaScanBatch, s.cfg.QuotaScanMaxFails)
	}
}

// SetQuotaScanParams 热改周期 + 每轮条数 + 连续失败阈值（面板配置页保存时用）。
//
// 与 SetQuotaScanInterval 分开的原因：那个只动周期、批量与阈值沿用 scheduler.Config
// 里的装配期副本，面板改 quota_scan_batch 会「保存成功但不生效」。这里把三个参数一起
// 写进 scheduler.Config，下一次 SetQuotaScanInterval 也不会把它们冲回旧值。
func (s *Scheduler) SetQuotaScanParams(d time.Duration, batch, maxFails int) {
	if d < 0 {
		d = 0
	}
	if batch > 0 {
		s.cfg.QuotaScanBatch = batch
	}
	if maxFails > 0 {
		s.cfg.QuotaScanMaxFails = maxFails
	}
	s.quotaScanInterval.Store(int64(d))
	if s.cfg.QuotaScan != nil {
		s.cfg.QuotaScan.SetParams(d, s.cfg.QuotaScanBatch, s.cfg.QuotaScanMaxFails)
	}
}

// QuotaScanEnabled 报告扫描是否开着（面板展示用）。
func (s *Scheduler) QuotaScanEnabled() bool {
	return time.Duration(s.quotaScanInterval.Load()) > 0
}

// 编译期断言：upstream 包在这个文件里只被间接用到（fireWindowProbe 内部），
// 这里显式引用一次，避免以后误删 import 后 fireWindowProbe 的签名变化不被发现。
var _ = upstream.AgentTypeAuxiliary
