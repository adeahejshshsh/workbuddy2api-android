// Package pool 账号池：单一状态机（健康/冷却/熔断/连败降权）+ 在途租约 + 最早到期优先/加权挑选 + state.json 持久化。
package pool

import (
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// degradeReason 连败降权（issue #114）写 reason 的固定文案：与冷却域的
// reason（"429 rate limit" / "waf 403 block" / "余额不足"）共用一个字段，
// 运维在 /status 一处即可看到「为什么被降权/冷却」，不新增台账字段。
const degradeReason = "consecutive failures"

type CoolKind int

const (
	// CoolHard 余额不足 → 冷却到次日 04:00（等签到恢复）。
	//
	// 审查 C5-89：CoolKind 的 0 值同时表示「未设置/无冷却」，与 CoolHard 不可区分 ——
	// 唯一的判据是 until.IsZero()（所有读路径都先看 until，再读 coolKind 做文案）。
	// 不能靠「加一个 CoolNone 常量」来修：coolKind 是 state.json 里的**持久化数值**，
	// 重新编号会让旧文件里的 0 变成另一种语义（需要数据迁移），风险大于收益。
	// 约定固化在此：**判「是否在冷却」一律看 until/breakerUntil/degradeUntil，
	// coolKind 只用于展示与 reviveCoolingLocked 的 CoolHard 判定**。
	CoolHard CoolKind = iota
	// CoolSoft 429 → 短冷却。
	CoolSoft
)

func (k CoolKind) String() string {
	switch k {
	case CoolHard:
		return "hard_credit"
	case CoolSoft:
		return "soft_rate"
	}
	return "unknown"
}

// TokenUsage 账号聊天请求的累计 token 用量摘要（不包含任何原始凭证）。
type TokenUsage struct {
	RequestCount        int64     `json:"request_count,omitempty"`
	UsageCount          int64     `json:"usage_count,omitempty"`
	PromptTokens        int64     `json:"prompt_tokens,omitempty"`
	CompletionTokens    int64     `json:"completion_tokens,omitempty"`
	TotalTokens         int64     `json:"total_tokens,omitempty"`
	LastLatencyMs       int64     `json:"last_latency_ms,omitempty"`
	LastTokensPerSecond *float64  `json:"last_tokens_per_second,omitempty"`
	LastUsedAt          time.Time `json:"last_used_at,omitempty"`
	LastModel           string    `json:"last_model,omitempty"`
}

// TokenUsageDelta 是一次聊天账号尝试的 usage 增量。
// 各 Has* 字段用于区分上游缺少字段与字段值确实为 0。
type TokenUsageDelta struct {
	Model               string
	HasPromptTokens     bool
	PromptTokens        int64
	HasCompletionTokens bool
	CompletionTokens    int64
	HasTotalTokens      bool
	TotalTokens         int64
	HasLatencyMs        bool
	LatencyMs           int64
	HasTokensPerSecond  bool
	TokensPerSecond     float64
}

// Status 单个账号对外暴露的状态（脱敏）。
type Status struct {
	UID      string `json:"uid"`
	Nickname string `json:"nickname,omitempty"`
	Remark   string `json:"remark,omitempty"` // 运维备注（上游 PR #178）
	Group    string `json:"group,omitempty"`  // 运维分组标签（空 = 未分组，issue #159）
	// Credits 当前**可用量**（不是余额快照）：禁用号一律 0，其余状态报真实余额。
	// 口径与「扣什么、什么时候扣」见 state.go 的 activeCredits。
	Credits      int64 `json:"credits"`
	CreditsTotal int64 `json:"credits_total,omitempty"` // 积分总额度（各套餐聚合）；0 = 未知（旧 state/查询失败）；禁用号同样归 0
	// CreditsRaw 原始快照（entry.credits 原值，**不是可用量**）：禁用号封号前最后一次
	// 成功刷新的余额就留在这里。
	//
	// 为什么两个字段并存（20261116，移植上游 eca5f30）：Credits 的语义是「当前可用量」，
	// 禁用号必须报 0 —— 否则面板顶部积分合计会把死钱算进可用额度。但真实值不能丢：
	// 运维据此判断「下一个该启用/复活谁」，面板 tooltip 也据此说明「死号里还压着多少」
	// （见 panel/app.js 的额度 tooltip）。两者都要，故分开。
	CreditsRaw int64 `json:"credits_raw,omitempty"`
	// DailyCreditSpent / DailyCreditLimit / DailyCreditCapped 每账号每日积分预算
	// （config pool.daily_credit_limit）。Spent = 当日累计实扣 usage.credit（跨模型
	// 求和，CST 自然日切日）；Limit = 配置值（0 = 未启用）；Capped = Limit > 0 且
	// Spent >= Limit——此时该号不参与选号（粘性路径解绑换号），次日 0 点恢复。
	// 不加 omitempty：零值也要显式出现，否则消费方分不清「0」与「这个网关没这个功能」。
	DailyCreditSpent  float64 `json:"daily_credit_spent"`
	DailyCreditLimit  float64 `json:"daily_credit_limit"`
	DailyCreditCapped bool    `json:"daily_credit_capped"`
	// LatencyEWMA 账号级 TTFB 指数加权移动平均（毫秒，仅流式观测；0 = 无样本）。
	// 选号用它做**乘性**降权（见 latency.go），这里透出来只为排障时能验证
	// 「慢号是不是真被压权了」。
	LatencyEWMA int64 `json:"latency_ewma,omitempty"`
	// ReserveBlocked 是否因「保留积分」停牌（余额已知且 <= 阈值）：账号仍在池中、
	// 照常签到/旅行，充值后自动恢复。
	ReserveBlocked bool `json:"reserve_blocked,omitempty"`
	// ReserveThreshold 该号当前生效的保留积分阈值（uid 覆盖 > 域 > 全局；0 = 不拦）。
	// 与 Priority/Share 同款自证字段：uid 打错时这里不会等于配置值。
	ReserveThreshold int64 `json:"reserve_threshold,omitempty"`
	// Priority / Share 账号级路由偏好（issue #62，config 的 account_priority /
	// account_share），0 = 未配置。透出来是为了让配置能自证生效：uid 打错时这里恒 0。
	Priority int     `json:"priority,omitempty"`
	Share    float64 `json:"share,omitempty"`
	// RenewDead 上游已判死 refresh token、access token 仍有效（chat 还能用）。
	// 与 session_dead_fails 的差别是「还有救没救」：那个还能靠重登/重试恢复，
	// 这个从置位起就只剩 access token 的自然寿命，到期即断服（issue #296）。
	RenewDead bool `json:"renew_dead,omitempty"`
	// RenewDeadKind 判死种类（revoked / expired / invalid_grant / 12153 / gateway401 /
	// unknown，见 upstream.RefreshDeadKind）。运维据此区分「等窗口过了重登就行」与
	// 「这个号彻底废了」（issue #370）。
	RenewDeadKind string `json:"renew_dead_kind,omitempty"`
	// AccessExpires access token 到期时刻（零值 = 未知）。RenewDead 时它就是断服时刻，
	// 面板据此倒计时——「还剩 15 天且救不回来」与「还剩 15 天且能自动续」是两种决策。
	AccessExpires time.Time `json:"access_expires,omitempty"`
	// AuthState 机器可读的认证状态，给监控/告警/面板共用，避免各处再解析 reason 文案：
	//   ok           正常
	//   renew_dead   RT 已被上游吊销，AT 仍有效（chat 可用，到期即断）
	//   session_dead 已出现 401/12153 但未到禁用阈值（待重登，仍可能被调度）
	//   reauth       已因登录态失效被禁用，需人工重新登录
	//   restricted   上游封禁/风控（11140、unusual activity、违规文书），重登无用
	//   disabled     其它原因被禁用（人工/未知）
	AuthState string `json:"auth_state"`
	// CreditsExpiring / CreditsEarliestExpiry / CreditsEarliestRemaining 描述当前积分中
	// 的到期压力。CreditsExpiring 是配置窗口内的剩余积分；后两者是全部未来到期批次中
	// 最早的一批及其剩余量，供 WorkDaddy 同口径的“最早到期优先”路由使用。
	CreditsExpiring          int64     `json:"credits_expiring,omitempty"`
	CreditsEarliestExpiry    time.Time `json:"credits_earliest_expiry,omitempty"`
	CreditsEarliestRemaining int64     `json:"credits_earliest_remaining,omitempty"`
	Cooling                  bool      `json:"cooling"`
	CoolKind                 string    `json:"cool_kind,omitempty"`
	CoolRemaining            int64     `json:"cool_remaining_sec,omitempty"`
	Until                    time.Time `json:"until,omitempty"`
	Reason                   string    `json:"reason,omitempty"`
	SoftStreak               int       `json:"soft_streak,omitempty"` // 连续软冷却次数（指数退避指数，见 entry.softStreak）
	// RateLimitedModels 当前仍在限额的模型列表（issue #36 限额台账）。
	// 仅「带解析时间 6004」触发的模型级独立冷却（modelCooldowns 未到期条目）时非空，
	// 每模型一行；运维据此看到"账号 A 的模型 X 还在限额中，预计 Z 时间恢复"。到期即消失（零回归）。
	RateLimitedModels []RateLimitedModel `json:"rate_limited_models,omitempty"`
	// Realm 账号域（cn/global，auth.Realm() 计算值；含 global.enabled 开关闸）。
	// 供面板/状态接口按域分组展示。
	Realm string `json:"realm,omitempty"`
	// Domain 凭证签发主机（auth 文件里的 domain 原值，如 www.codebuddy.cn /
	// www.workbuddy.cn / www.workbuddy.ai）。
	// 为什么单独给：同一 realm 下有多个签发方，上游清退是按签发方整批扫的
	// （#296：cn 域 23 个 codebuddy.cn 号被清 21，同形态的 workbuddy.cn 号全活）。
	// 出事时要能按签发方分组看「哪一批没了」，不能靠 realm 分组。
	Domain string `json:"domain,omitempty"`
	// Enterprise 企业版账号（auth.EnterpriseID 非空，计算值不落盘）。
	// 企业版无个人成长体系（签到/成长任务/连登/旅行/夜猫子 上游均拒），
	// 面板据此隐藏对应按钮；选号、保活、额度展示不受影响。
	Enterprise bool `json:"enterprise,omitempty"`
	// EnterpriseSession 令牌里带 token_source=enterprise_switch（签发渠道是「企业切换」）。
	//
	// **纯观测字段，不参与任何判定**，UI 也不展示。曾经拿它当「不能跑成长任务」的
	// 依据，那是错的：2026-11-29 对带该字段的 CN 个人号实测上游 accept → `{"ok":true}`、
	// claim → `already_claimed`，上游完全正常受理。令牌签发渠道不等于账号类型，
	// 账号类型只看 IsEnterprise（enterpriseId / accountType / 人工 override）。
	// 留着只为排障时能一眼看出「这个号的令牌是怎么来的」。
	EnterpriseSession bool `json:"enterprise_session,omitempty"`
	// EnterpriseOverride 人工覆盖值（"" / enterprise / personal）；面板据此显示
	// 「自动判定 / 强制企业 / 强制个人」，避免用户看不出当前是哪种。
	EnterpriseOverride string `json:"enterprise_override,omitempty"`
	Disabled           bool   `json:"disabled"`
	// SessionDeadFails 连续 12153 / 网关 401（ErrSessionDead）计数，即「离禁用还差
	// 几次」的进度。运维据此判断某号是刚踩一次抖动还是真在往禁用走。
	SessionDeadFails int `json:"session_dead_fails,omitempty"`
	// NeedAuth 快照恢复出的占位条目（只有 UID、没有凭证）。这类号永远选不到，
	// 但此前不透出，导致 503 提示把它算成「本域健康号」（报告 #6）。
	NeedAuth bool `json:"need_auth,omitempty"`
	// APIKey 静态 API Key 账号（accessToken 以 ck_/pt_ 开头）：与 Enterprise 同类，
	// 无个人成长体系，额度走企业口径；面板据此隐藏签到/任务按钮并打标签。
	APIKey         bool   `json:"api_key,omitempty"`
	DisabledReason string `json:"disabled_reason,omitempty"` // 仅 disabled 账号：禁用原因（运维可见）
	// DisabledAt 禁用时刻（RFC3339；零值省略）。补上「何时」这一维：
	// 只看原因分不清「刚被禁」和「禁了一周没人管」，而两者处置优先级差很远。
	DisabledAt string `json:"disabled_at,omitempty"`
	// Paused 暂停选号：退出选号候选（与 disabled 一样不参与选号），但**照常参与**
	// 签到 / 活跃上报 / 保活 / 余额刷新四类保号任务。与 disabled 正交——disabled 是
	// 「授权/session 终态，需人工 revive」，paused 是「运维临时让位」（多号轮换场景），
	// 账号本身健康，只是暂不接流量。
	Paused          bool      `json:"paused,omitempty"`
	SuccessCount    int64     `json:"success_count,omitempty"`
	ErrTotal        int64     `json:"err_total,omitempty"`
	LastSuccessTime time.Time `json:"last_success,omitempty"`
	LastErrTime     time.Time `json:"last_err,omitempty"`
	// CheckinDone 本地今日已签到（签到成功或上游"今天已签到"幂等拒绝均算）。
	// global 域账号无签到体系，恒为 false。面板签到按钮据此显示 签到/已签。
	CheckinDone bool       `json:"checkin_done,omitempty"`
	TokenUsage  TokenUsage `json:"token_usage,omitempty"`
	// ModelCosts 每模型实测成本台账（P1-anti-monopoly 可观测性）：运维据此自查
	//「为什么总选它」——tier 0（免费）垄断 / tier 2 单价排序一眼可见。
	// 仅 modelCostTTL 内的有效观测，每模型一行（cost_per_1k + last_seen +
	// samples）；无观测/全部过期 → nil（tier 1 未知层）。
	ModelCosts []ModelCostStatus `json:"model_costs,omitempty"`
	// ConsecutiveFails 连续失败计数（连败降权用，见 entry.consecutiveFails）。
	// 零值也透出（运维口径：与 err_total/session_dead_fails 一致，零值缺失会让人
	// 误以为"没记录"，实际是零值被 omitempty 省略）。
	ConsecutiveFails int       `json:"consecutive_fails"`
	DegradeUntil     time.Time `json:"degrade_until,omitempty"` // 连败降权截止（非零且未过 = 降权中）
	// 运行态（不持久化）：在途请求数 + 熔断器状态。
	InFlight int `json:"in_flight"`
	// InFlightMax 单账号在途上限（按 realm 分档，见 inFlightLimit）。0/负 = 不限。
	InFlightMax  int       `json:"in_flight_max"`
	BreakerFails int       `json:"breaker_fails"`
	BreakerUntil time.Time `json:"breaker_until,omitempty"`
}

// ModelCostStatus 单个 (账号, 模型) 的成本台账行（P1-anti-monopoly 可观测性）。
// tier 不单独落字段：cost_per_1k ≤ 0 即 tier 0（免费），> 0 即 tier 2（收费），
// 无观测即 tier 1——由调用方/面板按值推出，避免双表示漂移。
type ModelCostStatus struct {
	Model string `json:"model"`
	// CostPer1k 实测每千 token 单价（EMA 平滑值）。≤0 = 实测免费（tier 0）。
	CostPer1k float64 `json:"cost_per_1k"`
	// LastSeen 最近一次观测时刻（过期即从台账消失，同 modelCostTTL 口径）。
	LastSeen time.Time `json:"last_seen"`
	// Samples 累计观测次数（EMA 收敛度参考）。
	Samples int `json:"samples,omitempty"`
}

// RateLimitedModel 单个被限流模型的台账行（issue #36）。
type RateLimitedModel struct {
	Model string `json:"model"`
	// Kind 区分限流与模型不可用：6004 是 rate_limit，11102 是 model_unavailable。
	Kind string `json:"kind"`
	// Until 冷却到期时刻 = 该模型的独立冷却截止（modelCooldowns[m].Until，截断后），
	// 多模型限流时不再等于 Status.Until（账号级）。
	Until time.Time `json:"until,omitempty"`
	// ResetAt 上游「将在 … 重置」的原始墙钟（未经 soft_rate_max 截断）；
	// 截断后 Until==ResetAt 时省略 ResetAt 让台账自然减少一列。
	ResetAt time.Time `json:"reset_at,omitempty"`
	// Reason 触发原因（运维可读文案）。
	Reason string `json:"reason,omitempty"`
	// AuditOnly 为 true 表示这条只是**记账**，不参与选号（无重置时间的 6004）。
	// 前端据此显示「仅记录，不参与选号」，避免把「路由仍会选它」误读成「被挡住」。
	AuditOnly bool `json:"audit_only,omitempty"`
}

// modelCooldown 单个 (账号, 模型) 的模型级独立冷却记录。
// 承载两种「该模型在此账号上不可用」语义：
//   - 6004 模型级限流：Until 对齐上游重置墙钟；ResetAt 记录权威恢复时刻。
//   - 11102 该后端无此模型：Until 为指数退避 TTL（2m 起、封顶 10m）；Hits 记录
//     累计命中次数驱动退避（6004 无 hits 概念，Hits 恒 0）。
type modelCooldown struct {
	// Until 该模型的冷却截止（6004：now+min(resetAt-now, soft_rate_max)；11102：now+退避 TTL）。
	Until time.Time
	// ResetAt 上游「将在 … 重置」的原始墙钟（未经 soft_rate_max 截断）。
	// 与 Until 的区别同：Until 可能截断，ResetAt 是上游权威恢复时刻。
	// 11102 无重置文案，ResetAt 恒零值。
	ResetAt time.Time
	// Reason 触发原因（透出运维可读文案，同 Status.Reason）。
	Reason string
	// Hits 11102 负缓存的累计命中次数（驱动指数退避）。6004 条目 Hits 恒 0。
	Hits int
	// AuditOnly 为 true 时仅用于状态展示（例如无重置时间的 6004），
	// healthyForModel 与 modelExempt 必须忽略它，避免改变选号行为。
	AuditOnly bool
	// PrunedAt 该条目**过期被清成墓碑**的时刻（审查 C5-30）。运行态、不持久化。
	//
	// 墓碑（Until 已过期但 Hits > 0，只留退避计数）必须有保质期：原先 prune 把过期
	// 条目改写成 `modelCooldown{Hits: mc.Hits}` 且**不留任何时间戳**，下一次 prune
	// 又命中同一分支写回同一结构 —— 每个用过的 (号, 模型) 永久占一条内存，
	// 与「防止 map 无限膨胀」的注释正好相反。有了 PrunedAt，超过
	// modelBlockTombstoneTTL 的墓碑连 Hits 一起删（退避历史过期，重新学是可接受的）。
	PrunedAt time.Time
}

// modelBlockTombstoneTTL 过期模型冷却「墓碑」的保留时长（审查 C5-30）。
// 取 24h：11102 的 6h→12h→24h 退避跨度就是一天，一天内再撞同一模型必须记得
// 之前的命中次数；超过一天没有任何新命中，说明该组合已经不用了，历史可以丢。
const modelBlockTombstoneTTL = 24 * time.Hour

// modelCostTTL 成本观测的有效期。取 6 小时：既覆盖"夜间免费"这类时段性优惠的
// 单次会话，又不至于让昨天的价格决定今天的选择——过期的免费观测若永久有效，
// 白天会把已开始收费的号继续当成免费。
const modelCostTTL = 6 * time.Hour

// modelCostEntry 运行时成本账本（持久化镜像 stateModelCost 与其字段一一对应）。
type modelCostEntry struct {
	CostPer1k float64
	LastSeen  time.Time
	Samples   int
	// WinStart/WinTokens 用量窗口起点与该窗口内累计消费的 token（issue #112 窗口用量
	// 调度）。**不持久化**（持久化走 stateModelCost，字段不镜像过来）：重启后窗口
	// 重新起算，与 lastUsed/usedSeq 同口径 —— 路由运行态不跨进程，避免拿旧窗口
	// 惩罚一个刚重启的池子。
	WinStart  time.Time
	WinTokens int64
}
type entry struct {
	a            *auth.Auth
	credits      int64
	creditsTotal int64 // 积分总额度（UserResource 聚合；0 = 未知）
	// dailySpent / dailyDay 账号当日累计实扣积分（跨模型求和）与该计数所属的上游
	// 自然日（cst.Day，形如 2026-12-09）。只有 NoteModelCost 写（持 p.mu），读侧
	// 只比较日期字符串——跨天就当 0，不在这里做清零写操作。持久化
	// （stateAccount.DailyCreditSpent/Day）：重启后当天已用不归零，否则重启即绕过预算。
	dailySpent float64
	dailyDay   string
	// creditsKnown 余额是否**曾经被权威接口确认过**（审查 C5-10）。
	//
	// reserveBlocked 原先用 `creditsTotal > 0` 当「余额已知」的代理判据，于是
	// creditsTotal == 0 的两类号永远不保底：①免费号（total 真的为 0）；
	// ②余额接口长期失败/从未成功、credits 停在 0 的号 —— 它们的 credits <= 阈值
	// 恒成立，但判据第一项就把整条规则短路了，保留积分形同虚设，可以被打穿。
	//
	// 现在把「已知」与「total 的数值」解耦：任何权威余额写入（SetCreditsDetailed /
	// ReenableIfCredits）都置 true，即使 total == 0。旧 state.json 没有该字段时
	// 恢复为 false，reserveBlocked 仍按 total > 0 兜底 → 与旧行为逐字节一致（零回归）。
	creditsKnown bool
	// creditsExpiring 配置窗口内即将过期的可用积分子集，是 credits 的一部分。
	// creditsEarliestExpiry / creditsEarliestRemaining 是全部未来到期批次中的最早一批；
	// 两者均由签到/余额刷新更新，供 earliest-expiry 路由和状态观测使用。
	// needAuth 快照恢复出的占位条目（无凭证），见 healthy()（bug P1-3）。
	needAuth bool

	creditsExpiring int64
	// creditFrac 不足 1 分的扣费余数（bug B6）：上游 credit 常是 0.02~0.34 量级，
	// 此前 int64(credit+0.5) 直接抹零 → 余额只增不减，credit_floor 判据迟迟不触发。
	// 这里累加余数，攒够 1 分再扣。
	creditFrac               float64
	creditsEarliestExpiry    time.Time
	creditsEarliestRemaining int64
	successCount             int64      // 累计成功
	errTotal                 int64      // 累计错误（供成功率权重 successRate = successCount/(successCount+errTotal)，不清零）
	lastErr                  time.Time  // 最近一次错误时间
	lastSuccess              time.Time  // 最近一次成功时间
	tokenUsage               TokenUsage // 聊天请求 token 用量摘要（持久化）
	// remark 运维备注（上游 PR #178）：纯本地标注，不参与选号/路由/上游请求。
	// 持久化在 state.json，跨重启保留。
	remark string
	// group 运维自定义分组标签（面板手填，issue #159）。纯管理维度：不参与选号 /
	// 计费 / 鉴权，只用于面板按组筛选与组内批量操作。空 = 未分组。持久化（state.json）。
	group string
	// 模型规则（面板「模型规则」页）：一批模型的黑/白名单，挂到账号上即刻影响选号。
	// ruleIDs 是持久化的引用（落 state.json）；*Deny/*Allow 是 recomputeRulesLocked
	// 从规则本体展开的运行态集合，读时无需再查规则表。
	ruleIDs      []string
	ruleDeny     map[string]struct{}
	ruleDenyLow  map[string]int64 // 带积分线的黑名单：model → 积分线（低于它才拦）
	ruleAllow    map[string]struct{}
	ruleHasAllow bool
	// lastCheckinDay 最近一次签到成功的本地日期（"2006-01-02"）。签到成功与上游
	// 幂等拒绝（"今天已签到"）都算；statusOf 据此输出 CheckinDone 供面板按钮显示
	// 签到/已签。持久化：跨重启不丢当日状态。
	lastCheckinDay string
	coolKind       CoolKind
	until          time.Time // 冷却截止（即时冷却：CoolSoft 429 / CoolHard 余额耗尽）
	disabled       bool
	// paused 暂停选号：与 disabled 正交。置位后退出选号候选（healthy 判否），
	// 但保号任务遍历只按 Disabled 过滤，故 paused 号天然继续参与签到 / 活跃上报 /
	// 保活 / 余额刷新。持久化（state.json），跨重启不丢。
	paused bool
	reason string
	// disabledAt 禁用时刻（零值 = 未禁用）。与 reason 配对：运维需要知道
	// 「什么时候被禁的」——同样一句 401，是刚刚发生还是挂了一周，处置完全不同。
	disabledAt time.Time
	lastUsed   time.Time // 最近被选中时刻（防并发撞号）
	// usedSeq 单调递增的选中序号：每次被 pick 选中时取 p.pickSeq 自增值。
	// Windows 等平台 time.Now() 精度有限（~0.5ms），高并发/快速连续选号时多个
	// 账号 lastUsed 完全相等，基于 wall-clock 的 LRU/防惊群判定失效。
	// usedSeq 提供严格全序，与时间精度无关。运行态，不持久化。
	usedSeq uint64
	// latencyEWMA / hasLatency 账号级 TTFB（首字节等待）指数加权移动平均，运行态不持久化。
	//
	// 为什么需要（2026-11-27 实测）：选号此前完全不看延迟 —— 两个号 82%/59% 的请求首字节
	// >4s（均值 8.6s / 6.6s），却因为余额项权重高而拿到最多流量；两个 0% 慢的号只分到
	// 零星请求，整体 tok/s 被慢号拖到 34。
	//
	// 为什么用 EWMA 而不是累计平均：weightOfScaled 里删掉的「成功率 ×3」因子正是死在这个
	// 坑上（errTotal 终身累计 ⇒ 早期出错的号被永久压权、永不恢复）。EWMA 只记近期表现，
	// 账号变快后权重会自己爬回来。alpha=0.3 时约 10 个样本就把旧值权重压到 3% 以下。
	//
	// 仅流式请求喂入：非流式的「TTFB」实为全部生成耗时，与首字节渲染不同量纲。
	latencyEWMA float64 // 毫秒；hasLatency=false 时无意义
	hasLatency  bool
	// breakerUntil / fails / retryCount 为熔断器运行态（不持久化）。
	// fails 是唯一的"连续失败"计数器：任何错误喂入，达到 breakerThreshold 触发熔断（指数退避），
	// 跨入口累计，成功/熔断/统一复活时清零（保留 retryCount 驱动退避指数）。
	breakerUntil time.Time // 熔断截止（指数退避）
	fails        int       // 连续失败计数（熔断用，唯一权威）
	retryCount   int       // 已熔断次数（指数退避的指数）
	// softStreak 连续软冷却次数（CoolSoft），独立于熔断器 fails 的**冷却域**计数器：
	// fails 会被熔断触发清零、且被 hard 冷却与 NoteError 污染，无法表达"连续软限流"。
	// 重置点只有两处（都是账号被证明恢复的时刻）：NoteSuccess、reviveCoolingLocked。
	// 持久化（stateAccount.SoftStreak）：重启后软限流仍在退避，不因重启回到基数。
	softStreak int
	// modelCooldowns 6004 模型级 limit 的**独立**冷却表：model → 该模型的冷却截止/重置。
	// 与 until（全账号级）正交：6004 只写本表、不写 until，因此多个模型同时 6004 时
	// 各自独立计时，互不覆盖（A 触发后 B 再触发，A 的冷却截止不被 B 覆盖——这是
	// 单 until 字段做不到的）。仅 6004 触发时记录；空 map = 无模型级限流（不豁免）。
	// 运行态语义（不持久化）：重启清零，退化为仅账号级 until 冷却的现状。
	modelCooldowns map[string]modelCooldown

	// modelOff 手动关闭的「(账号, 模型)」组合（稀疏：只为"被关掉"的组合建条目）。
	// 与 modelCooldowns 的区别：那是**上游触发、临时**（过期自动删）；这是**运维触发、
	// 永久**（仅手动解）。手动优先 —— 见 toggle.go 的说明。
	// 持久化：stateAccount.ModelOff，重启不丢（运维意图不该被重启抹掉）。
	modelOff map[string]modelOff
	// sessionDeadFails 连续 12153（ErrSessionDead）计数。12153 在真实环境会被临时性触发
	// （网络抖动/上游闪断/refresh 竞态），一次失败就永久禁用太粗暴——连续达到阈值才判死。
	// 持久化（stateAccount.SessionDeadFails）：上游持续 session dead 时重启归零会导致
	// 重学（再吃 2 次失败才禁用，期间每次都白打一轮上游）；清零点（refresh/chat 成功、
	// 手工复活）同样落盘，重启后不残留旧计数。
	sessionDeadFails int
	// renewDead 上游已判死 refresh token、但 access token 还没过期（chat 仍 200）。
	// 与 sessionDeadFails 正交：那个是「AT 也废了、离禁用还差几次」，这个是「还能用但
	// 再也续不上」——access token 到期即断服，期间没有任何自动续期路径（issue #296）。
	// 运行态不持久化：重启后下一轮余额刷新（5m）会重新置位，为此改 state 结构不值。
	renewDead bool
	// renewDeadKind 判死的种类（upstream.RefreshDeadKind：revoked / expired /
	// invalid_grant / 12153 / gateway401 / unknown）。运维据此区分「等窗口过了重登就行」
	// 与「这个号彻底废了」（issue #370）。与 renewDead 同生命周期（均为运行态）。
	renewDeadKind string
	// consecutiveFails 连续失败计数（连败降权，issue #114）——「不知道原因的兜底」：
	// 覆盖 ErrClient（未知 4xx）与传输层失败（连不上上游）这类 applyErrorPolicy
	// default 分支不罚号的形态。与 sessionDeadFails 同构但独立计数：12153 的终态
	// 是 Disable，这里的终态是临时出池（degradeUntil）。清零点：NoteSuccess。
	// 持久化（stateAccount.ConsecutiveFails + DegradeUntil）：restart 归零会让
	// 「上游持续故障 + 频繁重启」的组合重新学满 5 次；degradeUntil 持久化让降权期
	// 重启不失忆（与 breakerUntil 同口径）。
	consecutiveFails int
	// degradeUntil 连败降权截止：非零且未到期时该账号不参与 normal 选号（临时
	// 出池）。与冷却/熔断**取更长者不叠加**（healthy 判定是并列或门，任一截止
	// 未到期即不可选，生效的一定是最远者），到期自动回池，无需显式复位。
	degradeUntil time.Time
	// modelCost 实测扣费账本：model → 观测。由每次成功请求的 usage.credit
	// 折算而来（上游没有"按模型的用量"接口，只能实测）。选号时据此把「该模型上
	// 免费/便宜的号」排在前面（pick 的 costTier 硬分层）。
	// 持久化（stateAccount.ModelCosts，P1-anti-monopoly）：重启后成本知识保留；
	// 落盘/恢复按 modelCostTTL 惰性过滤，陈旧观测不复活。
	modelCost map[string]modelCostEntry
	// inFlight 单账号在途请求数（运行态，不持久化）。用 atomic 避免 Pick 热路径拿写锁。
	inFlight atomic.Int64
	// lastPrune 上次惰性清理 modelCooldowns / modelCost 的时刻（审查 C5-19）。
	// 运行态、不持久化：重启后零值 → 首次 pick 立即清一次，行为与旧版一致。
	// 为什么需要它：清理原先在 pick 的候选循环里**每候选每次都跑**，是写锁内
	// O(候选数 × 每号模型数)；而清理只是回收内存，读侧本来就会按 Until/LastSeen
	// 自判过期 —— 30s 一次足够，不必占用选号热路径。
	lastPrune time.Time
}

// pruneInterval 惰性清理的最小间隔（审查 C5-19）。30s 是「内存回收及时性」与
// 「写锁内扫描成本」的折中：单号模型数通常 < 20，30s 一次摊到每次 pick 上
// 可忽略，而 tombstone/过期观测最多多留半分钟。
const pruneInterval = 30 * time.Second

// pruneDue 报告该号是否到了惰性清理的时间（审查 C5-19）。调用方须持 p.mu 写锁。
func (e *entry) pruneDue(now time.Time) bool {
	return e.lastPrune.IsZero() || now.Sub(e.lastPrune) >= pruneInterval
}

// modelCostOf 返回该账号在指定 model 上的有效成本观测；无观测或观测过期返回 ok=false。
func (e *entry) modelCostOf(model string, now time.Time) (modelCostEntry, bool) {
	if model == "" || len(e.modelCost) == 0 {
		return modelCostEntry{}, false
	}
	mc, ok := e.modelCost[model]
	if !ok {
		return modelCostEntry{}, false
	}
	if mc.LastSeen.IsZero() || now.Sub(mc.LastSeen) > modelCostTTL {
		return modelCostEntry{}, false // 过期：时段性优惠（夜间免费）不得跨时段生效
	}
	// 时间戳在**未来**也视为过期（审查 C5-32）：时钟回拨或并发写入会让
	// LastSeen 落在 now 之后，now.Sub(LastSeen) 为负 → 上面那条永不过期，
	// 陈旧单价长期生效、把选号的成本分层带偏。给 5 分钟容差（正常并发写只差微秒级），
	// 超出即当脏数据丢弃，让下一次实测重新学习。
	if mc.LastSeen.After(now.Add(5 * time.Minute)) {
		return modelCostEntry{}, false
	}
	return mc, true
}

// observedChargedModel 报告该号在有效期内是否**实测过收费模型**（cost > 0）。
//
// 用途（审查 C5-01 / C5-02）：无模型上下文的路径（PickByUID 粘性直取、AvailableUIDs）
// 不知道这一单要调哪个模型，没法用「该模型是否收费」判保底。判据换成
// 「这个号有没有在收费模型上真花过钱」：
//   - 有过 → 它是**消耗型**账号，触底后继续派单就是继续打穿上游余额（402 后硬冷却，
//     代价远大于一次换号）；
//   - 从未观测到收费（纯免费号 / 新号 / 观测已过期）→ 不拦：保底的目的正是
//     「把余额留给免费模型」，对免费号拦单等于把可用号变成不可用号。
//
// 与 modelCostOf 同 TTL 口径（modelCostTTL），过期观测不参与判定。
// 调用方须持 p.mu。
func (e *entry) observedChargedModel(now time.Time) bool {
	for _, mc := range e.modelCost {
		if mc.LastSeen.IsZero() || now.Sub(mc.LastSeen) > modelCostTTL {
			continue // 过期观测：不得让昨天的高价模型决定今天的保底判定
		}
		if mc.CostPer1k > 0 {
			return true
		}
	}
	return false
}

// healthy 报告账号当前是否可选（未禁用、未处于任一冷却/熔断/连败降权期）。
// 连败降权与冷却/熔断同入本判定（取更长者不叠加：三个截止是并列的或门，
// 只要任一未到期即不可选，天然「并存取更远者」——不需要显式比较长短）。
// needAuth 条目是否是「快照恢复出来的占位」——只有 UID、没有凭证（bug P1-3）。
//
// 为什么用一个显式标记而不是"看凭证是否为空"：空凭证在其它路径上有合法含义
// （手工构造、刷新中），用标记能精确只影响快照恢复这一条链路。
//
// 背景：Redis 快照恢复时每个账号先塞一个只带 UID 的占位 auth.Auth，
// 正常情况下 SyncToDir 会用真实凭证覆盖；但 SyncToDir 在「扫到 0 个账号」时
// 直接 return（防清空状态），占位对象就被永久留在池里：healthy 为真、credits/冷却
// 都在 → 被 pick 选中 → NeedsRefresh 因 ExpiresAt=0 恒真 → RefreshToken 报
// no refreshToken → 熔断+轮转。表现为「面板显示 20 个号、每次请求全 503，
// 日志全是 no refreshToken」。
// healthy 账号级健康（模型无关口径）。
//
// review #10 指出它不看 modelOff：确实不看，也不该看 —— 「哪些模型被手动关掉」是
// 模型维度的信息，而本函数回答的是「这个号还能不能接活」。真正决定某次请求能不能
// 落到该号的是 healthyForModel（选号主路径都走它，且它先判 modelOffed）。若把
// 「关了某个模型」当成账号不健康，会让 /healthz、AvailableUIDs 在只关一个模型时
// 就报「无可用账号」，比现状更糟。全部模型都被关掉这种极端情形，选号会自然落到
// 空候选 → 503 + model_unavailable，语义正确。
func (e *entry) healthy(now time.Time) bool {
	if e.disabled || e.paused {
		return false
	}
	if e.needAuth {
		return false // 占位条目（无凭证）不参与路由/计数（bug P1-3）
	}
	if !e.until.IsZero() && now.Before(e.until) {
		return false
	}
	if !e.breakerUntil.IsZero() && now.Before(e.breakerUntil) {
		return false
	}
	if !e.degradeUntil.IsZero() && now.Before(e.degradeUntil) {
		return false
	}
	return true
}

// modelExempt 报告账号是否处于「6004 模型级软冷却」形态：存在任一有效的 6004
// 模型级冷却（modelCooldowns 非空），且尚未禁用、未熔断、未降权。
// 此形态下账号仅对限流中的模型不可用，对其他模型仍可选（issue #31）。
// 调用方负责 now 与冷却有效性的判断（本方法只看形态，不看冷却是否已过期）。
//
// 审查 C5-33：生产代码里**没有任何调用点**（可服务性只看 healthy()，见
// ServableForRealm 的注释），现在只有单测拿它做语义断言。三处注释互相解释一个
// 不存在于生产路径的分支，读起来像是探活真的用了它 —— 保留函数（单测在用）但
// 明确标注「仅测试/语义探针」，避免后来者据此推断探活口径。
//
//nolint:unused // 仅由单测调用，保留为语义探针（见上）
func (e *entry) modelExempt() bool {
	if e.disabled || e.paused || !e.until.IsZero() || !e.degradeUntil.IsZero() || !e.breakerUntil.IsZero() {
		return false
	}
	for _, mc := range e.modelCooldowns {
		if !mc.AuditOnly && !mc.Until.IsZero() {
			return true
		}
	}
	return false
}

// modelCooled 报告账号对指定 model 是否正处 6004 模型级冷却（该模型的独立冷却未过期）。
// 空 reqModel / 未记录 → false（不因模型级维度限制账号）。
func (e *entry) modelCooled(now time.Time, reqModel string) bool {
	if reqModel == "" {
		return false
	}
	mc, ok := e.modelCooldowns[reqModel]
	if !ok || mc.AuditOnly {
		return false
	}
	return !mc.Until.IsZero() && now.Before(mc.Until)
}

// healthyForModel 报告账号对指定 model 是否可选（含 6004 模型级独立冷却判定）：
//   - disabled → 永不可选（最高优先级）；
//   - 该模型正处 6004 独立冷却（modelCooldowns[reqModel] 未过期）→ 不可选
//     （多模型限流时各自独立，互不影响）；
//   - 否则 → 回落到账号级 healthy（until/breakerUntil 维度）。
//
// 对比旧实现（softRateModel 单字段豁免"仅锁一个模型、其他豁免"），新语义天然支持
// 任意多个模型同时限流：被 B 限流的账号对 A 请求仍可选（A 不在 modelCooldowns 拦截
// 且账号级 healthy 成立）。空 reqModel / 未记录模型 → 等价 healthy。
func (e *entry) healthyForModel(now time.Time, reqModel string) bool {
	if e.disabled || e.paused {
		return false
	}
	// 手动关闭优先于一切自动机制（运维意图）：手动关掉的组合，即使 11102/6004 冷却
	// 到期也不能恢复使用 —— 否则"我关了它，一次自动恢复又开了"会让人无法信任这个开关。
	// 放在最前：早于账号级冷却判断，语义上"这组合本就不该被用"比"暂时冷却"更强。
	if e.modelOffed(reqModel) {
		return false
	}
	// 模型规则（黑/白名单）：与手动单点开关取并集，同样是「运维意图优先于自动冷却」。
	// 放这里而不是 filteredLocked：选号按账号逐个判可用性，规则要影响的就是这一层。
	if e.blockedByRules(reqModel) {
		return false
	}
	if e.modelCooled(now, reqModel) {
		// 该模型在 6004 独立冷却中 → 不可选。
		return false
	}
	// 账号级冷却/熔断先判；若未冷却则由账号级健康决定。
	return e.healthy(now)
}

// pruneExpiredModelCosts 删除 modelCost 中已过期的条目（惰性清理，与
// pruneExpiredModelCooldowns 同形同调用点）。
//
// 为什么必须有它：modelCost 此前只在**读**（modelCostOf）、**落盘**（persist）、
// **恢复**（persist）、**status**（state.go）四处做"过期过滤"，内存里的条目本身
// 从不回收——即「map 只增不减」。而 entry.modelCost 的注释明确声称
// 「落盘/恢复按 modelCostTTL 惰性过滤，陈旧观测不复活（同 modelCooldowns 口径）」，
// 模型级冷却表正是靠 pruneExpiredModelCooldowns 在 pick 写锁路径做真正删除的
// （见 pick.go「map 不无限膨胀」）。两者口径不一致：一旦某模型的观测过期，它就会
// 永久占据一条内存（进程重启才清），并在后续每一轮 pick 的遍历、每次 status 遍历里
// 被反复判定为过期（只是没人删）。
//
// 观测只在成功请求路径写入（NoteModelCost），且 model 不与目录校验，故增长受
// "历史服务过的模型名"限制——不是无界泄漏，但同样是"只增不减"的无回收表。
// 调用方必须已持有 p.mu 写锁。
func (e *entry) pruneExpiredModelCosts(now time.Time) {
	if len(e.modelCost) == 0 {
		return
	}
	for m, mc := range e.modelCost {
		if mc.LastSeen.IsZero() || now.Sub(mc.LastSeen) > modelCostTTL {
			delete(e.modelCost, m)
		}
	}
}

// pruneExpiredModelCooldowns 删除 modelCooldowns 中已过期的条目（惰性清理）。
// pick 写锁路径与 revive 调用，防止 map 无限膨胀；status 只读遍历天然跳过过期项，
// 无需清理。调用方必须已持有 p.mu 写锁。
func (e *entry) pruneExpiredModelCooldowns(now time.Time) {
	if len(e.modelCooldowns) == 0 {
		return
	}
	for m, mc := range e.modelCooldowns {
		if !mc.Until.IsZero() && now.Before(mc.Until) {
			continue // 仍在冷却中：一个字都不动
		}
		if mc.Hits <= 0 {
			delete(e.modelCooldowns, m) // 无退避历史：过期即删
			continue
		}
		// 只清冷却、**保留命中计数**（bug 9）：Hits 是 11102 负缓存的指数退避依据，
		// 连它一起删会让 TTL 永远停在 base（6h）—— 注释承诺的 6h→12h→24h 升级
		// 在真实调用链上不可达（pick 每次都 prune，条目一过期计数就归零）。
		//
		// 但墓碑要有保质期（审查 C5-30）：此前写回的结构**不含任何时间戳**，下次
		// prune 又命中同一分支写回同一结构 → 墓碑永不消失，每个用过的 (号, 模型)
		// 永久占一条内存（Hits 恒 >0 所以永不 delete），与函数注释「防止 map 无限
		// 膨胀」相反。
		//
		// W4-07 / W4-25：重写时必须保留 Reason —— 11102/11158 的识别**全靠 reason
		// 前缀**（BlockModelClear、ModelBlockedForRealm 的 Reasons、cooldown.go 里
		// `strings.HasPrefix(mc.Reason, "11102")` 的判定都按前缀走）。抹成空串后：
		// 墓碑不再被认作「官方确定的负缓存」，退避历史（Hits 6h→12h→24h）在
		// 下一次 BlockModel 时从头学起，面板上还会出现无因条目。
		if mc.PrunedAt.IsZero() {
			mc.PrunedAt = now
		} else if now.Sub(mc.PrunedAt) > modelBlockTombstoneTTL {
			delete(e.modelCooldowns, m)
			continue
		}
		e.modelCooldowns[m] = modelCooldown{Hits: mc.Hits, PrunedAt: mc.PrunedAt, Reason: mc.Reason}
	}
}

// expiry 返回账号当前仍在生效的最近冷却/熔断/降权截止时间（三个截止取最早者）；不在冷却期返回零值。
// 供全冷却兜底选取"最早到期"账号用。连败降权计入兜底口径：降权号参与兜底（其失败
// 形态是「不知道原因」，到期放行半开试探正是兜底语义——CoolHard 才被排除）。
func (e *entry) expiry(now time.Time) time.Time {
	var t time.Time
	if !e.until.IsZero() && now.Before(e.until) {
		t = e.until
	}
	if !e.breakerUntil.IsZero() && now.Before(e.breakerUntil) {
		if t.IsZero() || e.breakerUntil.Before(t) {
			t = e.breakerUntil
		}
	}
	if !e.degradeUntil.IsZero() && now.Before(e.degradeUntil) {
		if t.IsZero() || e.degradeUntil.Before(t) {
			t = e.degradeUntil
		}
	}
	return t
}

// fallbackKind 报告兜底账号属于哪一类冷却（soft：即时软冷却/连败降权；breaker：熔断期）。
// 只对参与兜底的账号调用（CoolHard 已被 pickEarliestExpiryLocked 排除）。判定口径：
// 若熔断截止是当前生效的最近截止（含"仅有熔断无软冷却"），记为 breaker；否则记为 soft
// （连败降权与软冷却同归 soft：都按各自截止到期放行，兜底处置无差异）。
func (e *entry) fallbackKind(now time.Time) string {
	if !e.breakerUntil.IsZero() && now.Before(e.breakerUntil) {
		if e.until.IsZero() || !now.Before(e.until) || e.breakerUntil.Before(e.until) {
			return "breaker"
		}
	}
	return "soft"
}

// stateAccount 单个账号的持久化状态（JSON tag 全小写下划线，向后兼容：缺字段零值）。
type stateAccount struct {
	Credits      int64 `json:"credits"`
	CreditsTotal int64 `json:"credits_total,omitempty"`
	// CreditsKnown 余额是否曾被权威接口确认过（审查 C5-10）。omitempty + 恢复侧
	// 「false 时回落 credits_total > 0」保证旧 state.json 逐字节兼容。
	CreditsKnown bool `json:"credits_known,omitempty"`
	// DailyCreditSpent / DailyCreditDay 当日累计实扣积分与所属自然日（见 entry.dailySpent）。
	// 只落当天，跨天的旧账不写不恢复——重启不该把昨天的用量带进今天。
	DailyCreditSpent float64 `json:"daily_credit_spent,omitempty"`
	DailyCreditDay   string  `json:"daily_credit_day,omitempty"`
	Remark           string  `json:"remark,omitempty"` // 运维备注（上游 PR #178）
	Group            string  `json:"group,omitempty"`  // 运维分组标签（issue #159）
	// ModelRules 该账号挂的模型规则 id（持久化；规则本体在 stateFile.ModelRules）。
	ModelRules   []string  `json:"model_rules,omitempty"`
	Disabled     bool      `json:"disabled"`
	Paused       bool      `json:"paused,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	DisabledAt   time.Time `json:"disabled_at,omitempty"` // 禁用时刻（持久化：重启后仍能看出禁了多久）
	Until        time.Time `json:"until,omitempty"`
	CoolKind     CoolKind  `json:"cool_kind"`
	SuccessCount int64     `json:"success_count,omitempty"`
	// err_total 累计错误计数。旧版 err_count（连续错误）仍可读：加载时映射到 err_total，
	// 仅作一次性迁移，不再回写 err_count。
	ErrTotal    int64     `json:"err_total,omitempty"`
	ErrCount    int       `json:"err_count,omitempty"` // 兼容旧文件的迁移源，仅读取
	LastSuccess time.Time `json:"last_success,omitempty"`
	LastErr     time.Time `json:"last_err,omitempty"`
	// LastCheckinDay 最近一次签到成功的本地日期（entry.lastCheckinDay 同源）。
	// 持久化以保留「当日已签」状态：签到后重启，面板按钮不回退成「签到」。
	LastCheckinDay string     `json:"last_checkin_day,omitempty"`
	TokenUsage     TokenUsage `json:"token_usage,omitempty"`
	// 运行态计数（soft_streak/session_dead_fails/credits_expiring）不用 omitempty：
	// 零值缺失会让人误以为"没记录"，实际是零值被省略。
	SoftStreak int `json:"soft_streak"`
	// SessionDeadFails 连续 12153 计数（判定 session 死亡的进度）。持久化以保留
	// 「重启后连续计数继续累计」。
	SessionDeadFails int `json:"session_dead_fails"`
	// ConsecutiveFails 连续失败计数（连败降权进度，见 entry.consecutiveFails）。
	ConsecutiveFails int `json:"consecutive_fails"`
	// DegradeUntil 连败降权截止（issue #114）。仅未过期才持久化（落盘/恢复均惰性
	// 过滤），避免降权期重启失忆；过期/零值不写。指针语义同 BreakerUntil。
	DegradeUntil *time.Time `json:"degrade_until,omitempty"`
	// BreakerUntil 熔断截止（指数退避）。仅未过期才持久化（落盘/恢复均惰性过滤），
	// 避免熔断期重启失忆：breakerUntil 在未来时重启后仍阻断选号。过期/零值不写。
	// 用 *time.Time（而非 time.Time）：Go 的 omitempty 对非指针 time.Time 的零值
	// 不生效（会序列化成 0001-01-01T00:00:00Z）；指针 nil 才能真正被 omitempty 省略，
	// 与落盘"过期不写"的口径一致。
	BreakerUntil *time.Time `json:"breaker_until,omitempty"`
	// RetryCount 已熔断次数（指数退避的指数）。持久化以保留"越熔越长"的退避累积——
	// 重启归零会让反复熔断只从最小退避开始。恢复时若 BreakerUntil 已过期则归零。
	RetryCount int `json:"retry_count,omitempty"`
	// CreditsExpiring 快过期积分子集（credits 的子集）。持久化以保留到期路由
	// （最早到期路由）的偏好——重启后到下次签到之间不应失忆。
	CreditsExpiring int64 `json:"credits_expiring"`
	// CreditsEarliestExpiry / CreditsEarliestRemaining 最早未来到期批次及剩余量。
	// 与 CreditsExpiring 一并持久化，重启后首次请求仍可沿用最近一次余额快照。
	CreditsEarliestExpiry    time.Time `json:"credits_earliest_expiry,omitempty"`
	CreditsEarliestRemaining int64     `json:"credits_earliest_remaining,omitempty"`
	// ModelCooldowns 模型级独立冷却表（model → 冷却记录：6004 重置墙钟 / 11102
	// 负缓存退避）。持久化：6004 对齐上游重置墙钟后单模型冷却可长达数小时，
	// 跨重启是常态；不持久化会导致 healthyForModel 重启失忆、重新踩雷区。
	// 恢复时惰性过滤已过期条目。
	ModelCooldowns map[string]stateModelCooldown `json:"model_cooldowns,omitempty"`

	// ModelOff 手动关闭的「(账号, 模型)」组合（稀疏）。**永久**语义：
	// 与 model_cooldowns（上游触发、临时）分开存，避免被冷却清理逻辑误删。
	ModelOff map[string]stateModelOff `json:"model_off,omitempty"`
	// ModelCosts 实测扣费账本（model → 单价观测，见 entry.modelCost）。持久化
	// （P1-anti-monopoly）：重启后成本知识保留，限免/夜间免费的跨重启窗口不再
	// 重新付学费探测。落盘/恢复均按 modelCostTTL 惰性过滤（6h 外不写不恢复——
	// 陈旧价格不复活）；恢复侧剔除非法值（负 per1k/零 LastSeen 的结构破损条目）。
	ModelCosts map[string]stateModelCost `json:"model_costs,omitempty"`
}

// stateModelCooldown 单个 (账号, 模型) 的模型级独立冷却持久化记录，与运行态
// modelCooldown 同构（Until/ResetAt/Reason 字段名与语义对齐），落盘/恢复往返无损。
// Hits 不落盘（重启后 11102 退避从 6h 基数重新学习，同 modelCost 口径）。
type stateModelCooldown struct {
	Until     time.Time `json:"until"`
	ResetAt   time.Time `json:"reset_at,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	AuditOnly bool      `json:"audit_only,omitempty"`
}

// stateModelOff 手动关闭 (账号, 模型) 的持久化记录。
type stateModelOff struct {
	Since time.Time `json:"since"`
	Note  string    `json:"note,omitempty"`
}

// stateModelCost 单个 (账号, 模型) 的成本观测持久化记录，与运行态 modelCostEntry
// 同构（单一表示，内存与落盘不搞两套）。
type stateModelCost struct {
	CostPer1k float64   `json:"cost_per_1k"`
	LastSeen  time.Time `json:"last_seen"`
	Samples   int       `json:"samples,omitempty"`
}

// windowTokens 该 (账号, 模型) 在窗口内已消费的 token；窗口过期或未开调度返回 0。
// 调用方必须持有 p.mu。
func (e *entry) windowTokens(model string, window time.Duration, now time.Time) int64 {
	if window <= 0 || model == "" {
		return 0
	}
	mc, ok := e.modelCost[model]
	if !ok || mc.WinStart.IsZero() || now.Sub(mc.WinStart) >= window {
		return 0
	}
	return mc.WinTokens
}

// stateFile 持久化格式。
type stateFile struct {
	Accounts map[string]stateAccount `json:"accounts"`
	// Parked 被账号目录热重载暂存的号（pool.parked）。与 accounts 分开：它们不在池里，
	// 文件回来时才重新入池，禁用/暂停/分组随之复活。缺省省略，旧文件照常读。
	Parked map[string]stateAccount `json:"parked_accounts,omitempty"`
	// Windows 额度窗口登记表（window.go）。放在顶层而不是每个 stateAccount 里：
	// 它是排程语义（到点发探针），不是账号路由状态，跟着账号走会让「删号重加」顺手把窗口也删掉
	// ——而额度窗口是上游侧的客观事实，与本地账号记录无关。
	Windows map[string]stateModelWindow `json:"windows,omitempty"`
	// ModelRules 模型规则表。与账号的 model_rules 引用分开存：规则可被多账号共用，
	// 改一次所有挂它的账号立刻生效（不想让改规则变成逐账号的批量写）。
	ModelRules []ModelRule `json:"model_rules,omitempty"`
}

// flushInterval 后台落盘周期。
const (
	defaultBreakerThreshold   = 3
	defaultBreakerCooldown    = 30 * time.Minute
	defaultBreakerCooldownMax = 6 * time.Hour
)

// defaultSoftRateMax 软冷却指数退避的默认封顶：softRateMax 未注入（<=0）时按此值算，
// 避免测试/裸用池时退避无上限。
const defaultSoftRateMax = 2 * time.Hour

// defaultSoftResetMax 上游权威重置墙钟的默认上限：softResetMax 未注入（<=0）时按此值算。
// 24h 覆盖「按天重置」的常见形态；更远的解析结果按荒谬处理（脏文案 / 时钟错乱），
// 不能让一条脏文案把账号或模型锁死几天。
const defaultSoftResetMax = 24 * time.Hour

// defaultDegrade* 连败降权默认参数（issue #114）：连败 5 次临时出池 10 分钟。
const (
	defaultDegradeThreshold   = 5
	defaultDegradeCooldown    = 10 * time.Minute
	defaultDegradeCooldownMax = 2 * time.Hour
)

// defaultCostExploreInterval costTier 条件探索的默认窗口（issue #136 方案 a′）。
// 取 30m：≤ 48 次/天/模型 的探索上限算术（24h/30m=48），与池规模和 QPS 无关。
// 探索=搭车改道（把一个既有真实用户请求改道给 tier 1 号），零新增上游请求；
// 增量成本只是「该请求本可打免费号、实际打了可能收费的号」的期望计费差，
// 且 tier 1 枯竭（活跃模型全号已学）后税基收敛到 0。config 显式 "0" 关停。
const defaultCostExploreInterval = 30 * time.Minute

// sessionDeadThreshold 连续 ErrSessionDead（12153）达到该次数才永久禁用。
// 12153 会被临时性触发（网络抖动/上游闪断/refresh 竞态），一次失败即禁用的旧行为
// 会误杀健康账号（P0-1：13 个 disabled 号全是误判）。3 次连续才判死：容忍偶发抖动，
// 又不会让真正的死 session 留在池里反复被选中。
const sessionDeadThreshold = 3

// sessionDeadReason 12153 判定为 session 死亡时的持久化 reason。
const sessionDeadReason = "12153 session dead"

// SessionDeadThreshold 暴露连续 12153 的禁用阈值（供 scheduler 日志/运维文档引用）。
func SessionDeadThreshold() int { return sessionDeadThreshold }

// softStreakShiftMax 软冷却退避的最大左移位数（防 1<<streak 溢出成负数/零）。
// 无论 streak 累积多少，封顶逻辑总会先生效，此值只是溢出兜底。
const softStreakShiftMax = 16

// StoreSnapshotter 池状态快照镜像的最小接口（redisstore.Store 满足；Noop 空实现安全）。
// 与本地 state.json 并存，作启动恢复备份：快照比本地新才采用，否则本地优先。
const (
	defaultIdleWeightPerHour = 0.5
	defaultIdleWeightMax     = 5.0
)

// New 构建池；stateFp 非空时尝试加载旧状态，并启动后台周期性落盘 goroutine。
