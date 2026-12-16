// Package headers 构造三类上游请求头（common / chat / billing / refresh）。
// 规则来自 docs/api-reference.md §0/§4/§6。
package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/linguo2625469/workbuddy2api-panel/internal/loginsite"
	"net/http"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
)

const (
	// defaultClientVersion 出站 WorkBuddy 客户端版本段（UA 的 `WorkBuddy/<ver>` 与
	// 白名单头组的 X-IDE-Version），CN 档。
	//
	// 数字从哪来：拆 CN 分发包 5.12.3（2026-12-12 重采），package.json version 与
	// cli/product.json genieVersion、resources/install-manifest.json appVersion 三处
	// 一致；Homebrew workbuddy-cn cask 也是 5.11.3.43806934。旧值 5.5.4 是
	// 2026-09 那一批抓包时的包版本，与现在的安装包差一个大版本。
	// config upstream.client_version 可覆盖（空 = 内置默认）。
	//
	// issue #257（2026-11-18 真机抓包后已修一半）：5.11.3 桌面端比 5.9.3 多一层出站头
	// 注入（app.asar 的 proxy-env2 registerOutboundHeaderProvider），对产品 endpoint
	// 追加 X-Client-Version / X-Client-Platform / X-Client-Product，以及来自 Turing SDK
	// 的 X-Device-Token。三个 X-Client-* 现已按 realm 隔离注入（只发国内版，见
	// injectClientIdentityHeaders）；X-Device-Token 仍不发——取值只有客户端 Turing SDK
	// 能产，网关没有等价来源，账号配了 device_token 时才由 injectDeviceToken 带上。
	// 抓包证据与结论见上游 docs/issue-257-client-identity.md（本仓未收录）。
	//
	// 为什么没退回 5.9.3：5.11.3 这套指纹已用真 CN 号实测通过（warm model rates /
	// chat 200 / 工具调用 200 / balance_all 200，2026-11-16），而版本号退回会让 UA 与
	// 分发包脱节——那才是更显眼的指纹。缺的头按 realm 补，比整包退回更接近真实客户端。
	defaultClientVersion = "5.13.1"
	// defaultCliVersion 出站 UA 中 `CLI/<ver>` 段版本，CN 档：取该分发包自带的
	// @genie/agent-cli（cli/package.json），5.12.3 包带 2.181.0（客户端
	// resolveBundledCliUserAgent() 原样拼成 `CLI/<ver>`，所以 CLI 段随包走）。
	//
	// **随包走，不是一个全局值**：国际分发包最新仍停在 5.9.4（2026-11 Homebrew
	// workbuddy-ai cask 仍是 5.9.4.42593613，带 2.165.0）。若用一个全局值把 CN 的
	// 2.176.0 套到 GL 上，UA 会拼成「workbuddy-ai/5.9.4 + CLI/2.176.0」——官方从来
	// 不发这种组合，等于自造指纹。
	// config upstream.cli_version 可覆盖（空 = 内置默认）。
	defaultCliVersion = "2.185.0"

	originRefererCN     = "https://www.codebuddy.cn"
	originRefererGlobal = "https://www.workbuddy.ai"

	// defaultClientIdentityPlatform / defaultClientIdentityProduct 5.11.3 桌面端
	// X-Client-* 头里的两段固定值。真机国内版全量样本恒为 windows / WorkBuddy
	// （mac 包会是 macos；产品名取 product config 的 applicationName），2026-11-18
	// 抓包 130 次命中无一例外。版本段不在这里，走 clientVersionFor（可被 config 覆盖）。
	defaultClientIdentityPlatform = "windows"
	defaultClientIdentityProduct  = "WorkBuddy"
)

// originRefererFor 按账号 realm 返回 Origin/Referer 基础域：
// global → https://www.workbuddy.ai；cn（含全局开关未开）→ https://www.codebuddy.cn。
// HeaderSafe 清洗成 header-safe 值：去掉控制字符与 DEL，保留可打印字符。
// header value 里出现 CR/LF 会让 net/http 拒绝整个请求（bug #16）。
func HeaderSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func originRefererFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return originRefererGlobal
	}
	return originRefererCN
}

// clientVersion 生效的 WorkBuddy 客户端版本：Client.ClientVersion 非空则取之，
// 否则内置默认 defaultClientVersion。
func (c *Client) clientVersion() string {
	if c != nil && c.ClientVersion != "" {
		return c.ClientVersion
	}
	return defaultClientVersion
}

// cliVersion 生效的 CLI 版本：Client.CliVersion 非空则取之，否则内置默认 defaultCliVersion。
func (c *Client) cliVersion() string {
	if c != nil && c.CliVersion != "" {
		return c.CliVersion
	}
	return defaultCliVersion
}

// defaultClientVersionGlobal / defaultCliVersionGlobal 国际版（global realm）版本段。
// CN 与 intl 是两条独立发版线，故按账号 realm 分档 —— 单值会让一侧的 UA 与真实安装包
// 不符。版本号取 loginsite 的同一份常量，避免「登录站点用新版本、UA 还报旧版本」。
//
// 2026-12-02 按本机 5.11.7 国际分发包重采：
//   - install-manifest appVersion = 5.11.7，cli/product.json genieVersion = 5.11.7
//   - 内置 CLI 与国内同为 2.176.0（`workbuddy-ai/5.11.7 workbuddy-ai/5.11.7 CLI/2.176.0`
//     在真机 /v2/report 与 /v2/plugin/auth/token/refresh 上实测一致）
//
// 旧值 5.9.4 / 2.165.0 来自 2026-10-30 的旧分发包（Homebrew workbuddy-ai cask 当时停在
// 5.9.4.42593613），已过期。注意别再拿「CN 2.176.0 + GL 5.9.4」混搭 —— 那会拼出官方
// 从来不存在过的组合。
const (
	defaultClientVersionGlobal = loginsite.ClientVersionWorkBuddyGL
	defaultCliVersionGlobal    = loginsite.ClientVersionBuiltinCLIGL
)

// X-Agent-Type 的原始取值。真机 resolveModelCallAgentType 的主/次分支：
// 用户主对话恒 main；标题、摘要、网关自发任务这类辅助链取 auxiliary。
const (
	agentTypeMain = "main"
	// agentTypeAuxiliary 辅助链档位：用于非用户主对话的模型调用（网关自发的探测/摘要）。
	agentTypeAuxiliary = "auxiliary"
)

