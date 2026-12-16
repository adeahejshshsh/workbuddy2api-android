package server

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 裸 HTTP 500（响应体没有任何业务码）不罚号：单次网关/会话侧瞬时故障不应喂
// NoteError 进熔断。带业务码的 500 仍按 ErrServer 记罚（hub 5c004c91d）。
func TestBareHTTP500DoesNotPenalizeAccount(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int64
	}{
		{"bare text 500", `upstream gateway error`, 0},
		{"json without code", `{"error":{"message":"internal"}}`, 0},
		{"json with business code", `{"code":11353,"msg":"boom"}`, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			up := newFakeUpstream(t, func(string) (int, string, bool) { return 500, c.body, false })
			p := testPoolWith(&auth.Auth{UID: "b500", AccessToken: "fixture", ExpiresAt: 9999999999})
			h := NewHandler(Config{Pool: p, Upstream: up})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
				strings.NewReader(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`)))
			st, ok := p.Status("b500")
			if !ok {
				t.Fatal("account missing")
			}
			if st.ErrTotal != c.want {
				t.Fatalf("errTotal=%d want %d (status=%d)", st.ErrTotal, c.want, rec.Code)
			}
		})
	}
}
