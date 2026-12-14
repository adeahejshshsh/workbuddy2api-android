// Pool 账号池核心：结构定义、构造（New/Set* 注入）、在途租约（Acquire/Release）
// 与账号增删（Add/SyncToDir/upsertLocked）。选号/冷却/状态/持久化见同包其他文件。
package pool

import (
	"log"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

type Pool struct {
	mu    sync.RWMutex
	byUID map[string]*entry
	// windows 额度窗口登记表（window.go）：429 带重置时刻时登记，排程到点发探针起窗。
	// 排程语义（到点该发请求），与模型级冷却（路由语义）不同生命周期，故独立存。
	windows map[string]*ModelWindow

	// parked 被账号目录热重载移出池的条目（uid → 原条目，见 ParkMany）。文件回来时原样复活，
	// 禁用、暂停、分组、冷却都还在；随 state.json 的 parked_accounts 落盘，文件缺席期间重启也不丢。
	parked map[string]*entry
	// rules 模型规则表（id → 规则）。面板「模型规则」页维护，随 state.json 落盘。
	rules   map[string]ModelRule
	stateFp string
	dirty   atomic.Bool // 内存有变更待落盘
	// flushMu 串行化「取快照 → 序列化 → 写 state.json → 镜像 Redis」整段（C-02 / W4-01）。
	//
	// 为什么必须独立于 p.mu：p.mu 只在取快照时持有（IO 必须在锁外，审查 C5-37），
	// 但两个 flush 并发时快照之间没有全序 —— G1 取旧快照 S1、G2 取新快照 S2，
	// G2 先落盘、G1 后落盘，state.json 回退到 S1；而 dirty 已被置 false，下一轮
	// 不会重写：credits/冷却/disabled/soft_streak 集体回退，已被 Remove 删除的账号
	// 在文件里复活，.bak 轮转也被污染（把最新内容当「上一版」）。这把锁只包 IO
	// 顺序，不包 p.mu，所以不会退回「锁内 IO」。
	// 锁序：flushMu → p.mu（反向没有路径：持 p.mu 的代码从不抢 flushMu）。
	flushMu sync.Mutex
	// flushHook 仅供测试注入的同步点（C-02 变异验证）：在「快照已取、尚未落盘」
	// 这一刻回调，把并发 flush 的乱序窗口钉成确定性用例；生产路径恒 nil。
	flushHook atomic.Pointer[func()]
	// storeRef 池状态快照镜像（redisstore.Store）；nil = 无需镜像。
	// SaveState/LoadState 经它接线，与本地 state.json 并存作启动恢复备份。
	//
	// W4-03：用 atomic.Pointer 而不是裸接口字段 —— SetStore 热切换与
	// mirrorToStore/RestoreFromSnapshot 的无锁读并发时会读到撕裂的 iface
	// （nil 或旧 store），镜像写丢/写错目标（-race 可复现）。
	storeRef atomic.Pointer[storeHolder]
	// 熔断器调优（SetBreaker 注入；默认值见 defaultBreaker*）。
	breakerThreshold   int
	breakerCooldown    time.Duration
	breakerCooldownMax time.Duration
	// softRateMax 软冷却指数退避的封顶（SetSoftRateMax 注入；默认 defaultSoftRateMax）。
	softRateMax time.Duration
	// softResetMax 上游权威重置墙钟的合理性上限（SetSoftResetMax 注入；
	// 默认 defaultSoftResetMax）。只挡荒谬的解析结果，不参与指数退避。
	softResetMax time.Duration
	// costExploreInterval costTier 条件探索窗口（issue #136 方案 a′，SetCostExploreInterval
	// 注入；默认 defaultCostExploreInterval 30m）。tier 0 垄断 + tier 1 存在且距上次
	// 探索 ≥ 窗口时，本次 pick 生效层切 tier 1-only（探索=搭车改道，零新增上游请求）。
	// 0 = 关停（完全回到现状行为）。
	costExploreInterval time.Duration
	// exploreLast 各 (realm, 模型) 的上次探索时刻，键 = realm + "\x1f" + model。
	// 运行态（不持久化，同 lastUsed/usedSeq 口径）：重启归零 → 每个仍冻结的
	// (域, 模型) 多至 1 次即时重探；已毕业号经 ModelCosts 恢复 tier，学费不重付。
	// 只在探索事件时写入（tier 1 枯竭期间停走，陈旧无害）；不做对称清理。
	exploreLast map[string]time.Time
	// costExploreEvents 累计探索事件数（/status 透出；pick 写锁内 ++，无需 atomic）。
	costExploreEvents int64
	// egress 出口级瞬时失败计数（egress.go，键 = 出口身份）。运行态，不持久化：
	// 链路状态易失，重启后从零开始是正确的。
	//
	// 由 egressMu **独立**保护（审查 C5-94），不参与 p.mu 的锁序：网络抖动时每个
	// 传输层失败都会记一次，若抢 p.mu 写锁就会与选号串行化 —— 正是本模块要治的
	// 场景反而被自己的锁放大。两把锁从不嵌套。
	egressMu sync.Mutex
	egress   map[string]egressStat

	// strategy 选号策略（weighted / round_robin / sequential，见 strategy.go）。
	// 空 = weighted（既有行为）。它只决定「同样合格的候选里选哪个」——健康、冷却、
	// 在途、积分保底、成本分层、账号优先级全部先于它生效，策略无法绕过它们。
	strategy string
	// scheduling 策略游标：(realm, 模型) → 上次用到的账号。运行态不持久化
	// （重启从环头重来，只影响下一次的起点，不影响正确性）。
	scheduling map[string]scheduleCursor
	// degradeThreshold / degradeCooldown / degradeCooldownMax 连败降权参数
	// （SetDegrade 注入；默认值见 defaultDegrade*，issue #114）。
	degradeThreshold   int
	degradeCooldown    time.Duration
	degradeCooldownMax time.Duration
	// tierFile / tier：账号等级闸门（modeltier.go）。tier 惰性加载，nil = 还没读过。
	tierFile string
	tier     *tierFacts
	// creditFloor 积分保底（SetCreditFloor 注入；0 = 关闭，缺省即现状）。
	// 账号 credits < floor 时不再参与选号——防止收费请求把余额打穿、连免费模型都
	// 402 冷却到次日签到。签到回血（SetCreditsDetailed）越过 floor 即自动恢复。
	// 全池触底且无免费模型可接时选号返回 nil（硬语义：宁 503 不打穿）。
	// 收费与否的判据见 floorBlockedForModel：本地实测台账优先，缺失时用上游目录
	// 倍率（modelRateOf 注入）兜底，避免「无观测的高价新模型」绕过保底。
	creditFloor int64
	// creditFloorByRealm 按域覆盖 creditFloor（issue #147；键 "cn"/"global"）。
	// nil/空表 = 全部回落全局阈值。
	creditFloorByRealm map[string]int64
	// creditFloorMaxRate 积分保底允许的**目录倍率上限**（issue #30 / PR #2）：
	// 触底号上只放行倍率 <= 该值的便宜模型（0.2 → x0.11 放行、x1.62 仍拦），
	// 0 = 严格模式（任何已知正倍率都拦）。只影响 tier 1（无本地实测）判定。
	creditFloorMaxRate float64
	// reserveCredits 保留积分阈值（SetReserveCredits 注入；0 = 关闭）：余额已知且
	// <= 该值的账号停止接单（仍在池中、照常签到/旅行，充值后自动恢复）。
	// 上游余额耗尽会发提醒短信，设阈值即避免被用到 0。免费模型不受限（见 modelFreeOf）。
	reserveCredits int64
	// reserveCreditsSoft 「不接新会话」的软线（SetReserveCreditsSoft 注入；0 = 关闭）。
	// 配了且高于硬线时：余额跌破软线只停新会话，已经绑定在这个号上的会话继续烧到
	// 硬线 reserveCredits 才换号。上游前缀缓存是账号级的，一跌破就换号等于整段前缀
	// 重算——几十万 token 的会话每切一次都是全量 miss，比在临界点换号更贵（上游 #102）。
	reserveCreditsSoft int64
	// reserveByRealm 按域覆盖 reserveCredits（issue #147；键 "cn"/"global"）。
	// nil/空表 = 全部回落全局阈值。
	reserveByRealm map[string]int64
	// reserveByUID 账号级覆盖（uid → 阈值，0 = 该号允许用到 0；对应上游 #68）。
	// 优先级 uid > reserveByRealm > reserveCredits；nil/空表 = 全部回落。
	// 不落 state.json —— config 是事实源，重启由 main 重新注入。
	reserveByUID map[string]int64
	// modelQuotaSkipPercent 上游 usage.quota 的「已用百分比」阈值（#305，0 = 关闭）。
	// 达到阈值就把该 (账号, 模型) 停车到窗口重置时刻——比等 6004 撞墙早一步。
	modelQuotaSkipPercent int
	// accountPriority 账号优先级（uid → 正整数，小 = 先消耗；issue #62）。
	// 配了的号构成「先烧层」，层内有号可用时其余号不接单；层内烧空/冷却/停牌后自动
	// 让位给下一层。空表 = 未配置，选号行为与旧版完全一致。
	accountPriority map[string]int
	// accountShare 账号占比（uid → 正权重）：同层内配了占比的号独占抽签，按归一化
	// 比例分流量（70/30 与 7/3 同义）。空表 = 未配置。
	accountShare map[string]float64
	// balanceWindow 窗口用量调度的窗口长度（issue #112）：>0 时按 (账号, 模型) 本窗口
	// 已花的 token 反比降权；0 = 关停（行为与旧版逐字节一致）。
	balanceWindow time.Duration
	// dailyCreditLimit 每账号每日积分预算（SetDailyCreditLimit 注入；0 = 关闭）。
	// 按账号累计当日 usage.credit（跨模型），到线即把该号排除出选号——上游额度是
	// 按账号算的，整池闸拦不住「一个号被烧穿、其他号还闲着」。
	dailyCreditLimit float64
	// modelRateOf 按 (realm, 模型) 查上游目录积分倍率（"0.79" / "" = 未知）。
	// 由 main 用 upstream.Client.ModelRate 注入——pool 不依赖 upstream 包（避免
	// 循环依赖与分层破坏），nil 时倍率兜底不生效（退化为仅本地台账判定）。
	// 仅在持 p.mu 时由 floorBlockedForModel 调用；回调不得反向调用 Pool 方法。
	modelRateOf func(realm, model string) string
	// exclusiveModelOf 报告 (域, 模型) 是否「免费号调不通」（modelTiers accessMode=exclusive）；
	// exclusivePaidOf 报告 uid 是否付费号（第二返回值 false = 不知道）。
	// 同为注入项、同为 nil = 关闭（缺省）。只在持锁时由 exclusiveBlockedForRealmModel 调用。
	exclusiveModelOf func(realm, model string) bool
	exclusivePaidOf  func(uid string) (bool, bool)
	// 加权路由的闲置补偿调优（SetWeights 注入；默认值见 defaultIdle*）。
	idleWeightPerHour float64
	idleWeightMax     float64
	// preferExpiring 最早到期优先路由开关（默认 true）。开启且快过期窗口内存在有效
	// 批次时，选号在成本层内先按最早到期排序；关闭后只使用普通加权路由。
	preferExpiring bool
	// maxInFlight 单账号最大在途请求数；0 = 不限（租约关闭）。
	maxInFlight int
	// maxInFlightGlobal global 域单账号在途上限分档（WAF 403 修复 P1-1：global 域
	// WAF 风控更紧，压低并发）；0 = 未设置，回落 maxInFlight（不分档，零回归）。
	maxInFlightGlobal int
	// randInt64N 仅供测试注入确定性随机源；nil 时用 math/rand/v2 全局源。
	// 生产代码不应设置此字段。
	randInt64N func(n int64) int64
	// persistFails 本地 state.json 连续落盘失败计数（W4-08）。
	// 用 atomic.Int64：writeSnapshot 在 flushMu 内、但 Close 的最终落盘与
	// notePersistFail 的日志读取来自不同 goroutine，非原子读写是数据竞争
	// （-race 可复现）；而且这个计数只用于日志节流，不值得为它再拉一把锁。
	// 用于落盘失败的日志节流：首败/每 N 次提醒/恢复各打一条，避免磁盘满时刷屏。
	persistFails atomic.Int64
	// pickSeq 单调递增的选号序号：每次 pick 选中账号时自增并记到 entry.usedSeq，
	// 为 LRU 兜底/防惊群提供与 time.Now() 精度无关的严格全序（Windows ~0.5ms 精度下
	// lastUsed 墙钟会全等）。仅 pick 写锁路径读写，无需 atomic。
	pickSeq uint64
	// shuffleSeq 洗牌播种用的进程级自增序号（审查 C5-14）：与 now.UnixNano() 一起
	// 参与 PCG 播种，保证「同一时钟刻度内的多次洗牌」不会得到同一置换。
	// 仅 pick 写锁路径读写（shuffleRNG 内自增），无需 atomic。
	shuffleSeq uint64
	// stopCh 关闭信号：Close 关闭它使 startFlusher 的后台 goroutine 退出。
	// nil = 未启动 flusher（stateFp 为空时 New 不起 flusher）。
	// 读写一律在 p.mu 内（审查 C5-41）：Close 原先无锁读 p.stopCh，与 startFlusher
	// 的写入构成数据竞争；closeOnce 只保护 close，不保护读。
	stopCh chan struct{}
	// flushEvery 后台落盘周期（审查 C5-54）：构造期从包级 flushInterval 复制一份，
	// flusher goroutine 只读本字段，不再每轮读包级 var（测试并发改它即数据竞争）。
	flushEvery time.Duration
	// lastWindowPrune 上次窗口表 prune 的时刻（审查 C5-64）：ScheduleModelWindow
	// 原先每次登记都全表遍历，限流风暴时把 O(窗口数) 扫描塞进选号写锁。按
	// windowPruneInterval 节流。仅持 p.mu 时读写。
	lastWindowPrune time.Time
	// closeOnce 保证 Close 幂等（多次调用不重复 close channel）。
	// lastFallbackLog 上一次打过兜底选号日志的账号（bug-10：每请求路径要节流）。
	lastFallbackLog string
	closeOnce       sync.Once
}

// New 构建账号池（stateFp 为空 = 不落盘，纯内存，测试用）。
func New(stateFp string) *Pool {
	// 账号等级闸门（modeltier.go）：与 state 文件同目录的独立小文件，不动 state schema。
	tierFile := tierFilePath(stateFp)
	p := &Pool{
		byUID:              map[string]*entry{},
		stateFp:            stateFp,
		breakerThreshold:   defaultBreakerThreshold,
		breakerCooldown:    defaultBreakerCooldown,
		breakerCooldownMax: defaultBreakerCooldownMax,
		idleWeightPerHour:  defaultIdleWeightPerHour,
		idleWeightMax:      defaultIdleWeightMax,
		preferExpiring:     true,
		degradeThreshold:   defaultDegradeThreshold,
		degradeCooldown:    defaultDegradeCooldown,
		degradeCooldownMax: defaultDegradeCooldownMax,
		// 探索缺省 30m：tier 0 垄断下的 tier 1 探索窗口（issue #136）。用户经
		// config 显式 "0" 关停（SetCostExploreInterval(0)）。
		costExploreInterval: defaultCostExploreInterval,
		exploreLast:         map[string]time.Time{},
		strategy:            StrategyWeighted,
		scheduling:          map[string]scheduleCursor{},
		// 构造期固化落盘周期（审查 C5-54）：测试在 New 之前改包级 flushInterval
		// 仍然生效，但 flusher goroutine 之后只读本字段。
		flushEvery: flushInterval,
	}
	if stateFp != "" {
		p.load()
		p.startFlusher()
	}
	p.tierFile = tierFile
	// 构造时就把等级事实读进内存（文件很小、每进程一次）：ModelDeniedForAllAccounts
	// 在 /v1/models 与面板模型页的热路径上被调用，不该在那里做惰性 IO。
	//
	// 显式持锁调用（bug D3）：loadTierLocked 的注释要求「调用方必须持 p.mu」，
	// 构造期单线程所以现在安全，但契约已经失效 —— 以后 New() 里插入任何 goroutine
	// 或把 New 改成可并发调用，这里就是对 p.tier 的数据竞争。
	p.mu.Lock()
	p.loadTierLocked()
	p.mu.Unlock()
	return p
}

// Close 停止后台落盘 goroutine 并做最后一次落盘（幂等）。
// 进程退出前调用，消除 startFlusher 的 goroutine 泄漏；不调用也不影响正确性
// （进程退出即回收），仅是生命周期卫生。
func (p *Pool) Close() {
	// 持锁读 stopCh（审查 C5-41）：与 startFlusher 的写入同锁，消除数据竞争；
	// 读到 nil 说明没起 flusher（纯内存池），无需落盘。
	p.mu.RLock()
	stopCh := p.stopCh
	p.mu.RUnlock()
	if stopCh == nil {
		return
	}
	p.closeOnce.Do(func() {
		close(stopCh)
	})
	// C-02：先关 stopCh（ticker 不再发起新一轮），再抢**同一把** IO 顺序锁做最后
	// 一次落盘 —— 保证退出时的写盘严格排在所有在途 flush 之后，不会被更旧的快照
	// 覆盖，也不会与 ticker 那一路交错。直接调 flushLocked 而不是 Flush()：
	// 后者会再抢一次 flushMu（重入即自锁）。
	p.flushMu.Lock()
	defer p.flushMu.Unlock()
	if p.dirty.Load() {
		_ = p.flushLocked()
	}
}

// SetBreaker 注入熔断器参数（main 从 config 解析后调用）。非正值保留原值（用默认）。
func (p *Pool) SetBreaker(threshold int, cooldown, cooldownMax time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if threshold > 0 {
		p.breakerThreshold = threshold
	}
	if cooldown > 0 {
		p.breakerCooldown = cooldown
	}
	if cooldownMax > 0 {
		p.breakerCooldownMax = cooldownMax
	}
}

// SetSoftRateMax 注入软冷却指数退避的封顶时长（main 从 config 解析后调用）。
// 非正值保留原值（用默认 2h），风格同 SetBreaker。
func (p *Pool) SetSoftRateMax(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d > 0 {
		p.softRateMax = d
	}
}

// SetSoftResetMax 注入上游权威重置墙钟的冷却上限（cooldown.soft_reset_max）。
// 与 SetSoftRateMax 分工：前者管「上游明确说了何时恢复」，后者管「不知道、按退避」。
// 非正值忽略（保持默认），与 SetSoftRateMax 同口径。
func (p *Pool) SetSoftResetMax(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d > 0 {
		p.softResetMax = d
	}
}

// SetCostExploreInterval 注入 costTier 条件探索窗口（main 从 config 解析后调用，
// issue #136）。0 = 关停（完全回到现状行为）；正值覆盖默认 30m。
// 注意：与 SetSoftRateMax「非正值保留默认」不同，0 在这里是**合法值**（关停开关，
// 与 config 的 "0" 关停语义对齐）——不设 0 语义就无法关停探索。
func (p *Pool) SetCostExploreInterval(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d < 0 {
		return // 负值非法，保留现值
	}
	p.costExploreInterval = d
}

// CostExploreStatus 透出探索台账（/status 用）：累计探索事件数 + 各 (域, 模型)
// 的最近探索时刻（键内 \x1f 分隔符输出为 "|"，与 model_costs 行对照即可读出
// 「探索→毕业」全链路）。RLock 只读遍历；map 大小受「服务过的 (域, 模型)」集合
// 约束（与 modelCost 同界，天然有界）。
func (p *Pool) CostExploreStatus() (events int64, last map[string]time.Time) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	last = make(map[string]time.Time, len(p.exploreLast))
	for k, ts := range p.exploreLast {
		// 键 realm+"\x1f"+model → 输出 "|"（JSON 安全可读；\x1f 不可打印）。
		last[strings.ReplaceAll(k, "\x1f", "|")] = ts
	}
	return p.costExploreEvents, last
}

