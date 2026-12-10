package server

import "testing"

// bareRealmChoice 的判定表（issue #320）：域目录是硬前提——目录未知或明确没有
// 该模型的域不参与选择，宁可退回 cn 也不把裸名打到接不住它的域上（上游回请求级
// 4xx、换号也没用）。
func TestBareRealmChoice(t *testing.T) {
	cn := []string{"deepseek-v4.1-flash", "hunyuan-image-alpha"}
	gl := []string{"deepseek-v4.1-flash", "gpt-5.4"}
	cases := []struct {
		name           string
		pref, bare     string
		cnIDs, glNames []string
		capCN, capGL   int
		want           string
	}{
		// 默认档：任何输入都回 cn（现状零变化）。
		{"default-unset", "", "deepseek-v4.1-flash", cn, gl, 3, 5, "cn"},
		{"default-cn", "cn", "deepseek-v4.1-flash", cn, gl, 0, 5, "cn"},
		{"default-junk", "loadbalance", "deepseek-v4.1-flash", cn, gl, 0, 5, "cn"},
		// global 档：global 有号有模型才走；cn 兜底永远成立。
		{"global-yes", "global", "deepseek-v4.1-flash", cn, gl, 3, 5, "global"},
		{"global-no-capacity", "global", "deepseek-v4.1-flash", cn, gl, 3, 0, "cn"},
		{"global-lacks-model", "global", "hunyuan-image-alpha", cn, gl, 3, 5, "cn"},
		{"global-catalog-unknown", "global", "deepseek-v4.1-flash", cn, nil, 3, 5, "cn"},
		{"global-no-accounts", "global", "deepseek-v4.1-flash", cn, gl, 3, 0, "cn"},
		// 生产形态：global 档不查 CN 目录，cnIDs 恒为 nil。cn 号还在不能让 global 档失效
		// （#320 真号实测：cn 有 27 号时裸名恒落 cn）。
		{"global-cn-catalog-unknown", "global", "deepseek-v4.1-flash", nil, gl, 3, 5, "global"},
		{"global-cn-catalog-unknown-no-cap", "global", "deepseek-v4.1-flash", nil, gl, 0, 5, "global"},
		// auto 档：两域目录都已知才比较；平手回 cn。
		{"auto-global-more", "auto", "deepseek-v4.1-flash", cn, gl, 3, 5, "global"},
		{"auto-cn-more", "auto", "deepseek-v4.1-flash", cn, gl, 5, 3, "cn"},
		{"auto-tie", "auto", "deepseek-v4.1-flash", cn, gl, 4, 4, "cn"},
		{"auto-lacks-both", "auto", "kling-video-v3", cn, gl, 3, 5, "cn"},
		{"auto-cn-unknown", "auto", "deepseek-v4.1-flash", nil, gl, 3, 5, "cn"},
		{"auto-gl-unknown", "auto", "deepseek-v4.1-flash", cn, nil, 3, 5, "cn"},
	}
	for _, tc := range cases {
		if got := bareRealmChoice(tc.pref, tc.bare, tc.cnIDs, tc.glNames, tc.capCN, tc.capGL); got != tc.want {
			t.Errorf("%s: bareRealmChoice(%q,%q) = %q, want %q", tc.name, tc.pref, tc.bare, got, tc.want)
		}
	}
}
