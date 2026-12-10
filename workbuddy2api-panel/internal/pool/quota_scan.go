// quota_scan.go 主动配额扫描在池侧的接缝。
//
// 只做两件事：
//  1. QuotaScanTargets 给出「值得扫的（账号 × 模型）」集合；
//  2. QuotaScanBlocked 给出「此刻不该扫」的判据（与选号/窗口探针同一套闸门）。
//
// 刻意不把选号逻辑塞进来：扫描是旁路，它不该影响池的健康判定、权重、熔断。
package pool

import (
	"sort"
	"time"
)

// QuotaScanTarget 一条待扫的配额线。
type QuotaScanTarget struct {
	UID   string
	Model string
	Realm string
}

// QuotaScanTargets 返回待扫的 (账号, 模型) 集合。
//
// 两个来源：
//   - models 非空 → 用它（配置白名单，运维显式指定要盯的模型）；
//   - models 空     → 用每个账号近期的实测成本台账（entry.modelCosts），
//     只取 maxCostPerAcct 个最近观测到的模型。
//
// 为什么默认用「近期观测到的模型」而不是模型目录全量：额度线是账号×模型的笛
// 卡尔积，全量在两个维度上都会爆炸（100 号 × 20 模型 = 2000 条线）。近期观测
// 到的模型才是真正在用的那些，漏掉的模型在下次真实请求撞 429 时也会被登记。
func (p *Pool) QuotaScanTargets(models []string, maxCostPerAcct int, now time.Time) []QuotaScanTarget {
	if p == nil {
		return nil
	}
	if maxCostPerAcct <= 0 {
		maxCostPerAcct = 8
	}
	p.mu.RLock()
	defer p.mu.RUnlock()

	out := make([]QuotaScanTarget, 0, len(p.byUID)*2)
	for uid, e := range p.byUID {
		if e.disabled || e.paused {
			continue // 停用/暂停的号不主动打上游
		}
		realm := e.a.Realm()
		if len(models) > 0 {
			for _, m := range models {
				if m == "" {
					continue
				}
				out = append(out, QuotaScanTarget{UID: uid, Model: m, Realm: realm})
			}
			continue
		}
		for _, m := range e.recentModelsLocked(maxCostPerAcct, now) {
			out = append(out, QuotaScanTarget{UID: uid, Model: m, Realm: realm})
		}
	}
	// 稳定顺序：调用方（Recorder.Seed）不做排序，测试和日志都需要确定性。
	sort.Slice(out, func(i, j int) bool {
		if out[i].UID != out[j].UID {
			return out[i].UID < out[j].UID
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// recentModelsLocked 该账号近期观测到成本的模型（按最近观测时刻倒序取前 n 个）。
// 调用方必须已持有 p.mu（读锁即可）。
func (e *entry) recentModelsLocked(n int, now time.Time) []string {
	if len(e.modelCost) == 0 {
		return nil
	}
	type pair struct {
		model string
		seen  time.Time
	}
	items := make([]pair, 0, len(e.modelCost))
	for m, c := range e.modelCost {
		// 过期台账不作为扫描目标：太久没用过的模型扫它只是白花一次请求。
		if now.Sub(c.LastSeen) > modelCostTTL {
			continue
		}
		items = append(items, pair{m, c.LastSeen})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].seen.Equal(items[j].seen) {
			return items[i].seen.After(items[j].seen)
		}
		return items[i].model < items[j].model
	})
	if len(items) > n {
		items = items[:n]
	}
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.model
	}
	return out
}

// QuotaScanBlocked 该线此刻不该被主动扫描的原因；空串 = 可以扫。
//
// 与 WindowProbeBlocked 的区别：这里**还要**看冷却与已登记窗口。
// 窗口探针问的是「到点了，能开窗了吗」，那时冷却正该过期；而主动扫描是
// 「不知道满没满，去打一枪」，撞在冷却里既浪费请求又会干扰冷却的语义。
func (p *Pool) QuotaScanBlocked(uid, model string, now time.Time) string {
	if p == nil {
		return "池未初始化"
	}
	if why := p.WindowProbeBlocked(uid, model); why != "" {
		return why
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	e, ok := p.byUID[uid]
	if !ok {
		return "账号已不在池中"
	}
	// 账号级冷却中：整号都不该被打。
	// 判据用「until 在未来」而不是 coolKind != 零值——coolKind 的零值就是 CoolHard，
	// 拿它判「没冷却」会把所有健康号误判成冷却中。
	if e.until.After(now) {
		return "账号冷却中"
	}
	// 该模型的冷却中（通常是刚撞过 6004）：知道它满了，等窗口探针。
	if mc, ok := e.modelCooldowns[model]; ok && mc.Until.After(now) {
		return "模型冷却中"
	}
	// 已经登记了窗口：这条线已知要等重置，扫描没有信息增量。
	if w, ok := p.windows[windowKey(uid, model)]; ok && w.ResetAt.After(now) {
		return "已有窗口待探针"
	}
	return ""
}
