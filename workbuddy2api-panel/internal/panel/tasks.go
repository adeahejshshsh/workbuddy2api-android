// tasks.go 面板「积分任务」接口：查询任务进度、接受任务、领取奖励。
//
// 上游能力（internal/upstream/tasks.go）的三层薄封装；前端表格展示
// current/target 进度与可领取状态，运维点按钮即可，无需外部 Python 脚本。
package panel

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// acceptBatchGap 批量接受的批间节流（对齐脚本 1.05s 口径，避免上游风控）。
var acceptBatchGap = 1050 * time.Millisecond

// accountByUID 取账号凭证；不存在时写 404 并返回 nil。
func (p *Panel) accountByUID(w http.ResponseWriter, uid string) *auth.Auth {
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return nil
	}
	return a
}

// growthNotApplicableMsg 无个人成长体系（企业版 / 静态 API Key）时对任务类入口的统一答复。
const growthNotApplicableMsg = "该账号没有个人账号身份（企业版 / 静态 API Key）：签到、成长任务、连登、旅行对其不适用"

// growthEnterpriseSwitchMsg 令牌来自企业切换会话时的答复。
//
// 为什么要和上面那条分开：`enterprise_override=personal` 只改**我们**的判定
// （IsEnterpriseSession 里 override 会短路），**改不了上游**——上游按令牌里的
// token_source 判会话类型，企业切换会话打成长端点必然 400 code 10001
// 「企业账号不支持该操作」，或被静默丢弃（进度不动）。
//
// 此前这类号走的是 growthNotApplicableMsg 之后的放行分支：接口回 200 + 能力全开，
// 用户点下去才被上游拒，看到的是带「企业版」的原文 —— 于是他既不知道自己被拦在
// 哪一层，也不知道「我明明改过定性了」。这里给的是可执行动作：重新登录。
const growthEnterpriseSwitchMsg = "该账号的登录令牌来自企业切换会话（token_source=enterprise_switch）：" +
	"上游按令牌判定，面板上把账号定性改成「个人版」改变不了这一点。" +
	"要用签到 / 成长任务，请退出后重新登录拿个人会话令牌"

// accountByUIDForGrowth 取账号并校验其具备个人成长体系。
// 企业版与静态 API Key 在上游都没有这套体系（前者 400/403，后者根本没身份），
// 直接 400 讲清楚，避免面板空发一串注定失败的请求。
func (p *Panel) accountByUIDForGrowth(w http.ResponseWriter, uid string) *auth.Auth {
	a := p.accountByUID(w, uid)
	if a == nil {
		return nil
	}
	if !a.SupportsPersonalEndpoints() {
		writeErr(w, http.StatusBadRequest, growthNotApplicableMsg)
		return nil
	}
	return a
}

// accountTasks 查询单账号全量任务（进度/状态/可领取）。
func (p *Panel) accountTasks(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.accountByUIDForGrowth(w, uid)
	if a == nil {
		return
	}
	// 国际版：**保留查询入口**（上游 task 数据是只读 schema：code/task_id/status/progress），
	// 但接单/领奖/自动执行没有验证过的契约，capabilities 里一律置 false，由前端禁用按钮。
	// 此前这里直接 501，面板上国际号连「有哪些任务」都看不到 —— 用户视角就是入口丢了。
	// 企业上下文（review #19）：token 是企业切换会话时，任务端点会被上游静默
	// 丢弃/403 —— 明确拒绝比让用户看着进度不动更好。
	if a.IsEnterpriseSession() {
		writeErr(w, http.StatusNotImplemented, "企业上下文账号不参与成长任务（上游会静默丢弃）")
		return
	}
	global := a.IsGlobal()
	// 令牌来自企业切换会话（token_source=enterprise_switch）：这是**上游按令牌判**的硬事实，
	// 面板上把账号定性改成「个人版」改不了它（IsEnterpriseSession 里 override 的短路只作用于
	// 我们自己的判定）。查询是只读 schema，放行让用户能看到有哪些任务；但接单/领奖/自动
	// 一律关掉——上游对动作类必然 400 code 10001「企业账号不支持该操作」，或返回 200 却静默
	// 丢弃（进度不动）。此前三者都放开，用户点下去才被上游拒，看到的是带「企业版」的原文，
	// 既不知道卡在哪一层，也不知道「我明明改过定性了」。
	entSwitch := a.IsEnterpriseToken()
	capabilities := map[string]bool{"accept": true, "claim": true, "automate": true}
	if global || entSwitch {
		capabilities["accept"], capabilities["claim"], capabilities["automate"] = false, false, false
	}
	notApplicableMsg := ""
	if entSwitch {
		notApplicableMsg = growthEnterpriseSwitchMsg
	}
	tasks, err := p.cfg.Upstream.ListTasks(a)
	if err != nil {
		if !global {
			writeErr(w, http.StatusBadGateway, "list tasks: "+err.Error())
			return
		}
		// 国际版查询失败仍回 200 + 空列表 + 说明：入口在、按钮关着，比 501/502
		// 更像「这个号现在没有可查的任务」，也不会让面板把整页渲染成错误。
		log.Printf("WARN: [panel] 国际版任务列表查询失败 uid=%s: %v", uid, err)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"realm":        a.Realm(),
			"capabilities": capabilities,
			"tasks":        []any{},
			"message":      globalTaskWriteMessage + "（本次查询失败：" + err.Error() + "）",
		})
		return
	}
	if !global {
		// 合并小程序口径任务（school_season / Sequential_Tasks_1 等仅在 mp 头列表下发）。
		// mp 列表是默认口径的超集（实测含常规任务），按 task_code 去重；失败静默。
		if mpTasks, mpErr := p.cfg.Upstream.ListTasksMP(a); mpErr == nil {
			seen := map[string]bool{}
			for _, t := range tasks {
				seen[t.TaskCode] = true
			}
			for _, t := range mpTasks {
				if !seen[t.TaskCode] {
					tasks = append(tasks, t)
					seen[t.TaskCode] = true
				}
			}
		}
	}
	resp := map[string]any{"ok": true, "realm": a.Realm(), "capabilities": capabilities, "tasks": tasks}
	// 两种「只读」各有各的原因，顺序：企业切换会话（令牌层）先于国际区（区域层）。
	// 混成一句话会让两种完全不同的处置方向（重登 / 等不了）看起来是同一件事。
	switch {
	case notApplicableMsg != "":
		resp["message"] = notApplicableMsg
	case global:
		resp["message"] = globalTaskWriteMessage
	}
	writeJSON(w, http.StatusOK, resp)
}

