// 账号状态演进与查询：禁用/12153 连续计数判定、成功与错误入账、复活解冻，
// 以及状态查询（Status/AvailableUIDs/PickByUID/CountsDetailed/ServableNow/List）。
package pool

import (
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/cst"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

func (p *Pool) Disable(uid, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		p.disableLocked(e, reason)
	}
}

// NoteSessionDead 记录一次 ErrSessionDead（12153）——**不立即禁用**。
// 旧行为一次 12153 即 Disable，但 12153 会被临时性触发（网络抖动/上游闪断/refresh
// 竞态），一次失败就永久杀号会误杀健康账号（P0-1 侦察：13 个 disabled 号全部 refresh
// 成功，是历史误判的受害者）。改为连续 sessionDeadThreshold 次才禁用：
// 计数 +1，达到阈值 → Disable（reason=12153 session dead）并清计数；
// refresh 成功 / 任意成功 / 手工复活 → ClearSessionDead 清计数。
// 返回 true 表示本次已达阈值并完成禁用。
// 即使账号已 disabled，计数仍累计并返回 false 前 N-1 次——但 keepalive 会跳过
// disabled 号，实际只有「已 disabled 后复活且计数未清」这类场景才会走到这里。
func (p *Pool) NoteSessionDead(uid string) bool {
	return p.NoteSessionDeadWith(uid, sessionDeadReason)
}

// NoteSessionDeadWith 同 NoteSessionDead，但由调用方指定持久化 reason。
//
// 用途：网关层 401（APISIX `invalid_token`，无业务信封）与业务码 12153 是两种
// 不同的死法，面板的「禁用原因」要把它们分开，否则运维看到 12153 会去查 refresh
// 链路，而实际是 token 被边缘判无效、只能重登。计数/阈值语义与 12153 完全共用
// （同一个 sessionDeadFails 计数，成功即由 ClearSessionDead 清零）。
func (p *Pool) NoteSessionDeadWith(uid, reason string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	// 已禁用的号不再累计（审查 C5-07）：注释承认过这点但没短路，disabled 号仍被其它
	// 路径喂计数并置脏，落盘放大且没有意义。
	if e.disabled {
		return false
	}
	e.sessionDeadFails++
	if e.sessionDeadFails < sessionDeadThreshold {
		p.dirty.Store(true) // 中间计数也落盘：重启丢进度会让「离禁用还差几次」重新从零学
		return false
	}
	e.sessionDeadFails = 0
	p.disableLocked(e, reason)
	return true
}

// accessExpiry 账号 access token 的到期时刻（零值 = 未知）。
//
// 与 RenewDead 配对用：refresh 已判死时，这个时刻就是断服时刻，面板据此倒计时——
// 「还剩 15 天且救不回来」与「还剩 15 天且能自动续」是两种完全不同的决策（issue #296）。
func accessExpiry(e *entry) time.Time {
	if e.a == nil || e.a.ExpiresAt <= 0 {
		return time.Time{}
	}
	return time.Unix(e.a.ExpiresAt, 0)
}

// MarkRenewDead 标记「refresh token 已被上游判死、access token 仍有效」。
//
// 只做标记，不改选号/罚号口径：这种号 chat 仍 200，禁用它等于自己先断服（issue #83）；
// 但面板必须能把它和「冷却/限流」分开——前者等一等会自己好，后者等不到，只能在那天
// 之前重新登录（issue #296）。清零点与 sessionDeadFails 相同：refresh 成功或人工复活。
func (p *Pool) MarkRenewDead(uid, kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		e.renewDead = true
		e.renewDeadKind = kind
		// 注：renewDead / renewDeadKind 都**不进** state 快照（persist.go 只落
		// sessionDeadFails），置脏只是把同一轮里的其它运行态一起写下。重启后下一轮
		// 余额刷新会重新置位 —— 这条标记本来就是「本轮观测到的死法」。
		p.dirty.Store(true)
	}
}

// ClearSessionDead 清连续 12153 计数——账号被证明未死的任何时刻调用：
// refresh 成功（RunKeepaliveNow）、chat 成功（NoteSuccess）、手工复活（ReviveDisabled）。
func (p *Pool) ClearSessionDead(uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		if e.sessionDeadFails != 0 {
			e.sessionDeadFails = 0
			// 清零点落盘：不置脏时重启会复活旧计数 —— 刚被 refresh 证明存活的账号
			// 带着旧计数回来，下一次失败直接被推到阈值禁用（误杀）。
			// 非零守卫避免每次成功都无谓置脏。
			p.dirty.Store(true)
		}
		// 走到这里说明 refresh 刚刚成功 ⇒ 续期链路又通了，「不可续期」标记必须撤掉。
		if e.renewDead {
			e.renewDead = false
			e.renewDeadKind = ""
			p.dirty.Store(true)
		}
	}
}

// ReviveDisabled 人工/端点复活入口：清除 disabled + reason + 连续 12153 计数，
// 账号回到池子（若无其他冷却/熔断则立即可选，健康检查自然接管）。
// **不改** Disabled 在选号/状态端点的既有语义：disabled 号依然不参与选号，
// 直到被本方法复活。不存在的 uid 为空操作。
func (p *Pool) ReviveDisabled(uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok && e.disabled {
		e.disabled = false
		e.reason = ""
		e.disabledAt = time.Time{}
		e.sessionDeadFails = 0
		p.dirty.Store(true)
	}
}

// Revive 运维口径的"无条件恢复"：清禁用、冷却（含软退避计数）与熔断运行态。
// 与 ReviveDisabled（只清禁用）和 ReenableIfCredits（只清冷却、不动熔断）的区别：
// 本方法清除全部惩罚状态，供管理面板"解冻"按钮使用——人工判断该号可用时一键恢复。
// uid 不存在返回 false（供调用方区分"账号不存在"与"已复活"）。
func (p *Pool) Revive(uid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	e.disabled = false
	e.paused = false // 解冻是全清：暂停选号一并解除
	e.until = time.Time{}
	e.coolKind = 0
	e.reason = ""
	e.softStreak = 0
	e.modelCooldowns = nil // 模型级限流豁免随冷却一并清（防泄漏到后续账号级限流）
	e.sessionDeadFails = 0
	e.fails = 0
	e.retryCount = 0
	e.breakerUntil = time.Time{}
	// 连败降权（issue #114）必须一并清：healthy() 在 degradeUntil 未到期时恒 false，
	// 漏清它就会出现「点了面板解冻、提示已解冻，号却依然不可选」——用户实测到的
	// "解冻没效果"。这两个字段还会落盘（persist.go），不重启都甩不掉。
	// Revive 的口径本就是「运维无条件恢复」，与 disabled/冷却/熔断一致。
	e.consecutiveFails = 0
	e.degradeUntil = time.Time{}
	// needAuth 也要清（bug 14）：Redis 快照恢复出来的占位条目只有 UID、没有凭证，
	// healthy() 因 needAuth 恒 false —— 面板「解冻」只清惩罚域，用户看到
	// 「已恢复、请求还是 503」。解冻是运维无条件恢复口径，占位标记一并解除
	// （真没凭证时后续会走 NeedsRefresh → no refreshToken 的熔断，不是静默失败）。
	e.needAuth = false
	p.dirty.Store(true)
	return true
}

// Pause 暂停选号：账号退出选号候选，但**照常参与**签到 / 活跃上报 / 保活 / 余额刷新。
// 与 Disable 的区别：不写 reason、不清冷却域、不重置任何计数——账号是「临时让位」
// 而非「判死」，故无需重登或人工解冻，Resume 即可立刻恢复。
// uid 不存在返回 false（供调用方区分"账号不存在"与"已暂停"）。
func (p *Pool) Pause(uid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	p.pauseLocked(e)
	return true
}

// Resume 解除暂停选号（幂等，对未暂停账号为空操作）。uid 不存在返回 false。
func (p *Pool) Resume(uid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	p.resumeLocked(e)
	return true
}

