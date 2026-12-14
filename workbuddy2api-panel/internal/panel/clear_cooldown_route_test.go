package panel

// POST /panel/api/accounts/{uid}/clear_cooldown（上游 #687 的面板入口）。
//
// 与 revive 的分工要能用一条请求验出来：解一个模型的冷却**不该**把禁用号放回池子。
// 另外面板展示的模型名可能是 route 形态（"cn:m-a"），而冷却表的键是裸名 —— 前缀
// 不剥掉就会出现「点了解冻但没生效」。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func TestAccountClearCooldownRoute(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.BlockModelBackoff("u1", "m-a", "11102 model not exist")
	p.BlockModelBackoff("u1", "m-b", "11102 model not exist")
	pn := New(Config{Version: "test", Pool: p, AuthDir: t.TempDir(), AdminAPIKey: "k"})

	post := func(uid, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/panel/api/accounts/"+uid+"/clear_cooldown", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer k")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		pn.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("未知 uid code=%d want 404 body=%s", rec.Code, rec.Body)
	}

	// 带路由前缀也应命中裸名键（SplitRealmPrefix）。
	rec := post("u1", `{"model":"cn:m-a"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["model"] != "m-a" {
		t.Fatalf("回执应回剥前缀后的裸名，got %v", out["model"])
	}
	// 面板包看不到 pool 内部表，走公开台账：RateLimitedModels 是 /status 同源列表。
	st, _ := p.Status("u1")
	got := map[string]bool{}
	for _, rl := range st.RateLimitedModels {
		got[rl.Model] = true
	}
	if got["m-a"] || !got["m-b"] {
		t.Fatalf("只该解 m-a：台账=%v", st.RateLimitedModels)
	}

	// 禁用号解冷却后仍是禁用。
	p.Disable("u1", "人工禁用")
	if rec := post("u1", ""); rec.Code != http.StatusOK {
		t.Fatalf("整域解冻 code=%d body=%s", rec.Code, rec.Body)
	}
	if st, _ := p.Status("u1"); !st.Disabled {
		t.Fatal("解冷却不该顺带解禁用（那是 revive 的语义）")
	}
}
