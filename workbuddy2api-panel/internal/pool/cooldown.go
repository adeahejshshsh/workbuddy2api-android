// 冷却与熔断：Cooldown（固定时长账号级冷却）、CooldownSoftRate（账号级软冷却，对齐
// 上游重置时间或有界退避）、CooldownSoftForModel（模型级软冷却，对齐重置墙钟）、
// BlockModelBackoff/Clear（11102 负缓存）、软冷却封顶、熔断失败累计、签到解冻。
package pool

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/cst"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

// SetCredits 直接写余额（不做到期快照）。生产代码无调用点，仅测试与未来扩展使用；
// 负值一律钳 0（BUG-6）：与 SetCreditsDetailed 同口径，避免负余额进入选号权重与保底判定。
func (p *Pool) SetCredits(uid string, credits, total int64) {
	if credits < 0 {
		credits = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		e.credits = credits
		e.creditFrac = 0 // 权威余额到达：内插余数归零（bug-11）
		e.creditsTotal = total
		// 权威余额到达 = 「余额已知」，与 total 的数值解耦（审查 C5-10）：
		// 免费号 total == 0 也必须让 reserveBlocked 生效，否则该号永不保底。
		e.creditsKnown = true
		p.dirty.Store(true)
	}
}

// SetNickname 更新账号昵称并回写 auths 凭证文件（issue #94：上游改名后同步）。
// 昵称未变化时不写盘；uid 不存在 / 昵称为空返回 false。与 token 刷新共用
// auth 自身的锁与 SaveAtomic 原子写，无半更新窗口。
func (p *Pool) SetNickname(uid, nickname string) bool {
	if uid == "" || nickname == "" {
		return false
	}
	p.mu.RLock()
	e, ok := p.byUID[uid]
	p.mu.RUnlock()
	if !ok {
		return false
	}
	a := e.a
	a.Lock()
	// 已持写锁：这里必须直读字段。RWMutex 不可重入，调 NicknameValue() 会自死锁
	// （RLock 等自己持有的 Lock —— 上一版批量替换时真踩到过，pool 测试直接挂住）。
	prev := a.Nickname
	changed := a.Nickname != nickname
	if changed {
		a.Nickname = nickname
	}
	a.Unlock()
	if !changed {
		return false
	}
	if err := a.SaveAtomic(); err != nil {
		// 落盘失败要**回滚内存**（审查 P-19）：否则面板提示「保存失败」，界面刷新却是新昵称，
		// 重启后又回旧值——内存与磁盘长期不一致，用户不知道该信哪一个。
		a.Lock()
		a.Nickname = prev
		a.Unlock()
		log.Printf("WARN: [pool] nickname save %s: %v", uid, err)
		return false
	}
	return true
}

// NoteCheckinDone 标记账号今日已签到（签到成功与上游"今天已签到"幂等拒绝均算）。
// 记录本地日期，跨零点自然过期；不触碰冷却/禁用状态（签到与冷却域正交）。
// CheckinDoneToday 报告该账号今天是否已签到（本地记账；成功与上游幂等拒绝都算）。
// 供调度器的延后补签在重试前跳过已经签成的账号。
func (p *Pool) CheckinDoneToday(uid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	return e.lastCheckinDay == cst.Day(time.Now())
}

func (p *Pool) NoteCheckinDone(uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		// 日键按**北京时间**（报告 #4 / misakano7545 025cc107）：用宿主本地日期时，
		// 非 CST 宿主上 CST 08:00 一过，当天已签的号会在面板上回退成「未签」。
		day := cst.DayKey(time.Now())
		if e.lastCheckinDay != day {
			e.lastCheckinDay = day
			p.dirty.Store(true)
		}
	}
}

// SetCreditsDetailed 更新账号余额/总额、配置窗口内的快过架子集，以及最早未来
// 到期批次。earliestAt 为零或不在未来时清空最早批次；expiring/earliestRemaining
// 均钳到 [0, credits]，避免上游脏数据污染选号。
func (p *Pool) SetCreditsDetailed(uid string, credits, total, expiring int64, earliestAt time.Time, earliestRemaining int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		if credits < 0 {
			credits = 0
		}
		if expiring < 0 {
			expiring = 0
		}
		if expiring > credits {
			expiring = credits
		}
		now := time.Now()
		if earliestRemaining < 0 {
			earliestRemaining = 0
		}
		if earliestRemaining > credits {
			earliestRemaining = credits
		}
		if earliestAt.IsZero() || !earliestAt.After(now) || earliestRemaining == 0 {
			earliestAt = time.Time{}
			earliestRemaining = 0
		}
		e.credits = credits
		e.creditFrac = 0 // 权威余额到达：内插余数归零（bug-11）
		e.creditsTotal = total
		// 权威余额到达 = 「余额已知」，与 total 的数值解耦（审查 C5-10）：
		// 免费号 total == 0 也必须让 reserveBlocked 生效，否则该号永不保底。
		e.creditsKnown = true
		e.creditsExpiring = expiring
		e.creditsEarliestExpiry = earliestAt
		e.creditsEarliestRemaining = earliestRemaining
		p.dirty.Store(true)
	}
}

// ClearExpiringSnapshots 清空所有账号的快过期/最早到期缓存。配置窗口改变时调用，
// 避免在新快照写入前继续使用旧窗口得到的路由数据；下一次签到或余额刷新会重建。
func (p *Pool) ClearExpiringSnapshots() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.byUID {
		e.creditsExpiring = 0
		e.creditsEarliestExpiry = time.Time{}
		e.creditsEarliestRemaining = 0
	}
	p.dirty.Store(true)
}