// reviveCoolingLocked 只解冻余额耗尽冷却（CoolHard 的 until/coolKind/reason）并更新
// credits，不动熔断器（fails/retryCount/breakerUntil）、软限流退避（CoolSoft/softStreak）
// 与模型级台账（modelCooldowns）——限流冷却的恢复证据是重置墙钟到期，不是余额恢复。
// 签到/余额刷新解冻走这里：余额恢复只证明 billing 通道健康，不证明 chat 通道健康，
// 熔断（连续 5xx 信号）与限流冷却均不应被余额刷新覆盖。
// 本函数自己取 p.mu（不是 Locked 变体）：调用方**不要**持锁调用，
// sync.Mutex 不可重入，持锁进来即自死锁。
func (p *Pool) ReenableIfCredits(uid string, remain, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		p.resetFallbackLog(uid) // 解冻 = 恢复：兜底日志下次还能打（bug-10）
		if remain > 0 && !e.disabled {
			p.reviveCoolingLocked(e, remain, total)
		} else {
			e.credits = remain
			e.creditsTotal = total
		}
		// 权威余额到达 = 「余额已知」，与 total 的数值解耦（审查 C5-10）：
		// 免费号 total == 0 也必须让 reserveBlocked 生效。
		e.creditsKnown = true
		// 权威余额到达：内插扣费的不足 1 分余数归零（bug-11）。不清的话后续
		// NoteModelCost 会从旧余数继续累加，credits 与真实余额长期差不到 1 分，
		// credit_floor 的触底判定会略早/略晚。
		e.creditFrac = 0
		// ReenableIfCredits 只有聚合余额上下文；到期明细必须由 SetCreditsDetailed
		// 重新写入，不能沿用旧窗口/旧批次的缓存。
		e.creditsExpiring = 0
		e.creditsEarliestExpiry = time.Time{}
		e.creditsEarliestRemaining = 0
		p.dirty.Store(true)
	}
}

// NoteError 记录一次错误：喂入唯一的连续失败计数器 fails + 累计错误 errTotal。
// 达到 breakerThreshold 触发熔断（指数退避），连续失败语义整体并入熔断器（不再有独立的 err 冷却）。
func (p *Pool) NoteError(uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		e.errTotal++
		e.lastErr = time.Now()
		p.recordBreakerFailureLocked(e)
		p.dirty.Store(true)
	}
}

// reserveBlocked 报告账号是否因「保留积分」停牌（不再接单）。调用方须持锁。
//
// 「余额已知」判据（审查 C5-10）：creditsKnown 优先（权威接口确认过，哪怕 total 为 0），
// 未确认时回落旧的 creditsTotal > 0 口径。两个作用：
//   - 从未查到余额的账号不受影响 —— 否则新导入、还没刷过余额的号会被 0 值直接停掉；
//   - 免费号（creditsTotal 恒 0）与「余额接口长期失败」的号不再被永久豁免保底：
//     原先 total == 0 让整条规则短路，credits 已是 0 也照常接单，保留积分形同虚设。
//
// continuation=true（这个号已经在服务当前会话）时按**硬线**判，否则按软线
// （见 reserveSoftThresholdFor）——软线只用来停新会话，避免在临界点把暖着缓存的老
// 会话换走（上游 #102）。
func (p *Pool) reserveBlocked(e *entry, modelFree, continuation bool) bool {
	if modelFree {
		return false
	}
	t := p.reserveThresholdFor(e)
	if !continuation {
		t = p.reserveSoftThresholdFor(e)
	}
	return t > 0 && (e.creditsKnown || e.creditsTotal > 0) && e.credits <= t
}

// mediaReserveBlocked 报告「扣完本次预估 cost 后余额会跌破保留线」。
// 与 reserveBlocked 同一阈值口径（uid > 域 > 全局），但按本次成本预判；
// 0 成本 / 免费档 / 余额未知（creditsTotal==0）/ 保留线 0 一律放行。
// 只是媒体派发前闸门（图片/视频一次扣 0.27~103 积分），不用于对话选号。
// 调用方须持锁。
func (p *Pool) mediaReserveBlocked(e *entry, model string, cost float64) bool {
	if cost <= 0 || p.modelFreeOf(e, model) {
		return false
	}
	t := p.reserveThresholdFor(e)
	return t > 0 && e.creditsTotal > 0 && float64(e.credits)-cost < float64(t)
}

// modelFreeOf 报告 (账号域, 模型) 是否免费档：上游目录倍率数值为 0。
// 与 floorBlockedForRealmModel 同一查表，两条保号判据对「收费/免费」的口径必然一致。
// model 为空 / 目录未覆盖 / 倍率异常 → false（保守：当付费处理，免费豁免宁可不发）。
// 调用方须持锁。
func (p *Pool) modelFreeOf(e *entry, model string) bool {
	if model == "" || p.modelRateOf == nil {
		return false
	}
	rate := p.modelRateOf(e.a.Realm(), model)
	if rate == "" {
		return false
	}
	v, err := strconv.ParseFloat(rate, 64)
	return err == nil && v == 0
}

// NoteSuccess 成功请求累加成功计数、刷新 lastSuccess，并清空连续失败与熔断运行态。
// 二进制模型：清 fails + retryCount + breakerUntil；不碰 until/coolKind（那些是即时冷却，各自到期）。
// 额外清 softStreak：成功是账号已恢复的最强证据，连续软限流计数就此归零、退避回到基数。
// 同样清 sessionDeadFails 与连败降权计数（consecutiveFails/degradeUntil，issue #114）：
// 成功证明账号当前可用，连败计数与临时出池截止一并归零。
// **不碰 modelCooldowns**：6004 模型级 limit 每模型独立计时，其他模型成功不得抹掉
// 本模型的冷却截止（这正是"每模型独立"的语义）。模型级冷却只由到期/复活/账号级
// 冷却（Cooldown/reviveCoolingLocked）清除。11102 条目的成功清理由 handler 在
// 成功且模型命中时显式调 BlockModelClear（6004 不清，语义不同）。
// resetFallbackLog 账号恢复正常时清掉兜底日志节流标记（bug-10）：
// 否则同一个号第二次被兜底捞起时不会再打日志，运维看不到重复发生。
func (p *Pool) resetFallbackLog(uid string) {
	if p.lastFallbackLog == uid {
		p.lastFallbackLog = ""
	}
}

func (p *Pool) NoteSuccess(uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		p.resetFallbackLog(uid) // 恢复正常：兜底日志下次还能打（bug-10）
		e.successCount++
		e.lastSuccess = time.Now()
		e.fails = 0
		e.retryCount = 0
		e.breakerUntil = time.Time{}
		e.softStreak = 0
		e.sessionDeadFails = 0
		e.consecutiveFails = 0
		e.degradeUntil = time.Time{}
		p.dirty.Store(true)
	}
}

