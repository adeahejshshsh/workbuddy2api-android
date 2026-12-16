// continue.go 截断自动续写：同一账号同一模型，把多段上游流拼成一条客户端可见的连续 SSE。
//
// 背景：上游对单次响应有硬上限（实测 cn:deepseek-v4.1-flash = 32000 输出 token，
// 请求显式 50000 也被夹回 32000）。Codex 这类客户端不带输出限额，写大文件/长分析
// 在 32000 处被截：旧行为是报 incomplete 让客户端自己重试（"ERROR: Reconnecting"），
// 客户端重发几乎不带前段输出（≈重新生成）。
//
// 这里在帧级把截断点接上：某段以 finish_reason=length 结束、且本段是纯文本/推理输出
// （无工具调用分片）、客户端未带显式输出限额时，用同一账号同一模型补发
// 「已输出内容作 assistant + 续写指令」的请求（线上实测：模型从中断处无缝接续），
// 其帧直接接进同一条流；终端帧被吞、usage 跨段合并、客户端只看到一次连续输出。
//
// ponytail: 只续文本/推理段。工具参数被截断（半个 JSON）不续——拼接残缺 JSON 比
// 不续更糟，且上游管线本就丢弃残缺 tool_calls；命中该形态只记日志（等真实分布
// 决定要不要做 V2 的「剩余参数改写」）。每请求段数上限见 maxContinueSegments，
// 真正的闸门是累计输出 token（见 continueTotalCapRatio）。
//
// 续写段接缝的客户端可见性：思考在正文尚未开始时照常外泄（续着同一个 reasoning
// item 喂，见 frame()），消掉「续写段纯思考期零事件」的静默——Codex 的 provider
// 配置带 stream_idle_timeout_ms，静默超时判 responseStreamDisconnected 掐线
// （线上实测续写段静默约 122s 后客户端断开、请求记 interrupted）。正文已开始后
// 的思考仍剥离，残余空帧按 keepaliveEvery 补 SSE 注释帧（纯喂活、无语义）。
package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// noLimitContinueSegments 客户端没带输出限额时单请求最多上游段数（1 段原生 + 最多 2 次续写）。
// 这类请求（Codex 等）每段都能写到上游的单段上限（实测 32000），段数本身就是开销闸门：
// 3 段 ≈ 3×32000 输出。累计输出上限（outputCap）不管它们——按档位下限算的上限（如 low
// 档 4096×4=16384）比一段还小，会让「不带限额的长文」一次都续不了。
const noLimitContinueSegments = 3

// maxContinueSegments 客户端带了限额、但属于可续写例外（见 canContinue）时的段数硬上限
// （1 段原生 + 最多 7 次续写）。这类请求每段只有几千 token，真正管住开销的是 outputCap；
// 这里只是防「续写自己也在截断」时无限套娃。
const maxContinueSegments = 8

// defaultContinueTotalCap 带限额、但限额不可解析且没有档位下限时累计输出 token 的兜底上限。
const defaultContinueTotalCap = 32768

// continueTotalCapRatio 带限额续写时的累计输出上限 = 单段有效额度 × 这个系数，
// 单段有效额度 = max(客户端限额, 档位下限)。
//
// 为什么按 token 而不是按段数管：固定 3 段时，低档位（下限 4096）每段只有 ~4096
// 正文，写到第 3 段就撞上限收工——线上实测 effort=low + max_tokens=1024 写
// 「3000 字以上」的文档，3 段合计正文 9414 token 处还是半句（finish=length，尾
// 巴停在「### 5.3 …- 正常请求」）。同样的段数在高档位（下限 8192）够用，说明
// 该管的是「一共准写多少」，不是「允许问上游几次」。
// 取客户端限额与下限的较大者：额度 ≥32k 的「长文」请求每段本身就有 32k，只按下限算的
// 上限（low 档 16384）连一段都装不下，「≥32k 照常续写」就成了空话。
const continueTotalCapRatio = 4

// continueThinkingShare 思考占「本段输出」的比例达到这个值，就认为这次截断是
// 思考吃光同一份额度造成的，而不是客户端要的长度。
//
// 背景（2026-11-07 本机实测，cn:deepseek-v4.1-flash）：上游把思考与正文算在同一个
// max_tokens 里，没有独立思考上限。客户端给 8192、网关补 effort=max 时：
//
//	effort=max  → completion=8192 think=7612 正文≈580 token → finish=length（截断）
//	effort=high → completion=5794 think=3060 正文≈2734 token → finish=stop（完整）
//
// 即「思考吃掉 93% 预算，回答只剩半句」。此时客户端的限额语义（只要这么多）已经被
// 思考消费掉了，它真正想要的那份回答并没有得到——续写才是尊重意图，不续则是把
// 「预算被思考偷走」伪装成「客户端让它停」。
//
// 阈值 0.5 的依据：正常推理档下思考占比中位数 ~0.4（同日 43256 条样本），而触到
// length 的样本占比普遍 >0.85。取 0.5 既不会把「客户端真的要短回答」误判成需要续写，
// 又能覆盖思考失控的那一批。
const continueThinkingShare = 0.5

// continueNudge 续写指令：线上实测该措辞能让模型从断点无缝接续（不重头、不道歉）。
const continueNudge = "你上一条回复因达到输出长度上限被截断。请从中断处继续输出剩余内容；不要重复已输出过的部分，不要道歉或解释，直接继续。"

// internalNudgePrefix 给「网关自己塞进去的续写指令」打标记，但不暴露网关项目名。
// 角色仍是 user——上游 chat API 只接受这个形状——但模型能把它与真实用户输入区分开。
// 此前各条 nudge 把【wb2api 网关自动续写·非用户消息】写死在字符串里，等于把项目名
// 透给上游；统一由 internalNudgeText 加前缀（上游 2e2358c 的做法）。
const internalNudgePrefix = "【内部续写指令·非用户输入】"

func internalNudgeText(nudge string) string {
	return internalNudgePrefix + nudge
}

// keepaliveEvery 客户端可见静默的最大间隔：超时就向流里补一条 SSE 注释帧
// （": keepalive"），只喂活连接不带语义。≤0 = 每条被吞帧都补（测试确定性用）。
var keepaliveEvery = 10 * time.Second

