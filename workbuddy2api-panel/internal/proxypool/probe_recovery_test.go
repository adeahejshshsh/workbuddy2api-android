package proxypool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// hub#63 类比死机测验：慢节点（探测预算内答不上来）连续失败会被标 unhealthy
// 移出轮转——这是既有语义；本测验锁定两件事：
//  1. 默认探测预算 30s（给跨境 TLS+TTFB 留余量，hub#63 的教训）
//  2. 节点恢复后（2 次成功）自动回到 healthy 轮转，不需要重启
func TestDefaultProbeBudgetAndRecovery(t *testing.T) {
	if s := DefaultSettings(); s.TimeoutSeconds != 30 {
		t.Fatalf("默认探测超时 = %ds, want 30（hub#63：预算必须大于资源最坏情况）", s.TimeoutSeconds)
	}

	// 前三次请求挂死（超过 1s 探测预算）→ 触发 unhealthy；之后秒回 → 2 次成功恢复。
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= 3 {
			time.Sleep(2 * time.Second)
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()

	m, err := New(t.TempDir()+"/proxies.json", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	st := DefaultSettings()
	st.URL = srv.URL
	st.IntervalSeconds = 1
	// 本仓默认禁止探测回环/内网（SSRF 防护），测试用 httptest 的 127.0.0.1 必须显式放行。
	st.AllowInternal = true
	st.TimeoutSeconds = 1 // 测试用 1s 预算，等价于生产里「节点比预算慢」
	st.FailureThreshold = 3
	st.SuccessThreshold = 2
	if err := m.Configure(st); err != nil {
		t.Fatal(err)
	}
	res, err := m.Import("http://" + srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Status != "added" {
		t.Fatalf("导入节点: %+v", res)
	}
	ctx := context.Background()

	for i := 1; i <= 3; i++ {
		m.CheckAll(ctx)
	}
	snap := m.Snapshot()
	if got := snap.Proxies[0].Status; got != "unhealthy" {
		t.Fatalf("3 次超时后 status = %q, want unhealthy", got)
	}
	if got := snap.Proxies[0].LastError; got != "health check timed out" {
		t.Fatalf("LastError = %q, want health check timed out（误判要能从字面上看出是探测超时）", got)
	}

	// 节点恢复（handler 现在秒回），2 次成功后回 healthy
	for i := 1; i <= 2; i++ {
		m.CheckAll(ctx)
	}
	snap = m.Snapshot()
	if got := snap.Proxies[0].Status; got != "healthy" {
		t.Fatalf("恢复后 status = %q, want healthy（hub#63 的「disabled 直到重启」不该在这里出现）", got)
	}
}
