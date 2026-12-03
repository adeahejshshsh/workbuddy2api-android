// paid_variant_test.go /v1/models 列出付费变体（ModelRateLimitCap.paidId，#310）。
//
// 官方客户端把付费档并进免费那一行、撞顶后自己切过去，所以 clientpick 把它滤出
// 菜单（不进 auto/preset 候选链）——但网关用户点名 `global:xxx-sg` 就能按积分续跑，
// 不列出来客户端发现不了。报告者实测撞顶回的是 6004（不是账号级 429）。
package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// paidVariantCatalog 一份带 ModelRateLimitCap.lines 的 CN 目录答复。
func paidVariantCatalog(t *testing.T) *upstream.Client {
	t.Helper()
	return &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `{"code":0,"data":{"models":[{"id":"glm-5.2","maxInputTokens":200000,"maxOutputTokens":32000}],` +
				`"agents":[{"name":"cli","models":["glm-5.2"]}]}}`
			if strings.HasSuffix(r.URL.Path, "/v3/config") {
				body = `{"code":0,"data":{"models":[` +
					`{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","maxOutputTokens":128000},` +
					`{"id":"deepseek-v4.1-flash-sg","name":"DeepSeek-V4.1-Flash SG","maxOutputTokens":128000}],` +
					`"agents":[{"name":"cli","models":["deepseek-v4.1-flash"]}],` +
					`"productFeaturesConfig":{"ModelRateLimitCap":{"lines":[` +
					`{"freeId":"deepseek-v4.1-flash","paidId":"deepseek-v4.1-flash-sg"}]}}}}`
			}
			return &http.Response{StatusCode: 200,
				Header: http.Header{"Content-Type": []string{"application/json"}},
				Body:   io.NopCloser(strings.NewReader(body))}, nil
		})},
		ChatBaseCN:    "https://cn.example",
		BillingBaseCN: "https://cn.example",
	}
}

func paidVariantModels(t *testing.T, cfg Config) map[string]map[string]any {
	t.Helper()
	h := NewHandler(cfg)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/models", nil))
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]map[string]any, len(resp.Data))
	for _, e := range resp.Data {
		if id, _ := e["id"].(string); id != "" {
			out[id] = e
		}
	}
	return out
}

func TestV1ModelsListsPaidVariant(t *testing.T) {
	resetDynamicModelsCache()
	up := paidVariantCatalog(t)
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at", ExpiresAt: 9999999999})
	if _, err := up.FetchModels(p.AuthByUID("u1")); err != nil {
		t.Fatalf("FetchModels: %v", err)
	}
	got := paidVariantModels(t, Config{Pool: p, Upstream: up})

	paid, ok := got["cn:deepseek-v4.1-flash-sg"]
	if !ok {
		t.Fatalf("/v1/models 少了付费变体：%v", got)
	}
	if v, _ := paid["paid_variant_of"].(string); v != "cn:deepseek-v4.1-flash" {
		t.Errorf("paid_variant_of = %q，want 指回免费档 cn:deepseek-v4.1-flash", v)
	}
	if n, _ := paid["name"].(string); !strings.HasSuffix(n, "（付费）") {
		t.Errorf("name = %q，want 带（付费）后缀——它与免费档同名，客户端下拉里分不出", n)
	}
	if free, ok := got["cn:deepseek-v4.1-flash"]; ok {
		if _, has := free["paid_variant_of"]; has {
			t.Errorf("免费档不该带 paid_variant_of：%v", free)
		}
	}

	// 黑名单同样管这一行：留着等于告诉客户端「这个能用」。
	hidden := paidVariantModels(t, Config{
		Pool: p, Upstream: up, ModelsHidden: []string{"deepseek-v4.1-flash-sg"},
	})
	if _, ok := hidden["cn:deepseek-v4.1-flash-sg"]; ok {
		t.Errorf("黑名单里的付费变体不该列出：%v", hidden)
	}
}