// NoteModelCost 记录一次实测扣费观测，更新该 (账号, 模型) 的成本账本，并顺带
// 扣减账号余额（credits/creditsExpiring/最早到期批次）。credit 为上游 usage.credit（本次真实
// 扣费=消耗量），tokens 为本次请求的 token 总数（prompt+completion，用于折算单位
// 成本）。tokens<=0 时不记录：无法折算单价，记进去会污染账本。
//
// 用 EMA 平滑（alpha=0.3，约 5 次观测收敛）：单次异常值不主导选号决策。
// 账本持久化到 state.json（stateAccount.ModelCosts）：重启后成本知识保留，
// 限免/夜间免费的跨重启窗口不再重新付学费探测；落盘/恢复均按 modelCostTTL
// 惰性过滤——陈旧价格（时段性优惠）不跨 TTL 复活。
// 限免结束事件：tier 0 观测（per1k≤0）被 credit>0 观测覆盖时打一条明确日志
// （运维据此知道"免费午餐结束了"），判定在写入口做、只看覆盖前值。
//
// credits 签到外回写：credit 是本次请求的**消耗量**，不是剩余余额。顺手扣减
// credits 与到期快照，让选号余额因子随消耗实时收敛——旧口径只在签到
// （每天 09:00/21:00 两次）刷新，两次签到之间（最长 12h）高消耗号持续高权重直到
// 打空撞 402；global 账号不签到，credits 曾是终身冻结。签到仍定期覆盖
// （ReenableIfCredits/SetCreditsDetailed 以 authoritative 余额重置），扣减只是
// 两次签到之间的内插估计；credit=0（免费请求）不动余额。
//
// tokens=0 表示「上游只回了 credit、没回 token 数」（3D 与部分视频任务就是这样，
// 审查 B2）：此时**仍要下账**（余额插值、credit_floor 保底、选号成本分都靠它），
// 只是不更新「每千 token 单价」那份账本——没有分母，per1k 无从计算，硬算出来的
// 天文数字会污染成本分。
//
// 已知边界（审查 C5-06，本轮不改）：内插扣减与权威覆盖（ReenableIfCredits /
// SetCreditsDetailed）之间没有版本号。一次请求在 t0 发出、t1 记账，若权威余额在
// (t0,t1) 之间到达，那份余额**已经包含**本次消耗，t1 再扣一次就是重复计费（表现为
// 偶发多扣）；反过来先记账后覆盖则会「回弹」。正确修法需要调用方在请求开始时取一份
// 余额快照/版本号并随记账传回来 —— 那要改 handler 的记账调用签名（跨包，不在本次
// 改动范围）。当前的缓解是：creditFrac 在权威写入时归零、扣减量按「本次 credit」
// 而非「余额差」，所以单次误差被限制在一次请求的消费额内，且下一次签到/余额刷新
// 会把它拉回权威值。
func (p *Pool) NoteModelCost(uid, model string, credit float64, tokens int) {
	if uid == "" || model == "" || math.IsNaN(credit) || math.IsInf(credit, 0) || credit < 0 {
		return
	}
	if tokens < 0 {
		tokens = 0
	}
	// 单价按每千 token 归一，消除请求长度差异；无 token 数时留 0（不参与成本分）。
	per1k := 0.0
	if tokens > 0 {
		per1k = credit / float64(tokens) * 1000
	}
	if per1k < 0 {
		per1k = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	// 每日预算先记：实扣一律计入（跨模型求和），与能否折算单价无关——3D 按次计费
	// 没有 token 观测（tokens=0），也必须算进当日已用，否则满额判定漏掉整条计费线。
	p.noteDailySpendLocked(e, credit)
	if credit > 0 {
		// 余数累加（bug B6）：上游单次扣费常是 0.02~0.34 分，直接 int64(credit+0.5)
		// 会全部抹零 —— credits/creditsExpiring/最早批次都不动，面板余额几乎只增不减，
		// 而 credit_floor 用的是这个插值余额 → 触底账号迟迟不触发保底，
		// 直到下次签到被权威值「砍回真实值」。
		e.creditFrac += credit
		d := int64(e.creditFrac)
		switch {
		case d <= 0:
			// 不足 1 分：只保留余数，不扣余额（单价账本照常记账，见下）
			d = 0
		case d > e.credits:
			// 余额不够扣：余数清零、只扣现有余额（bug-08）。
			// 此前是"先按未钳制的 d 扣余数、再把 d 钳到余额"—— credits=1 而本次
			// 消费 3.5 时，余数被减掉 3、余额只扣 1，另外 2 分**既没扣余额也没留在
			// 余数里**，插值余额凭空高估 2 分 → credit_floor 延后触发，正是保底要防的
			// "打穿"。欠的部分已无从抵扣，余数直接归零最诚实。
			d = e.credits
			e.creditFrac = 0
		default:
			e.creditFrac -= float64(d)
		}
		e.credits -= d
		if e.creditsExpiring > 0 {
			if d > e.creditsExpiring {
				e.creditsExpiring = 0
			} else {
				e.creditsExpiring -= d
			}
		}
		if e.creditsEarliestRemaining > 0 {
			if d >= e.creditsEarliestRemaining {
				e.creditsEarliestRemaining = 0
				e.creditsEarliestExpiry = time.Time{}
			} else {
				e.creditsEarliestRemaining -= d
			}
		}
	}
	if e.modelCost == nil {
		e.modelCost = make(map[string]modelCostEntry)
	} else if len(e.modelCost) > modelCostPruneAt {
		// 写入口顺带惰性清理（审查 C5-05）：此前只在读侧按 TTL 过滤，写侧永不删，
		// 模型名带版本/日期后缀时每号台账无界增长并随 state.json 落盘。
		e.pruneExpiredModelCosts(time.Now())
	}
	const alpha = 0.3
	prev, seen := e.modelCost[model]
	if tokens == 0 {
		// 没有 token 数：只更新「最近一次见到」，不动单价账本（per1k 无意义）。
		// 余额侧的扣减与脏标记在此之前的代码里已经做完，那条路径不依赖 tokens。
		if !seen {
			e.modelCost[model] = modelCostEntry{LastSeen: time.Now(), Samples: 1}
		} else {
			prev.LastSeen = time.Now()
			prev.Samples++
			e.modelCost[model] = prev
		}
	} else if !seen {
		e.modelCost[model] = modelCostEntry{CostPer1k: per1k, LastSeen: time.Now(), Samples: 1}
	} else {
		// 限免结束事件（判定在写入口，只看覆盖前值）：此前 tier 0（实测免费，
		// per1k≤0）且本次实测收费（per1k>0）——账号在该模型上的免费窗口结束。
		if prev.CostPer1k <= 0 && per1k > 0 {
			log.Printf("[pool] model %s on uid %s: free tier ended, now %.3f credits/1k", model, logfmt.UID8(uid), per1k)
		}
		e.modelCost[model] = modelCostEntry{
			CostPer1k: prev.CostPer1k*(1-alpha) + per1k*alpha,
			LastSeen:  time.Now(),
			Samples:   prev.Samples + 1,
			// 窗口字段必须带上：这里是整体重写结构体，漏了会把本窗口累计用量清零
			// （实测症状：同一窗口内第二次记账后 windowTokens 从 1000 掉回 500）。
			WinStart:  prev.WinStart,
			WinTokens: prev.WinTokens,
		}
	}
	p.dirty.Store(true) // 账本已持久化：写入口统一置脏
	// 窗口用量累加（issue #112）：跨窗口整体翻篇，不做逐次衰减。
	if p.balanceWindow > 0 {
		mc := e.modelCost[model]
		if mc.WinStart.IsZero() || time.Since(mc.WinStart) >= p.balanceWindow {
			mc.WinStart = time.Now()
			mc.WinTokens = 0
		}
		mc.WinTokens += int64(tokens)
		e.modelCost[model] = mc
	}
}

// RecordTokenUsage 记录一次实际发起的聊天账号尝试及上游返回的 usage 增量。
// usage 字段缺失时仍累计请求次数，但只累计明确存在的 token 字段。
func (p *Pool) RecordTokenUsage(uid string, delta TokenUsageDelta) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	usage := &e.tokenUsage
	usage.RequestCount++
	usage.LastUsedAt = time.Now()
	if delta.Model != "" {
		usage.LastModel = delta.Model
	}
	known := false
	if delta.HasPromptTokens && delta.PromptTokens >= 0 {
		usage.PromptTokens += delta.PromptTokens
		known = true
	}
	if delta.HasCompletionTokens && delta.CompletionTokens >= 0 {
		usage.CompletionTokens += delta.CompletionTokens
		known = true
	}
	if delta.HasTotalTokens && delta.TotalTokens >= 0 {
		usage.TotalTokens += delta.TotalTokens
		known = true
	}
	if known {
		usage.UsageCount++
	}
	if delta.HasLatencyMs && delta.LatencyMs >= 0 {
		usage.LastLatencyMs = delta.LatencyMs
	}
	if delta.HasTokensPerSecond && delta.TokensPerSecond >= 0 {
		speed := delta.TokensPerSecond
		usage.LastTokensPerSecond = &speed
	} else {
		// 失败或缺少 completion_tokens 时不展示上一次请求的旧吞吐速度。
		usage.LastTokensPerSecond = nil
	}
	p.dirty.Store(true)
}

// Status 查询单账号状态。
func (p *Pool) Status(uid string) (Status, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e, ok := p.byUID[uid]
	if !ok {
		return Status{}, false
	}
	return p.statusOf(uid, e), true
}

