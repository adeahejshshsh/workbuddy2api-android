package server

// 全池在途占满时对外说什么（issue #316）。
//
// 报告人的下游是标准客户端：503 当「服务暂时不可用」重试，429 当「限流」照 Retry-After
// 退避。网关此前对纯在途占满一律回 503 no_healthy_account（"all accounts are
// temporarily unavailable"），下游于是 3 小时里重试 660 次、网关只拒了 38 次 —— 放大
// 十几倍，槽位越压越满。这里钉住 429 + Retry-After + 分项计数。

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func TestPoolBusyWhenAllInFlight(t *testing.T) {
	oldCap := busyWaitCap
	busyWaitCap = 100 * time.Millisecond // 不等真来名额，只验末端出口
	t.Cleanup(func() { busyWaitCap = oldCap })

	a1, _ := issue117Auths()
	p := testPoolWith(a1)
	p.SetMaxInFlight(1)
	if !p.Acquire("a1") {
		t.Fatal("acquire 失败")
	}
	defer p.Release("a1")

	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sseOK, true })
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := doChatReq(t, h, `{"model":"cn:deepseek-v4.1-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`)

	if rec.Code != 429 {
		t.Fatalf("全池在途占满应回 429 pool_busy，得到 %d：%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Retry-After"); got != strconv.Itoa(poolBusyRetryAfterSec) {
		t.Errorf("Retry-After=%q want %d", got, poolBusyRetryAfterSec)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "pool_busy") || !strings.Contains(body, "in_flight_full=1") {
		t.Errorf("body 应带 pool_busy 与 no_pick 分项：%s", body)
	}
	if strings.Contains(body, "no_healthy_account") {
		t.Errorf("不应再出现 no_healthy_account：%s", body)
	}
}

// 在途满 + 别的成因（这里是账号级冷却）时不能只报「忙」：仍有号是坏的，
// 回 429 pool_busy 会让人以为「等一下就好」，而实际要等冷却。
func TestPoolBusyRequiresSoleCause(t *testing.T) {
	if onlyInFlightFull(pool.NoPick{Cooling: 1, InFlightFull: 1}) {
		t.Error("冷却与在途满并存时不该判定为纯在途占满")
	}
	if onlyInFlightFull(pool.NoPick{Healthy: 1, InFlightFull: 1}) {
		t.Error("healthy>0 说明还有别的闸门，不该判定为纯在途占满")
	}
	if !onlyInFlightFull(pool.NoPick{InFlightFull: 2}) {
		t.Error("纯在途占满应命中")
	}
}
