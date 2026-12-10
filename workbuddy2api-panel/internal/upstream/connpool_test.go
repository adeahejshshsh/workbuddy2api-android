package upstream

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 本文件验证「按凭据隔离连接池」的三条核心契约：
//  1. 凭据键只认 UID，不随 AT 轮换变化；
//  2. 两个账号打同一主机 → 上游看到两条独立连接；
//  3. 功能关闭 → 退回单池（证明开关真的能回退）。

func fakeAuth(uid, at string) *auth.Auth {
	return &auth.Auth{UID: uid, AccessToken: at, Domain: "www.workbuddy.cn"}
}

func TestCredKeyStableAcrossTokenRotate(t *testing.T) {
	a1 := fakeAuth("u-1", "at-old")
	k1 := credKey(a1)
	if k1 == "" {
		t.Fatal("有 UID 的账号不应得到空键")
	}
	a1.AccessToken = "at-new-after-refresh"
	if k2 := credKey(a1); k2 != k1 {
		t.Fatalf("AT 轮换不应改键: %s -> %s", k1, k2)
	}
	if k3 := credKey(fakeAuth("u-1", "whatever")); k3 != k1 {
		t.Fatalf("同 UID 不同实例应同键: %s vs %s", k1, k3)
	}
}

func TestCredKeyDiffersPerAccount(t *testing.T) {
	if credKey(fakeAuth("u-1", "x")) == credKey(fakeAuth("u-2", "x")) {
		t.Fatal("不同 UID 必须得到不同键")
	}
}

func TestCredKeyEmptyForNilOrNoUID(t *testing.T) {
	if got := credKey(nil); got != "" {
		t.Fatalf("nil auth 应为空键, got %q", got)
	}
	if got := credKey(&auth.Auth{AccessToken: "x"}); got != "" {
		t.Fatalf("无 UID 应为空键（回落基座）, got %q", got)
	}
}

// newTestServer 起一个统计「新建连接数」的 TLS 服务器。
func newTestServer(t *testing.T) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	conns := 0
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew {
			mu.Lock()
			conns++
			mu.Unlock()
		}
	}
	srv.StartTLS()
	return srv, func() int {
		mu.Lock()
		defer mu.Unlock()
		return conns
	}
}

// newTestClient 造一个跳过证书校验、并把 connPools 的基座对齐的 Client。
func newTestClient() *Client {
	c := New()
	// DialTLSContext 非 nil 时 Transport 忽略 TLSClientConfig，必须同时清掉拨号钩子
	// 才能让 InsecureSkipVerify 生效（生产不走这条路，只为测试自签服务器）。
	for _, cl := range []*http.Client{c.HTTP, c.ChatHTTP} {
		t := cl.Transport.(*http.Transport)
		t.DialTLSContext = nil
		t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	c.connPools.SetBase(c.HTTP.Transport.(*http.Transport))
	return c
}

func TestTwoAccountsDoNotShareConn(t *testing.T) {
	srv, count := newTestServer(t)
	defer srv.Close()
	c := newTestClient()

	for _, a := range []*auth.Auth{fakeAuth("u-1", "at1"), fakeAuth("u-2", "at2")} {
		cl := c.clientFor(c.HTTP, a)
		resp, err := cl.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		// 必须把 body 读完再 Close，否则连接不会被放回空闲池——
		// 只 Close 不 drain 在某些平台上会直接关掉底层 TCP（CI 上就栽在这）。
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if got := count(); got < 2 {
		t.Fatalf("两个账号应各建一条连接, 实际 %d", got)
	}
}

func TestSameAccountReusesConn(t *testing.T) {
	srv, count := newTestServer(t)
	defer srv.Close()
	c := newTestClient()
	a := fakeAuth("u-1", "at")

	for i := 0; i < 3; i++ {
		cl := c.clientFor(c.HTTP, a)
		resp, err := cl.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET %d: %v", i, err)
		}
		// 必须把 body 读完再 Close，否则连接不会被放回空闲池——
		// 只 Close 不 drain 在某些平台上会直接关掉底层 TCP（CI 上就栽在这）。
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if got := count(); got > 1 {
		t.Fatalf("同账号应复用连接, 实际建了 %d 条", got)
	}
}

func TestDisabledFallsBackToBase(t *testing.T) {
	c := newTestClient()
	c.connPools.SetEnabled(false)
	for _, a := range []*auth.Auth{fakeAuth("u-1", "a"), fakeAuth("u-2", "b")} {
		if cl := c.clientFor(c.HTTP, a); cl != c.HTTP {
			t.Fatal("关闭后 clientFor 应原样返回基座 client")
		}
	}
}

func TestAnonymousUsesBase(t *testing.T) {
	c := newTestClient()
	if cl := c.clientFor(c.HTTP, nil); cl != c.HTTP {
		t.Fatal("nil 账号应回落基座（登录前/匿名探活行为不变）")
	}
}

func TestEvictsByIdle(t *testing.T) {
	c := New()
	c.connPools.SetLimits(0, time.Millisecond)
	c.connPools.transport("k1")
	time.Sleep(5 * time.Millisecond)
	c.connPools.transport("k2")
	if n := c.connPools.size(); n > 1 {
		t.Fatalf("超龄池应被淘汰, 剩余 %d", n)
	}
}

func TestEvictsByMax(t *testing.T) {
	c := New()
	c.connPools.SetLimits(1, 0)
	c.connPools.transport("k1")
	c.connPools.transport("k2")
	if n := c.connPools.size(); n != 1 {
		t.Fatalf("max=1 应只留一个池, 实际 %d", n)
	}
}

func TestCloseIdleForKeyKeepsOthers(t *testing.T) {
	c := New()
	a := fakeAuth("u-1","x")
	c.connPools.transport(credKey(a))
	c.connPools.transport("k2")
	c.CloseIdleFor(a)
	if n := c.connPools.size(); n != 1 {
		t.Fatalf("只应回收目标账号的池, 剩余 %d", n)
	}
}