// AuthByUID 返回账号的完整凭证（给调度器/运维接口用）。
func (p *Pool) AuthByUID(uid string) *auth.Auth {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e, ok := p.byUID[uid]; ok {
		return e.a
	}
	return nil
}

// floorBlockedNoModelLocked 无模型上下文的积分保底判定（审查 C5-01 / C5-02）。
//
// 为什么不能直接复用 floorBlockedForRealmModel(e, "", realm, now)：那个函数对
// model=="" **立即返回 false**（「无模型上下文不拦」是它刻意的语义，见其注释）——
// 照审查建议的字面写法调用等于什么都没加。无模型路径必须自带判据：
//
//	floor <= 0 或余额仍高于保底线        → 不拦（保底未开启/未触底）
//	触底 + 该号实测过收费模型            → 拦（消耗型账号，继续派单＝继续打穿余额）
//	触底但从未观测到收费（纯免费/新号）  → 放行（保底是「把余额留给免费模型」，
//	                                       对免费号拦单等于把可用号变成不可用号）
//
// 口径边界：这是**证据式**判定，不猜模型。有模型上下文的路径（pick、
// PickByUIDForModel）走 floorBlockedForRealmModel 的精确判定，两者不冲突。
// 调用方须持 p.mu。
func (p *Pool) floorBlockedNoModelLocked(e *entry, realm string, now time.Time) bool {
	floor := p.creditFloorFor(realm)
	if floor <= 0 || e.credits >= floor {
		return false
	}
	return e.observedChargedModel(now)
}

// AvailableUIDs 返回当前 healthy 且未占满在途名额的账号 UID 列表（按 UID 排序，稳定输出）。
// 供会话粘性路由（internal/session）做快路径命中校验 + 双段分配；无可用返回空切片。
func (p *Pool) AvailableUIDs() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	uids := make([]string, 0, len(p.byUID))
	for uid, e := range p.byUID {
		if !e.healthy(now) {
			continue
		}
		// 积分保底 / 保留积分（审查 C5-02）：本列表是**会话层绑定候选**的来源，
		// 只判 healthy+inFlightFull 时会把触底号绑进来 —— 之后每个请求都要先命中
		// 它、再被 handler 侧的保底判定打回（unbind 抖动 + 每请求一条 WARN，
		// 日志量与选号来回都白费）。分配侧与选号侧必须同口径。
		// 无模型上下文 → 走证据式保底 + 严格保留积分（与 pick(reqModel=="") 一致）。
		if p.floorBlockedNoModelLocked(e, e.a.Realm(), now) {
			continue
		}
		if p.reserveBlocked(e, p.modelFreeOf(e, ""), false) {
			continue
		}
		if p.dailyCapped(e, now) {
			continue
		}
		if p.inFlightFull(e) {
			continue
		}
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	return uids
}

// AvailableUIDsForModel 同 AvailableUIDs，但把健康口径换成 healthyForModel：
// 在该模型上被 6004 限流的账号不列入，而在**其他模型**被限流的账号照常列入（模型豁免）。
// 供会话粘性按模型分配与命中校验；model 为空时等价于 AvailableUIDs。
func (p *Pool) AvailableUIDsForModel(model string) []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	uids := make([]string, 0, len(p.byUID))
	for uid, e := range p.byUID {
		if !e.healthyForModel(now, model) {
			continue
		}
		// 与 pick 同口径（审查 C5-02）：可用集合必须叠加积分保底与保留积分，
		// 否则「可用集合」里出现选号侧永远不会选的号，调用方据此绑定/预热就会
		// 反复落空。model 非空 → 用精确的 floorBlockedForRealmModel（含目录倍率兜底）。
		if p.floorBlockedForRealmModel(e, model, e.a.Realm(), now) {
			continue
		}
		if p.reserveBlocked(e, p.modelFreeOf(e, model), false) {
			continue
		}
		if p.dailyCapped(e, now) {
			continue
		}
		if p.inFlightFull(e) {
			continue
		}
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	return uids
}

// CapacityForModel 报告 (realm, model) 下健康账号数，以及全池健康账号数。
// 刻意不过滤 in-flight 满载：容量是「有多少号能用」的事实，能不能立刻派单由
// 调用方（准入/轮换）自己判——混进来会让 /v1/capacity 随并发抖动，客户端拿它
// 做扩缩容判断就会误判。
func (p *Pool) CapacityForModel(model, realm string) (modelAvailable, poolAvailable int) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	now := time.Now()
	for _, e := range p.byUID {
		if e.healthy(now) {
			poolAvailable++
		}
		if (realm == "" || e.a.Realm() == realm) && e.healthyForModel(now, model) &&
			!p.floorBlockedForRealmModel(e, model, realm, now) && !p.dailyCapped(e, now) {
			modelAvailable++
		}
	}
	return modelAvailable, poolAvailable
}

// PickByUIDForModel 同 PickByUID，但用 healthyForModel 校验：绑定号在当前模型被
// 6004 限流时返回 nil，让调用方（handler）解绑并回落普通轮换。
// 这是粘性能"换得动"的关键：绑定只记 uid，若只按账号级 healthy 校验，
// 被模型级限额的号（账号整体仍健康）会被持续选中直到轮换次数耗尽。
func (p *Pool) PickByUIDForModel(uid, model string) *auth.Auth {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return nil
	}
	now := time.Now()
	if !e.healthyForModel(now, model) {
		return nil
	}
	// 积分保底（粘性路径）：与 pick 的 floorBlocked 同判据——触底 + 收费即拦
	// （判据含上游目录倍率兜底，realm 取账号所属域——粘性号已确定，无需外部传入）。
	// 返回 nil 后 handler 侧解绑粘性（unbindSticky）走普通轮换换号，粘性号回血
	// 后下次会话重新绑定。
	// 日志频次：天然每请求至多一条——首次返回 nil 即解绑，后续轮转不再调入本路径
	// （无需额外节流）；粘性续期中每个新请求一条，恰好是「余额仍在线下」的持续提醒。
	if p.floorBlockedForRealmModel(e, model, e.a.Realm(), now) {
		log.Printf("WARN: [pool] credit floor: sticky acct=%s model=%s credits=%d < floor=%d, unbind (paid model held out)",
			logfmt.Label(e.a.UID, e.a.NicknameValue()), model, e.credits, p.creditFloorFor(e.a.Realm()))
		return nil
	}
	// 保留积分（粘性路径，硬线）：软线是「不接新会话」的线，粘性命中正是在续老会话，
	// 所以这里按 continuation=true 走硬线——烧到硬线才解绑换号（上游 #102）。
	if p.dailyCapped(e, now) {
		// 当日预算满：粘性命中也必须让路（次日 0 点恢复），否则预算只拦得住新会话。
		log.Printf("WARN: [pool] daily credit capped: sticky acct=%s model=%s spent=%.2f >= limit=%.2f, unbind",
			logfmt.Label(e.a.UID, e.a.NicknameValue()), model, e.dailySpentOn(cst.Day(now)), p.dailyCreditLimit)
		return nil
	}
	if p.reserveBlocked(e, p.modelFreeOf(e, model), true) {
		log.Printf("WARN: [pool] reserve: sticky acct=%s model=%s credits=%d <= reserve=%d, unbind",
			logfmt.Label(e.a.UID, e.a.NicknameValue()), model, e.credits, p.reserveThreshold(e.a.Realm()))
		return nil
	}
	if p.inFlightFull(e) {
		return nil
	}
	e.lastUsed = now
	p.pickSeq++
	e.usedSeq = p.pickSeq
	return e.a
}