// clientVersionFor / cliVersionFor 按账号 realm 取生效版本段。
// 优先级：realm 专用显式配置（仅 global）> 通用显式配置 > realm 内置默认。
func (c *Client) clientVersionFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() && c != nil && c.ClientVersionGlobal != "" {
		return c.ClientVersionGlobal
	}
	if c != nil && c.ClientVersion != "" {
		return c.ClientVersion
	}
	if a != nil && a.IsGlobal() {
		return defaultClientVersionGlobal
	}
	return defaultClientVersion
}

func (c *Client) cliVersionFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() && c != nil && c.CliVersionGlobal != "" {
		return c.CliVersionGlobal
	}
	if c != nil && c.CliVersion != "" {
		return c.CliVersion
	}
	if a != nil && a.IsGlobal() {
		return defaultCliVersionGlobal
	}
	return defaultCliVersion
}

// injectClientIdentityHeaders 注入 5.11.3 桌面端新增的 X-Client-* 三头。
//
// **只对国内版发，国际版一律不发**（issue #257 的隔离口径）。理由是两侧分发包不同：
// 国际版停在 5.9.4，app.asar 里没有 proxy-env2 的 registerOutboundHeaderProvider，
// 官方国际客户端从不发这三个头；把国内的 5.11.3 形态套到国际链路，等于给那条链加
// 一层它不存在的指纹。版本号（UA / X-IDE-Version）本来就按 realm 各取各的，头集也
// 必须各归各的，不能因为「国内升到 5.11.3」就让国际链路跟着变形状。
//
// 依据（2026-11-18 真机抓包，国内桌面端 5.11.3）：
//   - 三个头在 130 次命中里**恒同现**，取值固定 5.11.3 / windows / WorkBuddy；
//   - 覆盖范围比静态分析预期的大得多：不只 RPC 族（/v2/report、/v2/chat/busy、
//     refresh、/console/*、billing），/v2/chat/completions 与 /v3/config 也带——
//     注入点在全局 axios/undici 拦截器，按 origin 判定，不按路径；
//   - 官方客户端自身的头序三族各异（node fetch / axios / 渲染器），且 Go 的
//     net/http 落盘时按字典序写头，逐字节复刻头序不可行、也不是判别特征，故不复刻。
//
// X-Device-Token 不在这里补：真机确实几乎每请求都带（1254 字符），但它的取值来自
// 客户端 Turing SDK，网关侧没有等价来源，凭空造一个反而更可疑；账号配了
// device_token 时由 injectDeviceToken 在它自己的调用点注入（issue #257 未决项）。
func (c *Client) injectClientIdentityHeaders(req *http.Request, a *auth.Auth) {
	if a == nil || a.IsGlobal() {
		return
	}
	req.Header.Set("X-Client-Version", c.clientVersionFor(a))
	req.Header.Set("X-Client-Platform", defaultClientIdentityPlatform)
	req.Header.Set("X-Client-Product", defaultClientIdentityProduct)
}

// dropClientIdentityHeaders 撤掉 injectClientIdentityHeaders 注入的三头，供**小程序口径**
// 的请求使用（tasks.go 的 growthJSONMP / ClaimRewardMP）。
//
// 为什么必须撤：这三个头来自桌面端 5.11.3 的 origin 注入，小程序那条链路根本不存在
// 这一层。这些路径都是先 BillingHeaders（CN 号会把三头打上）再覆盖
// X-Client-Platform: miniprogram，不撤就会发出 `5.11.3 / miniprogram / WorkBuddy`——
// 桌面端不会说 miniprogram，小程序也不会自报 5.11.3 与 WorkBuddy（真机小程序是
// 2.4.0 / mp-weixin / workbuddy-mp，见 school.go），是个谁都不像的第四种组合。
func (c *Client) dropClientIdentityHeaders(req *http.Request) {
	req.Header.Del("X-Client-Version")
	req.Header.Del("X-Client-Platform")
	req.Header.Del("X-Client-Product")
}

// uaBrandFor 出站 UA 的**第二段**品牌：国际版 productName「WorkBuddy AI」在打包期被
// Electron 的 asciiSlug 改写成 `workbuddy-ai`（非字母数字换 `-` 并转小写），国内版
// 直接沿用驼峰 `WorkBuddy`。2026-10-30 双版本真机逐路径比对确认两版并存。
func uaBrandFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return "workbuddy-ai"
	}
	return "WorkBuddy"
}

// defaultWorkBuddyUAFor 组装默认客户端出站 UA（官方桌面端 RestOperations 层形状）：
// `WorkBuddy/<clientVersion> <platform>/<clientVersion> CLI/<cliVersion>`。
// 平台段（第二段）品牌按 realm 切换——CN 用 applicationName 同值 `WorkBuddy`，
// global 用官方国际版 productName `WorkBuddy AI`（intl 项目逆向证据：
// `WorkBuddy/5.5.2 WorkBuddy AI/5.5.2 CLI/5.5.2`）。
// global 账号送错平台段（`WorkBuddy` 非 `WorkBuddy AI`）可能触发上游 403 code 11140
// "request illegal" 风控。官方无任何 UA 随机化，故默认确定性。
func (c *Client) defaultWorkBuddyUAFor(a *auth.Auth) string {
	// 平台段**恒为字面量 `WorkBuddy`**（2026-10 解包官方 NSIS 安装包的 app.asar 实测）：
	// 国际版 productName 虽为 "WorkBuddy AI"、applicationName="workbuddy-ai"，出站 UA
	// 第二段仍是 `WorkBuddy`。此前我们按 realm 切成 `WorkBuddy AI` 的结论是错的
	// （依据是第三方逆向笔记，不是安装包本体）—— 送错平台段正是 11140 风控的诱因之一。
	// 版本段按 realm 分档（CN 5.11.3 / intl 5.9.4），CLI 段同样按 realm 取
	// （见 cliVersionFor：CN 包与 GL 包自带的 @genie/agent-cli 不同档）。
	// 2026-10-30 双版本抓包：chat 族 = `WorkBuddy/<ver> <brand>/<ver> CLI/<cli>`，
	// 首段恒驼峰 WorkBuddy（SDK buildUserAgent），第二段才是品牌 slug。
	// 此前两段都写死驼峰：CN 恰好对，**global 少了 workbuddy-ai 那段**。
	ver := c.clientVersionFor(a)
	brand := uaBrandFor(a)
	return "WorkBuddy/" + ver + " " + brand + "/" + ver + " CLI/" + c.cliVersionFor(a)
}

