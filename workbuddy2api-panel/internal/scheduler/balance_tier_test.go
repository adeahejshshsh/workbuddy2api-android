package scheduler

// 余额刷新的活跃/空闲分档与渠道级 429 退避（上游 #366 的 scheduler 部分）。
//
// 动机：余额查询本身是一次上游登录态请求。此前每轮（默认 5 分钟）全池都查，
// 闲置号按活跃节奏查只会白烧请求、抬高被按频率限流的概率；撞上 429 后继续按原节奏
// 刷，还会把限流窗口越拖越长。
//
// 变异判据：
//   - 把 balanceDue 的 active 分档去掉（恒按 interval 判）→ 用例 1 红；
//   - 把连击按「号」而不是按「轮」计（noteRealm 改成每号一次）→ 用例 3 红。

import (
	"context"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestBalanceDueTiering(t *testing.T) {
	s := New(Config{})
	now := time.Now()
	iv := 5 * time.Minute

	// 活跃号：每轮都到期。
	if !s.balanceDue("active", true, now, iv) {
		t.Fatal("活跃号首轮应到期")
	}
	// 「每轮都刷」= 每个 interval 都到期；间隔内不该重复查。
	if s.balanceDue("active", true, now.Add(time.Minute), iv) {
		t.Fatal("活跃号在同一间隔内不该重复查")
	}
	if !s.balanceDue("active", true, now.Add(iv), iv) {
		t.Fatal("活跃号到下一轮应到期")
	}

	// 空闲号：首见立即刷，之后每 balanceIdleRefreshEvery 轮才到期。
	if !s.balanceDue("idle", false, now, iv) {
		t.Fatal("空闲号首见应到期（不能让它永远不刷新）")
	}
	if s.balanceDue("idle", false, now.Add(iv), iv) {
		t.Fatal("空闲号第 2 轮不该到期")
	}
	if s.balanceDue("idle", false, now.Add(2*iv), iv) {
		t.Fatal("空闲号第 3 轮不该到期")
	}
	if !s.balanceDue("idle", false, now.Add(3*iv+time.Second), iv) {
		t.Fatal("空闲号第 4 轮应到期")
	}
}

func TestBalanceAccountActive(t *testing.T) {
	now := time.Now()
	if !balanceAccountActive(pool.Status{InFlight: 1}, now) {
		t.Fatal("在途即活跃")
	}
	if !balanceAccountActive(pool.Status{LastSuccessTime: now.Add(-time.Minute)}, now) {
		t.Fatal("刚成功出站即活跃")
	}
	if balanceAccountActive(pool.Status{LastSuccessTime: now.Add(-2 * balanceActiveWindow)}, now) {
		t.Fatal("久未出站应判空闲")
	}
	if balanceAccountActive(pool.Status{}, now) {
		t.Fatal("从未出站应判空闲")
	}
}

func TestBalanceRealmBackoffAndClear(t *testing.T) {
	s := New(Config{})
	now := time.Now()

	// 第一轮全 429：还不够阈值，不设退避。
	if until := s.noteBalanceQueryResult("cn", true, now); !until.IsZero() {
		t.Fatal("单轮 429 不该立刻退避")
	}
	if until := s.balanceLimitUntil("cn", now); !until.IsZero() {
		t.Fatalf("此时不该有退避：%v", until)
	}
	// 第二轮仍全 429：整域停刷。
	until := s.noteBalanceQueryResult("cn", true, now)
	if until.IsZero() {
		t.Fatal("连续两轮全 429 应设退避")
	}
	if got := s.balanceLimitUntil("cn", now); !got.Equal(until) {
		t.Fatalf("退避截止不一致：%v vs %v", got, until)
	}
	// 退避过期即不再拦。
	if got := s.balanceLimitUntil("cn", until.Add(time.Second)); !got.IsZero() {
		t.Fatalf("过期后应放行：%v", got)
	}
	// 任意成功清零（含连击）。
	s.noteBalanceQueryResult("cn", false, now)
	if got := s.balanceLimitUntil("cn", now); !got.IsZero() {
		t.Fatalf("成功后不该还有退避：%v", got)
	}
	s.noteBalanceQueryResult("cn", true, now)
	if got := s.balanceLimitUntil("cn", now); !got.IsZero() {
		t.Fatalf("成功应把连击清零（单轮 429 不再触发）：%v", got)
	}
}

func TestRunBalanceRefreshDueSkipsBackoffRealm(t *testing.T) {
	f := &fakeUpstream{resourceRemain: 500}
	srv := f.server()
	defer srv.Close()

	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	// 首轮：号是「首见」，应到期 → 打一次上游。
	s.runBalanceRefreshDue(context.Background())
	if got := f.resourceCalls.Load(); got != 1 {
		t.Fatalf("首轮应查询一次，got %d", got)
	}

	// 设置整域退避后：一次都不查（连到期判定都不做）。
	s.noteBalanceQueryResult("cn", true, time.Now())
	s.noteBalanceQueryResult("cn", true, time.Now())
	s.runBalanceRefreshDue(context.Background())
	if got := f.resourceCalls.Load(); got != 1 {
		t.Fatalf("退避期内不该查询，got %d", got)
	}

	// 清掉退避、并把该号的到期记账清空 → 恢复查询。
	s.noteBalanceQueryResult("cn", false, time.Now())
	s.balanceDueMu.Lock()
	s.balanceDueAt = nil
	s.balanceDueMu.Unlock()
	s.runBalanceRefreshDue(context.Background())
	if got := f.resourceCalls.Load(); got != 2 {
		t.Fatalf("退避解除后应恢复查询，got %d", got)
	}
}
