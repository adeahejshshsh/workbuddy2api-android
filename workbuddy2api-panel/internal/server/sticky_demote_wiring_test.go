package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
)

// 账号级失败（上游 500 → 软冷却）后必须 Demote 而不是 Unbind。
//
// session.Demote / Unbind 各自有单测，但「哪一处调用点用哪个」是 handler 的接线：
// 四处降级路径只要有一处漏改回 Unbind，特性就静默失效 —— 内存里的暖号候选被删、
// Redis 镜像被 DelBind，重启后连首位都回不来，而会话粘性本身的测试仍然全绿。
//
// 断言用 bindStore.delCnt：Demote 只 SetBind（覆盖 lead），Unbind 才 DelBind。
func TestChatStickyDemotesInsteadOfUnbindOnAccountFailure(t *testing.T) {
	st := newBindStore()
	sess := session.New(session.Config{
		TTL:       time.Minute,
		Store:     st,
		Available: func() []string { return []string{"bad", "good"} },
	})
	p := testPoolWith(
		&auth.Auth{UID: "bad", AccessToken: "at-bad", ExpiresAt: 9999999999},
		&auth.Auth{UID: "good", AccessToken: "at-good", ExpiresAt: 9999999999},
	)
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		if authz == "Bearer at-bad" {
			return 500, `{"code":500}`, false
		}
		return 200, sseOK, true
	})
	h := NewHandler(Config{
		Pool:         p,
		Upstream:     up,
		Session:      sess,
		SoftCooldown: time.Minute,
	})
	sess.Bind("conv-1", "bad")
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[],"metadata":{"conversation_id":"conv-1"}}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	st.mu.Lock()
	del := st.delCnt
	st.mu.Unlock()
	if del != 0 {
		t.Fatalf("账号级失败不该删绑定（DelBind 被调用 %d 次）：应走 Demote 保留暖号候选", del)
	}
	if uid, ok := st.lastUID("conv-1"); !ok || uid != "good" {
		t.Fatalf("绑定应跟随最终成功号 good，得到 %q ok=%v", uid, ok)
	}
}
