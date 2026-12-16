// sse.go 处理上游 SSE 流：聚合成单个 OpenAI 响应，或透传给客户端。
package upstream

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

// errEmptyStream 上游返回 200 但没有有效 SSE 数据帧（空流/只有注释/[DONE]）。
// 用哨兵错误替代裸 fmt.Errorf：StreamHint 的调用方（handler 流式路径）需要区分
// 「上游空流」与「客户端断连写失败」——空流是上游缺陷，应记 502 观测；写失败是
// 客户端已走，日志口径不同。Aggregate 与 StreamHint 共用同一哨兵（errors.Is 判定）。
var errEmptyStream = errors.New("upstream stream contained no valid data events")

// IsEmptyStreamError 报告错误是否为「上游空流」（无有效 SSE 帧）——供 handler
// 在流式路径把空流记为失败观测（HTTP 头已发出只能 200，但日志/状态应收敛到
// upstream_parse 同语义），与客户端断连类错误区分。
func IsEmptyStreamError(err error) bool { return errors.Is(err, errEmptyStream) }

// ErrStreamCut 上游在没有任何终态（无 finish_reason、无 data: [DONE]）时断流，
// 且调用方要求把「断流」交给上层换号（伪流式路径）。普通透传路径不会看到它：
// continueReader 会把断流降级成 finish_reason=length。
var ErrStreamCut = errors.New("upstream stream cut without terminal")

// ErrorFrame 上游以 error 帧报错（HTTP 200 已开流，但流里是一帧 {"error":...}）。
// 非流式 Aggregate 遇到它不再合成空成功响应，而是把它交回调用方——调用方用
// FrameKind(Payload) 分类后走与 HTTP 错误完全相同的账号处置与末端文案。
type ErrorFrame struct {
	// Payload error 帧的 data 原文（JSON），保留完整以便分类与透传。
	Payload string
}

func (e *ErrorFrame) Error() string {
	p := e.Payload
	if r := []rune(p); len(r) > 200 {
		p = string(r[:200]) + "…"
	}
	return "upstream error frame: " + p
}

// IsErrorFrame 报告错误是否为上游 error 帧（供调用方区分「流里报错」与「流解析失败」）。
func IsErrorFrame(err error) bool {
	var ef *ErrorFrame
	return errors.As(err, &ef)
}

// errClientWrite 标记「写客户端失败」：SSE 透传时 w.Write 出错只可能是客户端
// 断连（上游帧本身是好的）。handler 必须把它与「读上游失败」分开——前者账号健康、
// 记 Interrupted；后者是上游故障，账号要被喂失败计数。
var errClientWrite = errors.New("client write failed")

// errUpstreamRead 标记「读上游失败」：流读到一半 RST/连接被掐（unexpected EOF、
// connection reset）。客户端已收到 200 和若干帧，只能补一帧 error + [DONE] 收尾，
// 但错误必须能追溯到上游，不能让调用方当成「客户端走了」。
var errUpstreamRead = errors.New("upstream stream read failed")

// ErrStreamBrokeBeforeFlush 上游在吐第一帧之前就断了，且我们**一个字节都没写给客户端**。
//
// 与「流到一半断」有本质区别：HTTP 响应头由首次写触发，此形态下 WriteHeader 还没发生，
// 调用方仍能换号重试，或直接回一个正常的 502 JSON —— 不该伪造成 200 + error 帧。
// 伪 200 的代价是实打实的：客户端拿到「200 但带 error 帧」，只能把整个回合判失败，
// 而此刻换一个账号重发本可以完全透明。
//
// 它包装了 errUpstreamRead，所以 IsUpstreamReadError 仍然成立（旧分支口径不变）。
var ErrStreamBrokeBeforeFlush = fmt.Errorf("%w: broke before any frame was sent", errUpstreamRead)

// IsClientWriteError 报告错误是否为写客户端失败（客户端断连）。
func IsClientWriteError(err error) bool { return errors.Is(err, errClientWrite) }

// IsUpstreamReadError 报告错误是否为读上游失败（上游中途断流）。
func IsUpstreamReadError(err error) bool { return errors.Is(err, errUpstreamRead) }

// IsStreamBrokeBeforeFlush 报告错误是否为「一帧未发就断流」——调用方此时可以换号重试。
func IsStreamBrokeBeforeFlush(err error) bool { return errors.Is(err, ErrStreamBrokeBeforeFlush) }

// TruncationFinishReason 上游断流（既没 [DONE] 也没 finish_reason）时补的终态取值。
//
// 三边适配器都已有映射：chat 直接透出 length、/v1/responses → incomplete(max_output_tokens)、
// /v1/messages → stop_reason=max_tokens。取 "length" 而不是 "stop" 是为了让客户端知道
// 「这是被截断的」，从而自己决定续写/重试，而不是把半句话当完整答案。
const TruncationFinishReason = "length"

// errSilentEmptyTurn 上游以 finish_reason=stop 收尾，但整条流既没有正文也没有工具
// 调用；配合 WithHoldUntilContent 时客户端一个字节都没收到，调用方可以重发。
//
// 典型成因（issue #44）：客户端声明了几十个 tools，模型却只回一句 stop —— agent
// 回合就此静默结束，用户只能手动再催一句。重发时把 tool_choice 改成 required
// 通常能把它掰回「调工具」。
var errSilentEmptyTurn = errors.New("upstream stream ended with no content and no tool calls")

// IsSilentEmptyTurn 报告错误是否为「静默空回合」（零正文 + 零工具调用）。
func IsSilentEmptyTurn(err error) bool { return errors.Is(err, errSilentEmptyTurn) }

// frameHasContent 该帧是否「该立刻写出去」：正文 / 工具调用 / 旧式 function_call /
// 思维链（reasoning_content）。
//
// 为什么思维链也算：扣帧是为了救静默回合，而思考型模型会先吐几十 KB 的
// reasoning_content。把它扣住会让客户端的「思考中」显示先卡住再一次性倾倒 ——
// 这是每一条正常请求都会吃到的体验回退，代价远大于「纯思考后 stop」这一种罕见
// 形态救不回来。所以思维链一律直写，扣帧只覆盖 role / finish_reason 这类空壳帧。
//
// 换句话说：只有 role、只有 finish_reason 的帧才扣；一帧里但凡有实质载荷就放行。
// StreamErrorFrame 识别「HTTP 200 内嵌 {code,msg,displayMsg}」的流内失败帧。
//
// 上游在账号被判风控（11140「账号存在异常行为」）或渠道排队满（6021）时，会先回
// 200、再在 SSE 流里塞一帧顶层 `{"code":<非0>,"msg":"…"}`（无 choices、无 error）。
// 这类帧如果当普通 chunk 走白名单重建，code/msg 会被剥掉 —— 客户端只看到「干净地
// 停止、没有任何失败」，网关这边也不分类：不冷却、不禁用、不打日志。一个真被封的
// 账号就这么静默地继续参与选号。
//
// 判据刻意窄：必须**没有** choices、**没有** error（那是标准 error 帧，走既有
// error-passthrough）、且 code>0。任何一项不满足就交回原路径，行为与之前逐字一致。
func StreamErrorFrame(obj map[string]any) (code int, msg string, ok bool) {
	if _, has := obj["choices"]; has {
		return 0, "", false
	}
	if _, has := obj["error"]; has {
		return 0, "", false
	}
	c, _ := obj["code"].(float64)
	if c <= 0 {
		return 0, "", false
	}
	m, _ := obj["msg"].(string)
	if m == "" {
		m, _ = obj["displayMsg"].(string)
	}
	return int(c), m, true
}

// streamErrorPayload 把内嵌失败帧改写成标准 error 帧（保留 requestId，供客户端与
// 运维向上游反馈）。marshal 失败时退回原文——宁可形状不标准，也不要吞掉失败。
func streamErrorPayload(code int, msg, payload string) string {
	e := map[string]any{"message": msg, "code": code}
	var obj map[string]any
	if json.Unmarshal([]byte(payload), &obj) == nil {
		if rid, ok := obj["requestId"].(string); ok && rid != "" {
			e["requestId"] = rid
		}
	}
	raw, err := json.Marshal(map[string]any{"error": e})
	if err != nil {
		return payload
	}
	return string(raw)
}

func frameHasContent(obj map[string]any) bool {
	chs, ok := obj["choices"].([]any)
	if !ok {
		return false
	}
	for _, ci := range chs {
		c, ok := ci.(map[string]any)
		if !ok {
			continue
		}
		d, ok := c["delta"].(map[string]any)
		if !ok {
			continue
		}
		if v, ok := d["content"].(string); ok && v != "" {
			return true
		}
		// 思维链也算实质载荷（见函数头注释）：扣住会让思考显示卡顿。
		if v, ok := d["reasoning_content"].(string); ok && v != "" {
			return true
		}
		if tcs, ok := d["tool_calls"].([]any); ok && len(tcs) > 0 {
			return true
		}
		if fc, ok := d["function_call"].(map[string]any); ok && fc != nil {
			n, _ := fc["name"].(string)
			a, _ := fc["arguments"].(string)
			if n != "" || a != "" {
				return true
			}
		}
	}
	return false
}

// clientWriteErr 包装写客户端的错误（保留原错误文本，供日志）。
func clientWriteErr(err error) error { return fmt.Errorf("%w: %v", errClientWrite, err) }

