package pool

// 手动解冷却（上游 #687 的语义，按本仓冷却域结构落地）。
//
// 本仓有两层冷却：账号级（until/coolKind/softStreak）与逐模型 modelCooldowns
// （6004 重置墙钟 / 14003 短窗 / 11102·11158 负缓存）。面板「解冻」按钮要能**只解
// 一个模型的冷却**，而不是把整号、乃至 disabled/paused 一起放回池子 —— 后者是
// Revive 的语义，混用会把醒目的禁用状态悄悄清掉。
//
// 变异判据：把 ClearCooldown 的 model 分支删掉（无条件走整域）→ 用例 1 红；
// 把「不清 disabled」的边界破坏成调 Revive → 用例 3 红。

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestClearCooldownSingleModel 只删指定模型的条目：同号其他模型与账号级状态不动。
func TestClearCooldownSingleModel(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.BlockModelBackoff("u1", "m-a", "11102 model not exist")
	p.BlockModelBackoff("u1", "m-b", "11102 model not exist")

	if !p.ClearCooldown("u1", "m-a") {
		t.Fatal("ClearCooldown 应返回 true（uid 存在）")
	}
	p.mu.RLock()
	e := p.byUID["u1"]
	_, hasA := e.modelCooldowns["m-a"]
	_, hasB := e.modelCooldowns["m-b"]
	p.mu.RUnlock()
	if hasA {
		t.Fatalf("m-a 应已解冻，仍有条目: %+v", e.modelCooldowns)
	}
	if !hasB {
		t.Fatalf("m-b 不该被顺带清掉: %+v", e.modelCooldowns)
	}
	if !e.until.IsZero() || e.coolKind != 0 {
		t.Fatalf("账号级冷却不该被单模型解冻改动: until=%v kind=%v", e.until, e.coolKind)
	}
}

// TestClearCooldownWholeDomain 不给 model = 清整个冷却域（含负缓存），可重入。
func TestClearCooldownWholeDomain(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.BlockModelBackoff("u1", "m-a", "11102 model not exist")
	p.Cooldown("u1", CoolSoft, time.Minute, "429")

	if !p.ClearCooldown("u1", "") {
		t.Fatal("应有 uid")
	}
	p.mu.RLock()
	e := p.byUID["u1"]
	n := len(e.modelCooldowns)
	until, kind, streak := e.until, e.coolKind, e.softStreak
	p.mu.RUnlock()
	if n != 0 || !until.IsZero() || kind != 0 || streak != 0 {
		t.Fatalf("整域解冻应清空账号级与全部模型条目: n=%d until=%v kind=%v streak=%d", n, until, kind, streak)
	}
	// 幂等：第二次仍返回 true，且不 panic。
	if !p.ClearCooldown("u1", "") {
		t.Fatal("幂等调用应仍返回 true")
	}
}

// TestClearCooldownKeepsDisabled 禁用号解冷却后仍是禁用：两者的恢复入口不同。
func TestClearCooldownKeepsDisabled(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.BlockModelBackoff("u1", "m-a", "11102 model not exist")
	p.Disable("u1", "人工禁用")

	p.ClearCooldown("u1", "m-a")
	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("账号应仍在池里")
	}
	if !st.Disabled {
		t.Fatal("解冷却不该把禁用状态一起清掉（那是 Revive 的语义）")
	}
}

// TestClearCooldownUnknownUID 未知 uid 返回 false（面板据此回 404）。
func TestClearCooldownUnknownUID(t *testing.T) {
	p := New("")
	if p.ClearCooldown("nope", "") {
		t.Fatal("未知 uid 应返回 false")
	}
	if p.ClearCooldown("", "") {
		t.Fatal("空 uid 应返回 false")
	}
}
