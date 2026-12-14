package scheduler

// 面板「测试」的能力探针判据（上游 bb963632）。
//
// 为什么必须「真产出匹配的 tool_call」：只回文本的模型在真实回合里会让客户端白等
// （上游实测 98s/58s），面板把它标成可用就是假绿 —— 用户点「测试」得到的结论必须
// 能预测真实回合的行为。
//
// 同名工具但**参数里没有本次随机 token** 也不算通过：那是模型自己编了个路径，
// 与「真的动手读了」是两件事。
//
// 变异判据：把 probeToolMatched 的 token 校验去掉 → 用例 3 红；去掉 mode 分支
// （capability 也按 content 判开窗）→ 用例 1 红。

import (
	"strings"
	"testing"
)

// probeSSE 把若干 data 帧拼成一段 SSE 流。
func probeSSE(frames ...string) string {
	return strings.Join(frames, "\n\n") + "\n\n"
}

func runScan(t *testing.T, mode probeMode, token string, frames ...string) (bool, string) {
	t.Helper()
	opened, limited, _, detail := scanProbeStream(strings.NewReader(probeSSE(frames...)), mode, token)
	if limited {
		t.Fatalf("不该判限流: %s", detail)
	}
	return opened, detail
}

// TestCapabilityProbeRejectsTextOnly 只回文本 → 不通过，且回执说清楚原因。
func TestCapabilityProbeRejectsTextOnly(t *testing.T) {
	opened, detail := runScan(t, probeForCapability, "tok123",
		`data: {"choices":[{"index":0,"delta":{"role":"assistant"}}]}`,
		`data: {"choices":[{"index":0,"delta":{"content":"I cannot read files."}}]}`,
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
		`data: [DONE]`,
	)
	if opened {
		t.Fatal("只回文本不该算通过（真实回合会白等）")
	}
	if !strings.Contains(detail, "只返回了文本") {
		t.Fatalf("回执应指出只回文本，got %q", detail)
	}
}

// TestCapabilityProbeAcceptsMatchingToolCall 名字 + 参数带 token 才算通过。
func TestCapabilityProbeAcceptsMatchingToolCall(t *testing.T) {
	opened, detail := runScan(t, probeForCapability, "tok123",
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"Read","arguments":"{\"file_path\":\"/external/probe-tok123.txt\"}"}}]}}]}`,
		`data: [DONE]`,
	)
	if !opened {
		t.Fatalf("匹配的 tool_call 应通过，got %q", detail)
	}
}

// TestCapabilityProbeAccumulatesSplitArguments arguments 分片在多个帧里要拼起来再判。
func TestCapabilityProbeAccumulatesSplitArguments(t *testing.T) {
	opened, detail := runScan(t, probeForCapability, "abc",
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"Read","arguments":"{\"file_"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"path\":\"/external/probe-abc.txt\"}"}}]}}]}`,
		`data: [DONE]`,
	)
	if !opened {
		t.Fatalf("分片 arguments 拼起来应能通过，got %q", detail)
	}
}

// TestCapabilityProbeRejectsWrongToken 名字对但 token 对不上 = 模型编的路径，不通过。
func TestCapabilityProbeRejectsWrongToken(t *testing.T) {
	opened, detail := runScan(t, probeForCapability, "tok123",
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"Read","arguments":"{\"file_path\":\"/etc/passwd\"}"}}]}}]}`,
		`data: [DONE]`,
	)
	if opened {
		t.Fatal("token 对不上不该通过")
	}
	if !strings.Contains(detail, "不符") {
		t.Fatalf("回执应指出工具调用与探测请求不符，got %q", detail)
	}
}

// TestWindowProbeStillAcceptsContent 窗口探针语义不变：非空 content 即算开窗
// （额度不白扔），不要求 tool_call。
func TestWindowProbeStillAcceptsContent(t *testing.T) {
	opened, detail := runScan(t, probeForWindow, "",
		`data: {"choices":[{"index":0,"delta":{"content":"ok"}}]}`,
	)
	if !opened {
		t.Fatalf("窗口探针应维持「有内容即开窗」，got %q", detail)
	}
}