// Aggregate 读取完整 SSE 流，聚合 delta.content 为单个 OpenAI chat.completion 响应。
// 分片/半行由 bufio.Reader.ReadString 处理；遇到 "data: [DONE]" 结束。
// tool_calls 以流式 delta 到达（按 index 合并：首片带 id/type/name，后续只带 arguments 片段）。
func Aggregate(r io.Reader) (map[string]any, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var (
		id, model     string
		created       float64
		content       strings.Builder
		reasoning     strings.Builder
		role          = "assistant"
		finishReason  = "stop"
		usage         map[string]any
		gotAnyContent bool
		validEvents   int
		sawDone       bool // 上游显式发过 data: [DONE]（正常收尾）
		sawFinish     bool // 上游显式给过非空 finish_reason（它认为这一轮结束了）
		toolCalls     = map[int]map[string]any{}
		toolOrder     []int
		// toolSeq 缺 index 的 tool_call 的分配序号源：跨帧延续「最近分配」槽位，
		// 同帧内递增（见 mergeToolCallsChunk 注释）。
		toolSeq int
		// idIndex id → 已分配的 index：跨帧持续（延续碎片的 id 常出现在后续帧），
		// 供缺 index 时按 id 归位既有调用（见 mergeToolCallsChunk 注释）。
		idIndex = map[string]int{}
		// frameErr 本流遇到的业务错误帧（标准 error 帧或顶层 code/msg 帧）。
		// 只在聚合体**没有任何可交付产出**时生效：有正文/推理/工具调用的流里，
		// 迟到错误帧不能把已经生成的内容判死（客户端已经为这段内容付过钱）。
		frameErr error
	)
	// appendContent 是「已取到正文」（gotAnyContent latch）的唯一写入点：delta 与
	// message 两路 content 都必须经此并入，规约只有一份（issue #142）——
	//   S1 空串不算「已取到正文」、不占 latch 名额：OpenAI 风格 role-only 首帧
	//      （delta.content=""）和整条空 message 帧是常态帧，若空串置位 latch，
	//      后续真正文会被 message 回退分支的 !gotAnyContent 守卫静默拒绝；
	//   S2 空串本身也无可追加字节，跳过 WriteString 与追加语义自洽。
	appendContent := func(txt string) {
		if txt == "" {
			return
		}
		content.WriteString(txt)
		gotAnyContent = true
	}
	// mergeToolCallsChunk 把一段 tool_calls 数组按 index 合并进累计表。
	// delta（流式分片，按 index 累积）与 message（非 delta 整条）共用同一合并逻辑，
	// 保证「上游给的身份/函数名不丢、arguments 拼接语义一致」。
	//
	// index 缺失兼容：OpenAI 规范要求 delta 帧的 tool_call 带 index（标记分片归属），
	// 但部分上游省略它。此前缺 index 一律归 0——多调用场景下不同 call 被合并进同一
	// index 槽，arguments 串联、name 互相覆盖（数据污染）。修法按「id 优先、lastIdx 兜底」：
	//   - 带 index → 按 index 累积（合规形态，零改动）；
	//   - 缺 index 带 id 且 id 已见过 → 延续该 id 所在 index；
	//   - 缺 index 带 id 且 id 是新的 → 开新序号（多调用不合并）；
	//   - 缺 index 无 id → 追加到最近收到碎片的 index（单个调用的延续分片无 id
	//     是标准形态），无既往则开新号。
	// 带 index 的碎片照常按 index 累积，不受影响。
	// nextToolIndex 分配下一个不冲突的缺 index 序号：从 toolSeq 起递增跳过既有
	// index（合规流的 index 是 0..N-1，缺 index 的补位不能覆盖它们）。
	nextToolIndex := func() int {
		for {
			idx := toolSeq
			toolSeq++
			if _, used := toolCalls[idx]; !used {
				return idx
			}
		}
	}
	mergeToolCallsChunk := func(tcs []any) {
		for _, tc := range tcs {
			call, ok := tc.(map[string]any)
			if !ok {
				continue
			}
			idx := -1
			if v, ok := call["index"].(float64); ok {
				idx = int(v)
			} else if cid, _ := call["id"].(string); cid != "" {
				if mid, seen := idIndex[cid]; seen {
					idx = mid // 该 id 已归位过：延续既有调用（跨帧有效）
				} else {
					idx = nextToolIndex()
				}
			} else if len(toolOrder) > 0 {
				idx = toolOrder[len(toolOrder)-1] // 无 id 碎片：延续最近调用
			} else {
				idx = nextToolIndex()
			}
			merged, seen := toolCalls[idx]
			if !seen {
				merged = map[string]any{"index": idx}
				toolCalls[idx] = merged
				toolOrder = append(toolOrder, idx)
			}
			if cid, _ := call["id"].(string); cid != "" {
				idIndex[cid] = idx
			}
			if cid, _ := merged["id"].(string); cid != "" {
				idIndex[cid] = idx
			}
			mergeToolCallDelta(merged, call)
		}
	}
	// mergeMessageFields 把非 delta 的完整 message 内容并入聚合（message 是整条下发，
	// 非流式拼接，content 只取一次）。
	//
	// withContent=false 表示正文已由 delta 拿过（latch 生效），此时**只跳过正文**：
	// tool_calls 与 reasoning_content 必须无条件合并。曾经整个闭包被 latch 门控，
	// 于是「上游先发 delta.content、末帧才用 message 带 tool_calls」这种形态会把
	// tool_calls 连同 reasoning 一起丢掉，而 finish_reason 仍是 stop —— 客户端判定
	// 「模型只说了话」，工具不执行且日志里没有痕迹。
	mergeMessageFields := func(msg map[string]any, withContent bool) {
		if r2, ok := msg["role"].(string); ok && r2 != "" {
			role = r2
		}
		if withContent {
			if txt, ok := msg["content"].(string); ok {
				appendContent(txt)
			}
		}
		if rc, ok := msg["reasoning_content"].(string); ok {
			reasoning.WriteString(rc)
		}
		if tcs, ok := msg["tool_calls"].([]any); ok {
			mergeToolCallsChunk(tcs)
		}
	}
	// 审查 F-04 / W4-U1-03（P2）：非流式路径也必须支持**多行 data 拼帧**。
	//
	// 缺陷：Aggregate 把每个 `data:` 行当独立帧解析。SSE 规范允许一个事件的多行
	// data: 用 \n 拼成一条消息（JSON 美化输出 / 长行折行时上游会这么发），而流式路径
	// （StreamHint 的 dataPending）早就支持了 —— 同一条上游流，流式客户端拿到完整
	// 内容，非流式客户端每条碎片都解析失败、静默丢弃，最后 validEvents==0 →
	// errEmptyStream → handler 记 502 upstream_parse。同一件事两套纪律。
	//
	// 累积规则与 StreamHint 对齐（先试整行，不成就攒，攒够上限刷出），差别只在
	// 「刷不出来时」：Aggregate 没有下游可透传，只能丢弃并记 WARN（静默丢弃正是本条要治的）。
	var dataPending []string
	// aggregateDataPendingMax 多行 data 累积行数上限（与 StreamHint 的 dataPendingMax 同值）。
	const aggregateDataPendingMax = 64
	// looksLikeJSONValueStart 只有「看起来是 JSON 值的开头」才进多行累积。
	// 否则一条垃圾行（HTML 错误页、上游日志）会与后续正常帧拼在一起，把后面
	// 整段 data 全拖进 pending —— 把一个上游问题放大成「内容全丢」。
	looksLikeJSONValueStart := func(s string) bool {
		t := strings.TrimLeft(s, " \t")
		return strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")
	}

	// mergeChunk 把一条已解析的 chunk 并入聚合状态。
	mergeChunk := func(chunk map[string]any, payload string) error {
		// 上游「200 + error 帧」是真实形态（6004 限流、内容审核、11158 等级
		// 拒绝）。流式路径一直专门处理它（StreamHint 的 error-passthrough），
		// 非流式此前把它当普通事件吃掉：error 帧没有 choices → 不并入内容，
		// 但 validEvents 已自增、不触发 errEmptyStream → 合成
		// content="" + finish_reason:"stop" 的假 200 成功，调用方还会
		// NoteSuccess 把正在限流的号洗成健康号、粘性把会话钉死在它身上。
		// 这里一律升级成 ErrorFrame 交回调用方走既有的错误策略。
		// 必须「键存在且值非 nil」（bug B3）：OpenAI 兼容实现常在正常
		// chunk 里带 "error":null，只判键存在会把它当错误帧 → FrameKind
		// 判 ErrNone → handler default 只换号 → 每个号失败一次 → 503。
		if e, hasErr := chunk["error"]; hasErr && e != nil {
			if frameErr == nil {
				frameErr = &ErrorFrame{Payload: payload}
			}
		}
		// 同类的第二种形态：HTTP 200 内嵌 {code,msg}（无 choices 无 error），
		// 上游在账号被判风控（11140）或渠道排队满（6021）时这么报。
		// 不认它 → 没有 choices 所以不并入内容，但 validEvents 已自增 →
		// 不触发 errEmptyStream → 合成 content="" + finish_reason:"length"
		// 的假 200，handler 还会 NoteSuccess 把被封号洗成健康号。
		// 流式路径已由 writeFrame 识别（StreamErrorFrame）；非流式这条是
		// 同一口径的补齐，否则「同一件事两套纪律」。
		if code, msg, ok := StreamErrorFrame(chunk); ok {
			log.Printf("WARN: [upstream] 流内失败帧（HTTP 200 内嵌，非流式）code=%d msg=%q", code, msg)
			if frameErr == nil {
				frameErr = &ErrorFrame{Payload: streamErrorPayload(code, msg, payload)}
			}
		}
		// 有效事件计数：仅 JSON 解析成功的数据帧计入（解析失败沿用静默 continue）。
		validEvents++
		if v, ok := chunk["id"].(string); ok && id == "" {
			id = v
		}
		if v, ok := chunk["model"].(string); ok && model == "" {
			model = v
		}
		if v, ok := chunk["created"].(float64); ok && created == 0 {
			created = v
		}
		// usage 只接受**非空**对象（审查 F-13 / W4-U1-40）：此前无条件覆盖，
		// 上游先发带数值的 usage、末帧再发一个空 `usage:{}` 时，真实用量被
		// 抹成空 map → 非流式响应丢 usage → 计费/观测记 0。
		// 仍保留「后到覆盖先到」语义：上游分帧补报时最后一份才是最终口径
		// （改成按键求和会把同一份用量重复计一次，那是更大的错）。
		if u, ok := chunk["usage"].(map[string]any); ok && len(u) > 0 {
			usage = u
		}
		if ch, ok := chunk["choices"].([]any); ok {
			for _, ci := range ch {
				c, _ := ci.(map[string]any)
				if c == nil {
					continue
				}
				if fr, ok := c["finish_reason"].(string); ok && fr != "" {
					finishReason = fr
					sawFinish = true
				}
				if delta, ok := c["delta"].(map[string]any); ok {
					if r2, ok := delta["role"].(string); ok && r2 != "" {
						role = r2
					}
					if txt, ok := delta["content"].(string); ok {
						appendContent(txt)
					}
					if rc, ok := delta["reasoning_content"].(string); ok {
						reasoning.WriteString(rc)
					}
					if tcs, ok := delta["tool_calls"].([]any); ok {
						mergeToolCallsChunk(tcs)
					}
				}
				// 有的上游把完整消息放在 message 里（非 delta）：整条并入。
				// delta 已取过正文（gotAnyContent）时只跳过**正文**——tool_calls
				// 与 reasoning 仍要并进来，否则末帧才带工具调用的上游会被静默
				// 丢掉整轮工具（见 mergeMessageFields 注释）。
				if msg, ok := c["message"].(map[string]any); ok {
					mergeMessageFields(msg, !gotAnyContent)
				}
			}
		}
		return nil
	}

	// handlePayload 解析一个 data payload（单帧 / 粘帧 / 多行拼出来的帧）。
	// 返回 handled=false 表示「这份 payload 里没有任何可解析的 JSON」。
	handlePayload := func(payload string) (bool, error) {
		var whole map[string]any
		if json.Unmarshal([]byte(payload), &whole) == nil {
			return true, mergeChunk(whole, payload)
		}
		// 粘帧（issue #197）：一个 data 行里首尾相接两个以上 JSON 对象时整行解析失败，
		// 原先两份内容都被静默丢掉；拆开后逐份并入聚合。
		handled := false
		for _, part := range SplitConcatenatedJSON(payload) {
			var c map[string]any
			if json.Unmarshal([]byte(part), &c) == nil {
				handled = true
				if herr := mergeChunk(c, payload); herr != nil {
					return true, herr
				}
			}
		}
		return handled, nil
	}

	for {
		// 审查 W4-U1-02 / F-11：行长必须有硬上限。bufio 的 64KB 只约束内部读块，
		// ReadString 对**返回的行**没有任何上限 —— 一条无换行的超长行就能把单请求
		// 内存吃满。readLineLimited 在 MaxSSELineBytes 处截停（见 sse_line.go）。
		line, err := readLineLimited(br, MaxSSELineBytes)
		if err != nil && err != io.EOF {
			// 包装成 errUpstreamRead（bug #3）：非流式路径靠 IsUpstreamReadError 判
			// 「上游中途断流」回 502 stream_error，与流式路径同码；此前 Aggregate
			// 原样返回裸错误 → 该分支永远不可达，错误码与流式不一致。
			// 双 %w（bug 12）：用 %v 会把底层 net.Error.Timeout / DeadlineExceeded
			// 的链断掉，isUpstreamTimeout 全部判否 → 超时被报成 502 stream_error，
			// 而不是可区分的 503 upstream_timeout，也就走不到"超时不换号不罚号"。
			return nil, fmt.Errorf("%w: %w", errUpstreamRead, err)
		}
		line = strings.TrimRight(line, "\r\n")
		// SSE 规范里 "data:" 后的空格是可选的（"data:{...}" 同样合法）。只认
		// "data: " 会让这种上游变成「零有效事件」→ 误报 502 upstream_parse。
		if strings.HasPrefix(line, "data:") {
			payload := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			if strings.TrimSpace(payload) == "[DONE]" {
				// 上游显式结束：停止读取，DONE 之后的任何数据一律忽略。
				// 判定口径与流式路径统一（审查 F-23）：此前这里是 payload == "[DONE]"
				// 的精确比较，`data:  [DONE]`（多一个空格）在流式路径正常收尾、在非流式
				// 路径却被当无效 JSON 丢弃 → sawDone=false → 聚合结果被标成
				// finish_reason=length 的假截断。
				sawDone = true
				break
			}
			if len(dataPending) > 0 {
				// 正在攒多行 data：拼上继续等，拼成合法 JSON 就整体解析。
				dataPending = append(dataPending, payload)
				if json.Valid([]byte(strings.Join(dataPending, "\n"))) || len(dataPending) >= aggregateDataPendingMax {
					joined := strings.Join(dataPending, "\n")
					dataPending = dataPending[:0]
					if _, herr := handlePayload(joined); herr != nil {
						return nil, herr
					}
				}
			} else if handled, herr := handlePayload(payload); herr != nil {
				return nil, herr
			} else if !handled && looksLikeJSONValueStart(payload) {
				// 不是完整 JSON，但看起来是 JSON 的开头：可能是多行 data 的第一段。
				dataPending = append(dataPending, payload)
			}
			// 其余情况（纯垃圾行 / 非 JSON 的 data 行）沿用旧行为：静默跳过。
		}
		if err == io.EOF {
			break
		}
	}
	// 流结束时还攒着没拼成合法 JSON 的多行 data：不再有后续行可拼，最后再解析
	// 一次（能解析出部分就并进去）；解析不出就丢弃并记 WARN —— 「静默丢弃」
	// 正是 F-04 / W4-U1-03 要治的问题，不能再无声无息。
	if len(dataPending) > 0 {
		joined := strings.Join(dataPending, "\n")
		n := len(dataPending)
		dataPending = dataPending[:0]
		if handled, herr := handlePayload(joined); herr != nil {
			return nil, herr
		} else if !handled {
			log.Printf("WARN: [upstream] 非流式：多行 data 拼合后仍不是合法 JSON（%d 行 / %d 字节），已丢弃", n, len(joined))
		}
	}
	// 流内业务错误帧 + 本次聚合零产出：这不是「成功但内容为空」，而是上游用
	// HTTP 200 投递的失败（额度耗尽/限流/审核/队列满等）。交回带原文的类型错误，
	// 由 handler 按首帧否决同口径处置账号并换号——非流式这次响应头都还没写。
	//
	// 判据只认「正文/推理/工具调用全空」：只要上游真的产出过任何一项，就把内容
	// 交给客户端（迟到错误帧最多留日志），绝不因为一个错误帧丢掉已生成的内容。
	if frameErr != nil && !gotAnyContent && reasoning.Len() == 0 && len(toolOrder) == 0 {
		return nil, frameErr
	}
	if validEvents == 0 {
		// 上游返回 200 但没有任何有效数据事件（空流/只有 [DONE]/只有注释行）：
		// 不再合成空 content 的假成功响应，直接报错，由 handler 映射为 502 upstream_parse。
		return nil, errEmptyStream
	}
	if id == "" {
		id = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	if created == 0 {
		created = float64(time.Now().Unix())
	}
	message := map[string]any{
		"role":    role,
		"content": content.String(),
	}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	if len(toolOrder) > 0 {
		sort.Ints(toolOrder)
		calls := make([]map[string]any, 0, len(toolOrder))
		for _, idx := range toolOrder {
			calls = append(calls, toolCalls[idx])
		}
		// P1b：流被截断时 tool_call 的 arguments 是残缺 JSON（解析失败），不把脏参数
		// 交给客户端——残留分片会被客户端解析成非法 JSON 卡死会话。截断的两个来源：
		//   - finish_reason=="length"（模型因 max_tokens 提前中止）；
		//   - 上游连接中断（EOF 收尾但未发 data: [DONE]，sawDone=false）。
		// 完整参数原样保留（正例零改动）；空参数（无参工具）不是截断，同样保留。
		// 此前只认 finish_reason=="length"，EOF 截断的 tool_calls 残缺参数被原样下发。
		if finishReason == "length" || !sawDone {
			var dropped int
			calls, dropped = dropTruncatedToolCalls(calls)
			if dropped > 0 {
				// 被丢弃的调用必须有痕迹（issue B14）：上游 EOF 未发 [DONE] 是常态，
				// 静默消失会让"工具没被调用"变成一个无从排查的悬案。
				log.Printf("WARN: [upstream] non-stream id=%s model=%s: dropped %d truncated tool_call(s) (finish_reason=%q saw_done=%v)",
					id, model, dropped, finishReason, sawDone)
			}
		}
		if len(calls) > 0 {
			message["tool_calls"] = calls
		}
	}
	// 上游既没发 [DONE]、也没给过任何非空 finish_reason：这才是真截断（连接被掐 /
	// 上游 EOF），必须把 finish_reason 从初始值 "stop" 改掉，否则客户端会认定
	// 「模型说完了」，把半截答案当完整结果落库（bug 5）。
	// 判据刻意收紧到 sawFinish==false：WorkBuddy 上游「完整结束但不发 [DONE]」是
	// 常态（工具调用分支早有同款注释），只看 !sawDone 会把大量正常回复误标成截断。
	if !sawDone && !sawFinish && finishReason == "stop" {
		finishReason = "length"
		log.Printf("WARN: [upstream] non-stream id=%s model=%s: stream ended without [DONE] or finish_reason, marking finish_reason=length",
			id, model)
	}
	// 出站脱敏的占位符在回复侧换回原值（issue #378）
	restoreAggregateMessage(message)
	resp := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": int64(created),
		"model":   model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"message":       message,
				"finish_reason": finishReason,
			},
		},
	}
	if usage != nil {
		// OpenAI 非流式 usage 必含 total_tokens。上游若只发 prompt_tokens +
		// completion_tokens（部分上游末帧缺 total），网关合成补齐——否则严格按
		// schema 校验的客户端收不到 total_tokens。已有 total 或二者缺一不补
		// （不臆造：单边有值无法合成可信的 total）。
		resp["usage"] = normalizeUsageCacheAliases(ensureUsageTotal(usage))
	}
	return resp, nil
}

