package upstream

// 迟到错误帧与换号窗口（上游 #366）。
//
// 两个真实形态都得对：
//  1. **非流式**：上游 200 里先吐正文、再吐一帧额度错误 → 已有的正文必须交付
//     （客户端已经为这段内容付过钱，丢掉等于白花钱 + 强制重试）；只有「零产出 +
//     错误帧」才算失败、才换号。
//  2. **流式**的同类问题在本仓的落点是 `server.sseCommitWriter`（首帧否决在
//     writer 层，不在 StreamHint）——窗口不能停在第一个 data 帧，用例见
//     internal/server/head_veto_window_test.go。
//
// 变异判据：把 Aggregate 的 zero-output 判据去掉（无条件返回 frameErr）→ 用例 1 红。

import (
	"strings"
	"testing"
)

const lateErrorFrame = `data: {"code":6004,"msg":"使用量已超出频率限制"}` + "\n\n"

func TestAggregateLateErrorFrameKeepsContent(t *testing.T) {
	raw := "data: " + `{"object":"chat.completion.chunk","id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"已经生成的内容"}}]}` + "\n\n" +
		lateErrorFrame +
		"data: " + `{"object":"chat.completion.chunk","id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	out, err := Aggregate(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("有正文时迟到错误帧不该判失败：%v", err)
	}
	// 聚合结果是 chat.completion 形态：正文在 choices[0].message.content。
	choices, _ := out["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices 形态不对：%+v", out)
	}
	c0, _ := choices[0].(map[string]any)
	msg, _ := c0["message"].(map[string]any)
	if txt, _ := msg["content"].(string); txt != "已经生成的内容" {
		t.Fatalf("正文必须保留，got %q", txt)
	}
}

func TestAggregateErrorFrameOnlyIsFailure(t *testing.T) {
	raw := lateErrorFrame + "data: [DONE]\n\n"
	if _, err := Aggregate(strings.NewReader(raw)); err == nil {
		t.Fatal("零产出 + 错误帧应判失败（handler 据此换号）")
	} else if !IsErrorFrame(err) {
		t.Fatalf("应是 ErrorFrame（带原文供分类），got %T %v", err, err)
	}
}
