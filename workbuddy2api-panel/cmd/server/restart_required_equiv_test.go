package main

import (
	"slices"
	"testing"
)

// TestRestartRequiredQuotaScanModelsNilEqualsEmpty：旧配置缺键/null（nil 切片）与面板
// 空输入提交的 []（非 nil 空切片）语义相同（都不限白名单），不得报告需重启。
func TestRestartRequiredQuotaScanModelsNilEqualsEmpty(t *testing.T) {
	prev := map[string]any{"pool": map[string]any{"quota_scan_models": nil}}
	next := map[string]any{"pool": map[string]any{"quota_scan_models": []any{}}}
	if fields := restartRequiredFields(prev, next); slices.Contains(fields, "pool.quota_scan_models") {
		t.Fatalf("null 与 [] 语义相同，不应报告需重启：%v", fields)
	}
	missing := map[string]any{"pool": map[string]any{}}
	if fields := restartRequiredFields(missing, next); slices.Contains(fields, "pool.quota_scan_models") {
		t.Fatalf("缺键与 [] 语义相同，不应报告需重启：%v", fields)
	}
	changed := map[string]any{"pool": map[string]any{"quota_scan_models": []any{"deepseek-v4.1-flash"}}}
	if fields := restartRequiredFields(prev, changed); !slices.Contains(fields, "pool.quota_scan_models") {
		t.Fatalf("模型白名单真实变化必须报告需重启：%v", fields)
	}
}

// TestRestartRequiredModelIdleTimeoutNilEqualsEmpty：上一条同类的 map 字段（nil/缺键 vs
// 空对象），同样只在真实条目变化时才报告重启。
func TestRestartRequiredModelIdleTimeoutNilEqualsEmpty(t *testing.T) {
	prev := map[string]any{}
	next := map[string]any{"upstream": map[string]any{"model_idle_timeout_seconds": map[string]any{}}}
	if fields := restartRequiredFields(prev, next); slices.Contains(fields, "upstream.model_idle_timeout_seconds") {
		t.Fatalf("nil 与空 map 语义相同，不应报告需重启：%v", fields)
	}
	changed := map[string]any{"upstream": map[string]any{"model_idle_timeout_seconds": map[string]any{"deepseek-v4.1-flash": float64(600)}}}
	if fields := restartRequiredFields(prev, changed); !slices.Contains(fields, "upstream.model_idle_timeout_seconds") {
		t.Fatalf("model_idle_timeout_seconds 真实变化必须报告需重启：%v", fields)
	}
}
