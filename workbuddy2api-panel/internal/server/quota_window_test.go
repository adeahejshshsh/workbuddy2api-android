// 上游 usage.quota 的「窗口已用百分比」必须真的接进选号（#305）：解析出来、
// 达到阈值就停车，全池都停完时回 429 额度语义而不是 503。
package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestChatParksAccountOnQuotaPercent 单账号池 + 阈值 90：上游末帧报 95% 已用后，
// 该 (账号, 模型) 必须被停车，下一条请求不再打上游而是回 429 model_quota_window。
func TestChatParksAccountOnQuotaPercent(t *testing.T) {
	reset := time.Now().Add(2 * time.Hour).Unix()
	calls := 0
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 200, fmt.Sprintf(
			`data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"quota":{"model":"glm-5.2","percent":95,"reset_at":"%d","shared_models":[]}}}`+"\n\n"+
				"data: [DONE]\n\n", reset), false
	})
	p := testPoolWith(&auth.Auth{UID: "q1", AccessToken: "at-q1", ExpiresAt: 9999999999})
	p.SetModelQuotaSkipPercent(90)
	h := NewHandler(Config{Pool: p, Upstream: up})

	body := `{"model":"glm-5.2","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("首发 code=%d body=%s (want 200)", rec.Code, rec.Body)
	}
	if calls != 1 {
		t.Fatalf("首发应打一次上游，calls=%d", calls)
	}

	// 停车后同一模型不再可用：全池被挡 → 429 额度语义，且不打上游。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
	if calls != 1 {
		t.Fatalf("停车后不该再打上游，calls=%d", calls)
	}
	if rec.Code != 429 {
		t.Fatalf("code=%d body=%s (want 429)", rec.Code, rec.Body)
	}
	var resp struct {
		Error struct {
			Type string `json:"type"`
			Hint string `json:"gateway_hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json: %v body=%s", err, rec.Body)
	}
	if resp.Error.Type != "insufficient_quota" || !strings.Contains(resp.Error.Hint, "model_quota_window") {
		t.Fatalf("error=%+v 应为额度语义（insufficient_quota + model_quota_window）", resp.Error)
	}
}