// SetWeights 注入加权路由的闲置补偿参数。非正值保留原值（用默认）。
func (p *Pool) SetWeights(idlePerHour, idleMax float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if idlePerHour > 0 {
		p.idleWeightPerHour = idlePerHour
	}
	if idleMax > 0 {
		p.idleWeightMax = idleMax
	}
}

// SetPreferExpiring 注入最早到期优先路由开关（main 从 config 解析后调用）。
func (p *Pool) SetPreferExpiring(enabled bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.preferExpiring = enabled
}

// SetDegrade 注入连败降权参数（main 从 config 解析后调用，issue #114）。
// 非正值保留原值（用默认，见 defaultDegrade*），风格同 SetBreaker/SetSoftRateMax。
func (p *Pool) SetDegrade(threshold int, cooldown, cooldownMax time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if threshold > 0 {
		p.degradeThreshold = threshold
	}
	if cooldown > 0 {
		p.degradeCooldown = cooldown
	}
	if cooldownMax > 0 {
		p.degradeCooldownMax = cooldownMax
	}
}

// CreditFloor 透出生效的积分保底值（/status 用）。0 = 关闭。
func (p *Pool) CreditFloor() int64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.creditFloor
}

// SetCreditFloorByRealm 注入按域覆盖表（issue #147；键 "cn"/"global"）。
// nil/空表 = 全部回落全局阈值。config 校验已剔非法键与负值，这里不再防御。
//
// 拷贝一份（审查 C5-43）：此前直接保存调用方传入的 map 引用，config 侧热重载
// 复用/改写同一个 map 时，选号读侧（持 p.mu.RLock）与写侧就是并发 map 读写 ——
// Go 运行时直接 fatal（concurrent map read and map write），不是普通数据竞争。
func (p *Pool) SetCreditFloorByRealm(m map[string]int64) {
	cp := maps.Clone(m)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.creditFloorByRealm = cp
}

