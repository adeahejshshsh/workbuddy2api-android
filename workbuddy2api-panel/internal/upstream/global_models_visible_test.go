package upstream

import "testing"

// TestVisibleChatModelIDDropsKnownMedia 企业端点窄表只有 id 没有 tags，媒体模型
// 不能靠 nonChatModel 的标签判定；按已知媒体模型表兜底，已下架/只在他域有路由的
// 出图出视频模型不得混进 global 对话名单（实测 gpt-image-2.5-sunburst 列出来必 14401）。
func TestVisibleChatModelIDDropsKnownMedia(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		{"gpt-image-2.5-sunburst", false}, // 已下架
		{"hy-image-3.5", false},           // 媒体模型（只在 global 有出图路由）
		{"hunyuan-image-alpha", false},
		{"hunyuan-image-alpha-edit", false},
		{"completion-x", false}, // 非对话前缀
		{"glm-5.2", true},
		{"deepseek-v4.1-flash", true},
		{"", false},
	}
	for _, c := range cases {
		if got := visibleChatModelID(c.id); got != c.want {
			t.Errorf("visibleChatModelID(%q)=%v want %v", c.id, got, c.want)
		}
	}
}