// ensureUsageTotal 在 usage 缺 total_tokens 但 prompt_tokens/completion_tokens 都在时
// 补齐 total = prompt + completion（通过新 map 合并，不修改原上游 map）。
// 任一缺失或已有 total 时原样返回。
func ensureUsageTotal(u map[string]any) map[string]any {
	if _, ok := u["total_tokens"]; ok {
		return u
	}
	pt, pok := num64(u["prompt_tokens"])
	ct, cok := num64(u["completion_tokens"])
	if !pok || !cok {
		return u
	}
	out := make(map[string]any, len(u)+1)
	for k, v := range u {
		out[k] = v
	}
	out["total_tokens"] = pt + ct
	return out
}

// num64 把 JSON number（float64/int64 均可）归一为 float64；非数字返回 ok=false。
//
// 注意与 payload.go 的类型 switch 语义不同：那边是翻译请求别名字段（非数字拒绝
// 整个请求），这边是聚合响应求和（非数字只跳过合成）。防后人合并两处。
func num64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}

// mergeToolCallDelta 把流式 tool_call 片段合并到累计对象：
// id/type/function.name 直覆盖（后续分片通常缺省），function.arguments 拼接。
func mergeToolCallDelta(merged, delta map[string]any) {
	if v, ok := delta["id"].(string); ok && v != "" {
		merged["id"] = v
	}
	if v, ok := delta["type"].(string); ok && v != "" {
		merged["type"] = v
	}
	df, _ := delta["function"].(map[string]any)
	if df == nil {
		return
	}
	mf, _ := merged["function"].(map[string]any)
	if mf == nil {
		mf = map[string]any{}
		merged["function"] = mf
	}
	if v, ok := df["name"].(string); ok && v != "" {
		mf["name"] = v
	}
	if v, ok := df["arguments"].(string); ok && v != "" {
		if prev, _ := mf["arguments"].(string); prev != "" {
			mf["arguments"] = prev + v
		} else {
			mf["arguments"] = v
		}
	}
}

// stripToolCallNames 收敛流式 tool_calls 的 name 语义为「每个 index 只出现一次」：
// 首片保留 function.name，同一 index 后续分片里的 name 键一律删除（无论上游是
// 空串还是重复非空串）。这是 OpenAI 官方流的真实形态——首帧带 name，后续帧只带
// arguments 片段、不再出现 name 键——因此是累加型与覆盖型客户端的共同祖先行为。
//
// 两类消费模型在该形态下同时正确：
//   - 累加型（官方 WorkBuddy/CodeBuddy `name += tc_function?.name || ""`）：
//     后续分片 name 键缺失 → 追加空串，累积 name 保持唯一，不再拼成 Bash×帧数（issue #82）。
//   - 覆盖型（hawklithm#2 / Grok Build `name ?? state.name` 或 `if (name) state.name = name`）：
//     后续分片 name 键缺失 → 保留已建好的首帧 name，不被空串意外清空。
//     键缺失是比空串更安全的形态：`??` 与 truthy 守卫对缺失键必然保留旧值，
//     而对空串，`??` 会误判为重设并清空工具名。
//
// seen 记录每个 index 是否已发过首片（与 name 是否非空无关）；删除是幂等的。
// 只动 function.name 键，id/type/arguments 原样透传。
func stripToolCallNames(obj map[string]any, seen map[int]bool) {
	choices, _ := obj["choices"].([]any)
	for _, ci := range choices {
		c, _ := ci.(map[string]any)
		if c == nil {
			continue
		}
		delta, _ := c["delta"].(map[string]any)
		if delta == nil {
			continue
		}
		tcs, _ := delta["tool_calls"].([]any)
		for _, tci := range tcs {
			tc, _ := tci.(map[string]any)
			if tc == nil {
				continue
			}
			// 缺 index 的分片不能归到 0 号槽（bug B5）：上游常省略 index，
			// 一旦落 0 号槽，第一个调用把 seen[0] 置真后，后面每个调用首片的
			// function.name 都被当成「同 index 的后续分片」删掉 —— 客户端拿到
			// 无名工具调用，直接失败（或按 index=0 合并导致参数串味）。
			// 宁可不收敛，也不能删名字。
			idx := -1
			if v, ok := tc["index"].(float64); ok {
				idx = int(v)
			}
			if idx < 0 {
				continue // 无 index：原样透传
			}
			if seen[idx] {
				// 已发过首片：删除本分片的 name 键（存在即删，幂等）。
				if fn, _ := tc["function"].(map[string]any); fn != nil {
					delete(fn, "name")
				}
				continue
			}
			// 首现：保留 name 键原样（上游首片通常带非空 name；空 name 也照发，
			// 与 OpenAI 对「首帧无 name」的容忍一致）。
			//
			// 但「空 name」不能占住首片名额：上游先发 function.name:""、真名在
			// 第二片才到的形态是实测存在的，占位会让第二片的真名被 delete 抹掉，
			// 客户端最终拿到空工具名。只有真发过非空 name 才算「首片已出」。
			if fn, _ := tc["function"].(map[string]any); fn != nil {
				if nm, _ := fn["name"].(string); nm != "" {
					seen[idx] = true
				}
			}
		}
	}
}

