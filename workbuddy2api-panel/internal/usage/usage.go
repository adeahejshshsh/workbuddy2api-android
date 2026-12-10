// Package usage 记录并聚合逐请求 token 用量，供面板「用量」视图展示。
//
// 与 internal/pool 的 TokenUsage 的区别：
//   - pool 的 TokenUsage 是**每账号一个累计计数器**，只保留总量与「最近一次」，
//     没有时间维度，也无法按模型/时间下钻；
//   - 本包按 (时间片, realm, uid, model, rate) 分桶累计，因此可以出「今天各模型各用了多少」
//     「这一小时 prompt 涨得多快」这类问题，且能长期保留。
//
// 保留策略（分片粒度自动降级，总量因此有界）：
//   - 近 hourlyKeep 小时内：小时桶（细粒度，看尖峰）
//   - 更早：折叠为日桶，**永久保留**（看长期趋势）
//
// 落盘：data/usage.json，原子替换 + 防抖刷新（默认 30s），重启不丢。
// 桶数上界 ≈ 账号数 × 模型数 × (hourlyKeep + 已过天数)，实测单桶约 90 字节。
package usage

import (
	"encoding/json"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// hourlyKeep 小时桶的保留时长；超出后折叠为日桶。
//
// 7 天而非 90 天（审查 U3）：此前小时桶留 90 天 = 2160 个小时/维度，而 maxBuckets
// 固定 400k —— 只够约 185 个 (realm,uid,model,rate) 组合，20 账号 × 30 模型就已经
// 1.3M。也就是说**正常规模下最旧小时桶一直在被静默丢弃**（只打一行 WARN，面板无提示），
// 「长期保留」的承诺从第一天起就不成立。
//
// 现在分层：小时桶保 7 天（看尖峰够用），日桶保 90 天（长期趋势由它承担）。
// 桶数从「维度 × 2160」降到「维度 × (168+90)」，400k 够约 1550 个组合。
const hourlyKeep = 7 * 24 * time.Hour

// dailyKeep 日桶保留时长（长期趋势）。超期日桶由 Rollup 删除。
const dailyKeep = 90 * 24 * time.Hour

// flushInterval 防抖落盘间隔。
const flushInterval = 30 * time.Second

// maxBuckets 桶数硬上限。超过时立即触发一次折叠，避免异常流量把内存/文件撑爆。
// 变量而非常量：测试要把它压到个位数来验证「超限淘汰」这条分支（bug #9）。
var maxBuckets = 400_000

// hourLayout / dayLayout 分片键的时间格式（本地时区，与用户直觉一致）。
const (
	hourLayout = "2006-01-02T15"
	dayLayout  = "2006-01-02"
)

// fileVersion 是 usage.json 的当前格式版本。版本 2 增加积分观测字段，版本 3
// 增加模型生效倍率分区，版本 4 增加前缀缓存命中/未命中累计；
// 旧版本缺失字段按零值加载，旧数据不会丢弃。
const fileVersion = 4

// bucket 一个 (时间片, realm, uid, model, rate) 的累计量。
// JSON 字段名刻意取短，因为桶数量会随时间增长。
type bucket struct {
	Scope string  `json:"s"`            // "h:2006-01-02T15" 或 "d:2006-01-02"
	Realm string  `json:"r"`            // cn / global
	UID   string  `json:"u"`            // 账号 uid
	Model string  `json:"m"`            // 上游裸模型名
	Rate  string  `json:"x,omitempty"`  // 请求时生效积分倍率（规范化数值；旧桶为空）
	Req   int64   `json:"q"`            // 请求数（含失败）
	Err   int64   `json:"e"`            // 失败数
	PT    int64   `json:"p"`            // prompt tokens
	CT    int64   `json:"c"`            // completion tokens
	TT    int64   `json:"t"`            // total tokens（上游给什么用什么的合计）
	LatMs int64   `json:"l"`            // 延迟累计（ms）
	LatN  int64   `json:"ln"`           // 延迟样本数
	TPS   float64 `json:"v"`            // 吐字速率累计
	TPSN  int64   `json:"vn"`           // 速率样本数
	CR    float64 `json:"cr,omitempty"` // usage.credit 累计（仅明确存在的观测）
	CRN   int64   `json:"cn,omitempty"` // usage.credit 样本数（区分缺字段与真实 0）
	CRT   int64   `json:"ct,omitempty"` // 同时具备 credit 与 token 的 Token 合计
	CH    int64   `json:"ch,omitempty"` // 前缀缓存命中 token 累计（上游回该维度才累计）
	CM    int64   `json:"cm,omitempty"` // 前缀缓存未命中 token 累计
}

// file 落盘结构。
type file struct {
	Version int      `json:"version"`
	Saved   string   `json:"saved"`
	Buckets []bucket `json:"buckets"`
}

// Recorder 并发安全的用量记录器。
type Recorder struct {
	mu      sync.Mutex
	path    string
	buckets map[string]*bucket // key: scope|realm|uid|model|rate
	dirty   bool
	started time.Time
	// lastRollup 上次折叠时刻（只由 Start 的 tick 协程读写，无需加锁）：
	// 折叠按「每小时最多一次」触发，避免小时桶无限增长把 flush 的 O(n) 放大。
	lastRollup time.Time

	// 落盘失败观测：次数 + 最近一次错误（进 Snapshot，面板/脚本能看出「用量文件
	// 已经 N 轮没写成功」）。失败时 dirty 会置回 true 等下轮重试，这条只是把
	// 「一直在重试但一直失败」这件事显形——否则它只活在日志里。
	lastErr       string
	failedFlushes int
	// droppedNewBuckets 因桶数上限被拒的新键计数（审查 U6）：细分级被丢弃这件事要
	// 显形，否则面板上只是"某个模型突然没了统计"，无从判断是被限流还是真没流量。
	droppedNewBuckets int64

	stopOnce sync.Once
	// aliasMerge 统计层模型别名归并（默认关，见 SetAliasMerge）：聚合时把
	// models.aliases 里的客户端名并到它指向的真实模型。只影响报表口径，
	// 不改桶的存储键 —— 开关随时关掉，历史数据立即按原样呈现。
	aliasMerge  func(realm, model string) string
	startedFlag atomic.Bool // Start 是否跑过（Stop 据此判断要不要等 done，bug B8）
	stop        chan struct{}
	done        chan struct{}
}

// New 创建记录器。path 为空时禁用落盘（纯内存，测试用）。
func New(path string) *Recorder {
	r := &Recorder{
		path:    path,
		buckets: make(map[string]*bucket),
		started: time.Now(),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	if path != "" {
		if err := r.load(); err != nil {
			log.Printf("[usage] 读取 %s 失败（从零开始）: %v", path, err)
		}
	}
	return r
}

// Start 启动后台防抖落盘与折叠。Stop 前一直运行。
func (r *Recorder) Start() {
	// 幂等 + 标记已启动（bug B8）：Stop 需要据此判断"有没有 goroutine 可等"。
	if r.startedFlag.Swap(true) {
		return
	}
	go func() {
		defer close(r.done)
		t := time.NewTicker(flushInterval)
		defer t.Stop()
		for {
			select {
			case <-r.stop:
				r.flush(true)
				return
			case <-t.C:
				now := time.Now()
				r.mu.Lock()
				n := len(r.buckets)
				r.mu.Unlock()
				// 折叠触发条件（review P1-7）：此前只有「桶数 > 400k」这一条，正常
				// 部署永远达不到 —— 小时桶只增不减，flush 每 30s 把整个 map 序列化
				// 重写一次，是持续的 O(n) 写放大。这里补一条按时间的：每小时最多
				// 折叠一次（单次成本有界），保证 90 天前的小时桶真的会被折叠掉。
				if n > maxBuckets || now.Sub(r.lastRollup) >= time.Hour {
					r.lastRollup = now
					r.Rollup(now)
				}
				r.flush(false)
			}
		}
	}()
}

// Stop 停止后台循环并做最后一次落盘。
func (r *Recorder) Stop() {
	// 从未 Start 过就没有 goroutine 会 close(done)，直接返回（bug B8）：
	// 否则任何「只 New 不 Start」的调用方（工具/单测/新装配路径）在 Stop 时永久挂住，
	// defer rec.Stop() 在早期 return 路径上同样会挂。
	if !r.startedFlag.Load() {
		return
	}
	r.stopOnce.Do(func() { close(r.stop) })
	<-r.done
}

// Delta 一次请求尝试的用量增量（与 pool.TokenUsageDelta 同形，避免包间依赖）。
type Delta struct {
	PromptTokens     int64
	HasPromptTokens  bool
	CompletionTokens int64
	HasCompletion    bool
	TotalTokens      int64
	HasTotal         bool
	Credit           float64
	HasCredit        bool
	ModelRate        string
	// CacheHitTokens / CacheMissTokens 前缀缓存命中/未命中观测（issue #92）。
	HasCacheTokens  bool
	CacheHitTokens  int64
	CacheMissTokens int64
	LatencyMs       int64
	HasLatency      bool
	TokensPerSecond float64
	HasTPS          bool
}

// Add 记录一次请求尝试。
//
// ok=false 表示该次尝试失败（传输错误 / 上游 >=400 / 解析失败）。失败尝试通常
// 没有 usage，但**仍要计入请求数与失败数**——重试放大正是靠这一列才看得出来。
func (r *Recorder) Add(now time.Time, realm, uid, model string, d Delta, ok bool) {
	if r == nil {
		return
	}
	if realm == "" {
		realm = "cn"
	}
	if model == "" {
		model = "(unknown)"
	}
	// 写侧必须归一到本地时区（审查 U5）：读/折叠侧用 `time.ParseInLocation(..., time.Local)`
	// 解释桶串，若调用方传的是 `time.Now().UTC()`，桶字符串就是 UTC 小时却被当本地小时
	// 解析 —— 折叠到错误的日、窗口筛选整体偏移（差几小时就少算/多算几小时）。
	now = now.In(time.Local)
	scope := "h:" + now.Format(hourLayout)
	// 键用**长度前缀**编码，不用裸分隔符（审查 A8）：model 是客户端可控字符串
	// （网关对未登记模型名是透传的），带 `|` 的名字能拼出与另一账号/另一模型相同的桶键，
	// 用量与积分就记到别人头上。长度前缀让每段的边界无歧义。
	key := bucketKey(scope, realm, uid, model, d.ModelRate)

	r.mu.Lock()
	defer r.mu.Unlock()

	b := r.buckets[key]
	if b == nil {
		// 新键要有闸（审查 U6）：maxBuckets 此前只在 Rollup（30s ticker）里检查，
		// 那 30 秒窗口内可以被灌进任意多新键（model 是客户端可控字符串，基数无上限），
		// 单次爆发就能把内存推到 GB 级。这里满了就直接拒新键 —— 已有键照常累加，
		// 丢的是「还没被观测过的新组合」的细分，聚合总数不受影响。
		if len(r.buckets) >= maxBuckets {
			r.droppedNewBuckets++
			return // defer 负责解锁
		}
		b = &bucket{Scope: scope, Realm: realm, UID: uid, Model: model, Rate: d.ModelRate}
		r.buckets[key] = b
	}
	b.Req++
	if !ok {
		b.Err++
	}
	if d.HasPromptTokens {
		b.PT += d.PromptTokens
	}
	if d.HasCompletion {
		b.CT += d.CompletionTokens
	}
	// total=0 但 pt/ct 非 0 时按 pt+ct 兜底（审查 U7）：上游偶尔给 `total_tokens: 0`，
	// 此前 `HasTotal` 为真就直接加 0，总量列系统性少算，面板「总量」与 pt+ct 对不上。
	if d.HasTotal && d.TotalTokens > 0 {
		b.TT += d.TotalTokens
	} else if d.HasPromptTokens || d.HasCompletion {
		// 上游没给 total：用 pt+ct 兜底，保证总量口径连续。
		b.TT += d.PromptTokens + d.CompletionTokens
	}
	if d.HasCredit {
		b.CR += d.Credit
		b.CRN++
		// 比例只使用同一次请求同时具备 credit 与 token 的样本，避免把
		// 仅 token 的旧记录或仅 credit 的观测混进分母。
		if d.HasTotal {
			b.CRT += d.TotalTokens
		} else if d.HasPromptTokens || d.HasCompletion {
			b.CRT += d.PromptTokens + d.CompletionTokens
		}
	}
	if d.HasCacheTokens {
		b.CH += d.CacheHitTokens
		b.CM += d.CacheMissTokens
	}
	if d.HasLatency {
		b.LatMs += d.LatencyMs
		b.LatN++
	}
	if d.HasTPS {
		b.TPS += d.TokensPerSecond
		b.TPSN++
	}
	r.dirty = true
}

// Rollup 把超出 hourlyKeep 的小时桶折叠为日桶（按本地日历日）。
// 幂等：同一小时反复折叠不会重复计数（先累加再删源桶）。
func (r *Recorder) Rollup(now time.Time) {
	if r == nil {
		return
	}
	cutoff := now.Add(-hourlyKeep)

	r.mu.Lock()
	defer r.mu.Unlock()

	// scope 单独带一份（审查 U3）：此前从 m.to 用 `strings.SplitN(m.to, "|", 2)[0]`
	// 反解 scope，而 m.to 已改成 keyPart 长度前缀编码 —— 反解出来的 Scope 会带上
	// `10:` 之类的前缀，不再以 "d:" 开头，聚合与窗口筛选全部认不出这个桶。
	// 键里塞语义再反解本来就不该做。
	type move struct{ from, to, scope string }
	var moves []move
	for k, b := range r.buckets {
		if !strings.HasPrefix(b.Scope, "h:") {
			continue
		}
		ts, err := time.ParseInLocation(hourLayout, strings.TrimPrefix(b.Scope, "h:"), time.Local)
		if err != nil || !ts.Before(cutoff) {
			continue
		}
		day := "d:" + ts.Format(dayLayout)
		// 键编码必须与 Add 一致（审查 A8 的长度前缀）：此前日桶用裸 "|" 拼接，
		// 与小时桶的 keyPart 编码不同 —— 两套键空间在同一个 map 里并存，带 "|" 的
		// 模型名仍然能造出撞键。
		moves = append(moves, move{
			from:  k,
			to:    bucketKey(day, b.Realm, b.UID, b.Model, b.Rate),
			scope: day,
		})
	}
	// 日桶超期清理（审查 U3）：分层保留的长期那一半也必须过期，否则「小时桶缩短」
	// 只是把无界增长从小时挪到天。
	dayCutoff := now.Add(-dailyKeep)
	for k, b := range r.buckets {
		if !strings.HasPrefix(b.Scope, "d:") {
			continue
		}
		if ts, err := time.ParseInLocation(dayLayout, strings.TrimPrefix(b.Scope, "d:"), time.Local); err == nil && ts.Before(dayCutoff) {
			delete(r.buckets, k)
			r.dirty = true
		}
	}
	for _, m := range moves {
		src := r.buckets[m.from]
		if src == nil {
			continue
		}
		dst := r.buckets[m.to]
		if dst == nil {
			cp := *src
			cp.Scope = m.scope
			dst = &cp
			r.buckets[m.to] = dst
		} else {
			dst.Req += src.Req
			dst.Err += src.Err
			dst.PT += src.PT
			dst.CT += src.CT
			dst.TT += src.TT
			dst.LatMs += src.LatMs
			dst.LatN += src.LatN
			dst.TPS += src.TPS
			dst.TPSN += src.TPSN
			dst.CR += src.CR
			dst.CRN += src.CRN
			dst.CRT += src.CRT
			dst.CH += src.CH
			dst.CM += src.CM
		}
		delete(r.buckets, m.from)
	}
	if len(moves) > 0 {
		r.dirty = true
		log.Printf("[usage] 折叠 %d 个小时桶为日桶（保留 %v 细粒度）", len(moves), hourlyKeep)
	}

	// 硬上限兜底（bug #9）：上面的折叠只动「早于 hourlyKeep」的小时桶，而异常流量
	// 产生的全是「现在」的桶 —— len(buckets) 超过 maxBuckets 后一个也删不掉，
	// 常量注释承诺的「立即折叠，避免把内存/文件撑爆」形同虚设（flush 每 30s 还是
	// 一次 O(n) 全量序列化）。这里按时间淘汰最旧的小时桶：直接丢，不折成日桶
	// （它们本来就是同一小时里基数爆炸的异常键，折进去也只会把日桶撑大）。
	if len(r.buckets) > maxBuckets {
		type aged struct {
			key string
			ts  time.Time
		}
		olds := make([]aged, 0, len(r.buckets))
		for k, b := range r.buckets {
			if !strings.HasPrefix(b.Scope, "h:") {
				continue
			}
			ts, err := time.ParseInLocation(hourLayout, strings.TrimPrefix(b.Scope, "h:"), time.Local)
			if err != nil {
				continue
			}
			olds = append(olds, aged{key: k, ts: ts})
		}
		sort.Slice(olds, func(i, j int) bool { return olds[i].ts.Before(olds[j].ts) })
		dropped := 0
		for _, o := range olds {
			if len(r.buckets) <= maxBuckets {
				break
			}
			delete(r.buckets, o.key)
			dropped++
		}
		if dropped > 0 {
			r.dirty = true
			log.Printf("[usage] WARN: 桶数超上限 %d，淘汰 %d 个最旧小时桶（当前 %d）",
				maxBuckets, dropped, len(r.buckets))
		}
	}
}

// ---------------------------------------------------------------- 持久化 ----

func (r *Recorder) load() error {
	raw, err := os.ReadFile(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	// 版本校验（审查 U8）：文件比本进程新时不要「按旧结构硬读」——那会静默产出错值，
	// 而且第一次 flush 还会把它按旧格式写回、彻底毁掉新版数据。备份后从空表开始。
	if f.Version > fileVersion {
		bak := r.path + ".v" + strconv.Itoa(f.Version) + ".bak"
		log.Printf("[usage] WARN: %s 是 v%d 格式（本进程只认 v%d），已备份到 %s 并从空表开始",
			r.path, f.Version, fileVersion, bak)
		if err := os.Rename(r.path, bak); err != nil {
			log.Printf("[usage] WARN: 备份失败 %s: %v（继续按空表启动，原文件未改动）", bak, err)
		}
		return nil
	}
	// 加载上限（bug #12）：以前把文件里的桶全量恢复，不校验条数 —— 文件被写坏、
	// 或被合入超大历史后，进程启动即吃满内存，而且第一次 flush 还会把它原样写回。
	// 上限与运行时对齐（审查 U8）：此前是 2*maxBuckets，启动瞬间内存可达运行上限的
	// 两倍，紧接着 Rollup 又要在锁内淘汰一半。
	if len(f.Buckets) > maxBuckets {
		log.Printf("[usage] WARN: %s 含 %d 个桶，超上限，按时间保留最新 %d 个",
			r.path, len(f.Buckets), maxBuckets)
		sort.Slice(f.Buckets, func(i, j int) bool { return bucketTimeKey(f.Buckets[i]) > bucketTimeKey(f.Buckets[j]) })
		f.Buckets = f.Buckets[:maxBuckets]
	}
	for i := range f.Buckets {
		b := f.Buckets[i]
		// Scope 合法性：只认 h:<时> / d:<日> 两种（脏数据直接跳过，别让它在内存里
		// 变成永远折叠不掉的僵尸桶）。
		if !validScope(b.Scope) {
			continue
		}
		// 键编码必须与 Add/Rollup 完全一致（W5-01）：此前这里还是裸 "|" 拼接，
		// 而写侧早已改成 keyPart 长度前缀 —— 重启后同一逻辑桶会以两个不同的内存键
		// 并存，SnapshotWindow 把两份历史相加、Rollup 再把重复量固化进日桶，
		// 全程无日志。桶键只能有一处实现（bucketKey）。
		k := b.key()
		// 同 key 累加而不是覆盖（bug #16）：文件里若出现两条同 key（手工合并、
		// 旧版本写坏、两次落盘交错），后一条会把前一条的累计值直接顶掉 ——
		// 用量凭空少一截且没有任何日志。
		if old, ok := r.buckets[k]; ok {
			mergeBucket(old, &b)
			continue
		}
		r.buckets[k] = &b
	}
	// 旧键一次性归一（W5-01 部署迁移）：历史版本（或测试/外部工具）可能已经把
	// 裸 "|" 键塞进 map。map 不落盘，但热加载/嵌入场景可能复用同一实例；
	// 这里按桶自身字段重算规范键并合并，保证内存里不会再留两套键空间。
	if n := r.migrateLegacyKeysLocked(); n > 0 {
		log.Printf("[usage] WARN: 已归一 %d 个旧格式桶键（裸 \"|\" → keyPart，W5-01）", n)
	}
	log.Printf("[usage] 已恢复 %d 个用量桶（%s）", len(r.buckets), r.path)
	return nil
}

// bucketKey 生成桶键：长度前缀编码，模型名里的 "|" 无法伪造段边界（审查 A8）。
// Add / Rollup / load / 迁移必须全部走这里，别再手拼键（W5-01）。
func bucketKey(scope, realm, uid, model, rate string) string {
	return keyPart(scope) + keyPart(realm) + keyPart(uid) + keyPart(model) + keyPart(rate)
}

// key 返回该桶的规范键（等价于 bucketKey 的各字段重算）。
func (b *bucket) key() string {
	return bucketKey(b.Scope, b.Realm, b.UID, b.Model, b.Rate)
}

// mergeBucket 把 src 的累计量并入 dst（dst 保留自身 Scope 等身份字段）。
func mergeBucket(dst, src *bucket) {
	dst.Req += src.Req
	dst.Err += src.Err
	dst.PT += src.PT
	dst.CT += src.CT
	dst.TT += src.TT
	dst.LatMs += src.LatMs
	dst.LatN += src.LatN
	dst.TPS += src.TPS
	dst.TPSN += src.TPSN
	dst.CR += src.CR
	dst.CRN += src.CRN
	dst.CRT += src.CRT
	dst.CH += src.CH
	dst.CM += src.CM
}

// migrateLegacyKeysLocked 把非规范（旧裸 "|" 编码）键重算成 bucketKey 并合并。
// 调用方必须持 r.mu；返回被改写的键数。
func (r *Recorder) migrateLegacyKeysLocked() int {
	moved := 0
	for k, b := range r.buckets {
		want := b.key()
		if k == want {
			continue
		}
		if dst, ok := r.buckets[want]; ok && dst != b {
			mergeBucket(dst, b)
		} else {
			r.buckets[want] = b
		}
		delete(r.buckets, k)
		moved++
	}
	if moved > 0 {
		r.dirty = true
	}
	return moved
}

// bucketTimeKey 取桶的时间分片键（h:2026-10-21T15 / d:2026-10-21），
// 字典序即时间序，供 load 的"保留最新"排序使用；解析不出来的排最前（最先被丢）。
func bucketTimeKey(b bucket) string {
	switch {
	case strings.HasPrefix(b.Scope, "h:"):
		return b.Scope[2:]
	case strings.HasPrefix(b.Scope, "d:"):
		return b.Scope[2:] + "T99" // 同一天里排在所有小时桶之后
	default:
		return ""
	}
}

// validScope 桶的 Scope 必须是 h:<2006-01-02T15> 或 d:<2006-01-02>。
func validScope(scope string) bool {
	hourLen := len("2006-01-02T15")
	dayLen := len("2006-01-02")
	if strings.HasPrefix(scope, "h:") {
		_, err := time.ParseInLocation(hourLayout, scope[2:], time.Local)
		return err == nil && len(scope) == 2+hourLen
	}
	if strings.HasPrefix(scope, "d:") {
		_, err := time.ParseInLocation(dayLayout, scope[2:], time.Local)
		return err == nil && len(scope) == 2+dayLen
	}
	return false
}

func (r *Recorder) flush(force bool) {
	if r == nil || r.path == "" {
		return
	}
	r.mu.Lock()
	if !r.dirty && !force {
		r.mu.Unlock()
		return
	}
	snap := file{Version: fileVersion, Saved: time.Now().Format(time.RFC3339), Buckets: make([]bucket, 0, len(r.buckets))}
	for _, b := range r.buckets {
		snap.Buckets = append(snap.Buckets, *b)
	}
	r.dirty = false
	r.mu.Unlock()

	// 失败时把 dirty 放回去，让下一轮 tick 重试（review P1-8）：此前 dirty 在写盘
	// 之前就清掉，磁盘满 / 权限 / rename 跨设备任一步失败后，下一轮 tick 因
	// !r.dirty 直接 return，直到有新请求或进程退出才再落盘 —— 静默丢一整天用量。
	fail := func(what string, err error) {
		log.Printf("[usage] %s: %v（下一轮重试）", what, err)
		r.mu.Lock()
		r.dirty = true
		r.lastErr = what + ": " + err.Error()
		r.failedFlushes++
		r.mu.Unlock()
	}

	raw, err := json.Marshal(snap)
	if err != nil {
		// NaN / ±Inf 会让 json.Marshal **永久失败**（审查 P2 数值毒化）：dirty 反复置位、
		// 每轮 tick 都重试同一份坏数据，usage.json 从此再也写不进去。序列化失败时先
		// 把快照里的非有限浮点清零再试一次；仍失败才走原来的失败路径。
		if cleaned, ok := sanitizeNonFinite(snap); ok {
			if raw2, err2 := json.Marshal(cleaned); err2 == nil {
				log.Printf("[usage] 序列化命中非有限数值（NaN/Inf），已清零后重试成功")
				raw, err = raw2, nil
			}
		}
	}
	if err != nil {
		fail("序列化失败", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		fail("建目录失败", err)
		return
	}
	// 用公共的原子替换（bug #2）：pool/auth/config 都处理了「单文件 bind mount 上
	// rename 恒返回 EBUSY」，usage 一直漏着 —— 用 -v ./data/usage.json:... 部署时
	// 每 30 秒落盘都失败，用量只活在内存里，重启即清零。
	if err := auth.ReplaceAtomic(r.path, raw, 0o600); err != nil {
		fail("原子替换失败", err)
	}
}

// Save 立即落盘（面板「刷新」或关闭前调用）。
func (r *Recorder) Save() { r.flush(true) }

// ---------------------------------------------------------------- 聚合 ----

// Agg 一组累计量。
type Agg struct {
	Requests           int64   `json:"requests"`
	Errors             int64   `json:"errors"`
	PromptTokens       int64   `json:"prompt_tokens"`
	CompletionTok      int64   `json:"completion_tokens"`
	TotalTokens        int64   `json:"total_tokens"`
	Credits            float64 `json:"credits"`
	CreditSamples      int64   `json:"credit_samples"`
	CreditTokens       int64   `json:"credit_tokens"`
	CreditsPer1MTokens float64 `json:"credits_per_1m_tokens"`
	CacheHitTokens     int64   `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens    int64   `json:"cache_miss_tokens,omitempty"`
	CacheHitRate       float64 `json:"cache_hit_rate,omitempty"`
	AvgLatencyMs       float64 `json:"avg_latency_ms"`
	AvgTPS             float64 `json:"avg_tokens_per_second"`
}

// aggAcc 是聚合过程中的累加器：Agg 只放已算好的结果，均值需要样本数才能
// 正确加权（不能对每桶的均值再取平均），所以样本数留在这里。
type aggAcc struct {
	Agg
	latSum     int64
	latSamples int64
	tpsSum     float64
	tpsSamples int64
}

func (g *aggAcc) add(b *bucket) {
	g.Requests += b.Req
	g.Errors += b.Err
	g.PromptTokens += b.PT
	g.CompletionTok += b.CT
	g.TotalTokens += b.TT
	g.Credits += b.CR
	g.CreditSamples += b.CRN
	g.CreditTokens += b.CRT
	g.CacheHitTokens += b.CH
	g.CacheMissTokens += b.CM
	g.latSum += b.LatMs
	g.latSamples += b.LatN
	g.tpsSum += b.TPS
	g.tpsSamples += b.TPSN
}

func (g *aggAcc) finish() Agg {
	a := g.Agg
	if g.latSamples > 0 {
		a.AvgLatencyMs = float64(g.latSum) / float64(g.latSamples)
	}
	if g.tpsSamples > 0 {
		a.AvgTPS = g.tpsSum / float64(g.tpsSamples)
	}
	if g.CreditTokens > 0 {
		a.CreditsPer1MTokens = g.Credits / float64(g.CreditTokens) * 1_000_000
	}
	if total := g.CacheHitTokens + g.CacheMissTokens; total > 0 {
		a.CacheHitRate = float64(g.CacheHitTokens) / float64(total) * 100
	}
	return a
}

// KeyedAgg 按某个维度聚合的一行。
type KeyedAgg struct {
	Key   string `json:"key"`
	Realm string `json:"realm,omitempty"`
	Extra string `json:"extra,omitempty"` // 账号行放昵称
	Agg
}

// Point 时序上的一个点。
type Point struct {
	T     string `json:"t"`
	Scope string `json:"scope"` // "hour" | "day"
	Agg
}

// CreditAgg 积分扣除统计的一行。Key 在账号维度是 UID，在模型维度是裸模型名；
// Rate 仅模型维度使用；比例分母只统计与 credit 同时存在的 Token 样本。
type CreditAgg struct {
	Key                string  `json:"key"`
	Realm              string  `json:"realm,omitempty"`
	Nickname           string  `json:"nickname,omitempty"`
	Rate               string  `json:"rate,omitempty"`
	Requests           int64   `json:"requests"`
	Credits            float64 `json:"credits"`
	CreditSamples      int64   `json:"credit_samples"`
	CreditTokens       int64   `json:"credit_tokens"`
	CreditsPer1MTokens float64 `json:"credits_per_1m_tokens"`
	CacheHitTokens     int64   `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens    int64   `json:"cache_miss_tokens,omitempty"`
	CacheHitRate       float64 `json:"cache_hit_rate,omitempty"`
}

type creditAcc struct {
	CreditAgg
}

func (a *creditAcc) add(b *bucket) {
	a.Requests += b.Req
	a.Credits += b.CR
	a.CreditSamples += b.CRN
	a.CreditTokens += b.CRT
	a.CacheHitTokens += b.CH
	a.CacheMissTokens += b.CM
}

func (a *creditAcc) finish() CreditAgg {
	out := a.CreditAgg
	if a.CreditTokens > 0 {
		out.CreditsPer1MTokens = a.Credits / float64(a.CreditTokens) * 1_000_000
	}
	if total := a.CacheHitTokens + a.CacheMissTokens; total > 0 {
		out.CacheHitRate = float64(a.CacheHitTokens) / float64(total) * 100
	}
	return out
}

// Snapshot 面板一次拉取的全部用量视图数据。
type Snapshot struct {
	Totals          Agg         `json:"totals"`
	ByRealm         []KeyedAgg  `json:"by_realm"`
	ByAccount       []KeyedAgg  `json:"by_account"`
	ByModel         []KeyedAgg  `json:"by_model"`
	Series          []Point     `json:"series"`
	CreditByAccount []CreditAgg `json:"credit_by_account"`
	CreditByModel   []CreditAgg `json:"credit_by_model"`
	Buckets         int         `json:"buckets"`
	FileBytes       int64       `json:"file_bytes"`
	// 落盘健康观测：失败次数与最近一次错误（零值省略，健康时不出现）。
	LastError     string `json:"last_error,omitempty"`
	FailedFlushes int    `json:"failed_flushes,omitempty"`
	Since         string `json:"since,omitempty"`
	// WindowFrom/WindowTo 本次实际生效的统计区间（本地时间，RFC3339），供面板
	// 回显口径——「自定义」区间下用户必须能确认服务端到底按哪段算的。
	// 空串 = 该侧不设界（全部历史 / 到今天为止）。
	WindowFrom string `json:"window_from,omitempty"`
	WindowTo   string `json:"window_to,omitempty"`
	Generated  string `json:"generated"`
}

// Window 用量统计窗口。三种口径按优先级解析（见 bounds）：
//   - From/To 任一非零 → 显式区间 [From, To]（To 零值 = 不设上界）
//   - 否则 Hours>0     → 滚动窗口：当前整点往回 Hours-1 小时
//   - 否则             → 全部历史
//
// 为什么显式区间用「桶起点落在 [From, To] 内」判定而不是求交集：小时桶的粒度
// 就是一小时，用户选到 14:00 时把 14:00 这一小时的桶算进来符合直觉；同时这也
// 让 Hours 口径与历史行为逐位一致（原实现就是 ts.Before(from) 即跳过）。
type Window struct {
	Hours int
	From  time.Time
	To    time.Time
}

// bounds 解析出实际生效的 [from, to]；零值表示该侧不设界。
func (w Window) bounds() (time.Time, time.Time) {
	if !w.From.IsZero() || !w.To.IsZero() {
		return w.From, w.To
	}
	if w.Hours <= 0 {
		return time.Time{}, time.Time{}
	}
	h := w.Hours
	if h > 24*60 {
		h = 24 * 60
	}
	// 按**本地整点**取窗口起点（bug #3）：time.Truncate 是按「公元 1 年 1 月 1 日
	// 00:00 UTC 起的绝对时长」截断，在 UTC+05:30 / +05:45 / +12:45 这类非整点偏移
	// 时区会截到本地 :30/:45 —— 而桶是按本地小时字符串存的，当前小时的桶于是被
	// ts.Before(from) 排除，表现为"近 N 小时"永远少最新一小时。
	now := time.Now().In(time.Local)
	from := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, now.Location()).
		Add(-time.Duration(h-1) * time.Hour)
	return from, time.Time{}
}

// bucketTime 把桶 scope 解析成本地时间；脏 scope 返回 false（不进任何口径）。
func bucketTime(scope string) (time.Time, bool) {
	if strings.HasPrefix(scope, "h:") {
		ts, err := time.ParseInLocation(hourLayout, strings.TrimPrefix(scope, "h:"), time.Local)
		return ts, err == nil
	}
	ts, err := time.ParseInLocation(dayLayout, strings.TrimPrefix(scope, "d:"), time.Local)
	return ts, err == nil
}

// Snapshot 聚合**所选窗口内**的桶，产出面板一次拉取的全部用量视图数据。
//
// hours>0：窗口 = [当前整点-(hours-1)小时, now]，卡片汇总/按域/按账号/按模型/
// 时序**全部**按同一窗口口径统计——切窗口时所有数字随之变化（曾长期是"卡片为
// 全部历史累计、hours 只改时序分片"的口径，界面上被读成"筛选没生效"，已废弃）。
// 小时桶按整点入窗；日桶（Rollup 折叠出的长期数据）按日起点入窗，故小时窗口
// 天然不含更早的日桶。
// hours<=0：全部历史（含已折叠日桶），供「全部历史」选项看长期趋势。
//
// nicks 是 uid→昵称映射，仅用于展示。
func (r *Recorder) Snapshot(hours int, nicks map[string]string) Snapshot {
	return r.SnapshotWithRates(hours, nicks, nil)
}

// SnapshotWithRates 与 Snapshot 相同，但允许为缺少历史倍率的旧桶提供当前
// 模型倍率回填。currentRate 返回空串时该行按“未知倍率”聚合，不伪造价格。
func (r *Recorder) SnapshotWithRates(hours int, nicks map[string]string, currentRate func(realm, model string) string) Snapshot {
	return r.SnapshotWindow(Window{Hours: hours}, nicks, currentRate)
}

// SnapshotWindow 聚合**所选窗口内**的桶，产出面板一次拉取的全部用量视图数据。
//
// 窗口语义见 Window：滚动窗口（Hours）/ 显式区间（From-To）/ 全部历史。卡片汇总、
// 按域、按账号、按模型、时序**全部**按同一窗口口径统计——切窗口时所有数字随之变化
// （曾长期是"卡片为全部历史累计、hours 只改时序分片"的口径，界面上被读成"筛选没
// 生效"，已废弃）。小时桶按整点入窗；日桶（Rollup 折叠出的长期数据）按日起点入窗，
// 故小时窗口天然不含更早的日桶。
func (r *Recorder) SnapshotWindow(w Window, nicks map[string]string, currentRate func(realm, model string) string) Snapshot {
	if r == nil {
		return Snapshot{Generated: time.Now().Format(time.RFC3339)}
	}
	from, to := w.bounds()
	explicit := !w.From.IsZero() || !w.To.IsZero()
	windowed := !from.IsZero() || !to.IsZero()

	r.mu.Lock()
	bs := make([]bucket, 0, len(r.buckets))
	for _, b := range r.buckets {
		bs = append(bs, *b)
	}
	// 落盘失败观测必须在锁内取值：下面马上 Unlock，解锁后再读这两个字段就是竞争。
	lastErr, failedFlushes := r.lastErr, r.failedFlushes
	r.mu.Unlock()

	var total aggAcc
	realmAgg := map[string]*aggAcc{}
	acctAgg := map[string]*aggAcc{}
	acctRealm := map[string]string{}
	modelAgg := map[string]*aggAcc{}
	hourSeries := map[string]*aggAcc{}
	daySeries := map[string]*aggAcc{}
	creditAcctAgg := map[string]*creditAcc{}
	creditModelAgg := map[string]*creditAcc{}
	rateCache := map[string]string{}

	// 数据起点（全库最早分片）：不受窗口影响，表示"记录自何时开始"。scope 字典序
	// 即时间序（同前缀内同格式排序；"d:" 恒早于 "h:"——日桶只来自 90 天前的小时折叠）。
	since := ""
	matched := 0
	for i := range bs {
		b := &bs[i]
		if b.Scope < since || since == "" {
			since = b.Scope
		}
		if windowed {
			ts, ok := bucketTime(b.Scope)
			// 解析失败的脏桶不进窗口聚合（也不该出现在任何口径里）。
			if !ok {
				continue
			}
			if !from.IsZero() && ts.Before(from) {
				continue
			}
			if !to.IsZero() && ts.After(to) {
				continue
			}
		}
		matched++
		total.add(b)

		if realmAgg[b.Realm] == nil {
			realmAgg[b.Realm] = &aggAcc{}
		}
		realmAgg[b.Realm].add(b)

		if acctAgg[b.UID] == nil {
			acctAgg[b.UID] = &aggAcc{}
		}
		acctAgg[b.UID].add(b)
		// 一个账号只属于一个 realm，这里记下来供前端展示「域」列；
		// keyed() 的 Realm 字段默认是空的（它按 key 分组，不知道 realm）。
		if acctRealm[b.UID] == "" {
			acctRealm[b.UID] = b.Realm
		}

		// 报表按「归并后」的模型名分组：models.aliases 的客户端名并到真实模型，
		// 否则同一个上游模型会按调用名分裂成多行（hub 5ca55c6 的口径）。
		mName := r.statsModel(b.Realm, b.Model)
		if modelAgg[mName] == nil {
			modelAgg[mName] = &aggAcc{}
		}
		modelAgg[mName].add(b)

		if strings.HasPrefix(b.Scope, "h:") {
			scope := strings.TrimPrefix(b.Scope, "h:")
			if hourSeries[scope] == nil {
				hourSeries[scope] = &aggAcc{}
			}
			hourSeries[scope].add(b)
		} else {
			scope := strings.TrimPrefix(b.Scope, "d:")
			if daySeries[scope] == nil {
				daySeries[scope] = &aggAcc{}
			}
			daySeries[scope].add(b)
		}
		if b.CRN > 0 {
			ca := creditAcctAgg[b.UID]
			if ca == nil {
				ca = &creditAcc{CreditAgg: CreditAgg{
					Key:      b.UID,
					Realm:    b.Realm,
					Nickname: nicks[b.UID],
				}}
				creditAcctAgg[b.UID] = ca
			}
			ca.add(b)

			model := canonicalUsageModel(b.Model)
			rate := b.Rate
			if rate == "" && currentRate != nil {
				cacheKey := b.Realm + "\x00" + model
				if cached, ok := rateCache[cacheKey]; ok {
					rate = cached
				} else {
					rate = currentRate(b.Realm, model)
					rateCache[cacheKey] = rate
				}
			}
			modelKey := model + "\x00" + rate
			cm := creditModelAgg[modelKey]
			if cm == nil {
				cm = &creditAcc{CreditAgg: CreditAgg{Key: model, Rate: rate}}
				creditModelAgg[modelKey] = cm
			}
			cm.add(b)
		}
	}

	snap := Snapshot{
		Totals: total.finish(),
		ByRealm: keyed(realmAgg, func(k string) (string, string) {
			return k, ""
		}),
		ByAccount: keyed(acctAgg, func(k string) (string, string) {
			return k, nicks[k]
		}),
		ByModel:         keyed(modelAgg, func(k string) (string, string) { return k, "" }),
		CreditByAccount: creditKeyed(creditAcctAgg),
		CreditByModel:   creditKeyed(creditModelAgg),
		Buckets:         matched,
		Generated:       time.Now().Format(time.RFC3339),
		LastError:       lastErr,
		FailedFlushes:   failedFlushes,
	}
	for i := range snap.ByAccount {
		snap.ByAccount[i].Realm = acctRealm[snap.ByAccount[i].Key]
	}

	// 日点（升序）+ 小时点（升序）拼成一条连续时序。
	dayKeys := make([]string, 0, len(daySeries))
	for k := range daySeries {
		dayKeys = append(dayKeys, k)
	}
	sort.Strings(dayKeys)
	for _, k := range dayKeys {
		snap.Series = append(snap.Series, Point{T: k, Scope: "day", Agg: daySeries[k].finish()})
	}
	hourKeys := make([]string, 0, len(hourSeries))
	for k := range hourSeries {
		hourKeys = append(hourKeys, k)
	}
	sort.Strings(hourKeys)
	for _, k := range hourKeys {
		snap.Series = append(snap.Series, Point{T: k, Scope: "hour", Agg: hourSeries[k].finish()})
	}

	if r.path != "" {
		if fi, err := os.Stat(r.path); err == nil {
			snap.FileBytes = fi.Size()
		}
	}
	// since 去掉 scope 前缀（"h:2026-09-16T13" → "2026-09-16T13"）给前端展示；
	// 无任何桶时保持空（无数据不伪造起点）。
	snap.Since = strings.TrimPrefix(strings.TrimPrefix(since, "h:"), "d:")
	// 回显实际生效的区间：**仅显式区间口径**。滚动窗口由 hours 表达（前端自己
	// 知道选的是哪个预设），全部历史没有区间——两者回显都会变成噪音。
	if explicit {
		if !w.From.IsZero() {
			snap.WindowFrom = w.From.Format(time.RFC3339)
		}
		if !w.To.IsZero() {
			snap.WindowTo = w.To.Format(time.RFC3339)
		}
	}
	return snap
}

func canonicalUsageModel(model string) string {
	model = strings.TrimSpace(model)
	for _, prefix := range []string{"cn:", "global:"} {
		if strings.HasPrefix(model, prefix) {
			model = strings.TrimPrefix(model, prefix)
			break
		}
	}
	if model == "" {
		return "(unknown)"
	}
	return model
}

// SetAliasMerge 打开统计层模型别名归并：fn(realm, model) 返回别名指向的真实
// 模型名，空串 = 不改名。只影响聚合口径（ByModel / ModelWindow），桶仍按出站
// 真实名存储。fn 为 nil 关闭，与未接时逐字节一致。
func (r *Recorder) SetAliasMerge(fn func(realm, model string) string) {
	if r == nil {
		return
	}
	r.aliasMerge = fn
}

// statsModel 报表口径的模型名：先归并别名，再归一化（去域前缀 / 空值占位）。
// 顺序不能反——别名表的键是归一化小写、可带域前缀的形态，先剥前缀会查不到。
func (r *Recorder) statsModel(realm, model string) string {
	if r != nil && r.aliasMerge != nil {
		if dst := r.aliasMerge(realm, model); dst != "" {
			model = dst
		}
	}
	return canonicalUsageModel(model)
}

func creditKeyed(m map[string]*creditAcc) []CreditAgg {
	out := make([]CreditAgg, 0, len(m))
	for _, v := range m {
		out = append(out, v.finish())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Credits != out[j].Credits {
			return out[i].Credits > out[j].Credits
		}
		if out[i].CreditTokens != out[j].CreditTokens {
			return out[i].CreditTokens > out[j].CreditTokens
		}
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].Rate < out[j].Rate
	})
	return out
}

func keyed(m map[string]*aggAcc, label func(string) (string, string)) []KeyedAgg {
	out := make([]KeyedAgg, 0, len(m))
	for k, v := range m {
		key, extra := label(k)
		out = append(out, KeyedAgg{Key: key, Extra: extra, Agg: v.finish()})
	}
	// 按总量降序；同量按 key 升序，保证输出稳定（前端 diff 不抖）。
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Describe 返回一行人类可读的占用摘要（启动日志用）。
func (r *Recorder) Describe() string {
	if r == nil {
		return "disabled"
	}
	r.mu.Lock()
	n := len(r.buckets)
	r.mu.Unlock()
	var sz int64
	if r.path != "" {
		if fi, err := os.Stat(r.path); err == nil {
			sz = fi.Size()
		}
	}
	return fmt.Sprintf("%d buckets, file %d bytes", n, sz)
}

// keyPart 给桶键的一段加长度前缀：`len:val` 拼接后不可能有歧义。
func keyPart(s string) string {
	return strconv.Itoa(len(s)) + ":" + s
}

// sanitizeNonFinite 把快照里所有 NaN/±Inf 的 float64 清零（通过 JSON 往返做，
// 免得手写整棵结构）。返回的 ok 表示确实做了清理。
func sanitizeNonFinite(snap file) (file, bool) {
	raw, err := json.Marshal(nanSafe(snap))
	if err != nil {
		return snap, false
	}
	var out file
	if json.Unmarshal(raw, &out) != nil {
		return snap, false
	}
	return out, true
}

// nanSafe 深拷贝一份并把非有限 float64 归零。用 map[string]any 往返实现，
// 结构变更不需要同步维护。
func nanSafe(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		// 原值本身含 NaN/Inf：先转成通用结构再逐项清理。
	}
	var generic any
	if raw != nil {
		_ = json.Unmarshal(raw, &generic)
	}
	return scrubNonFinite(generic)
}

func scrubNonFinite(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, vv := range t {
			t[k] = scrubNonFinite(vv)
		}
		return t
	case []any:
		for i, vv := range t {
			t[i] = scrubNonFinite(vv)
		}
		return t
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return float64(0)
		}
		return t
	}
	return v
}
