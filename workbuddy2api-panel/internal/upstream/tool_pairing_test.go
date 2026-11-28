// tool_pairing_test.go 出站工具配对三步（merge/repack/cleanup）的行为钉桩。
//
// 断言口径来自 2026-09-20 的线上实机定位：上游对「声明 tool_calls 的 assistant 之后必须
// 紧跟它自己的结果」有硬校验，违反即 400 code=11148（tool_call_sequence_broken）并顶死整条
// 会话（换号无效）。对照实验见 mergeAdjacentToolCalls 注释。
package upstream

import (
	"encoding/json"
	"strings"
	"testing"
)

// msgs 解析测试用的 messages JSON 数组。
func msgs(t *testing.T, s string) []any {
	t.Helper()
	var v []any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("parse messages: %v", err)
	}
	return v
}

// summarize 把消息序列压成可读摘要：assistant 带 tool_calls 记 "assistant(id1,id2)"，
// 其余记 "role(-)"。用于逐条比对「合并后长什么样」。
func summarize(messages []any) []string {
	out := make([]string, 0, len(messages))
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		if !ok {
			out = append(out, "<non-object>")
			continue
		}
		role, _ := msg["role"].(string)
		if role == "tool" {
			id, _ := msg["tool_call_id"].(string)
			out = append(out, "tool("+id+")")
			continue
		}
		ids := []string{}
		if tcs, ok := msg["tool_calls"].([]any); ok {
			for _, tci := range tcs {
				if tc, ok := tci.(map[string]any); ok {
					id, _ := tc["id"].(string)
					ids = append(ids, id)
				}
			}
		}
		if len(ids) > 0 {
			out = append(out, role+"("+strings.Join(ids, ",")+")")
			continue
		}
		out = append(out, role+"(-)")
	}
	return out
}

func assertSummary(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("消息数不符:\n got %v\nwant %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("消息[%d] = %s want %s\n got %v\nwant %v", i, got[i], want[i], got, want)
		}
	}
}