// continueReader 读上游 SSE 并做帧级续写拼接。它在 stats/StreamHint 之下、
// 上游 body 之上：上层看到的永远是「一条完整且恰好一个终态」的流。
// 非流式（Aggregate）路径不接线——截断语义由 starved.go 的救援与
// handler 的既有聚合逻辑负责。
type continueReader struct {
	ctx      context.Context
	up       *upstream.Client
	acct     *auth.Auth
	body     []byte // 已发往上游的原始请求体（续写时在其 messages 后追加）
	clientIP string
	meta     upstream.ChatMeta

	cur io.ReadCloser
	br  *bufio.Reader
	out []byte // 已生成待输出字节

	seg      int   // 当前段序号（0 起）
	limitSet bool  // 客户端显式带了输出限额：尊重之，不续写
	limit    int64 // 该限额的值（0 = 没带或不可解析）

	finish   string   // 本段 finish_reason（续写时每段重置）
	tail     []string // finish 之后的帧：续写时丢弃，降级时原样回放
	text     strings.Builder
	reason   strings.Builder
	toolSeen bool
	errSeen  bool
	id       string

	blindRetried bool

	// pseudo 伪流式模式：断流不再同账号盲重试、不再补 length 终态，
	// 而是把 upstream.ErrStreamCut 交给上层换号（此时客户端只收到注释帧）。
	pseudo bool
	cutErr error // 断流盲重试已用（每请求一次；见 canContinue）

	starvedTried bool // 空截断救援已用（每请求一次；见 tryStarvedRetry）

	// narrationTries 预告式收尾的救援续写已用次数（上限 narrationMaxRescues；
	// 见 tryNarrationRetry）。上限 2 而不是 1：长正文的模型常常连写两段预告
	// （"我先说明结论，然后我将开始修改…"，再停一次），只给一次机会等于第二段
	// 又回到客户端手上——issue #245 的真实形态。总量仍由 outputCap 兜底。
	narrationTries int

	// narrationTextAt 最近一次预告句救援发出时的正文长度：续写段一个字都没写出来时
	// 不再发第二次（请求体与上次一字不差，只是再付一次整段上下文的钱）。
	narrationTextAt int

	// toolOnlyTried 安全续写（只采纳工具调用）已用（每请求一次；见 tryToolOnlyRescue）。
	toolOnlyTried bool
	// toolOnlyRescue 该功能的总开关（features.tool_only_rescue，缺省关闭）。
	// 由 handler 在构造后写入：默认零值 = 关，避免「正常收尾」被判成截断。
	toolOnlyRescue bool

	// browserHold buffers a possible leading ::browser-complete directive until
	// the brace closes or the prefix is disproved.
	browserHold string
	// browserCompleteSeen reports a complete standalone directive was consumed.
	browserCompleteSeen bool
	// browserCompleteTried limits the special continuation to one attempt.
	browserCompleteTried bool
	// browserIncomplete reports a partial candidate was flushed verbatim; other
	// narration/tool-only rescues must not reinterpret that text.
	browserIncomplete bool
	// toolOnly 当前段处于「只采纳工具调用」模式：帧全部改道 toolOnlyFrame，裁决前客户端什么都收不到。
	toolOnly bool
	// toolOnlyFailed 当前 toolOnly 段出现过 error 帧 / 流内失败帧 / 非法帧（整段回滚）。
	toolOnlyFailed bool
	// toolCallBuf toolOnly 段暂存的工具调用帧与终态帧（已剥掉正文/思考/usage），采纳时按序补发。
	// 否则 settleToolOnly 里按原顺序补发（见那里的说明）。
	toolCallBuf []string
	// toolCallNames/toolCallArgs 按 index 累积续写段的工具调用（name 与 arguments 都
	// 分片到达），用于与请求体历史里上一次执行的调用做同名同参比较。
	toolCallNames map[int]string
	toolCallArgs  map[int]string
	// origFinish/origTail 首段的终态帧：续写段没给工具调用时原样回放。
	origFinish string
	origTail   []string

	lastClientAt time.Time // 上次客户端可见输出/keepalive 的时刻（静默节流）

	// emitted 是否已向下游交出过**数据帧**。在这之前 StreamHint 的首帧否决窗口还开着：
	// 一条注释行就会把 200 提交掉，之后这次尝试的首帧若是 error 帧就换不了号，只能
	// 「200 + error 帧」收尾。所以保活注释只在 emitted 之后补（见 maybeKeepalive）；
	// 这之前的等待（例如首段零输出时的空截断救援）完全靠首帧心跳（server.head_keepalive）
	// 喂活连接，配成 0 时那段等待客户端一个字节都收不到——这是有意的取舍。
	emitted bool

	// segSawDone 当前段是否以 [DONE] 收尾：换段失败时按它决定收尾形态。
	segSawDone bool

	// pending 在途的换段请求（见 openSegmentAsync）。非 nil 时 Read() 不再读旧段，
	// 而是轮询它并在等待期间补 keepalive——换段是一次完整的上游 POST，同步等待会让
	// 客户端在整个 TTFB（3~30s）里零字节，触发流式 idle 超时。
	pending *pendingSeg

	// openCtx 换段请求用的 context：客户端请求 context 的子 context，Close 时取消——
	// 客户端断开后在途请求立即放手，不必等请求 context 结束。
	openCtx  context.Context
	stopOpen context.CancelFunc

	// readErr 本段结束时的读错误（nil = 上游 [DONE] 正常收尾）。用于区分「上游
	// 断流」与「客户端先断开」——两者的 err 都是非 nil，但归因完全不同：后者是
	// 人走了，不是上游故障，报成「疑似上游断流」会把排障引向错误方向。
	readErr error

	usage map[string]any // 跨段累计 usage（数字叶子求和）

	// 本段 usage 快照（每段重置）：判断「预算被思考吃光」只能看当前段——
	// 跨段累计值在第二段会把第一段的思考也算进来，比率就失真了。
	segCompletion float64
	segThink      float64

	// budgetFloor 本轮生效档位对应的输出预算下限（upstream.MinOutputBudget）。
	// 续写/救援段的 max_tokens 至少是它：那些段从原始 body 重建、又常关掉思考，
	// 拿不到首段被抬过的额度，否则会继续用客户端那个装不下正文的小额度。
	budgetFloor int64

	// continueCapped 本请求因累计输出到顶而停止续写（用于日志与终态归因）。
	continueCapped bool

	// switchable 惰性求值的「本请求能不能关思考」（见 thinkingSwitchable）；0 = 未求值。
	// clientThinkingOff 客户端请求体自己写了 thinking.type=disabled（同一次解析）。
	switchable        int8
	clientThinkingOff bool

	// wrote 本请求是否已经向客户端写出过任何字节（含 keepalive 注释帧）。
	// 只有「一个字节都没写」时，读错误才继续向上冒（见 endSegment 末尾）：
	// 那个形态对客户端完全不可见，handler 还能换号重试；一旦写过字节就改不了
	// 状态码，错误只能就地降级成截断终态。
	wrote bool

	// pendingErr 待冒给上层的读错误（每请求至多一次，见 endSegment）。
	pendingErr error

	// billed 已结束各段 usage 的纯求和（记账口径）。续写、盲重试、各类救援每段都是一次单独计费的
	// 上游调用，prompt 也是每段各算一次；客户端看到的 usage（见 mergeUsage）为了不虚报上下文
	// 占用只取末段 prompt，记到账号 / 用量 / 预算上的必须是这一份。segUsage 当前段的 usage。
	billed   map[string]any
	segUsage map[string]any
	// narrationOff features.narration_enabled=false：整条预告式收尾救援不发起（issue #273）。
	// 生产路径在 handler 建 reader 时按 livecfg 快照赋值；零值 = 开启。
	narrationOff bool

	// rescueWhy 本轮被挡掉的救援判据（枚举码，见 rescue_trace.go）：默认不记录，
	// 只在 WB2A_RESCUE_TRACE=1 时有值。每轮在 decideNext 开头清空。
	rescueWhy []string

	done bool
}

func newContinueReader(ctx context.Context, up *upstream.Client, acct *auth.Auth, body []byte, clientIP string, meta upstream.ChatMeta, rc io.ReadCloser) *continueReader {
	return newContinueReaderWithFloor(ctx, up, acct, body, clientIP, meta, rc, 0)
}

