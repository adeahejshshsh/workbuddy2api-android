package server

// 6004 的「先换号」路径不占 MaxRotate（#311 的 accountBudget 口径）。
//
// 本仓此前没有这层：6004 换号走外层循环的自然迭代，**每次都消耗一个 MaxRotate 名额**。
// 于是 MaxRotate=1 的部署在第一个号撞 6004 后就直接落到 429/503 —— 而池里别的号可能
// 还有这个模型的免费窗口。这条用例钉住「MaxRotate=1 也能试完两个号」。

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func Test6004RotationDoesNotConsumeMaxRotate(t *testing.T) {
	up := &modelAwareUpstream{}
	up.reply = append(up.reply,
		struct {
			status int
			body   string
		}{429, rateLimit6004Body},
		struct {
			status int
			body   string
		}{200, okChatSSE},
	)
	p := testPoolWith(
		&auth.Auth{UID: "u1", AccessToken: "at-u1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "u2", AccessToken: "at-u2", ExpiresAt: 9999999999},
	)
	h := NewHandler(Config{
		Pool: p, Upstream: up.client(),
		// 只允许换一次号：6004 换号不占它，所以两个号都能试到。
		// **不配 ModelFallback**：配了会走「降级」分支，测的就不是「换号」了。
		MaxRotate: 1,
	})
	doFallbackChat(h, "m1") // 状态码不是本用例的判据（见下）
	got := up.seen()
	if len(got) < 2 {
		t.Fatalf("上游应至少被调用 2 次（两个号各一次），实际 %d 次: %v —— MaxRotate=1 时 6004 换号不占名额", len(got), got)
	}
	for _, m := range got {
		if m != "m1" {
			t.Fatalf("6004 换号应保持原模型 m1，实际出现 %q（序列 %v）", m, got)
		}
	}
}
