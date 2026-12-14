package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newAgentConfigPanel 启用鉴权（空密钥 = 不鉴权，测不了 401）。
//
// 用**独立 admin_api_key**：本仓把「会导出凭据」的面板接口收在 admin 门禁后
// （agent_config 的片段里带真实 api_key），只配下游 api_key 时会 403 admin_key_required。
// 这是本仓比上游更严的一处有意差异，测试按本仓口径配。
func newAgentConfigPanel() *Panel {
	return New(Config{Version: "test", APIKey: "downstream-key", AdminAPIKey: "ac-test-key"})
}

func agentConfigGet(t *testing.T, p *Panel, target string, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", target, nil)
	for k, v := range header {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	if _, ok := header["Authorization"]; !ok {
		req.Header.Set("Authorization", "Bearer ac-test-key")
	}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	return rec
}

func decodeAgentConfig(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%v\n%s", err, rec.Body.String())
	}
	return body
}

func TestAgentConfigListsClients(t *testing.T) {
	rec := agentConfigGet(t, newAgentConfigPanel(), "/panel/api/agent_config", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d，body = %s", rec.Code, rec.Body.String())
	}
	body := decodeAgentConfig(t, rec)
	clients, _ := body["clients"].([]any)
	if len(clients) != 7 {
		t.Fatalf("clients = %v", body["clients"])
	}
	if !strings.Contains(rec.Body.String(), "claude-code") {
		t.Errorf("缺 claude-code：%s", rec.Body.String())
	}
}

func TestAgentConfigGeneratesWithKey(t *testing.T) {
	rec := agentConfigGet(t, newAgentConfigPanel(),
		"/panel/api/agent_config?client=codex&base_url=https://gw.example.com", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d，body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q，want no-store", got)
	}
	body := decodeAgentConfig(t, rec)
	res, _ := body["result"].(map[string]any)
	if res == nil {
		t.Fatalf("缺 result：%v", body)
	}
	if res["base_url"] != "https://gw.example.com/v1" {
		t.Errorf("base_url = %v", res["base_url"])
	}
	if !strings.Contains(rec.Body.String(), "ac-test-key") {
		t.Errorf("片段里应带当前 api_key：%s", rec.Body.String())
	}
}

func TestAgentConfigDerivesBaseFromRequest(t *testing.T) {
	// 未显式给 base_url：按 Host 推导，反代的 X-Forwarded-Proto 优先于 TLS 判定。
	rec := agentConfigGet(t, newAgentConfigPanel(),
		"/panel/api/agent_config?client=claude-code",
		map[string]string{"X-Forwarded-Proto": "https", "Host": "panel.example.com"})
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d，body = %s", rec.Code, rec.Body.String())
	}
	body := decodeAgentConfig(t, rec)
	res, _ := body["result"].(map[string]any)
	if res == nil {
		t.Fatalf("缺 result：%v", body)
	}
	if res["root_url"] != "https://panel.example.com" {
		t.Errorf("root_url = %v", res["root_url"])
	}
}

func TestAgentConfigBadClient(t *testing.T) {
	rec := agentConfigGet(t, newAgentConfigPanel(),
		"/panel/api/agent_config?client=nope&base_url=https://gw.example.com", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d，want 400；body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "未知客户端") {
		t.Errorf("body = %s", rec.Body.String())
	}
}

func TestAgentConfigRequiresAuth(t *testing.T) {
	p := newAgentConfigPanel()
	req := httptest.NewRequest("GET", "/panel/api/agent_config?client=codex", nil)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d，want 401", rec.Code)
	}
}

func TestRequestBaseURL(t *testing.T) {
	cases := []struct {
		name   string
		target string
		header map[string]string
		want   string
	}{
		{"http 默认", "http://panel.local/panel/api/agent_config", nil, "http://panel.local"},
		{"反代 https 多级", "http://panel.local/panel/api/agent_config",
			map[string]string{"X-Forwarded-Proto": "https, http"}, "https://panel.local"},
		{"非法 proto 忽略", "http://panel.local/panel/api/agent_config",
			map[string]string{"X-Forwarded-Proto": "javascript"}, "http://panel.local"},
		{"Host 头兜底", "http://panel.local/panel/api/agent_config",
			map[string]string{"X-Forwarded-Host": "a.example.com, b.example.com"}, "http://a.example.com"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("GET", tc.target, nil)
		for k, v := range tc.header {
			req.Header.Set(k, v)
		}
		if tc.name == "Host 头兜底" {
			req.Host = ""
		}
		if got := requestBaseURL(req); got != tc.want {
			t.Errorf("%s: got %q，want %q", tc.name, got, tc.want)
		}
	}
}