// maxToolIdxIn 返回 obj 里出现过的最大 tool_call index（没有则返回 cur）。
// 供 repairFrame 在分配合成 index 之前把「同一帧里的真实调用」算进去。
func maxToolIdxIn(obj map[string]any, cur int) int {
	chs, _ := obj["choices"].([]any)
	for _, ci := range chs {
		c, _ := ci.(map[string]any)
		if c == nil {
			continue
		}
		d, _ := c["delta"].(map[string]any)
		if d == nil {
			continue
		}
		tcs, _ := d["tool_calls"].([]any)
		for _, tci := range tcs {
			tc, _ := tci.(map[string]any)
			if tc == nil {
				continue
			}
			if v, ok := tc["index"].(float64); ok && int(v) > cur {
				cur = int(v)
			}
		}
	}
	return cur
}

// EmptyCompletion 聚合体是否为「正常收尾但零可见输出」：无正文、无推理、
// 无工具调用，且 finish_reason=stop。伪流式用它把「空完成」当失败换号；
// finish_reason=length 是另一种截断语义，不算空完成。
func EmptyCompletion(resp map[string]any) bool {
	chs, _ := resp["choices"].([]any)
	if len(chs) == 0 {
		return true
	}
	c, _ := chs[0].(map[string]any)
	msg, _ := c["message"].(map[string]any)
	if msg == nil {
		return true
	}
	if s, _ := msg["content"].(string); strings.TrimSpace(s) != "" {
		return false
	}
	if s, _ := msg["reasoning_content"].(string); strings.TrimSpace(s) != "" {
		return false
	}
	if tcs, _ := msg["tool_calls"].([]any); len(tcs) > 0 {
		return false
	}
	fr, _ := c["finish_reason"].(string)
	return fr == "stop"
}

// normalizeFrame 以 OpenAI 流式规范白名单重建帧：仅保留标准字段，
// 剔除上游噪声（finish_reason:"" → null、空 content/refusal、空 tool_calls 列表、
// 空占位 function_call、顶层未知字段），空 delta 键一律省略，
// usage 缺失 → null，保证任意标准客户端按规范解析。
func normalizeFrame(obj map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"id", "object", "created", "model", "system_fingerprint", "service_tier"} {
		if v, ok := obj[k]; ok && v != nil {
			out[k] = v
		}
	}
	if _, ok := out["object"]; !ok {
		out["object"] = "chat.completion.chunk"
	}
	if _, ok := out["id"]; !ok {
		out["id"] = "chatcmpl-wb2api"
	}
	if chs, ok := obj["choices"].([]any); ok {
		nchs := make([]any, 0, len(chs))
		for _, ci := range chs {
			c, ok := ci.(map[string]any)
			if !ok {
				continue
			}
			nc := map[string]any{}
			if idx, ok := c["index"]; ok {
				nc["index"] = idx
			}
			delta := map[string]any{}
			if d, ok := c["delta"].(map[string]any); ok {
				if v, ok := d["role"].(string); ok && v != "" {
					delta["role"] = v
				}
				if v, ok := d["content"].(string); ok && v != "" {
					delta["content"] = v
				}
				if v, ok := d["reasoning_content"].(string); ok && v != "" {
					delta["reasoning_content"] = v
				}
				if v, ok := d["refusal"].(string); ok && v != "" {
					delta["refusal"] = v
				}
				if tcs, ok := d["tool_calls"].([]any); ok && len(tcs) > 0 {
					delta["tool_calls"] = tcs
				}
				if fc, ok := d["function_call"]; ok && fc != nil {
					// 空占位 function_call（name/arguments 全空）视为噪声剔除
					keep := false
					if fcm, ok2 := fc.(map[string]any); ok2 {
						n, _ := fcm["name"].(string)
						a, _ := fcm["arguments"].(string)
						keep = n != "" || a != ""
					} else {
						keep = true
					}
					if keep {
						delta["function_call"] = fc
					}
				}
			}
			nc["delta"] = delta
			if fr, ok := c["finish_reason"].(string); ok && fr != "" {
				nc["finish_reason"] = fr
			} else {
				nc["finish_reason"] = nil
			}
			nchs = append(nchs, nc)
		}
		if len(nchs) == 0 {
			// 空 choices 帧（上游的纯 usage 帧 / 解析不出 choice 的空壳）按规范合法，
			// 但严格客户端（Google Antigravity 等）见到 `"choices":[]` 就整轮报
			// "no choices in chunk" 判失败。补一个空 delta 的 choice：信息量等价，
			// 宽松与严格两种解析器都收（hub 8cb604d 的实测形态）。
			// 不带 finish_reason 键——空值也像个终态，按 "finish_reason" 计终态的
			// 客户端/日志会把它当第二个收尾。
			nchs = append(nchs, map[string]any{"index": 0, "delta": map[string]any{}})
		}
		out["choices"] = nchs
	}
	if rawUsage, ok := obj["usage"]; ok {
		if u, ok := rawUsage.(map[string]any); ok {
			out["usage"] = normalizeUsageCacheAliases(u)
		} else {
			out["usage"] = rawUsage
		}
	}
	// 上游没带 usage 时**不要**写 usage:null（BUG-15）：OpenAI chunk 形态是无该键，
	// 严格校验存在性/类型的客户端会把 null 当非法值。
	return out
}

// Stream 透传上游 SSE 到 w（逐帧规范化后 flush），保证至少写一个 [DONE]。
// 调用方必须先设置过 status 200；本函数自设 SSE headers。
// 流式策略：逐帧透传（规范化已剥空 content 噪声），恢复与上游一致的平滑流式。
//
// StreamHint 变体（gateway_hint 任务）：上游 error 帧透传时附加
// error.gateway_hint 字段——message 原文不动，hint 并列补充；hintFn 返回空串
// 或 nil 时与 Stream 行为逐字节一致。
func Stream(w http.ResponseWriter, r io.Reader) error {
	return StreamHint(w, r, nil)
}

// StreamOption StreamHint 的可选行为开关。
// WithErrorFrameObserver 只做旁路观测、不改透传字节；WithMarkupRepair 会改写出站
// 帧（把正文里的原生工具调用标记还原成 delta.tool_calls，见 dsml.go）。
type StreamOption func(*streamOptions)

type streamOptions struct {
	onErrorFrame func(payload string)
	markup       *MarkupRepair
	// toolArgRepair 启用 DeferredToolCall 参数修复（见 tool_arg_repair.go）。
	toolArgRepair bool
	// modelEcho 非空时把每帧里的 "model":"<real>" 改写成该值（别名回显，
	// review #25）：客户端按请求名校验响应时，流式与非流式必须一致。
	modelEcho string
	modelReal string
	// holdUntilContent 把「不含内容」的前导帧先扣住，直到出现正文/工具调用才刷出
	// （见 WithHoldUntilContent）。默认 false = 逐帧透传。
	holdUntilContent bool
	// headKeepalive 首帧心跳间隔（见 headkeepalive.go）；0 = 关闭。
	headKeepalive time.Duration
}

// WithMarkupRepair 注册「模型原生工具调用标记」修复器（见 dsml.go）。
//
// 上游在没有 tools 的请求里会把工具调用吐成标记文本，Codex 这类只执行结构化
// function_call 的客户端于是把它当普通正文落进会话历史，回合直接结束、工具一次
// 都没跑。挂上修复器后，这类标记在透传前被还原成 delta.tool_calls。
//
// 传 nil、或传入未启用的修复器（客户端没声明过 tools）→ 与 Stream 行为逐字节一致。
func WithMarkupRepair(r *MarkupRepair) StreamOption {
	return func(o *streamOptions) { o.markup = r }
}

// WithToolArgRepair 启用 DeferredToolCall 参数修复（见 tool_arg_repair.go）。
//
// 只缓存/改写 function.name == DeferredToolCall 的调用；其它工具零改写。
// 关闭时与不挂时逐字节一致。
func WithToolArgRepair(enabled bool) StreamOption {
	return func(o *streamOptions) { o.toolArgRepair = enabled }
}

// WithErrorFrameObserver 注册"上游以 error 帧报错"的观察者：透传该帧之前先用
// payload（原始 data 内容）回调一次。给调用方一个**账号处置**的挂载点——
// 上游「200 + error 帧」是真实形态（6004 限流、内容拦截、审核），此前网关在读
// 第一帧之前就把账号记成功，限流号被当成健康号；有观察者后可在流尾按帧分类处置。
// WithModelEcho 把响应帧里的 model 回显成客户端原发名（models.aliases 用）。
// real 是上游实际模型名，echo 是客户端请求名；任一为空 → 不改写。
func WithModelEcho(real, echo string) StreamOption {
	return func(o *streamOptions) { o.modelReal, o.modelEcho = real, echo }
}

// WithHoldUntilContent 让 StreamHint 把「不含内容」的前导帧（只有 role、
// 只有 reasoning_content、只有 finish_reason）先扣在手里，直到出现真正的正文或
// 工具调用帧才整批刷出。
//
// 为什么需要：模型「既没说话也没调工具」就 stop 是真实形态（issue #44 静默回合）。
// 逐帧透传时客户端早就收到了 role/finish 帧，网关再想换号重发就会在同一个 HTTP
// 响应里串两条流。扣住这几帧之后，静默回合下客户端一个字节都没收到 —— 重发对它
// 完全不可见。正常流在第一个内容帧就把扣住的帧刷出，延迟零变化。
//
// 上限：最多扣 256 帧 / 64KB，超了就当成「上游确实在吐东西」，刷出并转直写。
func WithHoldUntilContent() StreamOption {
	return func(o *streamOptions) { o.holdUntilContent = true }
}

func WithErrorFrameObserver(fn func(payload string)) StreamOption {
	return func(o *streamOptions) { o.onErrorFrame = fn }
}

// StreamHint 同 Stream，但上游 error 帧透出前把 hintFn(payload) 的返回值写入
// error.gateway_hint。hintFn 为 nil 或返回空串 → 原样透传（零改写）。
// 空流兜底 error 帧（"empty upstream stream"）不带 hint（网关本地故障形态
// 未覆盖，不编造）。
// opts：旁路观测开关（见 WithErrorFrameObserver），不改变任何透传字节。
// setSSEHeaders 设置三种出口（StreamHint / SynthesizeStream / PseudoKeepalive）共用的 SSE 头。
func setSSEHeaders(h http.Header) {
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
}