// Cooldown 冷却账号至 now+d（即时冷却：CoolHard 余额耗尽 / CoolSoft 固定短冷却）。
//
// 重构后本入口是「固定时长的账号级冷却」，不再做两件旧事：
//   - 不再喂熔断器失败计数：熔断器只对「反复失败」（NoteError，5xx）退避。
//     软限流/余额耗尽各有权威恢复时刻（重置墙钟 / 04:00 签到），再并入"连续失败"
//     会让用户正常重试越堆越厚。熔断语义由 NoteError 唯一驱动（与 until 正交保持）。
//   - 不再做 softStreak 指数堆加：固定 d 即最终时长。CoolSoft 的精确对齐请用
//     CooldownSoftRate（有界、对齐上游重置时间）。
func (p *Pool) Cooldown(uid string, kind CoolKind, d time.Duration, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		now := time.Now()
		// 单调性（review P0-3）：冷却只允许延长，且 CoolHard 不被 CoolSoft 降级。
		// 真实串：账号 402 → 硬冷却到次日 04:00；同一账号上另一条在途请求返回 429
		// → 本函数把 until 改短成 10 分钟后、coolKind 从 CoolHard 改成 CoolSoft。
		// 后果一：零积分账号 10 分钟后回池继续撞 402（402/429 抖动，白打上游）；
		// 后果二：reviveCoolingLocked 只认 CoolHard 解冻，状态机从此错位。
		if e.coolKind == CoolHard && kind != CoolHard && now.Before(e.until) {
			// 未到期的硬冷却：软冷却既不能缩短也不能降级，只做模型豁免清理。
			// 未到期的硬冷却：只做「不降级」判断，**不动模型级台账**（bug 11）——
			// 这里清表会把其它模型尚未到期的 6004 冷却一起抹掉，解冻后这些
			// 模型立刻又被选中、再撞 429，冷却保护被削弱。
			//
			// 也不置脏（BUG-5）：这个分支没有任何字段变更，置脏只会让 startFlusher
			// 每 5 秒全量重写一次 state.json —— 纯无谓磁盘写。
			return
		}
		next := now.Add(d)
		if next.Before(e.until) {
			// 已有更长的冷却：**什么都不改**（报告 #4）。此前只保留更晚的 until，却照样
			// 覆盖 coolKind —— 一次较短的硬冷却事件能把更长的软冷却标成 hard，
			// reviveCoolingLocked 随后按 coolKind 解冻，一次余额刷新就把它提前清掉。
			return
		}
		// 「更晚但更弱」的守卫**只有上面那一处**（审查 C5-22）：此前这里还写了一遍
		// 完全相同的条件 `e.coolKind == CoolHard && kind != CoolHard && now.Before(e.until)`，
		// 而两处之间没有任何字段变更 —— 第二处永远不可能成立，是死代码。
		// 危险之处不是冗余本身：后来的人若在中间插入字段修改（比如先清模型豁免），
		// 第二处会「突然」开始生效，行为随改动漂移且无从推断。删掉它，把语义
		// 钉在唯一一处守卫上（CoolHard 不被 CoolSoft 降级/缩短，见上方注释）。
		e.until = next
		e.coolKind = kind
		e.reason = reason
		// 非模型级冷却入口：清空会参与路由的模型级冷却，避免上一次
		// 模型豁免泄漏到账号级冷却上；AuditOnly 条目不影响路由，保留展示。
		clearRoutingModelCooldownsLocked(e)
		p.dirty.Store(true)
	}
}

