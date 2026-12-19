package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestCodexCatalogMapsModels 钉住 /codex/models 的字段投影（issue #406）：
// 必填字段齐全、前缀保留、出图条目剔除、档位按 client_version 过滤、不编造 context。
func TestCodexCatalogMapsModels(t *testing.T) {
	entries := []map[string]any{
		{
			"id": "cn:glm-5.2", "name": "GLM-5.2", "description": "GLM 5.2 对话模型",
			"context_length": int64(200000), "supports_images": true,
			"reasoning_supported_efforts": []string{"low", "high", "max"},
			"reasoning_default_effort":    "high",
		},
		{"id": "cn:hunyuan-image-alpha", "image_generation": true},
		{"id": "cn:minimax-video-h3", "video_generation": true},
		{
			"id":                          "global:deepseek-v4.1-flash",
			"reasoning_supported_efforts": []any{"off", "high"},
		},
		{"id": "cn:glm-5.1"},
	}

	old := codexCatalog(entries, "0.137.0")
	if len(old) != 3 {
		t.Fatalf("出图/视频应剔除，want 3 models got %d: %v", len(old), old)
	}
	m := old[0]
	if m["slug"] != "cn:glm-5.2" || m["display_name"] != "GLM-5.2" {
		t.Errorf("slug/display_name 错: %v", m)
	}
	if m["shell_type"] != "shell_command" || m["visibility"] != "list" || m["supported_in_api"] != true {
		t.Errorf("Codex 必填字段错: %v", m)
	}
	if m["support_verbosity"] != false {
		t.Errorf("support_verbosity 应为 false")
	}
	if m["base_instructions"] == "" || m["base_instructions"] == nil {
		t.Errorf("base_instructions 必填（旧版 Codex 整份目录挂）")
	}
	if _, ok := m["supports_reasoning_summaries"]; !ok {
		t.Errorf("缺 supports_reasoning_summaries（<0.150 必填）")
	}
	if _, ok := m["supports_parallel_tool_calls"]; !ok {
		t.Errorf("缺 supports_parallel_tool_calls（<0.150 必填）")
	}
	if m["context_window"] != int64(200000) {
		t.Errorf("context_window=%v want 200000（同源 context_length）", m["context_window"])
	}
	if got, _ := m["input_modalities"].([]string); len(got) != 2 || got[1] != "image" {
		t.Errorf("supports_images 应写出 text+image: %v", m["input_modalities"])
	}
	if m["priority"] != 0 || old[1]["priority"] != 1 {
		t.Errorf("priority 应按顺序 0/1: %v %v", m["priority"], old[1]["priority"])
	}
	if m["description"] != "GLM 5.2 对话模型" {
		t.Errorf("description=%v", m["description"])
	}
	// client_version 旧：未知档位 "max" 必须过滤，否则旧 Codex 整份目录解析失败。
	efforts := codexEfforts(t, m)
	if len(efforts) != 2 || efforts[0] != "low" || efforts[1] != "high" {
		t.Errorf("0.137.0 应只留通用档位，got %v", efforts)
	}
	if m["default_reasoning_level"] != "high" {
		t.Errorf("默认档应取条目声明: %v", m["default_reasoning_level"])
	}
	// 新版认识 max（Custom）。
	cur := codexCatalog(entries, "0.162.1")
	if efforts := codexEfforts(t, cur[0]); len(efforts) != 3 || efforts[2] != "max" {
		t.Errorf("0.162.1 应保留 max: %v", efforts)
	}
	// 条目没有 reasoning_default_effort：off→none 且默认档取已列出的档（不编造不存在的档）。
	if efforts := codexEfforts(t, old[1]); len(efforts) != 2 || efforts[0] != "none" || efforts[1] != "high" {
		t.Errorf("off 应折成 none: %v", efforts)
	}
	if old[1]["default_reasoning_level"] != "none" {
		t.Errorf("默认档应回落 none: %v", old[1]["default_reasoning_level"])
	}
	// 无思考档位、无 context 的条目：不写 context_window / default_reasoning_level，档位为空数组。
	bare := old[2]
	if _, has := bare["context_window"]; has {
		t.Errorf("没有 context_length 不得写 context_window（不编造）")
	}
	if _, has := bare["default_reasoning_level"]; has {
		t.Errorf("没有档位不得写 default_reasoning_level")
	}
	if lv, ok := bare["supported_reasoning_levels"].([]map[string]any); !ok || len(lv) != 0 {
		t.Errorf("supported_reasoning_levels 必须是空数组: %v", bare["supported_reasoning_levels"])
	}
	// 客户端版本缺省/脏值 → 按最老版处理。
	if got := codexEfforts(t, codexCatalog(entries, "")[0]); len(got) != 2 {
		t.Errorf("client_version 缺省应按旧版过滤: %v", got)
	}
	if got := codexEfforts(t, codexCatalog(entries, "bogus")[0]); len(got) != 2 {
		t.Errorf("client_version 脏值应按旧版过滤: %v", got)
	}
}

