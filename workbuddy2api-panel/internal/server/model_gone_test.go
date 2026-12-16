package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestImageModelMissingMarksGone 出图实测 14401（本域无此路由）后，该模型在
// 当前 realm 被标记为不可用：/v1/models 不再露出（GenerationModels 过滤），
// 且不跨域影响同名模型。
func TestImageModelMissingMarksGone(t *testing.T) {
	f := &imageFake{status: 400,
		body: `{"code":14401,"msg":"Create image failed with error: Image model [hunyuan-image-alpha] route config not found"}`}
	up := f.client()
	h := NewHandler(Config{Pool: imagePool(), Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/images/generations",
		strings.NewReader(`{"model":"cn:hunyuan-image-alpha","prompt":"x"}`)))
	if rec.Code != 400 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(f.paths) != 1 {
		t.Fatalf("14401 是请求级错误，不该换号重试（上游调用 %d 次）", len(f.paths))
	}
	if !up.ModelGone("cn", "hunyuan-image-alpha") {
		t.Fatalf("14401 后应把该模型标记为本域不可用")
	}
	if up.ModelGone("global", "hunyuan-image-alpha") {
		t.Fatalf("标记按 realm 隔离，global 不应受影响")
	}
}