// CooldownSoftForModel 429 的**模型级**软冷却入口（issue #31）：把该模型的冷却截止
// 精确对齐到上游重置墙钟（不做指数堆加、不做 softStreak 计数）。
//
//   - resetAt 非零（带解析时间）→ modelCooldowns[model].Until = min(resetAt,
//     now+softRateMax)，ResetAt 记录上游原始墙钟（台账 ResetAt）。不写 until
//     （全账号级冷却不受模型级限流污染），切模型即可用（模型豁免）。
//   - resetAt 零值（无时间文案）→ **固定 base**（cappedSoftUntilLocked：零 resetAt
//     给 now+base，封顶 softRateMax），**不做指数翻倍**；且**在软冷却中**（until 未
//     到期）时不推进/不延长（兜底探测不再把冷却越堆越厚）。不记录模型（不豁免）。
//     注意：handler 调用本函数时 model 恒非空，所以生产路径走的是「模型级固定 base」
//     那条，softStreak++ 只存在于 model=="" 的账号级分支。调 cooldown.soft_rate
//     调的是「每次固定冷却时长」，不是「退避基数」。
//
// 与旧实现的差异：有上游重置时间时绝对不做指数堆加；无重置时间时，「冷却中兜底
// 探测再 429」不再 softStreak++ 翻倍——这正是用户「全池被推到 2h 封顶」的元凶。
func (p *Pool) CooldownSoftForModel(uid string, base time.Duration, resetAt time.Time, model, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		now := time.Now()
		// 空模型名不得写进模型冷却表（review P2-13）：modelCooldowns[""] 的 Until
		// 非零且非 AuditOnly 会让 modelExempt() 恒真，把 /healthz 的
		// ServableForRealm 带偏（账号实际被限流却报可服务）。
		// 但不能整个 return —— 无重置时间的那条路本来就是「账号级软冷却」，
		// 与模型名无关（下面 else 分支），早期版本的守卫直接 return 会把它一起关掉。
		// 未到期的硬冷却（余额耗尽）不被模型级软限流降级/缩短（issue B3）：
		// 与 CooldownSoftRate 同一道守卫。此前这条 else 分支是**赋值**——
		// 硬冷却到次日 04:00 的号会被 6004 砍成默认 10 分钟，提前回池继续撞 402；
		// 且 coolKind 被改成 CoolSoft，reviveCoolingLocked 只认 CoolHard，状态机错位。
		if e.coolKind == CoolHard && now.Before(e.until) {
			// 未到期的硬冷却：只做「不降级」判断，**不动模型级台账**（bug 11）——
			// 这里清表会把其它模型尚未到期的 6004 冷却一起抹掉，解冻后这些
			// 模型立刻又被选中、再撞 429，冷却保护被削弱。
			//
			// 也不置脏（BUG-5）：这个分支没有任何字段变更，置脏只会让 startFlusher
			// 每 5 秒全量重写一次 state.json —— 纯无谓磁盘写。
			return
		}
		// 只要给了模型名就走**模型级**（报告 #3）：resetAt 为空只是「不知道上游何时
		// 恢复」，不等于「整个账号都不可用」。此时 Until 由有界退避算出
		// （cappedSoftUntilLocked 对零值 resetAt 会回落到 now+base，再受 soft_rate_max 封顶）。
		if model != "" {
			// 有上游重置时间：冷却截止 = min(resetAt, now+softRateMax)，不做指数放大。
			if e.modelCooldowns == nil {
				e.modelCooldowns = map[string]modelCooldown{}
			}
			// Hits 必须继承（review #8）：整体覆盖会把 11102 的 6h→12h→24h 退避
			// 打回 6h —— 一次 6004 就抹掉了「这个模型反复不可用」的历史。
			// 与 CooldownModelBusy / RecordModelRateLimitAudit 同口径。
			prev := e.modelCooldowns[model]
			until := p.cappedSoftUntilLocked(now, resetAt, base)
			// 只延长不缩短（审查 C4）：11102 的 6h→12h→24h 退避与 6004 的短窗共用同一张表，
			// 整体覆盖会让一次 429 把更长的冷却**砍短**，账号被提前派回撞同一个模型。
			if prev.Until.After(until) {
				until = prev.Until
			}
			e.modelCooldowns[model] = modelCooldown{
				Until:   until,
				ResetAt: resetAt,
				Reason:  reason,
				Hits:    prev.Hits,
				// AuditOnly 也要继承：原本「只记账不参与选号」的条目不该被一次 6004
				// 升级成参与路由（反之亦然，见 RecordModelRateLimitAudit 的守卫）。
				AuditOnly: prev.AuditOnly,
			}
		} else {
			// 无解析时间（普通软冷却）：有界退避（base 起按 softStreak 翻倍、封顶
			// softRateMax）。注意：**在软冷却中**（until 未到期）时不推进/不延长。
			if e.coolKind != CoolSoft || !now.Before(e.until) {
				d := p.softDurationLocked(base, e.softStreak+1)
				e.softStreak++
				// 冷却只延长（issue B3）：与 Cooldown/CooldownSoftRate 同一总原则。
				if next := now.Add(d); next.After(e.until) {
					e.until = next
				}
			}
			e.coolKind = CoolSoft
			e.reason = reason
			// **不要**清模型台账（报告 #7）：此前这里调 clearRoutingModelCooldownsLocked，
			// 把该账号上其它模型尚未到期的 6004 冷却一并删掉 —— 账号级冷却到期后这些
			// 模型立刻又被选中、再撞 429，/status 的 model_locks 也提前消失。
			// 账号级冷却本身已经挡住选号，无需在此清表。
		}
		p.dirty.Store(true)
	}
}

// RecordModelRateLimitAudit 记录无法参与模型路由的 6004 展示项。
// 典型场景是 6004 没有可解析重置时间：账号仍按原有有界退避冷却，
// 本方法只把模型名挂到 e.until 上供账号页展示，不影响 healthyForModel。
func (p *Pool) RecordModelRateLimitAudit(uid, model, reason string) {
	if uid == "" || model == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	now := time.Now()
	if old, exists := e.modelCooldowns[model]; exists && !old.AuditOnly && old.Until.After(now) {
		return // 已有真实模型冷却，审计记录不得覆盖路由截止
	}
	until := e.until
	if until.IsZero() || !until.After(now) {
		until = now.Add(p.softRateMaxOr())
	}
	if e.modelCooldowns == nil {
		e.modelCooldowns = make(map[string]modelCooldown)
	}
	e.modelCooldowns[model] = modelCooldown{
		Until:     until,
		Reason:    reason,
		AuditOnly: true,
	}
	p.dirty.Store(true)
}

// 14003「模型繁忙」的停车窗口（misakano7545 `f728859a`）：displayMsg 是
// 「模型繁忙，请换模型或稍后重试」，而它是**间歇**的 —— 生产日志里同一分钟既有
// 14003 也有成功。首档取 10s 而不是分钟级：三个号冷却叠在一起时，60s 首档会把
// 10 秒的抖动放大成一整段客户端可见的断流。同一 (号,模型) 反复命中再翻倍、封顶 1m。
const (
	modelBusyBase = 10 * time.Second
	modelBusyMax  = time.Minute
)