// defaultWorkBuddyUA 返回 CN 形态的默认 UA（默认账号形态即 CN，零回归兼容既有调用/测试）。
func (c *Client) defaultWorkBuddyUA() string {
	return c.defaultWorkBuddyUAFor(nil)
}

// userAgent 返回当前出站 UA（客户端出站路径：chat/refresh/FetchModels）。
// 优先级：Client.UserAgent（config user_agent）显式覆盖 > 按账号 realm 的默认 WorkBuddy 三段式。
// 显式覆盖兼容既有覆盖逻辑：用户配了即以用户值为准（自定义品牌/版本），
// 未配则走官方桌面端默认形态（global 换 `WorkBuddy AI` 平台段）。
func (c *Client) userAgent(a *auth.Auth) string {
	if c != nil && c.UserAgent != "" {
		return c.UserAgent
	}
	return c.defaultWorkBuddyUAFor(a)
}

// rpcUAFor 桌面端 **RPC/REST 层**出站 UA（不是 chat 那条 SDK 链）。
//
// 2026-10-30 双版本真机抓包（同一台机器、同一会话）实测两族并存：
//
//	chat → WorkBuddy/<ver> <brand>/<ver> CLI/<cli>   （SDK buildUserAgent，首段恒驼峰）
//	RPC  → <brand>/<ver> <brand>/<ver> CLI/<cli>     （首段即品牌 slug）
//
// 覆盖 /v2/report、/v2/chat/busy、/console/as/*、auth/token/refresh、scheduler/tasks、
// user-asset、portal：
//
//	CN 5.11.3    → WorkBuddy/5.11.3 WorkBuddy/5.11.3 CLI/2.176.0
//	global 5.9.4 → workbuddy-ai/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0
//
// CN 下与 userAgent() 同值（品牌段本来就驼峰），只有 global 分叉 —— 此前 global 的
// RPC 请求也发 `WorkBuddy/…` 首段，与真机不符。
func (c *Client) rpcUAFor(a *auth.Auth) string {
	if c != nil && c.UserAgent != "" {
		return c.UserAgent
	}
	ver := c.clientVersionFor(a)
	brand := uaBrandFor(a)
	return brand + "/" + ver + " " + brand + "/" + ver + " CLI/" + c.cliVersionFor(a)
}

// privateDataFor X-Private-Data 取值：判定维度是**发行版**，不是账号形态。
//
// v3ProbeUA /v3/config 目录探测的官方 UA（真机实测形态）。
//
// 2026-12-16 CN 5.13.1 与 GL 5.12.5 动态抓包：/v3/config 改为 RPC 层三段式
// （CN `WorkBuddy/5.13.1 WorkBuddy/5.13.1 CLI/2.185.0`；
//  GL `workbuddy-ai/5.12.5 workbuddy-ai/5.12.5 CLI/2.181.0`），并带 X-Requested-With。
func (c *Client) v3ProbeUA(a *auth.Auth) string {
	ver := c.clientVersionFor(a)
	brand := uaBrandFor(a)
	return brand + "/" + ver + " " + brand + "/" + ver + " CLI/" + c.cliVersionFor(a)
}
//
// 反编译 applyPrivateDataHeaderPolicy：A = resolveModelOptimizationEnabled(...)
// = (t,i,n) => typeof t=="boolean" ? t : !n && (i ?? true)，其中
// productDefault = !productFeatures.DefaultModelOptimizationOff；
// p[PRIVATE_DATA] = A ? "false" : "true"。
//
//	国际 5.9.4 product.json → DefaultModelOptimizationOff=false → 个人号发 "true"
//	国内 5.9.3 product.json → true                              → 发 "false"
//
// 旧实现恒发 "false"：国内对，国际个人号方向正好相反。
func privateDataFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return "true"
	}
	return "false"
}

// busyHeaders /v2/chat/busy 的专用头（**8 个**，官方真机夹具
// testdata/official_chat_busy_head.txt 逐字节）。
//
// 此前这个端点套的是 ChatHeaders —— 那是 chat 族 43 个头的集合（stainless 八连、
// IDE 三连、agent 归因、conversation 四连、baggage、b3…）。一个官方只发 8 个头的
// 端点我们发了 34 个，是最刺眼的指纹差异：**问题不在某个头，在头族的作用域**。
//
// 官方这里用的是 RPC 族：Accept 宽松值 + X-Product + X-Domain + X-Request-ID，
// 没有浏览器语义头、没有 stainless 族、没有 conversation 族、也没有 x-no-* 哨兵。
func (c *Client) busyHeaders(req *http.Request, a *auth.Auth) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.rpcUAFor(a))
	req.Header.Set("X-Request-ID", randHex32())
	req.Header.Set("X-Product", "SaaS")
	if at := a.AccessTokenValue(); at != "" {
		req.Header.Set("Authorization", "Bearer "+at)
	}
	if a != nil && a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	}
	// X-Domain 声明「哪个前端在调用」，取 Origin 的主机名（CN www.workbuddy.cn /
	// GL www.workbuddy.ai），与 report / 登录三端点同源口径。
	req.Header.Set("X-Domain", strings.TrimPrefix(strings.TrimPrefix(originRefererFor(a), "https://"), "http://"))
	// X-Client-*：真机 /v2/chat/busy 10/10 条都带（issue #257 抓包），按 realm 隔离
	// 注入。头族作用域不变——这是官方 5.11.3 在这个 RPC 族上**新增**的三个头，
	// 不是把 chat 族的头搬过来。
	c.injectClientIdentityHeaders(req, a)
}

