package server

// /v1/models 的 Anthropic 形状（上游 #363 的 listing 部分）。
//
// 背景：官方 Anthropic SDK 列模型读的是 {data:[{type,id,display_name,created_at}],
// has_more, first_id, last_id}，不是 OpenAI 的 {object:"list",data:[…]}。同一个端点
// 靠 anthropic-version 头或 ?beta 开关分流（鉴权早已由 withDualAuth 覆盖 x-api-key）。
//
// 两个坑值得钉：
//   - id 必须保留 cn:/global: 前缀 —— 剥掉后 global: 模型会被裸名送到 cn（11102）；
//   - created_at 必须是**稳定**值 —— 上游目录没有该字段，按请求时间生成会让客户端
//     每次刷新都看到「模型刚被创建」。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAnthropicModelListShape(t *testing.T) {
	got := anthropicModelList([]map[string]any{
		{"id": "cn:glm-5.2", "name": "GLM 5.2"},
		{"id": "global:kimi-k3-1"}, // 没有 name → display_name 回落 id
	}, nil)
	data, ok := got["data"].([]map[string]any)
	if !ok || len(data) != 2 {
		t.Fatalf("data=%v", got["data"])
	}
	if data[0]["type"] != "model" || data[0]["id"] != "cn:glm-5.2" ||
		data[0]["display_name"] != "GLM 5.2" || data[0]["created_at"] != anthropicModelCreatedAt {
		t.Fatalf("第一条不对：%v", data[0])
	}
	if data[1]["display_name"] != "global:kimi-k3-1" {
		t.Fatalf("display_name 应回落 id：%v", data[1])
	}
	if got["first_id"] != "cn:glm-5.2" || got["last_id"] != "global:kimi-k3-1" {
		t.Fatalf("first/last id 不对：%v", got)
	}
	if got["has_more"] != false {
		t.Fatalf("has_more 应恒 false（不分页）：%v", got["has_more"])
	}
}

func TestAnthropicModelListAliases(t *testing.T) {
	got := anthropicModelList(nil, map[string]string{
		"cn:my-opus":     "global:opus", // 裸名出口：cn:x → 裸名 x
		"global:only-gl": "global:gl",   // 只在 global 配 → 保留前缀
		"global:my-opus": "global:opus", // 与 cn 同目标 → 不重复出
		"cn:claude-*":    "global:opus", // 通配是模式不是 id → 跳过
	})
	ids := []string{}
	for _, e := range got["data"].([]map[string]any) {
		ids = append(ids, e["id"].(string))
	}
	// global-only 的别名带前缀出（裸名在 cn 解不到它，剥前缀会指错域）。
	want := []string{"my-opus", "global:only-gl"}
	if len(ids) != len(want) {
		t.Fatalf("ids=%v want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids=%v want %v（顺序应稳定按 key 排序）", ids, want)
		}
	}
}

func TestAnthropicModelListEmpty(t *testing.T) {
	got := anthropicModelList(nil, nil)
	if n := len(got["data"].([]map[string]any)); n != 0 {
		t.Fatalf("空目录 data 应为空切片，got %d", n)
	}
	// Anthropic 契约要求这两个键存在，空目录时为 null。
	if v, has := got["first_id"]; !has || v != nil {
		t.Fatalf("first_id 应为显式 null：%v", got)
	}
	if v, has := got["last_id"]; !has || v != nil {
		t.Fatalf("last_id 应为显式 null：%v", got)
	}
}

func TestModelsShapeByRequest(t *testing.T) {
	h := NewHandler(Config{Pool: testPoolWith(), APIKey: "secret"})
	get := func(target string, hdr map[string]string) map[string]any {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer secret")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("target=%s code=%d body=%s", target, rec.Code, rec.Body)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("响应不是 JSON: %v (%s)", err, rec.Body)
		}
		return body
	}

	// 默认（OpenAI 形状）：object=list，不带 has_more。
	if body := get("/v1/models", nil); body["object"] != "list" {
		t.Fatalf("默认应为 OpenAI 形状：%v", body)
	}
	for _, tc := range []struct {
		name   string
		target string
		hdr    map[string]string
	}{
		{"anthropic header", "/v1/models", map[string]string{"anthropic-version": "2023-06-01"}},
		{"beta query", "/v1/models?beta", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := get(tc.target, tc.hdr)
			if _, has := body["object"]; has {
				t.Fatalf("Anthropic 形状不该带 object：%v", body)
			}
			if v, has := body["has_more"]; !has || v != false {
				t.Fatalf("has_more 应为 false：%v", body)
			}
			if _, has := body["data"]; !has {
				t.Fatalf("必须有 data：%v", body)
			}
		})
	}
}