// CooldownModelBusy 写入 (账号, 模型) 的短窗口冷却（14003 模型繁忙）。
// 只挡这个模型，不动账号级健康 —— 号是好的，只是这个模型此刻忙。
func (p *Pool) CooldownModelBusy(uid, model, reason string) {
	if uid == "" || model == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	now := time.Now()
	prev := e.modelCooldowns[model]
	win := modelBusyBase
	for i := 0; i < prev.Hits && win < modelBusyMax; i++ {
		win *= 2
	}
	if win > modelBusyMax || win <= 0 {
		win = modelBusyMax
	}
	until := now.Add(win)
	if prev.Until.After(until) {
		until = prev.Until // 已有更长的冷却（6004/11102）不要被缩短
	}
	if e.modelCooldowns == nil {
		e.modelCooldowns = make(map[string]modelCooldown)
	}
	mc := modelCooldown{Until: until, Reason: reason, Hits: prev.Hits + 1}
	// 既有条目可能来自更具体的来源（6004 有上游权威重置时刻 / 11102 是确定性负缓存）：
	// 用 14003 的短窗口整体覆盖会把它们降级成「模型繁忙」，原因与 ResetAt 一起丢
	// （报告 #5）。这里只延长 Until，其余字段按「更具体者优先」保留。
	if !prev.ResetAt.IsZero() {
		mc.ResetAt = prev.ResetAt
	}
	// AuditOnly 也必须继承（报告 #9）：原本「只记账、不参与选号」的 6004 条目，
	// 被一次 14003 覆盖后若不继承该标志，会变成真正拦路由的模型冷却 ——
	// 账面上「升级了」，行为上却把号从该模型上挡掉了。
	mc.AuditOnly = prev.AuditOnly
	switch {
	case strings.Contains(prev.Reason, "6004"), strings.Contains(prev.Reason, "11102"),
		strings.Contains(prev.Reason, "11158"):
		mc.Reason = prev.Reason
	}
	e.modelCooldowns[model] = mc
	p.dirty.Store(true)
}

// clearRoutingModelCooldownsLocked 删除参与选号豁免的模型冷却，保留 AuditOnly 台账。
// 调用方必须已持有 p.mu 写锁。
func clearRoutingModelCooldownsLocked(e *entry) {
	for model, mc := range e.modelCooldowns {
		if mc.AuditOnly {
			continue
		}
		// 11102/11158 条目是**与账号冷却无关的上游事实**（这个号就是用不了这个模型），
		// 不能因为一次 60s 的账号级软冷却就删掉（bug 1）：连 Hits 一起丢会让 6h→12h→24h
		// 的退避从零重学（与 pruneExpiredModelCooldowns 刻意保留 Hits 冲突），
		// 并且下次请求会再去撞同一个必然失败的模型。账号级 until 生效时 healthy()
		// 本就恒 false，留着这些条目不会让"模型豁免"漏到账号级冷却里。
		if strings.HasPrefix(mc.Reason, "11102") || strings.HasPrefix(mc.Reason, "11158") {
			continue
		}
		delete(e.modelCooldowns, model)
	}
	if len(e.modelCooldowns) == 0 {
		e.modelCooldowns = nil
	}
}

// modelBlock TTL 常量（11102 负缓存退避）：
// 首次命中 2m；半开到期后允许放行重试，再次命中 TTL = base × 2^min(hits-1, shift)；
// 封顶 10m。该模型请求成功即由 BlockModelClear 清除。
//
// 为什么从 6h/24h 缩到 2m/10m（上游 2026-10-28）：11102 不总是「这号真没这模型」——
// 路径级差异、上游瞬时抖动、分类误判都会给同一个码。原参数把一次误判放大成
// (账号,模型) 锁死 6 小时，多号轮一圈就是**整池该模型 503**，而实测同一账号两分钟
// 就恢复。退避保留（Hits 指数退避到 10m 封顶），真没模型的号不会变成每请求重试。
const (
	modelBlockBaseTTL = 2 * time.Minute
	modelBlockShift   = 4
	modelBlockMaxTTL  = 10 * time.Minute
)

// BlockModelBackoff 11102「该后端无此模型」的 (账号, 模型) 负缓存入口
// （handler.applyErrorPolicy 调用）。复用 modelCooldowns 机制（不新建平行状态）：
// 写 modelCooldowns[model]，Until 为指数退避 TTL，选号侧 healthyForModel 自动对该
// 账号避开该模型。
//
// 语义与 6004 正交：6004 是「模型被限流、对齐重置墙钟」，本入口是「官方确定该后端
// 无此模型、重试无意义，只能换模型/换账号」。resetAt 无需传（11102 无重置文案），
// ResetAt 保持零值，与 6004 台账共用 Until 判定——11102 条目会以 11102 reason 出现在
// /status 台账，运维可见。
func (p *Pool) BlockModelBackoff(uid, model, reason string) {
	if uid == "" || model == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	now := time.Now()
	var prev modelCooldown
	if e.modelCooldowns != nil {
		prev = e.modelCooldowns[model]
	}
	// Hits 只对 11102 条目有意义（6004 条目 Hits 恒 0），所以混用不会把退避跳档。
	hits := prev.Hits + 1
	ttl := modelBlockBaseTTL
	if d := ttl * (1 << uint(min(hits-1, modelBlockShift))); d < modelBlockMaxTTL {
		ttl = d
	} else {
		ttl = modelBlockMaxTTL
	}
	until := now.Add(ttl)
	// **只延长不缩短**：同一个 (账号, 模型) 上可能已有 6004 条目（Until 是上游重置
	// 墙钟，可达数小时，带 ResetAt）。整体覆盖会把 6 小时保护砍成 11102 的 2 分钟
	// TTL，并丢掉 ResetAt —— 2 分钟后这个号又被派到该模型、再撞一次 6004。
	// 与 Cooldown / CooldownSoftRate / CooldownModelBusy 三处的守卫同一口径。
	if prev.Until.After(until) {
		// 保留更长的截止时刻与上游重置墙钟（ResetAt 对 /status 与豁免判定都有用），
		// 但把语义换成 11102 的**硬阻断**：原条目可能是 AuditOnly 的 6004（只展示、
		// 不参与选号），而 11102 是「该后端确定没有这个模型」，必须真的避开。
		prev.AuditOnly = false
		prev.Reason = reason
	} else {
		prev = modelCooldown{Until: until, Reason: reason}
	}
	prev.Hits = hits
	if e.modelCooldowns == nil {
		e.modelCooldowns = map[string]modelCooldown{}
	}
	e.modelCooldowns[model] = prev
	p.dirty.Store(true)
}