// newContinueReaderWithFloor 同上，另外带上「本轮生效档位对应的输出预算下限」。
// 续写/救援段用它补 max_tokens：那些段是从原始 body 重建的，不会继承首段被抬过的额度
// （见 upstream.MinOutputBudget 的说明，线上实测救援段只拿到客户端原本的小额度）。
func newContinueReaderWithFloor(ctx context.Context, up *upstream.Client, acct *auth.Auth, body []byte, clientIP string, meta upstream.ChatMeta, rc io.ReadCloser, budgetFloor int64) *continueReader {
	if ctx == nil {
		ctx = context.Background() // context.WithCancel(nil) 会 panic，与 ChatStreamContext 的兜底口径一致
	}
	r := &continueReader{ctx: ctx, up: up, acct: acct, body: body, clientIP: clientIP, meta: meta, cur: rc,
		lastClientAt: time.Now(), budgetFloor: budgetFloor}
	r.br = bufio.NewReaderSize(rc, 64*1024)
	r.limitSet, r.limit = bodyOutputLimit(body)
	// 换段请求自己的 context：Close 取消它，在途请求立刻放手（见 Close）。
	r.openCtx, r.stopOpen = context.WithCancel(ctx)
	return r
}

// label 日志标签（昵称走加锁读取器：面板同步昵称会并发改写该字段）。
func (r *continueReader) label() string {
	return logfmt.Label(r.acct.UID, r.acct.NicknameValue())
}

// clientLimitLongAnswer 客户端额度达到这个数时按「要长文」处理，而不是「只要这么短」。
//
// 实测（global:deepseek-v4.1-flash-sg，同一句「数到 20000」）：max_tokens=32000 在
// completion=32000 整处 finish=length、正文停在半句；同一提示词不带额度能写 60660
// token 自然收尾。即上游是「给多少切多少」，不是有 32000 硬上限——这一档额度不代表
// 客户端只要这么短，只是它随手给的上限。
const clientLimitLongAnswer int64 = 32000

// bodyOutputLimit 请求体显式带的输出限额（任一别名，取第一个有效值）与「是否带了」。
// 带限额 = 客户端有意只要这么多（如 Claude 客户端必带 max_tokens），截断是它的预期
// 语义，不续写；但额度 ≥ clientLimitLongAnswer 时按「要长文」处理（见 canContinue）。
// 解析失败按「有限额」处理（不续），宁可少续不可续错。
func bodyOutputLimit(body []byte) (bool, int64) {
	var obj map[string]any
	if json.Unmarshal(body, &obj) != nil {
		return true, 0
	}
	for _, k := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		v, ok := obj[k]
		if !ok || v == nil {
			continue
		}
		if f, ok := v.(float64); ok && f > 0 {
			return true, int64(f)
		}
		return true, 0
	}
	return false, 0
}

// bodyHasOutputLimit 请求体是否显式带输出限额（见 bodyOutputLimit）。
func bodyHasOutputLimit(body []byte) bool {
	has, _ := bodyOutputLimit(body)
	return has
}