// SetCreditFloorMaxRate 注入积分保底的目录倍率上限（0 = 严格模式）。
func (p *Pool) SetCreditFloorMaxRate(v float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v < 0 {
		v = 0
	}
	p.creditFloorMaxRate = v
}

// SetReserveCredits 注入保留积分阈值（0 = 关闭）。
func (p *Pool) SetReserveCredits(v int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v < 0 {
		v = 0
	}
	p.reserveCredits = v
}

// SetReserveCreditsSoft 注入「保留积分软线」：只拦新会话，已绑定在该号上的会话烧到
// 硬线 reserveCredits 才让路（上游 #102；0 = 关闭，行为与旧版一致）。
func (p *Pool) SetReserveCreditsSoft(v int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v < 0 {
		return
	}
	p.reserveCreditsSoft = v
}

// reserveSoftThresholdFor 报告「还接不接新会话」的阈值（调用方须持锁）。
//
// 两条规则：
//   - 账号级覆盖（reserve_credits_by_uid）拥有最终发言权：那里的语义就是「这个号要烧到底」
//     （0 = 清仓号），软线不把它挡回来；
//   - 其余情况：软线**配得比硬线高**才生效；配得更低时两者都不该放宽，仍按硬线判。
func (p *Pool) reserveSoftThresholdFor(e *entry) int64 {
	if _, ok := p.reserveByUID[e.a.UID]; ok {
		return p.reserveThresholdFor(e)
	}
	hard := p.reserveThreshold(e.a.Realm())
	if p.reserveCreditsSoft > hard {
		return p.reserveCreditsSoft
	}
	return hard
}

