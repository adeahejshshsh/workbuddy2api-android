package upstream

import (
	"testing"
	"time"
)

// model_idle_timeout_seconds：model|effort > model > 全局 IdleTimeout（hub d640155a1）。
func TestIdleTimeoutForModelAndEffort(t *testing.T) {
	cli := &Client{IdleTimeout: 300 * time.Second}
	cli.SetModelIdleTimeouts(map[string]time.Duration{
		"deepseek-v4.1-flash":         120 * time.Second,
		"cn:deepseek-v4.1-flash|high": 600 * time.Second,
		"glm-5.3":                     90 * time.Second,
		"bogus":                       0, // 非正值丢弃
	})
	cases := []struct {
		model, effort string
		want          time.Duration
	}{
		{"deepseek-v4.1-flash", "high", 600 * time.Second},    // model|effort 命中
		{"cn:deepseek-v4.1-flash", "HIGH", 600 * time.Second}, // realm 前缀 + 大小写归一
		{"deepseek-v4.1-flash", "low", 120 * time.Second},     // 档位未命中回落模型级
		{"deepseek-v4.1-flash", "", 120 * time.Second},
		{"glm-5.3", "high", 90 * time.Second}, // 全局域同名也命中（键为裸名）
		{"other-model", "high", 300 * time.Second},
		{"bogus", "", 300 * time.Second},
	}
	for _, tc := range cases {
		if got := cli.IdleTimeoutFor(tc.model, tc.effort); got != tc.want {
			t.Errorf("IdleTimeoutFor(%q,%q)=%v want %v", tc.model, tc.effort, got, tc.want)
		}
	}
}