// billingUA 白名单类（billing/checkin/banner）出站 UA：单段 `WorkBuddy/<clientVersion>`
// （官方 banner 显式覆写形态，不带 CLI 段）。默认生效（伪造官方桌面端指纹）；
// 显式 client_name="SaaS" 才不设 UA（还原旧行为，Go 默认 UA）。
func (c *Client) billingUA(a *auth.Auth) string {
	if c == nil || c.attributionClientName() == "SaaS" {
		return ""
	}
	// 按账号 realm 取版本段（报告 #3）：global 号的 billing UA 此前恒为 CN 版本。
	return "WorkBuddy/" + c.clientVersionFor(a)
}

// isCheckinPath 签到族（每日签到 / 签到活动状态）两条 billing 路径。
func isCheckinPath(p string) bool {
	return strings.HasSuffix(p, "/billing/meter/daily-checkin") ||
		strings.HasSuffix(p, "/billing/meter/checkin-activity-status")
}

// checkinUA 签到族的出站 UA；空串表示沿用 billingUA。
//
// 5.12.0 起客户端只给这两条路径换 UA：resolveCheckinClientUserAgent 按版本门限
// （≥5.12.0）取 app.userAgentFallback（Chromium + WorkBuddy/<ver> + Chrome/Electron）。
// 2026-12-16 动态抓包实测（checkin-activity-status）：
//
//	CN: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddy/5.13.1 Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36
//	GL: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddyAI/5.12.5 workbuddy-ai/5.12.5 Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36
func (c *Client) checkinUA(a *auth.Auth) string {
	if c == nil || c.attributionClientName() == "SaaS" {
		return ""
	}
	ver := c.clientVersionFor(a)
	const suffix = " Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36"
	const head = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) "
	if a != nil && a.IsGlobal() {
		return head + "WorkBuddyAI/" + ver + " workbuddy-ai/" + ver + suffix
	}
	return head + "WorkBuddy/" + ver + suffix
}

// resolveDeviceToken 解析本次请求的 X-Device-Token 取值。
// 优先级：auth.Auth.DeviceToken（每号）> Client.DeviceToken（config 全局）> 文件兜底。
// 三者皆空/读失败则返回空串（调用方不注入该头，优雅降级）。
func (c *Client) resolveDeviceToken(a *auth.Auth) string {
	if a != nil && a.DeviceToken != "" {
		return a.DeviceToken
	}
	if c != nil && c.DeviceToken != "" {
		return c.DeviceToken
	}
	if c != nil && c.DeviceTokenFile != "" {
		return readDeviceTokenFile(c.DeviceTokenFile)
	}
	return ""
}

// injectDeviceToken 在 req 注入 X-Device-Token 头（仅当取到非空 token）。
func (c *Client) injectDeviceToken(req *http.Request, a *auth.Auth) {
	if tok := c.resolveDeviceToken(a); tok != "" {
		req.Header.Set("X-Device-Token", tok)
	}
}

// deriveAccountStableID 按 uid + 用途盐稳定派生 36 hex 设备/会话标识。
// 跨重启稳定（固定盐 "wb2a:"，不随进程换——这是与 session 包派生盐的本质差异：
// 那是会话键维度的进程级随机盐，重启换新；本函数是账号维度，必须跨重启恒定）、
// 账号间互异（uid 不同则不同）、同 uid 同用途恒同值（幂等）。用 sha256 与项目
// 既有派生（session/ids.go、cache_key.go）保持一致；截 36 hex 提供更长熵。
//
// 两个用途：
//   - purpose="machine" → X-Machine-ID（设备级，跨会话稳定）
//   - purpose="session" → X-Session-ID（账号固定会话，跨重启稳定）
//
// 与 injectDeviceToken 的 X-Device-Token 并存不冲突：那是登录时上游签发的
// 真实设备令牌（有则发，权威）；本对头是「每账号一台固定虚拟设备」的稳定指纹，
// 防多号被上游按设备指纹缺失/漂移关联风控。两者是不同头族，官方桌面端都发。
func deriveAccountStableID(uid, purpose string) string {
	sum := sha256.Sum256([]byte("wb2a:" + purpose + ":" + uid))
	return hex.EncodeToString(sum[:18]) // 36 hex chars
}

// injectAccountStableHeaders 在 req 注入 X-Machine-ID / X-Session-ID：按 uid 稳定
// 派生，跨重启固定、账号间互异。uid 为空时不注入（匿名请求无设备标识，上游不要求）。
func (c *Client) injectAccountStableHeaders(req *http.Request, a *auth.Auth) {
	if a == nil || a.UID == "" {
		return
	}
	req.Header.Set("X-Machine-ID", deriveAccountStableID(a.UID, "machine"))
	req.Header.Set("X-Session-ID", deriveAccountStableID(a.UID, "session"))
}

// CommonHeaders 设置所有 API 共享的请求头。
// agentRuntimeLocal 出站 X-Agent-Runtime 取值（桌面端本地 agent）。
const agentRuntimeLocal = "local-agent"

