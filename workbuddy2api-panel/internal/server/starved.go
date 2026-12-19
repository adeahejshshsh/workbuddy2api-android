// starved.go 「思考吃光预算」的救援重发（misakano7545 `b0320cf1`）。
//
// 现象（真机实测，cn:deepseek-v4.1-flash，2026-10-22）：上游把 reasoning 与正文字节
// 算在**同一个** max_tokens 预算里，思考没有独立上限字段。客户端给一个偏小的预算时，
// 思考可以独吞整份额度 —— 结束于 finish_reason=length、正文零字节、没有 tool_calls，
// 客户端看到的就是「空回复」：
//
//	max_tokens=60/100/150/200/300 → thinking 吃满，正文 0 字节
//	max_tokens=400                → 思考 166~272，正文开始出现（时好时坏）
//	thinking:{type:disabled} + 同预算 → 正文正常、finish=stop
//
// 救援动作是「**同预算、关思考**重发一次」：不放大客户端要的额度（超发是对客户端的
// 语义违约，本身也是个可判别形态），只把预算从思考手里拿回来。只在「这一轮什么都
// 没产出」时触发 —— 正常回复、有正文的正常截断都不碰。
//
// 官方客户端为什么不会撞上：它的出站 max_tokens 来自模型配置的 maxOutputTokens
// （未配置则整条省略、走上游默认 32000），从不发一个比思考还小的额度。
package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// minStarvedBudget 低于此额度不救援：官方客户端用 max_tokens=1 做 key 探活，
// 那种请求按原样失败即可，不值得为它多发一次上游请求。
const minStarvedBudget = 16

// starvedRetryBody 把请求体改写成救援形态：thinking 关掉、删掉思考档位，其余
// （max_tokens / tools / messages）原样保留。
//
// 返回 false 的情形都是「不猜」：没有 thinking 开关的模型、已经关着思考的、
// 额度小到不值得重发的、body 不可解析。
func starvedRetryBody(body []byte) ([]byte, bool) {
	return starvedRetryBodyWithFloor(body, 0)
}

// starvedRetryBodyWithFloor 同 starvedRetryBody，另外把输出预算抬到 floor。
//
// 救援段会关掉思考（预算全留给正文），但它是从**客户端原始 body** 重建的，拿不到
// 首段被抬过的 max_tokens；如果客户端原本只给了 1024，救援段正文就只有 1024 空间
// ——线上实测就是「首段 8192 全被思考吃掉 → 救援段只写 1024 个 token 就断」。
// floor 由调用方按本轮生效档位给（见 upstream.MinOutputBudget）。
func starvedRetryBodyWithFloor(body []byte, floor int64) ([]byte, bool) {
	// UseNumber 保住数字原文（报告 #2）：救援重发不该顺手改写整份 body 的数字 ——
	// 默认解码把整数落成 float64，超过 2^53 的 seed/微秒时间戳会变成近似值。
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var obj map[string]any
	if dec.Decode(&obj) != nil {
		return nil, false
	}
	if bt := outputBudget(obj); bt > 0 && bt < minStarvedBudget {
		return nil, false
	}
	th, ok := obj["thinking"].(map[string]any)
	if !ok {
		// 客户端通常不自己带 thinking（档位/开关由上游管线注入），这里按**模型能力**
		// 判断能不能关：拿不到开关的模型不猜别的手段。
		model, _ := obj["model"].(string)
		if !upstream.ThinkingSwitchSupported(model) {
			return nil, false
		}
		th = map[string]any{}
	}
	if t, _ := th["type"].(string); strings.EqualFold(strings.TrimSpace(t), "disabled") {
		return nil, false
	}
	th["type"] = "disabled"
	obj["thinking"] = th
	// 关思考就别再带档位：上游对 disabled + effort 的组合语义未取证，
	// 而思考管线的 disabled 分支本来就要求两者不共存（见 upstream/thinking.go）。
	delete(obj, "reasoning_effort")
	delete(obj, "reasoningEffort")
	// 预算下限：救援段关思考、额度全给正文，但不能还是客户端那个小额度
	// （见 starvedRetryBodyWithFloor 的说明）。放在删档位之后：EnsureMinBudget 只看额度。
	upstream.EnsureMinBudget(obj, floor)
	// 不转义 HTML：默认 Marshal 会把 < > & 变成 \u003c 等，等于改写客户端原文。
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return nil, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true
}

// aggregateStarved 聚合体是否属于「预算被思考吃光、什么也没产出」。
// 三个条件同时成立才算：finish_reason=length、正文为空、没有 tool_calls。
// 有正文的截断是客户端额度语义的正常结果，不在此列。
func aggregateStarved(resp map[string]any) bool {
	chs, _ := resp["choices"].([]any)
	if len(chs) == 0 {
		return false
	}
	c, _ := chs[0].(map[string]any)
	if c == nil {
		return false
	}
	if fr, _ := c["finish_reason"].(string); fr != "length" {
		return false
	}
	m, _ := c["message"].(map[string]any)
	if m == nil {
		return false
	}
	if s, _ := m["content"].(string); strings.TrimSpace(s) != "" {
		return false
	}
	if tcs, _ := m["tool_calls"].([]any); len(tcs) > 0 {
		return false
	}
	return true
}