// usageRequested 上游是否被要求发末帧 usage：PrepareBody 缺省补 {include_usage: true}，
// 只有客户端显式带 false 时才没有。缺 usage 要判「流被剪断」必须先过这一关。
func usageRequested(body []byte) bool {
	var obj struct {
		StreamOptions *struct {
			IncludeUsage *bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if json.Unmarshal(body, &obj) != nil || obj.StreamOptions == nil || obj.StreamOptions.IncludeUsage == nil {
		return true
	}
	return *obj.StreamOptions.IncludeUsage
}

func (r *continueReader) Read(p []byte) (int, error) {
	for len(r.out) == 0 && !r.done {
		r.step()
	}
	if len(r.out) > 0 {
		n := copy(p, r.out)
		r.out = r.out[n:]
		return n, nil
	}
	if r.pendingErr != nil {
		err := r.pendingErr
		r.pendingErr = nil
		return 0, err
	}
	if r.cutErr != nil {
		return 0, r.cutErr
	}
	return 0, io.EOF
}

// Close 关闭当前段 body（续写切换时已关旧段；abandon 场景由 handler defer 兜底）。
//
// 有在途的换段请求时取消它，迟到的响应体由一个短命协程收走关掉：客户端空闲超时断开、
// StreamHint 写保活失败返回时，正是带着在途请求走到这里。不收的话发起协程会一直卡到
// 请求 context 结束，响应若恰好在这时到达，body 连同连接一直没人关。
func (r *continueReader) Close() error {
	if r.stopOpen != nil {
		r.stopOpen()
	}
	if ps := r.pending; ps != nil {
		r.pending = nil
		go func() {
			if res := <-ps.ch; res.rc != nil {
				res.rc.Close()
			}
		}()
	}
	if r.cur != nil {
		return r.cur.Close()
	}
	return nil
}

// step 处理当前段的一行。与 upstream.StreamHint 的行约定保持一致：
// `data: [DONE]` 段结束；`data: <payload>` 帧；其他非空行原样透传；空行吞掉
// （帧分隔由本层自产 "\n\n"）。
func (r *continueReader) step() {
	// 换段请求在途：先轮询它（顺带补 keepalive），拿到之前不读旧段。
	if r.pending != nil {
		r.pollPending()
		return
	}
	line, err := r.br.ReadString('\n')
	trimmed := strings.TrimRight(line, "\r\n")
	switch {
	case strings.HasPrefix(trimmed, "data: [DONE]"):
		r.endSegment(true)
		return
	case strings.HasPrefix(trimmed, "data: "):
		r.frame(strings.TrimPrefix(trimmed, "data: "))
	case trimmed != "":
		// 注释/心跳等非 data 行原样透传。必须**补一个空行**恢复帧边界：
		// 上游的 ": heartbeat\n" 后面跟着的是下一帧的 "data: ..."（本层吞掉了
		// 上游的分隔空行），不补的话 Responses/Messages 适配器按 "\n\n" 切帧
		// 会拿到 ": heartbeat\ndata: {...}" 粘连帧——没有 "data: " 前缀整帧
		// 被丢，恰好吞掉紧随其后的那个 content/tool_calls 增量（实测 GLM 的
		// 工具调用首帧带 id+name，被吞后整个调用消失、output 变 null）。
		r.out = append(r.out, line...)
		r.out = append(r.out, '\n')
		r.wrote = true
	}
	if err != nil {
		r.readErr = err // 含 io.EOF 与读错误：交给 endSegment 归因并决定续/降级/结束
		r.endSegment(false)
	}
}

// frame 处理一个 data 帧：解析状态（正文/推理/工具/usage），决定透传、吞掉或入 tail。
func (r *continueReader) frame(payload string) {
	// 「只采纳工具调用」段在裁决前一个字节都不给客户端：整段改道，不走下面的常规路径
	// （常规路径会透传 error 帧、非法 JSON，以及工具分片之后的正文）。
	if r.toolOnly {
		r.toolOnlyFrame(payload)
		return
	}
	var obj map[string]any
	if json.Unmarshal([]byte(payload), &obj) != nil {
		// 粘帧（issue #197，见 upstream/sse_frame_split.go）：拆开逐份走本函数，每份都记状态、
		// 各自成帧。原样透传的话，粘在里面的 error / finish_reason / usage 都记不到，续写层
		// 会把这一段当成「无 finish 断流」去续写。
		if parts := upstream.SplitConcatenatedJSON(payload); len(parts) > 1 {
			for _, p := range parts {
				r.frame(p)
			}
			return
		}
		// 非法 JSON：原样透传（不解析状态，防抖）
		r.emit(payload)
		return
	}
	if _, hasErr := obj["error"]; hasErr {
		r.errSeen = true
		r.emit(payload)
		return
	}
	// 同型的「流内失败帧」：上游把安全策略拦截这类失败塞在顶层 {code,msg,displayMsg}、
	// 无 choices、无 error。若不认它，这帧会走完常规路径后什么都不命中（errSeen 不置位）
	// —— 于是 (a) 日志把它记成「段无 finish 结束（疑似上游断流）」，(b) 续写段还会白跑
	// 一次盲重试去撞同一个已被拦的账号。按显式失败处理：如实透传 + 终止续写。
	if code, msg, ok := upstream.StreamErrorFrame(obj); ok {
		log.Printf("WARN: [continue] acct=%s 流内失败帧 code=%d msg=%q → 按显式失败终止（不续写）",
			r.label(), code, msg)
		r.errSeen = true
		r.emit(payload)
		return
	}
	if id, ok := obj["id"].(string); ok && id != "" && r.id == "" {
		r.id = id
	}
	// usage 帧：消费入账（跨段合计），原始帧剥掉 usage 后再走常规路径——
	// 避免 usage 双发（本层末尾会合成一条总计帧），同时兼容与 finish/delta
	// 同帧的「bundled usage」形态（剥掉后内容照常透传）。
	hasUsage := false
	if u, ok := obj["usage"].(map[string]any); ok {
		r.mergeUsage(u)
		r.noteSegmentUsage(u)
		hasUsage = true
	}
	deltaNonEmpty := false
	hiddenContentOnly := false
	rebuilt := false
	if chs, ok := obj["choices"].([]any); ok && len(chs) > 0 {
		if c, ok := chs[0].(map[string]any); ok {
			if d, ok := c["delta"].(map[string]any); ok {
				// 「只采纳工具调用」阶段的正文/思考增量：既不给客户端，也不进本地累积
				// （否则后续续写前缀里会混进被丢弃的内容）。
				if s, ok := d["reasoning_content"].(string); ok && s != "" {
					r.reason.WriteString(s)
					// 续写段思考的接缝策略（两个子情形）：
					//   - 正文尚未开始（r.text==0）：照常外泄。此时 responses 侧的
					//     reasoning item 还开着，续写思考只是往同一个 item 里续 delta，
					//     零协议风险；同时消掉「续写段纯思考期客户端零事件」的静默——
					//     codex 的 provider 带 stream_idle_timeout_ms，实测续写段静默
					//     约 122s 后客户端断开、请求记 interrupted（观测到的截断全是
					//     text=0B 的纯思考段，正是这条路径）。
					//   - 正文已开始（message item 开着）：剥离（照旧）。此时再喂思考
					//     responses 侧会开第二个 reasoning item，codex 后续文本 delta
					//     全报 "OutputTextDelta without active item"（实测 1.2 万条）。
					if r.seg > 0 && r.text.Len() > 0 {
						delete(d, "reasoning_content")
						rebuilt = true
					}
					deltaNonEmpty = true
				}
				if s, ok := d["content"].(string); ok && s != "" {
					visible, hidden := r.filterBrowserContent(s)
					r.text.WriteString(s)
					if hidden {
						hiddenContentOnly = visible == ""
						if hiddenContentOnly {
							delete(d, "content")
						} else {
							d["content"] = visible
						}
						rebuilt = true
					}
					if visible != "" {
						deltaNonEmpty = true
					}
				}
				if tcs, ok := d["tool_calls"].([]any); ok && len(tcs) > 0 {
					r.toolSeen = true
					deltaNonEmpty = true
				}
			}
			if fr, ok := c["finish_reason"].(string); ok && fr != "" {
				r.finish = fr
			}
		}
	}
	if hasUsage {
		delete(obj, "usage")
		rebuilt = true
	}
	if rebuilt {
		if raw, err := json.Marshal(obj); err == nil {
			payload = string(raw)
		}
	}
	// 空帧（各字段皆空的 no-op 帧、且非终态）→ 吞掉；这是残余的静默源，
	// 按需补 keepalive（chat 路径注释帧直达；codex 路径的续写思考帧已改为
	// 直通，见上面 reasoning 分支，不再走这里）。
	if r.seg > 0 && !deltaNonEmpty && r.finish == "" {
		r.maybeKeepalive()
		return
	}
	if r.finish != "" {
		// finish 已见：后续帧全部入 tail（续写成功则丢弃；否则原样回放）。
		r.tail = append(r.tail, payload)
		return
	}
	if hasUsage && !deltaNonEmpty {
		return // 纯 usage 帧（已入账）：不再下发
	}
	if hiddenContentOnly && !deltaNonEmpty && r.finish == "" {
		r.maybeKeepalive()
		return
	}
	r.emit(payload)
}

// noteSegmentUsage 记下当前段的 usage 快照（每段重置），供 starvedByThinking 判
// 「这一段的额度是不是被思考吃掉了」。上游两个字段都给过同一数值：
// 顶层 completion_thinking_tokens 与 completion_tokens_details.reasoning_tokens。
func (r *continueReader) noteSegmentUsage(u map[string]any) {
	if v, ok := u["completion_tokens"].(float64); ok {
		r.segCompletion = v
	}
	if v, ok := u["completion_thinking_tokens"].(float64); ok {
		r.segThink = v
		return
	}
	if d, ok := u["completion_tokens_details"].(map[string]any); ok {
		if v, ok := d["reasoning_tokens"].(float64); ok {
			r.segThink = v
		}
	}
}

// starvedByThinking 本段是否「思考吃掉预算」：思考 token 占本段输出 ≥
// continueThinkingShare，**且已经写出正文**。判据只看本段（见 segCompletion 注释）。
//
// 为什么要正文非空：纯思考、零正文的形态由 tryStarvedRetry 的「关思考重发」处理，
// 那条路径把预算从思考手里拿回来重写一遍；而这里若也放行，续写请求的 assistant
// 前缀是「空 content + 一堆 reasoning_content」，模型只会接着想，既写不出答案
// 又白烧一次额度（线上 starved 救援后仍零正文的那批就是这种）。
func (r *continueReader) starvedByThinking() bool {
	if r.text.Len() == 0 {
		return false
	}
	if r.segCompletion <= 0 || r.segThink <= 0 {
		return false
	}
	return r.segThink >= continueThinkingShare*r.segCompletion
}

// budgetWasRaised 网关是否在出站时把客户端额度抬到过下限（即真正生效的上限是网关选的数）。
//
// 用途：抬过额度时，真正生效的上限是网关选的数，不是客户端意图——被它切断就该续写，
// 否则只是把断点从客户端的 1024 挪到 8192，长回答照样停在半句。
//
// 必须与出站抬额度（upstream.ensureMinOutputBudget）同口径：探活级额度（< minStarvedBudget）
// 与客户端自己关了思考的请求出站时不会被抬，这里也不能当成「抬过」——下限只按生效档位算，
// 看不到这两条，单比大小会把「客户端关思考、只要 2048」误判成网关的上限。
func (r *continueReader) budgetWasRaised() bool {
	if r.budgetFloor <= 0 || r.limit < minStarvedBudget || r.limit >= r.budgetFloor {
		return false
	}
	r.parseThinking()
	return !r.clientThinkingOff
}

// thinkingSwitchable 本请求的思考关不关得掉：客户端自己带了 thinking 对象（上游认它的开关），
// 或模型在「可关思考」名单里（与 continuationBodyWithNudge / starvedRetryBody 同口径）。
func (r *continueReader) thinkingSwitchable() bool {
	r.parseThinking()
	return r.switchable > 0
}

// parseThinking 从客户端请求体取思考相关的两件事；只在带限额续写的判定里用到，解析一次。
func (r *continueReader) parseThinking() {
	if r.switchable != 0 {
		return
	}
	r.switchable = -1
	var obj struct {
		Model    string         `json:"model"`
		Thinking map[string]any `json:"thinking"`
	}
	if json.Unmarshal(r.body, &obj) != nil {
		return
	}
	if obj.Thinking != nil || upstream.ThinkingSwitchSupported(obj.Model) {
		r.switchable = 1
	}
	t, _ := obj.Thinking["type"].(string)
	r.clientThinkingOff = strings.EqualFold(strings.TrimSpace(t), "disabled")
}

// billedUsage 本请求各段 usage 的纯求和（记账口径，见 billed 字段），含还没结束的当前段；
// 没有任何 usage 时为 nil。
func (r *continueReader) billedUsage() map[string]any {
	if r.segUsage == nil {
		return r.billed
	}
	return sumUsage(sumUsage(nil, r.billed), r.segUsage)
}

// sumUsage 把 u 的数字叶子逐项加进 acc 并返回（acc 为 nil 时新建，不改 u）。
func sumUsage(acc, u map[string]any) map[string]any {
	if acc == nil {
		acc = map[string]any{}
	}
	if u != nil {
		sumInto(acc, u)
	}
	return acc
}

// flushSegUsage 段结束：把本段 usage 计入记账合计 billed 并清空。必须在任何换段之前调用。
func (r *continueReader) flushSegUsage() {
	if r.segUsage != nil {
		r.billed = sumUsage(r.billed, r.segUsage)
		r.segUsage = nil
	}
}

func (r *continueReader) emit(payload string) {
	r.emitted = true
	r.lastClientAt = time.Now()
	r.wrote = true
	r.out = append(r.out, "data: "...)
	r.out = append(r.out, payload...)
	r.out = append(r.out, '\n', '\n')
}

// maybeKeepalive 被吞帧到达时调用：距上次客户端可见输出超过 keepaliveEvery 就
// 补一条 SSE 注释帧。注释行（":" 开头）是 SSE 规范的 no-op——StreamHint 原样
// 透传并 flush，responsesWriter 与 chat 类客户端的解析器都忽略它；唯一作用是
// 让连接保持「有数据流动」，防流静默超时掐线。
//
// 下游还没收到任何数据帧时不补（见 emitted）：那条注释会把 200 提交掉，首帧否决
// 窗口随即关闭——救援段首帧报错时就换不了号了。
func (r *continueReader) maybeKeepalive() {
	if !r.emitted || (keepaliveEvery > 0 && time.Since(r.lastClientAt) < keepaliveEvery) {
		return
	}
	r.out = append(r.out, ": keepalive\n\n"...)
	r.lastClientAt = time.Now()
	r.wrote = true
}

// pendingSeg 一次「换段」上游请求的在途状态。
type pendingSeg struct {
	ch      chan segOpenResult
	sawDone bool // 触发换段的那一段是否以 [DONE] 收尾（失败收尾时要原样使用）
	next    int  // 换段失败后从决策链的哪一条接着判（见 decideNext）
	onOK    func(io.ReadCloser)
	onFail  func(status int, err error)
}

type segOpenResult struct {
	rc     io.ReadCloser
	status int
	err    error
}

// openSegmentAsync 异步发起换段请求（续写 / 救援 / 盲重试共用）。
//
// 为什么必须异步：ChatStreamContext 是一次完整的上游 POST（十万级 prompt 的 prefill
// 常 3~15s，慢时 30s+）。同步调用会把 Read() 卡在这段窗口里，客户端一个字节都收不
// 到——流式客户端有 idle 超时，静默到阈值就主动断开，用户看到的就是「说到一半突然
// 中断」。Trae 那种单段直通没有这个窗口，同一客户端在两边表现不同，这也是原因之一。
//
// rule 是发起这次换段的那一条（switchStarved 等）：失败时从它的下一条接着判。
// 返回 false 表示已有在途请求（不应发生，调用方按原路径继续）。
func (r *continueReader) openSegmentAsync(rule int, body []byte, onOK func(io.ReadCloser), onFail func(int, error)) bool {
	if r.pending != nil {
		return false
	}
	ps := &pendingSeg{ch: make(chan segOpenResult, 1), sawDone: r.segSawDone, next: rule + 1, onOK: onOK, onFail: onFail}
	r.pending = ps
	go func() {
		// W2-04：这个 goroutine 不是 net/http 起的，Go 不会替它 recover——一次
		// panic（nil client、上游响应解析越界……）会直接 fatal error 带走整个进程，
		// 所有在途 SSE 一起断。与 admin_tasks.go:85 / videos.go:401 / client.go:1468
		// 同口径：先兜 panic，再把失败折成 segOpenResult，让 pollPending 走既有的
		// onFail + decideNext 收尾（而不是把连接永久挂在 r.pending 上）。
		sent := false
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("ERR: [continue] 换段请求 panic 已恢复: %v", rec)
				if !sent {
					ps.ch <- segOpenResult{err: fmt.Errorf("segment open panic: %v", rec)}
				}
			}
		}()
		rc, status, _, err := r.up.ChatStreamContext(r.openCtx, r.acct, body, r.clientIP, r.meta)
		sent = true
		ps.ch <- segOpenResult{rc: rc, status: status, err: err}
	}()
	return true
}

