package server

// 选号失败的可观测性。
//
// 2026-11-13 的教训：池子里一个号都挑不出来时，网关只回客户端一个 503，服务端日志里
// **什么都没有**——那天 11:00~23:30 有 4,036 条这样的 503（try=0、acct=-、连上游都没打），
// 运维侧直到朋友反馈「用着用着就断」才可能察觉。原因不是账号状态坏了，而是连坐暂停
// （restrict.go）把整个域停了，可「选号返回 nil」的其它成因（禁用/冷却/在途满/积分保底/
// 域过滤）同样无声。
//
// 这里补一条按域限流的 WARN，带分项计数：既能事后回答「那天是谁挡的」，也能在面板日志里
// 直接看出池子是不是被某一类状态掏空。限流是必须的——一个卡住的池子每秒能产生几十条。

import (
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// noSelectLogInterval 同一域两条「选不到号」日志的最小间隔。
const noSelectLogInterval = 60 * time.Second

var (
	noSelectMu   sync.Mutex
	noSelectLast = map[string]time.Time{}
)

// logNoSelectable 池子里挑不出可派发的账号时记一条（按域限流，每分钟最多一条）。
// 拿不到池子（未配置）时静默返回，不影响请求路径。
//
// why 由调用方按 pick 的判据顺序算好（pool.NoPickForRealm）：这条日志的价值全在
// 「是哪一类把号挡完的」—— 只报 healthy>0 仍然得靠人去猜（issue #276）。
//
// status/code 由调用方在错误码定稿后传：这里曾把「503 + 全部熔断」写死，而全量被
// model_rules 拒绝时实际回的是 400 model_not_allowed，被规则挡下的号还被算进 cooling
// ——一条 deny 规则就能刷出成片假告警，人第一反应是去查号池健康度（issue #304）。
func (h *Handler) logNoSelectable(realm, model string, status int, code string, why pool.NoPick) {
	if h.cfg.Pool == nil {
		return
	}
	key := realm
	now := time.Now()
	noSelectMu.Lock()
	if last, ok := noSelectLast[key]; ok && now.Sub(last) < noSelectLogInterval {
		noSelectMu.Unlock()
		return
	}
	noSelectLast[key] = now
	noSelectMu.Unlock()

	tail := fmt.Sprintf("本请求回 %d %s", status, code)
	if why.RulesBlocked > 0 && why.RulesBlocked == why.Total-why.Disabled-why.Paused-why.Tried {
		tail += "（可选账号全被 model_rules 拒绝，不是池子故障）"
	} else if onlyInFlightFull(why) {
		// 号没坏、只是都在跑别的请求。此前这条日志的 healthy=0 与 in_flight_full=N
		// 并排出现，读者会以为账号出事（issue #316）。
		tail += "（全池在途占满，账号本身没有故障）"
	} else if onlyInFlightFull(why) {
		// 号没坏、只是都在跑别的请求。此前这条日志的 healthy=0 与 in_flight_full=N
		// 并排出现，读者会以为账号出事（issue #316）。
		tail += "（全池在途占满，账号本身没有故障）"
	} else if why.Healthy > 0 {
		tail += "；healthy>0 说明是全被在途/积分保底/保留积分/冷却挡住"
	}
	log.Printf("WARN: [pool] no selectable account realm=%q model=%q no_pick{%s} —— %s",
		realm, model, why.String(), tail)
}
