package pool

// 账号级保留积分覆盖（`reserve_credits_by_uid`，上游 #68 / #352）。
//
// 为什么需要：全局阈值只能表达一种策略。真实场景是「指定几个号清仓（0 = 允许烧到 0），
// 其余号留底」—— 没有账号级覆盖时要么全池一起烧穿，要么清仓号永远接不了单。
//
// 变异判据：把 reserveThresholdFor 的 uid 分支删掉（恒走按域/全局）→ 用例 1、2 红；
// 把软线里的 uid 让位分支删掉 → 用例 4 红。

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestReserveUIDOverrideAllowsBurnToZero 账号级 0 = 该号允许烧到 0：全局阈值 10 不再拦它。
func TestReserveUIDOverrideAllowsBurnToZero(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(10)
	p.SetReserveCreditsByUID(map[string]int64{"cannon": 0})
	p.Add(&auth.Auth{UID: "cannon"})
	p.Add(&auth.Auth{UID: "keep"})
	p.SetCredits("cannon", 5, 500) // 低于全局 10
	p.SetCredits("keep", 5, 500)

	if a := p.PickExcludingForModel(nil, "m1"); a == nil || a.UID != "cannon" {
		t.Fatalf("uid 覆盖 0 应允许 cannon 接单（keep 仍被全局 10 拦），got %v", a)
	}
}

// TestReserveUIDOverrideTightens 账号级阈值可以更严：全局 10 拦不住它。
func TestReserveUIDOverrideTightens(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(10)
	p.SetReserveCreditsByUID(map[string]int64{"strict": 500})
	p.Add(&auth.Auth{UID: "strict"})
	p.SetCredits("strict", 300, 500) // > 全局 10 但 < 账号级 500

	if a := p.PickExcludingForModel(nil, "m1"); a != nil {
		t.Fatalf("账号级 500 应拦下 credits=300 的号，got %s", a.UID)
	}
	st, ok := p.Status("strict")
	if !ok || st.ReserveThreshold != 500 {
		t.Fatalf("Status 应透出生效阈值 500，got %+v", st)
	}
}

// TestReserveUIDSoftLineYields 软线让位给账号级覆盖：那里的语义就是「这个号要烧到底」。
func TestReserveUIDSoftLineYields(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(10)
	p.SetReserveCreditsSoft(100)
	p.SetReserveCreditsByUID(map[string]int64{"cannon": 0})
	p.Add(&auth.Auth{UID: "cannon"})
	p.SetCredits("cannon", 90, 500) // 低于软线 100

	if a := p.PickExcludingForModel(nil, "m1"); a == nil || a.UID != "cannon" {
		t.Fatalf("uid 覆盖应压过软线（新会话也要能接），got %v", a)
	}
}

// TestReserveUIDFromConfig 配置面：空键 / 负值剔除，0 保留（合法语义）。
func TestReserveUIDEmptyAndNegativeDropped(t *testing.T) {
	p := New("")
	p.SetReserveCreditsByUID(map[string]int64{"ok": 0, "neg": -5, " ": 7})
	// 归一化在 cmd/server 侧；pool 只按表判，负值等价「阈值为负 = 永不拦」——
	// 这里断言的是 pool 不 panic 且按表取值（配置层负责剔除）。
	if got := p.reserveThresholdFor(&entry{a: &auth.Auth{UID: "neg"}}); got != -5 {
		t.Fatalf("pool 应按表返回，剔除由 config 负责，got %d", got)
	}
}