// pollPending 轮询在途的换段请求：
//   - 拿到且成功 → 交给 onOK 安装新段（调用方随后继续读）；
//   - 拿到但失败 → onFail 记日志，从决策链的下一条接着判（与同步发起时一致，见 decideNext）；
//   - 还没拿到 → 按需补一条 ": keepalive" 注释帧，让客户端看到数据流动。
//
// 轮询间隔取 keepaliveEvery，但不超过 1s：间隔就是「保活的粒度」，也决定换段结果最多
// 被推迟多久发现（通道一有值 select 立刻返回，所以这只是等待期的节拍）。
func (r *continueReader) pollPending() bool {
	ps := r.pending
	if ps == nil {
		return false
	}
	wait := keepaliveEvery
	if wait <= 0 || wait > time.Second {
		wait = time.Second
	}
	select {
	case res := <-ps.ch:
		r.pending = nil
		if res.err == nil && res.status < 400 && res.rc != nil {
			ps.onOK(res.rc)
			return true
		}
		if res.rc != nil {
			res.rc.Close()
		}
		ps.onFail(res.status, res.err)
		r.decideNext(ps.sawDone, ps.next)
		return true
	case <-time.After(wait):
		r.maybeKeepalive()
		return false
	}
}

// endSegment 一段结束（DONE 或 EOF/读错误）时的决策：
// 能续 → 换段继续读；否则回放 tail + 合成 usage 总计 + 结束。
func (r *continueReader) endSegment(sawDone bool) {
	if r.done {
		return
	}
	r.segSawDone = sawDone
	if r.cur != nil {
		r.cur.Close()
	}
	// A candidate that was cut before its closing brace must be returned to the
	// client verbatim; otherwise the filtering layer would swallow normal text.
	r.flushBrowserHold()
	// 本段 usage 计入记账合计：必须在任何换段（救援、续写、盲重试）之前。
	r.flushSegUsage()
	// 安全续写段的裁决：拿到工具调用就采纳（继续正常收尾），否则回滚到首段终态。
	r.settleToolOnly(sawDone)
	r.decideNext(sawDone, switchStarved)
}

