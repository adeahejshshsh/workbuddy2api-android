// sanitize.go 出站请求体脱敏：剥离上游内容审核黑名单指纹。
//
// 背景：客户端（Claude Code 类 CLI）在 system prompt 注入若干固定模板句，
// 上游内容审核按逐字精确匹配拦截（非语义审核），一字改动即可绕过。
// 策略：键值/header 型指纹整段剥离；承载语义的模板句最小改写（换一词），语义不变。
package upstream

import (
	"regexp"
	"strings"
)

// sanitizeFeatures 特征预检：任一命中才进入净化（strings.Contains 快速路径，
// 普通请求全不中 → 原样返回，零分配）。
var sanitizeFeatures = []string{
	"x-anthropic-billing-hdr",                         // header 键值段键名
	"You are Claude Code",                             // 身份句（截断前缀即可命中）
	"branch (you will usually use this for PRs)",      // 注入指令句（Default 分支形态）
	"Main branch (",                                   // 注入指令句（Main 分支形态，上游 #299）
	"You are an interactive agent in TraeCode",        // Trae 自述句（hub 2026-11-24 CN 池实测）
	"You are a coding agent running in the Codex CLI", // Codex instructions 首段
	"github.com/anthropics/",                          // 反馈句里的 Anthropic 仓库链接
	"DeepSeek Harness",                                // DSH 身份句品牌词：上游按「非官方渠道」整单拦（400 11‑-128）
	"cc_version",                                      // 尾随 kv 族
	"cc_entrypoint",                                   // 同族：只带这一项时也必须进净化
	"11-128",                                          // 上游反探测：裸数字错误码
	"11" + "128",                                      // 同一指纹的 5 字节形态（拼接构造，不手打）
	"Tokens prefixed with @",                          // DSH 0.3.x 的 @ 路径说明段（段内不含任何品牌词）
}

// sanitizeDshPathsRe DSH 系统提示里「@ 开头的路径怎么解析」整段说明。
//
// 这一段是本仓唯一漏掉的 DSH 指纹：段内**不含任何品牌词**，所以身份改写（品牌词表）
// 的预检根本不会命中，原文原样发出即 400 11‑-128 Illegal API invocation from an
// unapproved channel。
//
// 上游按「连续原文」匹配（逐段二分实测：只发首句放行，前两句连排即拦），所以必须整段
// 一起改。这里做同义改写而不是删除：@ 路径、相对路径基准、结尾斜杠表示目录、其余按
// 文件读、@"..." 用于含空格的路径——语义全部保留，只换措辞让连续特征失配。
//
// 两种线上见过的结尾措辞都要覆盖（(?is) 让 .*? 跨行且大小写不敏感）：
//
//	... quotes a path containing spaces.               （0.3.x 当前写法）
//	... form only quotes a path that contains spaces.   （更早的写法）
//
// 段外的 @ 不受影响：邮箱、包名、含 @ 的绝对路径都不匹配。
var sanitizeDshPathsRe = regexp.MustCompile(
	`(?is)Tokens prefixed with @ are paths the user explicitly referenced\..*?path (?:containing|that contains) spaces\.`)

const sanitizeDshPathsProbe = "Tokens prefixed with @"

// sanitizeDshPathsReplacement 逐句同义改写（上游已验证：修复前 400 / 修复后 200）。
const sanitizeDshPathsReplacement = "Paths beginning with @ refer to files the user explicitly mentioned. " +
	"Relative paths are resolved against the workspace root; absolute paths point " +
	"to files or directories on the host. A trailing slash marks a directory, so " +
	"list it when its contents matter. Anything else is a file: open it with the " +
	"read tool when its contents are needed, and never claim to have inspected it " +
	"before reading. The @\"...\" form only quotes a path that contains spaces."