// BlockModelClear 清除 (账号, 模型) 的 11102 负缓存条目（该模型实测又通了）。半开探测
// 或正常请求对该模型成功后调用（handler 成功路径）。只清 11102 条目、不碰 6004 独立
// 冷却表——6004 有自身上游重置墙钟语义，成功不该抹掉。reason 前缀判定区分两者：
// 11102 条目的 reason 恒以 "11102" 开头（见 upstream.BlockModelReason）。
func (p *Pool) BlockModelClear(uid, model string) {
	if uid == "" || model == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok || len(e.modelCooldowns) == 0 {
		return
	}
	mc, exists := e.modelCooldowns[model]
	// 11102（模型不存在）与 11158（账号等级不够）都是"官方确定、重试无意义"的负缓存：
	// 该模型实测又通了就一起清。6004 仍不动（有自身上游重置墙钟语义）。
	if !exists || !(strings.HasPrefix(mc.Reason, "11102") || strings.HasPrefix(mc.Reason, "11158")) {
		return
	}
	delete(e.modelCooldowns, model)
	if len(e.modelCooldowns) == 0 {
		e.modelCooldowns = nil
	}
	p.dirty.Store(true)
}

// ClearCooldown 运维手动解冷却（面板「按模型解冻」入口，上游 #687）。
//
// model 非空：只删该模型的冷却条目。6004 重置墙钟、14003 短窗、11102 负缓存共用
// modelCooldowns 这一张表，所以一次 delete 覆盖三类；同号其他模型与账号级 until
// 一律不动（解一个模型的冷却不该把整号放回池子）。
//
// model 为空：账号级 until/coolKind/reason/softStreak 一并清，且**连 11102/11158
// 负缓存也清**——本仓 clearCoolingLocked 刻意只清 6004 族（负缓存是「官方确定、
// 重试无意义」的事实），而运维点「清整个冷却域」时那两条同样是他要解的。
//
// 两种情况都**不**动 disabled / paused / 熔断 / 连败降权——要「无条件恢复」走
// Revive（state.go）。这是与 Revive 的刻意分工。
//
// 返回 false 仅表示 uid 不存在；条目本来就不存在时返回 true（幂等，面板可重试）。
func (p *Pool) ClearCooldown(uid, model string) bool {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return false
	}
	model = strings.TrimSpace(model)
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byUID[uid]
	if !ok {
		return false
	}
	changed := false
	if model == "" {
		if !e.until.IsZero() || e.coolKind != 0 || e.softStreak != 0 || len(e.modelCooldowns) > 0 {
			e.clearCoolingLocked()
			// clearCoolingLocked 只清 6004 族（见 transition.go），手动清整域要连负缓存一起。
			e.modelCooldowns = nil
			changed = true
		}
	} else if _, exists := e.modelCooldowns[model]; exists {
		delete(e.modelCooldowns, model)
		if len(e.modelCooldowns) == 0 {
			e.modelCooldowns = nil // 与 clearRoutingModelCooldownsLocked 同形：空表回落 nil，落盘省略
		}
		changed = true
	}
	if changed {
		p.dirty.Store(true)
	}
	return true
}

// ModelBlockStatus 描述某模型在全池范围内因模型级冷却而不可选的情况。
type ModelBlockStatus struct {
	Blocked bool      // true = 每个非禁用账号都对该模型处于冷却中
	Reason  string    // 冷却原因（通常为上游原文，如 "11102 model ... not found"）；取最早解封的那条
	Until   time.Time // 最早解封时间（零值 = 上游未给重置时刻）
	Count   int       // 因此被挡的账号数
	// Reasons 每个被挡账号的锁因（与 Count 等长）。Reason 只有一条，分不清「全池
	// 是不是同一个原因」；调用方按需聚合（如「是不是清一色用量配额 6004」）。
	Reasons []string
}

// ModelBlocked 报告该模型是否在全池范围内被模型级冷却挡住。
//
// 为什么需要它：选号失败时客户端只会拿到 no_healthy_account（"没有可用账号"），
// 但真实原因常常是「号都在、只是都对这个模型关闭」。两者对调用方的处置完全不同
// ——前者该等，后者换个模型才有用——此前却无法区分：首次请求还能看到上游原文
// （lastErr 非空），一旦负缓存写入，后续请求 lastErr 为空，就只剩"池子没号"
// （issue #102 附带发现 1）。上游原文与解封时间在那里被丢掉。
//
// 跨 realm 判定：调用方失败前已依次尝试过各域，所以只要有**任意**账号还能服务该
// 模型，就不能算全池阻塞 —— 此时返回 Blocked=false，让上层继续用原有的
// no_healthy_account 文案（选号失败另有原因：在途占满/积分保底/账号级冷却）。
//
// 口径必须与选号一致：用 modelCooled 而非直接查 map，这样 AuditOnly 条目
// （只审计不拦截）不会被误报成阻塞。
func (p *Pool) ModelBlocked(model string) ModelBlockStatus {
	return p.ModelBlockedForRealm(model, "")
}