// 段结束后的换段决策链，按优先级排列（decideNext 依次判）。
const (
	switchStarved         = iota // 空截断救援（tryStarvedRetry）
	switchBrowserComplete        // 浏览器完成控制标记误收尾
	switchToolOnly               // 安全续写（tryToolOnlyRescue）
	switchNarration              // 预告式收尾救援（tryNarrationRetry）
	switchContinue               // length 截断续写 / 断流盲重试（canContinue）
)

// decideNext 从第 from 条开始依次判换段，命中就异步发起；都不命中就收尾。
//
// 换段请求失败时从失败那一条的下一条接着判（见 pollPending）：与同步发起时「这条返回
// false 就落到下一条」一致——例如无限额请求的空截断救援失败后，仍可走一次续写。已经
// 发起过的规则各自记了用过（starvedTried / toolOnlyTried / narrationTries），不会重复。
func (r *continueReader) decideNext(sawDone bool, from int) {
	// 原因码按「一轮」收集：换段失败后 pollPending 会带着 from=下一条重入这里，
	// 前面几条已经判过（失败回调里另有日志），清空免得把两轮的码混进同一行。
	r.rescueWhy = r.rescueWhy[:0]
	if from <= switchStarved && r.tryStarvedRetry() {
		return
	}
	// 浏览器控制标记不是最终答案：不把它透给客户端，补发一次真正的续写。
	if from <= switchBrowserComplete && r.tryBrowserCompleteRescue() {
		return
	}
	// 安全续写（只采纳工具调用）：模型刚看完工具结果却只写一句就收尾。
	if from <= switchToolOnly && r.tryToolOnlyRescue() {
		return
	}
	// 预告式收尾（finish=stop + 正文停在「……：」上 + 工具类请求）：续写剩余内容。
	// 必须排在 canContinue 之前判断，但两者互斥（后者要求 finish=length 或断流）。
	if from <= switchNarration && r.tryNarrationRetry() {
		return
	}
	if from > switchContinue {
		// 续写请求本身失败：降级为截断终态（日志已在失败回调里记过）。
	} else if r.canContinue(sawDone) {
		// 必须是「断流盲重试」还是「length 截断续写」（r.finish 在续写成功后被重置）。
		blind := !sawDone && r.finish == ""
		body, err := r.continuationBody()
		if err == nil {
			// 异步换段：等待期内客户端只会收到 keepalive，不会出现整段静默。
			if r.openSegmentAsync(switchContinue, body, func(rc io.ReadCloser) {
				r.seg++
				if blind {
					r.blindRetried = true
				}
				r.cur, r.br = rc, bufio.NewReaderSize(rc, 64*1024)
				blindNote := ""
				if blind {
					blindNote = " (断流盲重试)"
				}
				starvedNote := ""
				if r.limitSet && r.starvedByThinking() {
					starvedNote = fmt.Sprintf(" (思考吃光预算 think=%d/%d，关思考续写)", int(r.segThink), int(r.segCompletion))
				} else if r.budgetWasRaised() {
					starvedNote = fmt.Sprintf(" (额度已被网关抬到下限 %d，续接被该上限切断的正文)", r.budgetFloor)
				}
				log.Printf("[continue] seg=%d model=%s text=%dB reason=%dB%s%s -> 续写",
					r.seg, logModel(bareModelOf(r.body)), r.text.Len(), r.reason.Len(), blindNote, starvedNote)
				r.finish, r.tail = "", nil
				// 本段 usage 快照归零：下一段的思考/正文构成要重新测（见 segCompletion）。
				r.segCompletion, r.segThink = 0, 0
			}, func(status int, terr error) {
				log.Printf("WARN: [continue] acct=%s seg=%d 续写失败（status=%d err=%v）→ 降级为截断终态",
					r.label(), r.seg+1, status, terr)
			}) {
				return
			}
		} else {
			log.Printf("WARN: [continue] acct=%s 续写请求体构造失败: %v",
				r.label(), err)
		}
	} else if r.continueCapped {
		// 撞的是网关自己的累计输出上限，不是上游故障——写清楚，免得排障时
		// 把它当成「又在半句处断了」。
		log.Printf("INFO: [continue] acct=%s 累计输出 %d token 已达上限 %d → 停止续写，按截断收尾",
			r.label(), int(r.totalOutput()), int(r.outputCap()))
	}
	// 一条都没救成：把各道闸门记下的枚举码打一行（默认关闭，见 rescue_trace.go）。
	r.logRescueSkip()
	r.finishStream(sawDone)
}

// finishStream 收尾：断流降级 → 回放 tail → 合成跨段合计 usage → [DONE] → 标记完成。
// 从 endSegment 拆出来的原因：换段请求改成异步之后，失败路径（pollPending 里）也要走
// 同一段收尾，两份实现迟早漂移。
func (r *continueReader) finishStream(sawDone bool) {
	if r.done {
		return
	}
	// 段在没有任何 finish 的情况下以 EOF/读错误结束：疑似上游断流（正常收尾都带
	// finish_reason）。客户端此前会看到「被标 completed 的中途截断」——这里把
	// 本层早就知道的事实落到客户端可见的协议字段里（本文件开头那条契约：上层看到
	// 的永远是「一条完整且恰好一个终态」的流；此前只记日志、没落帧）。
	// 伪流式：断流不补 length 终态、不回放 tail，直接把 ErrStreamCut 交给上层换号。
	// 已读到的内容都进了聚合体（客户端一个内容字节都没收到），这里丢掉的只是这次尝试。
	if r.pseudo && r.cutNoFinish(sawDone) {
		if r.clientGone() {
			r.done = true
			return
		}
		r.cutErr = upstream.ErrStreamCut
		r.done = true
		return
	}
	if r.cutNoFinish(sawDone) {
		// 归因分流：读错误是「客户端先断开」时，上游只是被动跟着断——报成「疑似
		// 上游断流」会把排障引向错误方向（实测就踩过：189s 那条被当成上游故障，
		// 实际是客户端 189s 后放弃、上游随之 cancel）。客户端断开也不补截断终态：
		// 连接已经没人读了，补帧没意义。真正的上游断流才降级为截断终态。
		if r.clientGone() {
			log.Printf("INFO: [continue] acct=%s 客户端先断开，段随之结束（非上游故障，不补截断终态）",
				r.label())
		} else {
			log.Printf("WARN: [continue] acct=%s 段无 finish 结束（疑似上游断流，按截断终态降级）",
				r.label())
			// 有真实输出才补终态：零输出段不能补——否则 StreamHint 的 validEvents 从 0
			// 变 1，空流本该收敛的 502 观测会被伪装成「有内容的 200」。
			if r.text.Len() > 0 || r.reason.Len() > 0 || r.toolSeen {
				r.emitTruncationTerminal()
			}
		}
	}
	// 不续/续写失败：回放 tail（含 finish/末端帧，客户端行为与未接线时一致），
	// 再补一条跨段合计 usage，最后 EOF（[DONE] 由 StreamHint 统一写出，恰好一条）。
	for _, f := range r.tail {
		r.emit(f)
	}
	r.tail = nil
	if r.usage != nil {
		// 空 choices 的纯 usage 帧：带上一个空 delta 的 choice（严格客户端见 [] 判整轮失败）。
		// 不带 finish_reason——空值也像个终态，会污染按该字段计收尾的客户端与日志。
		raw, _ := json.Marshal(map[string]any{"id": r.id, "object": "chat.completion.chunk",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}}},
			"usage":   r.usage})
		r.emit(string(raw))
	}
	// 末段上游显式发了 [DONE]（正常收尾）就把它交给下游：StreamHint 只在「没见到 [DONE] 也
	// 没见到终态」时补截断终态。中间各段的 [DONE] 照旧吞掉（续写接缝），唯独末段这一条是
	// 「上游说完了」的事实——吞掉它，下游会把每条「没带 finish_reason 的正常流」都当成断流。
	if sawDone {
		r.out = append(r.out, "data: [DONE]\n\n"...)
	}
	// 救援效果的可观测性：本次命中的是「预告句收尾」时，记录续写后到底拿到了什么。
	// 没有这行就分不清「救回来是工具调用（回合继续）」和「只是多打了一段正文」。
	if r.narrationTries > 0 {
		log.Printf("[narration] acct=%s 结果：共 %d 段，工具调用=%v，正文合计=%dB",
			r.label(), r.seg+1, r.toolSeen, r.text.Len())
	}
	r.done = true
	// 读错误冒泡（本仓特有，上游没有这条）：一个字节都没写出去时，这次尝试对客户端
	// 完全不可见——上层（StreamHint 的首帧否决 / handler 的换号）还能拿真实错误去
	// 换号重试，比在这里伪装成「正常结束的空流」有用得多。写过字节则只能就地降级。
	if r.pendingErr == nil && r.readErr != nil && !errors.Is(r.readErr, io.EOF) && !r.wrote {
		r.pendingErr = r.readErr
	}
}

