package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

// 请求记录必须带上「客户端请求的思考档位」与「生效档位」（issue #393 的筛选依赖它）：
// 客户端显式 off 时 requested 应记为 off，而不是空串。
func TestRequestLogRecordsReasoningEffort(t *testing.T) {
	sse := `data: {"id":"demo","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ok"}}]}` + "\n\n" +
		`data: {"id":"demo","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}` + "\n\ndata: [DONE]\n\n"
	up := newFakeUpstream(t, func(string) (int, string, bool) { return http.StatusOK, sse, true })
	reqLog := reqlog.New(reqlog.Config{})
	t.Cleanup(reqLog.Close)
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "fixture", ExpiresAt: 9999999999}), Upstream: up, RequestLog: reqLog})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","stream":true,"reasoning_effort":"off","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	recent := reqLog.Snapshot().Recent
	if len(recent) != 1 {
		t.Fatalf("recent=%d want 1", len(recent))
	}
	if recent[0].ReasoningEffortRequested != "off" {
		t.Fatalf("reasoning_effort_requested=%q want off", recent[0].ReasoningEffortRequested)
	}
}