// ModelBlockedForRealm 与 ModelBlocked 同义，但只统计**本域**账号（bug #3）。
//
// 为什么必须分域：不分域时，一个 global:xxx 请求即便所有 global 号都被该模型冷却
// 挡住，也会因为某个 CN 号"没被冷却"而判为未阻塞 → 最终落 503 no_healthy_account，
// 客户端按"服务端过载"无限重试；而正确处置是换模型（400 model_unavailable）。
// 分域口径与 ModelLockView 一致。realm 为空 = 不分域（旧行为）。
func (p *Pool) ModelBlockedForRealm(model, realm string) ModelBlockStatus {
	if model == "" {
		return ModelBlockStatus{}
	}
	// 纯只读聚合，用读锁（bug 6）：这函数恰好在「每次选号失败」的出口被调用，
	// 写锁会让模型限流风暴把并发的 pick / /status / /healthz 一起串行堵住，
	// 失败越多越慢。函数体内无写、无回调、不重入 pool 的其它加锁方法。
	p.mu.RLock()
	defer p.mu.RUnlock()
	now := time.Now()

	var st ModelBlockStatus
	for _, e := range p.byUID {
		// 暂停选号（paused）号与禁用号同口径跳过：它此刻不可选，「能服务」的
		// 证明不成立——否则一个暂停的健康号会掩盖「其余号全被模型级冷却挡住」。
		if e.disabled || e.paused || e.needAuth {
			// 禁用/暂停号不参与（它们的不可用与模型无关）；needAuth 占位号同理（bug #4）：
			// 它永远选不到，却能让 !modelCooled 命中并 return 空状态 —— 于是"全池号都被
			// 模型级冷却挡住"会被误报成"池子没号"回 503 no_healthy_account，
			// 客户端会无限重试，而正确语义是 400 model_unavailable（换模型才有用）。
			continue
		}
		if realm != "" && e.a != nil && e.a.Realm() != realm {
			continue // 别的域的号不能给"本域可服务"作证
		}
		if !e.modelCooled(now, model) {
			// 还有账号能服务这个模型 → 不是模型级阻塞。
			return ModelBlockStatus{}
		}
		st.Count++
		if mc, ok := e.modelCooldowns[model]; ok {
			st.Reasons = append(st.Reasons, mc.Reason)
			// 取最早解封：那才是"再等多久值得重试"的答案。Reason 跟着这条走，
			// 保证「原因」与「解锁时刻」出自同一个账号，不会张冠李戴。
			if !mc.Until.IsZero() && (st.Until.IsZero() || mc.Until.Before(st.Until)) {
				st.Until = mc.Until
				st.Reason = mc.Reason
			}
		}
	}
	if st.Reason == "" && len(st.Reasons) > 0 {
		// 全都没有解封时刻（如 14003 无墙钟的有界退避）：退回第一条，
		// 保持「Blocked 必有 Reason」的既有语义。
		st.Reason = st.Reasons[0]
	}
	if st.Count == 0 {
		// 池里压根没有非禁用账号：这是"真的没号"，不是模型问题。
		return ModelBlockStatus{}
	}
	st.Blocked = true
	return st
}

// CooldownSoftRate 429/限流文案的**账号级**软冷却入口（handler.applyErrorPolicy 调用）。
//
// 语义：
//   - resetAt 非零（上游带权威重置时间，无论 6004 还是 11140 rate-limiting）→
//     账号级直到该墙钟（截断到 softRateMax，绝不指数堆加）；**不**在
//     modelCooldowns 记模型（账号级语义，不产生切模型豁免——普通账号级限流不该
//     因切模型绕过）。
//   - resetAt 零值且**不在冷却中**（首次/恢复后的新限流）→ 有界退避：按 softStreak
//     指数退避并封顶 softRateMax。softStreak 只在真正进入一次新冷却时计数，由
//     NoteSuccess/reviveCoolingLocked 清零（既有恢复语义）。
//   - resetAt 零值且**已在软冷却中**（兜底探测再次撞 429）→ 不推进 streak、不延长
//     until：用户重试/并发兜底探测不得把冷却越堆越厚——这正是旧实现「越重试越冷、
//     全池被推到 2h 封顶」的元凶（每次探测都 softStreak++ 指数翻倍）。
func (p *Pool) CooldownSoftRate(uid string, base time.Duration, resetAt time.Time, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.byUID[uid]; ok {
		now := time.Now()
		// 未到期的硬冷却（余额耗尽）不被软限流降级/缩短：否则零积分账号 10 分钟后
		// 回池继续撞 402，形成 402/429 抖动（review P0-3）。
		if e.coolKind == CoolHard && now.Before(e.until) {
			// 未到期的硬冷却：只做「不降级」判断，**不动模型级台账**（bug 11）——
			// 这里清表会把其它模型尚未到期的 6004 冷却一起抹掉，解冻后这些
			// 模型立刻又被选中、再撞 429，冷却保护被削弱。
			//
			// 也不置脏（BUG-5）：这个分支没有任何字段变更，置脏只会让 startFlusher
			// 每 5 秒全量重写一次 state.json —— 纯无谓磁盘写。
			return
		}
		if !resetAt.IsZero() {
			next := p.cappedSoftUntilLocked(now, resetAt, base)
			if next.After(e.until) || !now.Before(e.until) {
				e.until = next // 只延长，不缩短
			}
		} else if e.coolKind != CoolSoft || !now.Before(e.until) {
			// 新限流（不在有效软冷却中）：推进有界退避；兜底探测（仍在软冷却中）不翻倍。
			d := p.softDurationLocked(base, e.softStreak+1)
			e.softStreak++
			e.until = now.Add(d)
		}
		e.coolKind = CoolSoft
		e.reason = reason
		clearRoutingModelCooldownsLocked(e) // 账号级软冷却：清路由豁免，保留审计台账
		p.dirty.Store(true)
	}
}