// SynthesizeStream 把一条聚合后的 chat.completion 展开成 OpenAI 兼容 SSE。
// 只在伪流式「上游已经完整成功」之后调用：帧粒度不重要（客户端按 delta 累加），
// 顺序必须是 role → reasoning_content → content → tool_calls → 终态+usage，
// 保证恰好一个 finish_reason、恰好一个 [DONE]。
func SynthesizeStream(w http.ResponseWriter, resp map[string]any, opts ...StreamOption) error {
	o := streamOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	setSSEHeaders(w.Header())
	fl, _ := w.(http.Flusher)
	write := func(obj map[string]any) error {
		raw, err := json.Marshal(normalizeFrame(obj))
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, "data: "+string(raw)+"\n\n"); err != nil {
			return err
		}
		if fl != nil {
			fl.Flush()
		}
		return nil
	}
	id, _ := resp["id"].(string)
	model, _ := resp["model"].(string)
	if o.modelEcho != "" {
		model = o.modelEcho
	}
	created := resp["created"]
	base := func(delta map[string]any, finish any) map[string]any {
		return map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}},
		}
	}
	if err := write(base(map[string]any{"role": "assistant"}, nil)); err != nil {
		return err
	}
	var msg map[string]any
	if chs, ok := resp["choices"].([]any); ok && len(chs) > 0 {
		if c, ok := chs[0].(map[string]any); ok {
			msg, _ = c["message"].(map[string]any)
		}
	}
	if msg == nil {
		msg = map[string]any{}
	}
	if s, _ := msg["reasoning_content"].(string); s != "" {
		if err := write(base(map[string]any{"reasoning_content": s}, nil)); err != nil {
			return err
		}
	}
	if s, _ := msg["content"].(string); s != "" {
		if err := write(base(map[string]any{"content": s}, nil)); err != nil {
			return err
		}
	}
	if tcs, ok := msg["tool_calls"].([]any); ok && len(tcs) > 0 {
		// 聚合体的 tool_calls 已带 index/id/type/function.name/function.arguments，
		// 一次性整条下发；客户端按 index 归并，与真流分片等价。
		if err := write(base(map[string]any{"tool_calls": tcs}, nil)); err != nil {
			return err
		}
	}
	finish := "stop"
	if chs, ok := resp["choices"].([]any); ok && len(chs) > 0 {
		if c, ok := chs[0].(map[string]any); ok {
			if fr, _ := c["finish_reason"].(string); fr != "" {
				finish = fr
			}
		}
	}
	term := base(map[string]any{}, finish)
	if u, ok := resp["usage"].(map[string]any); ok && u != nil {
		term["usage"] = u
	}
	if err := write(term); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "data: [DONE]\n\n"); err != nil {
		return err
	}
	if fl != nil {
		fl.Flush()
	}
	return nil
}