func (c *Client) CommonHeaders(req *http.Request, a *auth.Auth) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-Runtime", agentRuntimeLocal)
	// Accept 非流式默认 application/json（D6：去掉宽松的 text/plain, */*）。
	// chat 流式路径在 ChatHeaders 覆盖为 event-stream。
	// REST/RPC 族的 Accept 是宽松值（真机逐头）；chat 那条链收窄为 event-stream，
	// 由 ChatHeaders 覆盖。
	req.Header.Set("Accept", "application/json, text/plain, */*")
	// 真机全链路同值 `gzip, compress, deflate, br`（billing 21/21、report 1/1 逐条统计）。
	// 四段全部声明 —— 解码端（decode_body.go）gzip / deflate / br 都已实现；`compress`
	// 是 LZW，HTTP 侧实际不会选它（Go 也没有内置解码器），与真机保持同一串更重要。
	// 显式声明会关闭 net/http 透明解压 → 解码统一在 do() 里做（decode_body.go）。
	// chat 链路例外：ChatHeaders 会 Del 掉这个头，交回 net/http 自动 gzip（SSE 长流的
	// 解码要同时动 monitorBody / idle 监控 / 首包计时三处，风险远大于一个头的收益）。
	req.Header.Set("Accept-Encoding", "gzip, compress, deflate, br")
	// X-Requested-With **只属 chat 族**（RPC 族 56/56 无、渲染器族 10/10 有、chat 5/5 有）。
	// 此前放在 CommonHeaders 全局注入，等于给 refresh / report / busy / console-as 全多
	// 盖一个客户端不发的头。
	req.Header.Set("X-Product", "SaaS")
	origin := originRefererFor(a)
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("User-Agent", c.rpcUAFor(a))
	// 5.11.3 的 X-Client-* 身份头：按 realm 隔离注入（国际版不发），见
	// injectClientIdentityHeaders。放在这里是因为 chat / refresh / v3-config /
	// console 各族都从 CommonHeaders 起头，一处覆盖 RPC 层全部路径。
	c.injectClientIdentityHeaders(req, a)
	// X-CodeBuddy-Request: 1（官方客户端风控闸门头，所有 API 请求必带，D1）。
	req.Header.Set("X-CodeBuddy-Request", "1")
	// Accept-Language 按 realm 切（D5）：CN zh-CN，global en-US。官方客户端按账号域
	// 发对应语言标识，对齐避免上游风控按语言缺失误判。
	req.Header.Set("Accept-Language", acceptLanguageFor(a))
	// X-Machine-ID / X-Session-ID：按 uid 稳定派生的账号级设备头（见
	// injectAccountStableHeaders）。注入在 CommonHeaders——chat 经 ChatHeaders
	// 叠加 CommonHeaders 天然继承；billing 域另行注入，全出站覆盖。
	// X-Machine-ID / X-Session-ID 已移除（2026-10-28 上游 5.9.3 真机 + 静态反编译
	// 双重确认）：客户端**从不发这两个头**——app.asar 与内置 cli 全量字符串里
	// X-Machine-ID 命中 0 次，X-Session-ID 只作为常量表条目存在；真机 40 个出站头
	// 逐一比对也没有它们。设备标识在 /v2/report 的 **body** 里，不在头上。
	// 旧实现按 uid 派生两个 36 hex 塞进头里，是纯粹的网关自造指纹。
}

// acceptLanguageFor 按账号 realm 返回 Accept-Language：global → en-US，cn → zh-CN。
func acceptLanguageFor(a *auth.Auth) string {
	if a != nil && a.IsGlobal() {
		return "en-US"
	}
	return "zh-CN"
}

// injectCodeBuddyRequest 在 req 注入 X-CodeBuddy-Request: 1。
// billing 域未走 CommonHeaders，单独注入保证全出站覆盖（D1）。
func (c *Client) injectCodeBuddyRequest(req *http.Request) {
	req.Header.Set("X-CodeBuddy-Request", "1")
}

// ChatMeta 一次 chat 出站的会话头族元数据（issue #35：后台按 X-Conversation-Request-ID
// 聚合请求，官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID）。
// handler 在轮转循环外生成 conversationID / conversationRequestID，循环内每次出站
// 复用同值；TraceID 透传入站值（空 = 回落 conversationRequestID）。
// messageID（消息级，每条独立）由 ChatHeaders 内部生成，无需外部可见。
type ChatMeta struct {
	// Model 本轮实际请求的网关模型名（已映射后的名字，可带 realm 前缀）。
	// 只用于网关侧策略（按模型的首字节超时），不注入任何请求头 —— 上游不认识它。
	Model                 string
	ConversationID        string // X-Conversation-ID：body 提取的入站值，空则不发（透传优先，不伪造）
	ConversationRequestID string // X-Conversation-Request-ID / X-Root-Request-ID：聚合主键，必发
	TraceID               string // X-Trace-ID：入站透传值，空则回落 conversationRequestID
	// CacheKeyID prompt_cache_key 的会话段来源（网关派生的粘性会话键 sessKey；
	// sessKey 为空时由调用方用内容派生键填入）。只影响缓存槽，不影响出站头。
	CacheKeyID string
	// AgentType X-Agent-Type 场景枚举：空 = main（用户主对话）。网关自发、不属于用户
	// 对话的模型调用（面板自动任务、夜猫子、工具侧探测）填 auxiliary。真机另有
	// compaction / subagent / team 三档，网关没有对应路径，故不预留假值。
	AgentType string
	// OnOutbound 出站请求体回调（可选，仅取证用）：真正发出去的那份 JSON 字节。
	//
	// 为什么需要：11128 的落盘快照此前拿的是**入站** body（handler 手里的那份），
	// 而脱敏/合并/摘描述全在 prepareBody 里做 —— 快照与线上实际字节不是同一份，
	// 于是「快照里明明有指纹」和「上游仍然 400」可以同时成立，排障时按快照删段
	// 会一路删空也删不掉那个（其实早被改写的）指纹。线上真出过这次误判
	// （blocked-20261120-134043.620.json：快照 69 条消息、四条 system 分片，
	// 实际出站已被合并与改写）。
	//
	// 约束：回调在发送协程内同步执行，必须只做拷贝、不阻塞、不改写字节。
	OnOutbound func([]byte)
}

// X-Agent-Type 的服务层取值（ChatMeta.AgentType 用）：空串等价 AgentTypeMain。
const (
	AgentTypeMain      = agentTypeMain
	AgentTypeAuxiliary = agentTypeAuxiliary
)

