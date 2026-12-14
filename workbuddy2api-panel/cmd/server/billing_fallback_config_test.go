package main

// config cn 段的 billing 换域接线（上游 #360 / #368）。
//
// 两条边界都由 applyCNBase 的**顺序**保证：
//   - 配了 billing_fallback 才注入，默认空（凭证外发由运维显式选择）；
//   - 显式 billing_base（自建/反代）必须把换域关掉 —— 否则用户的 token 会被发到
//     一台运维没选中的官方主机上。

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

func TestApplyCNBaseDefaultOff(t *testing.T) {
	up := upstream.New()
	cfg := &Config{}
	applyCNBase(up, cfg)
	if len(up.BillingFallbackCN) != 0 {
		t.Fatalf("默认不该有备用域：%v", up.BillingFallbackCN)
	}
	if up.ChatBaseCN == "" || up.BillingBaseCN == "" {
		t.Fatalf("空配置应保持内置默认：chat=%q billing=%q", up.ChatBaseCN, up.BillingBaseCN)
	}
}

func TestApplyCNBaseExplicitFallback(t *testing.T) {
	up := upstream.New()
	cfg := &Config{}
	cfg.Cn.BillingFallback = []string{"https://www.codebuddy.cn"}
	applyCNBase(up, cfg)
	if len(up.BillingFallbackCN) != 1 || up.BillingFallbackCN[0] != "https://www.codebuddy.cn" {
		t.Fatalf("应注入换域候选：%v", up.BillingFallbackCN)
	}
}

// TestApplyCNBaseExplicitBillingBaseClearsFallback 显式 base 优先：换域被关掉。
func TestApplyCNBaseExplicitBillingBaseClearsFallback(t *testing.T) {
	up := upstream.New()
	cfg := &Config{}
	cfg.Cn.BillingBase = "https://billing.internal.example"
	cfg.Cn.BillingFallback = []string{"https://www.codebuddy.cn"}
	applyCNBase(up, cfg)
	if up.BillingBaseCN != "https://billing.internal.example" {
		t.Fatalf("显式 base 应生效：%q", up.BillingBaseCN)
	}
	if len(up.BillingFallbackCN) != 0 {
		t.Fatalf("显式 base 必须关掉换域（凭证不外发到没选中的主机）：%v", up.BillingFallbackCN)
	}
}