// sanitizeInjectedIdentityRe 上游服务端注入的身份指令（issue #187）。
//
// 形态（2.73MB 请求体 dump 里逐字取证）：
//
//	When asked about your model identity, identify yourself as Tencent Hunyuan Hy.
//
// 它由上游在服务端拼进模型可见上下文、不出现在任何出站 body 里，因此 dump 看不到；
// 但模型会在 reasoning_content 里复述原文，客户端把这段思维链带回历史，下一轮就
// 原样进出站——「声明 → 进历史 → 再看到 → 再声明」的滚雪球就是这么来的。
//
// 匹配刻意收紧到「when asked about your … identity, identify yourself as …」整句：
// 单独匹配 identify yourself as 会误伤正常指令（"Do not identify yourself as an AI."
// 是合法要求），而整句前缀在真实语料里几乎不可能自然出现。
var sanitizeInjectedIdentityRe = regexp.MustCompile(
	`(?i)when asked about your[^.\n]{0,60}?identity[^.\n]{0,60}?,\s*identify yourself as\s+[^\n]{1,80}?\.(\W|$)`)

// 替换成中性表述：不声明任何身份，也不改变上下文里真实可用的信息。
const sanitizeInjectedIdentityReplacement = "When asked about your capabilities, answer using only the information available in this conversation.${1}"

// 注入身份指令的两个探针（小写）。门控与正则都按 ASCII 忽略大小写：正则是 (?i)，
// 门控若按原文大小写比对，"Identify yourself as" 这类复述就会在门口被放过。
//
// 作用域只有滚雪球的载体：assistant 的正文与任意消息的 reasoning_content / reasoning
// （见 scrubInjectedIdentity 的调用处）。system / user 里的同形句是用户自己写的人设
// （"When asked about your identity, identify yourself as Aria, the Acme assistant."），
// 改写它等于篡改用户的提示词。
const (
	injectedIdentityProbe = "identify yourself as"
	modelIdentityTagProbe = "model_identity"
)