// SetReserveCreditsByUID 注入账号级保留积分覆盖（uid → 阈值）。
// 0 是合法值（该号允许烧到 0，用于「指定号清仓、其他号留底」）；
// 负值由 config 归一化剔除，等价于未配置。
func (p *Pool) SetReserveCreditsByUID(m map[string]int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reserveByUID = m
}

// reserveThresholdFor 该账号实际生效的保留积分阈值：账号级覆盖 > 按域 > 全局。
// 调用方须持锁。
func (p *Pool) reserveThresholdFor(e *entry) int64 {
	if v, ok := p.reserveByUID[e.a.UID]; ok {
		return v
	}
	return p.reserveThreshold(e.a.Realm())
}

// SetModelQuotaSkipPercent 注入「模型 24h 窗口额度已用百分比」阈值（main 从 config 注入）。
// 0 = 关闭（默认，行为与旧版完全一致）；100 = 只有满 100% 才停。
func (p *Pool) SetModelQuotaSkipPercent(v int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	p.modelQuotaSkipPercent = v
}

// SetReserveCreditsByRealm 注入按域覆盖表（键 "cn"/"global"）。
// 拷贝一份（审查 C5-43）：理由同 SetCreditFloorByRealm —— 保存调用方 map 引用会与
// config 热重载构成并发 map 读写。
func (p *Pool) SetReserveCreditsByRealm(m map[string]int64) {
	cp := maps.Clone(m)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reserveByRealm = cp
}