// globalTaskWriteMessage 国际版的写操作（接单/领奖/自动执行）没有验证过的契约：
// 查询可以给，写入口一律关掉并说明原因，避免用户点了必然失败再以为网关坏了。
const globalTaskWriteMessage = "国际区任务暂仅支持查询，请在官方客户端操作"

// rejectNoGrowth 国际版账号没有成长任务体系：上游 growth 端点对 global 号一律 403，
// 不门控就会被包成 502 "accept: ..."，让用户以为网关坏了（BUG-07）。
// accountTasks / accountTaskAuto 早就门控了，accept / accept_all / claim 三个漏了。
func (p *Panel) rejectNoGrowth(w http.ResponseWriter, a *auth.Auth) bool {
	if a == nil || !a.IsGlobal() {
		return false
	}
	writeErr(w, http.StatusNotImplemented, "国际版账号无成长任务体系（上游 growth 仅对个人 CN 用户开放）")
	return true
}

// accountTaskAccept 接受任务（报名；幂等）。
func (p *Panel) accountTaskAccept(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.accountByUIDForGrowth(w, uid)
	if a == nil || p.rejectNoGrowth(w, a) {
		return
	}
	var body struct {
		TaskCodes []string `json:"task_codes"`
	}
	limitJSONBody(w, r) // 面板 JSON 接口请求体上限 1MB（M6）
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.TaskCodes) == 0 {
		writeErr(w, http.StatusBadRequest, "task_codes required")
		return
	}
	if err := p.cfg.Upstream.AcceptTasks(a, body.TaskCodes); err != nil {
		writeErr(w, http.StatusBadGateway, "accept: "+err.Error())
		return
	}
	log.Printf("panel: 接受任务 uid=%s codes=%v", uid, body.TaskCodes)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// taskAcceptAll 接受该账号全部尚未接受的任务（跳过已 accepted/claimed 的）。
