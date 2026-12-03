package panel

import (
	"os"
	"strings"
	"testing"
)

// 模型规则页账号表的列宽必须覆盖**每一列**（issue #309）。
//
// 这条表用 table-layout:fixed 定宽（右栏一窄就多出摇不动的横向滚动条，所以不能自适应），
// 而固定布局下没写宽度的列拿不到剩余空间——加「积分」列时宽度规则还是旧的 3 条，
// 第 4 列「操作（配置）」就被压成 0 宽整列消失，面板上看着像那一列被删了。
//
// 断言结构而不是具体百分比：列数变了只要宽度规则跟着補齐就绿。
func TestModelRulesAccTableCoversEveryColumn(t *testing.T) {
	raw, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	src := string(raw)

	head := strings.Index(src, `id="view-modelrules"`)
	if head < 0 {
		t.Fatal("找不到 view-modelrules")
	}
	tail := strings.Index(src[head:], "</thead>")
	if tail < 0 {
		t.Fatal("modelrules 视图里找不到 </thead>")
	}
	seg := src[head : head+tail]
	// 数 "<th>" 与 "<th "，别把 <thead> 自己算进去。
	cols := strings.Count(seg, "<th>") + strings.Count(seg, "<th ")
	if cols < 2 {
		t.Fatalf("表头列数 %d 不合理", cols)
	}

	if got := strings.Count(src, "#view-modelrules table.acc th:nth-child("); got != cols {
		t.Fatalf("表头 %d 列但只有 %d 条宽度规则 —— table-layout:fixed 下缺宽度的列会被压成 0 宽（#309）", cols, got)
	}
}
