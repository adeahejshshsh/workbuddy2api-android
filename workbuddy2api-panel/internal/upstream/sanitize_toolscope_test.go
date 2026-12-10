package upstream

import (
	"strings"
	"testing"
)

// TestSanitizeToolsIgnoresBrandScope 工具描述是**客户端配置**，不是用户发言。
//
// features.sanitize_brand_scope=identity（brandGlobal=false）只该收窄 messages ——
// 那个开关的语义是「用户说的话不改」。tools[].function.description 是客户端作者写的
// 固定模板句，identity 档下漏洗等于白送一条 11‑-128 指纹（issue #337）。
//
// 本仓 sanitizeTools 的实现是 `_ = brandGlobal` + 恒调 sanitizeTextIdentity，本用例把
// 这个「有意忽略参数」的行为钉住 —— 否则哪天有人「顺手」把它改成按 brandGlobal 分支，
// 这个缺口会静默回来。
func TestSanitizeToolsIgnoresBrandScope(t *testing.T) {
	const sent = "You are a helpful coding assistant built on FooBar."
	mk := func() []any {
		return []any{map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "search",
				"description": sent + " Use it to search.",
			},
		}}
	}
	descOf := func(v []any) string {
		fn, _ := v[0].(map[string]any)["function"].(map[string]any)
		d, _ := fn["description"].(string)
		return d
	}

	// identity 档（brandGlobal=false）：身份句仍然要洗。
	identity := mk()
	sanitizeTools(identity, false)
	d := descOf(identity)
	if !strings.HasPrefix(d, "You are a helpful AI assistant.") {
		t.Errorf("identity 档下工具描述的身份句漏洗: %q", d)
	}
	// 尾部是真实用法说明，不属于指纹，必须保留。
	if !strings.Contains(d, "Use it to search.") {
		t.Errorf("描述尾部丢失: %q", d)
	}

	// all 档（brandGlobal=true）：行为必须与 identity 档一致（工具描述不受该开关约束）。
	all := mk()
	sanitizeTools(all, true)
	if got := descOf(all); got != d {
		t.Errorf("两档对工具描述的处理应一致：identity=%q all=%q", d, got)
	}
}