// cappedSoftUntilLocked 把上游给的恢复时刻换算成冷却截止，**两个上限分工**：
//
//   - resetAt 在未来 → 截止 = min(resetAt, now+softResetMax)。
//     softResetMax 默认 24h，只挡「明显荒谬的解析结果」（脏缓存文案、时钟错乱），
//     正常的上游重置墙钟（几小时 ~ 一天）原样采用。
//   - resetAt 已过期 / 零值 → 截止 = min(now+base, now+softRateMax)，走有界退避。
//
// 为什么要拆（2026-10-23 实测）：上游 429 文案写着「将在 2026-10-23 16:26:37 UTC+8
// 重置」（≈10 小时后），而当时两个语义共用 soft_rate_max=2h —— 号 2 小时就回池，
// 冷却一过立刻再撞 6004，客户端表现为「一直 429、永远好不了」。指数退避的 2h 封顶是
// 对的（防止无重置时间时越堆越厚），但不能拿来截断上游的权威时刻。
//
// 调用方必须已持有 p.mu。
// base 是调用方给的退避基数：resetAt 已经过期时用它兜底，绝不再返回「1ms」。
//
// 为什么需要 base（bug #3）：上游文案里的重置时刻落后于本机时钟（手机时间偏移、
// 容器时区漂移、或上游把缓存过的旧 429 正文又吐了一遍）时，原实现直接
// `now.Add(time.Millisecond)` —— 被限流的号 1ms 后就回到选号池，handler 的
// rotateBackoff 只等 0.5~1s，同一个号立刻又被选中，限流保护形同虚设；而且这条
// 分支不推进 softStreak，连退避都不会触发。
func (p *Pool) cappedSoftUntilLocked(now, resetAt time.Time, base time.Duration) time.Time {
	resetCap := now.Add(p.softResetMaxOr())
	backoffCap := now.Add(p.softRateMaxOr())
	if resetAt.After(resetCap) {
		return resetCap // 荒谬的远期时刻：按上限处理，不锁死几天
	}
	if resetAt.After(now) {
		return resetAt // 上游权威时刻：原样采用（这是本函数的主路径）
	}
	if base <= 0 {
		base = time.Minute
	}
	if next := now.Add(base); next.Before(backoffCap) {
		return next
	}
	return backoffCap
}

// softRateMaxOr 返回生效的 softRateMax（未注入时按默认 2h），供封顶计算。
// 调用方必须已持有 p.mu。
func (p *Pool) softRateMaxOr() time.Duration {
	if p.softRateMax > 0 {
		return p.softRateMax
	}
	return defaultSoftRateMax
}

// softResetMaxOr 返回生效的 softResetMax（未注入时按默认 24h），供「上游权威重置
// 墙钟」的合理性上限使用。与 softRateMaxOr 分开：一个管权威时刻，一个管退避封顶。
// 调用方必须已持有 p.mu。
func (p *Pool) softResetMaxOr() time.Duration {
	if p.softResetMax > 0 {
		return p.softResetMax
	}
	return defaultSoftResetMax
}

// softDurationLocked 按连续软冷却次数把基数 d 指数放大：d << (streak-1)，封顶 softRateMax。
// softRateMax 未注入（<=0）时按 defaultSoftRateMax 算。streak<=1 时原样返回 d。
// 左移位数受 softStreakShiftMax 限制，避免 streak 极大时移位溢出。
// 调用方必须已持有 p.mu。
func (p *Pool) softDurationLocked(d time.Duration, streak int) time.Duration {
	if streak <= 1 {
		return d
	}
	shift := streak - 1
	if shift > softStreakShiftMax {
		shift = softStreakShiftMax
	}
	d <<= shift
	max := p.softRateMax
	if max <= 0 {
		max = defaultSoftRateMax
	}
	if d > max || d <= 0 { // d<=0：左移溢出成负数/零，同样按封顶兜底
		d = max
	}
	return d
}

// recordBreakerFailureLocked 累计一次熔断失败；达到阈值则按指数退避熔断。
// 熔断与冷却（until）解耦：冷却按错误类别给固定时长，熔断则对"反复失败"逐次加长封禁。
// 调用方必须已持有 p.mu。
func (p *Pool) recordBreakerFailureLocked(e *entry) {
	e.fails++
	if e.fails < p.breakerThreshold {
		return
	}
	// 配置兜底（审查 C5-24）：`breakerCooldown`/`Max` 若为 0（未注入 / 显式清零），
	// 原实现的循环第一轮就把 d 归零 → `breakerUntil = now`，熔断**静默失效**；
	// 若 Max 极大，d 连续翻倍还会溢出成负数。这里先把两者夹到安全区间。
	d := p.breakerCooldown
	if d <= 0 {
		d = defaultBreakerCooldown
	}
	maxD := p.breakerCooldownMax
	if maxD <= 0 {
		maxD = defaultBreakerCooldownMax
	}
	if maxD < d {
		maxD = d
	}
	for i := 0; i < e.retryCount; i++ {
		if d > maxD/2 { // 再翻倍必超上限：直接夹住，顺便避免溢出
			d = maxD
			break
		}
		d *= 2
		if d >= maxD {
			d = maxD
			break
		}
	}
	// 触发熔断：重置失败计数供下一轮重新累计；retryCount 递增放大退避指数。
	e.fails = 0
	e.retryCount++
	e.breakerUntil = time.Now().Add(d)
	// 熔断让账号临时出池：此前零日志，运维只能靠「面板上号变灰了」发现，
	// 事后连触发时刻与退避档位都查不到。
	log.Printf("WARN: [pool] 熔断触发 acct=%s until=%s（退避 %s，第 %d 轮）——账号临时出池，期间不参与选号",
		logfmt.Label(e.a.UID, e.a.NicknameValue()), e.breakerUntil.Format(time.RFC3339), d, e.retryCount)
}