// ChatHeaders 在 common 之上加 chat 专属的账号头。
// 缺省字段用 X-No-* 约定（与 CodeBuddy 官方 CLI 一致）。
// clientIP 为本次请求的客户端 IP（按参数传递，不读共享字段——避免并发串扰）；
// PassthroughIP=false 或 clientIP 为空时不注入 IP 头。
// meta 为会话头族元数据（纯新增，不改既有头），见 injectConversationHeaders。
func (c *Client) ChatHeaders(req *http.Request, a *auth.Auth, clientIP string, meta ChatMeta) {
	c.CommonHeaders(req, a)
	// chat 的 Accept 就是 **application/json**（2026-11-01 真机夹具逐字节）——
	// 官方即便走 SSE 也不在请求头里声明 event-stream（那由 body 的 stream:true 决定，
	// 响应是否分块跟 Accept 无关）。此前我们发 `application/json, text/event-stream`，
	// 是「按流式推理」的产物，与真机不符。
	req.Header.Set("Accept", "application/json")
	// chat 链路交回 net/http 自动 gzip：SSE 长流要走 monitorBody / idle 监控 / 首包计时，
	// 在 do() 里再套一层解码会把三处的时序全打乱。删掉头 = 让 Transport 自己加 gzip 并
	// 透明解压（那时 resp.Header 里不会有 Content-Encoding，do() 的解码分支自然跳过）。
	req.Header.Del("Accept-Encoding")
	// X-Requested-With 只属 chat 族（2026-10-30 真机逐头）。
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	// chat 族 UA 首段恒驼峰 WorkBuddy（SDK buildUserAgent）——CommonHeaders 给的是
	// RPC 族形态，这里改回来。
	req.Header.Set("User-Agent", c.userAgent(a))
	// 链路追踪四头（traceparent / b3 / X-B3-ParentSpanId / acp-connection-id）：
	// 官方由 undici/OTel 每条自动注入，此前我们整族都缺。
	injectTraceHeaders(req)
	// CLI 客户端没有浏览器语义：chat 路径从不发 Origin / Referer / Accept-Language
	// （两版客户端真机逐头对照）。CommonHeaders 为其它路径设了它们，这里剥掉。
	req.Header.Del("Origin")
	req.Header.Del("Referer")
	req.Header.Del("Accept-Language")
	// 官方桌面端 chat 头组（2026-10 解包 app.asar 实测）：X-Product 恒为 SaaS
	// （deploymentType || "SaaS"），IDE 名单独走 X-IDE-Name=WorkBuddy，并带
	// X-Private-Data: true。此前主 chat 路径只发了 UA，缺这四项 —— 与官方客户端
	// 的头组不一致，是 11140 风控的诱因之一。
	// 显式 client_name="SaaS" 保持旧行为（只 X-Product，不设 X-IDE-*）。
	if c.attributionClientName() != "SaaS" {
		// OpenAI Node SDK 指纹头族（misakano7545 `8f7366f2`，两版官方真机对齐）：
		// 官方桌面端是 Electron + `openai` SDK，这批头是 SDK 自己加的，**缺失本身就是
		// 破绽**（真机有、我们没有）。取值照抄实测：js / 6.25.0 / Windows / x64 /
		// node / v22.21.1 / Retry-Count 0（首跳恒 0）。
		req.Header.Set("X-Stainless-Lang", "js")
		req.Header.Set("X-Stainless-Package-Version", "6.25.0")
		req.Header.Set("X-Stainless-OS", "Windows")
		req.Header.Set("X-Stainless-Arch", "x64")
		req.Header.Set("X-Stainless-Runtime", "node")
		req.Header.Set("X-Stainless-Runtime-Version", "v22.21.1")
		req.Header.Set("X-Stainless-Retry-Count", "0")
		// 官方 chat 头组里的 agent 归因（另两处在 desktop 专家路径已设）。
		// 按场景取（ChatMeta.AgentType）：空 = 用户主对话 main，auxiliary = 网关自发
		// 的辅助链（工具探测、摘要）。此前恒发 main，等于让网关自己的调用自称用户主对话。
		if meta.AgentType != "" {
			req.Header.Set("X-Agent-Type", meta.AgentType)
		} else {
			req.Header.Set("X-Agent-Type", agentTypeMain)
		}
		req.Header.Set("X-Agent-Intent", "craft")
		req.Header.Set("X-Product", "SaaS")
		req.Header.Set("X-IDE-Name", "WorkBuddy")
		req.Header.Set("X-IDE-Type", "WorkBuddy")
		req.Header.Set("X-IDE-Version", c.clientVersionFor(a))
		req.Header.Set("X-Private-Data", privateDataFor(a))
	}
	// AccessToken 加锁快照：keepalive 定时刷新会在 a.mu 内改写它，锁外直读构成数据竞争
	// （见 auth.AccessTokenValue 注释）。
	if at := a.AccessTokenValue(); at != "" {
		req.Header.Set("Authorization", "Bearer "+at)
	} else {
		req.Header.Set("X-No-Authorization", "true")
	}
	if a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	} else {
		req.Header.Set("X-No-User-Id", "true")
	}
	// 安全红线：绝不在 chat 请求里携带 X-Refresh-Token。
	// 企业与域头按 realm 分发：CN 走既有分支（EnterpriseID/Domain 原样透传，缺省 X-No-*）；
	// global 账号由 injectGlobalChatHeaders 统一覆写为国际客户端形态
	// （X-No-Enterprise-Id=1 声明无企业 + X-Domain=www.workbuddy.ai 声明国际版域），
	// 且不回退 X-Domain 到登录会话原值——对齐 intl 项目出站头。
	if a != nil && !a.IsGlobal() {
		if a.EnterpriseID != "" {
			req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
		}
		// 不再补 X-No-Enterprise-Id / X-No-Department-Info：官方 chat 链路的真机夹具里
		// **一个 x-no-* 都没有**（`x-no-*` 是未鉴权/未落库端点 —— 登录三端点 —— 的哨兵，
		// 不是 chat 的）。缺企业 ID / 域时宁可不发，也不自造一个官方不发的头。
		if d := a.DomainValue(); d != "" {
			req.Header.Set("X-Domain", d)
		}
	} else {
		c.injectGlobalChatHeaders(req, a)
	}
	// 用量归属头：默认伪造 WorkBuddy 桌面端指纹（client_name="SaaS" 还原旧行为）。
	c.injectAttribution(req, a)
	// 客户端 IP 透传（仅 PassthroughIP=true 且本次请求带 IP）。
	c.injectClientIP(req, clientIP)
	// 设备风控头：auth 每号 > config 全局 > 文件兜底；空则不注入。
	c.injectDeviceToken(req, a)
	// 会话头族（对话/请求/消息/B3 链路），见 injectConversationHeaders。
	c.injectConversationHeaders(req, meta)
	c.injectBaggage(req, meta)
}

// injectGlobalChatHeaders global 账号（无企业 ID）的 chat 专属声明头，对齐 intl 项目
// （ANALYSIS-global-chat-solutions.md）：
//   - X-No-Enterprise-Id: 1  个人账号无企业 ID，显式声明（避免上游按缺省/可疑判定）
//   - X-Domain: www.workbuddy.ai  显式声明国际版域（与 Origin/Referer 同域）
//
// 仅 global realm 注入；CN 账号走既有 X-No-Department-Info 等分支，零回归。
func (c *Client) injectGlobalChatHeaders(req *http.Request, a *auth.Auth) {
	if a == nil || !a.IsGlobal() {
		return
	}
	req.Header.Set("X-No-Enterprise-Id", "1")
	req.Header.Set("X-Domain", "www.workbuddy.ai")
}