// PickByUID 若 uid 当前 healthy 且未占满在途名额，返回其凭证（记录 lastUsed 防撞号）；
// 否则返回 nil。供会话粘性路由命中校验与直取使用。
//
// W4-18：校验只读，走 RLock。此前整段用写锁，粘性命中路径（每请求一次）把所有
// pick/Status/Counts 全部串行化。lastUsed/usedSeq 仍是**选号写锁路径的运行态**
// （pick.go 依赖「赋值在锁内」做防惊群判定），不能在读锁里改 —— 所以记录占用
// 单独进一段极短的写锁，并且回锁校验条目未被替换（否则会写到孤儿对象上，
// 与 C5-40 是同一类问题）。
func (p *Pool) PickByUID(uid string) *auth.Auth {
	p.mu.RLock()
	e, ok := p.byUID[uid]
	if !ok {
		p.mu.RUnlock()
		return nil
	}
	now := time.Now()
	if !e.healthy(now) {
		p.mu.RUnlock()
		return nil
	}
	// 积分保底（审查 C5-01）：无模型粘性直取此前**完全没有**保底判定 ——
	// PickByUIDForModel 有 floorBlockedForRealmModel，这条只有 healthy + inFlightFull，
	// 于是走无模型粘性路由的请求可以持续选中已触底账号，一路把上游余额打穿撞 402
	// （402 → 硬冷却到次日签到 → 该号整段不可用，代价远大于一次换号）。
	// 返回 nil 的契约与 ForModel 版一致：调用方解绑粘性、回落普通轮换换号。
	// 日志频次天然每请求至多一条（首次返回 nil 即解绑），无需额外节流。
	if p.floorBlockedNoModelLocked(e, e.a.Realm(), now) {
		p.mu.RUnlock()
		log.Printf("WARN: [pool] credit floor: sticky(no-model) acct=%s credits=%d < floor=%d, unbind (paid models held out)",
			logfmt.Label(e.a.UID, e.a.NicknameValue()), e.credits, p.creditFloorFor(e.a.Realm()))
		return nil
	}
	// 保留积分同判据：无模型上下文判不出「免费模型豁免」，按严格口径处理 ——
	// 这正是 pick(reqModel=="") 的口径（p.reserveBlocked(e, p.modelFreeOf(e, ""), false)），
	// 唯一的区别是 continuation=true —— 粘性命中按硬线判。
	// 但粘性命中走 continuation=true：这个号正在服务本会话，只按硬线判（软线只拦新会话）。
	if p.reserveBlocked(e, p.modelFreeOf(e, ""), true) {
		p.mu.RUnlock()
		return nil
	}
	if p.dailyCapped(e, now) {
		p.mu.RUnlock()
		return nil
	}
	if p.inFlightFull(e) {
		p.mu.RUnlock()
		return nil
	}
	ret := e.a
	p.mu.RUnlock()

	// 记录占用（写锁只覆盖几条赋值；校验结论已在读锁内做出）。
	p.mu.Lock()
	if cur, ok := p.byUID[uid]; ok && cur == e {
		cur.lastUsed = time.Now()
		p.pickSeq++
		cur.usedSeq = p.pickSeq
	}
	p.mu.Unlock()
	return ret
}

// CountsDetailed 返回 total/healthy/cooling/disabled/inFlightFull 五类计数。
// cooling 含常规冷却（until）与熔断期（breakerUntil）。
// 注意：healthy 口径不含 inFlight 维度（是状态机权威判定，只看 disabled/until/breakerUntil）；
// inFlightFull 是 healthy 的子集——healthy 里已达在途上限的账号数，供 /status 透出满载度。
// 与 ServableNow 的区别见该函数注释。
// 保持既有语义：paused 并入 disabled（= /status 的「不可用」口径）。监控/脚本只
// 关心"还能不能用"，这个口径对它们是稳定契约，不因面板展示需要而改变。
// 面板概况需要分开计数，用 CountsDetailedWithPaused。
func (p *Pool) CountsDetailed() (total, healthy, cooling, disabled, inFlightFull int) {
	t, h, c, d, pz, f := p.countsDetailedForRealm("")
	return t, h, c, d + pz, f
}

// CountsDetailedWithPaused 同 CountsDetailed，但 paused 与 disabled 分开返回。
//
// 面板概况要回答「禁用几个、暂停几个」——暂停只关选号、照常签到保活，与禁用混成
// 一个数字会让人误判池子的真实状况（issue #125）。
func (p *Pool) CountsDetailedWithPaused() (total, healthy, cooling, disabled, paused, inFlightFull int) {
	return p.countsDetailedForRealm("")
}

// CountsDetailedForRealm 同 CountsDetailed，但仅统计 Realm()==realm 的账号；
// realm=="" 不加谓词（= CountsDetailed）。供 /status 按域分组透出。
func (p *Pool) CountsDetailedForRealm(realm string) (total, healthy, cooling, disabled, inFlightFull int) {
	t, h, c, d, pz, f := p.countsDetailedForRealm(realm)
	return t, h, c, d + pz, f
}

// countsDetailedForRealm 是两函数共用的遍历实现；realm=="" 不加谓词。
// countsDetailedForRealm 是共用遍历实现；realm=="" 不加谓词。
//
// paused 单独返回、不并进 disabled：调用方按自己的口径决定合不合并。
// /status 要的是「还能不能用」（暂停与禁用同样不可选，合并）；面板概况要的是
// 「禁用几个、暂停几个」（分开，issue #125）。两种口径都合理，所以把选择权
// 留在调用方，而不是让一个共享函数替所有人做决定。
func (p *Pool) countsDetailedForRealm(realm string) (total, healthy, cooling, disabled, paused, inFlightFull int) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	for _, e := range p.byUID {
		if realm != "" && e.a.Realm() != realm {
			continue
		}
		total++
		switch {
		case e.needAuth:
			// 占位号（凭证未加载）单独按 disabled 计（bug #6）：此前它落到 cooling，
			// 运维看到"有 N 个号在冷却"，真实原因是"凭证还没加载"，排查方向完全不同。
			disabled++
		case e.disabled:
			disabled++
		case e.paused:
			// 暂停选号：退出选号候选，但照常签到 / 活跃上报 / 保活 / 刷新余额。
			// 它与「禁用」是两种运维状态，这里分开计；要不要合并由调用方决定。
			paused++
		case !e.healthy(now):
			cooling++
		default:
			healthy++
			if p.inFlightFull(e) {
				inFlightFull++
			}
		}
	}
	return total, healthy, cooling, disabled, paused, inFlightFull
}

// ServableNow 报告池当前是否可服务：存在至少一个 healthy 且未占满在途名额的账号。
// 与 CountsDetailed 的 healthy 口径不同：healthy 只看 disabled/until/breakerUntil（状态机权威判定），
// 不看 inFlight；ServableNow 额外叠加在途维度，与 chat 的真实可达性（Pick 会跳过 inFlightFull 账号）对齐。
// 专供 /healthz 用，避免"全账号 healthy 但都占满"时探活误报 200 而 chat 返回 503 的口径裂缝。
func (p *Pool) ServableNow() bool {
	return p.ServableForRealm("")
}

// ServableForRealm 报告某 realm 是否可服务：存在至少一个该 realm 的 healthy 且未占满在途名额的账号。
// 与 ServableNow 同口径（healthy 或模型豁免、排除 inFlightFull），仅叠加 Realm()==realm 谓词。
// realm=="" 退化为 ServableNow（现状语义）。供 /healthz 按 realm 暴露 CN/global 各自可达性。
func (p *Pool) ServableForRealm(realm string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	for _, e := range p.byUID {
		if realm != "" && e.a.Realm() != realm {
			continue
		}
		if p.inFlightFull(e) {
			continue
		}
		if p.dailyCapped(e, now) {
			continue // 当日满额：到明天 0 点才会恢复，不算可服务
		}
		// 存在性语义：只看账号级 healthy（bug P1-5）。
		// 原先这里还有 `|| e.modelExempt()`，但它恒等于 healthy：
		// modelExempt 要求 until/breakerUntil/degradeUntil 三个截止**都是零**，
		// 而 healthy 为假的唯一原因正是「其中某个仍在未来」—— 两者互斥，
		// 所以那个 || 分支从未生效（注释宣称的"6004 豁免号在探活里算可服务"
		// 其实已经由 healthy 满足：模型级冷却不影响账号级健康）。
		if e.healthy(now) {
			return true
		}
	}
	return false
}

