package upstream

// CN billing 主域 401 换域重试（上游 #360 的实现 + #368 的「默认关」口径）。
//
// 现场：个别账号在主域回 401，换到同族另一个官方域直接 200（docs/workbuddy.md §五）。
// 但换域 = 把用户 token 发到另一台主机，属于凭证外发 —— 所以**默认空、必须显式配**，
// 且只在「401 + 判 session 失效」这一种形态上出手。
//
// 变异判据：
//   - 把 isBillingUnauthorized 放宽成「任何 401」→ 用例 2 红（11140 账号故障被误换域）；
//   - 去掉 seen 去重 → 用例 3 红（同一主机被打两次）。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestBillingFailsOverOnSessionDead(t *testing.T) {
	var hits []string
	var domainSeen string
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "primary")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":12153,"msg":"offline session not found"}`)
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "backup")
		domainSeen = r.Header.Get("X-Domain")
		_, _ = io.WriteString(w, `{"code":0,"data":{"ok":true}}`)
	}))
	defer backup.Close()

	c := New()
	c.BillingBaseCN = primary.URL
	c.BillingFallbackCN = []string{backup.URL}
	a := &auth.Auth{UID: "u1", AccessToken: "at"}

	env, _, err := c.billingJSONRaw(a, "POST", "/v2/report", nil)
	if err != nil {
		t.Fatalf("换域后应成功：%v（hits=%v）", err, hits)
	}
	if len(hits) != 2 || hits[0] != "primary" || hits[1] != "backup" {
		t.Fatalf("应先主域再备用域，hits=%v", hits)
	}
	if env.Code != 0 {
		t.Fatalf("应取备用域的信封：%+v", env)
	}
	// 换到备用域时 X-Domain 必须是**实际**目标主机，不能继续写主域名。
	if domainSeen == "" || domainSeen == hostOf(primary.URL, "") {
		t.Fatalf("X-Domain 应改成备用域主机，got %q", domainSeen)
	}
}

// TestBillingNoFailoverForAccountFault 401 但判「账号故障」（11140）不换域：
// 那是账号自己的判决，换域没有证据能改变它，重打只是多泄露一次 token。
func TestBillingNoFailoverForAccountFault(t *testing.T) {
	var hits []string
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "primary")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":11140,"msg":"request illegal"}`)
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "backup")
		_, _ = io.WriteString(w, `{"code":0}`)
	}))
	defer backup.Close()

	c := New()
	c.BillingBaseCN = primary.URL
	c.BillingFallbackCN = []string{backup.URL}
	if _, _, err := c.billingJSONRaw(&auth.Auth{UID: "u1", AccessToken: "at"}, "POST", "/v2/report", nil); err == nil {
		t.Fatal("11140 应仍报错（换域救不了账号故障）")
	}
	if len(hits) != 1 || hits[0] != "primary" {
		t.Fatalf("账号故障不该换域，hits=%v", hits)
	}
}

// TestBillingBasesSkipDuplicates 主域已在候选里（运维把 billing_base 指到 codebuddy.cn）
// 时不重复试同一台主机。
func TestBillingBasesSkipDuplicates(t *testing.T) {
	c := New()
	c.BillingBaseCN = "https://www.codebuddy.cn/"
	c.BillingFallbackCN = []string{"https://www.codebuddy.cn", "https://copilot.tencent.com/"}
	got := c.billingBases(&auth.Auth{UID: "u1"})
	if len(got) != 2 || got[0] != "https://www.codebuddy.cn" || got[1] != "https://copilot.tencent.com" {
		t.Fatalf("候选应去重且去尾斜杠：%v", got)
	}
}

// TestBillingBasesDefaultOff 默认空 = 只打主域（凭证外发必须由运维显式选择）。
func TestBillingBasesDefaultOff(t *testing.T) {
	c := New()
	if len(c.BillingFallbackCN) != 0 {
		t.Fatalf("默认应为空，got %v", c.BillingFallbackCN)
	}
	if got := c.billingBases(&auth.Auth{UID: "u1"}); len(got) != 1 {
		t.Fatalf("默认只该有主域：%v", got)
	}
}