// injectConversationHeaders 注入官方客户端会话头族（issue #35 后台聚合）。
// 头族分四层，各司其职：
//   - X-Conversation-ID：会话级，多轮稳定（body 的 conversationId）。空则不发——
//     透传客户端原值优先，客户端没给就不伪造，避免误导后台建错会话。
//   - X-Conversation-Request-ID：**对话轮级聚合主键**，必发。一次 user send 内的
//     所有 tool call/重试/换号/降级复用同一个 → 后台按它聚合成一条（不再碎片化）。
//   - X-Conversation-Message-ID = X-Request-ID：消息级，每条独立（32 位 hex）。
//   - X-Root-Request-ID：= conversationRequestID（根请求追踪）。
//   - X-Trace-ID：入站透传或 = conversationRequestID。
//   - X-B3-TraceId / X-B3-SpanId / X-B3-Sampled：链路族。B3 规范只认 16/32 hex
//     TraceId 与 16 hex SpanId；入站 conversationRequestID 非法时 TraceId 回落
//     messageID（恒 32 hex），SpanId 取 messageID[:16]（每消息新）。
//
// injectBaggage 注入 W3C `baggage` 头，对齐客户端 chat 出站形态（5.9.3 真机逐字）：
//
//	baggage: buddyId=,buddyName=,codebuddy.session_id=<X-Conversation-ID 同值>,
//	         codebuddy.conversation_request_id=<X-Conversation-Request-ID 同值>,
//	         x-agent-runtime=<X-Agent-Runtime 同值>,x-agent-intent=<X-Agent-Intent 同值>
//
// 客户端由 OTel W3CBaggagePropagator 序列化，空值保留 `k=` 形态，所以 buddyId /
// buddyName 恒为空串但仍列在表里（不是漏填）。两个 codebuddy.* 键取本次出站真实值，
// 与同名头保持一致 —— 头体不一致本身就是可判别形态。
// x-agent-runtime / x-agent-intent 也承载在 baggage 里：客户端解析场景时从 baggage
// 读这两项，不发等于告诉上游「这个运行时不知道自己是谁」。
func (c *Client) injectBaggage(req *http.Request, meta ChatMeta) {
	conv := meta.ConversationID
	if conv == "" {
		conv = req.Header.Get("X-Conversation-ID")
	}
	reqID := meta.ConversationRequestID
	if reqID == "" {
		reqID = req.Header.Get("X-Conversation-Request-ID")
	}
	// 真机恒 4 键（2026-10-30 国际 5.9.4 / 国内 5.9.3 双版本抓包）：buddyId / buddyName /
	// codebuddy.session_id / codebuddy.conversation_request_id。此前多塞的
	// x-agent-runtime / x-agent-intent 客户端从不发 —— baggage 是 OTel 传播器序列化的
	// 整体串，成员集合本身可比对，多一个就是另一种形态。
	// conv / reqID 必须过 HeaderSafe —— 与同函数族的 X-Conversation-ID /
	// X-Conversation-Request-ID / X-Root-Request-ID / X-Trace-ID 同一口径。
	// 这两个值来自**客户端请求体**（conversationId / conversationRequestId），
	// 客户端把格式化串塞进去（`"abc\r\nX-Whatever: 1"`）就会让
	// net/http 在写头阶段报 `invalid header field value for "Baggage"` →
	// ChatStreamContext 走传输错误分支（清连接池）→ handler 判「网络抖动」→
	// NoteFailures → 单账号池连续 5 次即降权出池 10 分钟，期间全 503。
	// 一次畸形输入打穿整池，而症状看起来是网络问题。
	req.Header.Set("baggage", "buddyId=,buddyName=,codebuddy.session_id="+HeaderSafe(conv)+
		",codebuddy.conversation_request_id="+HeaderSafe(reqID))
}

func (c *Client) injectConversationHeaders(req *http.Request, meta ChatMeta) {
	convReqID := meta.ConversationRequestID
	if convReqID == "" {
		// 零值 meta（直接调 ChatHeaders 的调用方/测试）也要保证聚合主键必发：
		// 本级补一个 32 hex，调用方（handler）已生成稳定的不走到这里。
		convReqID = session.NewMessageID()
	}
	messageID := session.NewMessageID()
	if meta.ConversationID != "" {
		// 清洗成 header-safe（bug #16）：conversation_id 来自客户端 JSON 原文，
		// 带换行/其它控制字符时 net/http 会在写请求时报 "invalid header field value"
		// → 传输层错误 → 轮转/503，而客户端本身只是 ID 里带了奇怪字符。
		req.Header.Set("X-Conversation-ID", HeaderSafe(meta.ConversationID))
	}
	// 客户端传来的会话头必须清洗（bug 9）：原值含 \r/\n 时 net/http 在写请求阶段
	// 才报 "invalid header field value" → 传输层错误 → 每次轮转都失败 → 最终 503。
	// X-Conversation-ID 早就做了，这两个漏了。
	req.Header.Set("X-Conversation-Request-ID", HeaderSafe(convReqID))
	req.Header.Set("X-Conversation-Message-ID", messageID)
	req.Header.Set("X-Request-ID", messageID)
	req.Header.Set("X-Root-Request-ID", HeaderSafe(convReqID)) // 与 297/305 同口径（报告 #5）
	traceID := meta.TraceID
	if traceID == "" {
		traceID = convReqID
	}
	req.Header.Set("X-Trace-ID", HeaderSafe(traceID))
	b3Trace := convReqID
	if !validTraceID(b3Trace) {
		b3Trace = messageID // 非法 B3 TraceId → 回落恒 32 hex 的消息级 ID
	}
	req.Header.Set("X-B3-TraceId", b3Trace)
	req.Header.Set("X-B3-SpanId", messageID[:16])
	req.Header.Set("X-B3-Sampled", "1")
}