// CooldownUntilTomorrow4AM 硬冷却截止时刻。**名不副实**（BUG-18）：实际是
// 「当天 09:00 / 次日 04:00 / 次日 09:00」三选一（见函数体），不是恒定次日 04:00。
// 保留函数名是为了不动调用点；读日志 kind=hard_credit 判断解冻时刻时以 until 为准。
// 用于 ErrHardCredit 场景：积分耗尽账号等签到任务（09:00/21:00）恢复。
func (p *Pool) CooldownUntilTomorrow4AM(uid string, reason string) {
	// 用北京时间算「次日 04:00 / 当天 09:00」（misakano7545 `025cc107`）：
	// 按宿主时区算时，UTC 主机上的 04:00 会落在 CST 12:00，签到早结束、白等 8 小时。
	now := cst.Now()
	p.Cooldown(uid, CoolHard, nextHardCooldownDeadline(now).Sub(now), reason)
}

// nextHardCooldownDeadline 返回「下一次签到之后」的硬冷却截止时刻（同 now 时区）。
//
//   - 09:00 前 → 当天 09:00（当天第一个签到点，签到即 ReenableIfCredits 解冻）；
//   - 09:00 后 → 次日 04:00（当天 21:00 的签到也会提前解冻）。
//
// 为什么不是固定的"最近一个 04:00"：签到时点是 09:00 / 21:00，04:00 时余额仍是 0 ——
// 凌晨撞 402 的号若 04:00 就回池，必然再撞一次然后被推到次日 04:00（面板显示"冷却到
// 明天"，而当天 09:00 签到其实已经解冻了，中间 04:00–09:00 白打一次上游）。
// time.Date 对日溢出自动进位（月末→下月 1 号、年末→下年 1 号），覆盖跨日/跨月/跨年。
func nextHardCooldownDeadline(now time.Time) time.Time {
	h := now.Hour()
	if h < 9 { // 当天 09:00 还没到
		return time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, now.Location())
	}
	if h >= 21 {
		// 21:00 已过：下一次签到是**次日 09:00**（bug #5）。原先一律给次日 04:00，
		// 比签到早 5 小时 —— 回池时余额仍是 0，必然再撞一次 402 再被硬冷却一轮。
		return time.Date(now.Year(), now.Month(), now.Day()+1, 9, 0, 0, 0, now.Location())
	}
	return time.Date(now.Year(), now.Month(), now.Day()+1, 4, 0, 0, 0, now.Location())
}

// ReenableIfCredits 签到/余额刷新后解冻：仅当 remain > 0 且账号非禁用时，解冻
// **余额耗尽冷却**（CoolHard）。软限流（CoolSoft）与模型级台账（modelCooldowns）
// 不在此清除——它们的恢复证据是上游重置墙钟到期，不是余额恢复（余额刷新周期
// 任务每 5 分钟到达这里，全清会把限流冷却实际寿命压到一个刷新周期内）。
// 注意：不碰熔断器——熔断到期（breakerUntil 过期）或下次 chat 成功（NoteSuccess）才恢复。
// reviveCoolingLocked 已迁至 transition.go（状态机迁移唯一权威实现）。

// QuotaWindowReasonPrefix 是「按上游窗口百分比主动停车」写进 modelCooldowns 的
// Reason 前缀（#305）。服务端据此把「全池该模型都被它挡住」判成额度类而不是
// 普通模型阻塞——两种情形给客户端的建议相反（等窗口重置 vs 换模型）。
const QuotaWindowReasonPrefix = "quota window "

// NoteModelQuota 上游 usage.quota 报来该 (账号, 模型) 24h 窗口已用 percent、窗口在
// resetAt 结束；达到 pool.model_quota_skip_percent 就把这个组合停车到 resetAt。
//
// 与 6004 共用同一张模型冷却表：选号跳过、面板可见、到点由窗口探针重新起窗，
// 差别只是「不用先撞一次墙」——上游把百分比放在每条响应的 usage 里，撞墙前就能避开。
//
// 两个已知边界：percent 是整数（1% 粒度），阈值以下仍会烧到接近耗尽；shared_models
// 非空（多模型共享一个窗口）时只停当前这个模型，兄弟模型照样能烧同一份额度。
func (p *Pool) NoteModelQuota(uid, model string, percent int, resetAt time.Time) {
	if uid == "" || model == "" || percent <= 0 || resetAt.IsZero() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.modelQuotaSkipPercent <= 0 || percent < p.modelQuotaSkipPercent {
		return
	}
	now := time.Now()
	if !resetAt.After(now) {
		return // 窗口已经结束：下一条响应会给出新的百分比，不必留一条过期停车
	}
	e, ok := p.byUID[uid]
	if !ok {
		return
	}
	if old, ok := e.modelCooldowns[model]; ok && !old.AuditOnly && old.Until.After(resetAt) {
		return // 已有更晚的截止（6004 原文会比我们先到）：保留它，不缩短
	}
	if e.modelCooldowns == nil {
		e.modelCooldowns = map[string]modelCooldown{}
	}
	e.modelCooldowns[model] = modelCooldown{
		Until:   resetAt,
		ResetAt: resetAt,
		Reason:  fmt.Sprintf("%s%d%% used", QuotaWindowReasonPrefix, percent),
	}
	p.dirty.Store(true)
	// 一行 INFO：停车是主动避让，运维得能看出「这个号这个模型为什么突然不接了」。
	log.Printf("INFO: [pool] quota window: %s model=%s %d%% used (threshold %d%%), parked until %s",
		logfmt.Label(uid, e.a.Nickname), model, percent, p.modelQuotaSkipPercent, resetAt.Format(time.RFC3339))
}
