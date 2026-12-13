package server

// 长时间额度窗口的结构化字段（上游 2fab825d）。
//
// 判据是「retryable:false 只给自家窗口停车」：
//   - 上游 6004/6000 是模型级限流 —— 换模型就能继续跑，标成不可重试会把客户端整轮打死，
//     只带 reset_at（重试语义交给 429 本身）；
//   - 我们自己按窗口百分比停的车，额度是真的到顶 —— 才带 retryable:false。
//
// 变异判据：把 notRetryable 分支删掉（无条件写 retryable:false，或干脆不写）→ 用例红。

import (
	"testing"
	"time"
)

func TestModelQuotaWindowFields(t *testing.T) {
	now := time.Now()

	// 窗口太短 / 没有重置时刻：不下发结构化字段，让客户端按普通可重试处理。
	if got := modelQuotaWindowFields(time.Time{}, false); got != nil {
		t.Fatalf("Until 零值应返回 nil，got %v", got)
	}
	if got := modelQuotaWindowFields(now.Add(5*time.Minute), true); got != nil {
		t.Fatalf("剩余不足 10 分钟应返回 nil（客户端正常退避即可），got %v", got)
	}

	// 上游配额：只给 reset_at，绝不给 retryable:false。
	until := now.Add(30 * time.Minute)
	got := modelQuotaWindowFields(until, false)
	if got == nil {
		t.Fatal("30 分钟窗口应下发 reset_at")
	}
	if _, ok := got["retryable"]; ok {
		t.Fatalf("上游 6004/6000 不得标 retryable:false（换模型还能跑）: %v", got)
	}
	if v, ok := got["reset_at"].(int64); !ok || v != until.Unix() {
		t.Fatalf("reset_at=%v want %d", got["reset_at"], until.Unix())
	}

	// 自家窗口停车：reset_at + retryable:false。
	got = modelQuotaWindowFields(until, true)
	if got == nil {
		t.Fatal("30 分钟窗口应下发字段")
	}
	if v, ok := got["retryable"].(bool); !ok || v {
		t.Fatalf("自家窗口停车应带 retryable:false，got %v", got["retryable"])
	}
	if v, ok := got["reset_at"].(int64); !ok || v != until.Unix() {
		t.Fatalf("reset_at=%v want %d", got["reset_at"], until.Unix())
	}
}