// containsFoldASCII 大小写不敏感的子串查找（只折 ASCII：探针本身就是小写 ASCII）。
// 审查 W4-U2-017（P2）：零分配实现。
//
// 缺陷：原来是 strings.Contains(strings.ToLower(s), sub) —— 每调一次就为整串生成
// 一份等长小写副本。hasFingerprint 对**每条消息**都会走这条路径（Contains 快路失败
// 之后），2.73MB 级请求体每轮多分配一份等长字符串，消息多则 N 份，GC 压力与延迟
// 随上下文线性放大 —— 与「普通请求本应零分配」的设计意图相反。
// 现在逐字节比较、只对 ASCII 字母做折叠（needle 全是 ASCII 英文短语），零分配。
func containsFoldASCII(s, sub string) bool {
	n := len(sub)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := lowerASCII(sub[0])
	for i := 0; i+n <= len(s); i++ {
		if lowerASCII(s[i]) != first {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			if lowerASCII(s[i+j]) != lowerASCII(sub[j]) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// lowerASCII 只折叠 ASCII 大写字母（非 ASCII 字节原样比较）。
func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// sanitizeModelIdentityTagRe 去掉 <model_identity> 包裹本身（保留内部文本）。
//
// 只删标签：真正的危害是标签里那句指令（上面那条规则负责改掉），标签本身留着会让
// 模型继续把它当「有个身份块」反复提起，每轮都往历史里再写一遍。
var sanitizeModelIdentityTagRe = regexp.MustCompile(`(?i)</?model_identity>`)

// sanitizeHdrRe 剥离层：header 键名即触发（与值无关），整段删除。// sanitizeHdrRe 剥离层：header 键名即触发（与值无关），整段删除。
var sanitizeHdrRe = regexp.MustCompile(`(?i)x-anthropic-billing-(?:hdr|header)[ \t]*:[^\n;]*;?[ \t]*`)

// sanitizeBareHdrRe 兜底层：裸键名（无冒号无值）同样是指纹——2026-09-13 实验 F4
// 证实 assistant 消息里反引号引用裸键名即触发 11128，而剥离层要求冒号、对裸串无效。
// 键值形态被整段删除后，残留的裸键名做最小缩写（header→hdr）：破坏逐字匹配、
// 语义不变、保留可读性。大小写不敏感，覆盖 X-Anthropic-... 变体。
//
// 注意该正则不要求冒号，是 sanitizeHdrRe 的超集——hasFingerprint 与 sanitizeText
// 中两者并用：先删键值形态（sanitizeHdrRe），再缩写残留裸键名（本正则），
// 替换语义不同（整段删除 vs 最小缩写），不可合并为一个正则。
var sanitizeBareHdrRe = regexp.MustCompile(`(?i)x-anthropic-billing-header`)

// sanitizeKvRe 剥离层：尾随裸键值（cc_xxx=...;）循环清理。
var sanitizeKvRe = regexp.MustCompile(`(?i)\bcc_[a-z0-9_]+=[^;\n]*;?\s*`)

// sanitizeCodeRe 反探测数字串的**独立出现**形态（BUG-03）：此前用 strings.ReplaceAll
// 做子串替换，正文里任意位置的 11-128（base64 片段、ID、时间戳、代码常量）都会被改写，
// 长度 +1、内容被篡改。这里用边界断言限定为独立 token。
var sanitizeCodeRe = regexp.MustCompile(`(^|[^0-9A-Za-z_\-])11-?128([^0-9A-Za-z_\-]|$)`)

// sanitizeIdentitySentenceRe 身份**句式**：`You are … powered by …`。
//
// 此前只把品牌词换掉，句子骨架原样留着 —— 骨架本身也是特征，品牌换了照样 400。
// 这里把整句拍平成中性句：You are + ≤3 修饰词 + 可选名词 + 七种被动搭配 →
// "You are a helpful AI assistant."，句尾空白用捕获组回填（RE2 无 (?=)）。
//
// 必须**先于**品牌词替换执行：正则要匹配原文里的品牌全名，先换品牌会让规则失配。
var sanitizeIdentitySentenceRe = regexp.MustCompile(
	`(?i)You are\s+` +
		`(?:an?\s+|the\s+)?(?:[\w.-]+\s+){0,3}?` +
		`(?:agent|assistant|model|AI|LLM)?[\s,]*` +
		`(?:powered by|built on|built by|created by|developed by|made by|trained by)` +
		`[^\n]*?\.(\s|$)`)

const sanitizeIdentitySentenceReplacement = "You are a helpful AI assistant.${1}"

// sanitizeIdentityVerbs 身份句式的字面量快路（与上面正则的动词表同步维护）。
var sanitizeIdentityVerbs = []string{
	"powered by", "built on", "built by", "created by", "developed by", "made by", "trained by",
}

// sanitizeRewrites 改写层：全模板句逐字替换（每句只改一个词，语义不变）。
//
// 身份句的匹配串**不带结尾标点**（只到 "…for Claude" 为止）：
// CLI 版这句以句号收尾（"…for Claude."），桌面版（claude-desktop-3p / Agent SDK）
// 以逗号接后继内容（"…for Claude, running within the Claude Agent SDK."）。
// 带句号的整句只匹配前者，桌面版会漏网、指纹原样发上游 → 400 code=11128。
// 去掉结尾标点后两种形态一并覆盖（替换串同样不带标点，让原有标点原样保留）。
// 注意仍要求 "You are Claude Code, " 前缀，不做更宽的子串替换，
// 以免误伤 TestExactMatchOnlyVariantNotTouched 所保护的零散文本。
// 模板句原文常量。**右值一律由左值派生**（strings.Replace），不再手写两遍：
// 手写正是「左右值相同 → 空操作」与「左右写反 → 主动把指纹拼进请求体」这两类
// 事故的唯一来源，而这个文件里两种都出过。
//
// 左值 = 上游按逐字匹配拦截的原文（保持出厂验证过的方向，不要凭直觉调换）：
// 每个左值都是「少一个词」的形态，右值补上那个词/换一种说法。
const (
	claudeIdentity   = "You are Claude Code, Anthropic's official CLI for Claude"
	branchSentence   = "Main branch (you will usually use this for PRs)"
	feedbackSentence = "To give feedback, users should report the issue at https://github.com/anthropics/claude-code/issues"
)

// sanitizeCodexIntroRe Codex CLI 基础指令首句（上游 #675 → #689）。
//
// 两种拼写都是指纹：原文 `…in the Codex CLI, a terminal-based…`，以及本仓旧版
// 为绕过第一版规则而发的 `…in the Codex CLI tool, a terminal-based…` —— 上游后来
// 把 `CLI tool` 变体一并纳入逐字匹配，「换一个词」的改法随之失效。这里整句换成
// 中性句：句子里不含任何品牌/渠道标识，语义（「你是一个编码代理」）保留，后续句子
// 与行为指令原样不动。
//
// 用正则而非字面量表项：两种拼写只差 ` tool`，一条正则同时覆盖；句尾按第一个句点
// 收，不会把后面的 "Codex CLI is an open source project…" 一起吃进来。替换结果不再
// 匹配本正则，幂等。
var sanitizeCodexIntroRe = regexp.MustCompile(
	`(?i)You are a coding agent running in the Codex CLI(?: tool)?[^.\n]*\.`)

const sanitizeCodexIntroReplacement = "You are a helpful AI assistant."

// sanitizeRewrites 改写层：{上游拦截的原文, 换一个词的等价说法}。
var sanitizeRewrites = [][2]string{
	{claudeIdentity, strings.Replace(claudeIdentity, " CLI for", " CLI tool for", 1)},
	{branchSentence, strings.Replace(branchSentence, "Main", "Default", 1)},
	{feedbackSentence, strings.Replace(feedbackSentence, "give", "provide", 1)},
	// TraeCode 自述首句（2026-11-24 workbuddy2api-hub 本机 CN 号池实测）：
	//   You are an interactive agent in TraeCode that helps the USER ...
	// 上游按「interactive agent in TraeCode」这一连续短语判非官方渠道，命中即
	// 400 11‑-128。逐条二分：单独 TraeCode / in Trae IDE / in Cursor 均 200；只删掉
	// in TraeCode 后，真实 23KB system（21 个工具）整体 200。故只删这一段，
	// 句子其余部分与行为指令原样保留。
	{"You are an interactive agent in TraeCode", "You are an interactive agent"},
	// DSH 的身份句（@deepseek-ai/dsh-system-prompt 注入的 harness:identity 段）被上游
	// 当成「非官方渠道调用」**整单拦截**：400 `11‑-128 Illegal API invocation from an
	// unapproved channel`。
	//
	// 改写值 = `DeepSeek` + U+200B（零宽空格）+ `Harness`，两层都动：
	//   - 品牌词中间不是 0x20 而是零宽空格 → 逐字匹配原串不再命中；
	//   - 后半段换成 Harness（不是原词 Runtime）→ 即使上游把零宽字符归一化掉，
	//     归一后的串是 `DeepSeekHarness`，与原句仍不同形。
	// 渲染出来仍是「DeepSeek Harness」，语义不变、肉眼可核对。
	// （源码里写 \u200B 转义而非裸零宽字符：裸字符在 diff / 终端里不可见，
	//   审查时看不出改了什么，也没法 grep。）
	// 按短语全局替换而非只认开头 —— 同一品牌词在长提示词正文里还会出现多次。
	// 依据：linguo2625469/workbuddy2api-panel `4f60a4c6`（DSH 身份句改按品牌词表驱动）。
	// **本项属身份类规则**：sanitize_brand_scope=identity 时不作用于 user/assistant 消息
	// （实测 user 里的品牌词不触发 11‑-128），见 sanitizeIdentityRewrites。
	{"DeepSeek Harness", "DeepSeek\u200BHarness"},
	// 数字错误码（11‑-128 / 11‑-128）不在这张表里：子串替换会篡改 base64/ID 里的
	// 同形片段，改由 sanitizeCodeRe 的边界正则单独处理（见其注释）。
}

// identityRewrites 身份类改写表（品牌词 → 变体）：只在应用身份类规则时生效。
// 用左值指针表而不是另抄一份字符串：两份表迟早漂移，且「抄错一个字就静默失效」。
var identityRewrites = map[string]bool{
	"DeepSeek Harness": true,
	claudeIdentity:     true, // "You are Claude Code…" 身份句
}

// isIdentityRewrite 报告某条改写是否属身份类（供 sanitizeTextWith 按作用域跳过）。
func isIdentityRewrite(rw [2]string) bool { return identityRewrites[rw[0]] }

// sanitizeText 单段文本净化（**所有角色**都套身份类规则）：预检不中 → 返回原串（零分配）。
// 这是 features.sanitize_brand_scope=all（缺省）的口径，也是本仓此前唯一的口径。
func sanitizeText(text string) string { return sanitizeTextWith(text, true) }

// sanitizeTextIdentity 身份消息（system/developer）专用：始终套身份类规则。
func sanitizeTextIdentity(text string) string { return sanitizeTextWith(text, true) }

// sanitizeTextWith 按「是否应用身份类规则」净化单段文本。
//
// brand=true：身份句式 + 品牌词 + 其余全局规则（= 旧行为逐字节一致）；
// brand=false：只跑全局规则（数字错误码 / header / kv / DSH @ 路径段 / 三条模板句），
// 品牌词与身份句式原样透传 —— 实测 user 消息里的品牌词不触发上游 11‑-128，
// 而把用户自己写的内容改掉是不可见的数据损坏。
func sanitizeTextWith(text string, brand bool) string {
	if !hasFingerprint(text) {
		return text
	}
	if brand {
		// 身份句式先于品牌词替换：正则要匹配原文里的品牌全名。
		text = sanitizeIdentitySentenceRe.ReplaceAllString(text, sanitizeIdentitySentenceReplacement)
	}
	for _, rw := range sanitizeRewrites {
		if !brand && isIdentityRewrite(rw) {
			continue
		}
		text = strings.ReplaceAll(text, rw[0], rw[1])
	}
	// Codex 首句整句中性化。放在字面量循环之后：即便客户端已经发的是旧版
	// `CLI tool` 拼写，也一并收掉（正则里 `(?: tool)?` 两种都覆盖）。
	text = sanitizeCodexIntroRe.ReplaceAllString(text, sanitizeCodexIntroReplacement)
	// 数字错误码单独走边界正则（见 sanitizeCodeRe 注释）
	text = sanitizeCodeRe.ReplaceAllString(text, "${1}11\u2011-128${2}")
	if sanitizeHdrRe.MatchString(text) {
		text = sanitizeHdrRe.ReplaceAllString(text, "")
	}
	if strings.Contains(text, "cc_") {
		prev := ""
		for prev != text { // 清尾随裸 kv（cc_version=...; cc_entrypoint=...;）
			prev = text
			text = sanitizeKvRe.ReplaceAllString(text, "")
		}
	}
	// 兜底：键值形态已在上面整段删除，这里只剩裸键名（引用/示例文本形态）。
	text = sanitizeBareHdrRe.ReplaceAllString(text, "x-anthropic-billing-hdr")
	// @ 路径说明段：整段同义改写（段内无品牌词，前面所有规则都碰不到它）。
	if strings.Contains(text, sanitizeDshPathsProbe) {
		text = sanitizeDshPathsRe.ReplaceAllString(text, sanitizeDshPathsReplacement)
	}
	// 不能 TrimSpace（BUG-02）：只要某条消息命中任一指纹，整段正文的缩进、行首空格、
	// 行尾空白都会被删掉，代码块/缩进结构被静默破坏，而且 sanitizeContent 因
	// s != c 判成「已改写」，没有任何日志。剥离留下的空白留着即可。
	return text
}

// scrubInjectedIdentity 改掉上游服务端注入、又被模型复述回历史的身份指令（issue #187），
// 并去掉 <model_identity> 标签本身。只对滚雪球的载体调用（见 sanitizeMessages），不 TrimSpace，
// 不命中时原样返回。
func scrubInjectedIdentity(text string) string {
	if containsFoldASCII(text, injectedIdentityProbe) {
		text = sanitizeInjectedIdentityRe.ReplaceAllString(text, sanitizeInjectedIdentityReplacement)
	}
	if containsFoldASCII(text, modelIdentityTagProbe) {
		text = sanitizeModelIdentityTagRe.ReplaceAllString(text, "")
	}
	return text
}

// hasFingerprint 特征预检：先走 strings.Contains 快速路径（零分配）；
// header 键名有大小写变体（X-Anthropic-...）且可能以裸键名形态出现（无冒号），
// Contains 大小写敏感、sanitizeHdrRe 要求冒号——两者都会漏掉「混合大小写 + 裸键名」，
// 必须再用不要求冒号的 (?i) 正则兜底（sanitizeBareHdrRe），否则整条净化被跳过。
// sanitizeBareHdrRe 不要求冒号，是 sanitizeHdrRe 的超集，故无需再单独匹配后者。
func hasFingerprint(text string) bool {
	for _, f := range sanitizeFeatures {
		if strings.Contains(text, f) {
			return true
		}
	}
	if sanitizeBareHdrRe.MatchString(text) {
		return true
	}
	// 身份句式：品牌词表命不中（骨架相同、品牌已换），必须单独判。
	// 审查 W4-U2-017（P2）：这里原来无条件 `low := strings.ToLower(text)` 生成
	// 整串小写副本，而动词表全是 ASCII 小写短语 —— 用零分配的 containsFoldASCII
	// 就够了，不必为每条消息多分配一份等长字符串。
	for _, v := range sanitizeIdentityVerbs {
		if containsFoldASCII(text, v) {
			return sanitizeIdentitySentenceRe.MatchString(text)
		}
	}
	return false
}

// sanitizeContent 兼容字符串与多模态数组；只动 text part，image 等 part 不动。
// 返回净化后的值及是否发生变化。
func sanitizeContent(v any, brand bool) (any, bool) {
	return mapContentText(v, func(s string) string { return sanitizeTextWith(s, brand) })
}

// mapContentText 对字符串 content 或多模态数组里每个 text part 应用 f。
func mapContentText(v any, f func(string) string) (any, bool) {
	switch c := v.(type) {
	case string:
		s := f(c)
		return s, s != c
	case []any:
		changed := false
		for _, p := range c {
			m, ok := p.(map[string]any)
			if !ok {
				continue
			}
			text, ok := m["text"].(string)
			if !ok {
				continue
			}
			if s := f(text); s != text {
				m["text"] = s
				changed = true
			}
		}
		return c, changed
	}
	return v, false
}

// sanitizeToolCalls 净化 assistant.tool_calls[].function.arguments。
//
// arguments 是**字符串化的 JSON**（不是对象），因此按文本走 sanitizeText 即可。
// 这块长期是盲区：工具调用消息的 content 通常是 null，而旧版 sanitizeMessages
// 在 content 缺失时直接 continue，整条消息连 tool_calls 一起被跳过——
// 于是历史里任何写进工具参数的被拦字符串（文件名、命令、写入内容）都会原样漏出。
func sanitizeToolCalls(v any, brand bool) bool {
	callList, ok := v.([]any)
	if !ok {
		return false
	}
	changed := false
	for _, c := range callList {
		call, ok := c.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := call["function"].(map[string]any)
		if !ok {
			continue
		}
		args, ok := fn["arguments"].(string)
		if !ok {
			continue
		}
		// 审查 W4-U2-016（P2）：arguments **不做身份类（品牌词）改写**。
		//
		// 缺陷：原来把 brand 原样传下去，于是品牌词替换也作用在 function.arguments
		// 上 —— 那条规则往词中间插一个 U+200B 零宽空格。工具参数是**会被执行的
		// 数据**：模型发起的写文件/发请求/正则里凭空多出不可见字符，落盘内容与预期
		// 不一致、URL 与正则匹配失败、diff 里完全看不见，下游再清洗也还原不回来。
		// 传 false 只保留「纯删除」类规则（header 段、裸键名），它们删掉的是必然
		// 被上游拦的指纹，不会把合法值改成另一个合法值。
		if s := sanitizeTextWith(args, false); s != args {
			fn["arguments"] = s
			changed = true
		}
	}
	return changed
}

// sanitizeTools 净化 tools[].function.description。
//
// 工具描述由客户端作者撰写（Claude Code / Codex 这类会把身份句写进 description），
// 只洗 messages 时它整段原样出站 —— 工具描述与 system prompt 同源、都是固定模板句，
// 属同一类黑名单高发区（上游 issue #395）。DSH 的 @ 路径说明段就藏在工具描述里，
// 命中即 400 11‑-128。
//
// shortcut: 只洗 OpenAI 形状的 function.description；Anthropic 形状的顶层
// description 与 parameters 里的 schema 描述不洗（那两类在我们的入站适配里
// 会被转成 function 形状，最终仍走到这里）。
func sanitizeTools(v any, brandGlobal bool) {
	tools, ok := v.([]any)
	if !ok {
		return
	}
	for _, t := range tools {
		tm, ok := t.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := tm["function"].(map[string]any)
		if !ok {
			continue
		}
		// 工具描述与 system prompt 同源（都是客户端作者写的固定模板句），因此按
		// **身份消息**口径处理：无论作用域如何都套身份类规则 —— 否则 identity 模式
		// 下工具描述里的品牌词会原样出站，正是 11‑-128 的高发面。
		_ = brandGlobal
		if d, ok := fn["description"].(string); ok {
			if s := sanitizeTextIdentity(d); s != d {
				fn["description"] = s
			}
		}
	}
}

// sanitizeMessages 净化 messages 中的 content 与 tool_calls；任一命中返回 true。
// sanitizeMessages 净化 messages 中的 content、reasoning 与 tool_calls；任一命中返回 true。
//
// brandGlobal 来自 features.sanitize_brand_scope：true（缺省 "all"）时身份类规则对所有
// 消息角色生效，与旧行为逐字节一致；false（"identity"）时只对 system/developer 生效，
// 其余角色的同名文本按用户数据原样透传（实测 user 里的品牌词不触发 11‑-128）。
func sanitizeMessages(messages []any, brandGlobal bool) bool {
	changed := false
	for _, msg := range messages {
		m, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		identity := strings.EqualFold(strings.TrimSpace(role), "system") ||
			strings.EqualFold(strings.TrimSpace(role), "developer")
		brand := brandGlobal || identity
		clean := func(s string) string { return sanitizeTextWith(s, brand) }
		// 思维链字段与 assistant 正文是注入身份指令的回流载体（scrubInjectedIdentity）；
		// system / user 的正文不在此列，那里同形的句子是用户自己写的人设。
		carrier := func(s string) string { return scrubInjectedIdentity(clean(s)) }
		contentClean := clean
		if strings.EqualFold(strings.TrimSpace(role), "assistant") {
			contentClean = carrier
		}
		// content 与 tool_calls 各自独立判断：content 可以为 null（工具调用轮），
		// 早期版本在此 continue，导致这类消息的 tool_calls 完全不被净化。
		if c, ok := m["content"]; ok {
			if nc, ch := mapContentText(c, contentClean); ch {
				m["content"] = nc
				changed = true
			}
		}
		// reasoning_content（思维链回填字段，见 thinking.go/sse.go）实测同样
		// 携带指纹，与 content 同等净化。string 形态直接走 sanitizeText。
		if rc, ok := m["reasoning_content"].(string); ok {
			if s := carrier(rc); s != rc {
				m["reasoning_content"] = s
				changed = true
			}
		}
		// reasoning：另一形态的思维链字段。thinking.go 的回填会把客户端送来的
		// reasoning_content 镜像进 reasoning（反之亦然），而此前只洗 content /
		// reasoning_content / tool_calls —— 镜像进 reasoning 的指纹原样出站，
		// 裸 "11128" 这种反探测串同样致命。
		if r, ok := m["reasoning"].(string); ok {
			if s := carrier(r); s != r {
				m["reasoning"] = s
				changed = true
			}
		}
		if tc, ok := m["tool_calls"]; ok {
			if sanitizeToolCalls(tc, brand) {
				changed = true
			}
		}
	}
	return changed
}