// clientGone 报告本段结束是否由「客户端先断开」引起：只看客户端自己的请求 ctx。
//
// 不能看读错误是不是 context.Canceled：上游空闲看门狗（upstream/idle.go）静默超时
// 时 cancel 的是派生的上游请求 ctx，读错误同样是 context canceled，可客户端还在等——
// 那是上游断流，该按截断降级、照常盲重试。客户端真断开时 r.ctx 必然已取消，单看它就够。
func (r *continueReader) clientGone() bool {
	return r.ctx != nil && r.ctx.Err() != nil
}

// cutNoFinish 本段是否「没有任何正常收尾就结束」（上游断流）：既没给 finish_reason、
// 也没发 data: [DONE]，且不是流内 error 帧（那是上游明说失败，客户端已收到 error 帧，
// 不能再补一条截断终态与之矛盾）。三处共用同一判据：续写资格、终态降级、WARN 日志。
func (r *continueReader) cutNoFinish(sawDone bool) bool {
	return !sawDone && r.finish == "" && !r.errSeen
}

// emitTruncationTerminal 补一条截断终态帧（finish_reason=length）。
//
// 本层是三条适配器（chat / responses / messages）共用的唯一接缝，所以补在这一处就能
// 让三边同时如实标截断——它们各自早已把 length 映射正确（responses →
// response.incomplete + max_output_tokens，messages → stop_reason=max_tokens），此前
// 缺的只是「这段没正常收尾」这个事实没被说出来。若在三个适配器各写一份，既重复又
// 迟早漂移。取值口径见 upstream.TruncationFinishReason。
//
// 位置：必须在 tail 回放之后、usage 帧之前（OpenAI 惯例：终态帧在前，纯 usage 帧收尾）。
// 断流分支下 tail 必为空（tail 只在见到 finish 后填充），故顺序天然正确。
func (r *continueReader) emitTruncationTerminal() {
	raw, err := json.Marshal(map[string]any{
		"id":     r.id,
		"object": "chat.completion.chunk",
		"model":  bareModelOf(r.body),
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": upstream.TruncationFinishReason,
		}},
	})
	if err == nil {
		r.emit(string(raw))
	}
}

// totalOutput 累计输出 token（跨段求和；mergeUsage 已按段累加 completion_tokens）。
// 段内还没有 usage 时按 0 算——续写资格主要看 finish=length，不靠这个数。
func (r *continueReader) totalOutput() float64 {
	if f, ok := r.usage["completion_tokens"].(float64); ok {
		return f
	}
	return 0
}

// atSegmentCap 本请求的上游段数是否已用完（无限额请求 noLimitContinueSegments，带限额的
// 续写例外 maxContinueSegments）。续写、盲重试与各类救援共用这一个判据。
func (r *continueReader) atSegmentCap() bool {
	if !r.limitSet {
		return r.seg >= noLimitContinueSegments-1
	}
	return r.seg >= maxContinueSegments-1
}

// outputCap 带限额请求的累计输出上限（token）= max(客户端限额, 档位下限) × continueTotalCapRatio，
// 两者都没有时兜底 defaultContinueTotalCap；无限额请求返回 0 = 不按 token 封顶（只看段数，
// 见 noLimitContinueSegments）。
func (r *continueReader) outputCap() float64 {
	if !r.limitSet {
		return 0
	}
	per := max(r.limit, r.budgetFloor)
	if per <= 0 {
		return defaultContinueTotalCap
	}
	return float64(per * continueTotalCapRatio)
}

// outputCapped 累计输出是否已达本请求上限（见 outputCap）。
func (r *continueReader) outputCapped() bool {
	c := r.outputCap()
	return c > 0 && r.totalOutput() >= c
}

// limitedButContinuable 客户端带了限额，但这次截断不代表它「只要这么多」，三种例外：
//  1. 额度 ≥ clientLimitLongAnswer：这一档额度只是随手给的上限（见该常量）；
//  2. 本段思考占了大头（starvedByThinking）：客户端要的那份回答没写出来；
//  3. 网关把额度抬到过下限（budgetWasRaised）：生效的上限是网关选的数，不是客户端意图。
//
// 2、3 的续写段要关掉思考才有意义；关不掉思考的模型（glm、hy3 等）续写段会拿同一份额度
// 把思考再烧一遍，几段合计还是半句，所以不续——零正文的形态交给 starved.go 的救援。
//
// 探活级额度（< minStarvedBudget，如官方客户端 max_tokens=1 的 key 探活）一律不续：出站时
// 它不会被抬，思考占比再高也只是一句探活，续写只会白付最多 7 次上游调用。
func (r *continueReader) limitedButContinuable() bool {
	if r.limit > 0 && r.limit < minStarvedBudget {
		return false
	}
	if r.limit >= clientLimitLongAnswer {
		return true
	}
	return (r.starvedByThinking() || r.budgetWasRaised()) && r.thinkingSwitchable()
}