func codexEfforts(t *testing.T, m map[string]any) []string {
	t.Helper()
	lv, ok := m["supported_reasoning_levels"].([]map[string]any)
	if !ok {
		t.Fatalf("supported_reasoning_levels 类型错: %T", m["supported_reasoning_levels"])
	}
	out := make([]string, 0, len(lv))
	for _, it := range lv {
		e, _ := it["effort"].(string)
		if d, _ := it["description"].(string); d == "" {
			t.Errorf("ReasoningEffortPreset 缺 description（Codex 必填）: %v", it)
		}
		out = append(out, e)
	}
	return out
}

// TestCodexModelsEndpoint 走真实路由：Bearer 鉴权、返回 {"models":[...]} 且 slug 保留 cn: 前缀。
func TestCodexModelsEndpoint(t *testing.T) {
	dynamicModelsCache.Lock()
	dynamicModelsCache.ids = nil
	dynamicModelsCache.fetched = time.Time{}
	dynamicModelsCache.lastFail = time.Time{}
	dynamicModelsCache.Unlock()
	// 本用例会把假目录写入全局缓存：结束时清掉，避免后续 TestModelsEndpoint 读到假目录。
	t.Cleanup(func() {
		dynamicModelsCache.Lock()
		dynamicModelsCache.ids = nil
		dynamicModelsCache.fetched = time.Time{}
		dynamicModelsCache.lastFail = time.Time{}
		dynamicModelsCache.Unlock()
	})
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		return 200, `{"code":0,"data":{"models":[` +
			`{"id":"glm-5.2","maxInputTokens":200000,"maxOutputTokens":32000,` +
			`"supportsToolCall":true,"supportsImages":true,` +
			`"reasoning":{"supportedEfforts":["low","high"],"defaultEffort":"high"}},` +
			`{"id":"hy3","maxInputTokens":1000,"maxOutputTokens":8192}],` +
			`"agents":[{"name":"cli","models":["glm-5.2","hy3"]}]}}`, false
	})
	h := NewHandler(Config{Pool: testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at", ExpiresAt: 9999999999}), Upstream: up, APIKey: "sk-test"})

	req := httptest.NewRequest("GET", "/codex/models?client_version=0.162.1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("无认证应 401，got %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "/codex/models?client_version=0.162.1", nil)
	req.Header.Set("Authorization", "Bearer sk-test")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var resp struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Models) != 2 {
		t.Fatalf("want 2 models got %d: %v", len(resp.Models), resp.Models)
	}
	first := resp.Models[0]
	if first["slug"] != "cn:glm-5.2" {
		t.Errorf("slug 应保留 cn: 前缀: %v", first["slug"])
	}
	if first["context_window"] != float64(200000) {
		t.Errorf("context_window=%v", first["context_window"])
	}
	last := resp.Models[1]
	if last["slug"] != "cn:hy3" {
		t.Errorf("第二个模型 slug=%v", last["slug"])
	}
}