// SetAccountRouting 注入账号级路由偏好（issue #62）：优先级（小 = 先烧）与占比。
// 空/nil = 未配置，选号行为与旧版完全一致。
//
// 两张表都拷贝（审查 C5-43）：priorityOf/shareOf 在选号写锁内高频读，调用方复用
// 同一 map 改写时会 fatal。值类型（int/float64）无嵌套，浅拷贝足够。
func (p *Pool) SetAccountRouting(priority map[string]int, share map[string]float64) {
	pc := maps.Clone(priority)
	sc := maps.Clone(share)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accountPriority = pc
	p.accountShare = sc
}

// reserveThreshold 该域的保留积分阈值：按域覆盖优先，未写回落全局值。
// 调用方须持锁；realm 为空当 "cn"（与 creditFloorFor 同口径）。
func (p *Pool) reserveThreshold(realm string) int64 {
	if realm == "" {
		realm = "cn"
	}
	if v, ok := p.reserveByRealm[realm]; ok {
		return v
	}
	return p.reserveCredits
}

// priorityOf / shareOf 读账号级路由偏好，未配置 → 0。调用方须持锁。
func (p *Pool) priorityOf(uid string) int  { return p.accountPriority[uid] }
func (p *Pool) shareOf(uid string) float64 { return p.accountShare[uid] }

// creditFloorFor 该域的积分保底阈值：按域覆盖优先，未写回落全局值。
// 调用方须持锁；realm 为空当 "cn"（与 Auth.Realm 的归一化口径一致）。
func (p *Pool) creditFloorFor(realm string) int64 {
	if realm == "" {
		realm = "cn"
	}
	if v, ok := p.creditFloorByRealm[realm]; ok {
		return v
	}
	return p.creditFloor
}

// SetCreditFloor 注入积分保底线（main 从 config 解析后调用）。
// 0 = 关闭（缺省即现状，零回归）；负值非法保留原值（0）。
// 语义见 Pool.creditFloor 字段注释。
func (p *Pool) SetCreditFloor(n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n >= 0 {
		p.creditFloor = n
	}
}

// SetModelRateOf 注入上游目录积分倍率查表（main 用 upstream.Client.ModelRate 装配）。
// 供积分保底兜底判定「未实测过的模型是否收费」——本地台账无观测时，不能因为
// 「没学过」就放行，否则高价新模型会把触底号一次性打穿（kimi-k3-1 实案：
// 全池无观测 → 保底全部放行 → 两笔扣 111 分打穿到 0 并硬冷却到次日 04:00）。
// fn 可为 nil（清注入）；回调只在持 p.mu 时被调用，不得反向调用 Pool 方法。
func (p *Pool) SetModelRateOf(fn func(realm, model string) string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.modelRateOf = fn
}

// SetExclusiveModels 注入「免费号调不通」的模型查表与账号付费状态查表
// （main 用 upstream.Client.ModelExclusive / PaidUser 装配）。两者任一为 nil 即关闭闸门。
//
// 只在**知道**账号免费时才跳过：没观测过付费状态的号照旧参与（宁可按现状打一次上游，
// 也不因为缺数据把能用的号排除）。
func (p *Pool) SetExclusiveModels(modelOf func(realm, model string) bool, paidOf func(uid string) (bool, bool)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exclusiveModelOf, p.exclusivePaidOf = modelOf, paidOf
}

// SetMaxInFlight 注入单账号最大在途请求数；0 = 不限。负值保留原值。
func (p *Pool) SetMaxInFlight(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n >= 0 {
		p.maxInFlight = n
	}
}

// SetMaxInFlightGlobal 注入 global 域单账号在途上限（WAF 403 修复 P1-1 分档）；
// 0 = 未设置，global 账号回落 maxInFlight（不分档）。负值保留原值。
func (p *Pool) SetMaxInFlightGlobal(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n >= 0 {
		p.maxInFlightGlobal = n
	}
}

// inFlightLimit 报告账号的生效在途上限（global 分档优先，回落 maxInFlight）；
// 0 = 不限。调用方需已持 p.mu（或快照过 limit，见 Acquire）。
//
// 已知且可接受的边界（审查 C5-45）：判据里的 e.a.Realm() 会随凭证更新而变化
// （global.enabled 开关翻转、占位号换成真凭证）。切换瞬间已经在途的名额不会被回收，
// 于是短时间内可能出现 inFlight > 新 limit —— 表现为「这个号暂时不再被选」，
// 等请求结束 Release 后自愈。反过来强行回收在途名额会让并发上限失真（Release
// 会扣到别人的名额上），代价更大，故不改；Acquire 读 limit 与 CAS 之间同样有这个窗口。
func (p *Pool) inFlightLimit(e *entry) int {
	if p.maxInFlightGlobal > 0 && e.a.Realm() == "global" {
		return p.maxInFlightGlobal
	}
	return p.maxInFlight
}