func StreamHint(w http.ResponseWriter, r io.Reader, hintFn func(string) string, opts ...StreamOption) error {
	var o streamOptions
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	// wroteAny 客户端是否已收到任何字节。false 时响应头**还没发出**（WriteHeader 由
	// 首次写触发），调用方仍可换号重试或回正经的 502 JSON（见 ErrStreamBrokeBeforeFlush）。
	wroteAny := false
	// committed 是否已经往 ResponseWriter 写过**任何**字节（含心跳/注释帧）。
	//
	// 与 wroteAny 分开（审查 D6）：Go 的 ResponseWriter 在第一次 Write 时才发响应头，
	// 所以「头有没有发出去」只能靠这个标志判。此前只有内容帧会置 wroteAny，而首帧心跳
	// （默认 server.head_keepalive=1500ms 就会触发）直接写字节 —— 头已发出，wroteAny 仍
	// false，于是上游在首帧前断流时被判成「一个字节都没发」：要么走换号重发（不可能，
	// 头已提交），要么在**已提交的 200 SSE** 里再写 502 JSON（撤头撤不掉），客户端拿到
	// `: keepalive` 后跟一段 JSON —— 既不是合法 SSE 也没有 [DONE]。
	committed := false
	fl, _ := w.(http.Flusher)
	// br 在下面才初始化，但写帧闭包要用它判断「上游缓冲是否已读空」→ 先声明。
	var br *bufio.Reader
	// flushIfDrained 只在**下一帧不在本地缓冲里**时才 flush。
	//
	// 上游把一条长回答按 token 切成上万帧、成批到达：每帧都 flush 就是每帧一次
	// write 系统调用，线上 profile 里 Flush+syscall 占流式 CPU 的近一半（14470 帧/
	// 请求的实测形态）。本地缓冲里还有完整帧时立刻就会继续写，这次 flush 纯属浪费；
	// 只有缓冲读空（下一次读会阻塞在 socket 上）才必须把已写内容推给客户端。
	// 缓冲里只剩半行（没有换行符）也一样会阻塞，同样要 flush——否则上游若在此停顿，
	// 客户端会一直等一个已经生成好的帧。
	flushIfDrained := func() {
		if fl == nil || br == nil {
			return
		}
		switch n := br.Buffered(); {
		case n == 0:
			fl.Flush()
		case n < 8192:
			// 帧很小（~200B），缓冲还有 8KB 以上时必然含完整帧，不必扫。
			p, _ := br.Peek(n)
			if bytes.IndexByte(bytes.TrimLeft(p, "\r\n"), '\n') < 0 {
				fl.Flush()
			}
		}
	}

	// toolCallSeen 跨帧记录 delta.tool_calls 里已发过首片的 index，
	// 供逐 chunk 透传时收敛 name 为「每 index 一次」（对齐 OpenAI 官方流）。
	toolCallSeen := map[int]bool{}

	// firstID 透传流的消息级 id 基准：缓存首个非空上游 id，后续帧缺失/空串时复用
	// （issue #35：同一条 SSE 消息所有帧共用一个真实 id，后台按 id 归并；此前中间帧
	// 一律补 chatcmpl-wb2api 哨兵，造成同流 id 分裂）。全流无真实 id → 才出现哨兵。
	firstID := ""

	// 标记修复（见 dsml.go）：把上游正文里的原生工具调用标记还原成 delta.tool_calls。
	// 客户端没声明过 tools 时 repair.Enabled() 为 false → 整条流零改写零分配。
	//   - synthIdx：本流已还原的调用数（合成的 index 从上游最大 index 之后接续）；
	//   - maxToolIdx：上游已用过的最大 tool_call index，避免合成的 index 与真实调用撞车；
	//   - toolFinishSent：是否已发出过 finish_reason: tool_calls，供流尾兜底。
	repair := o.markup
	// DeferredToolCall 参数修复：只缓存该工具的流式参数，收尾前一次性重建。
	// 未启用时 Process/Flush 恒等透传（零改写）。
	toolRepair := NewToolArgRepair(o.toolArgRepair)
	// 出站脱敏的占位符还原（issue #378）：进程内从未开启过脱敏时 rst 为 nil，零开销
	var rst *streamRestore
	rstDraining := false
	if redactActiveFlag.Load() {
		rst = newStreamRestore()
	}
	synthIdx := 0
	maxToolIdx := -1
	toolFinishSent := false

	// writeOut 真正把一帧写到客户端并 flush（不做任何扣帧判定）。
	// 写失败一律包成 errClientWrite：上游帧本身是好的，写不出去只可能是客户端
	// 断连。handler 据此区分「人走了」与「上游坏了」——两者对账号的处置相反。
	// sseMeta 累积 `event:` / `id:` / `retry:` 这类**帧内元数据行**（审查 D2）。
	//
	// SSE 规范里它们与随后的 data 行属于**同一个事件**。此前每条非 data 行都直接写出
	// 「行 + 空行」，等于把它们各自封成一个无 data 的事件帧 —— 上游若按 event: 分型，
	// 客户端收到的类型全部丢失（只看到默认 message），紧随其后的 data 帧也丢了类型。
	// 现在只缓冲，等真正写 data 帧时一起输出。
	//
	// 注释行（`:` 开头）例外：它本身就是合法的事件帧（心跳），且「整条流只有心跳按空流
	// 处理」是既有契约（TestStreamEmptyFramesCase 钉住），不能被这次改动带偏。
	var sseMeta []string
	// sseMetaBytes 已缓冲元数据行的字节数（含行尾 \n），与 sseMetaMaxBytes 配对。
	var sseMetaBytes int
	// writeMeta 输出缓冲的元数据行。terminate=true 时补一个空行**结束当前事件**
	// （只有流尾「有 event 但没有 data」时才需要；接 data 行的场合不能补，否则
	// 元数据行与 data 行被空行拆成两个事件 —— 那正是 D2 要修的病）。
	writeMeta := func(terminate bool) error {
		if len(sseMeta) == 0 {
			return nil
		}
		for _, l := range sseMeta {
			if _, werr := io.WriteString(w, l+"\n"); werr != nil {
				return clientWriteErr(werr)
			}
		}
		if terminate {
			if _, werr := io.WriteString(w, "\n"); werr != nil {
				return clientWriteErr(werr)
			}
			committed = true
		}
		sseMeta = sseMeta[:0]
		sseMetaBytes = 0
		return nil
	}
	writeOut := func(payload string) error {
		// 别名回显（review #25）：只替换精确的 "model":"<real>" 片段，
		// 不做整帧重编码（帧体积小、字段多，重编码风险大于收益）。
		if o.modelEcho != "" && o.modelReal != "" && o.modelEcho != o.modelReal {
			payload = strings.ReplaceAll(payload,
				`"model":"`+o.modelReal+`"`, `"model":"`+o.modelEcho+`"`)
		}
		if werr := writeMeta(false); werr != nil { // 帧内元数据行与 data 同属一个事件
			return werr
		}
		// 审查 W1-04：多行 payload 必须逐行带 `data: ` 前缀（见 writeDataEvent）。
		if werr := writeDataEvent(w, payload); werr != nil {
			return clientWriteErr(werr)
		}
		wroteAny = true
		committed = true
		flushIfDrained()
		return nil
	}

	// ── 扣帧（WithHoldUntilContent）───────────────────────────────────────
	// 目的：模型「既没说话也没调工具」就 stop 时（issue #44 静默回合），让客户端
	// 一个字节都还没收到 —— 调用方因此可以换号/改参数重发，对客户端完全透明。
	// 只扣「不含内容」的前导帧（role-only、finish-only、纯 reasoning），一旦出现
	// 正文或工具调用就整批刷出并转入逐帧直写，正常流的延迟零变化。
	hold := o.holdUntilContent
	meaningful := false
	var pending []string
	holdBytes := 0
	const (
		holdMaxFrames = 256      // 上限一：帧数（防止长时间只吐 reasoning 把内存吃光）
		holdMaxBytes  = 64 << 10 // 上限二：字节
	)

	flushPending := func() error {
		for _, p := range pending {
			if werr := writeOut(p); werr != nil {
				return werr
			}
		}
		pending = nil
		holdBytes = 0
		return nil
	}

	// emit 写出一帧。isContent 表示该帧带正文/工具调用（即「这一跳真的产生了东西」）。
	emit := func(payload string, isContent bool) error {
		if isContent && !meaningful {
			meaningful = true
			if werr := flushPending(); werr != nil {
				return werr
			}
			return writeOut(payload)
		}
		if !hold || meaningful {
			return writeOut(payload)
		}
		// 扣得太多说明上游确实在吐东西（只是没有正文），别再赌了：刷出并直写。
		if len(pending) >= holdMaxFrames || holdBytes+len(payload) > holdMaxBytes {
			meaningful = true
			if werr := flushPending(); werr != nil {
				return werr
			}
			return writeOut(payload)
		}
		pending = append(pending, payload)
		holdBytes += len(payload)
		return nil
	}

	// emitForce 强制写（上游 error 帧 / 网关本地故障帧）：这些必须送达客户端，
	// 不能被扣住，也不能因为它们而误判成「静默回合」。
	emitForce := func(payload string) error {
		meaningful = true
		if werr := flushPending(); werr != nil {
			return werr
		}
		return writeOut(payload)
	}

	// writeRaw 原样写出一帧（绕过 normalizeFrame）。上游 error 帧（error-passthrough）
	// 与空流错误帧需保留 error 字段，不能被白名单剥掉，故经此写出。
	// gateway_hint：上游 error 帧透出前按 hintFn 附加 error.gateway_hint 字段
	// （error 对象上加一个键，message/code/requestId 等原文不动；hintFn 为
	// nil / 空串 / 非 JSON 帧 → 原样写出，零改写）。
	writeRaw := func(payload string) error {
		if hint := frameGatewayHint(hintFn, payload); hint != "" {
			payload = attachHintToErrorFrame(payload, hint)
		}
		return emitForce(payload)
	}

	// writeChunk 把一个 chunk 对象按规范白名单重建后写出并 flush，同时维护三件跨帧
	// 状态：tool_calls name 收敛（每 index 仅首片带 name）、消息 id 续传、以及上游
	// 已用过的最大 tool_call index（供标记修复接续编号）。
	// fallback 是规范化失败时的兜底原文（与修复前「marshal 失败即原样透传」一致）。
	emitChunk := func(obj map[string]any, fallback string) error {
		if rst != nil && !rstDraining {
			rst.apply(obj)
		}
		// 先按 index 收敛 tool_calls name（每 index 仅首片保留，后续分片删 name 键），再规范化透传。
		stripToolCallNames(obj, toolCallSeen)
		// id 续传：首帧非空真实 id 缓存；后续帧缺 id / 空 id 一律用缓存值，
		// 有自己 id 的帧保持原样（不同流分裂的帧允许各自 id）。
		if firstID == "" {
			if v, ok := obj["id"].(string); ok && v != "" {
				firstID = v
			}
		} else if v, ok := obj["id"].(string); !ok || v == "" {
			obj["id"] = firstID
		}
		if chs, ok := obj["choices"].([]any); ok {
			for _, ci := range chs {
				c, _ := ci.(map[string]any)
				if c == nil {
					continue
				}
				d, _ := c["delta"].(map[string]any)
				if d == nil {
					continue
				}
				tcs, _ := d["tool_calls"].([]any)
				for _, tci := range tcs {
					tc, _ := tci.(map[string]any)
					if tc == nil {
						continue
					}
					if v, ok := tc["index"].(float64); ok && int(v) > maxToolIdx {
						maxToolIdx = int(v)
					}
				}
			}
		}
		isContent := frameHasContent(obj)
		raw, err := json.Marshal(normalizeFrame(obj))
		if err != nil {
			// 合成帧规范化失败时**跳过这一帧**（报告 #9）：repairFrame 拆出的多个
			// 帧若共用整帧原文做 fallback，任一帧失败就把整条原始 payload 再发一遍，
			// 客户端会收到重复内容。空 fallback = 什么都不写。
			if fallback == "" {
				return nil
			}
			return emit(fallback, isContent)
		}
		return emit(string(raw), isContent)
	}

	// writeChunk 在 emitChunk 之前跑 DeferredToolCall 参数修复：Process 可能把一帧
	// 吸收掉（参数分片）、拆成多帧（首帧登记 + 收尾前补参数 + finish）。补造的帧
	// 直接走 emitChunk，不能再进 Process（否则刚补的参数又会被当成新分片缓存）。
	writeChunk := func(obj map[string]any, fallback string) error {
		if !toolRepair.Enabled() {
			return emitChunk(obj, fallback)
		}
		for _, out := range toolRepair.Process(obj) {
			if err := emitChunk(out, fallback); err != nil {
				return err
			}
		}
		return nil
	}

	// repairFrame 在透传前跑标记修复，并把一帧展开成「可能多帧」：正文帧（标记被摘掉
	// 后的可见文本）+ N 个 delta.tool_calls 帧 + 收尾 finish_reason 帧。没有命中标记
	// 时原样返回入参帧（单元素），与修复前逐字节一致。
	repairFrame := func(obj map[string]any) []map[string]any {
		if !repair.Enabled() {
			return []map[string]any{obj}
		}
		// 先把本帧自带的真实 tool_call index 并入 maxToolIdx。maxToolIdx 原本只在
		// writeChunk 里更新，而 repairFrame 在 writeChunk **之前**跑：同一帧既有真实
		// delta.tool_calls[index=0] 又有正文标记时（首帧 maxToolIdx=-1），合成调用也
		// 拿到 index 0，被 stripToolCallNames 当成「同 index 的后续分片」删掉 name。
		maxToolIdx = maxToolIdxIn(obj, maxToolIdx)
		chs, ok := obj["choices"].([]any)
		if !ok {
			return []map[string]any{obj}
		}
		var calls []MarkupCall
		// 审查 W1-19：这里曾用 `emit, got := repair.Feed(txt)` —— `emit` 遮蔽了外层
		// 的 emit 闭包（写帧函数）。虽然当前作用域内只当字符串用、行为正确，但任何
		// 后续在这段里补一句「失败就走 emit(...)」都会静态报错或误写成字符串拼接。
		// 改成预先声明 + `=`，名字也改成与语义一致的 visible（可见正文）。
		var (
			visible string
			got     []MarkupCall
		)
		for _, ci := range chs {
			c, ok := ci.(map[string]any)
			if !ok {
				continue
			}
			d, ok := c["delta"].(map[string]any)
			if !ok {
				continue
			}
			txt, ok := d["content"].(string)
			if !ok || txt == "" {
				continue
			}
			visible, got = repair.Feed(txt)
			calls = append(calls, got...)
			if visible == "" {
				delete(d, "content")
			} else {
				d["content"] = visible
			}
		}
		if len(calls) == 0 {
			// 本帧没命中标记；但本流此前还原过调用 → 把上游的 stop 收尾改写成
			// tool_calls，客户端据此知道「回合以工具调用结束」而不是「模型只说了话」。
			if synthIdx > 0 && rewriteFinishReason(obj, "tool_calls") {
				toolFinishSent = true
			}
			return []map[string]any{obj}
		}
		// 命中：finish_reason 必须挪到工具调用帧之后，否则客户端在读到调用之前就
		// 认为回合已经结束。注意「本帧本来没有 finish_reason」时**不得**补一帧收尾
		// ——上游的收尾帧随后就到，补了会变成两个 finish_reason（后续那个由
		// rewriteFinishReason 改写）。
		fr := takeFinishReason(obj)
		out := []map[string]any{obj}
		for _, call := range calls {
			idx := maxToolIdx + 1 + synthIdx
			synthIdx++
			out = append(out, markupCallFrame(obj, idx, call))
		}
		if fr != "" {
			if fr == "stop" {
				fr = "tool_calls"
			}
			out = append(out, finishOnlyFrame(obj, fr))
			toolFinishSent = fr == "tool_calls"
		}
		return out
	}

	// finishSeen 本层是否已向客户端写出过非空 finish_reason。与 upstreamDone 合起来判
	// 「这段流是不是被截断」：两者都没有 = 上游连接说到一半断了。
	finishSeen := false
	// errorSent 本流已向客户端写出过 error 帧（上游 error 透传 / 流内失败帧）：error 帧本身
	// 就是终态，流尾不得再补截断终态——客户端按最后一个终态判结果，「截断」会盖掉「失败」。
	errorSent := false
	setFinishSeen := func(ch map[string]any) {
		chs, ok := ch["choices"].([]any)
		if !ok || len(chs) == 0 {
			return
		}
		c0, ok := chs[0].(map[string]any)
		if !ok {
			return
		}
		if fr, ok := c0["finish_reason"].(string); ok && fr != "" {
			finishSeen = true
		}
	}

	// writeFrame 把 payload 按规范白名单重建后以 data: 帧写出并 flush。
	// 只要**成功转发了一帧**就计数（bug #12）：非 JSON 的 data 帧（心跳/纯文本兼容
	// 形态）此前不计数，若整条流都是这种帧，客户端明明收到了内容，这里仍判空流 →
	// 补写 "empty upstream stream" 错误帧 + 返回 errEmptyStream，handler 记 502 假失败。
	// 声明与赋值分开：粘帧拆分需要递归调用本帧处理（见下方 issue #197 分支）。
	var writeFrame func(string) (int, error)
	writeFrame = func(payload string) (int, error) {
		var obj map[string]any
		if json.Unmarshal([]byte(payload), &obj) == nil {
			// 正常路径也要记终态（审查 D7）：此前 `finishSeen` 只在 repairFrame 循环里
			// 被置位，而「上游给了 finish_reason 但不发 data: [DONE]」是**常见形态**
			// （本文件另一处注释自述）。于是流尾的截断兜底条件 `!upstreamDone &&
			// !finishSeen` 成立，在正常终态之后再补一帧 finish_reason=length ——
			// 客户端按最后一个终态判成「被截断」。
			setFinishSeen(obj)
		} else {
			// 粘帧（issue #197）：上游偶发把两个 chunk 塞进同一个 data 行，形如
			// `data: {a} {b}`。按 SSE 规范客户端会把整行当一份文本解析，直接失败在
			// 「第二个对象」上（Unexpected non-whitespace character after JSON），
			// 整轮对话作废，而报错在读侧，看不出是上游粘帧。这里拆成多个对象逐个
			// 走常规路径。
			if parts := SplitConcatenatedJSON(payload); len(parts) > 1 {
				log.Printf("WARN: [upstream] data 帧内含 %d 个 JSON 对象（上游粘帧）→ 拆成独立帧透传，首个 %.120q",
					len(parts), truncate(parts[0], 120))
				n := 0
				for _, part := range parts {
					c, werr := writeFrame(part)
					if werr != nil {
						return n, werr
					}
					n += c
				}
				return n, nil
			}
			// 非 JSON 帧：原样降级写出，**计一次有效转发**（已成功交给客户端）。
			// 按内容帧处理：上游确实吐了东西，不该被当成静默回合。
			// 留一行 WARN：以 { / [ 开头却解析失败的帧此前是静默透传，线上查不到。
			if looksLikeJSON(payload) {
				log.Printf("WARN: [upstream] data 帧不是合法 JSON → 原样透传 %.160q", truncate(payload, 160))
			}
			if werr := emit(payload, true); werr != nil {
				return 0, werr
			}
			return 1, nil
		}
		// 上游错误帧透传（error-passthrough）：带 error 键的帧**原样写出**，不走
		// normalizeFrame 白名单——白名单会剥掉 error 字段，客户端就看不到上游
		// code/msg/requestId。error.message 即上游原文（如 6004 限流、审核拦截），
		// 计入有效帧（避免误判空流补写 "empty upstream stream"）。
		// 同样要求「键存在且值非 nil」（bug B3）："error":null 是正常 chunk。
		if e, hasErr := obj["error"]; hasErr && e != nil {
			errorSent = true
			// 旁路通知（账号处置用）：原始 payload 交给观察者，透传字节不变。
			if o.onErrorFrame != nil {
				o.onErrorFrame(payload)
			}
			if werr := writeRaw(payload); werr != nil {
				return 0, werr
			}
			return 1, nil
		}
		// 流内失败帧（HTTP 200 内嵌 {code,msg}，无 choices 无 error）：如实透出为
		// error 帧并走观察者，别让策略拦截被记成「上游干净地结束了」。
		// writeRaw → emitForce：先刷出已扣的前导帧（保序）、并把本轮标记为「有内容」，
		// 否则收尾的静默回合判定会把这个失败当成「模型没说话」再重发一遍。
		if code, msg, ok := StreamErrorFrame(obj); ok {
			log.Printf("WARN: [upstream] 流内失败帧（HTTP 200 内嵌）code=%d msg=%q → 如实透出为 error 帧", code, msg)
			errorSent = true
			if o.onErrorFrame != nil {
				o.onErrorFrame(payload)
			}
			if werr := writeRaw(streamErrorPayload(code, msg, payload)); werr != nil {
				return 0, werr
			}
			return 1, nil
		}
		for _, ch := range repairFrame(obj) {
			// 合成帧失败不要回落整帧原文（报告 #9）：传空 fallback 表示跳过该帧。
			if werr := writeChunk(ch, ""); werr != nil {
				return 0, werr
			}
			setFinishSeen(ch)
		}
		return 1, nil
	}

	br = bufio.NewReaderSize(r, 64*1024)
	validFrames := 0
	// dataPending 多行 data: 的累积缓冲。
	//
	// SSE 规范允许一个事件的多行 data: 用 \n 拼成一条消息（JSON 美化输出/长行折行时
	// 上游会这么发）。此前每读到一行 data: 就当独立帧处理 —— 一条多行 JSON 会被拆成
	// N 个碎片，每个都不是合法 JSON，writeFrame 走「非 JSON 原样降级」分支逐条写出，
	// 客户端按帧解析全部失败。
	//
	// 判定方式：先看这行本身是不是完整 JSON（绝大多数上游单行发送，走这条快路，
	// 行为与改动前逐字一致）；不是才攒起来，等后续行拼出合法 JSON 再一次性写出。
	// 攒到上限仍未成 JSON 就原样刷出（绝不吞字节）。
	var dataPending []string
	const dataPendingMax = 64
	// 名字带 DataLines：同函数作用域里已有一个 flushPending（DSML 修复的原始字节缓冲），
	// 两者语义不同，别合并。
	flushDataLines := func() error {
		if len(dataPending) == 0 {
			return nil
		}
		joined := strings.Join(dataPending, "\n")
		dataPending = dataPending[:0]
		n, werr := writeFrame(joined)
		validFrames += n
		return werr
	}
	// readErr 上游读错误（非 EOF）：流中途被掐。记下来走统一收尾，绝不裸 return。
	var readErr error
	// upstreamDone 上游是否显式发过 data: [DONE]（正常收尾）。与 finishSeen 一起判截断。
	var upstreamDone bool
	// 首帧心跳（见 headkeepalive.go）：本账号上游已回 200、首帧还没到的空窗里由**本协程**
	// 按节拍写注释帧；辅助协程只替它读下一行（一问一答），没有第二个协程碰 ResponseWriter。
	// 首个 data 帧一到就停手，之后直接读。
	var hb *headHeartbeat
	hbDead := false
	headOpen := true
	if o.headKeepalive > 0 {
		hb = newHeadHeartbeat(br, o.headKeepalive)
		defer hb.stop()
	}
	// heartbeat 写一条注释帧；返回 false = 客户端已断开。
	//
	// 审查 W1-05：返回值会一路传到 headHeartbeat.readLine，让等待上游首帧的协程
	// 立刻收手（此前只置 hbDead，等待仍在继续）。
	heartbeat := func() bool {
		if hbDead {
			return false
		}
		if _, werr := io.WriteString(w, ": keepalive\n\n"); werr != nil {
			hbDead = true
			return false
		}
		committed = true // 头已随这次写发出（审查 D6）
		// 只能直接 Flush：辅助协程此刻可能正在读 br，flushIfDrained 会去碰 br。
		if fl != nil {
			fl.Flush()
		}
		return true
	}
readLoop:
	for {
		var line string
		var err error
		if hb != nil && headOpen {
			line, err = hb.readLine(heartbeat)
		} else {
			// 审查 W4-U1-02 / F-11：同 Aggregate —— 流式路径的 ReadString 同样
			// 没有行长上限，一条无换行超长行可吃满内存。超限时返回
			// errSSELineTooLong，落到下方 readErr 分支：补 error 帧 + [DONE]
			// 收尾并包成 errUpstreamRead，客户端能明确看到「上游发了畸形帧」，
			// 而不是拿到一条被静默截断的流。
			line, err = readLineLimited(br, MaxSSELineBytes)
		}
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(trimmed, "data:"):
			headOpen = false // 首帧已到：否决窗口关闭，之后直接读
			// "data:" 后的空格可选（SSE 规范）。[DONE] 统一在循环结束后写出。
			payload := strings.TrimPrefix(strings.TrimPrefix(trimmed, "data:"), " ")
			if strings.TrimSpace(payload) == "[DONE]" {
				// 上游显式结束：停止读取，DONE 之后的任何数据（含垃圾帧）一律不再透传。
				if werr := flushDataLines(); werr != nil {
					return werr
				}
				upstreamDone = true
				break readLoop
			}
			// 已在攒多行：拼上继续等，拼成合法 JSON 就整体写出。
			if len(dataPending) > 0 {
				dataPending = append(dataPending, payload)
				if json.Valid([]byte(strings.Join(dataPending, "\n"))) || len(dataPending) >= dataPendingMax {
					if werr := flushDataLines(); werr != nil {
						return werr
					}
				}
				if err != nil {
					if err == io.EOF {
						break readLoop
					}
					readErr = err
					break readLoop
				}
				continue
			}
			// 单行就是完整 JSON（绝大多数上游）：立即写出，行为与改动前一致。
			if json.Valid([]byte(payload)) {
				n, werr := writeFrame(payload)
				validFrames += n
				if werr != nil {
					return werr
				}
			} else {
				// 不是完整 JSON：可能是多行 data 的第一段，先攒着。
				dataPending = append(dataPending, payload)
			}
		case trimmed != "":
			// 先把攒着的多行 data 刷出，保证与注释行的先后顺序。
			if werr := flushDataLines(); werr != nil {
				return werr
			}
			// 注意：注释/心跳行（": ping"）**不计**有效帧 —— 心跳不是内容。
			// 整条流只有心跳时按空流处理（补 error 帧 + 502）是刻意行为，
			// TestStreamEmptyFramesCase/只有注释行 钉住了这一点：客户端拿到一堆
			// ping 却没有任何 data 帧，若报「成功」反而更误导。
			// 注释/其他行：原样透传，并**补回帧分隔空行**。
			//
			// 本函数吞掉上游的分隔空行、自产 "\n\n" 只覆盖 data 帧；注释行只写单行的话，
			// 会与下一个 "data: " 帧粘成 ": heartbeat\ndata: ..." —— 下游按 "\n\n" 切帧后
			// 整块没有 "data: " 前缀，直接丢弃。实测 GLM 的工具调用首帧（携带 id+name）
			// 正是被这样吞掉的：调用整个消失、completed 的 output 变 null。
			if isSSEComment(trimmed) {
				// 注释/心跳：独立成帧（合法 SSE，且「只有心跳 = 空流」是既有契约）。
				if _, werr := io.WriteString(w, line); werr != nil {
					return clientWriteErr(werr)
				}
				if _, werr := io.WriteString(w, "\n"); werr != nil {
					return clientWriteErr(werr)
				}
				wroteAny = true
				committed = true
			} else {
				// event: / id: / retry: —— 与随后的 data 行同属一个事件，先缓冲（审查 D2）。
				//
				// 审查 W1-03：这里有**两个上限**。这些行只追加、只在 writeMeta 清空，
				// 上游只要连发 event:/id: 而不发 data，缓冲就无上限增长（单行 8MB，
				// 万行 80GB；Go OOM 是进程级）。超限时先把已缓冲的行刷成一个事件帧
				// 再追加本行 —— 字节不丢，只是拆成多个事件。
				if len(sseMeta) > 0 && (len(sseMeta) >= sseMetaMaxLines ||
					sseMetaBytes+len(trimmed)+1 > sseMetaMaxBytes) {
					if werr := writeMeta(true); werr != nil {
						return werr
					}
				}
				if len(trimmed)+1 > sseMetaMaxBytes {
					// 单行就吃掉整个预算：不缓冲，直接单独成帧写出（仍不吞字节）。
					if _, werr := io.WriteString(w, trimmed+"\n\n"); werr != nil {
						return clientWriteErr(werr)
					}
					committed = true
				} else {
					sseMeta = append(sseMeta, trimmed)
					sseMetaBytes += len(trimmed) + 1
				}
			}
			// 注释/心跳行同样只在缓冲读空时 flush（与 data 帧同一条理由：
			// 成批到达时逐行 flush 是纯系统调用开销）。
			flushIfDrained()
		}
		// 空行（帧分隔）吞掉：本函数自产 "\n\n"
		if err != nil {
			if err == io.EOF {
				break
			}
			// 上游中途断流（RST / unexpected EOF）：不能直接 return —— 那样客户端
			// 拿到的是没有 error 帧、没有 [DONE] 的悬挂流，而这个函数承诺「恰好一个
			// [DONE]」；handler 还会把错误当「客户端断连」把账号洗白。
			// 这里记下读错误、跳出循环，走下方统一的 error 帧 + [DONE] 收尾。
			readErr = err
			break
		}
	}
	// 审查 F-05 / W4-U1-04（P2）：**先刷出攒着的多行 data，再写任何终态/错误帧**。
	//
	// 缺陷：flushDataLines 原来在流尾最后（紧挨 [DONE]），而「补截断终态」与
	// 「empty upstream stream」错误帧都在它之前写。上游在一条多行 data 中途 EOF 时，
	// 客户端先收到 finish_reason=length（或 error 帧），**随后**又收到正文帧 ——
	// 「回合结束后还有内容」，严格客户端会直接丢弃后半段；validFrames==0 时更糟：
	// 空流错误帧先出、正文后出，等于自证「空流」又说有内容。
	// 终态帧必须永远是最后一帧，所以把这次刷新提到最前面。
	//
	// 顺带把「空流判定」也放到刷新之后：此前 validFrames==0 是在 pending 还没刷出时
	// 判的，一条合法的多行 data 会被误判成空流（502 upstream_parse）。
	if werr := flushDataLines(); werr != nil {
		return werr
	}
	// DeferredToolCall 参数修复的尾部收尾：上游只发 [DONE]/EOF、没给 finish_reason
	// 时，把已缓存的参数补成一帧再写 [DONE]/截断终态。已经发过 finish 的流不再补
	// ——补在终态之后会变成「回合结束后的工具参数」，客户端直接丢弃。
	// 只有 event:/id: 没有 data: 的流：元数据行也要送出去并结束事件（否则整段被吞）。
	if werr := writeMeta(true); werr != nil {
		return werr
	}
	if !finishSeen {
		for _, f := range toolRepair.Flush() {
			if werr := emitChunk(f, ""); werr != nil {
				return werr
			}
			validFrames++
		}
	}
	// 标记修复的尾部收尾：流结束时仍未判定的字节一律原文回吐（绝不吞字节，未闭合
	// 的块连起始标记一起交还）；若本流还原过调用、但上游从未给出收尾帧，补一帧
	// finish_reason: tool_calls，保证客户端不会把「工具调用回合」读成「模型只说了话」。
	if repair.Enabled() {
		if tail := repair.Flush(); tail != "" {
			tailObj := map[string]any{
				"object": "chat.completion.chunk",
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{"content": tail},
				}},
			}
			if werr := writeChunk(tailObj, ""); werr != nil {
				return werr
			}
			validFrames++
		}
		if synthIdx > 0 && !toolFinishSent {
			if werr := writeChunk(finishOnlyFrame(map[string]any{}, "tool_calls"), ""); werr != nil {
				return werr
			}
		}
	}
	// 截断兜底（上游 84a48d9）：上游既没给 finish_reason、也没发 data: [DONE] 就 EOF ——
	// 连接说到一半断了，不是正常收尾。此前这种流只补一个 [DONE]：chat 客户端看到
	// 「内容 + 结束」但 finish_reason 为空，responses 适配器更直接回 complete，Agent 侧
	// 表现就是「说到一半停了、也不报错」。补一帧 finish_reason=length（三边适配器已有
	// 映射：chat=length / responses=incomplete / messages=max_tokens），把决定权交回客户端。
	// 只在本层一个终态都没发过时补（否则两个 finish_reason，后一个会洗掉前一个）。
	if readErr == nil && !upstreamDone && !finishSeen && !toolFinishSent && !errorSent && validFrames > 0 {
		if werr := writeChunk(finishOnlyFrame(map[string]any{}, TruncationFinishReason), ""); werr != nil {
			return werr
		}
		log.Printf("WARN: [upstream] stream ended without [DONE] or finish_reason; emitting finish_reason=%s", TruncationFinishReason)
	}
	// 上游读错误（流中途断）：补一帧 error 再补 [DONE]。客户端因此能区分
	// 「说完了」与「说到一半上游断了」，不会把半截答案当完整答案。
	if readErr != nil {
		// 审查 W1-05：首帧心跳窗口内客户端断开（心跳写不出去）走**客户端写失败**口径。
		// 上游一个字节都没坏，不能按 errUpstreamRead 记账号故障；连接也已经没了，
		// 更不该再往里补 error 帧/[DONE]（写了只会再失败一次）。直接返回 errClientWrite，
		// handler 据此记 Interrupted + NoteSuccess，账号不被降权。
		if isHeadClientGone(readErr) {
			return clientWriteErr(readErr)
		}
		// 一个字节都没发就断：此时响应头还没发出（committed=false），**不写** error 帧与
		// [DONE]——那会把 200 钉死，白白放弃换号重试的机会。交给调用方决定：换号
		// 重试，或回一个正经的 502 JSON（见 ErrStreamBrokeBeforeFlush）。
		//
		// 判据是 committed 而不是 wroteAny（审查 D6）：心跳已经发过头之后断流，再走
		// 「换号重发」就是往已提交的 200 SSE 里塞 502 JSON。那种情况必须照常补 error 帧
		// + [DONE]，让客户端至少能正常收尾。
		if !committed {
			return fmt.Errorf("%w (%v)", ErrStreamBrokeBeforeFlush, readErr)
		}
		// 走 writeSSE 而不是 writeRaw（报告 #7）：writeRaw 内部会调
		// frameGatewayHint(hintFn, payload)，而这是**网关本地补写的故障帧**，
		// 不该带上游语义提示。此刻不出问题只因 FrameKind 对该 payload 恰好返回
		// ErrClient（无 hint），属"靠巧合正确"——与下面空流分支同一个坑，那里已改。
		_ = emitForce(`{"error":{"message":"upstream stream broke before completion","type":"upstream_error","code":"upstream_read_error"}}`)
	}
	// 空流（0 有效帧）：先写一帧 error（绕过 normalizeFrame 原样保留 error 字段），
	// 再补 [DONE] 保证客户端能正常收尾，并返回非 nil error 供调用方记录。
	// 网关本地空流兜底帧走 hintFn=nil 的直写路径：该形态未覆盖（不编造 hint），
	// 且 writeRaw 的 hintFn 闭包在空流路径下可能携带上一帧的上下文造成误配。
	if validFrames == 0 && readErr == nil {
		// 用 writeSSE 而不是 writeRaw（bug B12）：上面注释明确要求"走 hintFn=nil 的
		// 直写路径"，而 writeRaw 内部会调 frameGatewayHint(hintFn, payload) ——
		// 当前 FrameKind 判 ErrClient 恰好不给 hint，属"靠巧合正确"；一旦 hint.go
		// 给 ErrClient 加了兜底文案，本地故障帧就会带上误导性的上游语义提示。
		_ = emitForce(`{"error":{"message":"empty upstream stream","type":"upstream_error","code":"upstream_parse"}}`)
	}
	// 扣住的帧一直没等到内容：模型既没说话也没调工具就收尾（issue #44 静默回合）。
	// 此刻客户端一个字节都没收到，调用方可以换号 / 改参数重发 —— 对客户端完全透明。
	// 不重发也不会丢东西：调用方下次会用「不扣帧」的方式重放，帧照旧透传。
	if hold && !meaningful && !wroteAny && readErr == nil && validFrames > 0 {
		return errSilentEmptyTurn
	}
	// 多行 data 已在流尾最前面刷出（审查 F-05 / W4-U1-04），此处不再重复刷新。
	// 兜底：走到这里说明「扣住的帧要保留」（静默判定没命中，例如客户端已收到心跳行
	// 导致 wroteAny=true）。必须先把 pending 刷出去，否则 role/finish 帧会被 [DONE]
	// 顶掉，客户端拿到一条没有 role、没有 finish_reason 的残流。
	if werr := flushPending(); werr != nil {
		return werr
	}
	// 占位符碎片兜底：流结束时仍没凑成完整占位符的尾巴也要吐出去（绝不吞字节）。
	// rstDraining 让这些帧不再进还原器（否则未闭合的 "{{" 尾巴会被重新扣住）。
	if rst != nil {
		rstDraining = true
		for _, frame := range rst.drain() {
			if werr := writeChunk(frame, ""); werr != nil {
				return werr
			}
		}
		rstDraining = false
	}
	// 保证恰好写一个 [DONE]（上游漏发时兜底补上）。
	if _, err := io.WriteString(w, "data: [DONE]\n\n"); err != nil {
		return clientWriteErr(err)
	}
	if fl != nil {
		fl.Flush()
	}
	// 读错误优先（bug #12）：上游刚开流就 RST（0 有效帧 + 读错误）时，此前先返回
	// errEmptyStream，handler 记成 "empty upstream stream (200+0 frames)"，与真正的
	// "上游 200 但空流"混在一起，排障时分不清是上游没吐数据还是连接被打断。
	if readErr != nil {
		return fmt.Errorf("%w: %v", errUpstreamRead, readErr)
	}
	if validFrames == 0 {
		return errEmptyStream
	}
	return nil
}