// SetDailyCreditLimit 注入每账号每日积分预算（0 = 关闭）。热生效：改配置下一次 pick
// 即生效。不落 state.json——config 是事实源，重启由 main 重新注入（同 SetAccountPriority）。
func (p *Pool) SetDailyCreditLimit(v float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0
	}
	p.dailyCreditLimit = v
}

// noteDailySpendLocked 把一笔实扣计入账号当日累计（跨模型求和）。调用方持 p.mu。
//
// 预算关闭（dailyCreditLimit<=0）也记：面板要展示「今日已用」，且运维中途打开预算时
// 当天立即有效，不必等到明天 0 点。长尾成本只是一次 float 加法，没有分配。
func (p *Pool) noteDailySpendLocked(e *entry, credit float64) {
	if credit <= 0 {
		return
	}
	today := cst.Day(time.Now())
	if e.dailyDay != today {
		e.dailyDay = today
		e.dailySpent = 0
	}
	e.dailySpent += credit
	p.dirty.Store(true)
}

// dailySpentOn 返回 day == e.dailyDay 时的当日累计；跨天（或从未记账）视为 0。
//
// 读侧不写状态：statusOf 走 RLock，只有 NoteModelCost 能真正清零，否则读路径改 entry
// 就是数据竞争。跨天不清内存，下次记账时顺手翻篇。
func (e *entry) dailySpentOn(day string) float64 {
	if e.dailyDay != day {
		return 0
	}
	return e.dailySpent
}

// dailyCapped 报告该账号是否已用完当日预算（limit<=0 = 未启用，恒 false）。
// 判据与上游一致：spent >= limit（等于上限也算满）。
func (p *Pool) dailyCapped(e *entry, now time.Time) bool {
	if p.dailyCreditLimit <= 0 {
		return false
	}
	return e.dailySpentOn(cst.Day(now)) >= p.dailyCreditLimit
}

