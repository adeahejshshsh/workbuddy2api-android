package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestChatModelParamInvalidRetryOnceRecovers 11133 偶发（20261218 线上实测形态）：
// 同号重试一次就成功——回 200 正常流，不换号、不罚号。
func TestChatModelParamInvalidRetryOnceRecovers(t *testing.T) {
	const upstreamBody = `{"code":11133,"msg":"the request parameters were rejected by the model provider"}`
	var calls int
	var auths []string
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		auths = append(auths, authz)
		if calls == 1 {
			return 400, upstreamBody, false
		}
		return 200, sseOK, true
	})
	p := testPoolWith(
		&auth.Auth{UID: "bad", AccessToken: "at-bad", ExpiresAt: 9999999999},
		&auth.Auth{UID: "good", AccessToken: "at-good", ExpiresAt: 9999999999},
	)
	p.SetCredits("bad", 2000, 0)
	p.SetCredits("good", 1000, 0)
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"glm-5.2"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s (11133 偶发重试应成功)", rec.Code, rec.Body)
	}
	if calls != 2 {
		t.Fatalf("upstream calls=%d want 2（原请求 + 一次同号重试）", calls)
	}
	if auths[0] != auths[1] {
		t.Fatalf("重试必须同号：%v", auths)
	}
	if !strings.Contains(rec.Body.String(), "你好") {
		t.Errorf("body 缺正常内容：%s", rec.Body.String())
	}
	for _, uid := range []string{"bad", "good"} {
		st, _ := p.Status(uid)
		if st.Cooling || st.Disabled || st.ErrTotal != 0 || st.BreakerFails != 0 ||
			st.ConsecutiveFails != 0 || !st.DegradeUntil.IsZero() {
			t.Errorf("%s: 11133 重试不得罚号: %+v", uid, st)
		}
	}
}

// TestChatModelParamInvalidFailsFastWithoutPenalty 11133 确定性拒绝：
// 同号重试一次后仍 400、不换号、不罚号、不落 503。
func TestChatModelParamInvalidFailsFastWithoutPenalty(t *testing.T) {
	const upstreamBody = `{"code":11133,"msg":"the request parameters were rejected by the model provider","requestId":"b260844bf07a4a4e9f8c26e69111fd72","extError":{"code":"400002","message":"the request parameters were rejected by the model provider","param":"messages","type":"invalid_request_error","StatusCode":400}}`
	calls := map[string]int{}
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls[authz]++
		return 400, upstreamBody, false
	})
	p := testPoolWith(
		&auth.Auth{UID: "bad", AccessToken: "at-bad", ExpiresAt: 9999999999},
		&auth.Auth{UID: "good", AccessToken: "at-good", ExpiresAt: 9999999999},
	)
	p.SetCredits("bad", 2000, 0)
	p.SetCredits("good", 1000, 0)
	h := NewHandler(Config{Pool: p, Upstream: up})
	for i := 1; i <= 6; i++ {
		badBefore, goodBefore := calls["Bearer at-bad"], calls["Bearer at-good"]
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"glm-5.2"}`)))
		badGot, goodGot := calls["Bearer at-bad"]-badBefore, calls["Bearer at-good"]-goodBefore
		if badGot+goodGot != 2 {
			t.Fatalf("run %d: 上游调用 %d 次 want 2（同号重试一次，不轮转）calls=%v", i, badGot+goodGot, calls)
		}
		if badGot != 0 && goodGot != 0 {
			t.Fatalf("run %d: 重试必须同号（bad=%d good=%d）", i, badGot, goodGot)
		}
		if rec.Code != 400 {
			t.Fatalf("run %d: code=%d body=%s (want 400 fail-fast)", i, rec.Code, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), "model_param_invalid") {
			t.Fatalf("run %d: 缺 model_param_invalid: %s", i, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "no_healthy_account") {
			t.Fatalf("run %d: 不应落 503 no_healthy_account: %s", i, rec.Body)
		}
	}
	for _, uid := range []string{"bad", "good"} {
		st, _ := p.Status(uid)
		if st.Cooling || st.Disabled || st.ErrTotal != 0 || st.ConsecutiveFails != 0 {
			t.Errorf("%s: 11133 不得罚号: %+v", uid, st)
		}
	}
}
