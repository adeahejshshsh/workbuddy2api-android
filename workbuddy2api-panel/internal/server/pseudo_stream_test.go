package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestPseudoStreamRotatesOnCut 伪流式端到端：第一个账号流内断流（有正文分片、无
// finish_reason、无 [DONE]）时客户端还没收到任何内容，网关换号重试；第二个账号
// 正常收尾。客户端只看到第二条流（断流那半句被聚合后丢弃），且终态恰好一个。
func TestPseudoStreamRotatesOnCut(t *testing.T) {
	cut := `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"半句"}}]}` + "\n\n"
	full := `data: {"id":"c2","choices":[{"index":0,"delta":{"content":"完整回答"}}]}` + "\n\n" +
		`data: {"id":"c2","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}` + "\n\n" +
		"data: [DONE]\n\n"
	calls := 0
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		if calls == 1 {
			return 200, cut, true
		}
		return 200, full, true
	})
	p := testPoolWith(
		&auth.Auth{UID: "ps1", AccessToken: "at-ps1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "ps2", AccessToken: "at-ps2", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{Pool: p, Upstream: up, PseudoStream: true})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(headKeepaliveStreamBody)))

	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if strings.Contains(body, "半句") {
		t.Fatalf("断流账号的内容泄漏给客户端（伪流式应无内容可泄漏）:\n%s", body)
	}
	if !strings.Contains(body, "完整回答") {
		t.Fatalf("换号后的内容没到客户端:\n%s", body)
	}
	if n := strings.Count(body, `"finish_reason":"stop"`); n != 1 {
		t.Fatalf("终态帧出现 %d 次，应恰好 1 次:\n%s", n, body)
	}
	requireOneTerminal(t, body)
	if calls != 2 {
		t.Fatalf("上游调用 %d 次，应为 2（断流一次 + 换号一次）", calls)
	}
}

// TestPseudoStreamOffKeepsCutAsTruncation 开关关闭时行为不变：同一个断流仍按原
// 透传路径补 finish_reason=length 终态、不换号。
func TestPseudoStreamOffKeepsCutAsTruncation(t *testing.T) {
	cut := `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"半句"}}]}` + "\n\n"
	calls := 0
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 200, cut, true
	})
	p := testPoolWith(&auth.Auth{UID: "po1", AccessToken: "at-po1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(headKeepaliveStreamBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if ct := rec.Result().Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("开关关闭时应走原透传路径，Content-Type=%q", ct)
	}
	if !strings.Contains(body, "半句") || !strings.Contains(body, `"finish_reason":"length"`) {
		t.Fatalf("开关关闭时应照旧把断流降级为 length 终态:\n%s", body)
	}
	requireOneTerminal(t, body)
	if calls == 0 {
		t.Fatal("应至少调用一次上游")
	}
}