// frameGatewayHint 取 error 帧的 gateway_hint（hintFn 缺失/异常返回空串 → 不附加）。
func frameGatewayHint(hintFn func(string) string, payload string) string {
	if hintFn == nil {
		return ""
	}
	// panic 隔离：hint 判定是补充功能，任何实现缺陷不得击穿流透传主路径。
	defer func() { _ = recover() }()
	return strings.TrimSpace(hintFn(payload))
}

// attachHintToErrorFrame 在 error 帧的 error 对象上附加 gateway_hint 字段。
// message/code/requestId 等既有键原样保留（只加不改）；非 JSON / 无 error 对象 →
// payload 原样返回（宁可不加 hint 也不破坏原文透传）。
func attachHintToErrorFrame(payload, hint string) string {
	var obj map[string]any
	if json.Unmarshal([]byte(payload), &obj) != nil {
		return payload
	}
	e, ok := obj["error"].(map[string]any)
	if !ok {
		return payload
	}
	e["gateway_hint"] = hint
	out, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return string(out)
}

// takeFinishReason 取出并删除所有 choice 的 finish_reason，返回第一个非空值。
// 标记修复把一帧拆成多帧时需要它：finish_reason 必须落在工具调用帧之后，否则
// 客户端在读到调用之前就认为回合结束了。
func takeFinishReason(obj map[string]any) string {
	fr := ""
	chs, _ := obj["choices"].([]any)
	for _, ci := range chs {
		c, _ := ci.(map[string]any)
		if c == nil {
			continue
		}
		if v, ok := c["finish_reason"].(string); ok && v != "" && fr == "" {
			fr = v
		}
		delete(c, "finish_reason")
	}
	return fr
}

