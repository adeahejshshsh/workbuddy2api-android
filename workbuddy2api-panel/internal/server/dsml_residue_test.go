// dsml_residue_test.go 上游丢了工具调用块的外层开标签、正文只剩闭标签（issue #346）。
//
// 线上形态：正文只有两行 `</…DSML… invoke>` / `</…DSML… calls>`、finish_reason=stop、
// 零 tool_calls。两条闸门同时放过了它——
//  1. 修复层以开标签为锚，这种残片原样透出成正文；
//  2. toolonly 救援把「以 `</…DSML… calls>` 结尾」当成「完整调用块，客户端会自己执行」，
//     直接跳过续写，回合于是以两行乱码收尾、任务卡片再也不动。
//
// 修法：修复层剪掉整行残片（internal/upstream），残片不再算「有标记」（narration.go），
// 让已有的 toolonly 救援接手。
package server

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// residueText 报告里的原样正文（37 字符，竖线是两个 U+FF5C）。
const residueText = "\n</\uFF5C\uFF5CDSML\uFF5C\uFF5C invoke>\n</\uFF5C\uFF5CDSML\uFF5C\uFF5C calls>"

// residueSeg 首段：正文只有孤立闭标签 + finish=stop（报告里的最小形态）。
func residueSeg() string {
	d, _ := json.Marshal(residueText)
	return `data: {"id":"t1","choices":[{"index":0,"delta":{"content":` + string(d) + `}}]}` + "\n\n" +
		`data: {"id":"t1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":106507,"completion_tokens":46,"total_tokens":106553}}` + "\n\n" +
		"data: [DONE]\n\n"
}

// TestResidueOnlyTextTriggersOneToolRescue 只剩闭标签的正文必须触发一次安全续写，
// 而不是当成「客户端会解析的调用块」就此收尾。
func TestResidueOnlyTextTriggersOneToolRescue(t *testing.T) {
	up, reqs := fakeContinueUpstream(t, func(call int) (int, string) { return 200, segToolOnlyToolCall })
	r := newToolOnlyReader(t, up, toolLoopBody, residueSeg())
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("只剩闭标签应续写一次, 续写请求数=%d", len(*reqs))
	}
	msgs, _ := reqBody(t, (*reqs)[0])["messages"].([]any)
	last, _ := msgs[len(msgs)-1].(map[string]any)
	if s, _ := last["content"].(string); !strings.Contains(s, "直接调用工具") {
		t.Fatalf("续写指令应要求直接调用工具，实际 %q", s)
	}
	if s := string(out); !strings.Contains(s, `"tool_calls"`) || !strings.Contains(s, "read_file") {
		t.Fatalf("客户端应收到续写段还原出的工具调用:\n%s", s)
	}
}

// TestToolCallMarkupStateResidue 残片与「完整调用块」必须分流：前者要救，后者不能救
// （客户端会执行它，续写会造出第二次调用）。
func TestToolCallMarkupStateResidue(t *testing.T) {
	cases := []struct {
		name string
		text string
		want markupState
	}{
		{"只剩闭标签", residueText, markupNone},
		{"闭标签带缩进", "  " + strings.TrimSpace(residueText) + "\n", markupNone},
		{"完整块", "<\uFF5C\uFF5CDSML\uFF5C\uFF5C calls>\n</\uFF5C\uFF5CDSML\uFF5C\uFF5C calls>", markupComplete},
		{"正文夹着标记但以闭标签收尾", "收尾写 </\uFF5C\uFF5CDSML\uFF5C\uFF5C calls>", markupComplete},
		{"没有标记", "普通一句话", markupNone},
	}
	for _, c := range cases {
		if got := toolCallMarkupState(c.text); got != c.want {
			t.Fatalf("%s: toolCallMarkupState=%v want %v", c.name, got, c.want)
		}
	}
}