// TestMergeAdjacentToolCalls 背靠背的两条 assistant.tool_calls 必须合成一条。
//
// 这是部分 OpenAI 兼容 agent 客户端回放并行工具调用的报文形状（同一批调用
// 拆成多条独立 assistant 消息），上游 deepseek 系模型对它判 11148。
func TestMergeAdjacentToolCalls(t *testing.T) {
	const (
		aNil = `{"role":"assistant","content":null,"tool_calls":[{"id":"c00","type":"function","function":{"name":"f","arguments":"{}"}}]}`
		aC01 = `{"role":"assistant","content":null,"tool_calls":[{"id":"c01","type":"function","function":{"name":"f","arguments":"{}"}}]}`
		tC00 = `{"role":"tool","tool_call_id":"c00","content":"r0"}`
		tC01 = `{"role":"tool","tool_call_id":"c01","content":"r1"}`
	)

	t.Run("并行两条合成一条（修复目标形态）", func(t *testing.T) {
		// 输入即线上复现 11148 的报文：assistant(c00) 之后紧跟 assistant(c01)。
		in := msgs(t, "["+aNil+","+aC01+","+tC00+","+tC01+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望发生合并")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00,c01)", "tool(c00)", "tool(c01)"})
		// 拼接顺序必须是声明顺序（= 结果的 wire 顺序），不得反转。
		tcs := out[0].(map[string]any)["tool_calls"].([]any)
		if id, _ := tcs[0].(map[string]any)["id"].(string); id != "c00" {
			t.Errorf("合并后首个 tool_call = %q want c00", id)
		}
	})

	t.Run("三条连续全并", func(t *testing.T) {
		aC02 := `{"role":"assistant","content":null,"tool_calls":[{"id":"c02","type":"function","function":{"name":"f","arguments":"{}"}}]}`
		in := msgs(t, "["+aNil+","+aC01+","+aC02+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望发生合并")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00,c01,c02)"})
	})

	t.Run("已是规范形态原样返回且零改动", func(t *testing.T) {
		// chat 规范形态（一条 assistant 带全部 tool_calls）：不得改动，便于上层判断 no-op。
		merged := `{"role":"assistant","content":null,"tool_calls":[{"id":"c00"},{"id":"c01"}]}`
		in := msgs(t, "["+merged+","+tC00+","+tC01+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if changed {
			t.Error("changed=true，规范形态不应被改动")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00,c01)", "tool(c00)", "tool(c01)"})
	})

	t.Run("中间隔着消息不合并（非背靠背）", func(t *testing.T) {
		// 隔了 user 消息 = 两条独立声明，不是同一批；擅自合并会改变语义。
		in := msgs(t, "["+aNil+`,{"role":"user","content":"x"},`+aC01+","+tC00+","+tC01+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if changed {
			t.Error("changed=true，非相邻不应合并")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00)", "user(-)", "assistant(c01)", "tool(c00)", "tool(c01)"})
	})

	t.Run("前一条空正文、后一条有正文：合并并取后一条正文", func(t *testing.T) {
		// hub #26 的正面形态：前一批只有 tool_calls、后一批带正文，合并后正文归位。
		// 旧实现把「后一条 content 非空」判成不合并，于是相邻两批永远合不上 ——
		// deepseek 系继续撞 11148（上游 tool_pairing_hub26_test.go 同口径）。
		in := msgs(t, "["+aNil+`,{"role":"assistant","content":"text","tool_calls":[{"id":"c01"}]}`+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if !changed {
			t.Fatal("changed=false，相邻两批应合并")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00,c01)"})
		if c, _ := out[0].(map[string]any)["content"].(string); c != "text" {
			t.Errorf("正文应取后一条：%q", c)
		}
	})

	t.Run("后一条 content 是非空 parts：形状未知不合并", func(t *testing.T) {
		// 非空结构化 parts 无法无损拼接，宁可漏修也不改形状。
		in := msgs(t, "["+aNil+`,{"role":"assistant","content":[{"type":"text","text":"x"}],"tool_calls":[{"id":"c01"}]}`+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if changed {
			t.Error("changed=true，非空 parts 不应合并")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00)", "assistant(c01)"})
	})

	t.Run("前一条无 tool_calls 不合并", func(t *testing.T) {
		in := msgs(t, `[{"role":"assistant","content":"hi"},`+aNil+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if changed {
			t.Error("changed=true，前一条无 tool_calls 不应合并")
		}
		assertSummary(t, summarize(out), []string{"assistant(-)", "assistant(c00)"})
	})

	t.Run("reasoning_content 逐条保留（换行拼接）", func(t *testing.T) {
		// deepseek 多轮要求 assistant 带回填思维链，丢弃会换一个错误，故必须搬过去。
		in := msgs(t, `[{"role":"assistant","content":null,"reasoning_content":"r1","tool_calls":[{"id":"c00"}]},{"role":"assistant","content":null,"reasoning_content":"r2","tool_calls":[{"id":"c01"}]}]`)
		out, changed := mergeAdjacentToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望合并")
		}
		rc, _ := out[0].(map[string]any)["reasoning_content"].(string)
		if rc != "r1\nr2" {
			t.Errorf("reasoning_content = %q want %q", rc, "r1\nr2")
		}
	})

	t.Run("首条即 assistant.tool_calls 不越界", func(t *testing.T) {
		out, changed := mergeAdjacentToolCalls(msgs(t, "["+aNil+"]"))
		if changed {
			t.Error("单条消息不应改动")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00)"})
	})

	t.Run("非对象元素原样保留且不阻断后续合并", func(t *testing.T) {
		in := msgs(t, `["str",`+aNil+","+aC01+"]")
		out, changed := mergeAdjacentToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望 aNil/aC01 合并")
		}
		assertSummary(t, summarize(out), []string{"<non-object>", "assistant(c00,c01)"})
	})
}

// TestPrepareBodyMergesSplitParallelToolCalls 全链路：出站管线必须把「拆开的并行调用」
// 归一到上游认可的形态。
//
// 断言的正是线上对照实验的结论：合成一条 assistant（本测试期望的输出形态）→ 200；
// 拆成两条 → deepseek 系模型 503/11148。
func TestPrepareBodyMergesSplitParallelToolCalls(t *testing.T) {
	body := `{"model":"deepseek-v4.1-flash","messages":[
		{"role":"user","content":"跑两个命令"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_00_a","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":\"pwd\"}"}}]},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_01_b","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":\"ls\"}"}}]},
		{"role":"tool","tool_call_id":"call_00_a","content":"/opt"},
		{"role":"tool","tool_call_id":"call_01_b","content":"a b c"}
	]}`
	out := PrepareBodyOptWithEfforts([]byte(body), false, nil)
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal 出站 body: %v", err)
	}
	messages, _ := obj["messages"].([]any)
	assertSummary(t, summarize(messages), []string{
		"user(-)", "assistant(call_00_a,call_01_b)", "tool(call_00_a)", "tool(call_01_b)",
	})
	// 逐条复核：不得出现「带 tool_calls 的 assistant 紧跟另一条带 tool_calls 的 assistant」。
	prevHadCalls := false
	for i, m := range messages {
		msg, _ := m.(map[string]any)
		hasCalls := false
		if tcs, ok := msg["tool_calls"].([]any); ok && len(tcs) > 0 {
			hasCalls = true
		}
		if prevHadCalls && hasCalls {
			t.Fatalf("消息[%d] 仍是两条相邻的 assistant.tool_calls（上游判 11148）: %v", i, summarize(messages))
		}
		prevHadCalls = hasCalls
	}
}

// TestRepackToolResultBlocks 结果之间的插入消息必须挪到整组之后（上游判配对断裂的另一形态）。
func TestRepackToolResultBlocks(t *testing.T) {
	t.Run("插在结果中间的消息后移", func(t *testing.T) {
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":"c00"},{"id":"c01"}]},
			{"role":"tool","tool_call_id":"c00","content":"r0"},
			{"role":"system","content":"<image_resize_notice>"},
			{"role":"tool","tool_call_id":"c01","content":"r1"}
		]`)
		out, changed := repackToolResultBlocks(in)
		if !changed {
			t.Fatal("changed=false，期望重排")
		}
		assertSummary(t, summarize(out), []string{"assistant(c00,c01)", "tool(c00)", "tool(c01)", "system(-)"})
	})

	t.Run("结果未到就先插入的非 tool 消息也要后移", func(t *testing.T) {
		// bug-1：assistant(tool_calls) → developer/system 通知 → tool(结果)。
		// 此前 `if len(results)==0 { break }` 让结果集为空时直接退出，插入物留在原位，
		// 出站载荷仍是 assistant → system → tool，上游判 11148（tool_call_sequence_broken），
		// 客户端每次重放同一条历史都失败且换号无效。
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":"c1"}]},
			{"role":"developer","content":"notice"},
			{"role":"tool","tool_call_id":"c1","content":"r1"}
		]`)
		out, changed := repackToolResultBlocks(in)
		if !changed {
			t.Fatal("changed=false，期望重排")
		}
		assertSummary(t, summarize(out), []string{"assistant(c1)", "tool(c1)", "developer(-)"})
	})

	t.Run("一条结果都没有时保持原序（零回归）", func(t *testing.T) {
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":"c1"}]},
			{"role":"system","content":"notice"}
		]`)
		out, changed := repackToolResultBlocks(in)
		if changed {
			t.Fatal("changed=true，但没有结果可重排")
		}
		assertSummary(t, summarize(out), []string{"assistant(c1)", "system(-)"})
	})

	t.Run("下一组组头不被吞掉", func(t *testing.T) {
		// 真实会话漏排的形态：第一组结果后跟着插入消息、再接第二组组头。组头必须交还外层
		// 循环当组头处理——否则它会被当成插入物挪走，它自己那批结果（t(c10) 与 t(c11)
		// 之间夹着 system）永远得不到重排，上游判配对断裂。
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":"c00"}]},
			{"role":"tool","tool_call_id":"c00","content":"r0"},
			{"role":"system","content":"notice1"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"c10"},{"id":"c11"}]},
			{"role":"tool","tool_call_id":"c10","content":"r10"},
			{"role":"system","content":"notice2"},
			{"role":"tool","tool_call_id":"c11","content":"r11"}
		]`)
		out, changed := repackToolResultBlocks(in)
		if !changed {
			t.Fatal("changed=false，第二组的插入消息应被后移")
		}
		assertSummary(t, summarize(out), []string{
			"assistant(c00)", "tool(c00)", "system(-)",
			"assistant(c10,c11)", "tool(c10)", "tool(c11)", "system(-)",
		})
	})

	t.Run("无可重排内容时零改动", func(t *testing.T) {
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":"c00"}]},
			{"role":"tool","tool_call_id":"c00","content":"r0"}
		]`)
		_, changed := repackToolResultBlocks(in)
		if changed {
			t.Error("changed=true，规范形态不应重排")
		}
	})
}

// TestCleanupOrphanToolCalls 缺一侧的配对必须两侧同口径剔除（否则残留半截配对 → 11148）。
func TestCleanupOrphanToolCalls(t *testing.T) {
	t.Run("批内部分缺结果：调用侧对称裁剪", func(t *testing.T) {
		// 历史缺陷形态：批 [c1,c2] 只回了 c1 时整批删调用、却留下 tool{c1}，
		// 出站变成「无 tool_calls 的 assistant + 孤儿 tool」→ 11148。
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":"c1"},{"id":"c2"}]},
			{"role":"tool","tool_call_id":"c1","content":"r1"}
		]`)
		out, changed := cleanupOrphanToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望裁剪")
		}
		assertSummary(t, summarize(out), []string{"assistant(c1)", "tool(c1)"})
	})

	t.Run("调用无任何结果：删 tool_calls 键", func(t *testing.T) {
		in := msgs(t, `[{"role":"assistant","content":"hi","tool_calls":[{"id":"c1"}]}]`)
		out, changed := cleanupOrphanToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望删除 tool_calls")
		}
		msg := out[0].(map[string]any)
		if _, has := msg["tool_calls"]; has {
			t.Error("孤儿调用应删除整个 tool_calls 键")
		}
		if msg["content"] != "hi" {
			t.Errorf("content 被误改: %v", msg["content"])
		}
	})

	t.Run("孤儿结果整条删除", func(t *testing.T) {
		in := msgs(t, `[{"role":"user","content":"x"},{"role":"tool","tool_call_id":"c9","content":"r"}]`)
		out, changed := cleanupOrphanToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望删除孤儿结果")
		}
		assertSummary(t, summarize(out), []string{"user(-)"})
	})

	t.Run("完整配对零改动", func(t *testing.T) {
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":"c1"},{"id":"c2"}]},
			{"role":"tool","tool_call_id":"c1","content":"r1"},
			{"role":"tool","tool_call_id":"c2","content":"r2"}
		]`)
		out, changed := cleanupOrphanToolCalls(in)
		if changed {
			t.Error("changed=true，完整配对不应改动")
		}
		assertSummary(t, summarize(out), []string{"assistant(c1,c2)", "tool(c1)", "tool(c2)"})
	})

	t.Run("无工具流量零改动", func(t *testing.T) {
		if _, changed := cleanupOrphanToolCalls(msgs(t, `[{"role":"user","content":"x"}]`)); changed {
			t.Error("changed=true，无工具流量不应改动")
		}
	})

	t.Run("空 id 双侧不识别为工具流量", func(t *testing.T) {
		// 已知边界：id 为空的配对无法按 id 判定，两侧都不计入工具流量 → 原样透传。
		// 这是刻意保留的行为（不猜哪条结果属于哪条调用），此处钉桩以免被误改。
		in := msgs(t, `[
			{"role":"assistant","content":null,"tool_calls":[{"id":""}]},
			{"role":"tool","tool_call_id":"","content":"r"}
		]`)
		if _, changed := cleanupOrphanToolCalls(in); changed {
			t.Error("changed=true，空 id 形态当前按原样透传处理")
		}
	})
}

// TestMergeAdjacentToolCallsEmptyArrayContent 空数组 content 也必须触发合并：
// 有客户端把"没有正文"发成 `content: []`（而不是 null），此前 emptyContent 只认
// nil / 空串 → 背靠背的 assistant(tool_calls) 不合并 → 上游 deepseek 系判 11148。
func TestMergeAdjacentToolCallsEmptyArrayContent(t *testing.T) {
	in := msgs(t, `[
		{"role":"assistant","content":[],"tool_calls":[{"id":"c1","type":"function","function":{"name":"A","arguments":"{}"}}]},
		{"role":"assistant","content":[],"tool_calls":[{"id":"c2","type":"function","function":{"name":"B","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"r1"},
		{"role":"tool","tool_call_id":"c2","content":"r2"}
	]`)
	out, changed := mergeAdjacentToolCalls(in)
	if !changed {
		t.Fatal("content:[] 的两条 assistant(tool_calls) 未合并（11148 残留形态）")
	}
	if len(out) != 3 {
		t.Fatalf("合并后长度 = %d, want 3", len(out))
	}
	tcs, _ := out[0].(map[string]any)["tool_calls"].([]any)
	if len(tcs) != 2 {
		t.Fatalf("首条 tool_calls = %d, want 2", len(tcs))
	}

	// 合并只以后一条（被并入方）的 content 是否为空为判据：并入不会覆盖前一条的
	// content，所以前一条是**非空数组**时同样应当合并，且内容必须原样保留。
	in2 := msgs(t, `[
		{"role":"assistant","content":[{"type":"text","text":"hi"}],"tool_calls":[{"id":"c1","type":"function","function":{"name":"A","arguments":"{}"}}]},
		{"role":"assistant","content":[],"tool_calls":[{"id":"c2","type":"function","function":{"name":"B","arguments":"{}"}}]}
	]`)
	out2, changed2 := mergeAdjacentToolCalls(in2)
	if !changed2 {
		t.Fatal("后一条 content 为空数组时应合并")
	}
	first, _ := out2[0].(map[string]any)
	if c, ok := first["content"].([]any); !ok || len(c) != 1 {
		t.Fatalf("合并后前一条 content 丢失: %#v", first["content"])
	}
	if tcs, _ := first["tool_calls"].([]any); len(tcs) != 2 {
		t.Fatalf("合并后 tool_calls = %d, want 2", len(tcs))
	}
}

// TestFoldTextIntoPrevToolCall 反向形态：前一条是带 tool_calls 但没正文的 assistant，
// 本条是纯正文 assistant（正文排在工具调用之后）——折进前一条，合成
// assistant(正文 + tool_calls)，让"工具调用紧跟自己的结果"在两种拆分顺序下都成立。
func TestFoldTextIntoPrevToolCall(t *testing.T) {
	in := msgs(t, `[
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"A","arguments":"{}"}}]},
		{"role":"assistant","content":"我来解释一下"},
		{"role":"tool","tool_call_id":"c1","content":"r1"}
	]`)
	out, changed := mergeAdjacentToolCalls(in)
	if !changed {
		t.Fatal("正文未折进前一条工具调用")
	}
	if len(out) != 2 {
		t.Fatalf("合并后长度 = %d, want 2", len(out))
	}
	first, _ := out[0].(map[string]any)
	if first["content"] != "我来解释一下" {
		t.Fatalf("content = %#v, want 正文", first["content"])
	}
	if tcs, _ := first["tool_calls"].([]any); len(tcs) != 1 {
		t.Fatalf("tool_calls = %d, want 1", len(tcs))
	}
	// 结果紧跟其后，顺序合法（上游 11148 校验的关键）
	if role, _ := out[1].(map[string]any)["role"].(string); role != "tool" {
		t.Fatalf("第二条应为 tool，实际 %q", role)
	}

	// 反向守卫：前一条没有 tool_calls 时不得折叠（那是两条独立 assistant 轮次）
	in2 := msgs(t, `[
		{"role":"assistant","content":"第一轮"},
		{"role":"assistant","content":"第二轮"}
	]`)
	if _, changed2 := mergeAdjacentToolCalls(in2); changed2 {
		t.Fatal("前一条无 tool_calls 时不该折叠")
	}

	// 反向守卫：正文是数组（可能含多模态块）时不折叠，交给 repack 原样处理
	in3 := msgs(t, `[
		{"role":"assistant","content":[],"tool_calls":[{"id":"c1","type":"function","function":{"name":"A","arguments":"{}"}}]},
		{"role":"assistant","content":[{"type":"text","text":"hi"}]}
	]`)
	if _, changed3 := mergeAdjacentToolCalls(in3); changed3 {
		t.Fatal("数组正文不该被折叠（会丢结构）")
	}
}

// TestCleanupOrphanToolCallsEmptyName 空 function.name 的钉桩用例（线上 11133）。
//
// 来源：上游流式响应在工具调用 name 分片到达前异常结束（200 空流也算），客户端把
// name:"" 的条目写进会话历史。下一轮原样转发，WorkBuddy 上游直接判
//
// 400 {"code":11133,"extError":{"code":"model_param_invalid",
//
//	"message":"the request parameters were rejected by the model provider"}}
//
// 且**带不带配对结果都会拒**——带结果的脏条目会命中 keepCalls 原样出站（修复前
// 的形态）。现在按 id 对称裁剪：调用与其结果成对剔除，assistant 消息本身保留，
// 配对对称不变式照常成立。
//
// 边界与既有「空 id 双侧不识别」用例同理：function 或 name 字段缺失的占位条目
// 不判脏（toolCallNameEmpty 只认「function 存在且 name 为空白串」），避免扩大打击面。
func TestCleanupOrphanToolCallsEmptyName(t *testing.T) {
	t.Run("空name带结果：调用与结果成对剔除，assistant保留", func(t *testing.T) {
		in := msgs(t, `[
{"role":"user","content":"q"},
{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"","arguments":"{}"}}]},
{"role":"tool","tool_call_id":"c1","content":"r1"},
{"role":"user","content":"next"}
]`)
		out, changed := cleanupOrphanToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望剔除空 name 调用")
		}
		assertSummary(t, summarize(out), []string{"user(-)", "assistant(-)", "user(-)"})
	})

	t.Run("空name且无结果：仍走孤儿路径删除", func(t *testing.T) {
		// 回归钉桩：若改成「空 name 不登记 callIDs」，hasTraffic 会被判 false 早退，
		// 该脏条目反而漏出站。必须仍删除。
		in := msgs(t, `[
{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"","arguments":"{}"}}]},
{"role":"user","content":"go"}
]`)
		out, changed := cleanupOrphanToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望删除空 name 孤儿调用")
		}
		msg := out[0].(map[string]any)
		if _, has := msg["tool_calls"]; has {
			t.Error("空 name 孤儿调用的 tool_calls 键应被删除")
		}
	})

	t.Run("纯空白name判脏", func(t *testing.T) {
		in := msgs(t, `[
{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"   ","arguments":"{}"}}]},
{"role":"tool","tool_call_id":"c1","content":"r1"}
]`)
		out, changed := cleanupOrphanToolCalls(in)
		if !changed {
			t.Fatal("changed=false，纯空白 name 应与空串同判")
		}
		assertSummary(t, summarize(out), []string{"assistant(-)"})
	})

	t.Run("批内混合：只剔脏项，健康项不动", func(t *testing.T) {
		in := msgs(t, `[
{"role":"assistant","content":null,"tool_calls":[
{"id":"c1","type":"function","function":{"name":"","arguments":"{}"}},
{"id":"c2","type":"function","function":{"name":"read","arguments":"{}"}}
]},
{"role":"tool","tool_call_id":"c1","content":"r1"},
{"role":"tool","tool_call_id":"c2","content":"r2"}
]`)
		out, changed := cleanupOrphanToolCalls(in)
		if !changed {
			t.Fatal("changed=false，期望对称裁剪脏项")
		}
		assertSummary(t, summarize(out), []string{"assistant(c2)", "tool(c2)"})
	})

	t.Run("function或name缺失不判脏（不扩大打击面）", func(t *testing.T) {
		// 与既有 TestCleanupOrphanToolCalls 各子用例口径一致：无 function 字段的
		// 占位条目仍按原配对规则处理，空 name 判定不误伤。
		in := msgs(t, `[
{"role":"assistant","content":null,"tool_calls":[{"id":"c1"},{"id":"c2"}]},
{"role":"tool","tool_call_id":"c1","content":"r1"},
{"role":"tool","tool_call_id":"c2","content":"r2"}
]`)
		out, changed := cleanupOrphanToolCalls(in)
		if changed {
			t.Error("changed=true，缺 function 字段不应判脏")
		}
		assertSummary(t, summarize(out), []string{"assistant(c1,c2)", "tool(c1)", "tool(c2)"})
	})
}

// summarizeWithOutput 同 summarize，但 tool 条目额外带上结果正文（"tool(id:正文)"）。
// id 跨轮复用时，只有正文能证明「第一轮的结果仍然留在第一轮」。
func summarizeWithOutput(messages []any) []string {
	out := summarize(messages)
	for i, raw := range messages {
		msg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := msg["role"].(string); role != "tool" {
			continue
		}
		content, _ := msg["content"].(string)
		out[i] += ":" + content
	}
	return out
}

// TestReorderEarlyToolResults 「结果早于调用」的倒置必须在出站前重排回「调用在前、
// 结果在后」，否则上游判 11148（tool_call_sequence_broken）顶死整条会话。
//
// 形态来源：Codex 经 cc-switch 类本地代理转发 /v1/responses 时，input 里
// function_call_output 排在对应 function_call 之前；responses 适配器按原始顺序拼接，
// 出站就是 tool(c0) 在前、assistant(tool_calls c0) 在后。既有两步都盖不住这种倒置：
// repackToolResultBlocks 只从 role==assistant 开头处理（前面那条 tool 当普通消息直通），
// cleanupOrphanToolCalls 又因两侧 id 都在而判「配对完整」放行。
//
// 后三条钉的是 id 跨轮复用：上游没给 id 时网关自己按轮内下标补 call_0 / toolu_0
// （responses.go 的 acc.id = "call_" + idx），同一会话里每轮都可能有一个 call_0。
// 「同 id 跟最后一次声明走」的口径会把顺序本来正确的第一轮结果搬到最后一轮之后，
// 第一轮的调用落空——比不修更糟。正确口径是「归后面最近的一次声明」。
func TestReorderEarlyToolResults(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		want   []string
		change bool
	}{
		{
			name:   "单个早到结果",
			in:     `[{"role":"user","content":"run"},{"role":"tool","tool_call_id":"c0","content":"ok"},{"role":"assistant","content":"","tool_calls":[{"id":"c0"}]},{"role":"user","content":"next"}]`,
			want:   []string{"user(-)", "assistant(c0)", "tool(c0):ok", "user(-)"},
			change: true,
		},
		{
			name:   "顺序本就正确（零改动）",
			in:     `[{"role":"user","content":"run"},{"role":"assistant","content":"","tool_calls":[{"id":"c0"}]},{"role":"tool","tool_call_id":"c0","content":"ok"}]`,
			want:   []string{"user(-)", "assistant(c0)", "tool(c0):ok"},
			change: false,
		},
		{
			name:   "同批两条早到，保持原相对顺序",
			in:     `[{"role":"tool","tool_call_id":"c0","content":"a"},{"role":"tool","tool_call_id":"c1","content":"b"},{"role":"assistant","content":"","tool_calls":[{"id":"c0"},{"id":"c1"}]}]`,
			want:   []string{"assistant(c0,c1)", "tool(c0):a", "tool(c1):b"},
			change: true,
		},
		{
			name:   "正常结果先出、早到结果补在同批之后",
			in:     `[{"role":"user","content":"run"},{"role":"tool","tool_call_id":"c1","content":"early"},{"role":"assistant","content":"","tool_calls":[{"id":"c0"},{"id":"c1"}]},{"role":"tool","tool_call_id":"c0","content":"late"},{"role":"user","content":"next"}]`,
			want:   []string{"user(-)", "assistant(c0,c1)", "tool(c0):late", "tool(c1):early", "user(-)"},
			change: true,
		},
		{
			name:   "孤儿结果不动（交给 cleanup 删）",
			in:     `[{"role":"user","content":"run"},{"role":"tool","tool_call_id":"zz","content":"orphan"}]`,
			want:   []string{"user(-)", "tool(zz):orphan"},
			change: false,
		},
		{
			name:   "声称者是最后一条消息：循环结束时仍要补上",
			in:     `[{"role":"user","content":"run"},{"role":"tool","tool_call_id":"c0","content":"ok"},{"role":"assistant","content":"","tool_calls":[{"id":"c0"}]}]`,
			want:   []string{"user(-)", "assistant(c0)", "tool(c0):ok"},
			change: true,
		},
		{
			name: "跨轮复用同一 id、顺序本就正确（零改动）",
			in: `[{"role":"user","content":"a"},{"role":"assistant","content":"","tool_calls":[{"id":"call_0"}]},{"role":"tool","tool_call_id":"call_0","content":"r1"},
				{"role":"user","content":"b"},{"role":"assistant","content":"","tool_calls":[{"id":"call_0"}]},{"role":"tool","tool_call_id":"call_0","content":"r2"},
				{"role":"user","content":"c"}]`,
			want:   []string{"user(-)", "assistant(call_0)", "tool(call_0):r1", "user(-)", "assistant(call_0)", "tool(call_0):r2", "user(-)"},
			change: false,
		},
		{
			name: "跨轮复用同一 id、第二轮结果早到：只挪第二轮",
			in: `[{"role":"user","content":"a"},{"role":"assistant","content":"","tool_calls":[{"id":"call_0"}]},{"role":"tool","tool_call_id":"call_0","content":"r1"},
				{"role":"user","content":"b"},{"role":"tool","tool_call_id":"call_0","content":"r2"},{"role":"assistant","content":"","tool_calls":[{"id":"call_0"}]},
				{"role":"user","content":"c"}]`,
			want:   []string{"user(-)", "assistant(call_0)", "tool(call_0):r1", "user(-)", "assistant(call_0)", "tool(call_0):r2", "user(-)"},
			change: true,
		},
		{
			name: "两轮都早到：各归各的最近声明",
			in: `[{"role":"tool","tool_call_id":"call_0","content":"r1"},{"role":"assistant","content":"","tool_calls":[{"id":"call_0"}]},{"role":"user","content":"b"},
				{"role":"tool","tool_call_id":"call_0","content":"r2"},{"role":"assistant","content":"","tool_calls":[{"id":"call_0"}]}]`,
			want:   []string{"assistant(call_0)", "tool(call_0):r1", "user(-)", "assistant(call_0)", "tool(call_0):r2"},
			change: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, changed := reorderEarlyToolResults(msgs(t, tc.in))
			if changed != tc.change {
				t.Fatalf("changed=%v want=%v（原序: %v）", changed, tc.change, summarizeWithOutput(out))
			}
			assertSummary(t, summarizeWithOutput(out), tc.want)
		})
	}
}

// TestPrepareBodyReordersEarlyToolResults 全链路：早到结果走完整出站管线后必须落在
// 它自己的 assistant 之后，且两侧 id 都在、不能被 cleanupOrphanToolCalls 误删。
func TestPrepareBodyReordersEarlyToolResults(t *testing.T) {
	body := `{"model":"deepseek-v4.1-flash","messages":[
		{"role":"user","content":"run"},
		{"role":"tool","tool_call_id":"c0","content":"ok"},
		{"role":"assistant","content":"","tool_calls":[{"id":"c0","type":"function","function":{"name":"shell","arguments":"{}"}}]},
		{"role":"user","content":"next"}
	]}`
	out := PrepareBodyOpt([]byte(body), false)
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal 出站 body: %v\n%s", err, out)
	}
	messages, _ := obj["messages"].([]any)
	got := summarizeWithOutput(messages)
	if !containsSubseq(got, []string{"assistant(c0)", "tool(c0):ok"}) {
		t.Fatalf("早到结果没有落到 assistant 之后，实际顺序: %v", got)
	}
	if len(got) < 4 {
		t.Fatalf("结果被误删（cleanup 不应删掉两侧 id 都在的配对）: %v", got)
	}
}

// TestPrepareBodyReorderEarlyThenMerge 管线顺序钉桩：reorderEarly 排最前，但它只搬
// role:tool 条目、不动 assistant 顺序，所以「早到结果 + 背靠背 assistant」这种混合形态
// 的出站仍必须是合法 wire——每条 assistant 的结果都紧跟在它后面，不出现两条相邻的
// assistant.tool_calls（那是 mergeAdjacentToolCalls 要挡的 11148 形态）。
func TestPrepareBodyReorderEarlyThenMerge(t *testing.T) {
	body := `{"model":"deepseek-v4.1-flash","messages":[
		{"role":"tool","tool_call_id":"c0","content":"r0"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c0"}]},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1"}]},
		{"role":"tool","tool_call_id":"c1","content":"r1"},
		{"role":"user","content":"next"}
	]}`
	out := PrepareBodyOpt([]byte(body), false)
	var obj map[string]any
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("unmarshal 出站 body: %v\n%s", err, out)
	}
	messages, _ := obj["messages"].([]any)
	got := summarizeWithOutput(messages)
	// 结果必须都跟在各自 assistant 之后：首个 tool 不能出现在任何 assistant 之前。
	firstAssistant := -1
	for i, s := range got {
		if strings.HasPrefix(s, "assistant(") && firstAssistant < 0 {
			firstAssistant = i
		}
		if strings.HasPrefix(s, "tool(") && firstAssistant < 0 {
			t.Fatalf("工具结果仍排在所有调用之前（上游判 11148）: %v", got)
		}
	}
	// 不得留下相邻的两条 assistant.tool_calls。
	for i := 1; i < len(got); i++ {
		if strings.HasPrefix(got[i-1], "assistant(") && strings.HasPrefix(got[i], "assistant(") {
			t.Fatalf("出站仍是两条相邻的 assistant.tool_calls（上游判 11148）: %v", got)
		}
	}
	// 关键断言（钉住 merge 必须排在 reorderEarly **之前**）：背靠背的两条 assistant 必须被
	// 合成一条。若 reorderEarly 先跑，它会把早到的 tool 插到两条 assistant 之间，merge 便判
	// 「不相邻」跳过 —— 出站就成了 assistant|tool|assistant|tool。那个形态在 OpenAI 规范里
	// 合法，但 deepseek 系模型实测回 503/11148（见 mergeAdjacentToolCalls 的对照实验），
	// 正是 merge 存在的理由。所以这里数的不是「有没有相邻」，而是「有没有真的合并」。
	if n := strings.Count(strings.Join(got, " "), "assistant("); n != 1 {
		t.Fatalf("背靠背的两条 assistant 没被合并（出站 %d 条 assistant）: %v\n"+
			"说明 mergeAdjacentToolCalls 排在了 reorderEarlyToolResults 之后", n, got)
	}
}

// containsSubseq 判断 needle 是否作为**连续**子序列出现在 hay 中。
func containsSubseq(hay, needle []string) bool {
	for i := 0; i+len(needle) <= len(hay); i++ {
		ok := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}
