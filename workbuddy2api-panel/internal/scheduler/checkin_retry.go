package scheduler

import (
	"context"
	"log"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/taskhist"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// checkinRetryDelays 瞬时失败后的延后补签节奏：从本批结束起算的**绝对偏移**。
//
// 为什么需要独立于 DailyCheckin 的内联重试：后者只等 2s/4s（retryBillingTransient），
// 而线上实测的上游形态是 500 + code 10001「签到失败，请稍后重试」——这类要求「稍后」
// 的失败需要分钟级沉降，6 秒内三次全败，之后要等 21:00 的下一轮排程（12 小时后），
// 中间这段时间账号当天的签到就是没有的（漏一天就是断连登）。
//
// 为什么只有两轮：21:00 的正式排程是天然的第二次机会，再加轮次收益递减、而每轮都是
// 真实写调用。10 分钟覆盖「刚结算完的抖动」，40 分钟覆盖「上游处理慢」，两轮之后仍失败
// 基本是账号或上游的系统性问题，靠重试解决不了，落 WARN 让运维看见。
//
// 变量而非常量：测试要把它压到毫秒级，避免真等 40 分钟。
var checkinRetryDelays = []time.Duration{10 * time.Minute, 40 * time.Minute}

// checkinOne 对单个 CN 账号执行签到（不含余额查询）。
//
// 返回 done=今天确实已签（成功 / 上游幂等拒绝都算），err 是真实失败原因，供调用方
// 判断「值不值得延后补签」。抽出来是为了让主循环与补签共用同一份判据——两处各写一遍
// 必然漂移，而漂移的表现就是补签把幂等拒绝当失败，或者把真失败当已签。
func (s *Scheduler) checkinOne(ctx context.Context, a *auth.Auth, uid string) (bool, error) {
	if err := s.cfg.Upstream.DailyCheckinCtx(ctx, a); err != nil {
		// 「今天已签到」是幂等成功（上游对重复签到返回 code!=0），不再当失败打 error 行。
		if upstream.IsAlreadyCheckin(err) {
			s.cfg.Pool.NoteCheckinDone(uid)
			// 这是「事实查询」得到的既成状态，不是本次发起的写操作：用 RecordOnce
			// 保证同一天多轮巡检只留一行，否则 9:00/21:00 各刷一条同样的记录。
			_ = s.cfg.Tasks.RecordOnce(taskhist.Entry{
				UID: uid, Nickname: a.Nickname, Realm: a.Realm(), Task: taskhist.TaskCheckin,
				Trigger: taskhist.TriggerSchedule, OK: true, Status: "already",
				Note: "上游返回今天已签到（幂等）",
			})
			log.Printf("checkin %s: 今天已签到（幂等）", logfmt.Label(uid, a.Nickname))
			return true, nil
		}
		log.Printf("checkin %s: %v", logfmt.Label(uid, a.Nickname), err)
		// 每一次失败都记（不用 RecordOnce）：失败次数本身就是信号，
		// 一天失败三次和失败一次是两件事。
		_ = s.cfg.Tasks.Record(taskhist.Entry{
			UID: uid, Nickname: a.Nickname, Realm: a.Realm(), Task: taskhist.TaskCheckin,
			Trigger: taskhist.TriggerSchedule, OK: false, Status: "failed",
			Note: taskhist.SanitizeNote(err.Error()),
		})
		return false, err
	}
	// 首次签到成功此前静默——排查「签到到底跑没跑」时无迹可循（幂等行只在重复触发时
	// 出现），成功也落一行。
	s.cfg.Pool.NoteCheckinDone(uid)
	_ = s.cfg.Tasks.Record(taskhist.Entry{
		UID: uid, Nickname: a.Nickname, Realm: a.Realm(), Task: taskhist.TaskCheckin,
		Trigger: taskhist.TriggerSchedule, OK: true, Status: "ok", Note: "签到成功",
	})
	log.Printf("checkin %s: 签到成功", logfmt.Label(uid, a.Nickname))
	return true, nil
}

// checkinRetryLoop 在后台按 checkinRetryDelays 补签瞬时失败的账号。
//
// 必须是后台 goroutine：不能阻塞主批返回（摊开启用时 spreadRunning 要等它返回才清，
// 阻塞会让下一个时点整批被跳过），也不能拖住优雅停机——ctx 取消即退。
// queueCheckinRetry 把本批瞬时失败的号排进补签队列，返回**真正新排进**的 uid。
//
// 去重是必须的：手动签到与排程签到各自失败时会各排一次补签，同一个号被两条队列同时
// 追打只是白撞上游风控。已在队列里的号不再重复排。
func (s *Scheduler) queueCheckinRetry(uids []string) []string {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	if s.retryPending == nil {
		s.retryPending = map[string]bool{}
	}
	var queued []string
	for _, uid := range uids {
		if s.retryPending[uid] {
			continue
		}
		s.retryPending[uid] = true
		queued = append(queued, uid)
	}
	return queued
}

// checkinRetryLoop 在后台按 checkinRetryDelays 补签瞬时失败的账号。
func (s *Scheduler) checkinRetryLoop(ctx context.Context, pending []string) {
	all := append([]string(nil), pending...) // 退出时整批出队（pending 会逐轮缩短）
	defer func() {
		s.retryMu.Lock()
		for _, uid := range all {
			delete(s.retryPending, uid)
		}
		s.retryMu.Unlock()
	}()
	prev := time.Duration(0)
	for round := 0; round < len(checkinRetryDelays); round++ {
		// 偏移是绝对的（10m、40m），所以这里睡的是与上一轮的差值。
		if !sleepCtx(ctx, checkinRetryDelays[round]-prev) {
			return // ctx 取消：停机，不补
		}
		prev = checkinRetryDelays[round]

		var still []string
		for i, uid := range pending {
			if ctx.Err() != nil {
				return
			}
			// 已签（含用户在手机上签了、或上一轮补签成功）就不再打上游。
			if s.cfg.Pool.CheckinDoneToday(uid) {
				continue
			}

			a := s.cfg.Pool.AuthByUID(uid)
			if a == nil {
				continue
			}
			// 国际版也有签到（活动开启时），补签同样要覆盖它（审查 C7-085）；
			// 企业版无签到体系（上游 400 10001），跳过。
			if !a.IsGlobal() && !a.SupportsPersonalEndpoints() {
				continue
			}
			// 与主循环同一条禁用规则：禁用只关选号、不停保号，但要看开关。
			if st, ok := s.cfg.Pool.Status(uid); ok && st.Disabled && !s.includeDisabledInTasks() {
				continue
			}
			// 账号间节流（审查 C7-062 / 10.13 P-24）：补签此前是**零节流**背靠背
			// 连发 —— 一轮失败越多，重试风暴越大，正是本文件自己写的那条 WAF 频控
			// 形态。与主循环同口径复用 checkinAccountDelay（测试把它置 0）。
			if i > 0 {
				if !sleepCtx(ctx, s.accountDelay(checkinAccountDelay)) {
					return // 停机/取消：不再把剩余账号的节流全睡完
				}
			}
			// 账号级族锁（审查 E4）：此前补签不抢 TaskCheckin，与 21:00 那一轮是
			// check-then-act —— 两边都看到「今天没签」，然后各签一次。
			if !s.TryBeginAccountTask(uid, TaskCheckin) {
				still = append(still, uid) // 该号正在别的路径签：下一轮再看
				continue
			}
			var done bool
			var err error
			if a.IsGlobal() {
				done, err = s.checkinGlobal(ctx, a)
			} else {
				done, err = s.checkinOne(ctx, a, uid)
			}
			s.EndAccountTask(uid, TaskCheckin)
			switch {
			case done:
				log.Printf("[checkin] 补签成功 %s（第 %d 轮 / 共 %d 轮）",
					logfmt.Label(uid, a.Nickname), round+1, len(checkinRetryDelays))
			case err != nil && upstream.IsTransientBilling(err):
				still = append(still, uid)
			default:
				// 非瞬时错误（业务拒绝等）：重试不会有不同结果，本轮就放弃它。
				log.Printf("[checkin] %s 补签遇到不可重试的错误，放弃补签（%v）",
					logfmt.Label(uid, a.Nickname), err)
			}
		}
		pending = still
		if len(pending) == 0 {
			return
		}
	}
	log.Printf("WARN: [checkin] 补签 %d 轮后仍有 %d 个账号失败（等 21:00 排程再试）：%s",
		len(checkinRetryDelays), len(pending), joinUIDs(pending))
}

// joinUIDs 只打 uid 前 8 位：日志里出现完整 uuid 没有额外信息，短前缀与面板一致。
func joinUIDs(uids []string) string {
	out := ""
	for i, u := range uids {
		if i > 0 {
			out += ", "
		}
		if len(u) > 8 {
			u = u[:8]
		}
		out += u
	}
	return out
}