//
// 为什么值得做：accept 不产生进度（进度靠行为事件点亮），但让状态机规范
// （not_accepted → accepted → completed），也便于后续筛选"我报过名的任务"。
// 上游 scripts 的注释同样建议"先 accept"。
// 批量提交会分片（上游对 task_codes 数组长度无公开上限，保守每批 20 个）。
func (p *Panel) taskAcceptAll(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.accountByUIDForGrowth(w, uid)
	if a == nil || p.rejectNoGrowth(w, a) {
		return
	}
	// per-account 互斥（报告 #9）：与单任务/全量入口同一把锁 —— 不取锁时，
	// 本入口与 auto/队列并发会读到别处留下的中止标记（clearAborted 只有持锁入口做），
	// sleepAB 直接返回 false → 整批回 504「客户端已断开」。
	if !p.tryLockAccount(uid) {
		writeErr(w, http.StatusConflict, "该账号有任务动作正在执行中，请等本轮结束后再试")
		return
	}
	defer p.unlockAccount(uid)
	clearAborted(uid)
	stopWatch := watchAbort(r.Context().Done(), uid)
	defer stopWatch()
	tasks, err := p.cfg.Upstream.ListTasks(a)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "list tasks: "+err.Error())
		return
	}
	var codes []string
	for _, t := range tasks {
		// 跳过已完成/已领取/已接受的；locked 的也不碰（上游未开放）。
		if t.Claimed || t.Locked || t.AcceptStatus == "accepted" || t.AcceptStatus == "completed" {
			continue
		}
		codes = append(codes, t.TaskCode)
	}
	if len(codes) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "accepted": 0, "message": "所有任务均已接受"})
		return
	}
	const batch = 20
	accepted := 0
	var failed []string
	for i := 0; i < len(codes); i += batch {
		end := i + batch
		if end > len(codes) {
			end = len(codes)
		}
		if err := p.cfg.Upstream.AcceptTasks(a, codes[i:end]); err != nil {
			log.Printf("panel: 批量接受失败 uid=%s codes=%v err=%v", uid, codes[i:end], err)
			failed = append(failed, codes[i:end]...)
		} else {
			accepted += end - i
		}
		// 批间节流（对齐脚本 1.05s 口径），只在**还有下一批**时等（bug B12），
		// 且**无论成败都等**（bug #17）：失败分支此前 continue 直接跳下一批，
		// 短时间内可对上游连发多次 accept，与「防风控」的意图相反。
		if end < len(codes) {
			if !sleepAB(uid, acceptBatchGap) {
				writeErr(w, http.StatusGatewayTimeout, "客户端已断开，剩余批次未接受")
				return
			}
		}
	}
	// 小程序口径任务单独批量接受（默认列表不含 mp 码，accept 也要求 mp 头）。
	if mpTasks, mpErr := p.cfg.Upstream.ListTasksMP(a); mpErr == nil {
		var mpCodes []string
		for _, t := range mpTasks {
			if t.Claimed || t.Locked || t.AcceptStatus == "accepted" || t.AcceptStatus == "completed" {
				continue
			}
			mpCodes = append(mpCodes, t.TaskCode)
		}
		// mp 任务同样按 20 条分片（bug-06）：随活动增长到十几条时一次性提交，
		// 上游可能整批拒收；且此前成功后**无条件**再睡 1.05s —— 用户在最后一批
		// 之后白白多等一秒多。与 Web 分支对齐：分片 + 只有还有下一批才节流。
		for i := 0; i < len(mpCodes); i += batch {
			end := i + batch
			if end > len(mpCodes) {
				end = len(mpCodes)
			}
			if err := p.cfg.Upstream.AcceptTasksMP(a, mpCodes[i:end]); err != nil {
				log.Printf("panel: mp 批量接受失败 uid=%s codes=%v err=%v", uid, mpCodes[i:end], err)
				failed = append(failed, mpCodes[i:end]...)
			} else {
				accepted += end - i
			}
			if end < len(mpCodes) {
				if !sleepAB(uid, acceptBatchGap) {
					writeErr(w, http.StatusGatewayTimeout, "客户端已断开，剩余批次未接受")
					return
				}
			}
		}
	}
	log.Printf("panel: 全部接受 uid=%s 接受=%d 失败=%d", uid, accepted, len(failed))
	resp := map[string]any{"ok": true, "accepted": accepted, "failed": failed}
	if len(failed) > 0 {
		resp["message"] = "部分任务接受失败（上游拒绝），可重试"
	}
	writeJSON(w, http.StatusOK, resp)
}

// accountTaskClaim 领取任务奖励（未达标时上游返回业务错误，原样透出给前端提示）。
func (p *Panel) accountTaskClaim(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.accountByUIDForGrowth(w, uid)
	if a == nil || p.rejectNoGrowth(w, a) {
		return
	}
	// 同上（报告 #9）：手动领奖与批量动作并发时会撞在同一个上游动作上。
	if !p.tryLockAccount(uid) {
		writeErr(w, http.StatusConflict, "该账号有任务动作正在执行中，请等本轮结束后再试")
		return
	}
	defer p.unlockAccount(uid)

	var body struct {
		TaskCode string `json:"task_code"`
	}
	limitJSONBody(w, r) // 面板 JSON 接口请求体上限 1MB（M6）
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.TaskCode == "" {
		writeErr(w, http.StatusBadRequest, "task_code required")
		return
	}
	// 小程序口径任务走 chat 域 mp 头领奖（缺头实测不可领）；其余 Web 端接口。
	var credit, energy int64
	var already bool
	var err error
	if isMPTaskCode(body.TaskCode) {
		credit, energy, already, err = p.cfg.Upstream.ClaimRewardMP(a, body.TaskCode)
	} else {
		credit, energy, already, err = p.cfg.Upstream.ClaimReward(a, body.TaskCode)
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "claim: "+err.Error())
		return
	}
	// 只认上游明示的 already_claimed（bug #6）：道具类奖励是 0 分 0 能，但那是
	// 一次成功领取，此前会被误报成"该奖励此前已领取"。
	if already {
		log.Printf("panel: 领取任务奖励 uid=%s code=%s（已领取过，无新增）", uid, body.TaskCode)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_claimed": true, "message": "该奖励此前已领取"})
		return
	}
	log.Printf("panel: 领取任务奖励 uid=%s code=%s +%d分 +%d能", uid, body.TaskCode, credit, energy)
	// 立刻回读余额写回池内（bug #3）：自动领奖路径都调了，手动这条漏了 ——
	// 用户点「领取」拿到奖励但面板积分不动，会读成"领了没到账"。
	p.refreshCreditsAsync(a)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credit": credit, "energy": energy})
}