// SetStore 注入池状态快照镜像（redisstore.Store）。nil 表示不镜像（纯本地恢复）。
// 必须在 SyncToDir 之前调用，使"择新恢复"发生在账号对齐之前。
//
// W4-03：原子替换。读侧（mirrorToStore / RestoreFromSnapshot）不持 p.mu，
// 这里若还在 p.mu 内写裸接口字段，热切换时读侧看到的是撕裂值（nil / 旧 store）。
func (p *Pool) SetStore(s StoreSnapshotter) {
	p.storeRef.Store(&storeHolder{s: s})
}

// storeHolder 把接口值装进可 atomic.Pointer 的实体（接口本身不能原子存取）。
type storeHolder struct{ s StoreSnapshotter }

// storeSnapshot 读当前镜像目标（nil = 未配置）。W4-03。
func (p *Pool) storeSnapshot() StoreSnapshotter {
	if h := p.storeRef.Load(); h != nil {
		return h.s
	}
	return nil
}

// Acquire 为 uid 占一个在途名额（会话粘性命中后调用）；池上限内返回 true。
// 名额用 entry.inFlight 原子自增，满额返回 false。上限按账号 realm 分档
// （global 档 maxInFlightGlobal，P1-1；未设置回落 maxInFlight）。
func (p *Pool) Acquire(uid string) bool {
	p.mu.RLock()
	e, ok := p.byUID[uid]
	if !ok {
		p.mu.RUnlock()
		return false
	}
	limit := p.inFlightLimit(e)
	p.mu.RUnlock()
	if limit <= 0 {
		// 不限：计数仍累加（供状态观测），但永不拒绝。
		e.inFlight.Add(1)
		return true
	}
	for {
		cur := e.inFlight.Load()
		if cur >= int64(limit) {
			return false
		}
		if e.inFlight.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

// Release 释放一个在途名额。幂等减到 0 为止（防重复释放扣成负数）。
func (p *Pool) Release(uid string) {
	p.mu.RLock()
	e, ok := p.byUID[uid]
	if !ok {
		// 账号可能正被热重载暂存（ParkMany）：此时按 uid 查不到，但 inFlight 仍挂在原
		// entry 上，不在这里减一次就是永久泄漏——复活后该号一直满载、再不被选中，
		// 直到进程重启（审查 C3）。
		e, ok = p.parked[uid]
	}
	p.mu.RUnlock()
	if !ok {
		return
	}
	for {
		cur := e.inFlight.Load()
		if cur <= 0 {
			return
		}
		if e.inFlight.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

// SetRandomSource 仅供测试注入确定性随机源；生产代码不应调用。
// 注入源取 n∈[0,n) 后，pickWeighted 的抽签结果完全可预测。
func (p *Pool) SetRandomSource(fn func(n int64) int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.randInt64N = fn
}

// Add 加入账号；已存在则保留原状态、更新凭证（upsert 单账号，不影响其他账号）。
func (p *Pool) Add(a *auth.Auth) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.upsertLocked(a)
}

// AdoptVerified 用一份**已被上游求证**的凭证替换池内条目的凭证（W4-12 的求证入口）。
//
// 为什么不能靠 upsertLocked 的 expiry 比较（实测回归）：refresh 求证回来的凭据
// expiry 往往**更短**（池内 72h、刚换发的 1h），而换发的那一刻旧 RT 已被上游
// 轮换作废。按「谁 expiry 更晚谁新」判会把新凭据丢掉，池里留着已作废的 RT ——
// 该号下一次请求 12153，重导也救不回来（panel 的
// TestImportCockpitKeepsRotatedCredentialInMemoryWhenSaveFails 钉的就是这条）。
//
// 调用方契约：**只在「这份凭证刚被上游 refresh 求证过」时调用**。
// 磁盘扫描（SyncToDir）、普通 Add、热重载继续走 upsertLocked 的 expiry 比较 ——
// 那条路径的来源可能比内存旧，无条件替换会把刚刷新的令牌盖回去（W4-12 本体）。
//
// 条目状态（credits/冷却/disabled/战绩/分组/规则引用/在途计数）一概保留：只换 a。
// 返回值：true = 替换了池内已有条目；false = 池里没有（按常规入池，含 parked 复活）。
func (p *Pool) AdoptVerified(a *auth.Auth) bool {
	if a == nil || a.UID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[a.UID]
	if !ok {
		// 不在池里（新号，或正被热重载暂存）：走常规入池，parked 分支会原样接回
		// 禁用/暂停/分组等人工状态。
		p.upsertLocked(a)
		return false
	}
	e.a = a
	e.needAuth = false
	// 换凭证可能换了域：规则按「两域全命中」展开，必须重算（同 upsertLocked 的 C5）。
	p.recomputeRulesLocked()
	return true
}

// SyncToDir 用最新扫描结果对齐池：新账号加入、消失的账号剔除（状态保留）。
// 剔除结果持久化回 state.json，避免已删账号在下次启动时被 load() 复活。
func (p *Pool) SyncToDir(auths []*auth.Auth) {
	// 手动解锁（不用 defer）：落盘必须在**锁外**做（审查 C5-37），否则热重载剔除账号时
	// 的 fsync 会把选号一起堵住。所有提前 return 的路径自己解锁。
	p.mu.Lock()
	// 防「扫到 0 个账号 → 把整池剔光并立刻落盘」（review P0-4）：
	// filepath.Glob 对不存在的目录**不报错**，只返回空列表，于是 auth_dir 配错
	// 或 Docker 卷没挂上时，这里会把 credits/冷却/熔断计数/成本账本一次性清零，
	// 而且 saveLocked 当场写进 state.json —— 重启也找不回来。
	if len(auths) == 0 && len(p.byUID) > 0 {
		log.Printf("WARN: [pool] auth 目录扫描到 0 个账号，但池内有 %d 个 —— 疑似 auth_dir 配错/卷未挂载，跳过剔除以免清空状态", len(p.byUID))
		p.mu.Unlock()
		return
	}
	seen := make(map[string]bool, len(auths))
	for _, a := range auths {
		seen[a.UID] = true
		p.upsertLocked(a)
	}
	total := len(p.byUID)
	var missing []string
	for uid := range p.byUID {
		if !seen[uid] {
			missing = append(missing, uid)
		}
	}
	if len(missing) == 0 {
		p.mu.Unlock()
		return
	}
	// 大面积缺席走 parked 语义（审查 C5-39）：局部扫描失败（目录权限、临时 unlink、
	// glob 竞态、bind mount 抖动）此前会把缺席账号从 byUID **删除并落盘** ——
	// credits/冷却/熔断计数/成本账本永久丢失，且不走 parked，重启也捞不回来。
	// 判据：缺席超过池子一半。正常运维删号走的是面板 Remove/热重载 ParkMany
	// （panel/reload.go 有 N 轮确认），这里只兜「一次扫描就少一半」的异常形态。
	// parked 与 delete 一样不在 byUID 里（不会复活进池），但状态保留在
	// state.json 的 parked_accounts，文件回来时 upsertLocked 原样接回。
	parkInstead := len(missing)*2 > total
	// W4-13：真正被删除（而非暂存）的 uid 要同步摘掉等级事实，否则
	// model_tier.json 会永久保留这批已消失账号的 UIDType/模型黑名单（轮换导入场景下
	// 文件单调变大）。暂存的号不能摘：文件回来时要按原等级复活。
	var droppedTier []string
	for _, uid := range missing {
		e := p.byUID[uid]
		delete(p.byUID, uid)
		if !parkInstead {
			droppedTier = append(droppedTier, uid)
			continue
		}
		if len(p.parked) >= maxParked {
			// 暂存区满：这条实际是被丢弃（状态不再保留），等级事实同样没有保留意义。
			droppedTier = append(droppedTier, uid)
			log.Printf("WARN: [pool] 暂存区已满（%d 条），无法暂存缺席账号 uid=%s（状态丢弃）", maxParked, logfmt.UID8(uid))
			continue
		}
		if p.parked == nil {
			p.parked = map[string]*entry{}
		}
		p.parked[uid] = e
	}
	if parkInstead {
		log.Printf("WARN: [pool] 本轮扫描缺席 %d/%d 个账号（>50%%），按暂存处理以免丢失状态（疑似 auth_dir 扫描不完整）",
			len(missing), total)
	}
	p.dirty.Store(true)
	p.mu.Unlock()
	// 等级事实的落盘不参与 p.mu（dropTierUID 自己取锁 + 独立文件写），
	// 放在解锁后避免把 model_tier.json 的 IO 塞进池锁。
	p.dropTierUID(droppedTier...)
	_ = p.flushNowErr() // 热重载要「返回即已落盘」，但 IO 在锁外（审查 C5-37）
}

// Remove 从池中移除账号并立即落盘（管理面板用）。返回被移除账号的凭证
// （含 FilePath，供调用方删除 auth 文件）；uid 不存在返回 nil。
// 在途请求的 Release 对已删条目是 no-op，无需等待。
func (p *Pool) Remove(uid string) *auth.Auth {
	p.mu.Lock()
	e, ok := p.byUID[uid]
	if !ok {
		p.mu.Unlock()
		return nil
	}
	delete(p.byUID, uid)
	p.dirty.Store(true)
	p.mu.Unlock()
	// 摘掉等级事实里的残留（审查 C5-70）：账号都删了，UIDType[uid] 没有意义，
	// 留着只会让 model_tier.json 单调变大（轮换导入场景）。
	p.dropTierUID(uid)
	p.flushNow() // 面板「删除即落盘」的语义保留，但 IO 在锁外（审查 C5-37）
	return e.a
}

// RemoveMany 批量移除（一次落盘），返回实际移除的 uid。热重载用：逐个 Remove 会
// 触发 N 次全量 saveLocked（每轮扫描都要写一遍 state.json，账号多时明显）。
func (p *Pool) RemoveMany(uids []string) []string {
	if len(uids) == 0 {
		return nil
	}
	p.mu.Lock()
	removed := make([]string, 0, len(uids))
	for _, uid := range uids {
		if _, ok := p.byUID[uid]; !ok {
			continue
		}
		delete(p.byUID, uid)
		removed = append(removed, uid)
	}
	if len(removed) > 0 {
		p.dirty.Store(true)
	}
	p.mu.Unlock()
	// 等级事实同步摘除（审查 C5-70）：批量删除（热重载/轮换）时最需要，否则
	// model_tier.json 会永久保留这批已消失的 uid。
	p.dropTierUID(removed...)
	return removed
}

// InFlight 该账号当前在途请求数（热重载删除前的安全检查：在途时先不删）。
func (p *Pool) InFlight(uid string) int {
	p.mu.RLock()
	e, ok := p.byUID[uid]
	p.mu.RUnlock()
	if !ok || e == nil {
		return 0
	}
	return int(e.inFlight.Load())
}

// upsertLocked 更新或插入单个账号；已存在则只换凭证、保留 credits/cooling 状态。
// 调用方必须已持有 p.mu；Add 与 SyncToDir 共用此 upsert 逻辑。
func (p *Pool) upsertLocked(a *auth.Auth) {
	if e, ok := p.byUID[a.UID]; ok {
		// W4-12：合并而不是换指针。e.a 可能刚被 refresher **原地**刷新过
		// （refresh 改的是同一个 Auth 对象，不换指针），而 a 往往是磁盘扫描出的
		// 旧副本；直接 `e.a = a` 会把刚刷新的令牌盖回旧值 —— 下一次请求带着
		// 已失效的 token 打上游 → 401/12153 → 健康号被计死禁用。
		//
		// 判据与 auth.AdoptNewer 同口径：来源 token 非空、与内存不同、且 expiry
		// 更晚（或两边都无过期语义，典型是 API key 账号：此时没有「新旧」可比，
		// 调用方显式 Add 即视为要换）。只走 AccessTokenValue/ExpiresAtValue 两个
		// 单字段访问器，不在这里调 AdoptNewer —— 避免把 auth.mu 的临界区嵌进
		// 池锁（Reconcile 的注释记录过这个约束）。
		if e.a == nil {
			e.a = a
		} else if e.a != a {
			inTok, inExp := a.AccessTokenValue(), a.ExpiresAtValue()
			curTok, curExp := e.a.AccessTokenValue(), e.a.ExpiresAtValue()
			newer := inTok != "" && inTok != curTok && (inExp > curExp || (inExp == 0 && curExp == 0))
			if newer {
				e.a = a
			}
		}
		e.needAuth = false // 拿到真实凭证：解除占位标记（bug P1-3）
		// 换凭证可能换了域（占位期 realm 为空，规则按「两域全命中」展开）：必须重算，
		// 否则规则会越权放行或误拦（审查 C5）。
		p.recomputeRulesLocked()
		return
	}
	if e, ok := p.parked[a.UID]; ok {
		// 热重载移出过的号回来了：沿用原条目，人工设的禁用/暂停/分组不因文件挪开一阵就丢。
		delete(p.parked, a.UID)
		e.a = a
		e.needAuth = false
		p.byUID[a.UID] = e
		p.recomputeRulesLocked() // 同 C5：域可能变了
		p.dirty.Store(true)
		return
	}
	p.byUID[a.UID] = &entry{a: a}
}

// maxParked 暂存条目上限：外部脚本反复轮换大批账号时不让内存无界增长；满了就不再暂存（照旧删）。
const maxParked = 4096

// ParkMany 把账号移出池并暂存其状态（热重载用），只落盘一次；返回实际移出的 uid。
// 与 RemoveMany 的差别只在暂存：面板手动删除是「不要了」，热重载删除是「文件暂时不见了」。
func (p *Pool) ParkMany(uids []string) []string {
	p.mu.Lock()
	var removed []string
	for _, uid := range uids {
		e, ok := p.byUID[uid]
		if !ok {
			continue
		}
		delete(p.byUID, uid)
		if len(p.parked) < maxParked {
			if p.parked == nil {
				p.parked = map[string]*entry{}
			}
			p.parked[uid] = e
		}
		removed = append(removed, uid)
	}
	if len(removed) == 0 {
		p.mu.Unlock()
		return removed
	}
	p.dirty.Store(true)
	p.mu.Unlock()
	_ = p.flushNowErr() // 「返回即已落盘」的语义保留，IO 在锁外（审查 C5-37）
	return removed
}

// ReconcileResult Reconcile 对单个账号做了什么。
type ReconcileResult int

const (
	ReconcileUnchanged ReconcileResult = iota // 池里已有且磁盘上的令牌不比内存新
	ReconcileAdded                            // 新入池
	ReconcileUpdated                          // 池里已有，换上了磁盘上更新的令牌
)

// Reconcile 账号目录热重载的入池：新号加入；已在池的号只在磁盘令牌更新时原地更新
// （auth.AdoptNewer），**不换指针**——换指针会把刚刷新的令牌盖回磁盘上的旧值。
//
// 原地更新在 p.mu 之外做：auth 的锁不嵌在池锁里，不引入新的锁序。
func (p *Pool) Reconcile(a *auth.Auth) ReconcileResult {
	// 锁外 AdoptNewer + 回锁校验指针（审查 C5-40）：upsertLocked（SyncToDir / Add）
	// 可能在这段锁外时间里把 e.a 换成新指针，于是 AdoptNewer 的更新写到了孤儿对象上
	// 丢失 —— 磁盘上更新的令牌下一次请求又变回旧的。重试上限 3 次（每次都要真的
	// 发生一次换指针才会重试，实际最多 1-2 次）。
	for i := 0; i < 3; i++ {
		p.mu.Lock()
		e, ok := p.byUID[a.UID]
		if !ok {
			p.upsertLocked(a)
			p.mu.Unlock()
			return ReconcileAdded
		}
		cur := e.a
		p.mu.Unlock()
		updated := cur.AdoptNewer(a)
		p.mu.RLock()
		still := p.byUID[a.UID]
		same := still != nil && still.a == cur
		p.mu.RUnlock()
		if same {
			if updated {
			// 换上磁盘上更新的令牌（典型为面板重登）⇒ RT 链路重新被证明：撤掉
			// 「不可续期」与 12153 连坐计数。不清的话重登后的号会一直挂 renew_dead，
			// 还可能因此被保活排除在外，永远等不到那次能清它的 refresh（issue #370）。
			p.ClearSessionDead(a.UID)
				return ReconcileUpdated
			}
			return ReconcileUnchanged
		}
		// 指针被换掉了：这份更新可能落在孤儿上，重来一轮（对新指针重放 AdoptNewer）。
	}
	return ReconcileUnchanged
}

// Pick 返回 healthy 中积分最高的账号；无可用返回 nil。

// defaultBalanceWindow 窗口用量调度的缺省窗口（1h）。
const defaultBalanceWindow = time.Hour

// DefaultBalanceWindow 缺省窗口（1h）。main 侧给「配置没写」用。
func DefaultBalanceWindow() time.Duration { return defaultBalanceWindow }

// SetBalanceWindow 热改用量窗口；<=0 关停（缺省 1h，见 defaultBalanceWindow）。
func (p *Pool) SetBalanceWindow(d time.Duration) {
	p.mu.Lock()
	p.balanceWindow = d
	p.mu.Unlock()
}

// BalanceWindow 当前用量窗口（0 = 关停）。
func (p *Pool) BalanceWindow() time.Duration {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.balanceWindow
}
