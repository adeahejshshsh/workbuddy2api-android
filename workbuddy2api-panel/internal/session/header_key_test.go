package session

// 客户端声明的会话头（上游 #356 的 X-BuddyHub-Session-ID）。
//
// 为什么值得钉：内容派生键在客户端压缩上下文后会漂移（system + 首条 user 的内容都变了），
// 压缩前后被分到不同账号而上游 prompt cache 按账号隔离 → 整段前缀 miss。头值是压缩前后
// 唯一稳定的「同一会话」证据，所以它必须**压过** body 里的键与派生键。
//
// 变异判据：把 ExtractKeyWithHeaderScoped 的头分支删掉（恒走 ExtractKeyScoped）→ 用例 1 红；
// 把头值改成原值入键（不派生）→ 用例 3 红（长度/字符集不受控）。

import (
	"strings"
	"testing"
)

func TestExtractKeyWithHeaderScoped(t *testing.T) {
	const hdr = "sess-abc"
	body1 := []byte(`{"metadata":{"conversation_id":"conv-1"},"messages":[{"role":"user","content":"hi"}]}`)
	body2 := []byte(`{"metadata":{"conversation_id":"conv-2"},"messages":[{"role":"user","content":"hi (compressed)"}]}`)

	k1 := ExtractKeyWithHeaderScoped(body1, hdr, "")
	k2 := ExtractKeyWithHeaderScoped(body2, hdr, "")
	if k1 != k2 {
		t.Fatalf("同一头值在不同 body 上必须同键（压缩漂移）：%q vs %q", k1, k2)
	}
	if !strings.HasPrefix(k1, headerKeyPrefix) {
		t.Fatalf("头派生键应带命名空间前缀 %q，got %q", headerKeyPrefix, k1)
	}
	if len(k1) != len(headerKeyPrefix)+32 { // sha256 前 16 字节 = 32 hex
		t.Fatalf("头派生键应为定长（%d hex），got %q（长度 %d）", 32, k1, len(k1))
	}
	if strings.Contains(k1, hdr) {
		t.Fatalf("头值不得原样入键（长度/字符集不受控）：%q", k1)
	}
}

// TestExtractKeyHeaderScopedByCaller 本仓差异：头键也要带 caller 作用域，
// 否则两个客户端复用同一个 SDK 默认头值时会互相抢号。
func TestExtractKeyHeaderScopedByCaller(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	a := ExtractKeyWithHeaderScoped(body, "same-header", "client-a")
	b := ExtractKeyWithHeaderScoped(body, "same-header", "client-b")
	if a == b {
		t.Fatalf("不同 caller 的头键不该相同（会抢号）：%q", a)
	}
	if !strings.HasPrefix(a, "client-a\x00"+headerKeyPrefix) {
		t.Fatalf("caller 作用域形态不符：%q", a)
	}
}

// TestExtractKeyNoHeaderFallsBack 头为空/纯空白时退回内容键（行为零变化）。
func TestExtractKeyNoHeaderFallsBack(t *testing.T) {
	body := []byte(`{"metadata":{"conversation_id":"conv-1"},"messages":[{"role":"user","content":"hi"}]}`)
	want := ExtractKeyScoped(body, "c1")
	for _, h := range []string{"", "   ", "\t\n"} {
		if got := ExtractKeyWithHeaderScoped(body, h, "c1"); got != want {
			t.Fatalf("头=%q 应退回内容键 %q，got %q", h, want, got)
		}
	}
	// 空 body 也认头（纯工具续写/无 messages 的请求仍要保持会话）。
	if got := ExtractKeyWithHeaderScoped(nil, "hdr-x", ""); !strings.HasPrefix(got, headerKeyPrefix) {
		t.Fatalf("空 body 也应认头，got %q", got)
	}
}