// List 返回所有账号状态（按 UID 排序，稳定输出）。
func (p *Pool) List() []Status {
	p.mu.RLock()
	defer p.mu.RUnlock()
	uids := make([]string, 0, len(p.byUID))
	for uid := range p.byUID {
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	out := make([]Status, 0, len(uids))
	for _, uid := range uids {
		out = append(out, p.statusOf(uid, p.byUID[uid]))
	}
	return out
}
func (p *Pool) statusOf(uid string, e *entry) Status {
	now := time.Now()
	st := Status{
		UID: uid,
		// 限额台账（issue #36）：仅「带解析时间 6004 的模型级软冷却」仍在生效时非空，
		// 每模型一行（modelCooldowns 内未到期的条目），多模型同时限流全部展示。
		// 到期判据 = 该模型的独立冷却 until 未过；条件满足才输出，随到期自然消失，
		// 普通软冷却（无模型级表）/硬冷却不产生台账（零回归）。
		RateLimitedModels: p.rateLimitedModelsLocked(e, now),
		Realm:             e.a.Realm(),
		// Domain 凭证签发主机（上游 #296）：清退/迁移时按「同一签发方」分组处置，
		// 比按 realm 分组更细——同 realm 下 CN 与 global 号的续期策略并不一样。
		Domain:             e.a.Domain,
		Enterprise:         e.a.IsEnterprise(),
		EnterpriseSession:  e.a.IsEnterpriseToken(),
		EnterpriseOverride: e.a.EnterpriseOverride,
		Remark:             e.remark,
		Group:              e.group,
		Nickname:           e.a.NicknameValue(),
		// 积分语义分离（20261116，移植上游 eca5f30）：Credits/CreditsTotal 报**可用量**，
		// CreditsRaw 留原始快照。口径见 activeCredits 的注释。
		Credits:                  activeCredits(e.credits, e.disabled),
		CreditsTotal:             activeCredits(e.creditsTotal, e.disabled),
		CreditsRaw:               e.credits,
		LatencyEWMA:              latencySnapshot(e),
		ReserveBlocked:           p.reserveBlocked(e, p.modelFreeOf(e, ""), false),
		ReserveThreshold:         p.reserveThresholdFor(e),
		Priority:                 p.priorityOf(uid),
		Share:                    p.shareOf(uid),
		CreditsExpiring:          e.creditsExpiring,
		CreditsEarliestExpiry:    e.creditsEarliestExpiry,
		CreditsEarliestRemaining: e.creditsEarliestRemaining,
		// 三维或门（bug #8）：entry.healthy() 是 until / breakerUntil / degradeUntil /
		// disabled|paused 四维或门，而 /status 的汇总 cooling 计数用的是 !healthy ——
		// 此前这里只取前两维，于是"仅因连败降权出池"的号在汇总里算 cooling、
		// 在行内却 cooling=false / cool_kind 空，监控按行判断会漏掉它。
		Cooling:  now.Before(e.until) || now.Before(e.breakerUntil) || now.Before(e.degradeUntil),
		Disabled: e.disabled,
		// 禁用时刻：面板据此显示「禁了多久」，与原因配对判断处置优先级。
		DisabledAt: disabledAtRFC3339(e),
		// 12153/网关 401 的连击进度：0 时省略（omitempty），非 0 就是「离禁用还差几次」。
		SessionDeadFails:  e.sessionDeadFails,
		RenewDead:         e.renewDead,
		RenewDeadKind:     e.renewDeadKind,
		DailyCreditSpent:  e.dailySpentOn(cst.Day(now)),
		DailyCreditLimit:  p.dailyCreditLimit,
		DailyCreditCapped: p.dailyCapped(e, now),
		AccessExpires:     accessExpiry(e),
		NeedAuth:          e.needAuth,
		APIKey:            e.a != nil && e.a.IsAPIKey(),
		Paused:            e.paused,
		SuccessCount:      e.successCount,
		ErrTotal:          e.errTotal,
		// 读侧必须与写侧同源（报告 #2）：写侧是 cst.DayKey，读侧用宿主本地日期时，
		// 非 CST 宿主每天有一段窗口两个日期键不一致 —— 刚签到的号显示「未签到」，
		// 前一天的「已签」又多留 8 小时。
		CheckinDone:      e.lastCheckinDay == cst.DayKey(now),
		TokenUsage:       e.tokenUsage,
		LastSuccessTime:  e.lastSuccess,
		LastErrTime:      e.lastErr,
		Until:            e.until,
		SoftStreak:       e.softStreak,
		ModelCosts:       p.modelCostsStatusLocked(e, now),
		ConsecutiveFails: e.consecutiveFails,
		DegradeUntil:     e.degradeUntil,
		InFlight:         int(e.inFlight.Load()),
		InFlightMax:      p.inFlightLimit(e),
		BreakerFails:     e.fails,
		BreakerUntil:     e.breakerUntil,
	}
	// reason 只在冷却/禁用中透出（上游 issue #171）：软冷却按 until 到期恢复，
	// 而 until/coolKind/reason 字段按设计不主动清理 —— 无条件透出会让面板把
	// 过期数天的「429 rate limit」与「可用」并排展示，运维分不清历史残留还是当前限流。
	if st.Cooling || st.Disabled {
		st.Reason = e.reason
	}
	if st.Disabled {
		// 禁用账号透出禁用原因（运维看不到为什么死）。
		st.DisabledReason = e.reason
	}
	if st.Cooling {
		// 冷却剩余秒数（向上取整，避免 0 显示为已到期）。
		// 常规冷却（until）与熔断期（breakerUntil）可能只有其一在生效，
		// 取仍在未来且更晚截止的那个，避免仅熔断期时误报 0 / unknown。
		//
		// 统一以入口的 now 为唯一时间基准（审查 C5-09）：此前 Cooling 用 now 判定、
		// 剩余秒数却用 time.Until(...) 重新取一次 time.Now() —— 两个采样点相差
		// 微秒到毫秒，截止边界上会出现「冷却中 0 秒」的自相矛盾行。
		// 抽成 coolRemainingOf 是为了能被用例用固定 now 钉住。
		remaining, kind := coolRemainingOf(e, now)
		st.CoolRemaining = remaining
		if kind != "" {
			st.CoolKind = kind
		}
		if st.CoolKind == "" {
			st.CoolKind = e.coolKind.String()
		}
	}
	st.AuthState = authStateOf(e)
	return st
}

// coolRemainingOf 计算冷却剩余秒数（向上取整）与「更晚截止」对应的 kind。
// 单一时间基准（now 由调用方传入，审查 C5-09）：三处截止都用同一个 now 比较，
// 不再各自 time.Until。
//
// 返回 kind 为空表示「常规冷却 until 更晚或三者都没有更晚者」——由调用方回落
// 到 e.coolKind 的展示文案。breaker/degraded 优先于 until 是既有语义。
func coolRemainingOf(e *entry, now time.Time) (int64, string) {
	remaining := int64(0)
	kind := ""
	if now.Before(e.until) {
		if r := int64(e.until.Sub(now).Seconds() + 0.999); r > remaining {
			remaining = r
		}
	}
	if now.Before(e.breakerUntil) {
		if r := int64(e.breakerUntil.Sub(now).Seconds() + 0.999); r > remaining {
			remaining = r
			kind = "breaker"
		}
	}
	// 降权期也参与"取更晚截止"的比较（bug #8）：只有它生效时给出 degraded。
	if now.Before(e.degradeUntil) {
		if r := int64(e.degradeUntil.Sub(now).Seconds() + 0.999); r > remaining {
			remaining = r
			kind = "degraded"
		}
	}
	return remaining, kind
}

// authStateOf 把分散在 disabled/reason/renewDead/sessionDeadFails 的认证状态归一成
// 一个枚举。监控、面板、告警共用同一判据：不要在别处再解析 reason 文案。
func authStateOf(e *entry) string {
	if e.disabled {
		r := strings.ToLower(e.reason)
		switch {
		case strings.Contains(r, "11140"),
			strings.Contains(r, "restricted"),
			strings.Contains(r, "unusual activity"),
			strings.Contains(r, "violat"),
			strings.Contains(r, "风控"),
			strings.Contains(r, "违规"),
			strings.Contains(r, "封禁"):
			return "restricted"
		case strings.Contains(r, "session"),
			strings.Contains(r, "refresh"),
			strings.Contains(r, "登录"),
			strings.Contains(r, "token"),
			strings.Contains(r, "授权"):
			return "reauth"
		default:
			return "disabled"
		}
	}
	if e.renewDead {
		return "renew_dead"
	}
	if e.sessionDeadFails > 0 {
		return "session_dead"
	}
	return "ok"
}

// AuthSummary 认证债务快照（/healthz 与 5 分钟审计共用）。
//
// 口径刻意分开，避免一个数字混掉两类完全不同的处置：
//   - reauth_required：已禁用且重登能救（仅 session/token 类原因）
//   - restricted：已禁用且重登无用（上游封禁/风控）
//   - renew_dead：还能用，但 RT 已死，access token 到期即断
//   - access_expiring_7d/3d：renew_dead 里剩余寿命 ≤7/3 天（真正的倒计时）
//   - session_dead：尚未禁用、已累计 401/12153（下一次可能就进 reauth）
//   - zero_credit / low_credit：额度分层观测（low = 0 < credits < 50）
type AuthSummary struct {
	ReauthRequired   int   `json:"reauth_required"`
	Restricted       int   `json:"restricted"`
	RenewDead        int   `json:"renew_dead"`
	AccessExpiring7d int   `json:"access_expiring_7d"`
	AccessExpiring3d int   `json:"access_expiring_3d"`
	SessionDead      int   `json:"session_dead"`
	ZeroCredit       int   `json:"zero_credit"`
	LowCredit        int   `json:"low_credit"`
	CreditFloor      int64 `json:"credit_floor"`
	ReserveCredits   int64 `json:"reserve_credits"`
}

// AuthSummary 现算，不另存计数器（账号量级只有几十，遍历成本可忽略）。
func (p *Pool) AuthSummary() AuthSummary {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := AuthSummary{CreditFloor: p.creditFloor, ReserveCredits: p.reserveCredits}
	now := time.Now()
	for _, e := range p.byUID {
		switch authStateOf(e) {
		case "reauth":
			out.ReauthRequired++
		case "restricted":
			out.Restricted++
		}
		if e.disabled {
			continue
		}
		if e.renewDead {
			out.RenewDead++
			if exp := accessExpiry(e); !exp.IsZero() {
				d := exp.Sub(now)
				if d <= 7*24*time.Hour {
					out.AccessExpiring7d++
				}
				if d <= 3*24*time.Hour {
					out.AccessExpiring3d++
				}
			}
		}
		if e.sessionDeadFails > 0 {
			out.SessionDead++
		}
		if e.credits <= 0 {
			out.ZeroCredit++
		} else if e.credits < 50 {
			out.LowCredit++
		}
	}
	return out
}

// disabledAtRFC3339 把 entry.disabledAt 转成对外字符串（零值返回空，JSON 里省略）。
// 单独抽出来是为了两处一致：实时 statusOf 与持久化恢复后都要同一口径。
func disabledAtRFC3339(e *entry) string {
	if e.disabledAt.IsZero() {
		return ""
	}
	return e.disabledAt.Format(time.RFC3339)
}

// activeCredits 返回对外报告的积分量：**禁用账号一律为 0**，其余状态原样透出。
//
// 为什么（20261116 实测，移植上游 eca5f30）：/status 的 credits 语义是「当前可用量」，
// 而账号被封后余额是最后一次成功刷新时的**冻结快照** —— 实测有账号封禁三周仍显示
// 4,552，其中 2,700 的积分包早已过期。把快照当可用量会让「总额 / 积分保底 / 路由排序 /
// 面板积分合计」全部基于死数据，而且这种错误不报错，只是给出看似合理的数字。
// 真实值不丢：留在 Status.CreditsRaw（禁用号的 credits_raw）里，供轮换判断与面板
// tooltip 使用 —— 所以这个函数只影响对外报告，**不动** entry.credits 本身
// （落盘走 stateOf，读的是 entry.credits，不经过这里）。
//
// 本仓比上游多几层状态，「可用量」逐条定口径（扣什么、什么时候扣）：
//
//   - 禁用（disabled）：扣光 → 0。禁用是授权/session 终态（需人工 revive），
//     余额是封号前的冻结快照、可能整包过期，它不是「能用的钱」。
//   - 暂停（paused）：**不扣**。运维临时让位，号本身健康、签到/余额刷新照常跑，
//     积分是真的，只是暂不接流量（与禁用正交，见 Status.Paused 注释）。
//   - 冷却（until / breakerUntil / degradeUntil）：**不扣**。限流是「暂时不能下单」，
//     不是「钱没了」；到期自动恢复，扣了会让面板合计在限流高峰凭空缩水。
//   - 占位（needAuth，快照恢复出只有 UID 没有凭证）：**不扣**。号在上游是活的、余额是
//     真的，补回凭证即恢复；它选不到是因为没凭证，不是因为没额度。
//   - 在途（in_flight）：**不扣**。在途请求的消耗还没计费 —— NoteModelCost 在响应
//     回来后才按 usage.credit 下账，提前按单价预测扣减会与真实扣费重复计数；
//     而 entry.credits 本身已是「签到权威值 + 两次签到之间的内插扣减」的估算量。
//   - 保留积分（reserveCredits / credit_floor 阈值）：**不扣**。那是运维策略下限
//     （余额低于阈值就不接单），不是已花掉/已冻结的钱；扣掉会让面板合计与上游余额
//     对不上，且调阈值会凭空改变总额。该状态已由 ReserveBlocked 单独透出。
//
// 结论：只有「确定拿不回来」的禁用号扣成 0，其余状态都报真实余额。
// CreditsTotal 同样过这个函数：总额度与余额来自同一份快照，禁用号一并归 0
// （含企业版 -1「不限量」哨兵 —— 不限量是套餐属性，禁用号没有可用量可言）。
func activeCredits(v int64, disabled bool) int64 {
	if disabled {
		return 0
	}
	return v
}

// modelCostsStatusLocked 收集账号的有效成本台账行（P1-anti-monopoly 可观测性）。
// 仅 modelCostTTL 内的观测进台账（过期/零值跳过，与选号读取侧同口径）；
// 模型名稳定排序。调用方必须已持有锁。
func (p *Pool) modelCostsStatusLocked(e *entry, now time.Time) []ModelCostStatus {
	if len(e.modelCost) == 0 {
		return nil
	}
	models := make([]string, 0, len(e.modelCost))
	for m, mc := range e.modelCost {
		if mc.LastSeen.IsZero() || now.Sub(mc.LastSeen) > modelCostTTL {
			continue // 过期/零值：不进台账（与选号读取侧同口径）
		}
		models = append(models, m)
	}
	if len(models) == 0 {
		return nil
	}
	sort.Strings(models)
	rows := make([]ModelCostStatus, 0, len(models))
	for _, m := range models {
		mc := e.modelCost[m]
		rows = append(rows, ModelCostStatus{
			Model:     m,
			CostPer1k: mc.CostPer1k,
			LastSeen:  mc.LastSeen,
			Samples:   mc.Samples,
		})
	}
	return rows
}

// ---------------------------------------------------------------------------
// 持久化
// ---------------------------------------------------------------------------

// rateLimitedModelsLocked 收集账号当前仍在限额的模型台账行（issue #36）。
// modelCooldowns 未到期条目按模型名稳定排序输出；全部到期/空表返回 nil。
// 调用方必须已持有锁（statusOf 只读路径持 RLock，本函数只读不写）。
func (p *Pool) rateLimitedModelsLocked(e *entry, now time.Time) []RateLimitedModel {
	if len(e.modelCooldowns) == 0 {
		return nil
	}
	// 先排序模型名，保证输出稳定（map 遍历无序）。
	models := make([]string, 0, len(e.modelCooldowns))
	for m := range e.modelCooldowns {
		models = append(models, m)
	}
	sort.Strings(models)
	rows := make([]RateLimitedModel, 0, len(models))
	for _, m := range models {
		mc := e.modelCooldowns[m]
		if !mc.Until.IsZero() && now.Before(mc.Until) {
			kind := "rate_limit"
			if strings.HasPrefix(mc.Reason, "11102") {
				kind = "model_unavailable"
			}
			row := RateLimitedModel{
				Model:  m,
				Kind:   kind,
				Until:  mc.Until,
				Reason: mc.Reason,
				// AuditOnly 必须透出（报告 #10）：这类条目**不参与选号**
				// （healthyForModel / modelCooled 都忽略它），面板若按「限流中到某时刻」
				// 展示，与路由口径相反。带上标记让前端显示「仅记录，不参与选号」。
				AuditOnly: mc.AuditOnly,
			}
			// 上游原始重置墙钟：截断后 until==resetAt 时省略（omitempty），台账只显示真实恢复时刻。
			if !mc.ResetAt.IsZero() && !mc.ResetAt.Equal(mc.Until) {
				row.ResetAt = mc.ResetAt
			}
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return rows
}

// groupMaxRunes 分组标签长度上限。面板输入框同样限 24（与账号备注同口径），
// 这里是服务端兜底：脚本直接灌超长值会让每次落盘时整份 state.json 变大。
const groupMaxRunes = 24

// remarkMaxRunes 备注上限（与 group 同口径按 rune 截断，见 SetRemark）。
const remarkMaxRunes = 200

// modelCostPruneAt 单价账本达到这个长度时在写入口做一次 TTL 清理
// （低于它时清理成本大于收益，惰性阈值即可）。
const modelCostPruneAt = 32

type RealmHealth struct {
	Total   int
	Healthy int
	Cooling int
	// Disabled 仅统计**已禁用**；Paused（暂停选号）单列——两者对监控口径不同：
	// /status 与 /metrics 的「不可用」要合并（d+p）由调用方各自加，见 countsDetailedForRealm。
	Disabled       int
	Paused         int
	InFlightFull   int
	Breaker        int
	Degraded       int
	ManualDisabled int
	ModelCooled    int
	InFlight       int
}

func (p *Pool) RealmHealth(realm string) RealmHealth {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	var h RealmHealth
	for _, e := range p.byUID {
		if realm != "" && e.a.Realm() != realm {
			continue
		}
		h.Total++
		switch {
		case e.disabled || e.paused:
			// 两者都不可选，但分开计数：disabled 是「判死」（需人工解冻），paused 是
			// 「临时让位」（照常保号）。合并口径由调用方声明（/status、/metrics 合并；
			// 面板概况分开，见 CountsDetailedWithPaused）。
			if e.disabled {
				h.Disabled++
			} else {
				h.Paused++
			}
		case !e.healthy(now):
			h.Cooling++
		default:
			h.Healthy++
			if p.inFlightFull(e) {
				h.InFlightFull++
			}
		}
		if !e.breakerUntil.IsZero() && now.Before(e.breakerUntil) {
			h.Breaker++
		}
		if !e.degradeUntil.IsZero() && now.Before(e.degradeUntil) {
			h.Degraded++
		}
		for _, mc := range e.modelCooldowns {
			if !mc.Until.IsZero() && now.Before(mc.Until) {
				h.ModelCooled++
				break
			}
		}
		h.InFlight += int(e.inFlight.Load())
	}
	return h
}

// SetGroup 设置账号分组标签（空串 = 取消分组，幂等）。纯管理维度：不参与选号 /
// 计费 / 鉴权，也不动任何冷却与计数 —— 只影响面板按组筛选与组内批量操作。
// 返回 false 表示账号不存在（供调用方区分「改成功了」与「uid 打错」）。
func (p *Pool) SetGroup(uid, group string) bool {
	group = strings.TrimSpace(group)
	if r := []rune(group); len(r) > groupMaxRunes {
		group = string(r[:groupMaxRunes])
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	if e.group == group {
		return true
	}
	e.group = group
	p.dirty.Store(true)
	return true
}

// SetRemark 设置账号的运维备注（上游 PR #178）。纯本地标注：不参与选号/路由/
// 上游请求，持久化在 state.json。返回 false 表示账号不存在。
func (p *Pool) SetRemark(uid, text string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	// 与 SetGroup 同口径按 rune 截断（审查 C5-04）：此前无上限，脚本灌超长备注会让
	// state.json 每次落盘体积膨胀、面板渲染卡顿。
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > remarkMaxRunes {
		text = string(r[:remarkMaxRunes])
	}
	e.remark = text
	p.dirty.Store(true)
	return true
}

// SlotWaitForRealm 报告「此刻选不到号**只是**因为号都在途占满」：本域存在对该模型
// 健康（未冷却/未停牌/未手动关闭）的账号，只是名额已满。这与「号在冷却」不同 ——
// 后者要等到已知的解封时刻，前者只要有一个在途请求收尾就好，通常几十毫秒到几秒。
// 调用方据此决定「等一个名额」还是直接 503（issue #117：两号池里一号撞 6004 锁模型后
// 只剩 3 个名额，第 4 个并发请求必然 503，而它只差几百毫秒就有名额）。
//
// 只看 in-flight：健康与否由 healthyForModel 判（已含 disabled/paused/手动停牌/模型
// 冷却）。积分保底挡住的号返回 false —— 等下去不会变好，不该让请求干耗。
func (p *Pool) SlotWaitForRealm(model, realm string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()
	for _, e := range p.byUID {
		if realm != "" && e.a.Realm() != realm {
			continue
		}
		if !e.healthyForModel(now, model) {
			continue
		}
		// 「只差一个在途名额」的判据（审查 C5-08）：healthyForModel 不含 inFlight
		//（账号级健康是状态机权威判定），所以这里必须显式叠加 inFlightFull，否则
		// 有空闲名额的号也会被报成「等名额」，调用方会白等一轮。
		// paused/disabled 号不单独区分：它们已被 healthyForModel 判假挡在上面，
		// 语义是「等一个会放出来的名额」，把暂停号算进来会让调用方无限等。
		// 改 healthyForModel 的口径时，这条叠加必须同步复核。
		if p.dailyCapped(e, now) {
			continue // 满额要等到次日 0 点，等名额不会变好
		}
		if p.inFlightFull(e) && !p.floorBlockedForRealmModel(e, model, realm, now) {
			return true
		}
	}
	return false
}
