package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/alert"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// authAudit 每 5 分钟对一次认证债务快照，只在变化时打日志/推送。
//
// 为什么要单独一条循环：余额探测的 401 日志只在「发生」时出现，运维不翻日志就
// 看不到「8 个号 RT 已死、3 个 7 天内断服」这种慢性死亡；面板也要人主动打开。
// 这里把 reauth_required / restricted / renew_dead / 到期倒计时做成状态机差分。
func authAudit(ctx context.Context, p *pool.Pool, mon *alert.Monitor) {
	const interval = 5 * time.Minute
	tick := time.NewTicker(interval)
	defer tick.Stop()

	var last pool.AuthSummary
	first := true
	for {
		s := p.AuthSummary()
		if first || s != last {
			line := fmt.Sprintf(
				"auth-audit: 待重登=%d 封禁=%d 续期失效=%d（≤7天 %d，≤3天 %d）session待定=%d 0分=%d 低分=%d 保底=%d 保留=%d",
				s.ReauthRequired, s.Restricted, s.RenewDead, s.AccessExpiring7d,
				s.AccessExpiring3d, s.SessionDead, s.ZeroCredit, s.LowCredit,
				s.CreditFloor, s.ReserveCredits)
			if s.ReauthRequired > 0 || s.Restricted > 0 || s.AccessExpiring3d > 0 {
				log.Printf("WARN: %s", line)
			} else {
				log.Printf("INFO: %s", line)
			}
			// 未配置 webhook 时 Notify 内部直接返回；配置了就复用同一条告警管道。
			if mon != nil {
				mon.Notify(line)
			}
			last = s
			first = false
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