// outputBudget 读请求体里的输出限额（三个别名），未携带 → 0。
func outputBudget(obj map[string]any) int {
	for _, k := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		switch v := obj[k].(type) {
		case json.Number:
			// UseNumber 之后数值是 json.Number（不是 float64）—— 漏这一支会让
			// 「客户端给了限额」被判成没给，救援直接不触发。
			if n, err := v.Int64(); err == nil {
				return int(n)
			}
			if f, err := v.Float64(); err == nil {
				return int(f)
			}
			return 0
		case float64:
			return int(v)
		case int:
			return v
		case int64:
			return int(v)
		}
	}
	return 0
}

// bodySetsOutputLimit 客户端是否显式给了输出限额（救援只在这种请求上做：
// 没给限额时空回复另有「额度未知」的成因，不该我们替它决定）。
func bodySetsOutputLimit(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var obj map[string]any
	if dec.Decode(&obj) != nil {
		return false
	}
	return outputBudget(obj) > 0
}

// tryStarvedRetry 空截断救援：客户端显式给了输出限额（limitSet 因此本来就挡住续写），
// 而这一段的预算全被思考吃掉——正文零字节、无工具分片、finish_reason=length。
// 同预算重发一次、把 thinking 关掉，让正文落进客户端要的额度里。
//
// 与续写的分工：没有 limitSet 时这一形态由 canContinue 的续写分支接走（追加 assistant
// 前缀要它继续写）；这里只处理「客户端限额不许续」的那一半。每请求一次，失败就按原路
// 降级——不救援时客户端行为与接线前完全一致（finish_reason=length 的空回复）。
// emptiedByThinking 本轮是否「思考完就直接收尾、正文一个字没有」。
//
// 形态（线上实测，codex/droid 类客户端声明了工具、prompt 十万级）：
// finish_reason=stop + 正文 0B + 零 tool_calls + usage 里有思考 token。
// 上游认为这轮已经说完，客户端看到的是空回复；网关若照原样收尾，上层
// （responses 适配器）就把它判成 empty_reasoning_only 并回 502 —— 而它本来能救：
// 关掉思考重发一次，同一份额度全给正文，通常就有内容。
//
// 只认「有思考、正文 0、没工具分片」：三者缺一就可能是合法形态（真·空回复、
// 工具轮），不猜。
func (r *continueReader) emptiedByThinking() bool {
	return r.finish == "stop" && r.text.Len() == 0 && r.reason.Len() > 0 && !r.toolSeen &&
		!bodyDeclaresUserDeliveryTool(r.body)
}

func (r *continueReader) tryStarvedRetry() bool {
	switch {
	case r.starvedTried, r.errSeen, r.toolSeen:
		return false
	case r.finish != "length" && !r.emptiedByThinking():
		// length = 额度用尽；emptiedByThinking = 上游思考完直接 stop（正文 0B）。
		// 两者都是「这一轮什么都没产出」，救援动作相同。
		return false
	case r.text.Len() > 0:
		// 有正文的截断是额度语义的正常结果，不救。
		return false
	case r.atSegmentCap():
		return false
	}
	body, ok := starvedRetryBodyWithFloor(r.body, r.budgetFloor)
	if !ok {
		return false
	}
	r.starvedTried = true
	noteRescue("starved")
	// 成因要在重置 r.finish 之前抓：下面马上把它清空给新段用。
	cause := "预算被思考吃光"
	if r.finish != "length" {
		cause = "思考完直接收尾"
	}
	// 异步换段：等待期内客户端只会收到 keepalive（见 openSegmentAsync）。
	return r.openSegmentAsync(switchStarved, body, func(rc io.ReadCloser) {
		r.seg++
		r.cur, r.br = rc, bufio.NewReaderSize(rc, 64*1024)
		r.finish, r.tail = "", nil
		// 上一段外泄给客户端的思考（正文尚未开始，见 frame() 的接缝策略）已经发出去、
		// 收不回来；救援段关思考，把本地累积清掉，免得续写前缀里混进两轮思考。
		r.reason.Reset()
		log.Printf("[starved] acct=%s model=%s seg=%d %s（正文 0B）→ 同额度关思考重发",
			r.label(), bareModelOf(r.body), r.seg, cause)
	}, func(status int, err error) {
		log.Printf("WARN: [starved] acct=%s seg=%d 关思考重发失败（status=%d err=%v）→ 接着判下一条（续写或按截断收尾）",
			r.label(), r.seg+1, status, err)
	})
}