// canContinue 续写资格判定（sawDone=false 表示 EOF/读错误收尾——只有显式
// finish_reason=length 才续，读错误不续，避免把故障流当截断流续错）。
func (r *continueReader) canContinue(sawDone bool) bool {
	switch {
	case r.atSegmentCap():
		return false
	case r.outputCapped():
		// 累计输出到顶：再续就是无节制地烧配额了。标出来，让终态归因能区分
		// 「撞网关自己的上限」与「上游断流」。
		r.continueCapped = true
		return false
	case r.clientGone():
		// 客户端已断连：ctx 取消后重试请求发不出去，只会白烧一次上游额度。
		// 实测就踩过（15:31:24 那条 seg=1 续写失败 context canceled）——门禁
		// 在发请求前就拦掉，别让日志里出现一次注定失败的续写。
		return false
	case r.errSeen:
		return false
	case r.limitSet && !r.limitedButContinuable():
		// 客户端显式带限额 = 它只要这么多，截断是预期语义（Claude 客户端必带
		// max_tokens，每回合 8192）。例外见 limitedButContinuable。
		return false
	case r.cutNoFinish(sawDone):
		if r.pseudo {
			// 伪流式：客户端只收到注释帧，换号比同账号盲重试更有价值
			// （同一账号再撞一次仍是断流）。交给上层按 ErrStreamCut 处理。
			return false
		}
		// 段无 finish 结束 = 上游偶发断流（线上实测：15 次续写里 1 次）。已产出内容时
		// 允许一次盲重试：重试请求体把已收内容作为 assistant 前缀，幂等不重复。
		// 主段同样给（此前只给 seg>0）——主段断流不是「请求本身失败」，它已经产出过
		// 输出，把它交给截断终态正是「Codex 每次莫名中断、要手动继续」的主因（线上
		// 实测 2 天内 27 次）。零输出段不给：没有可续的东西，且
		// 客户端已断连时 ctx 已取消、重试发不出去，不会白烧额度。
		// 含工具分片同样不给（与下面 length 分支同一条理由）：残缺 tool_calls 不进
		// 重试前缀，模型会重发一遍，客户端在同一块里拼两次参数 → 半截 JSON 变垃圾。
		return (r.seg > 0 || r.text.Len() > 0 || r.reason.Len() > 0) && !r.toolSeen && !r.blindRetried
	case r.finish != "length":
		return false
	case r.toolSeen:
		log.Printf("[continue] 跳过：本段含工具调用分片（参数可能残缺，拼接风险高）")
		return false
	case r.text.Len() == 0 && r.reason.Len() == 0:
		return false
	}
	return true
}

// continuationBody 构造续写请求：原请求 messages + assistant（已输出内容）+ 续写指令。
// 复用原请求其余全部字段（model/tools/采样参数等）；max_tokens 类字段已在
// canContinue 阶段排除。prepareBody/thinking/缓存键等由 ChatStreamContext 内部统一套用。
func (r *continueReader) continuationBody() ([]byte, error) {
	return r.continuationBodyWithNudge(continueNudge)
}

// continuationBodyWithNudge 同上，续写指令可替换（预告式收尾的救援用另一条指令，
// 见 narrationNudge：那条要说明「你停在一句预告上」，否则模型会以为已经说完）。
func (r *continueReader) continuationBodyWithNudge(nudge string) ([]byte, error) {
	var obj map[string]any
	if err := json.Unmarshal(r.body, &obj); err != nil {
		return nil, err
	}
	msgs, _ := obj["messages"].([]any)
	asst := map[string]any{"role": "assistant"}
	if t := r.text.String(); t != "" {
		asst["content"] = t
	} else {
		asst["content"] = ""
	}
	if rc := r.reason.String(); rc != "" {
		asst["reasoning_content"] = rc
	}
	msgs = append(msgs, asst, map[string]any{"role": "user", "content": internalNudgeText(nudge)})
	obj["messages"] = msgs
	// 续写段至少带上本轮档位的输出预算下限：这一层是从原始 body 重建的，拿不到首段
	// 被 upstream 抬过的 max_tokens（见 newContinueReaderWithFloor 的说明）。
	upstream.EnsureMinBudget(obj, r.budgetFloor)
	// 思考吃光预算的续写段：把思考关掉再续。否则续写段拿同一份 max_tokens、
	// 以同一思路再烧一遍思考，三个段合计还是只写出半句（实测每段正文 ~580 token）。
	// 关思考后整份额度留给正文，一次续写就能收尾（与 starved.go 的救援同一手法：
	// 不放大客户端额度，只把预算从思考手里拿回来）。
	// 额度被网关抬过（budgetWasRaised）同样关思考：这一档的思考本身就要吃掉大半
	// 额度，继续开着只会让第二段卡在同一个上限上。
	if r.limitSet && (r.starvedByThinking() || r.budgetWasRaised()) {
		model, _ := obj["model"].(string)
		if _, has := obj["thinking"].(map[string]any); has || upstream.ThinkingSwitchSupported(model) {
			obj["thinking"] = map[string]any{"type": "disabled"}
			// disabled 与 effort 不共存（thinking.go 的 disabled 分支要求两者不共存：
			// 上游对「关思考 + 指定档位」的语义未取证）。
			delete(obj, "reasoning_effort")
			delete(obj, "reasoningEffort")
		}
	}
	return json.Marshal(obj)
}

// mergeUsage 跨段合并 usage。输出/计费侧数字叶子求和（completion、credit 等
// 跨段真实累加）；prompt 侧取末段值——续写段的 prompt 天然包含整个上下文，
// 求和会把上下文重复计入 N 段倍，客户端按 usage 判断上下文占用时会被虚高
// 值误触发压缩（与真实上下文长度无关地提前全量压缩）。total_tokens 按
// 「末段 prompt + 累计 completion」重算，保持口径自洽。
func (r *continueReader) mergeUsage(u map[string]any) {
	r.usage = mergeUsageInto(r.usage, u)
	// 记账口径的段内合并与客户端可见的合计同一规则（段内多帧 usage 时与改动前记的一样），
	// 段结束时再按段求和进 billed（见 flushSegUsage）。
	r.segUsage = mergeUsageInto(r.segUsage, u)
}

// mergeUsageInto 把一个 usage 帧并入 dst 并返回（dst 为 nil 时新建）：prompt 侧取最新值，
// 其余数字叶子求和，total_tokens 按 prompt+completion 重算（口径见 mergeUsage）。
func mergeUsageInto(dst, u map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for k, v := range u {
		switch k {
		case "prompt_tokens", "prompt_cache_hit_tokens", "prompt_cache_miss_tokens", "prompt_tokens_details":
			dst[k] = v // 末段值
		case "total_tokens":
			// 先按末段留作兜底（段里没有 prompt_tokens 时不会重算），末尾统一
			// 按 prompt(末段)+completion(累计) 覆盖。
			dst[k] = v
		default:
			if f, ok := v.(float64); ok {
				if d, ok2 := dst[k].(float64); ok2 {
					dst[k] = d + f
					continue
				}
				dst[k] = f
				continue
			}
			if m, ok := v.(map[string]any); ok {
				if dm, ok2 := dst[k].(map[string]any); ok2 {
					sumInto(dm, m)
				} else {
					nm := map[string]any{}
					sumInto(nm, m)
					dst[k] = nm
				}
				continue
			}
			dst[k] = v
		}
	}
	if p, ok := dst["prompt_tokens"].(float64); ok {
		c, _ := dst["completion_tokens"].(float64)
		dst["total_tokens"] = p + c
	}
	return dst
}

func sumInto(dst, src map[string]any) {
	for k, v := range src {
		switch sv := v.(type) {
		case float64:
			if dv, ok := dst[k].(float64); ok {
				dst[k] = dv + sv
			} else {
				dst[k] = sv
			}
		case map[string]any:
			if dm, ok := dst[k].(map[string]any); ok {
				sumInto(dm, sv)
			} else {
				nm := map[string]any{}
				sumInto(nm, sv)
				dst[k] = nm
			}
		default:
			dst[k] = v
		}
	}
}

// bareModelOf 从请求体取裸模型名（续写日志与合成帧的 model 字段）。
// 请求体可能带 cn:/global: 路由前缀（handler 不提前改写，出站由 prepareBody 剥），
// 这里必须同样剥掉，否则客户端会在续写帧里看到前缀。
func bareModelOf(body []byte) string {
	var obj struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(bytes.TrimSpace(body), &obj) != nil {
		return "?"
	}
	_, bare := resolveModel(obj.Model)
	return bare
}
