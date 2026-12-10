package panel

// 余额趋势的账号身份色板必须在**两套主题**里都定义（issue #347）。
//
// app.js 的 BH_COLORS 是 `var(--bh-1..7)`；CSS 变量缺失时 var() 会**静默回落**，
// 六条曲线画成同一个颜色、控制台连报错都没有。这条用例钉住「两套主题各有一份」。

import (
	"os"
	"strings"
	"testing"
)

func TestBalanceHistoryPaletteDefinedInBothThemes(t *testing.T) {
	raw, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatalf("读 index.html: %v", err)
	}
	html := string(raw)

	// 切出两套主题的变量块：:root{...} 与 [data-theme="light"]{...}
	root := cssBlock(t, html, ":root {")
	light := cssBlock(t, html, `[data-theme="light"] {`)

	for name, block := range map[string]string{"深色 :root": root, "浅色 light": light} {
		for _, slot := range []string{"--bh-1", "--bh-2", "--bh-3", "--bh-4", "--bh-5", "--bh-6", "--bh-7"} {
			if !strings.Contains(block, slot+":") {
				t.Errorf("%s 缺少 %s：BH_COLORS 会静默回落到同一个颜色（issue #347）", name, slot)
			}
		}
	}
	// 两套的取值必须不同（浅底用 700 系压明度），否则浅色主题对比度不够。
	if root == light {
		t.Error("两套主题的色板完全相同，浅底的对比度口径没落地")
	}
}

// cssBlock 返回 selected 起第一个 { 到配对 } 之间的内容（本文件的 CSS 不含嵌套块）。
func cssBlock(t *testing.T, src, selected string) string {
	t.Helper()
	i := strings.Index(src, selected)
	if i < 0 {
		t.Fatalf("找不到 %q", selected)
	}
	start := i + len(selected)
	end := strings.Index(src[start:], "}")
	if end < 0 {
		t.Fatalf("%q 的块没有收尾", selected)
	}
	return src[start : start+end]
}