// validTraceID 判断 B3 TraceId 是否合法：16 或 32 位 hex（大小写均可）。
// 官方客户端生成的 conversationRequestId 是 32 位 hex（UUID 去横线），入站透传值
// 可能是任意形状（含横线/超长/非 hex），直接塞进 B3 头会破坏链路关联（issue #35）。
func validTraceID(s string) bool {
	if len(s) != 16 && len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return true
}

// attributionClientName 生效的用量归属名：ClientName 非空取之；
// 空默认 "WorkBuddy"（伪造官方桌面端指纹；显式配 "SaaS" 可还原旧行为）。
func (c *Client) attributionClientName() string {
	if c != nil && c.ClientName != "" {
		return c.ClientName
	}
	return "WorkBuddy"
}

// injectAttribution 注入用量归属头（X-Agent-Purpose / X-IDE-* / X-Product）。
// 仅在 chat/completions 路径生效（ChatHeaders 调用）。
//
// 默认（ClientName 空）即对齐官方 WorkBuddy 桌面端指纹：X-Agent-Purpose="conversation"
// + X-IDE-Name/Type/Product="WorkBuddy" + X-IDE-Version=client_version，上游用量归因
// 不再出现 client/agentPurpose 为空的「网关特征」。显式 ClientName="SaaS" 还原旧行为
// （仅 X-Product="SaaS"，不设 X-IDE-*）；配其他值则四头跟随该值。
func (c *Client) injectAttribution(req *http.Request, a *auth.Auth) {
	name := c.attributionClientName()
	if name == "SaaS" {
		req.Header.Set("X-Product", "SaaS")
		return
	}
	req.Header.Set("X-Agent-Purpose", "conversation")
	req.Header.Set("X-IDE-Name", name)
	req.Header.Set("X-IDE-Type", name)
	// 版本段必须按账号 realm 取（报告 #3）：ChatHeaders 刚按 realm 写好 5.8.4，
	// 这里用不带 realm 的 clientVersion() 会覆盖成 CN 默认 5.8.3 —— global 号的
	// UA 是 5.8.4 而 X-IDE-Version 是 5.8.3，两个头自相矛盾。
	req.Header.Set("X-IDE-Version", c.clientVersionFor(a))
	// X-Product **恒为 SaaS**（官方真机夹具）：此前这里用 IDE name 覆盖成 "WorkBuddy"，
	// 与官方不符 —— X-IDE-Name/Type 才是 "WorkBuddy"，X-Product 是部署形态。
}

// injectClientIP 在 PassthroughIP 开启时把 clientIP 参数透传给上游（三等价头）。
func (c *Client) injectClientIP(req *http.Request, clientIP string) {
	if c == nil || !c.PassthroughIP || clientIP == "" {
		return
	}
	req.Header.Set("X-Forwarded-For", clientIP)
	req.Header.Set("X-Real-IP", clientIP)
	req.Header.Set("X-Client-IP", clientIP)
}

// ExtractClientIP 从入站请求提取客户端 IP 首段（X-Forwarded-For 首段，回落 X-Real-IP）。
func ExtractClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		for i := 0; i < len(xff); i++ {
			if xff[i] == ',' {
				return strings.TrimSpace(xff[:i])
			}
		}
		return strings.TrimSpace(xff)
	}
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		return real
	}
	return ""
}

// hostOf 取 base 的主机名（scheme:// 与路径都去掉）；空 base 回 fallback。
// 用于换域时改写 X-Domain：真机发给谁就写谁。
func hostOf(base, fallback string) string {
	if i := strings.Index(base, "://"); i >= 0 {
		base = base[i+3:]
	}
	if i := strings.IndexByte(base, '/'); i >= 0 {
		base = base[:i]
	}
	if base == "" {
		return fallback
	}
	return base
}

// BillingHeaders billing 接口请求头。
// UA 语义：默认**不设置**（保持现状，Go 客户端自带默认 UA）；仅当显式配置
// c.UserAgent 非空才覆盖——避免默认路径给 billing 引入新的 UA 指纹。
func (c *Client) BillingHeaders(req *http.Request, a *auth.Auth) {
	// AccessToken 加锁快照（同 ChatHeaders：keepalive 可在 a.mu 内改写）。
	req.Header.Set("Authorization", "Bearer "+a.AccessTokenValue())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	c.injectCodeBuddyRequest(req)
	// Accept-Language 按 realm 切（D5，billing 域未走 CommonHeaders，单独注入）。
	req.Header.Set("Accept-Language", acceptLanguageFor(a))
	if c != nil && c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	} else if ua := c.checkinUA(a); ua != "" && isCheckinPath(req.URL.Path) {
		req.Header.Set("User-Agent", ua)
	} else if ua := c.billingUA(a); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	if a.UID != "" {
		req.Header.Set("X-User-Id", a.UID)
	}
	if a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
		req.Header.Set("X-Tenant-Id", a.EnterpriseID)
	}
	if d := a.DomainValue(); d != "" {
		req.Header.Set("X-Domain", d)
	}
	// 设备风控头：billing 域（report/travel/balance/checkin）同样注入。
	c.injectDeviceToken(req, a)
	// X-Client-* 身份头：billing 真机同样带（3/3 条 resource-summary 全有），
	// 与 RPC 层同口径按 realm 隔离。
	c.injectClientIdentityHeaders(req, a)
}

// RefreshHeaders refresh 端点专属头（X-Refresh-Token 只允许出现在这里）。
func (c *Client) RefreshHeaders(req *http.Request, a *auth.Auth) {
	c.CommonHeaders(req, a)
	// 加锁读（bug #13）：同文件其它头都走 AccessTokenValue/DomainValue/RefreshTokenValue，
	// 这一处是唯一直读 —— 一旦调用方按签名传池内的 *auth.Auth（AuthByUID 返回的
	// 就是同一对象），就会与 RefreshToken 在 a.mu 内改字段形成数据竞争。
	req.Header.Set("X-Refresh-Token", a.RefreshTokenValue())
	if a.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", a.EnterpriseID)
	}
	// X-Auth-Refresh-Source 对齐官方客户端 refresh 渠道标识 "plugin"（D3）。
	req.Header.Set("X-Auth-Refresh-Source", "plugin")
}