// rewriteFinishReason 把 choice 上「已有且为 stop」的 finish_reason 改写成 want。
// 本来就没有 finish_reason 的中间帧一律不动（绝不凭空造收尾），已有其他值
// （length / content_filter 等）时也不动——那些收尾语义更需要被客户端看到。
// 返回是否发生了改写。
func rewriteFinishReason(obj map[string]any, want string) bool {
	changed := false
	chs, _ := obj["choices"].([]any)
	for _, ci := range chs {
		c, _ := ci.(map[string]any)
		if c == nil {
			continue
		}
		if v, ok := c["finish_reason"].(string); ok && v == "stop" {
			c["finish_reason"] = want
			changed = true
		}
	}
	return changed
}

// markupCallFrame 以 src 帧为模板，构造一帧只带单个 delta.tool_calls 的 chunk。
// id 不在这里写：交给 writeChunk 的 id 续传逻辑补齐（src 帧先写出，firstID 已就位）。
func markupCallFrame(src map[string]any, idx int, call MarkupCall) map[string]any {
	frame := map[string]any{
		"object": "chat.completion.chunk",
		"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{
				"tool_calls": markupToolCalls([]MarkupCall{call}, idx),
			},
		}},
	}
	for _, k := range []string{"created", "model"} {
		if v, ok := src[k]; ok && v != nil {
			frame[k] = v
		}
	}
	return frame
}

// finishOnlyFrame 构造一帧只带 finish_reason 的收尾 chunk（空 delta）。
func finishOnlyFrame(src map[string]any, finish string) map[string]any {
	frame := map[string]any{
		"object": "chat.completion.chunk",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": finish,
		}},
	}
	for _, k := range []string{"created", "model"} {
		if v, ok := src[k]; ok && v != nil {
			frame[k] = v
		}
	}
	return frame
}

// isSSEComment 判断一行是否是 SSE 注释（以 ":" 开头）。注释是合法的事件帧（心跳），
// 与 event:/id:/retry: 这类帧内元数据行不同：后者必须与 data 行同帧（审查 D2）。
func isSSEComment(trimmed string) bool {
	return strings.HasPrefix(trimmed, ":")
}
