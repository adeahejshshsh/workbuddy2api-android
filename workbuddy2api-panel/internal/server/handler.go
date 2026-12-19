// Package server 暴露 OpenAI 兼容 HTTP 接口，内部驱动 pool 挑号 + upstream 转发。
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/httpauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/prompt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/proxypool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/ratelimit"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// Config handler 依赖。
type Config struct {
	Pool     *pool.Pool
	Upstream *upstream.Client
	// ProxyPool 代理池实例（可选）：仅供 /healthz/proxy 与面板观测。未注入时该探针
	// 返回 configured=false（不适用），不会误报。
	ProxyPool *proxypool.Manager
	APIKey    string // 空 = 不鉴权（静态值；与 Live 同时给出时 Live 优先）
	// MetricsEnabled 为 true 才注册 GET /metrics（Prometheus 文本）。缺省关闭：
	// 指标里含池健康分布，不该默认对外暴露。
	MetricsEnabled bool
	MaxRotate      int // 单请求最多换号次数，默认 3
	// ModelsHidden 模型黑名单（上游 PR #225）：裸名=两域都藏；"cn:x"/"global:x"=只藏该域。
	// 生效点：/v1/models 列表过滤 + chat 点名拒绝（400 model_unavailable）。
	// ModelsAllowed 模型白名单（issue #68）：与 ModelsHidden 对称的「可能可见」集合。
	// 空/全空条目 = 不启用（默认放行所有模型）。
	ModelsAllowed []string
	ModelsHidden  []string
	// Session 会话粘性路由器（可选；nil = 关闭粘性，纯 Pick 轮换）。
	Session *session.Router
	// StickyCount 返回当前粘性会话绑定数（供 /status）；nil 时报告 0。
	StickyCount func() int
	// StickyMaxMessages 消息条数超过该值的请求不参与粘性绑定（0 = 不限，默认）。
	// 见 session.TooLongForStick：超长 body 在长连接上更易断连，钉死同号会让重试
	// 重演失败。默认关闭——开启后这类对话每轮 miss 前缀缓存。
	StickyMaxMessages int
	// RedisMode 观测字段（"upstash" / "noop"），供 /status 透出。
	RedisMode    string
	SoftCooldown time.Duration // 429/限流文案软冷却基数，默认 600s（连续触发指数退避，封顶 soft_rate_max）
	// DailyBudget 日预算上限（credit）；0 = 不限。BurstCreditLimit / CacheLowRate 见
	// budget.go：前者是 5 分钟窗口的突发积分闸，后者是连续低缓存命中率闸（均 0 = 关）。
	DailyBudget float64
	// BudgetStateFile 积分闸累计值的落盘路径；空 = 只存内存（测试/旧行为）。
	// 落盘解决的是「单实例重启清零」：崩溃循环下唯一的成本止损线等于不存在。
	BudgetStateFile string
	// BlockedDumpDir 11128（content_blocked）最终失败时落一份出站请求体的目录。
	// 空 = 不落盘（测试/嵌入用法）。这条错误是上游按「连续原文指纹」判的，
	// 只换提示词、摘工具描述还不够时必须看实际发出去的字节才能定位。
	BlockedDumpDir   string
	BurstCreditLimit float64
	CacheLowRate     float64
	// MaxBodyMB 所有入站读体端点的请求体上限（MB）。**0 = 用 32MB 安全上限**，
	// 不是「不限制」——单一事实来源见 bodylimit.go 的 bodyLimitFallbackMB
	// （ReadTimeout 只限时间不限体积，没有别的兜底，一个畸形请求就能 OOM 打死进程
	// 并连带断掉所有在途 SSE）。
	MaxBodyMB   int
	RefreshSkew time.Duration // token 提前刷新窗口，默认 10m

	// ModelFallback 模型降级路由表（pool.model_fallback）：key = 请求模型（裸名或带域
	// 前缀均可），value = 6004 限流时改用的等价模型。空/nil = 不降级（老行为）。
	// 只对 6004 模型级限流生效；降级不写持久状态，冷却到期自动回原模型。
	ModelFallback func() map[string]string
	// ModelLimits 模型限流映射 tracker（可选；nil = 未启用，全部判定与降级链跳过，
	// 老行为逐字节不变）。与面板注入的是同一个实例：本地强制用的策略就是面板上
	// 那份，否则会出现「面板显示超额、请求照样放行」。
	ModelLimits *ratelimit.Tracker

	// IPBlacklist 入站 IP 黑名单原始条目（config security.ip_blacklist，issue #244；
	// Live 为 nil 的裸用/测试路径经 loadLive() 归一化后使用）。
	IPBlacklist []string

	// ModelsAliases 模型映射原始条目（models.aliases，"客户端名=真实名"，issue #30）。
	// 运行时用 livecfg.NormalizeModelAliases 归一化后查（Live 为 nil 的裸用路径也走这里）。
	ModelsAliases []string

	// ModelsRoutes 模型路由原始条目（config models.routes，对齐上游 #20；Live 为 nil
	// 的裸用/测试路径由 routeModelTarget 回落到这里）。切片与配置共享，只读。
	ModelsRoutes []livecfg.ModelRoute

	// Panel 管理面板 handler（可选；nil = 不挂载）。挂载在 /panel/ 前缀下，
	// 面板自带 Bearer 鉴权（同一 api_key）与内嵌静态资源，主路由只做转发。
	Panel http.Handler

	// Live 运行期可变配置（面板在线改 api_key / soft_rate / 脱敏开关时立即生效）。
	// nil 时回退静态字段（测试与裸用场景）。
	Live *livecfg.Holder

	// PromptMode "custom"（网关用自有提示词替换 system）/ "passthrough"（透传）。
	PromptMode string
	// PromptText custom 模式下注入的系统提示词文本（来自 config.PromptText）。
	PromptText string
	// PromptIdentityOverrideEnabled 仅在 passthrough/append 的非降级期，替换客户端
	// 开头 system/developer 里以 "You are " 开头的身份首句。
	PromptIdentityOverrideEnabled bool
	// PromptIdentityOverrideText 替换后的首句（空值使用 prompt.DefaultHarnessIdentity）。
	PromptIdentityOverrideText string

	// GlobalEnabled global realm 路由开关（config global.enabled，缺省 true）。
	// handler 侧第三道闸（与 main 注入 auth 开关、upstream.GlobalEnabled 呼应）：
	// false（显式逃生门）时即便 auth realm=global 也不提供 global: 模型名
	// （modelList 不列 global 名单）。
	GlobalEnabled bool

	// Usage 逐请求用量记录器（可选；nil = 不记录）。
	// 在 recordAttempt 这一唯一汇聚点调用，因此流式/非流式、成功/失败都会计入，
	// 且与 pool 的每账号累计器同源，两条口径不会漂移。
	Usage *usage.Recorder

	// RequestLog 请求指标与脱敏 JSONL 归档（可选；nil = 不记录）。
	RequestLog *reqlog.Recorder

	// HeadKeepalive 等上游首帧期间的 SSE 注释帧间隔（server.head_keepalive）。
	// 0 = 关闭（回到「首帧否决窗口内零字节」的旧行为）。见 headkeepalive.go。
	HeadKeepalive time.Duration

	// PseudoStream 伪流式开关（server.pseudo_stream）。见 chatCompletions 流式分支。
	PseudoStream bool

	// BusyRetry 6020/6021 渠道排队时，先在网关内按上游 retry_after 等一轮再试一次
	// （features.busy_retry，默认开）。见 chatCompletions 的 ErrUpstreamBusy 分支。
	BusyRetry bool

	// BusyWaitMax 单次排队等待上限（features.busy_wait_seconds，默认 60s）。
	// <=0 = 不等，直接把排队交给客户端按 Retry-After 退避。
	BusyWaitMax time.Duration

	// RecordClientInfo 是否在请求日志里记录调用来源（客户端 IP / User-Agent）。
	// 来自 logging.request_client_info（缺省 true）；关闭时 reqlog 事件的来源字段
	// 保持为空，归档与面板都不出现来源信息。
	RecordClientInfo bool
	// RecordContext 是否把会话上下文（system + messages / 出图 prompt）记入请求事件。
	// 来自 logging.request_archive_context（缺省 false）：比 IP/UA 敏感得多——那是
	// 用户的实际对话内容，所以缺省不开。
	RecordContext bool

	// TTSEnabled / ASREnabled 官方语音端点的静态回退（features.tts_enabled / asr_enabled）。
	TTSEnabled bool
	ASREnabled bool
	// EmbeddingsEnabled 实验特性 /v1/embeddings 开关的静态回退（features.embeddings_enabled）。
	// Live 非 nil 时以热快照为准；裸用/单测路径用本字段。
	EmbeddingsEnabled bool
	// ToolOnlyRescue 「说一句就收尾」的安全续写（features.tool_only_rescue），缺省关闭。
	ToolOnlyRescue bool
	// WatermarkStripEnabled 去水印（裁白边）端点与 MCP 工具的总开关，缺省关闭。
	// 关着时端点回 403、MCP 工具不出现在 tools/list 里，其它生成接口不受影响。
	WatermarkStripEnabled bool

	// Shape 大请求体图片整形（去重/限量/按预算丢最旧，见 shape.go）。
	// 零值 = 关闭；启动时从 WB2A_SHAPE_* 读取（默认不设 = 完全维持现状）。
	Shape ShapeOptions

	// RepairDeferredToolArgs 实验特性：修复 DeferredToolCall 的残缺参数
	// （features.repair_deferred_tool_args，默认关闭；启动时读取）。见
	// internal/upstream/tool_arg_repair.go。只影响 function.name == DeferredToolCall
	// 的调用，其它工具零改写。
	RepairDeferredToolArgs bool
	// AdminEnabled 为 true 才注册 POST /admin/tasks/{name}/run。缺省关闭。
	AdminEnabled bool
	// AdminAPIKey 运维面（/status、/admin/*）专用密钥。空 = 回退到 APIKey（旧行为）。
	//
	// 为什么要分：APIKey 是要发给下游客户端与 Agent 的，而 /status 会回全池账号
	// （uid/昵称/积分/模型冷却/成本表），admin 一开还能对所有账号触发上游动作。
	// 一把 key 同时打通客户端面、状态面与运维面 = 任何一次客户端 key 泄漏都等于
	// 全池清单 + 运维写操作一起泄漏。
	AdminAPIKey string
	// Tasks 手动补跑排程的入口（*scheduler.Scheduler 满足它）。nil 时开了 admin 也回 503。
	Tasks TaskRunner
	// GrowthRunner 成长任务队列的执行体（面板 panel.RunGrowthQueueOnce）。调度器只有
	// 排程时机、没有执行体，所以它单独注入；nil 时 /admin/tasks/growth/run 回 404。
	GrowthRunner func()
	// Audit /admin 操作审计日志（可选；nil = 不记）。见 admin_audit.go。
	Audit *AuditLog

	// RestrictionHold 11140 风控连坐的全池暂停时长（upstream.restriction_hold_seconds，
	// 默认 1800s；0 = 只保留「命中即停手」）。见 restrict.go。启动时读取。
	RestrictionHold time.Duration

	// ThreeDEnabled 混元 3D 生成开关的静态回退（features.three_d_enabled，默认关闭）。
	// Live 非 nil 时以热快照为准。
	ThreeDEnabled bool
}

// loadLive 返回当前运行期快照；Live 为 nil 时用静态字段合成。
func (h *Handler) loadLive() livecfg.Snapshot {
	if h.cfg.Live != nil {
		return h.cfg.Live.Load()
	}
	return livecfg.Snapshot{
		APIKey: h.cfg.APIKey,
		// W2-01：fallback 结构必须带上 AdminAPIKey。漏了它时 withAdminAuth 每请求
		// 都读到空串，配了 admin_api_key 的裸用路径（Live == nil）会退回客户端 key。
		AdminAPIKey:           h.cfg.AdminAPIKey,
		SoftCooldown:          h.cfg.SoftCooldown,
		RecordClientInfo:      h.cfg.RecordClientInfo,
		RecordContext:         h.cfg.RecordContext,
		EmbeddingsEnabled:     h.cfg.EmbeddingsEnabled,
		TTSEnabled:            h.cfg.TTSEnabled,
		ASREnabled:            h.cfg.ASREnabled,
		WatermarkStripEnabled: h.cfg.WatermarkStripEnabled,
		ToolOnlyRescue:        h.cfg.ToolOnlyRescue,
		ThreeDEnabled:         h.cfg.ThreeDEnabled,
		IPBlacklist:           livecfg.NormalizeIPBlacklist(h.cfg.IPBlacklist),
		ModelRoutes:           h.cfg.ModelsRoutes,
	}
}

// softCooldown 返回当前生效的软冷却基数（热改优先，<=0 回退默认）。
func (h *Handler) softCooldown() time.Duration {
	if d := h.loadLive().SoftCooldown; d > 0 {
		return d
	}
	if h.cfg.SoftCooldown > 0 {
		return h.cfg.SoftCooldown
	}
	return 600 * time.Second
}

// notFoundCooldown 上游 404 的固定短冷却时长。
// 与 SoftCooldown 分流的原因：404 是上游**偶发**路径缺失，不是"本账号在限流"，
// 若共用 soft_rate（600s 起 + 指数升级），一次偶发 404 会把好账号罚 10 分钟并逐次加倍。
// 故固定 60s 防雪崩即可，不随 soft_rate 配置、也不参与软退避指数。
const notFoundCooldown = 60 * time.Second

// gatewayUnauthorizedReason 网关 401（无效 token）达阈禁用时写入 state.json 的 reason。
// 与 12153 分开写：面板的「禁用原因」是运维第一手线索——看到 12153 会去查 refresh
// 链路，而网关 401 是 token 被边缘直接判无效，只能重新登录。
const gatewayUnauthorizedReason = "401 invalid token (re-login required)"

// ServiceName 网关身份标识。经 /healthz 响应体 service 字段与 X-Service 头同时透出：
// 宿主（如 workbuddy-switch 托管网关子进程）探测同端口的旧服务/其他服务时，对方即使
// 返回 2xx 也不带本标识，宿主据此可识别"假成功"。
const ServiceName = "workbuddy2api"

// Handler 主路由。
type Handler struct {
	cfg Config
	mux *http.ServeMux
	// aliasOnce/aliasTable models.aliases 的归一化查找表，惰性构造一次（review #13）。
	aliasOnce  sync.Once
	aliasTable map[string]string
	rescue     rescueMemory
	// budget 日预算 + 突发积分闸 + 缓存率闸（budget.go）。
	budget *dailyBudget
	// taskMu/taskRunning /admin/tasks/{name}/run 的在跑标记（同名任务不并发，
	// 重复提交回 409）。见 admin_tasks.go。
	taskMu      sync.Mutex
	taskRunning map[string]bool
	// videoLedger 视频任务 → 提交账号的台账（见 videos.go）：任务只对提交它的账号可见，
	// 上游账号结构里没有可反推的租户 id，只能自己记。进程内状态、重启清零。
	// 台账未命中的 task_id 走有界探测自愈（见 videos_probe.go）。
	videoLedger *videoTaskStore
	// videoProbe 台账里没有的任务的探测状态（负缓存 / 全局限速 / 暂停），见 videos_probe.go。
	videoProbe taskProber
	// threeDLedger / threeDProbe 3D 任务台账与探测状态，语义同视频（见 three_d.go / probe.go）。
	threeDLedger *threeDTaskStore
	threeDProbe  taskProber
	// respStore Responses 有状态档案（store=true / previous_response_id / 子资源
	// GET,DELETE,cancel,input_items）。进程内 TTL 表，重启即丢、不跨副本，语义见
	// responses.go 末尾 responses_store 段落。
	respStore *responsesStore
	// wafIP WAF IP 级拦截状态机（fail-fast，wafip.go）：短窗多号 WAF 403 →
	// 激活期轮转遇 WAF 403 直接终止（不放大请求量）。进程内状态、重启清零。
	wafIP wafIPGate
	// restrict 11140 风控连坐保护（restrict.go）：同一窗口内多个账号被上游判
	// 「异常行为」就全池暂停派发。与 wafIP 是两个信号源（见 restrict.go 文件头）。
	restrict restrictionGate
}

// NewHandler 构建 handler。
func NewHandler(cfg Config) *Handler {
	if cfg.MaxRotate <= 0 {
		cfg.MaxRotate = 3
	}
	if cfg.SoftCooldown <= 0 {
		cfg.SoftCooldown = 600 * time.Second // 软限流基数（连续触发按指数退避放大）
	}
	if cfg.RefreshSkew <= 0 {
		cfg.RefreshSkew = 10 * time.Minute
	}
	if cfg.PromptMode == "" {
		// 与 config.Load 的缺省对齐（bug 11）：以前这里是 custom，而 config 层缺省
		// passthrough —— 走 config.Load 的路径看不出来，但任何裸用 NewHandler 的
		// 场景（测试/工具/二次开发）拿到的是 custom，而 custom 在 PromptText=="" 时
		// 什么都不做，语义正好相反；哪天有人给 PromptText 赋值就会静默替换掉所有
		// 客户端的 system，排查半天找不到开关。
		cfg.PromptMode = "passthrough"
	}
	if cfg.PromptMode == "custom" && cfg.PromptText == "" {
		log.Printf("WARN: [server] prompt.mode=custom 但 prompt.text 为空：本次不会改写客户端 system（疑似配置漏项）")
	}
	h := &Handler{cfg: cfg, mux: http.NewServeMux(), budget: newDailyBudget(cfg.DailyBudget, cfg.BudgetStateFile),
		videoLedger: newVideoTaskStore(),
		// 两个探测器各用一套参数，互不抢占额度（见 probe.go / videos_probe.go / three_d_probe.go）。
		videoProbe:   newTaskProber(videoProbeConfig),
		threeDLedger: newThreeDTaskStore(),
		threeDProbe:  newTaskProber(threeDProbeConfig),
		respStore:    newResponsesStore()}
	// 突发积分闸 / 缓存率闸（review 移植 58262f31）：0 = 关闭。
	h.budget.setGuards(cfg.BurstCreditLimit, cfg.CacheLowRate)
	h.mux.HandleFunc("POST /v1/chat/completions", h.withAuth(h.chatCompletions))
	// Codex Responses 入站：请求体转 chat 内核，回程按 Responses 事件族下发
	// （reasoning_summary_* / response.output_text.delta / response.completed）。
	h.mux.HandleFunc("POST /v1/responses", h.withAuth(h.responses))
	// Codex 在 supports_websockets/prefer_websockets 时先探 GET /v1/responses 升级 WS。
	// 本网关不做连接内 previous_response_id 复用，回 426 让它**立刻且粘性**回落 HTTPS
	// （见 responses.go:responsesWebsocketUnsupported）。
	h.mux.HandleFunc("GET /v1/responses", h.withAuth(h.responsesWebsocketUnsupported))
	// Responses 子资源：只有显式 store=true（或带 previous_response_id 续链）的请求
	// 才有档案，其余一律 404（见 responses.go 的 responses_store 段落）。
	h.mux.HandleFunc("GET /v1/responses/{response_id}", h.withAuth(h.responsesGet))
	h.mux.HandleFunc("DELETE /v1/responses/{response_id}", h.withAuth(h.responsesDelete))
	h.mux.HandleFunc("POST /v1/responses/{response_id}/cancel", h.withAuth(h.responsesCancel))
	h.mux.HandleFunc("GET /v1/responses/{response_id}/input_items", h.withAuth(h.responsesInputItems))
	// 图像端点：文生图 / 图生图。上游图像模型不进**对话**列表（选了会 11102），
	// 模型名按 realm 前缀路由、不走目录校验（见 images.go）。
	h.mux.HandleFunc("POST /v1/images/generations", h.withAuth(func(w http.ResponseWriter, r *http.Request) { h.images(w, r, false) }))
	h.mux.HandleFunc("POST /v1/images/edits", h.withAuth(func(w http.ResponseWriter, r *http.Request) { h.images(w, r, true) }))
	// 出视频（异步任务）：提交后可 wait=true 阻塞到出片，或拿 task_id 走查询端点。
	// 任务只对**提交它的账号**可见（见 videos.go 的台账）。
	// POST /v1/videos 与 GET /v1/videos/{id}/content 是 OpenAI Videos 资源的标准路径，
	// 与下面三条自解释路径共用同一份实现（OpenAI 那套已于 2026-09-24 关停，形状仍在 SDK 里）。
	h.mux.HandleFunc("POST /v1/videos", h.withAuth(h.videos))
	h.mux.HandleFunc("POST /v1/videos/generations", h.withAuth(h.videos))
	h.mux.HandleFunc("POST /v1/videos/tasks", h.withAuth(h.videoTasks))
	h.mux.HandleFunc("GET /v1/videos/{task_id}/content", h.withAuth(h.videoContent))
	h.mux.HandleFunc("GET /v1/videos/{task_id}", h.withAuth(h.videoTask))
	h.mux.HandleFunc("POST /v1/3d/generations", h.withAuth(h.threeDGenerations))
	h.mux.HandleFunc("POST /v1/3d/tasks", h.withAuth(h.threeDTasks))
	h.mux.HandleFunc("GET /v1/3d/{job_id}", h.withAuth(h.threeDTasks))
	// 去水印（裁白边）：默认关闭（features.watermark_strip_enabled）。
	// 关着时回 403，MCP 的 strip_watermark 工具也不出现。
	h.mux.HandleFunc("POST /v1/images/strip-watermark", h.withAuth(h.watermarkStrip))
	// MCP（Model Context Protocol）：POST /mcp，JSON-RPC 2.0，无状态、无 SSE 流。
	// 把生图/改图/出视频/查任务包成工具面，agent 客户端配一个 URL 就能用。
	h.mux.HandleFunc("POST /mcp", h.withAuth(h.mcpPost))
	h.mux.HandleFunc("GET /mcp", h.mcpMethodNotAllowed)
	// 官方 agenttool 联网检索的网关透传（非对话端点，与 images 同套取号/失败处置）。
	h.mux.HandleFunc("POST /v1/search", h.withAuth(h.search))
	// DeepSeek Fetch API 形状（DSH 的 web-deepseek-api 把 /search 与 /fetch 指向同一 base）。
	h.mux.HandleFunc("POST /v1/fetch", h.withAuth(h.fetch))
	h.mux.HandleFunc("POST /v1/embeddings", h.withAuth(h.embeddings))
	// Anthropic Messages 入站（Claude Code 等只认这套协议），/messages 为官方无前缀别名。
	// 鉴权走 withAnthropicAuth：官方 SDK 用 x-api-key，不是 Bearer。
	// 实验特性：水印裁切（features.watermark_strip_enabled，默认关闭；关着时回 403）。
	// 实验特性：官方语音端点（features.tts_enabled / asr_enabled，默认关闭；关着时回 403）。
	// 协议来自官方桌面端包的静态反查（见 upstream/speech.go 文件头），已用真号跑通 TTS→ASR。
	h.mux.HandleFunc("POST /v1/audio/speech", h.withAuth(h.speech))
	h.mux.HandleFunc("POST /v1/audio/transcriptions", h.withAuth(h.transcriptions))
	h.mux.HandleFunc("POST /v1/messages", h.withAnthropicAuth(h.messages))
	h.mux.HandleFunc("POST /messages", h.withAnthropicAuth(h.messages))
	// count_tokens：Claude Code 上下文将满时先调它决定要不要压缩；上游没有计数接口，
	// 只能本地估算。缺这个端点客户端直接报错。
	h.mux.HandleFunc("POST /v1/messages/count_tokens", h.withAnthropicAuth(h.countTokens))
	h.mux.HandleFunc("POST /messages/count_tokens", h.withAnthropicAuth(h.countTokens))
	// DeepSeek 官方形状的别名：官方文档的端点是 {base}/v1/tools/search 与
	// {base}/v1/tools/fetch，与上面两条同一份实现（形状差异见 search.go 的兼容层）。
	// 别名不是「风格冗余」：dsh-free-search 的 deepseekToolsEndpoint() 会把用户填的
	// .../v1 强制改写成 .../v1/tools/search，用户无法靠配置绕开；照官方文档填 base
	// 的客户端同样只会打这个路径。缺了它，这些调用方只能靠「粘贴完整端点」绕。
	h.mux.HandleFunc("POST /v1/tools/search", h.withAuth(h.search))
	h.mux.HandleFunc("POST /v1/tools/fetch", h.withAuth(h.fetch))
	// POST /v2/chat/busy：官方客户端的「模型忙」预检（国区上游 200、国际版上游 404，
	// 见 busy.go 文件头）。本地按池台账算，不打上游。
	h.mux.HandleFunc("POST /v2/chat/busy", h.withAuth(h.chatBusy))
	// 双协议共用端点：官方 Anthropic SDK 列模型走 x-api-key（与 messages 同一套），
	// 只挂 Bearer 会让同一份密钥「能对话、列不出模型」。
	h.mux.HandleFunc("GET /v1/models", h.withDualAuth(h.models))
	// Codex 原生模型目录（issue #406）：{"models":[...]}，供 Codex 桌面端的 model_catalog_url 拉取。
	h.mux.HandleFunc("GET /codex/models", h.withAuth(h.codexModels))
	h.mux.HandleFunc("GET /v1/capacity", h.withAuth(h.capacity))
	h.mux.HandleFunc("GET /status", h.withAdminAuth(h.status))
	if h.cfg.MetricsEnabled {
		h.mux.HandleFunc("GET /metrics", h.withAuth(h.promMetrics))
	}
	h.mux.HandleFunc("GET /healthz", h.healthz)
	// 认证债务 / 代理池健康是两条独立的告警维度：用 HTTP 状态码给 Kuma 这类探活直接用，
	// 不必依赖 JSON path 查询（不同版本面板的 JSON 断言支持不一致）。
	h.mux.HandleFunc("GET /healthz/auth", h.healthzAuth)
	h.mux.HandleFunc("GET /healthz/proxy", h.healthzProxy)
	// 存活探针（bug P2-2）：/healthz 是「可服务」语义（池里没有可用账号就 503），
	// 用它做容器健康检查会让"刚起来还没加账号"的容器永远 unhealthy，
	// 下游 depends_on: service_healthy 直接永久卡住。进程活着就该 2xx，用 /livez。
	h.mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Service", ServiceName)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": ServiceName})
	})
	if cfg.Panel != nil {
		h.mux.Handle("/panel/", cfg.Panel) // /panel → /panel/ 由 ServeMux 自动重定向
		// 根路径直达面板：面板 HTML 里的资源是同目录相对路径（theme.js / app.js），
		// 直接把 HTML 挂在 "/" 会让它们解析成 /theme.js 而 404。所以这里 302 到
		// /panel/，地址栏输入 http://127.0.0.1:7863 就够了。
		h.mux.HandleFunc("GET /{$}", panelRootRedirect)
	}
	// 手动补跑排程（缺省关闭）：运维「这次签到没跑成功，重来一遍」的唯一入口。
	// 挂在 withAuth 之内，再套一层审计（开了才落盘）。
	if cfg.AdminEnabled {
		h.mux.HandleFunc("POST /admin/tasks/{name}/run",
			h.withAdminAuth(h.audit("task.run", auditPathValue("name"), h.adminTaskRun)))
	}
	return h
}

// panelRootRedirect 把根路径跳到面板目录，保留查询串（?minis=1 之类）。
func panelRootRedirect(w http.ResponseWriter, r *http.Request) {
	target := "/panel/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// traceFinalStatus 请求出口的记账状态码（W1A3-05）。
//
// 进表的标准是「**任何被代理到上游的 POST**」，不是「会不会扣积分」：出图/出视频/3D
// 按上游回执扣积分，不进台账等于面板拿不到这笔钱（issue #249）；检索/抓取/嵌入不扣
// 积分，但同样是一次真实的出网调用，不进台账就成了「出问题面板零痕迹」的盲区
// （issue #275：8 天 22573 条归档里 /v1/search 与 /v1/fetch 一条都没有，免费检索
// 的调用量、失败率、耗时、来源 IP/UA 全部不可见）。这两类只是 credit 记 0，不影响
// 任何记账口径。DeepSeek 形状的别名（/v1/tools/search、/v1/tools/fetch）打的是同一
// 份实现，同样在表内——漏掉它们等于给同一能力留一个「查不到」的后门。
//
// 此前一律记 500，把中断率统计成 5xx、把排障引向「漏写/panic」。
// 返回 (status, 是否要打 WARN)。
func traceFinalStatus(obsStatus int, trace *requestTrace, ctxErr error) (int, bool) {
	if obsStatus != 0 {
		return obsStatus, false
	}
	if trace != nil && trace.stat != nil && trace.stat.outcome == reqlog.OutcomeInterrupted {
		return 499, false // nginx 口径：client closed request
	}
	// stat 还没建、或没走到那个分支就被掐断（如预算闸之前的读体阶段）：
	// 请求上下文已取消同样说明是调用方断开。
	if ctxErr != nil {
		return 499, false
	}
	return http.StatusInternalServerError, true
}

// isChatEntry 入站协议路径：/v1/responses 与 /v1/messages（含 /messages 别名）经
// r.Clone 转进 chatCompletions 内核，与直连的 /v1/chat/completions 共用同一套
// 行日志/归档/来源采集/X-Request-Id——四者一视同仁，别再按单路径放行（Codex 走
// /v1/responses，曾因此整类请求无来源、不入归档）。图像两条端点不是转协议，但同样
// 要进归档（出图也要看得到谁在打、扣了多少），故一并列入。
func isChatEntry(path string) bool {
	switch path {
	case "/v1/chat/completions", "/v1/responses", "/v1/messages", "/messages",
		"/v1/images/generations", "/v1/images/edits",
		// 出视频也是「会真扣积分」的入站写操作：不纳入归档的话面板里看不到谁在打、
		// 扣了多少（videos.go 自己记账，但 requestTrace 要在这一层才有）。
		// W1A3-03：OpenAI Videos 资源的标准路径 POST /v1/videos 与 /generations、
		// /tasks 注册的是同一个 h.videos（真扣积分），此前漏在白名单外 —— 该路径
		// 没有 X-Request-Id、不进 reqlog 归档、也没有 stdout 流水行。
		"/v1/videos", "/v1/videos/generations", "/v1/videos/tasks",
		"/v1/3d/generations", "/v1/3d/tasks",
		"/v1/search", "/v1/fetch", "/v1/tools/search", "/v1/tools/fetch", "/v1/embeddings",
		"/v1/audio/speech", "/v1/audio/transcriptions":
		return true
	}
	return false
}

// admitBudget 判积分闸并按请求方协议回错误形状；返回 false 表示已拒绝并写好响应。
//
// Anthropic 侧按 Anthropic 口径回（type: error / rate_limit_error）：那类 SDK 解析不了
// OpenAI 的 {"error":{"code":…}}，会当成「网关坏了」而不是「你超预算了」。
func (h *Handler) admitBudget(w http.ResponseWriter, r *http.Request) bool {
	ok, why := h.budget.admit()
	if ok {
		return true
	}
	// 不回 used/limit：这条响应可能被任何持有（或未持有）key 的调用方看到，
	// 成本水位属于运维信息，走 admin 专用的 /status 看。
	code, msg := "daily_budget_exceeded",
		"daily credit budget exhausted (resets at 00:00 CST); see /status for details"
	if why != "" {
		// 快速闸的拒因自带可读说明，别和「当日用光」混成一句话
		code, msg = "credit_guard_tripped", why
	}
	switch r.URL.Path {
	case "/v1/messages", "/messages":
		writeAnthropicError(w, http.StatusTooManyRequests, "rate_limit_error", msg)
	default:
		writeOpenAIError(w, http.StatusTooManyRequests, code, msg)
	}
	return false
}

// ipBlocked 报告入站请求是否命中 security.ip_blacklist（issue #244）。
func (h *Handler) ipBlocked(r *http.Request) bool {
	return h.loadLive().IPBlacklist.Blocks(requestClientIP(r))
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 本地页面跨域（applyCORS，见文件末尾）：CORS 头必须在任何 WriteHeader 之前落，401/403 与
	// 流式响应也要让浏览器读得到真实错误。面板 / admin 是管理面、与网关同源，
	// 刻意不回 CORS——放开等于让同机任意网页借管理员密钥读面板数据、改配置。
	// 预检不带凭据，直接 204；非本地来源不写头，照常落到下面的路由（浏览器读不到响应）。
	if p := r.URL.Path; !strings.HasPrefix(p, "/panel/") && !strings.HasPrefix(p, "/admin/") {
		if origin := r.Header.Get("Origin"); origin != "" && applyCORS(w.Header(), origin, strings.TrimSpace(h.loadLive().APIKey) != "") {
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
	}
	// 入站 IP 黑名单（issue #244）：整站第一道闸，先于鉴权与请求日志——被拦的扫描
	// 流量不选号、不写日志（要的就是不再刷屏，记下来正是要被清掉的那种噪音）。
	// /healthz 与 /panel/ 豁免：坏规则不能让探活失败触发重启，也不能把运维自己关在
	// 门外（面板是唯一的在线恢复入口）。
	if p := r.URL.Path; p != "/healthz" && !strings.HasPrefix(p, "/healthz/") && !strings.HasPrefix(p, "/panel/") && h.ipBlocked(r) {
		writeOpenAIError(w, http.StatusForbidden, "ip_blocked", "client IP is blocked by gateway policy")
		return
	}
	// 积分闸**不能放在这里**：ServeHTTP 跑在 withAuth / withAnthropicAuth 之前，
	// 未鉴权请求也能读到「used X of Y」并把 budget.rejected 计数打脏。改为在各
	// 真正烧积分的 handler 开头判（chatCompletions / images / videos）——那些点
	// 都在鉴权之后，且 messages/responses 经 chatCompletions 自动覆盖。
	if h.cfg.RequestLog != nil && r.Method == http.MethodPost && isChatEntry(r.URL.Path) {
		trace := &requestTrace{id: reqlog.NewRequestID(), start: time.Now(), path: r.URL.Path}
		if h.loadLive().RecordClientInfo {
			trace.captureClientInfo(r)
		}
		r = r.WithContext(context.WithValue(r.Context(), requestTraceKey{}, trace))
		obs := &responseObserver{ResponseWriter: w}
		w.Header().Set("X-Request-Id", trace.id)
		h.cfg.RequestLog.Begin()
		defer func() {
			status, warn := traceFinalStatus(obs.status, trace, r.Context().Err())
			if warn {
				log.Printf("WARN: [server] %s 未写任何响应即返回（panic 或漏写），按 500 记账 request_id=%s",
					r.URL.Path, trace.id)
			}
			h.cfg.RequestLog.Record(trace.event(status))
		}()
		h.mux.ServeHTTP(obs, r)
		return
	}
	h.mux.ServeHTTP(w, r)
}

// withDualAuth 鉴权同时接受 Bearer 与 Anthropic 的 x-api-key，并按请求方协议回错误
// 形状：Anthropic SDK 会把 OpenAI 的 {"error":{"code":"invalid_api_key"}} 解析成
// 「网关坏了」，而 OpenAI 客户端反过来也认不出 Anthropic 的 {"type":"error"}。
//
// 401 的形状按「带没带 anthropic 侧的头」选，不猜客户端身份——猜错比不猜更糟。
func (h *Handler) withDualAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httpauth.VerifyDual(r, h.loadLive().APIKey) {
			if r.Header.Get("x-api-key") != "" || r.Header.Get("anthropic-version") != "" {
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"type": "error",
					"error": map[string]any{
						"type":    "authentication_error",
						"message": "invalid x-api-key",
					},
				})
				return
			}
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

func (h *Handler) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httpauth.VerifyBearer(r, h.loadLive().APIKey) {
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

// withAdminAuth 运维面鉴权：配了 admin_api_key 就只认它（客户端那把 key 一律拒绝），
// 没配则回退 APIKey 保持旧行为。
//
// 回退而不是「强制要求 admin key」：既有部署里 /status 一直用主 key 调，直接改成
// 强制会静默打断脚本；而配了 admin key 的人显然想要隔离。
//
// W2-01/02：密钥必须**每请求**从 live 快照读，不能在构造期捕获。
//   - 构造期捕获时，未配 admin key 的部署永远走客户端 key 回退，于是任一持客户端
//     key 者都能读 /status 的整池 uid/昵称/积分并触发 7 类排程任务；
//   - 面板「设置管理员密钥」只更新 live 快照（main.go 的 live.Store），构造期闭包
//     拿的还是旧值 —— 面板显示「已生效」，旧 key 在 server 侧却仍然有效。
func (h *Handler) withAdminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		live := h.loadLive()
		adminKey := live.AdminAPIKey
		if adminKey == "" {
			// 旧部署回退：也走每请求的 live 快照，保证 api_key 热轮换同样生效。
			if !httpauth.VerifyBearer(r, live.APIKey) {
				writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "missing or invalid API key")
				return
			}
			next(w, r)
			return
		}
		if !httpauth.VerifyBearer(r, adminKey) {
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key",
				"this endpoint requires the admin api key")
			return
		}
		next(w, r)
	}
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	total, healthy, _, _, _ := h.cfg.Pool.CountsDetailed()
	// 用 ServableNow 判定：healthy>0 但全占满在途时 chat 会 503，探活必须同口径，
	// 否则负载均衡器会把流量持续打进无法受理的实例。
	status := http.StatusOK
	if !h.cfg.Pool.ServableNow() {
		status = http.StatusServiceUnavailable
	}
	// realm_servable 域可服务维度：不改判活语义（存在性探活保持不变），
	// 只新增 CN/global 各自可达性供双域部署运维观察（任一域不可用单独告警）。
	realmServable := map[string]bool{
		"cn":     h.cfg.Pool.ServableForRealm("cn"),
		"global": h.cfg.Pool.ServableForRealm("global"),
	}
	// 恒无鉴权（负载均衡/编排探活只需 2xx/503 语义），身份靠 service 字段 + X-Service 头双保险。
	w.Header().Set("X-Service", ServiceName)
	// 匿名响应只给「活着没」，不再暴露池子规模与域可用性（issue ISSUE-06）：
	// 默认监听曾是全网卡，局域网内任何人都能读到账号数量、healthy/total、版本。
	// 计数与 realm 维度改到 /status（要 api_key）。带了正确 Bearer 的调用方仍可
	// 拿到完整详情 —— 运维脚本无需改。
	body := map[string]any{
		"ok":      status == http.StatusOK,
		"service": ServiceName,
	}
	if httpauth.VerifyBearer(r, h.loadLive().APIKey) {
		body["healthy"] = healthy
		body["total"] = total
		body["realm_servable"] = realmServable
	}
	writeJSON(w, status, body)
}

// capacity GET /v1/capacity?model=<name>：按模型查询可用账号容量（官方客户端契约）。
// 返回 {model, model_available_accounts, available_accounts}。
//
// 已知偏差（沿用上游实现，不影响本仓使用）：
//   - available_accounts 不按 realm 过滤，恒为全池健康数
//   - 未配置 APIKey 时回 401，与 withAuth 的放行语义不同（本仓生产始终配置 key）
//
// W5-04 口径说明：这里是**失败关闭**的显式拒绝（不是「key == "" 就放行」的
// fail-open 分支），保留原行为；空 key 的放行语义只由 withAuth/withAdminAuth/
// messages 这些走 httpauth.VerifyBearer 的路径决定。
func (h *Handler) capacity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if strings.TrimSpace(h.loadLive().APIKey) == "" {
		writeOpenAIError(w, http.StatusUnauthorized, "authentication_error", "API key is required")
		return
	}
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	if model == "" {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	realm, bareModel := resolveModel(model)
	if target, ok := h.modelAlias(realm, bareModel); ok && target != "" {
		realm, bareModel = resolveModel(target)
	}
	modelAvailable, poolAvailable := h.cfg.Pool.CapacityForModel(bareModel, realm)
	if h.modelUnavailable(realm, bareModel) {
		modelAvailable = 0
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"model":                    model,
		"model_available_accounts": modelAvailable,
		"available_accounts":       poolAvailable,
	})
}

// atRestKeySource 是 auth.AtRestKeySource 的测试接缝：/status 的三态（builtin/
// env/file）不需要真的改进程环境变量就能覆盖。生产路径恒等于 auth.AtRestKeySource。
var atRestKeySource = auth.AtRestKeySource

// proxyPoolHealth 统计启用中的代理节点与其中健康数；未配置代理池时 configured=false。
// probed 用于区分「还没探测」与「探测失败」：启动后第一轮探测要几十秒，
// 这段窗口不能当成节点全死。
func (h *Handler) proxyPoolHealth() (total, healthy, probed int, configured bool) {
	if h.cfg.ProxyPool == nil {
		return 0, 0, 0, false
	}
	snap := h.cfg.ProxyPool.Snapshot()
	for _, p := range snap.Proxies {
		if !p.Enabled {
			continue
		}
		total++
		if p.Status != "pending" {
			probed++
		}
		if p.Status == "healthy" {
			healthy++
		}
	}
	return total, healthy, probed, true
}

// healthzAuth 认证债务专用探活：0 重登债务且 0 封禁才 200。
//
// 刻意不把 renew_dead 计入失败：那些号现在还能用，只是到期会断；把它变成 7×24 红灯
// 会让真正的「已死待重登」告警被淹掉。倒计时由 /healthz 的字段与 5 分钟审计负责。
func (h *Handler) healthzAuth(w http.ResponseWriter, r *http.Request) {
	auth := h.cfg.Pool.AuthSummary()
	status := http.StatusOK
	if auth.ReauthRequired > 0 || auth.Restricted > 0 {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("X-Service", ServiceName)
	writeJSON(w, status, map[string]any{
		"reauth_required":    auth.ReauthRequired,
		"restricted":         auth.Restricted,
		"renew_dead":         auth.RenewDead,
		"access_expiring_7d": auth.AccessExpiring7d,
		"access_expiring_3d": auth.AccessExpiring3d,
		"session_dead":       auth.SessionDead,
	})
}

// healthzProxy 代理池专用探活：启用节点健康率 <80% 即 503。
//
// 单节点抖动不该触发告警（65 个节点里死 1 个是常态），但死到 20% 就说明订阅/落地
// 线路出了系统性问题。未配置代理池视为不适用，返回 200 且 configured=false。
func (h *Handler) healthzProxy(w http.ResponseWriter, r *http.Request) {
	total, healthy, probed, configured := h.proxyPoolHealth()
	status := http.StatusOK
	warming := configured && total > 0 && probed*100 < total*80
	if configured && total > 0 && !warming && healthy*100 < total*80 {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("X-Service", ServiceName)
	writeJSON(w, status, map[string]any{
		"configured": configured,
		"total":      total,
		"healthy":    healthy,
		"probed":     probed,
		"warming_up": warming,
	})
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	total, healthy, cooling, disabled, inFlightFull := h.cfg.Pool.CountsDetailed()
	sticky := 0
	if h.cfg.StickyCount != nil {
		sticky = h.cfg.StickyCount()
	}
	redisMode := h.cfg.RedisMode
	if redisMode == "" {
		redisMode = "noop"
	}
	// cost_explore 探索台账（issue #136 §5 可观测性）：累计探索事件数 + 各
	// (域, 模型) 的最近探索时刻（键 "realm|model"）。与 accounts[].model_costs
	// 行对照即可读出「探索→毕业」全链路（单一事实来源，不做双表示）。零回归只增键。
	exploreEvents, exploreLast := h.cfg.Pool.CostExploreStatus()
	budgetUsed, budgetLimit, budgetRejected, budgetLastReject := h.budget.snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":       h.cfg.Pool.List(),
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
		// realm_totals 按域分组的计数汇总（双 realm 并存时运维一眼看到各域可用性）：
		// 只新增字段，既有 total/healthy/cooling/disabled/in_flight_full 汇总键不变（零回归）。
		"realm_totals": map[string]map[string]int{
			"cn":     countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("cn")),
			"global": countsMapFrom(h.cfg.Pool.CountsDetailedForRealm("global")),
		},
		"sticky_sessions": sticky,
		// credits 顶层积分汇总（20261116，移植上游 eca5f30）：把「可用量」直接摊到接口
		// 根部，外部集成（面板 / 费用插件 / 报表）不必各自遍历 accounts 再求和 —— 那种
		// 做法每个消费方都要重复实现一遍，且极易漏掉「禁用号的 credits 已是 0、
		// credits_raw 才是快照」这个语义差别，于是又算回死钱。零回归只增键。
		"credits":    h.poolCreditsSummary(),
		"redis_mode": redisMode,
		// shape 大请求体图片整形的累计计数（默认关闭；关闭时全 0）。只增键。
		"shape": ShapeStats(),
		// W5-03：at-rest 加密密钥来源（builtin/env/file），只暴露来源标识，
		// **不含密钥本身**。builtin = 用的是公开源码里的固定密钥，等于「加密=混淆」，
		// 运维/面板必须能一眼看到（面板据此显示红字）。
		"at_rest_key":         atRestKeySource().Source,
		"at_rest_key_builtin": atRestKeySource().Builtin,
		"at_rest_key_detail":  atRestKeySource().Detail,
		// W5-04：require_api_key = 空 api_key 是否被拒绝（失败关闭）。
		// 与面板前端约定同名；默认 false（未配 key 的老部署保持放行）。
		"require_api_key": !httpauth.AllowEmptyKey(),
		// model_locks 当前有未过期模型级限流的 (域, 模型) 全清单：账号池视图回答
		// 「哪些号不能用」，本键回答「哪些模型不能用、锁了几个号、还要锁多久」。
		// 与 ModelBlocked（请求失败时的单模型判定）互补；无锁时为 null。零回归只增键。
		"model_locks": h.cfg.Pool.ModelLockView(),
		// credit_floor 生效的积分保底值（0 = 关闭）。与 accounts[].credits +
		// model_costs 对照即可判定「某号为何对某模型不出票」。零值也显式写出
		// （运维口径：缺失会让人误以为没记录）。
		"credit_floor": h.cfg.Pool.CreditFloor(),
		// cost_explore 事件与 per-model 时间戳（时间值由 encoding/json 写 RFC3339）。
		"cost_explore": map[string]any{
			"events_total": exploreEvents,
			"per_model":    exploreLast,
		},
		"daily_budget": map[string]any{
			"used":        budgetUsed,
			"limit":       budgetLimit,
			"rejected":    budgetRejected,
			"last_reject": budgetLastReject,
			"day":         cstDay(time.Now()),
		},
	})
}

// countsMapFrom 把 CountsDetailed 五元组打包成 /status 的域分组建模。
func countsMapFrom(total, healthy, cooling, disabled, inFlightFull int) map[string]int {
	return map[string]int{
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"in_flight_full": inFlightFull,
	}
}

// unlimitedCreditsSentinel 企业版「不限量」在池内的哨兵剩余量，与 pool.sentinelCredits
// 同值（跨包不可见，故此处复写一份）。1<<40 不是钱，是「不限」的标记：求和时必须排除，
// 否则 available 会被撑成 1e12 量级的天文数字 —— 面板汇总早就按同一判据过滤（报告 #9）。
const unlimitedCreditsSentinel int64 = 1 << 40

// poolCreditsSummary 汇总池内积分，供 /status 顶层 credits 键使用（零回归只增键）。
//
// 三个数分开写，避免读者猜（逐状态口径见 pool.activeCredits）：
//
//	available 健康/冷却/暂停号的可用积分；禁用号已归 0，死钱不计入
//	snapshot  含禁用号快照的总量（= 把死钱也算进去的旧口径，仅供诊断对照）
//	quota     可用号的总额度聚合
//
// by_realm 按域（cn/global）给出同样三项：双 realm 并存时消费方不必自己分组。
//
// 两个排除项都与面板汇总同一判据（报告 #9），否则「一次算对」的目的就落空：
//   - 企业版不限量以 credits=1<<40、credits_total=-1 透出，既不该进 available（会变天文
//     数字），也不该进 quota（直接相加会把总额减掉账号个数）；
//   - credits_total = 0 是「未知（旧 state / 查询失败）」，同样不该进分母。
//
// creditsSummary 汇总池内积分（available / snapshot / quota）与按域分桶。
// 与 /status 的 credits 块同一份口径；realm 为空 = 全部，cn/global = 只统计该域。
// MCP 预检工具复用同一实现，避免两处求和漂移。
func (h *Handler) creditsSummary(realm string) (available, snapshot, quota int64, byRealm map[string]map[string]int64) {
	byRealm = map[string]map[string]int64{}
	for _, st := range h.cfg.Pool.List() {
		// snapshot 保留原样（诊断对照：含死钱、含哨兵）；available/quota 按口径清洗。
		avail := st.Credits
		if avail >= unlimitedCreditsSentinel {
			avail = 0
		}
		q := int64(0)
		if st.CreditsTotal > 0 {
			q = st.CreditsTotal
		}
		r := st.Realm
		if r == "" {
			r = "cn" // 无域账号（占位/旧数据）归国内版，与面板 realm 过滤同口径
		}
		if realm != "" && r != realm {
			continue
		}
		available += avail
		snapshot += st.CreditsRaw
		quota += q
		agg := byRealm[r]
		if agg == nil {
			agg = map[string]int64{}
			byRealm[r] = agg
		}
		agg["available"] += avail
		agg["snapshot"] += st.CreditsRaw
		agg["quota"] += q
	}
	return
}

func (h *Handler) poolCreditsSummary() map[string]any {
	available, snapshot, quota, byRealm := h.creditsSummary("")
	return map[string]any{
		"available": available,
		"snapshot":  snapshot,
		"quota":     quota,
		"by_realm":  byRealm,
	}
}

// conversationKeyOf 把会话键转成归档可用的对话键。
//
// 本仓的会话键带 caller 作用域（"<caller>\x00<key>"，见 session.ExtractKeyWithHeaderScoped）：
// 直接把 NUL 写进归档既是控制字符、又让面板显示成断行。这里换成 "/" —— 同一 caller 内
// 仍然稳定归集，跨 caller 不合并（与粘性键的隔离口径一致，是本仓差异）。
func conversationKeyOf(key string) string {
	if i := strings.IndexByte(key, 0); i >= 0 {
		return key[:i] + "/" + key[i+1:]
	}
	return key
}

// dynamicModelsCache 动态模型缓存。
var dynamicModelsCache struct {
	sync.RWMutex
	ids      []upstream.ModelInfo
	fetched  time.Time // 最近一次成功拉取时间
	lastFail time.Time // 最近一次拉取失败时间（负缓存）
}

// modelLimitDegradeHops 本地配额降级最多连降几级。
//
// 三级足够覆盖「A 配额用尽 → B 也用尽 → C 还有余量」这种常见形态，又不至于让一次
// 请求连改三次模型把请求体里的顶层 model 改得面目全非。链上真正的模型由策略链决定
// （人工链 > pool.model_fallback > 自动链），这里只限制「一路降到底」的深度。
const modelLimitDegradeHops = 3

const (
	// dynamicModelsTTL 模型目录缓存时长。曾是 1h；缩到 10min 对齐「面板实时、
	// API 缓存」的漂移痛点（PR #38 报告）：目录新增模型时面板立即可见，公开
	// /v1/models 最多滞后一个 TTL。再短就不值得——每次失效都是 2 次上游探测。
	dynamicModelsTTL        = 10 * time.Minute
	modelsFetchFailCooldown = 5 * time.Minute
)

// models 返回模型列表：纯动态（缓存 10min），失败/无号返回空列表（无静态兜底——
// 拉不出目录即意味着上游不可用，假名单只会让客户端选到 11102 的模型）。
//
// 同一个端点两种协议共用（withDualAuth）：带 anthropic-version / ?beta 的请求走
// Anthropic 形状（见 listing.go 的 anthropicModelList），其余照旧 object:list。
func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	entries := h.modelList()
	if wantsAnthropicModelShape(r) {
		writeJSON(w, http.StatusOK, anthropicModelList(entries, h.loadLive().ModelAliases))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   entries,
	})
}

// fmtCreditsPrefix 从上游 credits 原文提取倍率并格式化为 "[x0.05 credit]"。
// 上游格式不统一："x0.05 credits" / "x0.29" / "x0.00 credits" 等，
// 统一提取 x数字 部分，去 "credits" 后缀。
func fmtCreditsPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, "credits")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "[" + s + " credit]"
}

// applyModelInfoFields 把上游模型对象全字段（ModelInfo）按「空值省略」写出规则
// 合入 /v1/models 条目：name/description/credits/tags/vendor/能力旗标/
// max_allowed_size/reasoning_effort/reasoning_summary。CN 动态分支与 global
// 探测命中分支共用（两域模型对象同构），保证输出字段集一致。
// 不覆盖 id/object/created/owned_by 及调用方先前写好的基础字段；上游未下发的
// 字段（零值）整体省略——不编造。
func applyModelInfoFields(entry map[string]any, mi upstream.ModelInfo) map[string]any {
	if mi.Name != "" {
		entry["name"] = mi.Name
	}
	if mi.Description != "" {
		// 积分倍率前缀：从 "x0.05 credits" / "x0.29" 等格式提取纯数字，
		// 统一为 "[x0.05 credit]" 前缀拼入 description，方便下游面板直接展示。
		if mi.Credits != "" {
			entry["description"] = fmtCreditsPrefix(mi.Credits) + " " + mi.Description
		} else {
			entry["description"] = mi.Description // descriptionZh 中文描述
		}
	}
	if mi.Credits != "" {
		entry["credits"] = mi.Credits // 积分倍率原文（如 "x0.05"），仅展示
	}
	if len(mi.Tags) > 0 {
		entry["tags"] = mi.Tags
	}
	// 付费层级（issue #235）：官方 badge 原文，如 global「Pro Only」/ CN「订阅优先」。
	// 只标注不过滤——层级是账号级属性，列表是全池共享的。
	if mi.Tier != "" {
		entry["tier"] = mi.Tier
	}
	if mi.Vendor != "" {
		entry["vendor"] = mi.Vendor
	}
	if mi.IsDefault {
		entry["is_default"] = true
	}
	// 限时优惠（上游 modelPromotions）：credits 是**牌价**，promo_* 是当前生效折扣。
	// 这两个字段原先只在 /panel/api/models 里透出，OpenAI 兼容端点看不到——而第三方
	// 启动器/客户端恰恰只读 /v1/models 来判断「这个模型现在是不是免费」（issue #203）。
	// 口径与面板一致：PromoFactor 为 nil 表示上游没给可计算的折扣（例如「错峰使用」
	// 只有标签没有系数），此时不写 promo_factor，但仍写标签。
	if mi.PromoFactor != nil {
		entry["promo_factor"] = *mi.PromoFactor
		entry["promo_credits"] = mi.PromoCredits
	}
	if mi.PromoLabel != "" {
		entry["promo_label"] = mi.PromoLabel
	}
	if mi.SupportsImages {
		entry["supports_images"] = true // 多模态能力透出
	}
	if mi.SupportsReasoning {
		entry["supports_reasoning"] = true
		if mi.CanDisableThinking {
			entry["can_disable_thinking"] = true
		}
	}
	if mi.SupportsToolCall {
		entry["supports_tool_call"] = true
	}
	if mi.OnlyReasoning {
		entry["only_reasoning"] = true
	}
	if mi.MaxAllowedSize > 0 {
		entry["max_allowed_size"] = mi.MaxAllowedSize
	}
	if mi.ReasoningEffort != "" {
		entry["reasoning_effort"] = mi.ReasoningEffort
	}
	if mi.ReasoningSummary != "" {
		entry["reasoning_summary"] = mi.ReasoningSummary
	}
	return entry
}

// modelList 模型列表：CN 模型输出统一加 "cn:" 前缀（gateway 路由协议，与 resolveModel
// 对称）；global.enabled=true 时追加 global: 前缀的国际版名单。
// 纯动态：动态拉取失败/无号 → 该域空列表，无静态兜底。
// modelHidden 报告该模型是否在黑名单里（上游 PR #225）：
// 裸名=两域都藏；"cn:x"/"global:x"=只藏该域。大小写不敏感（与模型名口径一致）。
// marshalNoEscape 序列化但不做 HTML 转义（review #2）：默认 encoder 会把
// < > & 写成 \u003c 等，与客户端原文不一致；上游管线（payload/cache_key）同口径。
func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// modelAlias 查 models.aliases 映射（issue #30）：键为「小写 realm + ":" + 小写裸名」。
// 未命中返回 ("", false)。
func (h *Handler) modelAlias(realm, bare string) (string, bool) {
	if bare == "" {
		return "", false
	}
	// 优先读 live 快照（review #12）：面板保存后立即生效，与 model_fallback 同口径。
	m := h.loadLive().ModelAliases
	if m == nil {
		// Live 为 nil 的裸用/测试路径：回落到构造期静态字段，归一化只做一次
		// （review #13：此前每个 chat 请求都重建 map）。
		h.aliasOnce.Do(func() {
			h.aliasTable = livecfg.NormalizeModelAliases(h.cfg.ModelsAliases)
		})
		m = h.aliasTable
	}
	if m == nil {
		return "", false
	}
	key := strings.ToLower(realm) + ":" + strings.ToLower(bare)
	// 精确键优先：配了 `cn:claude-sonnet-4-6` 就绝不被通配抢走。
	if target, ok := m[key]; ok {
		return target, true
	}
	// 通配（`claude-*=glm-5.2` / `?` 单字符）：精确键不够用时才走这里。
	// Claude Code 每升级一个小版本就换一个名字，逐条精确配根本跟不上。
	//
	// 多个通配同时命中时的定序：**模式长的优先**（`cn:claude-*` 压过 `*` ——
	// 带域前缀的写法本来就更具体），同长取字典序，保证结果与 map 遍历顺序无关。
	bestKey, bestTarget := "", ""
	for pattern, target := range m {
		if target == "" || !strings.ContainsAny(pattern, "*?") || !wildcardMatch(pattern, key) {
			continue
		}
		if bestKey == "" || len(pattern) > len(bestKey) ||
			(len(pattern) == len(bestKey) && pattern < bestKey) {
			bestKey, bestTarget = pattern, target
		}
	}
	return bestTarget, bestKey != ""
}

// wildcardMatch 通配匹配（`*` 任意串、`?` 单字符），大小写不敏感。
// 用回溯法而不是递归：模式来自配置，长度可控，但没必要留栈风险。
func wildcardMatch(pattern, s string) bool {
	p, t := strings.ToLower(pattern), strings.ToLower(s)
	pi, ti, star, mark := 0, 0, -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]):
			pi, ti = pi+1, ti+1
		case pi < len(p) && p[pi] == '*':
			star, pi, mark = pi, pi+1, ti
		case star != -1:
			pi, mark = star+1, mark+1
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// allowlistEnabled 报告 config models.allowed 白名单是否启用（有任一非空条目即启用）。
// 与 modelAllowed 共用同一个判据，避免「白名单已启用/未启用」两处各算一次而漂移。
func (h *Handler) allowlistEnabled() bool {
	for _, raw := range h.cfg.ModelsAllowed {
		if strings.TrimSpace(raw) != "" {
			return true
		}
	}
	return false
}

// modelAllowed 报告 (realm, 裸模型名) 是否被 config models.allowed 白名单放行
// （issue #68）。语义是「不在白名单 = 对本网关不存在」：未启用（空配置 / 全空条目）
// 恒 true（向后兼容）；启用时非白名单条目一律 false。
//
// 解析口径与 modelHidden 完全一致（显式前缀 + 大小写不敏感）：两处若不一致，
// 「CN:glm-5.2 能被 hidden 拦住、却拦不住白名单」这种不对称会让配置行为无法预测。
func (h *Handler) modelAllowed(realm, bare string) bool {
	if !h.allowlistEnabled() {
		return true // 白名单未启用（或全是空条目）→ 默认放行所有模型
	}
	for _, raw := range h.cfg.ModelsAllowed {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		if r, b, ok := splitRealmPrefixFold(e); ok {
			if r == realm && strings.EqualFold(b, bare) {
				return true
			}
			continue
		}
		if strings.EqualFold(e, bare) {
			return true // 裸名：两域都放行
		}
	}
	return false
}

// modelUnavailable 报告该模型是否「对本网关不可见」：黑名单命中，或白名单启用且
// 未列出。生效点一律走这一个谓词（与 hidden 同一单点收敛教训：漏一处就被绕过）。
func (h *Handler) modelUnavailable(realm, bare string) bool {
	return h.modelHidden(realm, bare) || !h.modelAllowed(realm, bare)
}

func (h *Handler) modelHidden(realm, bare string) bool {
	for _, raw := range h.cfg.ModelsHidden {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		// 前缀必须**显式**识别（报告 #5）：resolveModel 对裸名恒返回 ("cn", 原名)，
		// 用 strings.Contains(e, ":") 当「带前缀」判据时，黑名单里本身含冒号的裸模型名
		// （如 `qwen:7b`）会被当成 cn 专属 → global 侧同名模型照样列出可选。
		// 前缀匹配也要忽略大小写（注释承诺不敏感，写 `CN:xxx` 应生效）。
		if r, b, ok := splitRealmPrefixFold(e); ok {
			// 带合法前缀：只藏该域
			if r == realm && strings.EqualFold(b, bare) {
				return true
			}
			continue
		}
		// 裸名：两域都藏
		if strings.EqualFold(e, bare) {
			return true
		}
	}
	return false
}

func (h *Handler) modelList() []map[string]any {
	// W2-13：modelList 会直接解引用 h.cfg.Upstream（ContextWindowListingV4 /
	// MaxOutputTokensListingV4 / FetchGlobalModelInfos），而 NewHandler 允许
	// Upstream == nil（只挂 MCP/面板的进程、单测）。同文件 generationModelEntries
	// 早有同样的 nil 保护，这里补齐——否则 /v1/models 与 /v2/chat/busy 直接 panic。
	if h.cfg.Upstream == nil {
		return []map[string]any{}
	}
	out := make([]map[string]any, 0)
	for _, mi := range h.fetchDynamicModels() {
		// 账号等级闸门：该域**每个**号都已知用不了该模型 → 不列出（避免客户端挑中必失败）。
		// 必须分域：CN 条目只会派给 CN 号，拿全池判定会被"另一个域等级未知的号"放过。
		if h.modelUnavailable("cn", mi.ID) {
			continue // 黑名单 / 不在白名单（上游 PR #225、issue #68）
		}
		if h.cfg.Upstream.ModelGone("cn", mi.ID) {
			continue
		}
		if h.cfg.Pool.ModelDeniedForAllAccountsInRealm(mi.ID, "cn") {
			continue
		}
		entry := map[string]any{
			"id":       "cn:" + mi.ID,
			"object":   "model",
			"created":  1753600000,
			"owned_by": "workbuddy",
		}
		// context_length / max_output_tokens 四级查找（upstream.model_catalog）：
		// 上游动态值（maxInputTokens/maxOutputTokens）权威 → 静态种子表 →
		// model.json 本地缓存 → models.dev 按需拉取（异步不阻塞本次响应，拉到后
		// 写 model.json 供下次命中）→ 1M 兜底 / max_output_tokens 省略。
		// 上游零值不再透出假 131072（误导 Codex/ZCode 等按 context_length 提前
		// 截断、白白丢上下文）。
		entry["context_length"] = upstream.ContextWindowListingV4(mi.ID, mi.ContextWindow, h.cfg.Upstream.HTTP)
		// context_window：上游 5.9.3 的**可切换档位**（与 context_length 不是同一口径——
		// 后者是当前生效上限）。只在至少有一个正值时输出，避免 {"default":0,"supported":[]}
		// 让下游以为「只有 0 token」。
		if len(mi.ContextWindowSupported) > 0 {
			cw := map[string]any{"supported": mi.ContextWindowSupported}
			if mi.ContextWindowDefault > 0 {
				cw["default"] = mi.ContextWindowDefault
			}
			entry["context_window"] = cw
		}
		if mo, ok := upstream.MaxOutputTokensListingV4(mi.ID, mi.MaxTokens, h.cfg.Upstream.HTTP); ok {
			entry["max_output_tokens"] = mo
		}
		// 上游模型对象全字段透出（name/描述/标签/倍率/能力旗标等，空值省略）。
		entry = applyModelInfoFields(entry, mi)
		// models.dev 形状的能力声明（modalities/limit/tool_call/reasoning/
		// reasoning_options）：纯追加，原有字段一个不动；给只认 models.dev 词表的
		// 下游（magpie 等）一份读得懂的声明。派生逻辑见 applyModelsDevShape。
		applyModelsDevShape(entry, mi, mi.Efforts, false)
		// effort 能力透出——远端 supportedEfforts 权威，缺失落到 CN 静态兜底表
		// （客户端可发现档位，不再盲传）。无档位 → 省略字段。
		efforts, def := upstream.EffortListing("cn", mi.ID, mi.Efforts, mi.DefaultEffort)
		// 固定档模型（上游只报 default_effort、没有 supportedEfforts，如
		// mimo-v2.6-pro）：把该默认档当唯一支持档声明出去，客户端看到「只有这一档」
		// 而不是空列表。
		if efforts == nil && mi.SupportsReasoning && mi.DefaultEffort != "" {
			efforts, def = []string{mi.DefaultEffort}, mi.DefaultEffort
		}
		if efforts != nil {
			entry["reasoning_supported_efforts"] = efforts
			if def != "" {
				entry["reasoning_default_effort"] = def
			}
			// 网关策略：默认档改写为实际生效档 + 可关闭的模型追加 off。
			h.declareReasoning(entry, "cn", mi.ID, efforts)
		}
		out = append(out, entry)
	}
	// global 模型名单：仅 GlobalEnabled=true 时列出（逃生门）。
	// 名单 = 纯动态探测结果（fetchGlobalModels，失败/无号 → 空）。
	if h.cfg.GlobalEnabled {
		// global 域 effort 能力三级查找：探测下发桶（权威）→ 静态兜底表 → 省略。
		// 先 fetchGlobalModels（内部探测并落 effort 桶），再按 id 取快照。
		globalIDs, globalAccount := h.fetchGlobalModels()
		// 探测对象形态的全字段条目（与 fetchGlobalModels 共享同一次探测缓存）：
		// 命中 id 才透出富字段；窄表/失败 → nil，按裸 ID 条目输出（不编造字段）。
		// globalAccount 为 nil（无 global 号）时返回 nil，跳过富字段映射。
		globalInfos := map[string]upstream.ModelInfo{}
		for _, mi := range h.cfg.Upstream.FetchGlobalModelInfos(globalAccount) {
			globalInfos[mi.ID] = mi
		}
		globalEfforts, globalDefaults := h.cfg.Upstream.GlobalEffortSnapshot()
		for _, id := range globalIDs {
			// 同上，且按 global 域判定（global 条目只会派给 global 号）。
			if h.modelUnavailable("global", id) {
				continue // 黑名单 / 不在白名单（上游 PR #225、issue #68）
			}
			if h.cfg.Upstream.ModelGone("global", id) {
				continue
			}
			if h.cfg.Pool.ModelDeniedForAllAccountsInRealm(id, "global") {
				continue
			}
			entry := map[string]any{
				"id":       "global:" + id,
				"object":   "model",
				"created":  1753600000,
				"owned_by": "workbuddy",
			}
			// context_length / max_output_tokens 四级查找（与 CN 动态分支同口径）。
			var remoteCtx, remoteOut int64
			if mi, ok := globalInfos[id]; ok {
				entry = applyModelInfoFields(entry, mi)
				// models.dev 形状与 CN 分支同口径（hasInfo=false 时不追加，按裸 ID
				// 输出，不编造能力）。
				applyModelsDevShape(entry, mi, mi.Efforts, false)
				remoteCtx, remoteOut = mi.ContextWindow, mi.MaxTokens
			}
			entry["context_length"] = upstream.ContextWindowListingV4(id, remoteCtx, h.cfg.Upstream.HTTP)
			if mo, ok := upstream.MaxOutputTokensListingV4(id, remoteOut, h.cfg.Upstream.HTTP); ok {
				entry["max_output_tokens"] = mo
			}
			efforts, def := upstream.EffortListing("global", id, globalEfforts[id], globalDefaults[id])
			// 固定档模型与 CN 分支同口径：只报默认档、没有档位表时，把该默认档当
			// 唯一支持档声明（否则 global 列表上这类模型看起来「没有思考能力」）。
			if efforts == nil {
				if info, ok := globalInfos[id]; ok && info.SupportsReasoning && info.DefaultEffort != "" {
					efforts, def = []string{info.DefaultEffort}, info.DefaultEffort
				}
			}
			if efforts != nil {
				entry["reasoning_supported_efforts"] = efforts
				if def != "" {
					entry["reasoning_default_effort"] = def
				}
				h.declareReasoning(entry, "global", id, efforts)
			}
			out = append(out, entry)
		}
	}
	out = append(out, h.generationModelEntries()...)
	// 付费变体（ModelRateLimitCap.paidId）：官方客户端把付费档并进免费那一行，
	// 所以它不在客户端菜单里；但网关用户可以显式点名它、按积分续跑（#310），
	// 不列出来客户端就发现不了。与出图条目同形态：纯附加字段，不改既有条目。
	out = append(out, h.paidVariantEntries()...)
	disambiguatePromoNames(out)
	// 精确路由名透出（对齐上游 #20）：match 不含通配、规则确实命中、且目标条目在
	// 本次可见列表里时，克隆目标条目、以 match 为 id 列出并附 routed_to。客户端只认
	// /v1/models 来发现模型名，配了路由却不列等于「配了没人知道」。通配规则不列
	// （`glm-*` 这种字符串点不了名）；目标不可见时也不列，免得给出点了必 400 的名字。
	out = h.routedModelEntries(out)
	return out
}

// disambiguatePromoNames 给「同域内与兄弟模型重名」的优惠条目补上标签：
// 上游 hy4-flash-free 与 hy4-flash 都叫「Hy4 flash」，而一个 0 分、一个 x0.03——
// 只认 name 的客户端里这两行长一样，选了免费那行的可能实际发出付费 id（issue #286）。
// 名字唯一的条目不碰（多数优惠模型如 glm-5.2 夜间折扣没有同名兄弟）；跨域同名也不碰，
// id 前缀本来就不同。
func disambiguatePromoNames(list []map[string]any) {
	key := func(e map[string]any) string {
		id, _ := e["id"].(string)
		realm, name := id, ""
		if i := strings.IndexByte(id, ':'); i >= 0 {
			realm = id[:i]
		}
		name, _ = e["name"].(string)
		return realm + "|" + name
	}
	count := map[string]int{}
	for _, e := range list {
		count[key(e)]++
	}
	for _, e := range list {
		name, _ := e["name"].(string)
		label, _ := e["promo_label"].(string)
		if name == "" || label == "" || count[key(e)] < 2 {
			continue
		}
		e["name"] = name + "（" + label + "）"
		count[key(e)]-- // 同名同标签的兄弟只改一条，够区分即可
	}
}

// generationModelEntries /v1/models 里的出图模型条目（来自最近一次目录解析的旁路留存，
// 零额外上游请求；尚未探测过该域时为空）。字段只给确定值：不编 context/output。
func (h *Handler) generationModelEntries() []map[string]any {
	if h.cfg.Upstream == nil {
		return nil
	}
	realms := []string{"cn"}
	if h.cfg.GlobalEnabled {
		realms = append(realms, "global")
	}
	var out []map[string]any
	for _, realm := range realms {
		for _, mi := range h.cfg.Upstream.GenerationModels(realm) {
			// 图片与视频都单列（视频走 /v1/videos/generations）：客户端据此发现可用模型名，
			// 不会误发对话请求。其它 kind（对话模型）照旧不在这里出现。
			kind := mi.GenerationKind
			if kind != "image" && kind != "video" {
				continue
			}
			// 黑名单/白名单同样管出图单列：列表里留着它等于告诉客户端「这个能用」。
			if h.modelUnavailable(realm, mi.ID) {
				continue
			}
			entry := map[string]any{
				"id":       realm + ":" + mi.ID,
				"object":   "model",
				"created":  1753600000,
				"owned_by": "workbuddy",
			}
			if kind == "video" {
				entry["video_generation"] = true
			} else {
				entry["image_generation"] = true
			}
			entry = applyModelInfoFields(entry, mi)
			// 媒体模型没有上下文/输出（limit 自然省略）。modalities.output 按 kind 写：
			// 图片 ["image"]、视频 ["video"]（共用函数只管看图/出图，视频这里覆盖一次）。
			applyModelsDevShape(entry, mi, nil, kind == "image")
			if kind == "video" {
				entry["modalities"] = map[string]any{"output": []any{"video"}}
			}
			out = append(out, entry)
		}
	}
	return out
}

// paidVariantEntries /v1/models 里的付费变体条目（来自目录解析时旁路留存的
// ModelRateLimitCap.lines，零额外上游请求；尚未探测过该域时为空）。
//
// 官方客户端把它并进 freeId 那一行、撞免费额度后自己切过去，所以这些 id 不在
// 菜单里（clientpick.allows 照旧滤掉，不进 auto/preset 候选链）；但网关用户
// 点名就能调，只能靠试才发现得不偿失（#310）。名字加「（付费）」后缀：它与
// 免费档同名时，客户端下拉里两行长得一样，选错就悄悄按积分计费。
func (h *Handler) paidVariantEntries() []map[string]any {
	if h.cfg.Upstream == nil {
		return nil
	}
	realms := []string{"cn"}
	if h.cfg.GlobalEnabled {
		realms = append(realms, "global")
	}
	var out []map[string]any
	for _, realm := range realms {
		for _, mi := range h.cfg.Upstream.PaidVariantModels(realm) {
			if h.modelHidden(realm, mi.ID) || !h.modelAllowed(realm, mi.ID) {
				continue
			}
			entry := map[string]any{
				"id":              realm + ":" + mi.ID,
				"object":          "model",
				"created":         1753600000,
				"owned_by":        "workbuddy",
				"paid_variant_of": realm + ":" + mi.PaidVariantOf,
			}
			entry = applyModelInfoFields(entry, mi)
			if mi.Name != "" {
				entry["name"] = mi.Name + "（付费）"
			}
			out = append(out, entry)
		}
	}
	return out
}

// fetchGlobalModels 返回 global 模型名单（纯动态探测结果）及被探测账号。
// 缓存/失败回落封在 upstream.FetchGlobalModels（内部 1h + 5min 负缓存）。
// 本方法只负责"何时探测"：池中无 global 账号 → 空名单 + nil 账号（零上游调用）。
// 返回的 acct 供调用方在同一账号上取富 ModelInfo（FetchGlobalModelInfos 与
// FetchGlobalModels 共享缓存，不会触发第二次上游探测）。
// GlobalEnabled=false 时 modelList 已不进入本分支（逃生门在调用方 gate）。
func (h *Handler) fetchGlobalModels() ([]string, *auth.Auth) {
	// 只取一个账号去探测目录，**不要**走 Pick（issue ISSUE-14）：pick() 会写
	// lastUsed / usedSeq / pickSeq —— 也就是说"看一眼 /v1/models"会改变后续 LRU
	// 与闲置补偿权重，进而影响真实请求的选号。CN 分支一直用的是
	// AvailableUIDsForRealm()[0]，这里对齐。
	uids := h.cfg.Pool.AvailableUIDsForRealm("global")
	if len(uids) == 0 {
		return nil, nil
	}
	// 取不到就依次回退（bug P1-2：两次独立加锁查询之间账号可能已被移除）
	acct := h.cfg.Pool.PickExistingAuth(uids)
	if acct == nil {
		return nil, nil
	}
	ids := h.cfg.Upstream.FetchGlobalModels(acct)
	if len(ids) > 0 {
		globalModelsLastMu.Lock()
		globalModelsLast = ids
		globalModelsLastMu.Unlock()
		return ids, acct
	}
	// 探测在飞时 FetchGlobalModels 直接返回 nil（不打上游、不等待），此前
	// /v1/models 本次响应里 global 模型会**整段消失**，客户端偶发拿不到
	// global:*（报告 #8）。面板侧早已用 GlobalProbeInFlight 特判，这里对齐：
	// 用上一次成功拿到的目录顶上，宁可给旧列表也不要给空列表。
	if h.cfg.Upstream != nil && h.cfg.Upstream.GlobalProbeInFlight() {
		globalModelsLastMu.RLock()
		last := globalModelsLast
		globalModelsLastMu.RUnlock()
		if len(last) > 0 {
			return last, acct
		}
	}
	return ids, acct
}

// globalModelsLast 上一次成功探测到的 global 目录（探测在飞时兜底用，见
// fetchGlobalModels 的报告 #8 说明）。进程级缓存，跨请求共享。
var (
	globalModelsLastMu sync.RWMutex
	globalModelsLast   []string
)

// fetchDynamicModels 从第一个可用 CN 账号拉模型列表（含 contextWindow/maxTokens），
// 缓存 10min。
// 选号与 /panel/api/models 完全同口径（AvailableUIDsForRealm("cn") 首个 + AuthByUID），
// 而非 Pool.Pick()：Pick 无 realm 过滤，混合池里可能选中 global 号去打 CN 端点，
// 表现为偶发失败/面板与 /v1/models 两套目录（PR #38 报告并给出的选号修复）。
// 缓存 + 5min 负缓存按既有语义**保留**（#38 原案整体删除缓存被拒）：公开端点逐请求
// 实时拉取 = 每次 2 个上游探测，客户端周期性刷新模型列表会持续打上游；上游故障时
// 无冷却窗口，客户端重试即放大请求量——负缓存正是为此设计（见 handler_test 吸收
// 上游 9832283 的注释）；且 cachedModelsSnapshot（gateway_hint 判定）依赖缓存写入。
// modelsFetchMu 串行化模型目录拉取（防缓存过期瞬间的惊群）。
var modelsFetchMu sync.Mutex

func (h *Handler) fetchDynamicModels() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	if len(dynamicModelsCache.ids) > 0 && time.Since(dynamicModelsCache.fetched) < dynamicModelsTTL {
		out := dynamicModelsCache.ids
		dynamicModelsCache.RUnlock()
		return out
	}
	// 失败负缓存：冷却期内不再请求上游。
	if !dynamicModelsCache.lastFail.IsZero() && time.Since(dynamicModelsCache.lastFail) < modelsFetchFailCooldown {
		dynamicModelsCache.RUnlock()
		return nil
	}
	dynamicModelsCache.RUnlock()

	// 过期瞬间的惊群（review P2-19）：双检锁只保证「读到新鲜缓存就返回」，
	// 缓存刚过期的那一刻 N 个并发请求会各自打一次上游。负缓存只覆盖失败态，
	// 覆盖不到「同时过期」。这里用一把粗锁把拉取串行化——第二个进入者在锁内
	// 会再次命中上面的新鲜缓存检查吗？不会（那是锁外检查），所以锁内再查一次。
	modelsFetchMu.Lock()
	defer modelsFetchMu.Unlock()
	dynamicModelsCache.RLock()
	if len(dynamicModelsCache.ids) > 0 && time.Since(dynamicModelsCache.fetched) < dynamicModelsTTL {
		out := dynamicModelsCache.ids
		dynamicModelsCache.RUnlock()
		return out // 前一个持锁者刚拉完：直接用，不再打上游
	}
	// 锁内也要看负缓存（报告 #11）：锁外那次检查发生在排队之前，上游刚失败时
	// 排在锁上的 N 个并发请求会逐个再打一次上游 —— 负缓存对突发完全失效。
	if !dynamicModelsCache.lastFail.IsZero() && time.Since(dynamicModelsCache.lastFail) < modelsFetchFailCooldown {
		dynamicModelsCache.RUnlock()
		return nil
	}
	dynamicModelsCache.RUnlock()

	uids := h.cfg.Pool.AvailableUIDsForRealm("cn")
	if len(uids) == 0 {
		return nil
	}
	acct := h.cfg.Pool.PickExistingAuth(uids) // 同 global 分支：依次回退（bug P1-2）
	if acct == nil {
		return nil
	}
	infos, err := h.cfg.Upstream.FetchModels(acct)
	if err != nil || len(infos) == 0 {
		// 拉取失败只进负缓存（5min lastFail），不 NoteError：NoteError 喂的是 chat
		// 熔断器，models 端点偶发 5xx 跨界惩罚 chat 通道健康的账号；
		// models 拉取失败 ≠ 账号 chat 不可用。
		dynamicModelsCache.Lock()
		dynamicModelsCache.lastFail = time.Now()
		dynamicModelsCache.Unlock()
		return nil
	}
	dynamicModelsCache.Lock()
	dynamicModelsCache.ids = infos
	dynamicModelsCache.fetched = time.Now()
	dynamicModelsCache.lastFail = time.Time{} // 成功则清空负缓存
	dynamicModelsCache.Unlock()
	return infos
}

// cachedModelsSnapshot 只读模型目录缓存（TTL 内快照）；缓存冷/空 → nil。
// 不发起任何上游调用（hint 判定用：错误路径加一次 FetchModels 网络调用既拖慢
// 错误响应、又污染上游调用语义）。
func cachedModelsSnapshot() []upstream.ModelInfo {
	dynamicModelsCache.RLock()
	defer dynamicModelsCache.RUnlock()
	if len(dynamicModelsCache.ids) == 0 || time.Since(dynamicModelsCache.fetched) >= dynamicModelsTTL {
		return nil
	}
	return dynamicModelsCache.ids
}

// budgetAdmittedKey 上游入口（/v1/responses 的托管出图）已经过了积分闸：同一请求后面的对话环节不再判。
// 否则出图入账后累计越过上限，对话一步就会被拒——图扣了钱却交不出去。代价是最多超支一次对话。
type budgetAdmittedKey struct{}

func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	// 积分闸（在鉴权之后、读体之前）：**所有会真烧上游额度的入口**在这里或各自的
	// handler 开头判一次 —— chat / responses / images（生成与改图）/ videos / 3D /
	// embeddings / search / fetch。此前只有前四个入口判闸，另外四条既不判闸也不入账，
	// 设了 daily_budget 的部署可以靠它们绕过唯一的成本止损线（审查 B1）。
	// 放在鉴权之后是硬要求 —— 拒绝文案会暴露成本水位，不能让未鉴权请求拿到；
	// 也不能让外部请求把 budget.rejected 计数打脏。
	//
	// 上游入口（/v1/responses 的托管出图）已经放行过的请求在 ctx 里打了标记：出图入账
	// 会把累计推高，这里不能再按新累计把整个请求拒掉（见 budgetAdmittedKey）。
	if admitted, _ := r.Context().Value(budgetAdmittedKey{}).(bool); !admitted && !h.admitBudget(w, r) {
		return
	}
	// 客户端 IP 提取（按请求传递到 ChatStream，不透传时 upstream 侧忽略）；
	// 消除早年共享字段方案的并发交叉污染（issue：ClientIP 竞态）。
	clientIP := upstream.ExtractClientIP(r)
	// 请求体上限：唯一实现在 bodylimit.go（四条转协议入口共用同一份，别再各自内联）。
	// 默认 64MB —— 远超任何真实长上下文请求（100 万 token 的 JSON 约 4MB），只挡内存炸弹。
	limit := h.limitBody(w, r)
	// #41 的截断防御语义保留在读错误路径：截断只可能来自客户端自己断流或上面的
	// 体积上限，读 body 出错就地 400/413，不把半截 JSON 喂上游 unmarshal。
	body, err := io.ReadAll(r.Body)
	if err != nil {
		// 体积超限：413 而不是 400 —— 客户端据此知道该缩小请求，而不是重试。
		if bodyTooLarge(err) {
			drainBody(w, r, limit)
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request_too_large", bodyLimitText(limit))
			return
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "read body: "+err.Error())
		return
	}
	// 入站必须是 JSON。上游对畸形体只回「invalid character 'P' looking for beginning of
	// value」+ code 11101——从这句话看不出是谁把 body 发坏的，而网关此前会原样转发
	// （2026-11-27 真机实测：body 以 "POST " 开头也照转）。这里提前拦住，并把开头片段
	// 回给客户端：报的人一眼就能看到自己的客户端到底发了什么，不用等服务端抓包。
	if trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))); !json.Valid(trimmed) {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request",
			fmt.Sprintf("request body is not valid JSON; it starts with %q", logfmt.Truncate(string(trimmed), 48)))
		return
	}
	// 大请求体图片整形（默认关闭，见 shape.go）：客户端每轮重发全部 base64 图时，
	// 去重/限量/按预算丢最旧的图，避免会话每轮都撞上游请求体上限。
	// 图丢光仍超预算才回 413——那是真该由人开新会话，网关不再硬塞。
	if h.cfg.Shape.enabled() {
		shaped, sres := shapeChatBody(body, h.cfg.Shape)
		if sres.changed() {
			log.Printf("INFO: [server] shaped body: %d -> %d bytes, images %d -> %d (deduped=%d dropped=%d evicted=%d)",
				sres.BytesBefore, sres.BytesAfter, sres.ImagesBefore, sres.ImagesAfter,
				sres.Deduped, sres.Dropped, sres.Evicted)
		}
		if sres.OverBudget {
			writeOpenAIErrorHint(w, http.StatusRequestEntityTooLarge, "payload_too_large",
				fmt.Sprintf("request body is %d bytes even after dropping every image; the shaping budget is %d bytes (WB2A_SHAPE_MAX_BYTES) — start a new conversation or send fewer/smaller images", sres.BytesAfter, h.cfg.Shape.MaxBytes),
				"history accumulates on the client and is resent every turn; a new conversation resets it, and raising WB2A_SHAPE_MAX_BYTES widens the budget")
			return
		}
		body = shaped
	}
	var peek struct {
		Stream bool   `json:"stream"`
		Model  string `json:"model"`
	}
	_ = json.Unmarshal(body, &peek)
	if strings.TrimSpace(peek.Model) == "" {
		// OpenAI-compatible clients sometimes omit model when only one model is
		// configured. Fall back to the upstream "auto" router instead of sending
		// an empty model id and turning a harmless omission into 400
		// model_unavailable. Requests that name a model are untouched.
		peek.Model = "auto"
		var obj map[string]any
		if json.Unmarshal(body, &obj) == nil {
			obj["model"] = "auto"
			if nb, merr := json.Marshal(obj); merr == nil {
				body = nb
			}
		}
	}
	// 会话上下文（面板「请求事件日志」展开看）：/messages 与 /responses 都先转成
	// chat 体再进来，所以这一处就覆盖三条入站协议。开关关时为零值 nil，不落盘。
	if h.loadLive().RecordContext {
		if tr := requestTraceFrom(r); tr != nil {
			tr.context = archiveContext(body)
		}
	}

	// 工具名名单：上游在没有 tools 的请求里会把工具调用吐成原生标记文本
	// （见 upstream/dsml.go），修复层用它做严格判定。名单来自「本请求声明的 tools」
	// 与「会话历史里出现过的工具名」两个来源——实测 tools 声明会在中转环节丢失，
	// 只认前者会让修复层在最需要它的场景下失效。
	// 在提示词/模型名改写之前取（那些改写不动 tools / messages[].tool_calls 子树）。
	declaredTools := upstream.ToolNameAllowlist(body)

	// realm 前缀解析（D6）：model 名可能带 "[realm:]" 前缀。剥出 realm + bareModel，
	// bareModel 用于选号/粘性/出站 body 重写（前缀是网关侧路由协议，上游只认裸名）。
	// 裸名 → ("cn", 原串)，CN 现状零回归。
	realm, bareModel := resolveModel(peek.Model)
	// bareFromClient 客户端原发名不带前缀：裸名域偏好（models.bare_realm，issue #320）
	// 只对这类请求生效 —— 客户端明确点名 cn:/global: 的不改写（点名就是意图）。
	bareFromClient := bareModel == peek.Model
	// W2-07：日志专用副本（剥控制字符 + 长度上限）。客户端可控的 model 名直接进
	// log.Printf 时，"\n" 能伪造日志行、几十 MB 的名字能刷爆日志；业务值
	// （peek.Model/bareModel）保持原样，别名解析与出站重写都不受影响。
	logName := logModel(peek.Model)
	// 裸名（没有任何 realm 前缀）—— 末端要用它把「裸名只路由 cn」讲清楚（bug 3）
	// 黑名单点名拒绝（上游 PR #225）：/v1/models 已隐藏，但客户端可能硬编码模型名。
	// 给 400 + model_unavailable（换模型才有用），不换号、不罚号。
	// 别名映射（issue #30）：客户端名命中 → 出站 body / 选号 / 粘性全部改用真实名，
	// realm 也按目标重解析（别名值可带前缀跨域指向）。放在 hidden 检查**之前**：
	// 别名不能绕过黑名单，映射后的目标仍会被下面的 modelHidden 拦下。
	// aliasEcho 非空 = 本请求走了映射，响应侧把 model 覆写回客户端原发名。
	// models.routes 模型路由（对齐上游 #20）：把客户端发的裸模型名按规则改到指定
	// 域/模型。只吃裸名请求——客户端写了 cn:/global: 前缀就是点名，路由不介入
	// （与 bare_realm 同一条不变量）；空 model 回落出的 "auto" 也不接管，否则没写
	// model 的客户端会被规则改到别的模型上。
	//
	// 放在 aliases 之前、命中后整段跳过别名：两套映射同时生效时「先改名还是先改道」
	// 在 map 无序 + 通配下无法自解释，运维看到的规则和实际出站会对不上。
	// 路由不改写别名的 aliasEcho：routes 是运维改道，响应 model 按上游实际值返回
	// （与 aliases 的「回显客户端原名」语义不同，见 routeModelTarget 注释）。
	routed := false
	if bareFromClient && bareModel != "auto" {
		if target, ok := h.routeModelTarget(bareModel); ok && target != "" {
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.UseNumber()
			var obj map[string]any
			if dec.Decode(&obj) == nil {
				if cur, isStr := obj["model"].(string); isStr && cur == peek.Model {
					obj["model"] = target
					if nb, merr := marshalNoEscape(obj); merr == nil {
						body = nb
						realm, bareModel = resolveModel(target)
						routed = true
						log.Printf("INFO: [server] model route applied: %s -> %s", logName, logModel(target))
					}
				}
			}
		}
	}
	aliasEcho := ""
	if !routed {
		if target, ok := h.modelAlias(realm, bareModel); ok && target != "" {
			// UseNumber + 不转义 HTML（review #2）：改写别名不该顺手改写整份 body 的
			// 数字精度与转义形态。
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.UseNumber()
			var obj map[string]any
			if dec.Decode(&obj) == nil {
				if cur, isStr := obj["model"].(string); isStr && cur == peek.Model {
					obj["model"] = target
					if nb, merr := marshalNoEscape(obj); merr == nil {
						body = nb
						realm, bareModel = resolveModel(target)
						aliasEcho = peek.Model
						log.Printf("INFO: [server] model alias applied: %s -> %s", logName, logModel(target))
					}
				}
			}
		}
	}
	if h.modelHidden(realm, bareModel) {
		writeOpenAIError(w, http.StatusBadRequest, "model_unavailable",
			"model is hidden by gateway config (models.hidden); pick another model")
		return
	}
	// 白名单检查在别名映射之后、黑名单之后：别名解析出的真实目标同样受检，不能
	// 绕过白名单（与 hidden 同一条不变量）。文案不区分「不存在」与「未在白名单」，
	// 避免把白名单当成模型枚举的探测口。
	if !h.modelAllowed(realm, bareModel) {
		writeOpenAIError(w, http.StatusBadRequest, "model_unavailable",
			"model is not available on this gateway; pick another model")
		return
	}
	// 同上（报告 #7）：大小写敏感的前缀判定会让 `CN:x` 被当成裸名。
	_, _, hasRealmPrefix := splitRealmPrefixFold(peek.Model)
	bareModelName := peek.Model != "" && !hasRealmPrefix
	// 模型降级（pool.model_fallback）：curModel 是**本轮实际使用**的模型，初值 = 客户端
	// 请求的 bareModel；某账号在本轮模型上被 6004 模型级限流、且配置了等价模型时，
	// 本账号换用等价模型重试（curModel 改指向等价模型），随后重置回 bareModel。
	//
	// ⚠️ 为什么必须与 bareModel 分开：降级后二者指向**不同模型**，而它们要喂给不同用途 ——
	//   - **实际用途**（选号 / 出站 body 重写 / 成本记账 / 提示语）→ curModel
	//   - **冷却记账**（applyErrorPolicy 的 6004 分支）→ bareModel（**限流的是原模型**！
	//     若误记成等价模型，会把本来好好的等价模型也冷却掉，降级就白做了）
	curModel := bareModel
	// 裸名域偏好（issue #320）：客户端发的是裸名、别名也没接管时，按
	// models.bare_realm 重选域。默认档（空/cn）原样返回 cn，行为零变化；
	// 选出 global 时出站 body 剥前缀后上游只认裸名，不受影响。
	if bareFromClient && aliasEcho == "" && !routed {
		realm = h.bareRealmRoute(bareModel)
	}
	// poolQuotaPair 判定「这次降级是不是 4.1-flash → v4-flash 那条跨档线」。
	// 这两档的额度是**独立**的：4.1-flash 全池被 6004 停住时，换号等它的窗口重置比
	// 直接降到 v4-flash 更该先试 —— 后者是另一个付费档，一降就是真金白银。
	poolQuotaPair := func(to string) bool {
		return curModel == "deepseek-v4.1-flash" && to == "deepseek-v4-flash"
	}
	// fallbackTried 按账号记录本请求**已试过的降级目标**，防 A→B→A 循环。
	// 不能全局一张表：A 在 M 上 6004 后把 T1/T2 都试过，B 在 M 上再 6004 时如果共用
	// 这张表，B 会跳过全部备用模型。key 为空串表示「还没选中账号」的预检查/无号路径。
	fallbackTried := map[string]map[string]bool{}
	fallbackTriedFor := func(uid string) map[string]bool {
		m := fallbackTried[uid]
		if m == nil {
			m = map[string]bool{}
			fallbackTried[uid] = m
		}
		return m
	}
	// activeFallbackTried 指向「当前正在尝试的账号」的去重表：选中账号后切到该账号的
	// 表；还没选号或暂时选不到号时沿用上一张表。这样既不会让 A 试过的备用模型挡住 B，
	// 也不会在 6004 多级降级里 A→B→A 打转。
	activeFallbackTried := fallbackTriedFor("")
	// fallbackTo 返回**原请求模型** bareModel 的等价模型（未配置 / 已试过 / 自指 → 空）。
	// 链必须锚在 bareModel 而不是 curModel：多级降级后 curModel 已是链上的目标，再拿它
	// 查链会查不到（目标模型通常没有自己的链），于是「先换模型」走完一级就原地打转。
	fallbackTo := func() string {
		// on_hit=hold 的语义是「全满直接 429，不使用备用模型」。这份策略必须同时约束
		// 上游 6004 的链，否则面板把备用模型置灰、后端却仍偷偷改道，形成隐藏行为。
		if tr := h.cfg.ModelLimits; tr != nil {
			if row, ok := tr.RowOf(realm, bareModel); ok && row.OnHit == ratelimit.OnHitHold {
				return ""
			}
		}
		tried := activeFallbackTried
		// 当前模型也算「已经走过」：B 第一次在 m2 上 6004 时 B 的去重表是空的，链第一项
		// 正好是 m2；只有把 m2 放进查询用的临时表，NextChainTarget 才会继续返回 m3。
		chainTried := tried
		if !chainTried[curModel] {
			chainTried = make(map[string]bool, len(tried)+1)
			for k := range tried {
				chainTried[k] = true
			}
			chainTried[curModel] = true
		}
		// 一、模型限流映射的策略链优先：它是运维在面板上对「这个模型额度用尽后该去哪」
		// 的显式声明，比全局 model_fallback 表更精确。
		if tr := h.cfg.ModelLimits; tr != nil {
			if to := tr.NextChainTarget(realm, bareModel, chainTried); to != "" && to != curModel &&
				h.modelAllowed(realm, to) && !h.modelHidden(realm, to) {
				return to
			}
		}
		// 二、全局 model_fallback 表（config.json）。老表是逐级映射（M→T1→T2），从
		// **当前出站模型**查才能走完多级；策略链则锚在 bareModel。两者语义不同。
		if h.cfg.ModelFallback == nil {
			return ""
		}
		m := h.cfg.ModelFallback()
		if m == nil {
			return ""
		}
		to := m[realm+":"+curModel]
		if to == "" {
			to = m[curModel]
		}
		if to == "" || to == curModel || tried[to] || !h.modelAllowed(realm, to) || h.modelHidden(realm, to) {
			return ""
		}
		return to
	}
	// st 在 applyFallback 之后才创建（见下），但降级发生在其后的轮转循环里；
	// 用「先声明、后赋值」让闭包能记录「实际用的模型」。
	var st *chatStat
	// setOutboundModel 只切本轮模型并重写出站 body，不记「已试过」。
	// 先换模型走到链尾时要回到原模型再换号；那一步不是一次 fallback，不能写
	// fallbackTried（否则原模型会被当成已试过的目标）。
	setOutboundModel := func(to string) bool {
		if to == "" || to == curModel {
			return false
		}
		curModel = to
		// 请求记录要能区分「请求的模型」与「实际用的模型」：不记这一位，面板上明明
		// 成功了却显示原模型，6004 降级这条路径在事后完全不可见。
		if st != nil {
			st.modelEff = to
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var obj map[string]any
		if dec.Decode(&obj) == nil {
			obj["model"] = to
			if nb, merr := marshalNoEscape(obj); merr == nil {
				body = nb
			}
		}
		return true
	}
	// applyFallback 把本轮模型切到等价模型，并记下「这个账号已经试过这个目标」。
	applyFallback := func(to string) bool {
		if to == "" {
			return false
		}
		activeFallbackTried[to] = true
		return setOutboundModel(to)
	}
	// 成本倍率**不在这里算**：curModel 会在 applyFallback 里被换成等价模型，循环外
	// 算一次常量会让降级流量按原模型的倍率记账（见 recordAttempt 内的现取）。

	// 请求级统计：出口即打一行表格日志（任何路径都会走到）。
	st = newChatStat(time.Now(), body, peek.Stream, h.budget)
	// 等上游首帧期间向客户端补 SSE 注释帧（见 headkeepalive.go）：大上下文 TTFB
	// 可达 3~6 秒，而 StreamHint 首帧否决窗口内一个字节都不写，客户端会把它当
	// 「连接僵死」自行放弃（线上实测四次零内容中断全落在 3.46~4.09s）。
	// 放在轮转循环之前：选号/建请求这段空窗也一起覆盖；写过注释后响应头已提交，
	// 后续错误由 writeOpenAIError* 的「已提交」分支降级成协议内 error 帧。
	// W2-08：流式请求一律套一层「首帧否决」记录器（不只是开了 head_keepalive 时）。
	// 首个完整 SSE 事件若就是上游 error 帧，在零字节提交的前提下把它扣住，交给
	// 下方 errFrame 分支回真实 HTTP 状态码；非 error 首帧原样直写，延迟不变。
	// 注释帧（head keepalive）本身也是完整事件，照旧立即提交 —— 它存在的前提就是
	// 「客户端已经等太久」，不能为了保留否决窗口把保活也扣掉。
	if peek.Stream {
		w = &sseCommitWriter{ResponseWriter: w, vetoFirstFrame: true}
	}
	if tr := requestTraceFrom(r); tr != nil {
		tr.stat = st
		// 补 requestID（bug B1）：全仓没有任何一处给 st.requestID 赋值，于是
		// logging.go 里「只有 requestID != "" 才拼扩展段」的条件恒假 ——
		// 每行流水日志永远缺 rid/out/try/credit，排查「重试了几次、哪个号扣多少」无据可依。
		st.requestID = tr.id
		// 来源在 ServeHTTP 入口采集（此时才知道开关与请求头），此处转交给统计对象，
		// 让 stdout 流水行与归档事件共用同一份来源值，两处不会漂移。
		st.clientIP, st.userAgent = tr.clientIP, tr.userAgent
	}
	defer st.done()

	// 11140 风控连坐暂停（restrict.go）：同一窗口里已经有多个账号被上游判「异常行为」，
	// 说明这轮扫荡是冲设备/出口来的。此时再拿账号去试只会扩大损失，直接快速失败。
	if d := h.restrict.remaining(realm); d > 0 {
		secs := int(d.Seconds() + 0.999)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeOpenAIErrorHint(w, http.StatusServiceUnavailable, "account_restricted_hold",
			fmt.Sprintf("upstream restricted several accounts recently (403 / code 11140); dispatch paused for %ds to avoid further bans — do not rotate accounts or retry in a loop", secs),
			"wait for the restriction hold to expire or appeal to WorkBuddy; rotating accounts during a restriction wave gets more of them banned")
		st.status = http.StatusServiceUnavailable
		st.outcome = reqlog.OutcomeHTTPError
		return
	}

	// tried 按**模型**分表：本请求在这个模型上试过哪些账号。
	//
	// 为什么必须分组：本地配额/6004 降级会换模型再试，同一账号在 M 上被跳过，不代表
	// 它在 T1 上也该被跳过 —— 共用一张表会让「先换模型」那条路一个号都选不出来。
	tried := map[string]map[string]bool{}
	triedFor := func(model string) map[string]bool {
		m := tried[model]
		if m == nil {
			m = map[string]bool{}
			tried[model] = m
		}
		return m
	}
	var lastErr error
	// slotWaited 本次请求是否已经为「号都在途占满」等过一轮名额（issue #117）。
	slotWaited := false
	// queueWaited 本次请求是否已经为 6020/6021 渠道排队等过一轮（见 ErrUpstreamBusy 分支）。
	queueWaited := false
	// paramInvalidRetried 本次请求是否已为 11133（模型供应商拒绝参数）同号重试过一次。
	// 11133 的既定口径是请求级 fail-fast（同 body 换号也拒），但线上实测它也会偶发：
	// 2026-12-18 postlook-client 会话 13:46:17 被 11133 拒，19s 后下一轮（236K 前缀与
	// 3 张图完全相同）就成功了，且上游拒前已烧 7.4s（不像参数校验的秒拒）。故给一次
	// 同号重试（保住账号级前缀缓存，不换号不罚号、不占 MaxRotate 槽位），仍 11133
	// 才按原样 400 透传。
	paramInvalidRetried := false
	// paramInvalidRetryUID 非空 = 下一轮要钉死用这个账号重试（11133 偶发重试：同号才能
	// 保住账号级前缀缓存，换号就是几十万 token 的全量 miss）。
	paramInvalidRetryUID := ""
	// modelBlock 记录本次是否因「模型级冷却」而选不到号（下方 acct==nil 分支填充）。
	// 默认零值 Blocked=false = 按既有的"没有可用账号"口径报错。
	var modelBlock pool.ModelBlockStatus
	// noPick 选号失败的成因拆解（issue #276）：15 个号有余额却只看到 no_healthy_account
	// 时，得能从响应本身看出是谁挡的（保留积分 / 保底 / 在途 / 冷却 / 已试过）。
	var noPick pool.NoPick
	// noPickFailed 本请求是否在选号处失败过。日志等错误码定稿后再打：规则全量拒绝
	// 走的是 400 model_not_allowed，不是 503（issue #304）。
	noPickFailed := false

	// 会话粘性：从请求体提取会话键并解析绑定号（找不到/无效则 stickyUID 为空，走普通轮换）。
	// ExtractKey 与粘性开关解耦（issue #35 侧）：关闭粘性时会话头族的聚合主键仍按
	// 会话级（RequestIDForKey(sessKey)），不悄悄退化成轮级——提取本身与粘性无关。
	// 会话键按调用方隔离（审查 A5）：显式 conversation_id / prompt_cache_key 也带命名空间，
	// 否则任一客户端复用他人的 id 即可把受害者会话钉到自己选的账号。未配 key 的部署
	// （无租户边界）保持原值。
	sessKey := session.ExtractKeyWithHeaderScoped(body, r.Header.Get(session.SessionHeader), h.callerPrint(r))
	// 缓存槽会话段：sessKey 优先；sessKey 为空（典型是只发 user_id 的客户端，见
	// session.ExtractKey 的 anti-monopoly 闸）时用内容派生键——否则这些客户端的
	// prompt_cache_key 退化成每账号一个常量槽，同账号上多段对话互相覆盖前缀缓存
	// （issue #5：glm-5.3 大上下文周期性命中率掉到 0.2%）。
	cacheKeyID := sessKey
	if cacheKeyID == "" {
		cacheKeyID = session.DeriveCacheKey(body)
	}
	// 账号粘性也认这个派生键：上游前缀缓存按账号隔离（prompt_cache_key 掺 uid），
	// 账号一换就是全量 miss。只发 user_id 的客户端（ExtractKey 的 anti-monopoly
	// 闸返回空）此前每轮都被轮换到新号 —— 实测同一份 3.6k body 连发两次落两个不同
	// 账号、两轮都 miss 3634/3634；带 conversation_id 或什么都不带时第二轮命中
	// 3456/3634（95.1%）。
	// 派生键是 system+首条 user 的内容哈希，天然是**对话级**而非用户级：同一用户的
	// 并行对话首条 user 不同 → 键不同 → 照旧分散，原契约想避免的「一个 user 全钉在
	// 同一号」不会发生。代价是每条 8k 前缀从 0.02 credit 涨到 0.34（17×，见
	// cache_key.go 的实测）—— 这是「换号必全量 miss」的对价。
	bindKey := sessKey
	if bindKey == "" {
		bindKey = cacheKeyID
	}
	stickyUID := ""
	if h.cfg.Session != nil && bindKey != "" {
		// 按模型解析：绑定号在**当前模型**被 6004 限额时视为不可用 → 重新分配，
		// 而不是钉在限额号上反复失败（"限额后换不动号"的正解）。
		//
		// 必须用 curModel（别名/降级解析后的真实名），不是 peek.Model（客户端原名）：
		// 后续 PickByUIDForModel 用的是 curModel。用原名查时别名没有冷却记录、恒判
		// 「可用」→ 粘性命中 → 下一跳按真实名判「不可用」→ 解绑回落轮换：每个请求
		// 多一次「命中→解绑→重选」，还把 Session.Unbind + DelBind 写放大一次
		// （限流窗口内粘性形同虚设）。
		if uid, ok := h.cfg.Session.ResolveForModel(bindKey, curModel); ok {
			stickyUID = uid
		}
	}

	// 轮级聚合键：按 body 里最后一条 user 消息派生（同轮内所有上游调用同键，
	// 换 user 消息换键）。#170 起带会话键的客户端也统一走轮级（对齐官方桌面 CLI
	// 的 X-Conversation-Request-ID 轮级语义——TraceStartHook 每次 USER_PROMPT_SUBMIT
	// 清空重生成），故不再限 sessKey=="" 才计算；sessKey 由下方派生处以复合键方式
	// 入键（防不同会话同轮文本互撞）。
	// 必须在下方 prompt.Rewrite 之前取——改写会动 messages 内容，之后取会让键漂移。
	turnKey := session.TurnKey(body)

	// gateway_hint 判定所需的请求形态（image_url part）：在改写前取（与 turnKey
	// 同理）。11133「模型不支持图片」指向的前提。
	reqHasImage := hasImagePart(body)

	// 在途租约：成功选中即占名额；函数出口（含成功 return 与 panic）统一释放。
	var heldUID string
	defer func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
		}
	}()
	releaseHeld := func() {
		if heldUID != "" {
			h.cfg.Pool.Release(heldUID)
			heldUID = ""
		}
	}
	// demoteSticky 把当前粘性号「降级」而不是删除：号只是此刻不可用（软冷却 /
	// 在途占满 / 该模型 6004 限额 / realm 不符），冷却结束后它仍握着这段会话的上游
	// 前缀缓存。直接 Unbind 会让下一轮哈希到一个从没见过这段前缀的号，整段 miss；
	// Demote 只把它后移，等它恢复就能原地复用缓存（session.Demote）。
	// 本请求内把 stickyUID 清空，避免本次轮转再撞同一个号。
	// 幂等：stickyUID 已空则空操作；不会误解绑其他轮的绑定。
	demoteSticky := func() {
		if stickyUID != "" {
			h.cfg.Session.Demote(bindKey, stickyUID)
			stickyUID = ""
		}
	}
	// fail 在轮转失败分支统一：释放租约 + 若失败号正是粘性号则解绑（下次请求重新分配）。
	// 空截断救援每请求只用一次（见 starved.go）：轮转换号后不再重复救援，
	// 免得一个畸形请求把整池都打一遍。
	starvedTried := false
	fail := func(uid string) {
		releaseHeld()
		if stickyUID != "" && uid == stickyUID {
			// 账号级失败：降级而不是解绑 —— 冷却结束后它仍握着这段会话的前缀缓存。
			demoteSticky()
		}
	}
	// failKeepBinding 供**请求级错误**（内容拦截 / prompt 超长 / 图片无效 / 参数错 /
	// 工具不匹配）使用：只释放租约，**不解绑会话**。
	//
	// 这些错误与账号无关（同一个 body 换任何号都会撞），账号仍然健康、它的前缀缓存也
	// 还热着；一旦解绑，下一轮就会被分配到另一个号上，十万~几十万 token 的前缀从头
	// 重算——用户看到的就是「报错一次之后缓存就一直不生效」，而且报错越密集越会连环
	// 换号，每一跳都是全量 miss。
	failKeepBinding := func(uid string) {
		releaseHeld()
	}
	// ttfb 首 token 等待（仅流式有观测；非流式传 0 = 无观测，速率不扣减）。
	// 显式入参而不是读 st.ttfb：后者在流式分支里是**调用之后**才赋值的，
	// 靠顺序传递会让将来重排代码时静默把速率算回旧的错口径。
	recordAttempt := func(uid string, delta pool.TokenUsageDelta, credit float64, hasCredit bool, started time.Time, ttfb time.Duration) {
		st.attempts++
		if delta.HasPromptTokens {
			st.promptTokens = delta.PromptTokens
		}
		if delta.HasCompletionTokens {
			st.completionTokens = delta.CompletionTokens
		}
		if delta.HasTotalTokens {
			st.totalTokens = delta.TotalTokens
		} else if delta.HasPromptTokens || delta.HasCompletionTokens {
			st.totalTokens = st.promptTokens + st.completionTokens
		}
		// 同上（review #13）：流水行记实际使用的模型。
		delta.Model = curModel
		if delta.Model == "" {
			delta.Model = peek.Model
		}
		// 成本倍率按**当时的** curModel 现取：applyFallback 会把它换成等价模型，
		// 循环外算一次常量的话，降级流量会按原模型倍率记账 —— 而这张账本是
		// 「哪个号在哪个模型上免费/收费」的唯一事实来源，costTier 与积分保底都读它。
		// ModelRate 只是读一张 map，每 attempt 一次的代价可忽略。
		modelRate := ""
		if h.cfg.Upstream != nil {
			modelRate = h.cfg.Upstream.ModelRate(realm, delta.Model)
		}
		latency := time.Since(started)
		latencyMs := latency.Milliseconds()
		if latencyMs < 1 {
			latencyMs = 1
		}
		delta.HasLatencyMs = true
		delta.LatencyMs = latencyMs

		// HasCompletionTokens 是「本次有没有 token 观测」的独立判断，与速率怎么算
		// 无关，所以留在调用点；速率本身的边界（TTFB 缺失/超界）收在 tokensPerSecond。
		if delta.HasCompletionTokens {
			if tps, ok := tokensPerSecond(delta.CompletionTokens,
				time.Duration(latencyMs)*time.Millisecond, ttfb); ok {
				delta.HasTokensPerSecond = true
				delta.TokensPerSecond = tps
			}
		}
		h.cfg.Pool.RecordTokenUsage(uid, delta)
		// 延迟感知路由（2026-11-27）：把流式首字节耗时喂给账号级 EWMA，供选号降权慢号。
		// ttfb<=0 时 NoteLatency 内部直接返回 —— 非流式天然没有首帧观测，其「TTFB」是
		// 全部生成耗时，量纲不同不能混进同一信号。
		h.cfg.Pool.NoteLatency(uid, ttfb.Milliseconds())

		// 用量时序记录。ok 以「上游是否给了 usage」判定：空 delta 意味着这次尝试
		// 没拿到任何 token 统计（传输错误 / >=400 / 解析失败），计为失败尝试。
		// 失败也计入请求数——否则重试放大在「用量」视图里看不见。
		if h.cfg.Usage != nil {
			realm := "cn"
			if a, ok := h.cfg.Pool.Status(uid); ok && a.Realm != "" {
				realm = a.Realm
			}
			h.cfg.Usage.Add(time.Now(), realm, uid, delta.Model, usage.Delta{
				PromptTokens:     delta.PromptTokens,
				HasPromptTokens:  delta.HasPromptTokens,
				CompletionTokens: delta.CompletionTokens,
				HasCompletion:    delta.HasCompletionTokens,
				TotalTokens:      delta.TotalTokens,
				HasTotal:         delta.HasTotalTokens,
				Credit:           credit,
				HasCredit:        hasCredit,
				HasCacheTokens:   st.hasCache,
				CacheHitTokens:   st.cacheHit,
				CacheMissTokens:  st.cacheMiss,
				ModelRate:        modelRate,
				LatencyMs:        delta.LatencyMs,
				HasLatency:       delta.HasLatencyMs,
				TokensPerSecond:  delta.TokensPerSecond,
				HasTPS:           delta.HasTokensPerSecond,
			}, delta.HasTotalTokens || delta.HasCompletionTokens || delta.HasPromptTokens)
		}
	}

	// 系统提示词改写（出站前、轮转前；每个请求一次）。
	//   - custom：用自有提示词替换客户端 system/developer（从源头消灭 system 指纹误报）。
	//   - append：开头连续 system/developer 块后插自有提示词，既有消息逐字不动
	//     （客户端项目规范/工具约定与网关提示词并用，issue #129）。
	//   - passthrough / append：透传客户端原始 system（append 则再插一条网关 system）。
	// 内容被拦时的抢救不再挂在「进程级降级态」上，改由 rescue.go 的**步骤记忆**驱动
	// （见下方 rescueKeyOf / rescueBlocked）：只有真撞过墙的请求才多花调用。
	// toolStripApplied 11128 的最后一层抢救只做一次（见 ErrContentBlocked 分支）：
	// 摘掉 tools[].function.description 再试一个来回，避免无界重试。
	toolStripApplied := false
	// sanitizeRescueApplied 11128 的**第一层**抢救（见 ErrContentBlocked 分支）：
	// 出站脱敏被关（features.sanitize_blacklist_fingerprints=false）时，DSH 系客户端
	// 的 system 里必然带着上游拉黑的指纹，逐字出站就是确定性 400。只对本次请求
	// 强制脱敏重试一次，不写回配置、不改全局开关。
	sanitizeRescueApplied := false
	// 身份首句替换必须先于模式分支（吸收 qcgzxw `a7f10ad1`）：只动客户端原始身份句。
	// 旧版还要求「不在降级期」——降级态已被内容抢救的**步骤记忆**取代（见 rescue.go），
	// 不再有进程级降级标志，这条替换因此始终生效。
	if h.cfg.PromptIdentityOverrideEnabled &&
		(h.cfg.PromptMode == "passthrough" || h.cfg.PromptMode == "append") {
		body = prompt.OverrideHarnessIdentity(body, h.cfg.PromptIdentityOverrideText)
	}
	// 内容抢救的成功步骤记忆（rescue.go）：
	//   - key 要整段解码 body，只在真用得上时才算（表空 = 绝大多数请求，免掉这次
	//     全量解析；1.6 MB body 在慢 CPU 上实测 37 ms/次）；
	//   - key 必须落在**改写前**的原文上：custom/append 与抢救步骤都会替换 body，
	//     晚算哈希与查表值对不上。
	rescueRealm, _ := ResolveModel(peek.Model)
	if rescueRealm == "" {
		rescueRealm = "cn" // 无前缀按国内版，与面板 realm 口径一致
	}
	rescueModel := curModel
	var origBody []byte // 「EnsureSystemFirst 之后、抢救之前」的形态，见下方赋值处的说明
	rescueKeyValue := ""
	rescueKeyOf := func() string {
		if rescueKeyValue == "" {
			rescueKeyValue = rescueKey(origBody, rescueRealm, rescueModel, h.cfg.PromptMode, h.cfg.PromptText)
		}
		return rescueKeyValue
	}
	var rescueSteps []int
	rescueStage, rescueAttempts := 0, 0
	rescueRemembered, rescueInvalidated := false, false
	if h.cfg.PromptMode == "custom" && h.cfg.PromptText != "" {
		body = prompt.Rewrite(body, h.cfg.PromptText)
	} else if h.cfg.PromptMode == "append" && h.cfg.PromptText != "" {
		body = prompt.Append(body, h.cfg.PromptText)
	}
	// 渠道校验兜底：上游要求 messages[0] 必须是 system（首条 user 直接 400
	// 11-128「first message is not system prompt」，首条 developer 报 unapproved
	// channel）——2026-10-20 真机实测三条对照。custom/append 天然以 system 开头，
	// passthrough 透传客户端消息时可能首条就是 user，故统一兜一次。
	body = prompt.EnsureSystemFirst(body, h.cfg.PromptText)
	// origBody 取「渠道兜底之后、抢救之前」的形态：passthrough 客户端不带 system 时
	// 原文里一条 system 都没有，rescueKey 会返回空串、整条抢救链静默失效
	// （2026-11-29 复现：首条 user + tools 描述命中指纹，只有摘描述那层兜住了）。
	origBody = body
	// 回放「上次在这里确认有效的步骤序列」：按原顺序精确重放（先拆后搬与先搬后拆
	// 结果不同，顺序是记忆的一部分）。命中后仍被拦 → 记忆失效并回试原文。
	if !h.rescue.empty() {
		for _, step := range h.rescue.lookup(rescueKeyOf(), time.Now()) {
			if transformed, ok := applyRescueStep(body, step); ok {
				body = transformed
				rescueSteps = append(rescueSteps, step)
				rescueStage = step
			}
		}
	}
	if len(rescueSteps) > 0 {
		rescueAttempts = 1
		rescueRemembered = true
		log.Printf("content rescue: replaying confirmed stage=%d", rescueStage)
	}
	// 只在「同一模型、本次真的做过抢救、且没被判定失效」时学习：换号/降级后模型
	// 变了，那条序列未必成立。
	learnRescue := func() {
		if !rescueInvalidated && curModel == rescueModel && len(rescueSteps) > 0 {
			h.rescue.remember(rescueKeyOf(), rescueSteps, time.Now())
		}
	}
	// rescueBlocked 内容拦截后推进一层抢救。
	// 抢救有**自己的 3 次预算**，不占 MaxRotate —— 否则 system 可拆句的客户端在
	// MaxRotate 缺省值下第三层发不出去，末端落 503 而不是 400 content_blocked。
	rescueBlocked := func() bool {
		if rescueRemembered {
			h.rescue.forget(rescueKeyOf())
			rescueInvalidated = true
		}
		if rescueKeyOf() == "" || rescueAttempts >= 3 {
			return false
		}
		for rescueStage < 3 {
			rescueStage++
			if transformed, ok := applyRescueStep(body, rescueStage); ok {
				body = transformed
				rescueSteps = append(rescueSteps, rescueStage)
				rescueAttempts++
				log.Printf("content rescue: retry stage=%d attempt=%d", rescueStage, rescueAttempts)
				return true
			}
		}
		return false
	}

	// outbound model 名重写为 bareModel（D6）：realm 前缀是网关侧路由协议，
	// 上游不认前缀（global 账号也请求裸模型名）。裸名时 bareModel==peek.Model 恒等。
	if bareModel != peek.Model {
		body = rewriteModel(body, bareModel)
	}
	// 非流式 n>1 必须钳掉（BUG-01）：上一版把这段嵌在「带 realm 前缀」的分支里，
	// 而 OpenAI 兼容客户端默认发**裸名**（bareModel == peek.Model）—— 那条分支根本不进，
	// 于是最需要钳制的常规请求反而没被钳。Aggregate 把所有 choice 的 delta 追加进
	// 同一个 builder，只输出 choices[0]，客户端拿到多条候选首尾粘连的正文。
	if !peek.Stream {
		body = clampNToOne(body)
	}

	// 会话头族（issue #35）：后台按 X-Conversation-Request-ID（对话轮级）聚合请求，
	// 官方客户端一次 user send 内所有 tool call/重试/换号复用同一个 ID。此处**轮转
	// 循环外**生成一次，循环内每次出站原样复用 → 换号/重试/降级全部同 ID，后台不再
	// 碎片化（此前网关一个都不发，上游按 HTTP 请求逐条记账，同一对话几十上百个
	// RequestID）。
	//   - conversationID：body 提取（透传客户端原值，缺省空串——不伪造）；
	//   - conversationRequestID：入站 X-Conversation-Request-ID 透传优先，否则按
	//     粘性 key 进程内稳定生成；粘性 key 也空时走轮级兜底（TurnKey/TurnRequestID），
	//     无 user 消息时退化成本请求级随机——轮转内捕获一次即共享；
	//   - messageID 在 ChatHeaders 内每条消息生成（消息级独立，无需外部可见）。
	// ConversationID passes the client dialog id through. Clients that have none
	// (Anthropic / Claude Code traffic) fall back to the session key, otherwise
	// the upstream prompt_cache_key degrades into one constant per account and
	// every client on that account ends up sharing a single, constantly evicted
	// prefix-cache slot.
	// rawConvID 保留客户端**原值**（空 = 客户端没声明）：对话归集要靠它区分
	// 「客户端亲口说的一个对话」与「网关按内容推测的」，下面的回落值不能拿来判来源。
	rawConvID := session.ResolveConversationID(body)
	convID := rawConvID
	if convID == "" {
		convID = sessKey
	}
	chatMeta := upstream.ChatMeta{ConversationID: convID, CacheKeyID: cacheKeyID}
	if v := r.Header.Get("X-Conversation-Request-ID"); v != "" {
		chatMeta.ConversationRequestID = v
	} else if turnKey != "" && sessKey != "" {
		// 轮级复合键：sessKey 入键防跨会话同轮文本互撞（#170 统一轮级）。
		chatMeta.ConversationRequestID = session.TurnRequestID(sessKey + ":" + turnKey)
	} else if turnKey != "" {
		// 无会话键客户端：纯轮级键（既有兜底语义不变，存量会话键值零漂移）。
		chatMeta.ConversationRequestID = session.TurnRequestID(turnKey)
	} else if sessKey != "" {
		// 残留空态兜底（无 user 消息/无可签名内容）：会话级聚合，好于请求级随机。
		chatMeta.ConversationRequestID = session.RequestIDForKey(sessKey)
	} else {
		// 无会话键也无轮级键：请求级随机（轮转内捕获一次即共享）。
		chatMeta.ConversationRequestID = session.TurnRequestID("")
	}
	chatMeta.TraceID = r.Header.Get("X-Trace-ID")

	// 对话级积分归集（面板「一次对话花了多少」）：按「客户端声明 > 网关推测」选一个键。
	// 三个变量此时都在作用域内（sessKey / cacheKeyID 在轮转循环外算过，重试/换号/降级
	// 共享同一个键）。来源必须分开标：派生键是网关推测，同一句开场白开两个对话会被
	// 并成一笔，面板要能看出这一点。
	switch {
	case rawConvID != "":
		st.convKey, st.convSource = rawConvID, reqlog.ConversationSourceID
	case sessKey != "":
		st.convKey = conversationKeyOf(sessKey)
		st.convSource = reqlog.ConversationSourceKey
		if session.IsDerivedKey(st.convKey) {
			st.convSource = reqlog.ConversationSourceDerived
		}
	case cacheKeyID != "":
		// 走到这里说明会话键为空：cacheKeyID 来自 DeriveCacheKey。
		st.convKey, st.convSource = conversationKeyOf(cacheKeyID), reqlog.ConversationSourceDerived
	}

	// 11128 取证：记下**真正出站**的那份 body（prepareBody 之后）。
	//
	// 此前快照拿的是入站 body，于是「快照里明明有那段指纹」和「上游照样 400」
	// 能同时成立 —— 实际发出去的东西早就被合并/脱敏改过。排障时按快照删段会
	// 一路删空也删不掉（blocked-20261120-134043.620.json 就是这么误判的）。
	// 只在同一个请求的协程内写、循环结束后读，无需加锁。
	var lastOutbound []byte
	chatMeta.OnOutbound = func(b []byte) {
		lastOutbound = append(lastOutbound[:0], b...)
		// 出站体里的档位是降级/补默认档后的生效值（st.effortReq 是客户端原值）。
		st.effort = effortFromBody(b)
	}

	// 静默回合救援（issue #44）：客户端声明了 tools，模型却只回一句 stop —— agent
	// 回合就此静默结束，用户只能手动再催一句（2026-10-24 线上：82 个 tools、
	// finish_reason=stop、零 tool_calls）。
	//
	// 救援方式：把请求改成 tool_choice=required 重发一次。只有改得动（客户端没把
	// 工具关掉、也没钉死某个函数）才值得扣帧等待 —— 否则重发就是原样再撞一次。
	// W2-09：这里只要「改不改得动」，不要改写后的 body —— 用判定版避免把整份
	// body 再解一遍、序列化一遍（旧代码 `_, canForceTools := force...` 丢弃结果
	// 却仍付出一次全量 marshal）。
	canForceTools := canForceToolChoiceRequired(body)
	// 客户端原发的 tool_choice 短标签（空串 = 没发，默认 auto）：静默回合 WARN 用它
	// 判断「是不是客户端自己把工具关了」。必须在 body 被救援改写前取。
	clientToolChoice := toolChoiceLabel(body)
	silentRetried := false
	// silentBudget 静默回合救援的**额外**名额，不占轮转额度：MaxRotate=1 的部署
	// 也该有一次救援机会（否则这条修复在最保守的配置下等于不存在）。
	silentBudget := 0
	// stopRotate 就地停手（11140 设备/出口级风控，见 restrict.go）：本轮结束后不再换号。
	// 用标志而不是直接 break，是为了让当前这次尝试照常走完记账/日志，下一轮开头再退出。
	stopRotate := false

	// tryPoolQuotaFallback 全池该模型都被 6004 用量配额停住时，先**换号等窗口**而不是
	// 降级到另一个付费档。清 tried 让本轮重新选号（配额按 (账号,模型) 记，别的号可能还有）。
	tryPoolQuotaFallback := func(to string) bool {
		if !poolQuotaPair(to) || !modelBlockAllQuota(h.cfg.Pool.ModelBlockedForRealm(curModel, realm)) {
			return false
		}
		log.Printf("model fallback: %s -> %s (all accounts model quota limited, realm=%s)",
			logModel(curModel), logModel(to), realm)
		applyFallback(to)
		st.modelEff = to
		clear(triedFor(curModel))
		return true
	}
	// 换号预算（#311）：与 MaxRotate 正交的两个概念，别混。
	//
	//   MaxRotate       —— 一次请求最多**换几次号**（运维配的总闸）。i-- 的路径
	//                      （排队等待、内容抢救、同账号换模型）不消耗它。
	//   silentBudget    —— 静默回合救援的**额外**名额（命中才 +1），不占 MaxRotate。
	//   accountBudget   —— 6004「先换号」这条路最多走几个**不同账号**。
	//
	// 为什么要有第三个：6004 换号如果也消耗 MaxRotate，MaxRotate=1 的部署在第一个号
	// 撞 6004 后就直接落到 429/503 —— 而池里别的号可能还有这个模型的免费窗口。
	// 所以 6004 换号走 i--（不占 MaxRotate），由 accountBudget 兜住「别把整池刷一遍」。
	//
	// accountBudget 的取值：优先用限流 tracker 算出的「可路由账号数」（它已扣掉本地
	// 配额到线的号）；tracker 未装配或算不出（返回 0）时退回**池内该域可用账号数** ——
	// 退回 MaxRotate 会让单账号/小池部署退化成「试一个就放弃」，正是这条要修的病。
	accountTries := 0
	accountBudgetSpent := false
	// 6004 处理顺序锚在**原请求模型**，不跟着降级后的 curModel 变：链上的目标模型
	// 通常没有自己的顺序配置，跟着 curModel 查会退回默认 account_first，把已经进入
	// 「先换模型」的请求半路改成「先换号」。整轮只认原模型 M 的策略。
	limitOrder := ratelimit.OrderAccountFirst
	if tr := h.cfg.ModelLimits; tr != nil {
		limitOrder = tr.LimitOrder(realm, bareModel)
	}
	// 取值：池内该域可用账号数。合入 #311 后可优先用限流 tracker 的
	// RoutableAccounts（它已扣掉本地配额到线的号，比这里更准）。
	accountBudget := len(h.cfg.Pool.AvailableUIDsForRealm(realm))
	if accountBudget <= 0 {
		accountBudget = 1
	}
	for i := 0; i < h.cfg.MaxRotate+silentBudget; i++ {
		if stopRotate {
			break
		}
		// 模型限流映射的本地强制（model limits）：在**选号之前**按 (域, 模型) 的配额
		// 判一次，该拦就拦、该降就降。
		//
		// 为什么不等到撞上游再靠 6004 兜底：本地已经知道超额时还发出去，白烧一次上游
		// 调用，还可能把账号推进冷却，反而更慢更贵。tracker 为 nil（未装配）时整段跳过，
		// 未启用该功能时行为逐字节不变。
		if tr := h.cfg.ModelLimits; tr != nil {
			// 连降：降到一个**自己也超额**的目标等于没解决问题，所以每降一级就地重判。
			// 上限 modelLimitDegradeHops 级：三级足够覆盖「A 用尽 → B 也用尽 → C 有余量」，
			// 又不至于把请求体里的顶层 model 改得面目全非。
			var d ratelimit.Decision
			for hop := 0; hop < modelLimitDegradeHops; hop++ {
				d = tr.Decide(realm, curModel)
				// 这里**不**套 6004 的「全池额度冷却」门控（收尾修正）：这条链是运维在
				// 面板上写下的显式意图（本地配额吃紧就换模型），跟上游有没有 6004 无关；
				// 套上去会让「本地配额超了但还没人撞过 6004」的部署彻底不降级。
				// 跨付费档那次额外要求（poolQuotaPair）只作用于**选号失败**那条路径。
				if d.Action == "" || d.Action != ratelimit.ActionDegrade ||
					d.Target == "" || activeFallbackTried[d.Target] {
					break
				}
				log.Printf("model limit degrade: %s -> %s (realm %s): %s",
					logModel(curModel), logModel(d.Target), realm, d.Reason)
				applyFallback(d.Target)  // 只改 curModel，bareModel 保持原模型
				d = ratelimit.Decision{} // 降级成功：下一轮重新判，直到放行或降无可降
			}
			// 走到这里还有 action：只可能是 hold，或「降无可降」（链上目标为空/已试过）。
			// 两者同路 —— 把用户硬送到一个已知超额或不存在的地方没有意义。
			if d.Action != "" {
				msg := fmt.Sprintf("model %s hit its token/credit quota on realm %s", curModel, realm)
				if d.Reason != "" {
					msg = fmt.Sprintf("model %s hit its token/credit quota on realm %s: %s", curModel, realm, d.Reason)
				}
				// Retry-After：给客户端「窗口最早什么时候翻篇」的近似提示。不给重试
				// 时刻的 429 只会让客户端按指数退避空转。
				if d.RetryAfterSec > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(d.RetryAfterSec))
				}
				writeOpenAIErrorHint(w, http.StatusTooManyRequests, "model_limit_hold", msg,
					"this is a local quota policy, not an upstream rate limit: retrying the same model keeps failing until the window rolls over; pick another model or ask the operator to raise the quota")
				return
			}
		}
		// 选号：粘性号优先（PickByUIDForModel 已校验该模型可用性 + 在途未满），否则普通轮换。
		var acct *auth.Auth
		// 换号预算用完时不再选新号：只走 acct==nil 的 fallback/429 出口。
		if paramInvalidRetryUID != "" {
			// 11133 偶发重试：钉死同号（不走 sticky / tried 路径）。该号若已不可用
			// （冷却 / 在途占满 / 模型限额）→ PickByUIDForModel 返回 nil，下面照常回落常规选号。
			acct = h.cfg.Pool.PickByUIDForModel(paramInvalidRetryUID, curModel)
			paramInvalidRetryUID = ""
			if acct != nil && realm != "" && acct.Realm() != realm {
				acct = nil
			}
		} else if !accountBudgetSpent && stickyUID != "" {
			acct = h.cfg.Pool.PickByUIDForModel(stickyUID, curModel)
			if acct == nil || (realm != "" && acct.Realm() != realm) {
				// 粘性号在当前模型不可用或 realm 不符 → 降级到候选末位（不是解绑）。
				demoteSticky()
				acct = nil
			} else if !h.cfg.Pool.Acquire(acct.UID) {
				// 粘性命中也要在途名额。PickByUIDForModel 只做过滤不占位，这里 CAS
				// 抢不到就降级回落普通轮换。
				demoteSticky()
				acct = nil
			}
		}
		if acct == nil && !accountBudgetSpent {
			// 模型感知 + realm 感知选号：模型非空时启用 6004 模型级冷却豁免
			// （healthyForModel），realm 谓词过滤跨域账号。
			// 选号与在途占位在**同一把锁内**完成（check-then-act 收敛，见 pool.pick.go）。
			// 本地配额到线的账号在**选号前**排除：不先选中再 429，因此不消耗换号预算。
			// 必须按**当前** curModel 现算：上面的 hop 循环可能已经把模型降级了，
			// 用降级前的集合会把新模型上还有额度的号一起排掉（表现为 503 no_healthy_account）。
			quotaExcluded := map[string]bool(nil)
			if tr := h.cfg.ModelLimits; tr != nil {
				quotaExcluded = tr.ExcludedAccounts(realm, curModel)
			}
			pickSkip := triedFor(curModel)
			if len(quotaExcluded) > 0 {
				pickSkip = make(map[string]bool, len(pickSkip)+len(quotaExcluded))
				for uid := range triedFor(curModel) {
					pickSkip[uid] = true
				}
				for uid := range quotaExcluded {
					pickSkip[uid] = true
				}
			}
			acct = h.cfg.Pool.PickAcquireExcludingForRealm(pickSkip, curModel, realm)
		}
		if acct != nil {
			// 去重表跟着当前账号走：A 试过的降级目标不能挡住 B；同一账号内
			// A→B→A 仍会被这张表拦住。
			activeFallbackTried = fallbackTriedFor(acct.UID)
		}
		if acct == nil {
			// issue #117：全池该模型没号，但原因不是冷却而是**在途占满**时，等一个
			// 名额再试一次。此前直接 503「all accounts are temporarily unavailable」，
			// 而真实情况是并发把剩下的号打满了 max_in_flight：两号池里一号撞 6004 锁
			// 模型后只剩 3 个名额，第 4 个并发请求必然 503，其实几十毫秒后就有名额。
			// 只等一次、不占在途名额；上限 busyWaitCap（与其它等待同预算）。
			// 放在模型降级之前：名额马上就有，没有理由先降级到更差的模型。
			if !slotWaited && h.cfg.Pool.SlotWaitForRealm(curModel, realm) {
				slotWaited = true
				log.Printf("slot-wait: model=%s realm=%q all healthy accounts at in-flight cap, waiting up to %s then retry once (issue #117)",
					logName, realm, busyWaitCap)
				if !waitForSlot(r.Context(), h.cfg.Pool, curModel, realm) {
					break // 客户端已断连：不必再等
				}
				i-- // 等待不算一次换号：槽位留给真正的尝试
				continue
			}
			// ⭐ 模型降级兜底（20261021 补的真实缺口）：全池该模型都处于 6004 冷却时，
			// PickExcludingForRealm 直接返回 nil —— 若只在上游返回 6004 后降级，这里会
			// **先报 503、根本走不到降级**，恰好在最需要降级的场景（全池被限流）失效。
			// 故在「选不到号」时也尝试换模型：锁定等值模型后重新进入下一轮选号。
			// 「先换模型」走到链尾仍选不到号：回到原请求模型 M，换下一个账号继续。
			// 不能在这里直接按链尾模型的本地配额报 429 —— A 在 M 上 6004 只说明 A 的
			// M 额度满了，B 的 M 额度大概率还在，停在低配模型上会白浪费 B 的主力额度。
			if limitOrder == ratelimit.OrderModelFirst && curModel != bareModel {
				if setOutboundModel(bareModel) {
					log.Printf("model-first chain exhausted: %s -> %s, continue account rotation", logModel(curModel), logModel(bareModel))
					accountTries = 0
					accountBudgetSpent = false
					i-- // 回原模型换号不消耗 MaxRotate
					continue
				}
			}
			// 本地 token 配额全满且没有备用链：429，不落到下面的 503 no_healthy_account
			// （那是「账号不可用」，客户端会按服务端故障重试）。
			if tr := h.cfg.ModelLimits; tr != nil && tr.LocalQuotaExhausted(realm, curModel) {
				row, _ := tr.RowOf(realm, curModel)
				resetAt, _ := time.Parse(time.RFC3339, row.QuotaResetAt)
				tr.RecordLimitEvent(ratelimit.LimitEvent{
					At: time.Now(), Realm: realm, Model: curModel,
					Source: ratelimit.LimitSourceLocalQuota, Scope: ratelimit.LimitEventScopePool,
					Tokens: row.Pool.UsedTokens, Credits: row.Pool.UsedCredits,
					Requests: row.Usage.Requests, ResetAt: resetAt,
					Reason: "all accounts reached the local token quota",
				})
				if row.RetryAfterSec > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(row.RetryAfterSec))
				}
				msg := fmt.Sprintf("all accounts reached the local token quota for model %s on realm %s", curModel, realm)
				writeOpenAIErrorHint(w, http.StatusTooManyRequests, "local_quota_exhausted", msg,
					"this is a local quota policy, not an upstream failure: retry after the window rolls over, raise the quota, or configure a fallback chain")
				st.status = http.StatusTooManyRequests
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// on_hit=hold：全满直接 429，不使用备用模型。上面的本地配额只覆盖一种全满；
			// 全部账号被 6004/其它上游限流挡住时也要给 429，而不是 503。
			if tr := h.cfg.ModelLimits; tr != nil {
				if row, ok := tr.RowOf(realm, curModel); ok && row.OnHit == ratelimit.OnHitHold {
					blk := h.cfg.Pool.ModelBlockedForRealm(curModel, realm)
					if row.LimitState == "locked" || blk.Blocked {
						retry := row.RetryAfterSec
						if retry <= 0 && !blk.Until.IsZero() {
							retry = int(time.Until(blk.Until).Seconds() + 0.999)
						}
						if retry > 0 {
							w.Header().Set("Retry-After", strconv.Itoa(retry))
						}
						writeOpenAIErrorHint(w, http.StatusTooManyRequests, "model_limit_hold",
							fmt.Sprintf("model %s is at its local quota on realm %s and on_hit=hold", curModel, realm),
							"on_hit=hold means no fallback model is used; wait for the window or raise the quota")
						st.status = http.StatusTooManyRequests
						st.outcome = reqlog.OutcomeHTTPError
						return
					}
				}
			}
			if to := fallbackTo(); tryPoolQuotaFallback(to) {
				i--
				continue
			} else if to != "" && !poolQuotaPair(to) {
				log.Printf("model fallback: %s -> %s (no account for model, 6004 blocked)", logModel(curModel), logModel(to))
				if applyFallback(to) {
					// 新模型有自己的一张 tried 表与换号预算：原模型上试过的账号、
					// 已经花掉的换号次数都不带过去，否则降级后一个号都选不出来。
					accountTries = 0
					accountBudgetSpent = false
					i-- // fallback 不消耗 MaxRotate：下一轮要能真正选到新模型
					continue
				}
			}
			st.status = http.StatusServiceUnavailable
			// 记下"是不是模型级阻塞"。选号返回 nil 有两种完全不同的成因：
			//   (a) 池子真的没有可用号（账号级冷却/在途占满/积分保底）；
			//   (b) 号都在，但每个号都对这个模型处于模型级冷却（11102/6004）。
			// 两者此前都报 no_healthy_account，导致「模型不可用」被读成「号全挂了」。
			// 在这里取一次快照，供下方错误构造区分；按 realm 统计，否则另一域的
			// 健康号会把「本域全被模型级冷却挡住」掩盖成还有号可服务。
			modelBlock = h.cfg.Pool.ModelBlockedForRealm(curModel, realm)
			noPick = h.cfg.Pool.NoPickForRealm(curModel, realm, triedFor(curModel))
			// 日志等错误码定稿后再打（#304）：全量被 model_rules 拒绝时实际回的是
			// 400 model_not_allowed，这里若写死 503 会刷出成片假告警。
			noPickFailed = true
			break
		}
		// 在途名额已在选号时**锁内占好**（PickAcquireExcludingForRealm）：此前是
		// 「pick 过滤 + Acquire CAS」两步，中间没有保留 —— 并发时多个请求会同时选中
		// 同一个还有空位的号，只有一个 CAS 成功，其余把这个号写进 tried 重选、本轮
		// 再也选不到它 → 明明空位几十毫秒后就出现，客户端却拿到 503。
		// 注意 tried / st.uid / st.nick 仍在**占位成功之后**才记（bug-08）。
		heldUID = acct.UID
		triedFor(curModel)[acct.UID] = true
		st.uid = acct.UID
		// 同步昵称：请求流水行只写 uid8 时无法直观看是哪一号，昵称随本次选号带入日志行。
		st.nick = acct.NicknameValue()
		st.realm = acct.Realm()

		// token 临近过期 → 先 refresh（失败冷却换号）
		if acct.NeedsRefresh(h.cfg.RefreshSkew) {
			if err := h.cfg.Upstream.RefreshToken(acct); err != nil { // 我们无 RefreshTokenIfNeeded（该封装在 280fee08 里），NeedsRefresh 已在上一行判定
				var ue *upstream.Error
				// refresh token 失效 ≠ 账号不可用：AT 尚未过期时本请求仍会成功
				// （issue #83 生产实测：refresh 恒 12153 的号 chat 仍 200）。
				// 这种号不罚、也不换号——直接拿现有 AT 发这一次请求。
				if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead && upstream.SessionDeadButUsable(acct) {
					h.cfg.Pool.MarkRenewDead(acct.UID, upstream.RefreshDeadKind(ue))
					log.Printf("INFO: [server] 账号 %s refresh token 已失效（%s）但 access token 仍有效，用现有 token 继续",
						logfmt.Label(acct.UID, acct.NicknameValue()), upstream.RefreshDeadKind(ue))
				} else {
					lastErr = err
					if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead {
						// 三振才判死（与 scheduler 保活、applyErrorPolicy 同口径）：
						// 一次网络抖动 / 上游闪断 / refresh 竞态就把账号永久下线太狠，
						// 只能人工解冻或重登。state.go 的注释早就写明这是已知误杀源。
						if h.cfg.Pool.NoteSessionDead(acct.UID) {
							log.Printf("ERR: [server] acct=%s disabled after %d consecutive 12153 (refresh)",
								logfmt.Label(acct.UID, acct.NicknameValue()), pool.SessionDeadThreshold())
						}
					} else {
						h.cfg.Pool.NoteError(acct.UID)
					}
					fail(acct.UID)
					if !rotateBackoff(i, r.Context()) {
						break // ctx 取消：终止轮转（refresh 失败换号退避）
					}
					continue
				}
			} else if err := acct.SaveAtomicRetry(); err != nil {
				// 刷新成功但落盘失败：下次启动会用旧 token，必须暴露
				log.Printf("ERR: [server] chat refresh acct=%s: save auth failed: %v", logfmt.Label(acct.UID, acct.NicknameValue()), err)
			}
		}

		// 客户端 IP 按请求传递（PassthroughIP 开启时注入；消除共享字段竞态）。
		attemptStarted := time.Now()
		rc, status, respBody, terr := h.cfg.Upstream.ChatStreamContext(r.Context(), acct, body, clientIP, chatMeta)
		// 11‑-128「请求被拦截，请重新发送」：上游渠道校验的**建议重发**暂停，
		// 不是对报文本身的判决。同一账号、同一 body 重发最多 advisoryResendMax 次
		// （400ms、800ms 退避）；其它 4xx 一次都不重试。
		//
		// 为什么必须在这里（而不是靠上面的轮转）：这是请求/渠道级信号，换号只会
		// 让下一个健康号撞同一堵墙。同号重发才能保住前缀缓存（同号 97–99% vs
		// 换号 0–12%）。
		resendAborted := false
		for resend := 0; resend < advisoryResendMax && isAdvisoryResponse(status, respBody); resend++ {
			// 每次被拦都是一次真实上游尝试：st.attempts / 用量视图里的重试放大要可见。
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			delay := advisoryResendBase * time.Duration(resend+1)
			log.Printf("WARN: [server] chat acct=%s model=%s: upstream advisory block (11‑-128), resend %d/%d in %s",
				logfmt.Label(acct.UID, acct.NicknameValue()), bareModel, resend+1, advisoryResendMax, delay)
			if !sleepCtx(r.Context(), delay) {
				resendAborted = true // 客户端已断连：别再拿这份 11‑-128 去罚号
				break
			}
			attemptStarted = time.Now()
			rc, status, respBody, terr = h.cfg.Upstream.ChatStreamContext(r.Context(), acct, body, clientIP, chatMeta)
		}
		// 分类信封一次成型：upstream 已在错误路径返回 *upstream.Error（Kind +
		// Retry-After 头解析）。传输层错误（非 *Error）走抖动换号分支；防御分支
		// （terr 为 nil 但 status>=400，如 ErrNone 兜底）回落本地 Classify，双保险。
		var uerr *upstream.Error
		if errors.As(terr, &uerr) {
			status = uerr.Status
		}
		if resendAborted {
			st.outcome = reqlog.OutcomeInterrupted
			failKeepBinding(acct.UID)
			break
		}
		if uerr == nil && terr != nil {
			// 客户端已断连（点停止 / 关页面 / 切网络）：这是**客户端行为**，与账号
			// 健康无关。此前它落进下面的「网络层抖动」分支，NoteFailures 连喂 5 次
			// 就把健康号降权 10 分钟 —— Agent 场景频繁取消长任务时，整池号轮着进
			// 降权期，表现为「明明有号却 503」，日志还把原因写成 consecutive failures。
			if r.Context().Err() != nil {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeInterrupted
				fail(acct.UID)
				// 打出「客户端等了多久才走」：这是判断「谁先超时」的唯一线索 ——
				// 客户端取消而上游还没回响应头，说明客户端的耐心比上游 TTFB 短，
				// 网关这边再改超时也没用（要改的是客户端，或换更快的模型/线路）。
				log.Printf("INFO: [server] chat acct=%s model=%s: 客户端在 %s 后取消（上游尚未回响应头）→ 记 Interrupted，不罚号",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName,
					time.Since(attemptStarted).Round(time.Millisecond))
				break
			}
			// 上游超时 / 停滞：**不换号、不罚号**。
			//
			// 超时不是账号的问题：同一份请求换到别的号，撞上的是同一个慢上游，
			// 只会把客户端拖到 MaxRotate × header_timeout（部署值 600s 时最坏
			// 约半小时），期间还给一串健康号喂连败计数。此前全仓没有任何超时
			// 识别，超时和"网络抖动"共用同一条换号路径。
			//
			// 判定三态：net.Error.Timeout()（ResponseHeaderTimeout / Client.Timeout）、
			// 显式 deadline（DeadlineExceeded / os.ErrDeadlineExceeded）、以及
			// **客户端仍在但 ctx 被取消**——那只能是我们自己的空闲看门狗掐的流，
			// 也就是上游停滞。客户端主动断连时 r.Context() 已取消，走下面的抖动分支。
			if isUpstreamTimeout(terr, r.Context().Err() != nil) {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				st.status = http.StatusServiceUnavailable
				lastErr = fmt.Errorf("%w: %v", errUpstreamTimeout, terr)
				log.Printf("WARN: [server] upstream timeout acct=%s: %v (rotation stopped, account not penalized)",
					logfmt.Label(acct.UID, acct.NicknameValue()), terr)
				break
			}
			// 网络层抖动：只换号，不喂熔断计数（传输层错误对连续失败连坐熔断过于严苛）。
			// 连败兜底（issue #114）：喂连败计数——连不上上游是「不知道原因的失败」，
			// 连败 N 次临时出池，单次/偶发不罚（NoteFailures 内部达阈才动作）。
			// 上游 client 已打 transport error 日志。
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = http.StatusServiceUnavailable
			lastErr = terr
			// 出口级归因（egress.go）：走到这里的传输层失败**只可能**是直连路径
			// （经代理的失败是 proxypool.Error，上面已终止轮转），而直连出口由本域
			// 全部账号共用。拨号/TLS 失败发生在上游看到这个号之前，不携带「这个号
			// 坏了」的任何证据；记到账号头上时，一次链路抖动会顺着轮转逐个给被选中
			// 的号记连败——hub 现场实测 4 小时 196 次 URLError 陆续降权 13 个号，
			// 而链路只断了几秒。改记出口，退避降到秒级。
			//
			// 这里不做「一个号只计一次」的去重：出口计数要按次数累加，streak 才能
			// 走完 1s/2s/4s 三级阶梯后快速失败。
			streak := h.cfg.Pool.NoteEgressFailure(egressKey(acct), time.Now())
			fail(acct.UID)
			// 传输层失败**跟账号无关**：`read: connection reset by peer` 是连接/网络事件，
			// 同一个 realm 的所有号打的是同一个上游 host（cn 全走 copilot.tencent.com），
			// 换号只是换 token。此前把失败号留在 tried 里，单账号池（CN 单号部署很常见）
			// 第二圈直接选不到号 → 502 upstream_unreachable，把「一次瞬时重置」放大成
			// 「网关连不上上游」。放开重选后单账号池也能重试，次数仍受 MaxRotate 约束。
			delete(triedFor(curModel), acct.UID)
			if streak >= egressGiveUpStreak {
				// 链路连续失败：换号只是把同样的等待与失败重复一遍（换不到别的链路），
				// 快速失败让客户端按自己的节奏重试。
				break
			}
			if !sleepCtx(r.Context(), egressBackoff(streak, egressBackoffBase)) {
				break // ctx 取消：终止轮转（传输层错误换路退避）
			}
			continue
		}
		if status >= 400 {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			st.status = status
			var kind upstream.ErrKind
			if uerr != nil {
				kind = uerr.Kind
			} else {
				kind = upstream.Classify(status, string(respBody))
				uerr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody)}
			}
			// 11‑-128「请求被拦截，请重新发送」：上面的重发预算已用完仍是拦截。
			// 它是请求/渠道级反滥用暂停，不是账号故障——不冷却、不换号、不喂连败，
			// 直接把上游原文回 400（客户端能看到「请重新发送」并自行决定是否重试该轮）。
			if status == http.StatusBadRequest && upstream.IsAdvisoryBlock(string(respBody)) {
				failKeepBinding(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = "upstream blocked the request (channel verification, 11‑-128)"
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, "channel_verification_blocked", msg,
					h.hintOf(upstream.ErrAccountFault, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// ⭐ 模型降级（pool.model_fallback）：**仅 6004 模型级限流**触发。
			//
			// 语义：等价模型（如 deepseek-v4.1-flash → deepseek-v4-flash）是同一底层
			// 能力，只是计价不同；贵/便宜的那个被限流时改用另一个继续服务，而不是让
			// 客户端等冷却结束。**同账号**换模型（不换号）——换模型比换号代价小。
			//
			// ⚠️ 为什么只认 6004：11102（该后端无此模型）换模型也救不了（等价模型可能
			// 同样没有）；11101/普通 429/5xx 是账号级或瞬时问题，换模型无意义。
			//
			// ⚠️ 冷却必须记在 **bareModel**（原模型）名下——见函数内 applyErrorPolicy
			// 调用处。若误记成等价模型，会把本来好好的等价模型也冷却掉，降级白做。
			if kind == upstream.ErrSoftRate && upstream.IsModelRateLimit(string(respBody)) {
				from := curModel
				// 先按本轮模型罚账号/记冷却。两种策略都要做：A 在 M 上 6004，至少 M 对 A
				// 进入冷却；后续无论换号还是换模型都不能再选回 A@M。
				h.applyErrorPolicy(acct.UID, kind, string(respBody), curModel, uerr)
				// 记一条真实限流事件：面板要能区分「上游收紧」与「我们自己挡的」。
				if mtr := h.cfg.ModelLimits; mtr != nil {
					snap := mtr.UsageSnapshot(realm, acct.UID, curModel)
					resetAt := time.Time{}
					if at, ok := upstream.ParseRateReset(string(respBody)); ok {
						resetAt = at
					}
					mtr.RecordLimitEvent(ratelimit.LimitEvent{
						At: time.Now(), Realm: realm, UID: acct.UID, Model: curModel,
						Source: ratelimit.LimitSourceUpstream6004, Scope: ratelimit.LimitEventScopeAccount,
						Tokens: snap.Tokens, Credits: snap.Credits,
						CreditSamples: snap.CreditSamples, Requests: snap.Requests,
						UpstreamCode: 6004, ResetAt: resetAt, Reason: string(respBody),
					})
				}
				lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}

				if limitOrder == ratelimit.OrderModelFirst {
					// 先换模型：同账号沿链换 T1/T2。v4.1→v4 这一对要先等全池 6004 冷却
					// （poolQuotaPair），否则别的号还有免费窗口时不能把请求提前改到付费模型。
					if to := fallbackTo(); to != "" {
						if !poolQuotaPair(to) {
							if applyFallback(to) {
								delete(triedFor(curModel), acct.UID)
								releaseHeld()
								log.Printf("model fallback: %s -> %s (6004, model-first, uid=%s)", logModel(from), logModel(to), acct.UID)
								i-- // 同一账号换模型不消耗 MaxRotate
								continue
							}
						} else {
							fail(acct.UID)
							if tryPoolQuotaFallback(to) {
								i--
								continue
							}
						}
					}
					// 链走完 / 无链 / 特殊对未全冷却：回到原请求模型 M，换下一个账号继续试。
					fail(acct.UID)
					if setOutboundModel(bareModel) {
						log.Printf("model fallback: %s -> %s (chain exhausted, retry original model on next account, uid=%s)", logModel(from), logModel(bareModel), acct.UID)
					}
					i-- // 回原模型换号不消耗 MaxRotate
					continue
				}

				// 先换号（默认）：保持模型，把 A 记入 tried 后直接下一轮。
				fail(acct.UID)
				// v4.1→v4 特殊对：只有全池都进入 6004 冷却时才允许换模型；否则继续换号，
				// 把其它号还没用完的免费窗口吃干净。
				if to := fallbackTo(); to != "" && tryPoolQuotaFallback(to) {
					i--
					continue
				}
				accountTries++
				if accountTries >= accountBudget {
					// 预算用完也必须再进一轮：让 acct==nil 的 fallback/429 出口有机会执行。
					// 否则最后一个号 6004 会直接退出 for 循环，备用模型永远走不到。
					accountBudgetSpent = true
					log.Printf("model rate limit: %s (6004, account-first, uid=%s, account_try=%d/%d, budget spent)",
						logModel(from), acct.UID, accountTries, accountBudget)
				}
				i-- // 换号不消耗 MaxRotate：大池子要能用完所有账号
				continue
			}
			// 11128 第一层抢救：出站脱敏被关掉时先把它打开重试一次。
			//
			// 为什么会走到这里：`features.sanitize_blacklist_fingerprints=false` 是
			// 文档化的开关（要「字节完全还原」的部署会关），但 DSH 系客户端的 system
			// 提示里必然包含上游按连续原文拉黑的指纹（身份句 / @ 路径说明段），关掉
			// 脱敏等于让每个请求都带着指纹出门 —— 线上表现就是**所有**请求 11128，
			// 而用户只看到「一整个白天都不能用」。这一层只在本次请求内强制脱敏，
			// 不写回配置、不动全局开关：下一次请求仍然按用户配置来。
			if kind == upstream.ErrContentBlocked && !sanitizeRescueApplied &&
				!h.cfg.Upstream.SanitizeFingerprints.Load() {
				if nb := upstream.PrepareBodyOpt(body, true); !bytes.Equal(nb, body) {
					body = nb
					sanitizeRescueApplied = true
					delete(triedFor(curModel), acct.UID)
					failKeepBinding(acct.UID)
					log.Printf("content-blocked: 出站指纹脱敏未开启，本次请求强制脱敏后重试一次（建议把 features.sanitize_blacklist_fingerprints 打开）")
					i--
					continue
				}
			}
			// 内容拦截误报（passthrough/append）：推进一层抢救并同请求重试。
			// 抢救阶梯与次序见 rescue.go 的 applyRescueStep（1 拆句仍在 system / 2 搬家
			// 进首条 user / 3 中性提示词整体替换），**成功的那几步会被记住**，下次同一
			// system+tools 直接按原顺序回放，不再每轮重新撞一次 11‑-128。
			// 三轮都拦（用户内容本身触发审核）→ 回内容防火墙错误（见下分支）。
			// 内容问题非账号问题：applyErrorPolicy 不罚账号（见 ErrContentBlocked 分支）。
			//
			// 抢救有**自己的 3 次预算**，不占 MaxRotate（否则 MaxRotate=1 的部署第三层
			// 永远发不出去，末端落 503 而不是 400 content_blocked）。
			if kind == upstream.ErrContentBlocked && rescueBlocked() {
				delete(triedFor(curModel), acct.UID) // 单账号池也能拿到重试机会
				// 内容拦截是请求级错误（同一 body 换任何号都会撞），只释放租约、不解绑：
				// 抢救重试仍留在原号上，前缀缓存不白丢（粘性绑定保留，见 failKeepBinding）。
				failKeepBinding(acct.UID)
				i--
				continue
			}
			// 11128 二次确认（"unapproved channel"）：降级期或降级重试之后**仍**被拦，
			// 说明触发点不在 system 提示词，而在客户端自带的 tools 描述 ——
			// DSH 系客户端的 `dshmarketplace_*` 工具说明里直接写着品牌词与渠道词，
			// 上游按连续原文匹配即整单 400。此前这条路径只会再走一次「降级」，
			// 而降级已生效 → 直接回 400，用户看到的是「一整个白天都失败、try=1」。
			//
			// 最后一次抢救：摘掉工具描述（schema/name 不动，模型仍能调用）再试一次；
			// 同时解除降级锁存 —— 中性提示词既然没救回来，就不该让它占到半夜。
			if kind == upstream.ErrContentBlocked && !toolStripApplied {
				if nb, ok := upstream.StripToolDescriptions(body); ok {
					body = nb
					toolStripApplied = true
					h.rescue.forget(rescueKeyOf())
					rescueInvalidated = true
					delete(triedFor(curModel), acct.UID)
					failKeepBinding(acct.UID)
					log.Printf("content-blocked: 降级未生效，摘除 tools 描述后重试一次")
					i--
					continue
				}
			}
			if kind == upstream.ErrContentBlocked {
				// 所有抢救阶梯都试过了仍然被拦 → 落一份**出站体快照**再去回错误。
				// 没有这一步，用户只能拿到一句 "Illegal API invocation from an unapproved
				// channel"，而真正命中的那一段原文此刻只存在于发出去的字节里。
				// 路径写进日志，排障时直接按时间戳找。
				// 优先落**出站**字节（prepareBody 之后、与发出去的一致）；回调没触发
				// （例如准备阶段就失败）才退回入站 body —— 宁可留一份「不是最终形态」
				// 的证据，也不要因为拿不到而出空文件。
				dumpBody := body
				dumpKind := "inbound"
				if len(lastOutbound) > 0 {
					dumpBody, dumpKind = lastOutbound, "outbound"
				}
				if dumpPath := h.dumpBlockedBody(bareModel, dumpKind, string(dumpBody), h.cfg.Upstream.SanitizeFingerprints.Load()); dumpPath != "" {
					log.Printf("content-blocked: 已把 %s 请求体存到 %s（最多保留 3 份，含 prompt 原文，注意隐私）", dumpKind, dumpPath)
				}
				// 内容命中网关内容防火墙：立即回客户端，**不轮转**——换任何账号都会撞同一
				// 审核，轮转纯属浪费时间。不罚账号（ErrContentBlocked 分支无冷却/熔断/NoteError）。
				// error-passthrough：message 装上游 body 原文（code/msg/requestId 原样），
				// 不再改写成网关固定文案——客户端必须看到真实错误才能排查。
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := briefBodyOr(string(respBody), "content blocked by upstream content firewall")
				writeOpenAIErrorHint(w, http.StatusBadRequest, "content_blocked", msg,
					h.hintOf(upstream.ErrContentBlocked, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11115「prompt is too long」：立即透传上游原文回客户端，**不罚号不轮转**
			// ——上下文超限是请求的问题（同一 body 换任何号都超限，白扔健康号配额；
			// 与 WAF IP fail-fast 同哲学：确定与账号无关的错误直接终止轮转）。
			// applyErrorPolicy ErrPromptTooLong 分支零动作，fail 只释放租约。
			// message 装上游 body 原文（含真实 token 数与上限值——上游原文是最有价值
			// 的错误信息，客户端必须看到，禁止固定词覆盖）。
			if kind == upstream.ErrPromptTooLong {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				writeOpenAIErrorHint(w, http.StatusBadRequest, "prompt_too_long", promptTooLongMessage(string(respBody)),
					h.hintOf(upstream.ErrPromptTooLong, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11133「模型供应商拒绝参数」（review #4）：缺/空 messages、模型不支持图片等
			// 都是**请求内容**的确定性 400，同 body 换任何账号结果一样。此前落
			// ErrClient → 全池轮转（每个健康号记一笔连败）+ 末端 503「没号」，
			// 客户端还会对必然失败的请求无限重试。与 11101/11115/图片无效同哲学。
			if kind == upstream.ErrModelParamInvalid {
				// 11133 偶发：同号重试一次（见 paramInvalidRetried 注释）。
				if upstream.IsModelParamInvalid(string(respBody)) && !paramInvalidRetried {
					paramInvalidRetried = true
					log.Printf("retry: model=%s acct=%s upstream 11133 model_param_invalid（疑似偶发），%s 后同号重试一次",
						bareModel, acct.UID, paramInvalidRetryWait)
					if !sleepCtx(r.Context(), paramInvalidRetryWait) {
						break // 客户端已断连：不必再试
					}
					failKeepBinding(acct.UID)
					paramInvalidRetryUID = acct.UID // 下一轮钉死同号（保住前缀缓存）
					i--                             // 重试不消耗 MaxRotate 槽位
					continue
				}
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := briefBodyOr(string(respBody), "request parameters were rejected by the model provider")
				writeOpenAIErrorHint(w, http.StatusBadRequest, "model_param_invalid", msg,
					h.hintOf(upstream.ErrModelParamInvalid, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11151 空 text 段（上游 f987bac）：出站前 empty_text_part.go 已补位（含
			// 「字符串 content 被上游当 parts 数组嗅探」那种），走到这里说明补位没覆盖
			// 该端点。它是同一请求的错：换任何账号都会被同一处拒绝，轮转只会白打整池。
			if kind == upstream.ErrEmptyContent {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := briefBodyOr(string(respBody), "a message in the request history has empty content")
				writeOpenAIErrorHint(w, http.StatusBadRequest, "empty_content", msg,
					h.hintOf(upstream.ErrEmptyContent, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 图片格式/数据无效：立即透传上游原文回客户端，不罚号不轮转。
			// 同一 body 换账号仍是同样的解析结果，轮转只会放大无效请求。
			if kind == upstream.ErrImageInvalid {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := briefBodyOr(string(respBody), "image request was rejected by upstream")
				writeOpenAIErrorHint(w, http.StatusBadRequest, "image_invalid", msg,
					h.hintOf(upstream.ErrImageInvalid, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 请求体解析失败（11101）：与 11115 / 图片无效同一哲学——同一 body 换任何
			// 账号都是同样的解析结果，轮转只会放大无效请求（每号一次上游调用 +
			// rotateBackoff 占用在途名额）。更要紧的是：继续轮转后末端会落到
			// 「其余保持 503」，把确定失败的请求伪装成"账号不可用、稍后再试"，
			// 客户端于是对必然失败的请求无限重试。立即透传上游原文回 400。
			if kind == upstream.ErrBadParams {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := briefBodyOr(string(respBody), "chat request body was rejected by upstream")
				writeOpenAIErrorHint(w, http.StatusBadRequest, "bad_params", msg,
					h.hintOf(upstream.ErrBadParams, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 11148「tool calls and tool results do not match」：请求内容级配对断裂
			// （会话历史里的 tool_calls / tool 结果对不上）。上游明示「直接重试无效，
			// 请新建任务」——同一 body 换任何账号都是同样的 400，轮转只会让每个健康号
			// 白记一笔连败，末端还把确定失败伪装成 503「账号不可用」。
			// fail-fast 400 透传原文 + hint 指向「开新会话」，不罚号不轮转。
			if kind == upstream.ErrToolMismatch {
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				failKeepBinding(acct.UID)
				msg := briefBodyOr(string(respBody), "upstream rejected the request: tool calls and tool results do not match")
				writeOpenAIErrorHint(w, http.StatusBadRequest, "tool_call_mismatch", msg,
					h.hintOf(upstream.ErrToolMismatch, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// 请求级参数拒绝（11101 请求体解析失败 / 11133 模型供应商拒绝参数 / 11151 空 text 段 /
			// 11102 模型 id 不存在）：与 11115 / 图片无效同一哲学——同一 body 换任何账号都是同样的
			// 拒绝，轮转只会放大无效请求（每号一次上游调用 + rotateBackoff 占用在途名额）。更要紧的
			// 是：继续轮转后末端会落到「其余保持 503」，把确定失败的请求伪装成
			// "账号不可用、稍后再试"，客户端于是对必然失败的请求无限重试。立即透传
			// 上游原文回 400。（11101 吸收上游 fd5c5a6；11133 见 payload.go 实测
			// 「全号轮转同样被拒」；11151 的空段本该在出站前就补掉，走到这里是兜底；
			// 11102 见 issue #280：模型 id 不存在时三个号 4.1s 一字不差）
			if kind == upstream.ErrBadParams || kind == upstream.ErrModelParamInvalid || kind == upstream.ErrEmptyContent || kind == upstream.ErrModelMissing {
				code, fallback := "bad_params", "chat request body was rejected by upstream"
				switch kind {
				case upstream.ErrModelParamInvalid:
					code, fallback = "model_param_invalid", "request parameters were rejected by the upstream model provider"
				case upstream.ErrEmptyContent:
					code, fallback = "empty_content", "a message in the request history has empty content"
				case upstream.ErrModelMissing:
					code, fallback = "model_unavailable", "upstream does not have this model id"
				}
				h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
				fail(acct.UID)
				msg := string(respBody)
				if strings.TrimSpace(msg) == "" {
					msg = fallback
				}
				writeOpenAIErrorHint(w, http.StatusBadRequest, code, msg,
					h.hintOf(kind, string(respBody), bareModel, reqHasImage, uerr))
				st.status = http.StatusBadRequest
				st.outcome = reqlog.OutcomeHTTPError
				return
			}
			// lastErr 携带完整 body（uerr.Msg 在 upstream 侧截断 200 字符，透传语义
			// 要求原文全量）+ Kind/RetryAfter（末端映射与冷却时长共用）。
			lastErr = &upstream.Error{Kind: kind, Status: status, Msg: string(respBody), RetryAfter: uerr.RetryAfter}
			restricted := h.applyErrorPolicy(acct.UID, kind, string(respBody), bareModel, uerr)
			if kind == upstream.ErrUpstreamBusy {
				// 上游容量信号（6020/6021 排队满、11134 供应商过载）：账号无过错，换号撞的是
				// 同一堵墙，而 fail() 里的 Session.Unbind 会解绑会话粘性 —— 客户端按
				// Retry-After 重试时被重新分配到随机号，账号级前缀缓存从零重建
				// （同号命中 97–99% vs 换号 0–12%）。这里只释放在途租约，粘性保留；
				// 真换号成功时成功分支的 Bind 会覆盖旧绑定，粘性照样跟随（上游 4830686）。
				releaseHeld()
			} else if status >= 400 && status < 500 && status != http.StatusTooManyRequests {
				// 请求级 4xx（内容拦截 / 参数错 / 会话失效…）：同一个 body 换任何号都会撞，
				// 账号仍然健康、前缀缓存还热着。解绑会把客户端重试丢到冷号上全量重算
				// （十万~几十万 token），所以这里只释放租约。
				failKeepBinding(acct.UID)
			} else {
				fail(acct.UID)
			}
			// 11140 风控连坐（restrict.go）：上游判的是设备/出口而不是单个账号，换号等于
			// 把下一个号也送进去 → 就地停手，并把这次限制喂给全池暂停判定。
			if restricted {
				h.restrict.note(acct.Realm(), acct.UID, h.cfg.RestrictionHold, h.realmHealthy(acct.Realm()))
				break
			}
			// WAF IP 级 fail-fast（优先于 rotateBackoff 退避——IP 级拦截时退避无意义）：
			// 该次 WAF 403 喂入 IP 级状态机，若激活（短窗多号命中，IP 被拦而非账号）
			// 则立即终止轮转——继续换号只会把请求放大 MaxRotate 倍打同一出口 IP，
			// 加重风控。账号级软冷却已在上方 applyErrorPolicy 照常记账。
			if kind == upstream.ErrWafBlock && h.wafIP.noteWaf(acct.UID) {
				break
			}
			// 换号无用：11‑-128 通道校验（账号健康，换号不改变通道指纹）。
			if kind == upstream.ErrChannelRefused {
				break
			}
			// 6020 **带 `data.retry_after`** 时不再换号（上游 2026-11-01 #125）：上游给的是
			// 通道级口径 —— 队列按 `client_user_type` 全局共享，实测 position 2502→2648
			// 只见随时间上涨、retry_after=40。在那 40 秒里换号必然撞同一堵墙，只是把
			// **同一份排队请求**多发 MaxRotate 次（embeddings 链路早已 fail-fast 同口径）。
			// 6021（队列满、**无** retry_after）保留下面的轮转：那是间歇空窗，换号有机会碰上。
			if uerr.RetryAfter > 0 {
				// 排队本身是时间问题，不是账号问题：上游明说「N 秒后再来」。此前直接把
				// 排队甩给客户端，等于让用户立刻看到失败——ZCode 这类客户端只按 HTTP
				// 状态码/业务码判 retryable，不认识网关自造的 upstream_busy，整轮对话
				// 当场死掉。这里按上游口径先等一轮再试一次：等待期间 head keepalive
				// 照旧补 SSE 注释帧，客户端不会当成僵死连接；只等一次、不换号、不罚号。
				// 等到还是排队就走末端 429 + Retry-After，交给客户端自己的退避策略。
				if h.cfg.BusyRetry && !queueWaited && h.cfg.BusyWaitMax > 0 {
					d := uerr.RetryAfter
					if d > h.cfg.BusyWaitMax {
						d = h.cfg.BusyWaitMax
					}
					log.Printf("queue-wait: model=%s realm=%q upstream 6020 queued (retry_after=%s), waiting %s then retry once",
						logName, realm, uerr.RetryAfter.Round(time.Millisecond), d.Round(time.Millisecond))
					if !sleepCtx(r.Context(), d) {
						break // 客户端已断连：不必再等
					}
					queueWaited = true
					delete(triedFor(curModel), acct.UID) // 排队不是账号过错：等完允许再试同一个号
					i--                                  // 等待不算一次换号：槽位留给真正的尝试
					continue
				}
				break
			}
			// 6020/6021 排队**继续轮转**（上游 2026-10-28 f07eba5 翻案）：队列可用性是
			// 间歇的 —— 生产实案同一分钟内既有 6021 也有成功（两号连续 6021 后 33s 内
			// 同模型恢复）。一次性 fail-fast 把几秒抖动直接交给客户端。队列全局共享，
			// 换号通常只是多撞一次，价值在于「间歇空窗不再逐请求致命」，代价是
			// 最多 MaxRotate 次上游调用（有界）。
			if !rotateBackoff(i, r.Context()) {
				break // ctx 取消：终止轮转（分类错误换号退避）
			}
			continue
		}
		// 成功判定与粘性绑定一律**延后到这一跳真正成功之后**（见下方流式/非流式分支）：
		// 上游「200 已开流 + 一帧 error」是真实形态（6004 限流、内容拦截、审核），
		// 此前在读第一帧之前就 NoteSuccess + 清 11102 负缓存 + 绑粘性 → 被限流的号
		// 记成健康、粘性把会话钉死在它身上，后续每一轮都打同一个限流号。
		if peek.Stream && !h.cfg.PseudoStream {
			// 流式：透传结束后立即关闭上游 body，避免 defer 在轮转场景下堆积 fd。
			st.status = http.StatusOK
			// 截断自动续写（见 continue.go）：上游 finish_reason=length 且为纯文本/推理
			// 段时，同账号同模型补发「已输出内容+续写指令」，多段拼成一条客户端可见流。
			// 显式限额 / 工具参数截断 / 续写请求失败 → 自动降级为今天的截断终态。
			// 本轮生效档位对应的输出预算下限：续写/救援段从原始 body 重建，靠它把
			// max_tokens 补回可用值（见 upstream.MinOutputBudget 的说明）。
			cont := newContinueReaderWithFloor(r.Context(), h.cfg.Upstream, acct, body, clientIP, chatMeta, rc,
				h.cfg.Upstream.BudgetFloorFor(body, acct.Realm()))
			// 「说一句就收尾」的安全续写默认关闭（features.tool_only_rescue）：
			// 判据只能依赖「末条是工具结果 + 正文短」，而 agent 循环里正常收尾
			// 也完全长这样，实测会把正常结尾当截断、白打一次上游。
			cont.toolOnlyRescue = h.loadLive().ToolOnlyRescue
			cont.narrationOff = h.loadLive().NarrationOff
			defer cont.Close()
			stats := newChatStatsReaderSince(cont, st.start)
			// gateway_hint（SSE）：成功状态 200 已开流，中途 error 帧透传时附加
			// hint 字段（hintFn 惰性求值——正常流零开销，只有真撞到 error 帧才
			// 组装请求上下文做判定）。
			// errFrame：上游 error 帧原文（观察者旁路采集），用于流尾的账号处置。
			var errFrame string
			// 标记修复：上游在没有 tools 的请求里会把工具调用吐成原生标记文本，
			// 这里在透传前还原成 delta.tool_calls（见 upstream/dsml.go）。
			// 第二个参数为 true = 名单为空时启用弱判定——tools 声明在链路上丢失是
			// 实测最常见的泄漏成因，只做严格判定等于对主场景不设防。
			repair := upstream.NewMarkupRepair(declaredTools, true)
			// 扣帧只在「可能重发」时启用：还有轮转名额、本次还没重试过、客户端确实
			// 声明了 tools、且 tool_choice 改得动。其余情形逐帧透传（零行为变化）。
			holdFrames := canForceTools && !silentRetried && len(declaredTools) > 0
			opts := []upstream.StreamOption{
				upstream.WithErrorFrameObserver(func(payload string) { errFrame = payload }),
				upstream.WithMarkupRepair(repair),
				// 别名回显（review #25）：流式帧里的 model 也改回客户端原发名，
				// 与非流式路径（resp["model"]）保持一致。
				upstream.WithModelEcho(bareModel, aliasEcho),
				upstream.WithToolArgRepair(h.cfg.RepairDeferredToolArgs),
				upstream.WithHeadKeepalive(h.cfg.HeadKeepalive),
			}
			if holdFrames {
				opts = append(opts, upstream.WithHoldUntilContent())
			}
			sErr := upstream.StreamHint(w, stats, upstream.FrameHintFunc(func() upstream.HintContext {
				return h.hintContext(bareModel, reqHasImage)
			}), opts...)
			// W2-08：首事件若始终没成形（零帧/半截元数据），丢掉缓冲并解除否决，
			// 下面的空流/断流分支才能回真实 HTTP 错误而不是写进 pending 里消失。
			if cw, ok := w.(*sseCommitWriter); ok {
				cw.Settle()
			}
			// 末帧 usage 是否存在（工具调用流被剪断的判定要用，见下面的 case）。
			_, usageSeen := stats.Tokens()
			switch {
			case upstream.IsSilentEmptyTurn(sErr):
				// 模型既没说话也没调工具就收尾，而客户端一个字节都没收到（扣帧生效）。
				// 改成 tool_choice=required 重发一次 —— 这是静默回合的标准恢复手段，
				// 且对客户端完全不可见（没有任何帧被写出去）。
				//
				// 不 NoteFailures：上游这一跳是**合法响应**（200 + 完整流），卡住的是
				// 模型的选择，不该把账号记成连败（那会把健康号降权出池）。
				recordAttempt(acct.UID, stats.Usage(), 0, false, attemptStarted, stats.TTFB())
				releaseHeld()
				cont.Close()
				forced := false
				if rb, ok := forceToolChoiceRequired(body); ok {
					body = rb
					forced = true
				}
				silentRetried = true
				silentBudget = 1
				// 这个号本身没问题（上游回了合法流），只是模型没选工具 —— 从 tried 里
				// 摘掉，单账号池也能拿到重试机会（同降级重试分支的处理）。
				delete(triedFor(curModel), acct.UID)
				st.status = 0
				st.outcome = ""
				st.ttfb = 0
				log.Printf("WARN: [server] stream acct=%s model=%s: silent stop with %d declared tool(s), zero content → retry once (tool_choice=required: %v)",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, len(declaredTools), forced)
				continue
			case upstream.IsEmptyStreamError(sErr):
				// 上游 200 但空流（0 有效帧）：StreamHint 已写 error 帧 + [DONE]
				// 兜底（HTTP 头已发出只能 200），但这是上游缺陷不是成功——日志/
				// 状态收敛到 502 观测，与非流式 Aggregate 空流→502 upstream_parse
				// 同语义（此前 `_ =` 吞错把失败流记成 200，运维看到假成功）。
				// 只认 IsEmptyStreamError：客户端断连的写失败不误标（人已走，
				// 502 观测没有意义）。
				st.status = http.StatusBadGateway
				st.outcome = reqlog.OutcomeStreamError
				// W2-08：首帧否决窗口内一个字节都没提交，就不必再伪装成 200 流——
				// 直接回正经 502 JSON，客户端按状态码重试。
				if cw, ok := w.(*sseCommitWriter); ok && !cw.Committed() {
					cw.DisarmVeto()
					w.Header().Del("Cache-Control")
					w.Header().Del("Connection")
					w.Header().Del("X-Accel-Buffering")
					writeOpenAIError(w, http.StatusBadGateway, "upstream_parse",
						"upstream returned an empty stream (200 with zero frames)")
				}
				log.Printf("WARN: [server] stream acct=%s model=%s: empty upstream stream (200+0 frames)", logfmt.Label(acct.UID, acct.NicknameValue()), logName)
			case errFrame != "":
				// 上游以 error 帧报错（6004 限流 / 内容拦截 / 审核）：按帧内容分类并
				// 处置账号——**不记成功、不清 11102 负缓存、不绑粘性**。此前这些动作
				// 在流开始前就做了，于是一个正在限流的号被当成健康号，粘性还会把
				// 整个会话钉在它身上，后续每轮都失败。
				kind := upstream.FrameKind(errFrame)
				restricted := h.applyErrorPolicy(acct.UID, kind, errFrame, bareModel, nil)
				// 11140 风控限制与 HTTP 路径同口径（d3edea90）：就地停手，不把下一个号
				// 也送进去；并把这笔限制计入本域连坐判定。此前这条路径只 fail 不停止轮转，
				// 首帧 11140 照样能顺着轮转把池子挨个撞一遍。
				if restricted && h.noteRestriction(acct, kind, errFrame) {
					stopRotate = true
				}
				// 请求本身的错误（工具定义 11129/11152、请求体 11101、内容拦截、超长、
				// 图片、空段、工具配对……）以「200 + error 帧」出现时，与 HTTP ≥400 路径
				// 同口径：错在请求，换任何账号都是同一个拒绝，账号健康、前缀缓存还热着
				// ——只释放租约、不解绑会话（同 failKeepBinding 的既有理由），观测归 400。
				//
				// W2-08 首帧否决：sseCommitWriter 在「首个完整事件就是 error 帧」时会
				// 把它扣下（零字节提交）。此时可以直接回真实 HTTP 状态码——429/400/503
				// 不再被改写成「200 + SSE error」，Claude Code / Codex 按状态码做的退避
				// 重试因此重新生效。若已经写过正常帧（中途报错），保持既有语义：状态码
				// 已不可改，只能在 200 的流里写 error 帧。
				var cw *sseCommitWriter
				if k, ok := w.(*sseCommitWriter); ok {
					cw = k
				}
				vetoed := false
				if cw != nil {
					_, vetoed = cw.Vetoed()
				}
				vetoMsg := briefBodyOr(errFrame, "upstream returned an error before any content")
				vetoHint := h.hintOf(kind, errFrame, bareModel, reqHasImage, nil)
				if code, requestLevel := requestErrorCodes[kind]; requestLevel {
					failKeepBinding(acct.UID)
					st.status = http.StatusBadRequest
					st.outcome = reqlog.OutcomeStreamError
					if vetoed {
						cw.DisarmVeto()
						w.Header().Del("Cache-Control")
						w.Header().Del("Connection")
						w.Header().Del("X-Accel-Buffering")
						writeOpenAIErrorHint(w, http.StatusBadRequest, code, vetoMsg, vetoHint)
					}
					log.Printf("WARN: [server] stream acct=%s model=%s: request-level error frame kind=%s code=%s payload=%s (request's own error, account healthy, binding kept)",
						logfmt.Label(acct.UID, acct.NicknameValue()), logName, kind, code, logfmt.Truncate(errFrame, 200))
				} else {
					// 粘性必须解绑（报告 #3）：这一跳以 error 帧收尾，若策略是零动作
					// （ErrNone/ErrClient/内容拦截），账号侧既不罚也不记，粘性仍钉在刚
					// 失败的号上，下一轮继续撞。惩罚与否由 applyErrorPolicy 判。
					fail(acct.UID)
					st.status = http.StatusServiceUnavailable
					st.outcome = reqlog.OutcomeStreamError
					if vetoed {
						// 账号级/限流级错误：真实状态码让客户端知道「该等」还是「该换」。
						st.status = vetoStatusForKind(kind)
						cw.DisarmVeto()
						w.Header().Del("Cache-Control")
						w.Header().Del("Connection")
						w.Header().Del("X-Accel-Buffering")
						writeOpenAIErrorHint(w, st.status, "upstream_error", vetoMsg, vetoHint)
					}
					log.Printf("WARN: [server] stream acct=%s model=%s: upstream error frame kind=%s payload=%s",
						logfmt.Label(acct.UID, acct.NicknameValue()), logName, kind, logfmt.Truncate(errFrame, 200))
				}
			case sErr != nil:
				if upstream.IsClientWriteError(sErr) {
					// 客户端写失败（断连）：上游帧无恙，账号健康——账号侧照常记成功
					// （与 default 同语义），请求日志归为 Interrupted（人已走，未完成）。
					st.outcome = reqlog.OutcomeInterrupted
					h.cfg.Pool.NoteSuccess(acct.UID)
					h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
					if sessKey != "" && h.cfg.Session != nil {
						h.cfg.Session.Bind(sessKey, acct.UID)
					}
				} else if upstream.IsStreamBrokeBeforeFlush(sErr) {
					// 上游在吐第一帧之前就断了，而我们一个字节都没写给客户端 ——
					// 响应头还没发出（WriteHeader 由首次写触发），换号重试对客户端
					// **完全透明**。此前这里和「流到一半断」共用同一条收尾：伪 200 +
					// error 帧，客户端只能把整个回合判失败，而其实换个号就能成。
					//
					// 这不会放大上游压力：NoteFailures 已记这笔，断流的号会按连败
					// 降权；且重试受 MaxRotate 约束，与其它换号路径同额度。
					recordAttempt(acct.UID, stats.Usage(), 0, false, attemptStarted, stats.TTFB())
					h.cfg.Pool.NoteFailures(acct.UID)
					fail(acct.UID)
					cont.Close()
					if i+1 < h.cfg.MaxRotate {
						log.Printf("WARN: [server] stream acct=%s model=%s: upstream broke before first frame after %s (no bytes sent) → retry on another account (%d/%d)",
							logfmt.Label(acct.UID, acct.NicknameValue()), logName,
							time.Since(attemptStarted).Round(time.Millisecond), i+1, h.cfg.MaxRotate)
						// 本次尝试什么都没送达：观测复位，让请求流水行反映最终真正服务的那次
						// （否则 status/outcome 会停在这笔失败的 502 上，看着像整轮都失败）。
						st.status = 0
						st.outcome = ""
						st.ttfb = 0
						continue
					}
					// 轮转名额用尽：头还没发，回正经的 502 JSON。客户端拿到的是一条
					// 可重试的普通 HTTP 错误，而不是「200 但带 error 帧」这种只能判死的流。
					st.status = http.StatusBadGateway
					st.outcome = reqlog.OutcomeStreamError
					log.Printf("WARN: [server] stream acct=%s model=%s: upstream broke before first frame, retries exhausted (%d): %v",
						logfmt.Label(acct.UID, acct.NicknameValue()), logName, h.cfg.MaxRotate, sErr)
					// 清掉 StreamHint 设的 SSE 头（它们还没被发出，可以撤）
					w.Header().Del("Cache-Control")
					w.Header().Del("Connection")
					w.Header().Del("X-Accel-Buffering")
					writeOpenAIErrorHint(w, http.StatusBadGateway, "upstream_error",
						"upstream closed the connection before sending any data",
						"upstream 断在首帧之前，本请求未产生任何内容；换号重试已用尽，可直接重试本请求")
					return
				} else {
					// 读上游失败（中途 RST / unexpected EOF）：这是**上游故障**，不是
					// 「人走了」。此前不分来源一律记 Interrupted + NoteSuccess，等于把
					// 上游断流洗白成账号健康、还顺手清掉 11102 负缓存并绑粘性，监控里
					// 也看不到真实故障。流尾已补 error 帧 + [DONE]（见 StreamHint）。
					st.status = http.StatusBadGateway
					st.outcome = reqlog.OutcomeStreamError
					h.cfg.Pool.NoteFailures(acct.UID)
					log.Printf("WARN: [server] stream acct=%s model=%s: upstream read error after %s (frames=%d): %v",
						logfmt.Label(acct.UID, acct.NicknameValue()), logName,
						time.Since(attemptStarted).Round(time.Millisecond), stats.Frames(), sErr)
				}
			case abnormalFinishReason(stats.FinishReason()):
				// An explicit terminal abort is not a normal end or an SSE error frame.
				// hub 423c771ce：error / network_error 同样是「没跑完」，落到 default
				// 会被记成 success。Preserve the committed HTTP 200 and forwarded SSE;
				// only classify the log.
				st.finishReason = stats.FinishReason()
				if r.Context().Err() != nil {
					st.outcome = reqlog.OutcomeInterrupted
				} else {
					st.outcome = reqlog.OutcomeStreamError
				}
			case stats.SawToolCalls() && !usageSeen && usageRequested(body):
				// 末帧 usage 缺失 + 见过工具调用分片 = 上游把流剪在 usage 之前结束，客户端
				// 拿到的参数可能半截（客户端侧报「action arrived cut off partway through」
				// 就是它）。状态码仍是 200（客户端可见语义不动），但记账不能再记 success，
				// 否则这块发生率在面板里永远是 0。
				st.outcome = reqlog.OutcomeInterrupted
				log.Printf("WARN: [server] stream acct=%s model=%s: 工具调用流在末帧 usage 前结束（finish=%q，客户端拿到的参数可能半截）",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, stats.FinishReason())
			default:
				// 真成功：这一跳读完且上游没有报错，才记成功并让粘性跟上。
				st.outcome = reqlog.OutcomeSuccess
				// 上游把「该模型 24h 窗口已用百分比」放在末帧 usage.quota 里（#305）：
				// 达到配置阈值就让 pool 提前停车，不必先撞一次 6004。
				// 放这里而不是 recordAttempt 里：那段是闭包，stats 在它之后才声明。
				if _, pct, resetAt, ok := stats.Quota(); ok {
					h.cfg.Pool.NoteModelQuota(acct.UID, curModel, pct, resetAt)
				}
				// 内容抢救成功：把这次确认有效的步骤序列记下来（只在本次真的做过抢救、
				// 且模型没被降级换掉时才记）。下次同一 system+tools 直接按原顺序回放，
				// 不再每轮重新撞一次 11‑-128。
				if !stats.SawErrorFrame() {
					learnRescue()
				}
				h.cfg.Pool.NoteSuccess(acct.UID)
				// 11102 负缓存清命：该账号该模型实测成功，立即解除避让（不必等 TTL 到期）。
				// BlockModelClear 按 "11102" reason 前缀识别，只清 11102 条目、不碰 6004 独立冷却。
				h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
				// 粘性跟随最终成功号：本轮成功的账号成为该会话的粘性绑定（覆盖旧绑定）。
				// 若 sticky 号失败、轮换到别的号成功，这里把会话重绑到新号，多轮对话下一跳不再随机抽。
				if sessKey != "" && h.cfg.Session != nil {
					h.cfg.Session.Bind(sessKey, acct.UID)
				}
			}
			credit, hasCredit := stats.Credit()
			if hit, miss, ok := stats.CacheTokens(); ok {
				st.cacheHit, st.cacheMiss, st.hasCache = hit, miss, true
			}
			bill := stats.Usage()
			// 记账取续写层的各段纯求和（见 continueReader.billed）：续写、盲重试、各类救援每段
			// 都是一次计费的上游调用，客户端可见的合计 usage 只留末段 prompt；客户端中途断开时
			// 那条合计帧根本没发出来，已结束各段的用量也不能丢。
			if u := cont.billedUsage(); u != nil {
				bill, credit, _, hasCredit = billedDelta(u)
			}
			recordAttempt(acct.UID, bill, credit, hasCredit, attemptStarted, stats.TTFB())
			// WARN 信号放 recordAttempt 之后：st.promptTokens 此时才是本次的观测值。
			if st.hasCache {
				cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss)
			}
			if n := repair.Converted(); n > 0 {
				// 修复命中：上游本来会把工具调用吐成正文标记，这里已还原成 tool_calls。
				// 打一行便于运维确认「这次不再空转」以及统计发生率。
				log.Printf("INFO: [server] stream acct=%s model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, n, len(declaredTools))
			} else if m := repair.Seen(); m > 0 {
				// 识别到标记却没还原：说明判定没过（工具名不合规 / 块内夹带正文 /
				// 参数畸形）。单独记一行，排障时能一眼区分「没识别到」与「识别到但拒绝」。
				log.Printf("WARN: [server] stream acct=%s model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, m, len(declaredTools))
			} else if n := repair.Residue(); n > 0 {
				// 包裹头连 invoke 头一起丢了，正文里只剩闭标签：修复层已把这些行剪掉，
				// 客户端不会看到乱码（issue #346）。见到这条说明上游漏得更彻底。
				log.Printf("WARN: [server] stream acct=%s model=%s: 剪掉 %d 行无开标签的 DSML 闭标签残片",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, n)
			}
			// issue #44：声明了 tools 却拿到 finish_reason=stop 且全流零 tool_calls ——
			// 上游把这个形态当正常收尾，客户端据此认为回合完成、工具一次没跑，用户
			// 只能手动催一句。此前网关侧完全无痕（这是定位困难的主因），这里只记日志
			// 并非把流改成错误：模型「判断不需要工具、直接回答」是合法行为，强行改写成
			// 错误会让这类正常回合反复重试、每次都真实计费。
			// 客户端自己把工具关了（tool_choice=none）时上游根本没收到 tools，模型不调
			// 工具是**正确行为** —— 此前照样打这条 WARN，等于把正常回合报成故障。
			toolsOff := strings.EqualFold(strings.TrimSpace(clientToolChoice), "none")
			if len(declaredTools) > 0 && !toolsOff && !stats.SawToolCalls() && stats.FinishReason() == "stop" {
				// 按 content 字节数分两级（上游 2026-10-24 同一处改动）：
				//   content > 0 → 模型选择用文字回答，是**合法收尾**，记 INFO。
				//     记 WARN 会进面板「错误汇总」的兜底桶，把正常回合当成故障（持续误报）。
				//   content = 0 → 真正的空回合：上面已经用 tool_choice=required 重试过，
				//     仍为空说明救援没成，这个才是异常，留 WARN。
				// tool_choice 一并打出来，便于判断是不是客户端自己把工具关了。
				level := "WARN"
				note := "zero content even after tool_choice=required retry"
				if stats.ContentBytes() > 0 {
					level = "INFO"
					note = "本轮无工具调用，正常收尾"
				}
				log.Printf("%s: [server] stream acct=%s model=%s: finish_reason=stop with zero tool_calls despite %d declared tool(s) (content=%dB tool_choice=%q; %s)",
					// 昵称走加锁读取器（W1A3-02）：面板同步昵称会在 a.mu 内改写该字段，
					// 裸读昵称字段与写锁竞争（-race 必报），此前这里是包内唯一的无锁读点。
					level, logfmt.Label(acct.UID, acct.NicknameValue()), logName, len(declaredTools),
					stats.ContentBytes(), clientToolChoice, note)
			}
			// 工具面观测量（issue #44）：归档里能按模型/账号聚合出「零工具收尾」的
			// 真实发生率。日志那一行翻不出来，也不该靠人肉统计。
			// 流式只知道「有没有」调用过，记 1 即可（数量对发生率无意义）。
			st.toolsDeclared = len(declaredTools)
			if stats.SawToolCalls() {
				st.toolCalls = 1
			}
			if len(declaredTools) > 0 && !stats.SawToolCalls() && stats.FinishReason() == "stop" {
				// 带上用量：tok≈think 时正文几乎是空的（模型想完就收，客户端看到「说到一半」），
				// tok 远大于 think 才是真的答完了。没有这两个数，事后无法区分这两类收尾。
				ct, hasCT := stats.Tokens()
				th, hasTh := stats.Thinking()
				log.Printf("INFO: [server] stream acct=%s model=%s: finish_reason=stop with zero tool_calls despite %d declared tool(s) (tok=%d think=%d hasTok=%v hasThink=%v 本轮无工具调用，正常收尾)",
					logfmt.Label(acct.UID, acct.NicknameValue()), bareModel, len(declaredTools), ct, th, hasCT, hasTh)
			}
			// 正文截断留痕：finish_reason=length 表示上游在输出额度处切断了这一轮。
			// 此前 reqlog 不记 finish_reason、日志也没有任何 length 行，「回答写到一半
			// 就停了」在运维侧完全不可见（只能靠猜）。这里落一行可计数的 WARN（进
			// 错误汇总），带用量与「客户端是否自带限额」——一眼分清「客户端额度太小」
			// 与「思考吃光同一份额度」（后者是 cn:deepseek 系的真实高频成因）。
			if stats.FinishReason() == "length" && !stats.SawToolCalls() {
				ct, hasCT := stats.Tokens()
				th, hasTh := stats.Thinking()
				log.Printf("WARN: [server] stream acct=%s model=%s: finish_reason=length 正文截断（tok=%d think=%d hasTok=%v hasThink=%v 客户端限额=%v）——输出额度用尽，上游在此处切断",
					logfmt.Label(acct.UID, acct.NicknameValue()), bareModel, ct, th, hasCT, hasTh, bodyHasOutputLimit(body))
			}
			st.ttfb = stats.TTFB()
			// usage 缺失时保留 chatStat.toks 的 -1 哨兵（观测缺失 → 显示 "-"），
			// 不写入零值——否则「没观测到 usage」被伪造成「测得 0 token」，
			// 与非流式走 completionTokens 返回 -1 的口径不一致。
			if toks, hasUsage := stats.Tokens(); hasUsage {
				st.toks = toks
			}
			// 成本账本：末帧 usage 带 credit 与 token 总数时记录实测单价，
			// 供下次选号把免费/便宜的号排在前面。
			if hasCredit {
				st.credit = credit
				st.hasCredit = true
				if total, tok := stats.TotalTokens(); tok && total > 0 {
					h.cfg.Pool.NoteModelCost(acct.UID, curModel, credit, total)
				}
			}
			cont.Close()
			return
		}
		// 伪流式：先聚合、成功后再合成 SSE。断流/空完成发生在客户端零内容阶段，
		// 因此可以按账号轮转换号；聚合期间只写 SSE 注释帧保活。
		var pseudoResp map[string]any
		if peek.Stream {
			st.status = http.StatusOK
			cont := newContinueReaderWithFloor(r.Context(), h.cfg.Upstream, acct, body, clientIP, chatMeta, rc,
				h.cfg.Upstream.BudgetFloorFor(body, acct.Realm()))
			cont.narrationOff = h.loadLive().NarrationOff
			cont.pseudo = true
			stats := newChatStatsReaderSince(cont, st.start)
			stopKeepalive := upstream.PseudoKeepalive(w, h.cfg.HeadKeepalive)
			var aerr error
			pseudoResp, aerr = upstream.Aggregate(stats)
			stopKeepalive()
			// 显式 Close，不 defer：伪流式失败会 continue 下一轮，defer 会把每个失败段的
			// fd 堆到函数返回才释放。
			cont.Close()
			if aerr != nil {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeStreamError
				lastErr = aerr
				fail(acct.UID)
				if r.Context().Err() != nil {
					st.status = 499
					st.outcome = reqlog.OutcomeInterrupted
					break
				}
				log.Printf("WARN: [server] pseudo-stream acct=%s model=%s: 聚合失败（客户端零内容）换号: %s",
					logfmt.Label(acct.UID, acct.NicknameValue()), bareModel, logfmt.Truncate(aerr.Error(), 200))
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			if upstream.EmptyCompletion(pseudoResp) {
				recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
				st.status = http.StatusServiceUnavailable
				st.outcome = reqlog.OutcomeStreamError
				lastErr = errors.New("empty upstream completion")
				failKeepBinding(acct.UID)
				log.Printf("WARN: [server] pseudo-stream acct=%s model=%s: 空完成（零正文/零工具）换号",
					logfmt.Label(acct.UID, acct.NicknameValue()), bareModel)
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 聚合期间 stats 看到的 usage.quota 与流式路径同口径。
			if _, pct, resetAt, ok := stats.Quota(); ok {
				h.cfg.Pool.NoteModelQuota(acct.UID, curModel, pct, resetAt)
			}
			st.ttfb = stats.TTFB()
		}
		var resp map[string]any
		var err error
		if peek.Stream {
			resp = pseudoResp
		} else {
			resp, err = upstream.Aggregate(rc)
			rc.Close()
			if err != nil {
				// 被拒/解析失败的聚合体，不能当成「缓存的抢救形态有效」的证据。
				h.rescue.forget(rescueKeyOf())
				rescueInvalidated = true
			}
		}
		// 空截断救援（starved.go）：额度被思考吃光、正文零字节、finish_reason=length。
		// 非流式这一侧没有续写通道，救援在这里做 —— 同预算关思考重发一次、重新聚合。
		// 只在客户端**显式给了**输出限额时做（没给限额的空回复另有成因，不替它决定）。
		// billUsage 救援重发成功时两次调用 usage 的纯求和（记账口径，与流式 continueReader.billed
		// 同理）：被丢弃的首个聚合体也是一次计费的上游调用。nil = 只有一次调用，按 resp 记。
		var billUsage map[string]any
		if err == nil && !starvedTried && aggregateStarved(resp) && bodySetsOutputLimit(body) {
			if rb, ok := starvedRetryBodyWithFloor(body, h.cfg.Upstream.BudgetFloorFor(body, acct.Realm())); ok {
				starvedTried = true
				rc2, st2, _, e2 := h.cfg.Upstream.ChatStreamContext(r.Context(), acct, rb, clientIP, chatMeta)
				if e2 == nil && st2 < 400 && rc2 != nil {
					if resp2, e3 := upstream.Aggregate(rc2); e3 == nil {
						rc2.Close()
						// 客户端只收到救援这次的内容，看到的 usage 也只是这次的；记账两次相加。
						u1, _ := resp["usage"].(map[string]any)
						u2, _ := resp2["usage"].(map[string]any)
						if u1 != nil || u2 != nil {
							billUsage = sumUsage(sumUsage(nil, u1), u2)
						}
						resp = resp2
						log.Printf("INFO: [starved] non-stream acct=%s model=%s: 预算被思考吃光（正文 0B）→ 同额度关思考重发成功",
							logfmt.Label(acct.UID, acct.NicknameValue()), logName)
					} else {
						rc2.Close()
						log.Printf("WARN: [starved] non-stream acct=%s model=%s: 重发聚合失败: %v",
							logfmt.Label(acct.UID, acct.NicknameValue()), logName, e3)
					}
				} else {
					if rc2 != nil {
						rc2.Close()
					}
					log.Printf("WARN: [starved] non-stream acct=%s model=%s: 关思考重发失败（status=%d err=%v）→ 保留原截断响应",
						logfmt.Label(acct.UID, acct.NicknameValue()), logName, st2, e2)
				}
			}
		}
		if err != nil {
			recordAttempt(acct.UID, pool.TokenUsageDelta{}, 0, false, attemptStarted, 0)
			// 上游「200 + error 帧」（6004 限流 / 内容审核 / 11158 等级拒绝）：既不是
			// 成功也不是解析失败。按流式路径的同一口径分类、处置账号，然后照常轮转
			// 换号（请求级错误直接终止轮转）。此前 Aggregate 把它当普通事件吃掉，
			// 合成空 content 的假 200，还把正在限流的号记成健康号。
			var ef *upstream.ErrorFrame
			if errors.As(err, &ef) {
				kind := upstream.FrameKind(ef.Payload)
				uerr := &upstream.Error{Kind: kind, Status: http.StatusOK, Msg: ef.Payload}
				lastErr = uerr
				h.applyErrorPolicy(acct.UID, kind, ef.Payload, bareModel, uerr)
				fail(acct.UID)
				log.Printf("WARN: [server] non-stream acct=%s model=%s: upstream error frame kind=%s payload=%s",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, kind, logfmt.Truncate(ef.Payload, 200))
				// 请求级错误：换任何号都是同一个审核/同一个超限/同一份非法 body，
				// 轮转只会把无效请求放大 MaxRotate 倍，立即终止交给末端映射。
				stop := false
				switch kind {
				case upstream.ErrContentBlocked, upstream.ErrPromptTooLong,
					upstream.ErrBadParams, upstream.ErrImageInvalid:
					stop = true
				}
				if stop {
					break
				}
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 上游超时/停滞：与流式路径同口径（bug #1）。非流式内部也是强制
			// stream:true 打上游、再用 Aggregate 读完，所以上游卡住被空闲看门狗
			// cancel / 首字节超时时，这里拿到的是 context canceled / i/o timeout。
			// 此前一律回 502 upstream_parse —— 既不叫 upstream_timeout，也没走
			// 「超时不换号、不罚号」的止损，客户端只能看到一句莫名的解析失败。
			if isUpstreamTimeout(err, r.Context().Err() != nil) {
				st.status = http.StatusServiceUnavailable
				lastErr = fmt.Errorf("%w: %v", errUpstreamTimeout, err)
				log.Printf("WARN: [server] non-stream upstream timeout acct=%s model=%s: %v (rotation stopped, account not penalized)",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, err)
				break
			}
			// 上游中途断流：与流式路径同一个错误码（bug #1 附带项）。
			if upstream.IsUpstreamReadError(err) {
				// 账号处置与流式同源（报告 #1）：流式对同一形态走 NoteFailures + 解粘性。
				h.cfg.Pool.NoteFailures(acct.UID)
				fail(acct.UID)
				log.Printf("WARN: [server] chat acct=%s model=%s: upstream read error: %v",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, err)
				// **换号重试**（报告 #2）：这里还在轮转循环内，同一个请求换个号本可成功。
				// 此前写完 502 就 return，把 MaxRotate 整体作废 —— 流式受限于已写出的
				// 帧只能 502，非流式没有这个限制（超时分支的不轮转是另一套显式设计）。
				lastErr = err
				if !rotateBackoff(i, r.Context()) {
					break
				}
				continue
			}
			// 调用方先走了（前置 CDN 回源超时、AsyncOpenAI 类客户端 timeout、用户点停止）：
			// 上游当时还在正常输出，网关也没出错。此前一律记 502 upstream_parse，等于把
			// 「别人掐断」报成上游故障 —— 上游实测一天 11 次，全部恰好 total=15.0s、
			// tok=-、do=1~3s（上游头已回、正文还在流），来源全是 EdgeOne 回源节点；
			// EdgeOne 默认 15s 回源超时，同请求直连 39.4s / 非 EdgeOne 入口 16.8s 均 200。
			// 499 = nginx 的 client closed request，与真 5xx 一眼可分；连接已关，不写响应体。
			if cerr := r.Context().Err(); cerr != nil {
				log.Printf("WARN: [server] sync acct=%s model=%s: 调用方断开（%v），上游输出已丢弃（CDN 回源超时常见于 EdgeOne 默认 15s）",
					logfmt.Label(acct.UID, acct.NicknameValue()), logName, cerr)
				st.status = 499
				st.outcome = reqlog.OutcomeInterrupted
				return
			}
			// 其余解析失败：客户端还没看到任何输出，回 502 并告知原因。
			writeOpenAIError(w, http.StatusBadGateway, "upstream_parse", err.Error())
			st.status = http.StatusBadGateway
			st.outcome = reqlog.OutcomeHTTPError
			// 同上（报告 #2）：解析失败也是上游侧故障，账号口径与流式一致。
			h.cfg.Pool.NoteFailures(acct.UID)
			fail(acct.UID)
			return
		}
		// 非流式路径不会经过 continueReader。浏览器完成控制标记如果被当成
		// 普通正文返回，Codex 会把回合直接判完成；这里做同样的单次续写保护。
		if marker := browserCompleteAggregateText(resp); marker != "" {
			declared, toolTurn := bodyToolShape(body)
			if declared || toolTurn {
				if rb, ok := browserCompleteRetryBody(body, resp,
					h.cfg.Upstream.BudgetFloorFor(body, acct.Realm())); ok {
					if rc2, st2, _, e2 := h.cfg.Upstream.ChatStreamContext(r.Context(), acct, rb, clientIP, chatMeta); e2 == nil && st2 < 400 && rc2 != nil {
						if resp2, e3 := upstream.Aggregate(rc2); e3 == nil {
							rc2.Close()
							u1, _ := resp["usage"].(map[string]any)
							u2, _ := resp2["usage"].(map[string]any)
							if u1 != nil || u2 != nil {
								billUsage = sumUsage(sumUsage(nil, u1), u2)
							}
							resp = resp2
							log.Printf("INFO: [browser-complete] non-stream acct=%s model=%s: 检测到独立浏览器完成控制标记 → 续写一次真正任务",
								logfmt.Label(acct.UID, acct.NicknameValue()), bareModel)
						} else {
							rc2.Close()
							log.Printf("WARN: [browser-complete] non-stream acct=%s model=%s: 续写聚合失败: %v",
								logfmt.Label(acct.UID, acct.NicknameValue()), bareModel, e3)
						}
					} else if rc2 != nil {
						rc2.Close()
						log.Printf("WARN: [browser-complete] non-stream acct=%s model=%s: 续写请求失败（status=%d err=%v）→ 保留原始响应",
							logfmt.Label(acct.UID, acct.NicknameValue()), bareModel, st2, e2)
					}
				}
			}
		}
		// 标记修复（非流式）：把正文里的原生工具调用标记还原成 message.tool_calls。
		// 只在「没有结构化 tool_calls」且「finish_reason 为 stop」时生效（见 dsml.go）；
		// 名单为空时走弱判定（tools 声明在中转环节丢失是常态）。
		mrepair := upstream.RepairAggregatedResponse(resp, declaredTools, true)
		if n := mrepair.Converted(); n > 0 {
			log.Printf("INFO: [server] non-stream model=%s: repaired %d native tool call(s) from assistant text (tool names known=%d)",
				logName, n, len(declaredTools))
		} else if m := mrepair.Seen(); m > 0 {
			log.Printf("WARN: [server] non-stream model=%s: saw %d native tool call block(s) but repaired none (tool names known=%d)",
				logName, m, len(declaredTools))
		}
		// 工具面观测量（非流式，issue #44）：与流式同口径记声明数与实际调用数。
		st.toolsDeclared = len(declaredTools)
		st.toolCalls = toolCallCount(resp)
		credit, total, hasCredit := usageCreditTotal(resp)
		if usage, ok := resp["usage"].(map[string]any); ok {
			// 对称口径（上游 issue #170）：hit 不可得但 miss 可信时按 prompt-miss 反推
			if hit, miss, okC := cacheTokensFromUsage(usage); okC {
				st.cacheHit, st.cacheMiss, st.hasCache = hit, miss, true
			}
		}
		ud := usageDeltaFromResponse(resp)
		if billUsage != nil {
			// total 一并取合计（W1A3-04）：此前丢掉了 billedDelta 的 total，下面
			// NoteModelCost 仍用末次响应的 total → 台账记下 (Σcredit, total₂)，
			// per-1k 最多高估 2×；而 costTier 是选号硬过滤（账本是唯一事实来源），
			// 后续请求会被错误地压到或避开这个号。
			ud, credit, total, hasCredit = billedDelta(billUsage)
		}
		recordAttempt(acct.UID, ud, credit, hasCredit, attemptStarted, 0)
		if st.hasCache {
			cacheMissWarn.noteCacheTokens(bareModel, st.promptTokens, st.cacheHit, st.cacheMiss)
		}
		// 模型名回显（issue #30）：走了别名映射时，把响应里的 model 覆写回客户端
		// 原发名 —— 严格校验「响应 model == 请求 model」的客户端不会当场报错。
		if aliasEcho != "" {
			resp["model"] = aliasEcho
		}
		learnRescue()
		if peek.Stream {
			// 伪流式：上游已完整成功，把聚合体展开成 OpenAI 兼容 SSE 下发。
			if serr := upstream.SynthesizeStream(w, resp, upstream.WithModelEcho(bareModel, aliasEcho)); serr != nil {
				log.Printf("WARN: [server] pseudo-stream acct=%s model=%s: 合成 SSE 写出失败: %v",
					logfmt.Label(acct.UID, acct.NicknameValue()), bareModel, serr)
				st.status = 499
				st.outcome = reqlog.OutcomeInterrupted
				return
			}
			st.status = http.StatusOK
			st.outcome = reqlog.OutcomeSuccess
		} else if raw, merr := json.Marshal(resp); merr == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			// 写客户端失败要看错误（bug #13）：客户端在响应体写一半时断开（Agent 点
			// 停止很常见），此前忽略错误、无条件记 200 success，流水行与 reqlog 都记成功、
			// usage 也按成功计。流式路径早有 errClientWrite 判定，非流式漏了。
			// 客户端写失败**不再 return**（报告 #3）：上游这一跳已经把完整响应聚合出来了，
			// 账号是健康的 —— 跳过 NoteSuccess / BlockModelClear / 粘性 Bind / toks 会让
			// 同一事实在流式与非流式上给出相反结论（流式对「客户端断连但上游成功」
			// 明确记成功并绑粘性）。只改请求结局，账号口径照常走下面的入账。
			if _, werr := w.Write(raw); werr != nil {
				st.status = http.StatusOK // 头已发出，状态码改不了
				st.outcome = reqlog.OutcomeInterrupted
			} else {
				st.status = http.StatusOK
				st.outcome = reqlog.OutcomeSuccess
			}
		} else {
			log.Printf("ERR: [server] non-stream 响应序列化失败: %v", merr)
			writeOpenAIError(w, http.StatusInternalServerError, "encode_failed", merr.Error())
			st.status = http.StatusInternalServerError
			st.outcome = reqlog.OutcomeHTTPError
			return
		}
		// tok 列与 credit 同源（W1A3-14）：救援重发时 resp 已被 resp2 覆盖，只看
		// resp 会把首个聚合体的 completion_tokens 丢掉，流水行的 tok 与同一行的
		// credit（Σ）口径不一致。
		if billUsage != nil {
			st.toks = completionTokens(map[string]any{"usage": billUsage})
		} else {
			st.toks = completionTokens(resp)
		}
		// 非流式同理：聚合成功（无 error 帧、非空流）才算这一跳成功，事后才记成功/绑粘性。
		h.cfg.Pool.NoteSuccess(acct.UID)
		h.cfg.Pool.BlockModelClear(acct.UID, bareModel)
		if bindKey != "" && h.cfg.Session != nil {
			h.cfg.Session.Bind(bindKey, acct.UID)
		}
		// 成本账本（非流式）：从聚合响应的 usage 取 credit 与 token 总数。
		if hasCredit {
			st.credit = credit
			st.hasCredit = true
			h.cfg.Pool.NoteModelCost(acct.UID, curModel, credit, total)
		}
		return
	}
	// 末端错误透传（error-passthrough）：上游返回的错误原样透传，不再规范化成固定文案。
	// 上游返回（*upstream.Error）→ error.message 装**上游 body 原文**（code/msg/
	// requestId 原样保留）。HTTP 状态码按 OpenAI 兼容口径映射类别：ErrSoftRate → 429
	// （限流语义、客户端应等待重试），其余保持 503。本地调度类错误（无可用账号/
	// 传输层抖动/非上游返回的 lastErr）→ 保留自有文案 no_healthy_account（本地错误
	// 没有上游原文可透传，不编造）。
	status := http.StatusServiceUnavailable
	code := "no_healthy_account"
	msg := "all accounts are temporarily unavailable, please retry later"
	// quotaCode 非 0 时用「上游业务码」形态回 429（code 透出上游的 6004/6000，
	// message 装上游原文）：客户端本来就按业务码判能不能重试，包成 insufficient_quota
	// 字符串反而让各家各猜一套（见 modelBlockAllQuota 分支）。
	quotaCode := 0
	// 上游超时：轮转已在传输层分支止损（见 isUpstreamTimeout），这里给一条**能区分**
	// 的文案，别混进"没有可用账号"——两者的排查方向完全不同。
	if errors.Is(lastErr, errUpstreamTimeout) {
		code = "upstream_timeout"
		msg = "upstream timed out: rotation stopped (another account would hit the same slow upstream), please retry later"
	}
	// gateway_hint（末端透传）：上游错误按 Kind + 原文 + 请求形态判定；本地调度类
	// 错误（无上游原文）固定 no_healthy_account hint。
	hint := upstream.NoHealthyAccountHint()
	// 通用 503 自解释：把池子实况 + 每个号的当前状态写进 hint。此前只有一句
	// "check /status"，用户拿到 503 只能干瞪眼（用户实测：反复 503，不知是号在冷却、
	// 被连败降权、还是满载）。这一句让 503 自己讲清"哪个维度空了、还要等多久"。
	// 这里本来就是 no_healthy_account 场景（hint 上一行刚赋成 NoHealthyAccountHint），
	// 原先的 strings.HasPrefix(hint, ...) 恒真，是死条件（bug B16）。
	{
		total, healthy, cooling, disabled, paused, inFlightFull := h.cfg.Pool.CountsDetailedWithPaused()
		now := time.Now()
		degraded, modelCooled, realmHealthy := 0, 0, 0
		var parts []string
		// 循环变量必须另起名（bug D1）：外层 st 是本请求的 *chatStat，这里再用 st
		// 就是遮蔽 —— 目前循环体只读所以没出事，但只要有人在循环里写 st.status
		// 想改统计，改的是 pool.Status 的副本，静默无效、日志照旧显示 200。
		for _, as := range h.cfg.Pool.List() {
			deg := !as.DegradeUntil.IsZero() && now.Before(as.DegradeUntil)
			if deg {
				degraded++
			}
			cooled := false
			for _, m := range as.RateLimitedModels {
				if m.Model == bareModel {
					cooled = true
					break
				}
			}
			if cooled {
				modelCooled++
			}
			// 该号是否属于本次请求的域：跨域号即使健康也不会被选中（选号有 realm 谓词），
			// 必须显式标出来，否则"有个号显示 ok 却依然 503"读不懂（用户实测）。
			inRealm := realm == "" || as.Realm == realm
			// 「本域健康号」必须与选号口径一致（报告 #6）：只排除 disabled/paused/
			// degraded/model_cooled 时，正在账号级冷却的号、needAuth 占位号、在途占满
			// 的号都会被算成健康 → 提示里说「有 3 个健康号」却依然 503，自相矛盾。
			if inRealm && !as.Disabled && !as.Paused && !deg && !cooled &&
				!as.Cooling && !as.NeedAuth {
				realmHealthy++
			}
			// **不再逐号回显 uid8**（review：503 错误体回显账号池实况与 uid8）。
			// 这条 hint 是发给**下游客户端**的，而客户端 key 是要分发的 —— uid8 属于
			// 账号标识，不该随错误体外泄。用户真正需要的「哪个维度空了」由上面的
			// 聚合计数（total/healthy/cooling/degraded/paused/disabled/in_flight_full/
			// model_cooled/realm_healthy）已经讲清楚；具体是哪个号，走 admin 专用的
			// /status 看（见 withAdminAuth）。
			if len(parts) < 4 {
				switch {
				case deg:
					parts = append(parts, "degraded:"+time.Until(as.DegradeUntil).Truncate(time.Second).String())
				case cooled:
					parts = append(parts, "model_cooled")
				case as.Disabled:
					parts = append(parts, "disabled")
				case as.Paused:
					parts = append(parts, "paused")
				case as.InFlight > 0:
					parts = append(parts, "in_flight")
				}
			}
		}
		extra := ""
		if realm != "" && realmHealthy == 0 {
			extra = "; no candidate in realm " + realm + " (cross-realm accounts are not selectable for it)"
		}
		hint = fmt.Sprintf("%s [pool: total=%d healthy=%d cooling=%d degraded=%d paused=%d disabled=%d in_flight_full=%d model_cooled(%s)=%d realm=%s realm_healthy=%d%s | %s]",
			hint, total, healthy, cooling, degraded, paused, disabled, inFlightFull, bareModel, modelCooled, realm, realmHealthy, extra,
			strings.Join(parts, ", "))
	}

	// 域信息：单域部署里「池子没号」与「你要的这个域没号」是两件事——例如 global: 前缀
	// 的模型打到只有 CN 号的池子（或反过来），客户端只看 no_healthy_account 会以为是
	// 服务端过载而无限重试。把域可用性直接写进 hint（realm=="" 即裸名=CN，不赘述）。
	if realm != "" && h.cfg.Pool != nil && !h.cfg.Pool.ServableForRealm(realm) {
		hint = fmt.Sprintf("realm %s has no servable account (cn=%v, global=%v); %s",
			realm, h.cfg.Pool.ServableForRealm("cn"), h.cfg.Pool.ServableForRealm("global"), hint)
	}
	// 成因拆解（issue #276）：有号却选不到时，把五类计数直接塞进 gateway_hint —— 用户
	// 不必登服务器翻日志就知道该充钱（reserve）、调阈值（floor）、提并发（in_flight_full）
	// 还是等冷却（cooling）。同一件事此前只有一个 no_healthy_account。
	// 全池在途占满（issue #316）：号是好的，只是每个号都跑满了 max_in_flight。回 503
	// no_healthy_account 等于说「服务挂了」，下游按服务不可用重试反而把槽位压得更满
	// （报告人实测下游 660 次重试 vs 网关 38 次拒绝）。改 429 + Retry-After：标准
	// 「过载，稍后重试」语义，客户端会照着头退避而不是盲目 4 连击。
	// shortcut: Retry-After 固定 5s，不按实际在途时长估算；持续撞满说明并发上限偏小，
	// 该调 pool.max_in_flight，而不是等这一秒。
	if code == "no_healthy_account" && onlyInFlightFull(noPick) {
		status, code = http.StatusTooManyRequests, "pool_busy"
		msg = "all accounts are busy with in-flight requests; retry after a short wait"
		hint = fmt.Sprintf("pool_busy: %d account(s) at max in-flight (pool.max_in_flight); the accounts themselves are fine", noPick.InFlightFull)
		w.Header().Set("Retry-After", strconv.Itoa(poolBusyRetryAfterSec))
		quotaCode = 0
	}
	if (code == "no_healthy_account" || code == "pool_busy") && noPick.Total > 0 {
		if hint != "" {
			hint += "; "
		}
		hint += "no_pick{" + noPick.String() + "}"
	}
	// 模型规则兜底（上游 8519ea2）：池里有号、号也健康，但本域所有可选账号都被人工
	// 规则挡住了这个模型。规则不会自愈（与模型级冷却不同），落到 no_healthy_account
	// （503）会被客户端当成上游抖动反复重试；这里回 400 + 可辨识 code，让调用方知道
	// 「换模型才有用」。
	//
	// 放在 hint 拼装之后：上面那段 [pool: total=… realm_healthy=…] 讲的是「号都在，
	// 但都不行」，本分支把它换成规则口径——否则客户端拿到的 hint 会自相矛盾
	// （healthy=2 却 503），正是这条要治的误导。
	if code == "no_healthy_account" && h.cfg.Pool != nil {
		if blocked, eligible := h.cfg.Pool.RulesBlockedForRealm(curModel, realm); eligible > 0 && blocked == eligible {
			status, code = http.StatusBadRequest, "model_not_allowed"
			quotaCode = 0
			msg = "this model is not allowed for any account in this group (model rules); try another model"
			hint = fmt.Sprintf("model_rules: %d/%d account(s) blocked by model rules", blocked, eligible)
		}
	}
	// upstreamMsgPassed 记录 error.message 是否已被上游原文占据：模型级阻塞分支
	// 据此决定要不要覆盖 msg（上游原文优先，含 requestId）。
	upstreamMsgPassed := false
	var upBrief *upstream.ErrorBrief
	var ue *upstream.Error
	if errors.As(lastErr, &ue) {
		// 已定性为「等级不支持」时不要用通用 hint 覆盖（BUG-9）：hintOf 对
		// ErrModelBlocked 返回的是「后端没有这个模型」，与 11158 的语义相反。
		if code != "model_not_allowed_for_account_type" {
			// 保留前面拼好的池实况串（报告 #13）：hintOf 会整段覆盖，
			// 而那段 [pool: total=… healthy=…] 是排障时最需要的信息。
			specific := h.hintOf(ue.Kind, ue.Msg, bareModel, reqHasImage, ue)
			if hint != "" && specific != "" {
				hint = specific + " | " + hint
			} else if specific != "" {
				hint = specific
			}
		}
		switch ue.Kind {
		case upstream.ErrChannelRefused:
			// 11‑-128 通道校验失败（上游 PR #233）：400 + 明确 code，客户端换号无益，
			// 需要「像官方客户端那样重新发送」或检查通道指纹。
			status = http.StatusBadRequest
			code = "channel_refused"
			msg = "upstream rejected the request as non-official client (channel verification failed, 11‑-128); resend from the official client or check the channel fingerprint"
		case upstream.ErrUpstreamBusy:
			// 6020/6021 渠道排队/容量满载：**429 + Retry-After**，不是 503。
			// 上游对这两个形态本身回的就是 429（6020 还带 data.retry_after=40），网关
			// 改写成 503 等于把「稍后再试」翻译成「服务不可用」—— WorkBuddy CLI 对 429
			// 按 Retry-After 自动重试，对 503 **直接中断任务**（2026-10-28 实案：任务在
			// 两次 503 后死亡）。透传上游原状态，让下游用自己的重试策略消化排队。
			// shortcut: 只认 Retry-After 头，未解析 body 的 data.retry_after（上游
			// 把它放在 body 而非头里）；缺头时按 5s 兜底，需要精确等待时长时再补解析。
			status = http.StatusTooManyRequests
			code = "upstream_busy"
			msg = "upstream is queueing (queue.waiting/queue.full); retry after a short wait"
			if ue != nil && ue.RetryAfter > 0 {
				secs := int(ue.RetryAfter.Seconds())
				if secs > maxRetryAfterSec {
					secs = maxRetryAfterSec
				}
				if secs > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(secs))
				}
			} else {
				w.Header().Set("Retry-After", "5")
			}
		case upstream.ErrModelBusy:
			// 14003 模型繁忙（review #22）：请求内每个号都撞上时 lastErr 是它，
			// 此前末端没有这个分支 → 落默认的 503 no_healthy_account，客户端看到
			// 「没号」而不是「模型忙，稍后重试」，也没有 Retry-After。
			status = http.StatusServiceUnavailable
			code = "model_busy"
			msg = "model is busy at upstream (14003); retry after a short wait"
		case upstream.ErrSoftRate:
			status = http.StatusTooManyRequests
			code = "rate_limit_exceeded"
			msg = "rate limited: all accounts are cooling down, please wait a moment and try again"
		case upstream.ErrWafBlock:
			if h.wafIP.active() {
				// IP 级拦截措辞（fail-fast 终止路径）：网关出口 IP 被 WAF 拦截、
				// 轮转已止损、窗口过后自动解除。客户端提前重试无意义（换号不换 IP）；
				// 有上游原文时原文优先（下方统一）。
				code = "waf_ip_blocked"
				msg = "waf ip-level block: upstream firewall is blocking the gateway IP, rotation stopped; retry after the block window expires"
			}
		case upstream.ErrModelMissing, upstream.ErrModelBlocked:
			// 11102「该模型 id 上游不存在」：上游原文（下方统一透传）已经写清了原因，
			// 换号无用（模型级，实测全池一字不差）；11158 是「该账号类型无权限」，
			// 也走同一 code。两种情况都不该给 no_healthy_account —— 那是"服务端过载"
			// 的语义，客户端据此会不断重试（#81 里就是 503 → 客户端自动重试 5 次），
			// 而真正该做的是换个模型（11102）或换个有权限的号（11158）。
			// 用 400 + 明确的 code 把不可重试的性质讲清楚。（吸收上游 44d6e04）
			code = "model_unavailable"
			status = http.StatusBadRequest
		case upstream.ErrContentBlocked, upstream.ErrPromptTooLong,
			upstream.ErrBadParams, upstream.ErrImageInvalid:
			// 请求级错误经「上游 error 帧」形态到达末端（HTTP 400 形态在轮转循环里
			// 已各自立即返回，走不到这里）。同一份 body 换任何号都是同样的结果，
			// 不该伪装成 503「服务端过载」让客户端无限重试——统一给 400 + 精确 code。
			status = http.StatusBadRequest
			switch ue.Kind {
			case upstream.ErrContentBlocked:
				code = "content_blocked"
			case upstream.ErrPromptTooLong:
				code = "prompt_too_long"
			case upstream.ErrBadParams:
				code = "bad_params"
			case upstream.ErrImageInvalid:
				code = "image_invalid"
			}
		}
		if s := strings.TrimSpace(ue.Msg); s != "" {
			// 上游 body 是一份 JSON 文档；整段塞进 message 会让客户端看到满屏
			// `\"` 转义（用户可见的"大量转义符"）。这里压成一句话，code /
			// requestId / 本地化文案改成并列的结构化字段透出——原文信息一个不丢。
			br := upstream.BriefError(s)
			msg = br.Brief
			upBrief = &br
			upstreamMsgPassed = true
		}
		// 11158：账号等级不支持该模型 —— 不是"服务端过载"，别让客户端按 503 重试。
		if upstream.IsModelNotAllowedForUserType(ue.Msg) {
			code = "model_not_allowed_for_account_type"
			status = http.StatusBadRequest
		}
	}
	// 传输层失败（一个上游 HTTP 响应都没拿到）：此前一律落到 no_healthy_account ——
	// 语义完全错（那是"池子没号"），实际是"网关连不上上游"。典型场景：切了境外
	// 代理/VPN 出口去跑 CN 模型 —— copilot.tencent.com / codebuddy.cn 是境内服务，
	// 境外出口连不上，网关却报"没有可用号"，把人引去查账号（用户实测）。
	if code == "no_healthy_account" && lastErr != nil && ue == nil {
		code = "upstream_unreachable"
		status = http.StatusBadGateway
		msg = "gateway could not reach upstream " + h.upstreamBaseForRealm(realm) + ": " + transportBrief(lastErr)
		hint = fmt.Sprintf(
			"upstream transport error (no HTTP response at all); realm=%s base=%s. "+
				"If you switched a proxy/VPN exit: cn upstreams are mainland-only — use a mainland exit for cn models, "+
				"or call a global: model with a global account (base %s). [%s]",
			realm, h.upstreamBaseForRealm(realm), h.upstreamBaseForRealm("global"), hint)
	}

	// 模型级阻塞覆盖上面的通用文案（放在最后 = 优先级最高）。
	//
	// 为什么能覆盖 code 而不丢信息：modelBlock.Reason 就是 BlockModelBackoff 存下的
	// 上游原因，已在 hint 里原样带出，所以覆盖 message 不会丢掉上游信息，反而补上
	// 了上游不会告诉客户端的两件事——「有几个号被挡」和「最早什么时候解封」。
	//
	// 用 400 而非 503：这是"你选的这个模型当前不可用"，不是"服务端暂时过载"。
	// 换号重试必然同样失败，客户端不该按可重试错误处理。
	if modelBlock.Blocked && modelBlockAllQuota(modelBlock) {
		// 全池该模型的锁**清一色**是「用量配额」（6004/6000：上游明说用量已超出频率
		// 限制、将在某时刻重置）。重置前重试**必然同样失败**，所以按配额语义回 429 +
		// 上游业务码，且**不发 Retry-After** —— 客户端普遍把这个头当成「睡多久」的
		// 指令（codebuddy CLI 直接 delayMs = retry-after×1000，且不看上限），把二十
		// 分钟的冷却原样报出去就是二十分钟静默挂起，比报错更难排查。
		// 与下面 14003 的瞬时忙分支互补：那个是「等一等就有效」，这个是「等到重置前
		// 都无效」。
		quotaCode = modelQuotaCode(modelBlock.Reason)
		status = http.StatusTooManyRequests
		code = "insufficient_quota"
		msg = "model usage limit reached on every account; retry after the quota window resets"
		if up := strings.TrimSpace(modelBlock.Reason); up != "" {
			msg = up // 上游原文（含 code 6004/6000、重置时刻、requestId）
		}
		hint = fmt.Sprintf("model_quota: %d account(s) hit this model's usage limit", modelBlock.Count)
		if !modelBlock.Until.IsZero() {
			hint += "; resets at " + modelBlock.Until.Format(time.RFC3339)
		}
	} else if modelBlock.Blocked && modelBlockAllWindowQuota(modelBlock) {
		// 全池该模型都是「我们自己按窗口百分比提前停的」（#305）：额度确实要等窗口
		// 重置，但 6004 的业务码不是上游给的，不冒充 —— 用网关自己的 429 额度语义。
		// 排在余额耗尽之后：一个号连积分都没了，比「窗口快用完」更根本。
		// 本仓没有上游那个 `quota bool` 通道（用 quotaCode 区分上游业务码），所以这里
		// 走 code=insufficient_quota + 429：语义与「额度用完」一致，且不冒充 6004。
		status = http.StatusTooManyRequests
		code = "insufficient_quota"
		msg = "every account's free window for this model is nearly used up; retry after the window resets"
		hint = fmt.Sprintf("model_quota_window: %d account(s) parked until their window resets", modelBlock.Count)
		if !modelBlock.Until.IsZero() {
			hint += "; earliest at " + modelBlock.Until.Format(time.RFC3339)
		}
	} else if modelBlock.Blocked {
		// 瞬时忙（14003 模型繁忙 / 6004 模型限流）→ **可重试**语义：503 + Retry-After +
		// code=model_busy。号还活着，只是这个模型此刻忙，客户端该等而不是换模型
		// （misakano7545 `c083a22f`）。确定性不可用（11102/11158）仍走下面的 400。
		transientBusy := isTransientModelBlock(modelBlock.Reason)
		if transientBusy {
			code = "model_busy"
		} else {
			code = "model_unavailable"
		}
		// 有上游原文时保留它（含 requestId，用户要拿去向上游反馈），只把"有几个号
		// 被挡、最早何时解封"这类本地调度信息放进 gateway_hint。
		if !upstreamMsgPassed {
			msg = "model is unavailable on every account (per-model cooldown), try another model"
		}
		hint = fmt.Sprintf("model_blocked: %d account(s) cooling down this model", modelBlock.Count)
		if !modelBlock.Until.IsZero() {
			hint += "; earliest unblock at " + modelBlock.Until.Format(time.RFC3339)
		}
		if s := strings.TrimSpace(modelBlock.Reason); s != "" {
			hint += "; upstream: " + s
		}
		status = http.StatusBadRequest
		if transientBusy {
			// 可重试：503 + Retry-After（= 最早解封时刻），客户端按头等待重试。
			status = http.StatusServiceUnavailable
			if !upstreamMsgPassed {
				msg = "model is temporarily busy on every account; retry after the indicated time"
			}
			if !modelBlock.Until.IsZero() {
				if d := time.Until(modelBlock.Until); d > 0 {
					secs := int(d.Seconds()) + 1
					if secs > maxRetryAfterSec {
						secs = maxRetryAfterSec // 头是「睡多久」的指令，见常量注释
					}
					w.Header().Set("Retry-After", strconv.Itoa(secs))
				}
			}
		}
		// 阻塞原因若来自 11158（等级不够），把 code 从笼统的 model_unavailable 换成精确的
		// model_not_allowed_for_account_type：客户端据此知道"换模型，别换号"。
		if strings.HasPrefix(modelBlock.Reason, "11158") {
			code = "model_not_allowed_for_account_type"
			hint = "model tier denied: every account is known not to support this model (upstream 11158); pick another model"
		}
	}
	// 等级闸门兜底：全池都被判定"用不了这个模型"、但本轮一个上游请求都没打（号已被负缓存
	// 避开，lastErr 为空）→ 此前会退回默认的 503 no_healthy_account，用户看到的就是
	// "明明写了不支持，却报 503"。等级事实是确凿的，直接给精确 code + 400。
	// 分域判定（bug #4）：双域池里 global:xxx 的 global 号已被 11158 学成 deny，
	// 但某个 CN 号等级未知 —— 全池口径会返回 false，于是以 503 no_healthy_account
	// 结束，而不是精确的 model_not_allowed_for_account_type + 400。
	// /v1/models 那边一直用的是分域版本，末端兜底漏了。
	// 裸名只路由 cn（D6）：池里没有可服务的 cn 号、却有 global 号时，客户端拿到的是
	// 503 no_healthy_account —— 而 503 是「可重试」语义，OpenAI 兼容客户端 / Claude Code
	// / Codex 默认就发裸名（它们不会加网关私有前缀），于是会就着同一个裸名无限重试，
	// 「加前缀 / 换模型」这条正确处置永远不会被触发（bug 3）。
	// 这里换成 400 + 明确指引：这是客户端选错了模型标识，重试没用。
	// 必须带 code 守卫（BUG-08）：status 的默认值就是 503，上游超时/5xx/WAF/传输抖动
	// 这些分支只改 code/msg 不改 status —— 不判 code 的话，任何 503 形态的失败都会被
	// 覆盖成「请给模型名加 global: 前缀」，而真实原因可能是上游挂了或 IP 被拦，
	// 排查方向完全相反。
	if code == "no_healthy_account" && status == http.StatusServiceUnavailable &&
		bareModelName && realm == "cn" && h.cfg.Pool != nil &&
		!h.cfg.Pool.ServableForRealm("cn") && h.cfg.Pool.ServableForRealm("global") {
		status = http.StatusBadRequest
		code = "realm_required"
		msg = "bare model names route to the cn realm only; add the \"global:\" prefix for global models (see GET /v1/models)"
		hint = "no servable cn account, but global accounts are available; this gateway routes unprefixed model names to cn"
	}
	// 加 code/status 守卫（BUG-20）：这个分支在 realm_required 之后、没有任何前置条件，
	// 会把 upstream_unreachable(502) / upstream_timeout(503) / waf_ip_blocked 这些
	// 已经定性的结论改写成 model_not_allowed_for_account_type(400)，把「上游挂了」
	// 说成「换模型」。
	if !modelBlock.Blocked && code == "no_healthy_account" && status == http.StatusServiceUnavailable &&
		h.cfg.Pool.ModelDeniedForAllAccountsInRealm(bareModel, realm) {
		code = "model_not_allowed_for_account_type"
		status = http.StatusBadRequest
		if !upstreamMsgPassed {
			msg = "this model is not available for the account type of every account in the pool; pick another model"
		}
		hint = "model tier denied: every account in the pool is known not to support this model (learned from upstream 11158)"
	}
	// 客户端已断连：不要再往死连接写响应，也不要把 OutcomeInterrupted 覆盖成
	// HTTPError（bug #2）。断连是**客户端行为**，记成 503 会同时污染中断率统计与
	// 排障方向（"服务端 503" vs "用户点了停止"）。这条兜住所有 break 出口
	// （含 rotateBackoff 判定断连的那处）。
	if r.Context().Err() != nil {
		st.status = http.StatusServiceUnavailable
		st.outcome = reqlog.OutcomeInterrupted
		return
	}
	// 选号失败的告警等到这里才打：status/code 已定稿（#304）。此前在选号处就按
	// 「modelBlock.Blocked ? 503 : 熔断」写死，而全量被 model_rules 拒绝时实际回的是
	// 400 model_not_allowed —— 一条 deny 规则能刷出成片假告警，人第一反应是去查号池。
	if noPickFailed {
		h.logNoSelectable(realm, curModel, status, code, noPick)
	}
	// 长时间额度窗口的结构化字段（对齐上游 unavailable_pool）：全池该模型被「用量配额」
	// 挡住，且最早解封在 10 分钟以外。响应带 reset_at（Unix 秒），客户端（Hermes 等）
	// 可立即展示真实重置时刻，而不是按默认退避空转。
	//
	// retryable:false 只给「我们自己按窗口百分比停的车」（上游 2fab825d）：那是这个模型的
	// 额度真的到顶，等窗口过去才行；上游 6000/6004 是模型级限流，换模型就能继续跑，标成
	// 不可重试会把客户端整轮打死 —— 它们只带 reset_at，重试语义交给 429 本身。
	var quotaWindowFields map[string]any
	if modelBlock.Blocked {
		if modelBlockAllWindowQuota(modelBlock) {
			quotaWindowFields = modelQuotaWindowFields(modelBlock.Until, true)
		} else if modelBlockAllQuota(modelBlock) {
			quotaWindowFields = modelQuotaWindowFields(modelBlock.Until, false)
		}
	}
	if quotaCode != 0 {
		writeModelQuotaError(w, quotaCode, msg, hint, upBrief, quotaWindowFields)
	} else if code == "upstream_busy" {
		// 排队错误：响应头已提交时写成客户端能识别的可重试形态，见 writeUpstreamBusyError。
		secs, _ := strconv.Atoi(w.Header().Get("Retry-After"))
		writeUpstreamBusyError(w, secs, msg, hint, upBrief)
	} else if code == "insufficient_quota" && quotaCode == 0 {
		// 我们自己的窗口百分比停车（#305）：走 insufficient_quota 语义，不冒充上游 6004。
		writeOpenAIQuotaError(w, msg, hint, upBrief, quotaWindowFields)
	} else {
		writeOpenAIErrorFull(w, status, code, msg, hint, upBrief)
	}
	st.status = status
	st.outcome = reqlog.OutcomeHTTPError
}

// tokensPerSecond 计算吐字速率（token/s），返回 (速率, 是否有意义)。
//
// 分母用「生成耗时」= 端到端耗时 - 首 token 等待（TTFB），不是端到端耗时。
//
// 为什么要减：不减的话，首 token 等待越长、报告速率被压得越低。同一模型换个
// 上游或网络，TTFB 从 0.3s 涨到 2s，速率能凭空掉一半——读起来像"模型变慢了"，
// 其实只是排队久了。issue #34 报的正是这个，维护者也确认「速率计算时并没有减去
// 首token到达时间」。
//
// ttfb<=0 表示没有观测：非流式回复天然没有「首个 data 帧」（日志里那一列记的是
// "-"）。此时不猜、不扣——凭空假定一个 TTFB 会把分母推向零、把速率抬成虚高，
// 比不扣更糟。只有真测到才扣。
//
// 同理，ttfb 不小于总耗时时（时钟粒度、或 TTFB 落在计时终点之后）退回端到端耗时，
// 避免零/负分母。token 数为负哨兵值（-1 = 观测缺失）时返回 false。
//
// 扣除后不足 minGenWindow 也退回端到端（issue #127）：ttfb 量的是「首个 SSE 帧
// 到达」，当上游把整个响应攒到最后一次性下发（假流式/中间层攒批刷新——首帧与
// 末帧几乎同时到）时，total−ttfb 只剩几毫秒，拿它当分母会把几百 token 除成
// 上万 tok/s 的幻数。这种形态下「生成时长」根本不可测，诚实的分母只有端到端。
//
// 用量账本（handler）与控制台流水行（logging.go）都走这一个函数：两处各算一遍时
// 口径漂移过一次（流水行漏扣 TTFB、与面板数字对不上），共用是防再次分叉的唯一办法。
func tokensPerSecond(completionTokens int64, total, ttfb time.Duration) (float64, bool) {
	if completionTokens < 0 || total <= 0 {
		return 0, false
	}
	gen := total
	if ttfb > 0 {
		if g := total - ttfb; g >= minGenWindow {
			gen = g
		}
	}
	return float64(completionTokens) / gen.Seconds(), true
}

// minGenWindow 可信生成窗口的下限：扣除 TTFB 后剩余窗口不足该值即视为「生成
// 时长不可测」，退回端到端耗时（见 tokensPerSecond 注释，issue #127）。
// 真流式下首帧到末帧通常铺满剩余窗口，200ms 远低于正常生成时长，不影响真实
// 快速输出（如缓存命中后的爆发）被如实报告。
const minGenWindow = 200 * time.Millisecond

// promptTooLongMessage 11115 透传 message：上游 body 原文（含真实 token 数/
// 上限值/requestId，客户端自行排查）；空 body 兜底为可读分类短文案（不编造原文）。
func promptTooLongMessage(body string) string {
	if strings.TrimSpace(body) == "" {
		return "prompt is too long"
	}
	return body
}

// billedDelta 把一份记账口径的 usage（多次上游调用的纯求和；nil = 没有观测）转成记账入参，
// 与非流式聚合体同一套解析与合法性闸门。
func billedDelta(u map[string]any) (delta pool.TokenUsageDelta, credit float64, total int, hasCredit bool) {
	if u == nil {
		return
	}
	resp := map[string]any{"usage": u}
	credit, total, hasCredit = usageCreditTotal(resp)
	return usageDeltaFromResponse(resp), credit, total, hasCredit
}

// usageCreditTotal 从聚合响应取 usage.credit 与 total_tokens（成本台账非流式入口）。
// 任一字段缺失/非法 → ok=false（不记录）。
//
// 「缺失」与「0」必须分开：上游没给 credit 时，把缺失当 0 会让 NoteModelCost 记下
// per1k=0 → 该 (账号,模型) 被标成 tier 0「已实测免费」，而 pick.go 的 costTier 是
// 硬过滤（只留最优层）——6 小时 modelCostTTL 内该模型的全部流量被压到这一个号上，
// 且因为 credit>0 才扣余额，内插余额也不动，看起来「一切正常」。流式路径用的是
// *float64 判存在性（logging.go 的 hasCredit），这里对齐同一口径。
func usageCreditTotal(resp map[string]any) (credit float64, total int, ok bool) {
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return 0, 0, false
	}
	cv, hasCredit := usage["credit"]
	if !hasCredit {
		return 0, 0, false
	}
	c, isNum := cv.(float64)
	if !isNum {
		return 0, 0, false
	}
	t, _ := usage["total_tokens"].(float64)
	if t <= 0 {
		// 上游只回 credit + prompt/completion、不回 total 时，此前整笔 credit 被丢
		// （ok=false → hasCredit=false → 账本/reqlog/NoteModelCost 全当"没观测到"）。
		// 流式路径用 *float64 判存在性没有这个问题，两条口径要一致（bug 10）。
		pt, _ := usage["prompt_tokens"].(float64)
		ct, _ := usage["completion_tokens"].(float64)
		t = pt + ct
	}
	if t <= 0 {
		return 0, 0, false
	}
	// 越界判定必须在 int 转换之前用 float 比较：arm64 的 float→int 越界转换饱和
	// （2^63 变成 MaxInt64），反向校验会被舍入等价骗过、越界入参被放行（x86 上
	// 绕回负数能被上面的 t<=0 拦住，所以只有 arm64 会中）。token 数永远不会逼近
	// 2^63，前置拒绝零误伤。本仓就跑在 arm64 上，不是理论问题。
	if t >= float64(math.MaxInt64) {
		return 0, 0, false
	}
	return c, int(t), true
}

// rotateBackoff 轮转间指数退避 + 抖动（WAF 403 修复 P0-2）：第 i 次轮转失败
// （continue 换号前）等待 backoffAfter(i)（500ms·2^i 封顶 8s，±25% 抖动），
// ctx 取消（客户端断连/优雅停机）返回 false——调用方立即终止轮转（客户端已走，
// 换号重试无意义）。退避是「换号前歇一下」让上游频控窗口滑过；正常单号请求
// （首次成功）不经过本函数，零开销。
func rotateBackoff(i int, ctx context.Context) bool {
	d := backoffAfter(i)
	if d <= 0 {
		return ctx.Err() == nil
	}
	if !sleepCtx(ctx, d) {
		log.Printf("WARN: [server] rotate backoff aborted: ctx cancelled")
		return false
	}
	return true
}

// errUpstreamTimeout 上游超时的哨兵：末端出口据此给出与「没号可用」可区分的文案。
var errUpstreamTimeout = errors.New("upstream timeout")

// isUpstreamTimeout 判断这一跳的失败是否属于「上游超时 / 停滞」。超时不是账号的
// 问题，换号注定白换（同一份请求撞同一个慢上游），必须止损：不轮转、不罚号。
// 三态判定见传输层错误分支的注释。
func isUpstreamTimeout(err error, clientGone bool) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	return !clientGone && errors.Is(err, context.Canceled)
}

// egressKey 这次传输层失败该记到哪个出口上。
//
// 键 = "direct:" + 域：cn 与 global 是不同的上游域名与网络环境，共用一条阶梯会让
// 一个域的抖动压住另一个域刚恢复的那几秒。经代理的失败走不到这里（proxypool.Error
// 在上游分支已终止轮转），所以不需要节点身份。
func egressKey(a *auth.Auth) string {
	realm := "cn"
	if a != nil && a.Realm() != "" {
		realm = a.Realm()
	}
	return "direct:" + realm
}

// requestErrorCodes 请求级上游错误 → 400 的 error.code：错在请求本身，同一 body 换任何
// 账号都是同一个拒绝，回 503 会被中转站当成可重试。
//
// 两处共用这张表：托管工具探测（searchtool.go 的 probeOnce）止损，以及流式首帧 error
// 帧的处置（chatCompletions 的 errFrame 分支）。码值与轮转循环里 HTTP ≥400 分支的即刻
// 400 一致——同一个 Kind 在两条入口上必须给出同一个 error.code，否则客户端按码分支的
// 逻辑会在「200 首帧」与「HTTP 400」两种到达方式下走出不同行为。
//
// 11129（工具 schema 形态）/11152（工具名）都归 ErrBadParams：它们的判据全在请求的
// tools 里，见 upstream.isToolSchemaRejected。
var requestErrorCodes = map[upstream.ErrKind]string{
	upstream.ErrContentBlocked:    "content_blocked",
	upstream.ErrPromptTooLong:     "prompt_too_long",
	upstream.ErrImageInvalid:      "image_invalid",
	upstream.ErrToolMismatch:      "tool_call_mismatch",
	upstream.ErrBadParams:         "bad_params",
	upstream.ErrModelParamInvalid: "model_param_invalid",
	upstream.ErrEmptyContent:      "empty_content",
	upstream.ErrModelMissing:      "model_unavailable",
}

// vetoStatusForKind 首帧否决时该回的 HTTP 状态码（W2-08）。
//
// 之前这些错误一律以「200 + SSE error」送出，客户端按 HTTP 状态码判退避的策略
// 全部失效：429 被当成功、400 被当流内错误、503 也被当成功流。分类口径与轮转
// 循环里 HTTP ≥400 分支保持一致：
//   - 请求级（requestErrorCodes）= 400（换号无意义，必须改请求）；
//   - 限流/排队 = 429（带退避语义）；
//   - 余额 = 402；账号/会话/风控 = 403 或 503（可重试）；
//   - 其余上游故障 = 502/503。
//
// 只用于「零字节已提交」的路径；已经开流后状态码改不动，仍走协议内 error 帧。
func vetoStatusForKind(kind upstream.ErrKind) int {
	if _, requestLevel := requestErrorCodes[kind]; requestLevel {
		return http.StatusBadRequest
	}
	switch kind {
	case upstream.ErrHardCredit:
		return http.StatusPaymentRequired
	case upstream.ErrSoftRate, upstream.ErrModelBusy, upstream.ErrUpstreamBusy:
		return http.StatusTooManyRequests
	case upstream.ErrSessionDead, upstream.ErrAccountFault, upstream.ErrWafBlock, upstream.ErrChannelRefused:
		return http.StatusServiceUnavailable
	case upstream.ErrNotFound:
		return http.StatusNotFound
	case upstream.ErrServer:
		return http.StatusBadGateway
	default:
		return http.StatusServiceUnavailable
	}
}

// applyErrorPolicy 按错误分类对账号施加冷却/禁用/熔断策略（最终版状态机）。
// kind 是唯一权威分类（来自 upstream.Classify / ChatStreamContext 的 *Error 信封），
// 此处不再按原始 status 二次判断。仅在 chatCompletions 轮转循环内调用：内容拦截
// 会立即 400 返回，其余种类 continue 换号（continue 前由 rotateBackoff 退避）。
//
// 十条路径，各司其职：
//   - ErrHardCredit → CooldownUntilTomorrow4AM：即时硬冷却到次日 04:00（等签到恢复）。
//   - ErrSoftRate → 优先对齐上游重置墙钟（带「将在 … 重置」时 6004 走模型级豁免、
//     非 6004 走账号级，均不指数堆加）；无重置时间才走有界退避。冷却时长优先采信
//     Retry-After 头（uerr.RetryAfter，body 文案墙钟之外的头形态来源）。
//   - ErrWafBlock → 账号级软冷却：**不 Disable**——WAF 403 是 IP/指纹维频控信号，
//     罚过即走、到期自愈。时长优先 Retry-After 头；缺失按 wafCooldownBase(60s)
//     起 · softStreak 指数、封顶 soft_rate_max 的既有 CooldownSoftRate 有界退避。
//     基数经 jitterDur 抖动（防多账号同相位冷却到期再聚团）。
//   - ErrNotFound → Cooldown(CoolSoft, notFoundCooldown 固定 60s)：短冷却防雪崩。
//   - ErrSessionDead → Disable：session 死亡，永久禁用（需人工重登）。
//   - ErrContentBlocked → 不罚账号；passthrough 首遇触发降级重试，最终仍拦则回 400。
//   - ErrBadParams → 不罚账号，且与 ErrPromptTooLong/ErrImageInvalid 同待遇：
//     调用方在轮转循环内即刻 400 透传原文终止（换号必然同样失败）。
//   - ErrPromptTooLong → 11115：请求的问题不是账号的问题。零动作（不冷却/不熔断/
//     不 NoteError、不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrImageInvalid → 图片格式/数据无效：请求的问题不是账号的问题（同一 body
//     换任何号都会得到相同的解析错误）。零动作（不冷却/不熔断/不 NoteError、
//     不喂连败），chatCompletions 已直接透传原文返回不轮转。
//   - ErrBadParams → 11101：不罚账号，且与 ErrPromptTooLong/ErrImageInvalid 同待遇：
//     不冷却/不熔断/不 NoteError/不喂连败；换号必然同样失败，故 chatCompletions
//     在轮转循环内即刻 400 透传上游原文终止（吸收上游 fd5c5a6）。
//   - ErrModelParamInvalid → 11133：同上（请求级），零动作 + 循环内即刻 400 终止。
//   - ErrModelMissing → 零动作：11102/14401「该模型 id 上游不存在」是模型级（换遍全池同一句），
//     循环内即刻 400 终止。
//   - ErrModelBlocked → BlockModelBackoff：(账号, 模型) 11158 负缓存避让（换到有权限的号仍可成功）。
//   - ErrServer → NoteError：喂单一连续失败计数器 fails + 累计错误 errTotal，
//     达到 breakerThreshold 触发熔断（指数退避）。
//   - 其他（default：ErrClient/ErrNone）→ 只换号不罚（防雪崩），不喂熔断；ErrClient
//     额外喂连败计数（NoteFailures，issue #114）：未知 4xx 连败 N 次临时出池。
//
// body 仅在 ErrSoftRate/ErrAccountFault 分支用于解析重置时间/分野；model 为请求
// 携带的模型名。uerr 是 ChatStreamContext 返回的分类信封（可携带 RetryAfter）；
// 零值/防御路径下为 nil，冷却时长回落既有计算。
//
// 返回值 restricted 只在 11140（账号被判异常行为）时为 true：这一类错误的判据在上游
// 是设备/出口级，调用方据此终止轮转（见 restrict.go）。
func (h *Handler) applyErrorPolicy(uid string, kind upstream.ErrKind, body, model string, uerr *upstream.Error) (restricted bool) {
	// 11158「该模型不允许当前账号类型」：上游目录不提供权限字段，只能从报文里学事实
	// ——记下 (账号 → 等级) 与 (等级 → 不能用该模型)，供 /v1/models 与面板模型页把
	// "这个池子根本用不了的模型"从列表里摘掉（用户实测：号不能用却照样显示）。
	if upstream.IsModelNotAllowedForUserType(body) {
		h.cfg.Pool.NoteModelTierDenied(uid, upstream.UserTypeFromError(body), model)
	}
	switch kind {
	case upstream.ErrHardCredit:
		// 402 + 余额关键词即积分耗尽：同步冷却到次日 04:00（签到任务 09/21 点恢复），
		// 不需要异步核查（冗余）。立即换号。
		h.cfg.Pool.CooldownUntilTomorrow4AM(uid, "余额不足")
	case upstream.ErrSoftRate:
		// 统一对齐上游重置时间：只要 body 带「将在 … 重置」，无论业务 code 是
		// 6004 还是 11140 rate-limiting 等形态，都精确冷却到该墙钟、绝不指数堆加。
		//   - 模型级（6004）→ CooldownSoftForModel：写 modelCooldowns[model]，切模型豁免。
		//   - 账号级（非 6004）→ CooldownSoftRate：写账号级 until，不产生模型豁免。
		modelRateLimited := upstream.IsModelRateLimit(body)
		// 模型级冷却的 reason 直接存上游原文（不是固定串）：面板要能看出「为什么锁」，
		// 锁池命中时客户端也要拿到上游话术（6004/6000 的「使用量已超出频率限制，将在 …
		// 重置」）。写死成同一个串还有个更实际的毛病：6000 的锁会被标成 6004，锁因与
		// 上游原文对不上。账号级冷却仍用固定文案（那是"这个号被限流"，与模型无关）。
		modelReason := "model rate limit"
		if s := strings.TrimSpace(body); s != "" {
			modelReason = s
		}
		if resetAt, ok := upstream.ParseRateReset(body); ok {
			if modelRateLimited {
				h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), resetAt, model, modelReason)
				// 登记额度窗口（见 pool/window.go）：窗口按**首次请求**起算，到点后若没有请求进来，
				// 新一轮窗口就不会开始——额度空转到下一次真实请求为止。排程到点发一次探针把它顶开。
				// 只登记模型级（6004 额度满）：普通 429 是临时限流，没有「新一轮配额」这回事。
				h.cfg.Pool.ScheduleModelWindow(uid, model, resetAt, true, time.Now()) // 走进本分支即 6004 额度满
				return
			}
			h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), resetAt, "429 rate limit")
			return
		}
		// body 无重置文案但带 Retry-After 头 → 冷却到该时刻（不做指数堆加）。
		// 头优先于「有界退避」，但低于 body 重置文案（文案是上游更权威的口径）。
		if uerr != nil && uerr.RetryAfter > 0 {
			until := time.Now().Add(uerr.RetryAfter)
			// 6004 的语义是「该模型用量被限、账号其它模型还能用」（bug 2）：此前只写一条
			// AuditOnly 台账、却把**整个账号**按 Retry-After 冷却，客户端换个模型本可继续
			// 用也被 429 挡住 —— 和上面「带重置文案的 6004 只锁模型」直接不一致。
			if modelRateLimited {
				h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), until, model, modelReason+" (retry-after)")
				return
			}
			h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), until, "429 rate limit (retry-after)")
			return
		}
		// 无重置时间：**仍然只锁模型**（报告 #3）。
		//
		// 6004 是模型级限流（「这个模型这分钟被限」），不是账号级。此前这条落到
		// CooldownSoftRate —— 把整个账号冷却掉，客户端换到该账号**其它没被限流的模型**
		// 依然拿 429，与上面两条分支（带重置文案 / 带 Retry-After 都只锁模型）直接矛盾。
		// 没有 resetAt 时用有界退避算 Until（soft_rate 基数起、封顶 soft_rate_max）。
		if modelRateLimited && model != "" {
			h.cfg.Pool.CooldownSoftForModel(uid, h.softCooldown(), time.Time{}, model,
				modelReason+" (reset unknown)")
			return
		}
		// 非模型级（通用 429）：账号级有界退避，基数取 h.softCooldown()（热改优先）。
		h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), time.Time{}, "429 rate limit")
	case upstream.ErrModelBusy:
		// 14003「模型繁忙」是**模型级、间歇**信号（同一分钟既有 14003 也有成功）：
		// 号是好的，只给这个 (号,模型) 停 10s（翻倍封顶 1m），不冷却账号。
		h.cfg.Pool.CooldownModelBusy(uid, model, "14003 model busy")
	case upstream.ErrChannelRefused:
		// 11‑-128 通道校验失败（上游 PR #233）：账号健康，官方客户端用同一账号正常。
		// 零动作（不冷却/不熔断/不 NoteError）——换号不改变通道指纹。
	case upstream.ErrUpstreamBusy:
		// 6021 queue.full 渠道级容量满载（上游 PR #185）：账号余额健康、未限流、
		// session 未死，换号也撞同一堵墙。零动作（不冷却/不熔断/不 NoteError）。
	case upstream.ErrWafBlock:
		// WAF 403（无业务信封拦截形态）。软冷却复用 CooldownSoftRate 家族：基数
		// wafCooldownBase（60s，抖动后落 [45s,75s]）、softStreak 指数升级、封顶
		// soft_rate_max、冷却中兜底探测不翻倍——全部继承既有语义。
		// Retry-After 头优先（WAF 拦截页可能带该头）。不 Disable。
		if uerr != nil && uerr.RetryAfter > 0 {
			h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Now().Add(uerr.RetryAfter), "waf 403 block (retry-after)")
			return
		}
		h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Time{}, "waf 403 block")
	case upstream.ErrSessionDead:
		// 网关 401（APISIX HTML 授权页，无业务信封）同属 session 已死，但成因不同：
		// 边缘节点抖动也会回 401 HTML，一次就禁会在上游抖一下时把整池打光（踩过）。
		// 故与 12153 一样走**连续阈值**才禁；阈值内死号仍会被重试，但最多 3 次出池，
		// 不再「每请求刷一遍 401」。
		if uerr != nil && upstream.IsGatewayUnauthorized(uerr.Status, body) {
			// 先 refresh 求证再计死：网关 401 有两种成因，响应体完全一样（APISIX/
			// openresty 的 HTML 页，无业务信封），单看 401 分不出来——
			//   a) token 真失效 → refresh 被拒 → 该计死；
			//   b) 网关瞬时拦截（风控/边缘抖动）→ refresh 仍成功 → 不该罚。
			// 实测（2026-10-24 issue #66）：两号各累计 3 次 401 被禁，revive 后立刻
			// 全 200，即情形 b。不清零计数，多次瞬时拦截会累积到阈值误杀健康号。
			//
			// 代价：每个网关 401 多一次 refresh 往返；refresh 轻量且 401 低频，另由下面
			// 的软冷却兜住「同一账号每请求都来问一次」。
			// 判据收敛到 upstream.VerifySessionByRefresh（上游 21a6e45）：chat 路径与
			// 面板探活共用同一套口径，不再各写一遍。
			//
			// 无 RT（静态 API Key）保持本仓旧语义：外层守卫拦掉，落到下面的计死分支。
			// 上游那版把「无 RT」也归 Inconclusive（只软冷却、永不判死），对静态 key
			// 来说等于永不自动下线 —— 本仓静态 key 是精简形态，保留旧语义更可预期。
			if acct := h.cfg.Pool.AuthByUID(uid); acct != nil && acct.RefreshTokenValue() != "" && h.cfg.Upstream != nil {
				switch h.cfg.Upstream.VerifySessionByRefresh(acct) {
				case upstream.VerifyAlive:
					// 上游已轮换 RT：必须落盘，否则重启拿旧 RT 刷新 = 账号真死。
					if serr := acct.SaveAtomicRetry(); serr != nil {
						log.Printf("ERR: [server] 网关 401 后 refresh 成功但落盘失败: %v", serr)
					}
					h.cfg.Pool.ClearSessionDead(uid)
					// 用 CooldownSoftRate 而非固定 Cooldown：60s 起按 softStreak 翻倍
					// （封顶 soft_rate_max），任何一次成功即清零。防「chat 恒 401 但
					// refresh 恒成功」的降级 token 每 60s 轮换一次 RT（1440 次/天）。
					h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Time{}, "gateway 401 (refresh ok, transient)")
					log.Printf("INFO: [server] 账号 %s 网关 401 但 refresh 成功 → 瞬时拦截，不计 session dead",
						logfmt.Label(uid, ""))
					return
				case upstream.VerifyInconclusive:
					// refresh 未给出明确判词（网络/5xx/429/refresh 端点自身被拦）：
					// 既不能判活也不能判死，只短退避。判死会在同一层再误杀一次。
					h.cfg.Pool.CooldownSoftRate(uid, jitterDur(wafCooldownBase), time.Time{}, "gateway 401 (refresh inconclusive)")
					log.Printf("INFO: [server] 账号 %s 网关 401，refresh 未给出明确判词 → 不计 session dead",
						logfmt.Label(uid, ""))
					return
				}
				// VerifyDead：落到下面的计死逻辑。
			}
			// reason 带上「次数 + 已 refresh 验证」两个事实：面板只显示这一行，
			// 运维要能一眼判断是「刚发生」还是「反复出现」，以及「是否已排除网关抖动」。
			if h.cfg.Pool.NoteSessionDeadWith(uid, fmt.Sprintf(
				"网关 401 × %d 且 refresh 验证失败（token 已确认失效）", pool.SessionDeadThreshold())) {
				log.Printf("WARN: [server] acct=%s disabled after %d consecutive gateway 401 (refresh verdict: token invalid)",
					logfmt.Label(uid, ""), pool.SessionDeadThreshold())
			}
			return
		}
		// 三振判死，不再单次 Disable：12153 也会被网络抖动/上游闪断触发，
		// 单次即永久禁用等于把健康号误杀（历史上有过 13 个号全是误判）。
		if h.cfg.Pool.NoteSessionDeadWith(uid, "上游 12153 session dead（业务码明说登录态失效，需重新登录）") {
			log.Printf("ERR: [server] acct=%s disabled after %d consecutive 12153", uid, pool.SessionDeadThreshold())
		}
	case upstream.ErrNotFound:
		// 404 短冷却（软冷却），防雪崩。固定 notFoundCooldown，不随 soft_rate 退避：
		// 偶发路径缺失不是限流信号，不该按限流惩罚升级。
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, notFoundCooldown, "upstream 404")
	case upstream.ErrAccountFault:
		// 账号级授权/配额故障按 msg 分野（口径与 Classify 的 accountFaultMarkers 一致）：
		//   - "request illegal"（code 11140）→ 账号级**授权封禁**：硬禁用（Disable）。
		//   - 14017（trial not activated）→ register 未完成，补完 register 后可能自愈，
		//     **保持软冷却**（禁用会让用户补完 register 后仍无法用）。
		// 大小写不敏感（与 Classify 的 marker 匹配同口径）。
		// 双条件判定（上游 PR #233）：11‑-128 通道校验失败的 msg 也是 "request illegal"，
		// 但那是「上游认为请求不是官方客户端发的」，账号本身健康 —— 只看文案会把
		// 健康账号硬禁用（issue 1849）。Classify 已把 11‑-128 分流到 ErrChannelRefused，
		// 这里再用 code+文案双条件兜一层。
		if upstream.IsAccountRestricted(body) {
			h.cfg.Pool.Disable(uid, "account restricted by upstream (11140 request illegal); appeal in WorkBuddy to lift it")
			return true
		}
		// 11140 的中文风控文书（「账号存在异常行为，已被限制使用」/ "unusual activity"）：
		// 与上面的英文形态同一判据、同一处置 —— 禁用该号 + 通知调用方停手（restrict.go）。
		//
		// 此前这类只落到最后那行 CoolSoft（600s）：号只是"睡十分钟"，请求立刻换下一个号
		// 继续打；而上游把这条判在设备/出口上，于是同一个请求能顺着轮转把池子挨个送进
		// 风控（hub #422：一次任务 7 个号全封）。
		if upstream.IsRestricted(body) {
			h.cfg.Pool.Disable(uid, "account restricted by upstream (11140 unusual activity); appeal in WorkBuddy to lift it")
			return true
		}
		if strings.Contains(strings.ToLower(body), "request illegal") {
			// 有文案但 code 不是 11140：多半是 11‑-128 通道校验，不罚账号
			return
		}
		h.cfg.Pool.Cooldown(uid, pool.CoolSoft, h.softCooldown(), "account fault (14017)")
	case upstream.ErrServer:
		// 5xx 上游故障：Classify 已把 ≥500 判为 ErrServer，在此喂熔断计数（不再手写 status>=500）。
		// 例外：无业务码的裸 HTTP 500（Bare500）不罚号，只换号（hub 5c004c91d）。
		if uerr != nil && uerr.Bare500 {
			log.Printf("WARN: [server] acct=%s: 裸 HTTP 500 无业务码，不罚号（换号继续）", logfmt.Label(uid, ""))
			return
		}
		h.cfg.Pool.NoteError(uid)
	case upstream.ErrContentBlocked:
		// 内容策略拦截（误报）：内容问题非账号问题，不罚账号（无冷却/熔断/NoteError）。
		// passthrough 模式由 chatCompletions 内降级重试处理；custom 模式本不会到此分支。
	case upstream.ErrPromptTooLong:
		// 11115「prompt is too long」：请求的问题不是账号的问题（同一 body 换任何
		// 号都超限）。零动作（不冷却/不熔断/不 NoteError，同 ErrContentBlocked 待遇），
		// chatCompletions 已直接透传原文返回不轮转——该分支只为文档完备。
	case upstream.ErrImageInvalid:
		// 图片格式/数据无效：请求的问题不是账号的问题（同一 body 换任何号都会
		// 得到相同解析错误）。零动作，chatCompletions 已 fail-fast 透传。
	case upstream.ErrEmptyContent:
		// 11151 空 text 段：请求内容的问题（历史里某个 text 段是空串/缺失），同一 body
		// 换任何账号都是同样的拒绝。零动作（不冷却/不熔断/不 NoteError/不喂连败）；
		// 出站前 empty_text_part.go 已补位，走到这里说明补位没覆盖该端点。
	case upstream.ErrToolMismatch:
		// 11148 工具配对断裂：请求内容的问题（历史里 tool_calls / tool 结果对不上），
		// 换号换模型都救不了。零动作（不冷却/不熔断/不 NoteError），只 fail-fast 回 400。
	case upstream.ErrBadParams:
		// 请求体解析失败（400 + Unmarshal chat params failed / 11101）：发给上游的 body
		// 有问题（网关侧不再截断，均为客户端畸形 JSON）。换上任何账号照样 400，
		// 故零动作（无冷却/熔断/NoteError/连败喂养）；终止轮转与 400 透传原文由
		// chatCompletions 的 ErrBadParams 分支负责（吸收上游 fd5c5a6）。
	case upstream.ErrModelParamInvalid:
		// 11133「参数被模型供应商拒绝」（缺/空 messages、模型不支持图片等）：请求级
		// 错误，与 ErrBadParams/ErrPromptTooLong/ErrImageInvalid 同待遇——零动作
		// （不冷却/不熔断/不 NoteError/**不喂连败计数**：连败降权是 ErrClient 这种
		// 「不知道原因的失败」的兜底，有权威分类的请求级错误不该重复计罚）。
		// 终止轮转与 400 透传原文由 chatCompletions 的请求级参数分支负责。
	case upstream.ErrModelMissing:
		// 11102/14401「该模型 id 在上游不存在」：模型级而非账号级——换遍全池是同一句
		// （issue #280 实测三号一字不差），轮转只会白打号、并把该号该模型刷进负缓存。
		// 零动作（不冷却/不熔断/不 NoteError/不喂连败），终止轮转与 400 透传原文由
		// chatCompletions 的请求级分支负责。
	case upstream.ErrModelBlocked:
		// 11158「该账号类型无此模型权限」（不是 11102——那个走上面的请求级分支）：
		// (账号, 模型) 负缓存避让。复用 modelCooldowns 机制（与 6004 同域），
		// 选号侧 healthyForModel 对该账号自动避开该模型。
		// 立即换号（本轮 continue），该账号该模型冷却，下次选号避开——换到有权限的
		// 账号（如 Pro 号）真能成功，故这里保留轮转。
		reason := upstream.ModelBlockReason
		if upstream.IsModelNotAllowedForUserType(body) {
			reason = upstream.ModelNotAllowedReason
		}
		h.cfg.Pool.BlockModelBackoff(uid, model, reason)
	default:
		// 其余（ErrClient/ErrNone）：只换号不罚（防雪崩），不喂熔断。
		// ErrClient（未知 4xx）喂连败计数（issue #114）：连续 N 次该形态失败 →
		// 账号临时出池（NoteFailures 达阈降权），单次/偶发不罚（不误伤）。ErrNone
		// 到这里属防御路径（status>=400 但分类成功），语义不明不喂。
		if kind == upstream.ErrClient {
			// 15021 = edgebrowser 的**域名路由策略**拒绝（"domain rejected by via
			// routing policy"），15022 = 上游浏览器连不上目标站（ERR_CONNECTION_REFUSED）：
			// 两者都是域名/边缘级判定，同一 URL 的所有账号返回完全一致的报文，与账号
			// 健康无关。喂连败会让「连续抓几个 Google 文档」把整个 CN 池逐个降到出池
			// （5 次达阈）——这不是账号的问题，故与 ErrContentBlocked 同待遇：
			// 零动作（/v1/fetch 另有换域兜底，见 fetch.go）。
			if upstream.HasCodeMarker(body, "15021") || upstream.HasCodeMarker(body, "15022") {
				return
			}
			h.cfg.Pool.NoteFailures(uid)
		}
	}
	// 命名返回值恒 false：只有 11140 风控分支会显式 return true。
	return false
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	// 序列化失败必须报 500（issue B11）：此前 `raw, _ :=` 吞掉错误后照样
	// WriteHeader(200) 再写 0 字节 —— 客户端拿到"200 空响应"，既不能解析也不知道
	// 服务端出错。状态码要在 marshal **成功之后**才写。
	raw, err := json.Marshal(v)
	if err != nil {
		log.Printf("ERR: [server] writeJSON marshal 失败: %v", err)
		http.Error(w, `{"error":{"message":"internal error: response encode failed","type":"server_error"}}`,
			http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// upstreamBaseForRealm 返回该域的上游 chat base —— 只用于错误文案与提示，不参与路由
// （真实 base 由 upstream.Client 按账号 realm 决定，见 client.go ChatBaseCN / defaultGlobalBase）。
func (h *Handler) upstreamBaseForRealm(realm string) string {
	// 必须读配置（报告 #7）：写死官方地址时，配了 cn.chat_base / global.chat_base
	// 自建上游的部署，`upstream_unreachable` 与 503 hint 里给出的地址是错的 ——
	// 用户照着排查会去 ping 一个根本没在用的域名。
	if u := h.cfg.Upstream; u != nil {
		if realm == "global" && u.ChatBaseGlobal != "" {
			return u.ChatBaseGlobal
		}
		if realm != "global" && u.ChatBaseCN != "" {
			return u.ChatBaseCN
		}
	}
	if realm == "global" {
		return "https://www.workbuddy.ai"
	}
	return "https://copilot.tencent.com"
}

// transportBrief 把传输层错误压成一句话（折叠空白 + 截断），用于 502 的 message。
// 不截断会把整条 URL/证书链/httptrace 全塞进客户端界面。
func transportBrief(err error) string {
	if err == nil {
		return ""
	}
	s := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

// briefBodyOr 把上游 body 压成一句话；空体返回 fallback（本地文案，不编造原文）。
func briefBodyOr(body, fallback string) string {
	if strings.TrimSpace(body) == "" {
		return fallback
	}
	if b := upstream.BriefError(body).Brief; b != "" {
		return b
	}
	return fallback
}

// writeOpenAIErrorFull 同 writeOpenAIErrorHint，另把上游结构化信息（code /
// requestId / 本地化文案）作为并列字段透出——message 保持一句人话，客户端既能显示
// 也能编程取字段，谁都不必再解析一串转义 JSON。
// writeUpstreamBusyError 6020/6021 渠道排队错误出口。
//
// 未提交响应头：标准 429 JSON + Retry-After（调用点已设置），客户端按 OpenAI
// 限流语义退避重试，语义最干净。
//
// 已提交响应头（head keepalive 注释帧已经写出 200）：只能在协议内写 error 帧，
// 但必须把「可重试」说清楚——ZCode 等客户端只认 HTTP 状态码或已知业务码，
// 不认识网关自造的 upstream_busy，会把整轮对话判死（retryable=false）。故帧内用
// OpenAI 限流口径 type/code=rate_limit_error，并附 statusCode=429 与 retry_after
// 秒数；上游原文仍在 message 里原样透传，gateway_hint 保留排队位置等信息。
func writeUpstreamBusyError(w http.ResponseWriter, retryAfterSec int, msg, hint string, br *upstream.ErrorBrief) {
	if k, ok := w.(*sseCommitWriter); ok && k.Committed() {
		extra := map[string]any{"statusCode": http.StatusTooManyRequests}
		if retryAfterSec > 0 {
			extra["retry_after"] = retryAfterSec
		}
		if br != nil {
			if br.Code != "" {
				extra["upstream_code"] = br.Code
			}
			if br.RequestID != "" {
				extra["upstream_request_id"] = br.RequestID
			}
		}
		k.writeErrorFrameExtra(http.StatusTooManyRequests, "rate_limit_error", "rate_limit_error", msg, hint, extra)
		return
	}
	writeOpenAIErrorFull(w, http.StatusTooManyRequests, "upstream_busy", msg, hint, br)
}

// writeOpenAIQuotaError 网关自己的「额度用完」语义（#305 的窗口百分比停车）。
//
// 与 writeModelQuotaError 的区别：那个透出上游业务码（6004/6000 的原文），这个是
// **我们自己的**预防性停车 —— 上游根本没回过 6004，冒充它会让客户端按上游码判断
// 「等到重置就好」，而真实原因是免费窗口快用完了。type/code 都给 insufficient_quota，
// 客户端（OpenAI SDK 等）据此走额度分支而不是普通 api_error。
func writeOpenAIQuotaError(w http.ResponseWriter, msg, hint string, br *upstream.ErrorBrief, extra map[string]any) {
	if k, ok := w.(*sseCommitWriter); ok && k.Committed() {
		k.writeErrorFrame(http.StatusTooManyRequests, "insufficient_quota", "insufficient_quota", msg, hint)
		return
	}
	errObj := map[string]any{
		"message": msg,
		"type":    "insufficient_quota",
		"code":    "insufficient_quota",
	}
	if hint != "" {
		errObj["gateway_hint"] = hint
	}
	for k, v := range extra {
		errObj[k] = v
	}
	if br != nil {
		if br.Code != "" {
			errObj["upstream_code"] = br.Code
		}
		if br.RequestID != "" {
			errObj["upstream_request_id"] = br.RequestID
		}
	}
	writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": errObj})
}

func writeOpenAIErrorFull(w http.ResponseWriter, status int, code, msg, hint string, br *upstream.ErrorBrief) {
	if k, ok := w.(*sseCommitWriter); ok && k.Committed() {
		k.writeErrorFrame(status, "api_error", code, msg, hint)
		return
	}
	errObj := map[string]any{
		"message": msg,
		"type":    "api_error",
		"code":    code,
	}
	if hint != "" {
		errObj["gateway_hint"] = hint
	}
	if br != nil {
		if br.Code != "" {
			errObj["upstream_code"] = br.Code
		}
		if br.RequestID != "" {
			errObj["upstream_request_id"] = br.RequestID
		}
		if br.Display != "" {
			errObj["upstream_display"] = br.Display
		}
		if br.Msg != "" {
			errObj["upstream_message"] = br.Msg
		}
	}
	writeJSON(w, status, map[string]any{"error": errObj})
}

func writeOpenAIError(w http.ResponseWriter, status int, code, msg string) {
	if k, ok := w.(*sseCommitWriter); ok && k.Committed() {
		k.writeErrorFrame(status, "api_error", code, msg, "")
		return
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "api_error",
			"code":    code,
		},
	})
}

// wafCooldownBase WAF 403 软冷却基数（建议 60s 起；抖动 ±25% 后落 [45s,75s]，
// 实际进入 CooldownSoftRate 后再按 softStreak 指数、封顶 soft_rate_max）。
// 与 SoftCooldown 分流的原因：WAF 403 是 IP/指纹维频控，信号比 429「账号级限流」轻
// （账号本身健康），但比 404 重（带粘性会连环）；60s 级的快速避让已足够让频控窗口
// 滑过。抖动复用 backoff.go jitterDur（单一来源）。
const wafCooldownBase = 60 * time.Second

// writeOpenAIErrorHint 同 writeOpenAIError，另在 error 对象上附加
// error.gateway_hint（hint 为空串时不带字段——未覆盖形态不编造）。
// message 仍是上游原文透传（hint 只做并列补充，绝不替换/包装 message）。
// writeOpenAIErrorHint 同 writeOpenAIError，另在 error 对象上附加 gateway_hint。
//
// extra 可选（最多一个）：长时间额度窗口的 retryable/reset_at 这类结构化字段。
// 用变参而不是再造一个函数，是为了不惊动三十多个既有调用点。
func writeOpenAIErrorHint(w http.ResponseWriter, status int, code, msg, hint string, extra ...map[string]any) {
	ex := firstErrorExtra(extra)
	if k, ok := w.(*sseCommitWriter); ok && k.Committed() {
		k.writeErrorFrameExtra(status, "api_error", code, msg, hint, ex)
		return
	}
	e := map[string]any{
		"message": msg,
		"type":    "api_error",
		"code":    code,
	}
	if hint != "" {
		e["gateway_hint"] = hint
	}
	mergeErrorExtra(e, ex)
	if len(e) == 3 { // 只有核心三字段时走原函数，保持字节级既有形态
		writeOpenAIError(w, status, code, msg)
		return
	}
	writeJSON(w, status, map[string]any{"error": e})
}

// firstErrorExtra 取 write*Error 的可选扩展字段（变参最多一个；多余参数忽略）。
func firstErrorExtra(extra []map[string]any) map[string]any {
	if len(extra) == 0 {
		return nil
	}
	return extra[0]
}

// mergeErrorExtra 把扩展字段并入 error 对象：同名键以既有字段为准（核心字段不可覆盖）。
func mergeErrorExtra(e, extra map[string]any) {
	for k, v := range extra {
		if _, exists := e[k]; !exists {
			e[k] = v
		}
	}
}

// hasImagePart 报告聊天请求体是否携带多模态 image_url part（OpenAI 兼容形态
// messages[].content[] {type:"image_url"}）。畸形/其他形态一律 false（hint 侧
// 宁缺勿滥：判不出带图就不给「模型不支持图片」指向）。
func hasImagePart(body []byte) bool {
	// content 用 any 解（BUG-1）：真实请求里 system 与历史轮次的 content 是**字符串**，
	// 而旧结构要求每条消息的 content 都是数组 —— json.Unmarshal 整体报错，函数直接
	// return false。于是只要会话里有一条纯文本消息（几乎全部带图请求都这样），
	// reqHasImage 恒 false，11133「模型不支持图片」的 hint 分支永远不触发。
	var peek struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &peek) != nil {
		return false
	}
	for _, m := range peek.Messages {
		// Text-only system/history messages use strings; tool-call messages
		// may use null. Neither should hide images in another message.
		var parts []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m.Content, &parts) != nil {
			continue
		}
		for _, p := range parts {
			if p.Type == "image_url" {
				return true
			}
		}
	}
	return false
}

// hintContext 组装 chatCompletions 的 gateway_hint 判定上下文：请求裸模型名 +
// 是否带图 + 模型目录 supports_images 声明（目录未收录 → ModelInCatalog=false，
// 不做「不支持」判定，防查不到误判）。仅错误路径调用（成功请求零开销）。
//
// 目录查询只读既有缓存快照（cachedModelsSnapshot），**不触发上游拉取**：错误路径
// 加一次 FetchModels 网络调用既拖慢错误响应、又污染上游调用语义（错误风暴时放大
// 请求量——与 WAF IP fail-fast 的「不放大请求量」哲学相悖）。缓存冷（最近 10min 未
// 拉过）→ ModelInCatalog=false，11133 退中性 hint（宁缺勿滥，不编造能力事实）。
func (h *Handler) hintContext(bareModel string, hasImage bool) upstream.HintContext {
	ctx := upstream.HintContext{Model: bareModel, HasImage: hasImage}
	if bareModel == "" {
		return ctx
	}
	for _, mi := range cachedModelsSnapshot() {
		if mi.ID == bareModel {
			ctx.ModelInCatalog = true
			ctx.ModelSupportsImages = mi.SupportsImages
			return ctx
		}
	}
	return ctx
}

// hintOf 末端错误透传的统一 hint 入口：kind + 上游原文 + 请求上下文 →
// gateway_hint 文案（upstream.GatewayHint 单一事实来源）。uerr 为 nil 时回落
// body 原文判定（防御路径）。transport 层错误（lastErr 非 *upstream.Error 且
// 上游没回 body）→ 无 hint（不编造）。
func (h *Handler) hintOf(kind upstream.ErrKind, body, bareModel string, hasImage bool, uerr *upstream.Error) string {
	msg := body
	if uerr != nil && uerr.Msg != "" {
		msg = uerr.Msg
	}
	return upstream.GatewayHint(kind, msg, h.hintContext(bareModel, hasImage))
}

// clampNToOne 把非流式请求的 n 钳到 1（BUG-03）。
//
// 网关的非流式聚合只支持单候选：Aggregate 把所有 choice 的 delta 拼进同一个
// content builder，n>1 时客户端会拿到多条候选首尾粘连的正文。钳掉比静默返回
// 错误数据诚实；流式路径逐帧透传，不受影响。
func clampNToOne(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var obj map[string]any
	if dec.Decode(&obj) != nil {
		return body
	}
	nv, ok := obj["n"]
	if !ok {
		return body
	}
	var n int64
	switch v := nv.(type) {
	case json.Number:
		n, _ = v.Int64()
	case float64:
		n = int64(v)
	default:
		return body
	}
	if n <= 1 {
		return body
	}
	obj["n"] = 1
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	log.Printf("WARN: [server] 非流式请求 n=%d：网关只支持单候选，已钳到 1（否则多条候选会被拼成一段正文）", n)
	return out
}

// isTransientModelBlock 报告模型级阻塞原因是否为「瞬时忙 / 限流」（可重试），
// 与确定性不可用（11102 无此模型 / 11158 等级不够）区分。
// maxRetryAfterSec Retry-After 上报上限（秒，10 分钟）。客户端普遍把该头当成
// 「睡多久」的指令（codebuddy CLI 直接 delayMs = retry-after×1000，不设上限），
// 把几十分钟的冷却原样报出去等于让客户端静默挂起；超过上限按上限报，到点重试
// 再拿一次 503 即可（只是选号失败，不打上游）。
const maxRetryAfterSec = 600

// poolBusyRetryAfterSec 全池在途占满时的 Retry-After（秒）。固定值：名额是随请求收尾
// 释放的，无法预估何时空出来；5s 与 upstream_busy 缺省口径一致，够一次对话收尾。
const poolBusyRetryAfterSec = 5

// onlyInFlightFull 本域账号只是「在途名额占满」，没有任何别的拦路成因。
// tried 不在判据里：本轮已试过的号同样是「正在忙」，不该把结论拉回 no_healthy_account。
func onlyInFlightFull(n pool.NoPick) bool {
	return n.InFlightFull > 0 && n.Healthy == 0 && n.Cooling == 0 && n.Paused == 0 &&
		n.Disabled == 0 && n.RulesBlocked == 0 && n.Reserve == 0 && n.Floor == 0
}

// modelBlockAllQuota 报告「全池该模型被挡」是否清一色是「用量配额」型：上游 6004/6000
// 明说用量已超出频率限制、将在某时刻重置。这类锁在重置前重试必然同样失败，客户端
// 该立刻报错（换模型 / 等额度），而不是像 14003 那样等着重试。
//
// 判据复用 upstream 既有分类：IsModelRateLimit 命中 6004/6000，IsModelBusy 只认
// 14003 —— 「是模型级限流、但不是瞬时繁忙」即用量配额。锁因不是上游原文（如本地
// 标记串）时不认，保持旧的兜底行为。
func modelBlockAllQuota(blk pool.ModelBlockStatus) bool {
	if !blk.Blocked || len(blk.Reasons) == 0 {
		return false
	}
	for _, r := range blk.Reasons {
		if !upstream.IsModelRateLimit(r) || upstream.IsModelBusy(r) {
			return false
		}
	}
	return true
}

// modelBlockAllWindowQuota 报告「全池该模型被挡」是否清一色是 pool.NoteModelQuota 提前
// 停的车（Reason 带 QuotaWindowReasonPrefix）。与 modelBlockAllQuota 分开是因为那个
// 函数认的是上游业务码原文；我们自己的停车没有上游 code，只能靠自己的前缀识别。
func modelBlockAllWindowQuota(blk pool.ModelBlockStatus) bool {
	if !blk.Blocked || len(blk.Reasons) == 0 {
		return false
	}
	for _, r := range blk.Reasons {
		if !strings.HasPrefix(r, pool.QuotaWindowReasonPrefix) {
			return false
		}
	}
	return true
}

// modelQuotaCode 返回锁因里的用量配额业务码：6000（「用量频率限制」，带换模型提示）
// 与 6004（「使用量已超出频率限制」）同族不同码，按原文区分。
// 两者都是 modelBlockAllQuota 认可的形态，识别不到时按 6004 兜底。
func modelQuotaCode(reason string) int {
	if upstream.HasCodeMarker(reason, "6000") {
		return 6000
	}
	return 6004
}

// quotaWindowNotRetryableAfter 窗口剩余超过该值才下发结构化字段：短窗口让客户端正常
// 退避就行，标 retryable:false 反而会让它放弃本可恢复的重试。
const quotaWindowNotRetryableAfter = 10 * time.Minute

// modelQuotaWindowFields 组装「长时间额度窗口」的结构化字段：reset_at 是最早解封时刻
// （Unix 秒，与上游 unavailable_pool 同口径）；notRetryable 时另带 retryable:false。
//
// Until 零值（上游没给重置时刻）或剩余不足 quotaWindowNotRetryableAfter 时返回 nil：
// 宁可让客户端按普通可重试处理，也不谎报一个它其实等得到的窗口。
func modelQuotaWindowFields(until time.Time, notRetryable bool) map[string]any {
	if until.IsZero() || time.Until(until) <= quotaWindowNotRetryableAfter {
		return nil
	}
	fields := map[string]any{"reset_at": until.Unix()}
	if notRetryable {
		fields["retryable"] = false
	}
	return fields
}

// writeModelQuotaError 全池该模型用量配额耗尽（6004/6000）专用响应：429 + 上游业务码。
// code 用**数字**是刻意的：客户端是按数字业务码判「能不能重试」的（codebuddy CLI
// 对 429 只重试 14003/6001/6002/6005/6006 这类瞬时速率码，6004 在黑名单外），
// 写成 "insufficient_quota" 字符串会让它既认不出配额也认不出业务码。
// type 仍标 insufficient_quota：OpenAI 口径里这就是「别重试，去等额度」。
func writeModelQuotaError(w http.ResponseWriter, code int, msg, hint string, br *upstream.ErrorBrief, extra map[string]any) {
	if k, ok := w.(*sseCommitWriter); ok && k.Committed() {
		k.writeErrorFrame(http.StatusTooManyRequests, "insufficient_quota", strconv.Itoa(code), msg, hint)
		return
	}
	e := map[string]any{
		"message": msg,
		"type":    "insufficient_quota",
		"code":    code,
	}
	if hint != "" {
		e["gateway_hint"] = hint
	}
	for k, v := range extra {
		e[k] = v
	}
	// 上游的结构化字段照带：客户端（和排障的人）要拿 request_id 找上游核对，
	// 只把它塞在 message 文本里等于丢了一半（此前 503 路径是带这些键的，
	// 配额分支不给就是一处静默的信息回退）。
	if br != nil {
		if br.Code != "" {
			e["upstream_code"] = br.Code
		}
		if br.RequestID != "" {
			e["upstream_request_id"] = br.RequestID
		}
		if br.Display != "" {
			e["upstream_display"] = br.Display
		}
		if br.Msg != "" {
			e["upstream_message"] = br.Msg
		}
	}
	writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": e})
}

func isTransientModelBlock(reason string) bool {
	r := strings.ToLower(reason)
	for _, m := range []string{"14003", "6004", "model busy", "model rate limit", "rate limit"} {
		if strings.Contains(r, m) {
			return true
		}
	}
	return false
}

// abnormalFinishReason 上游流式结束给出的「没跑完」标记（hub 423c771ce）：
// abort/aborted 之外，error / network_error 也不能落进 default 被记成 success。
func abnormalFinishReason(s string) bool {
	switch strings.TrimSpace(strings.ToLower(s)) {
	case "error", "abort", "aborted", "network_error":
		return true
	}
	return false
}

// 本地页面跨域读取（口径照上游 bridge/lib/cors.mjs）。
//
// 只对「本机页面」回发 Access-Control-*：file:// / app:// / null（Electron /
// 文件页）与 localhost / 127.0.0.1 / ::1。远端网页拿不到 CORS 头，浏览器就读
// 不到响应体；非浏览器客户端（curl / SDK / 后端）不带 Origin，本来不需要 CORS。
//
// 不引入 Access-Control-Allow-Origin: *：本网关只有一把管理员 API Key，通配
// 等于让任意网页借浏览器读到带密钥请求的响应。

// localOriginHosts 只认这三个主机名（含 https://localhost，与上游口径一致）。
var localOriginHosts = map[string]struct{}{
	"127.0.0.1": {},
	"localhost": {},
	"::1":       {},
}

// isLocalOrigin 判断 Origin 是否来自本机页面。
//
// authRequired = 网关配了 API Key。没配时（默认配置就是空）浏览器无法区分「本机
// 文件页」与别人的沙箱 iframe——两者 Origin 都是 "null"，file:// / app:// 同理，
// 于是回 CORS 头等于让任意网页读一个不鉴权的网关。这几种来源只在启用鉴权后放行。
func isLocalOrigin(origin string, authRequired bool) bool {
	if origin == "" {
		return false
	}
	// 浏览器对 file:// 页面发 Origin: null；Electron 渲染进程用 file:// / app://。
	if origin == "null" || strings.HasPrefix(origin, "file://") || strings.HasPrefix(origin, "app://") {
		return authRequired
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	_, ok := localOriginHosts[u.Hostname()] // Hostname() 会去掉 IPv6 的方括号
	return ok
}

// applyCORS 在响应头上写跨域许可；非本地来源不写任何头并返回 false。
// 必须在 WriteHeader 之前调用（ServeHTTP 里就是第一件事）。
//
// Allow-Headers 在 Authorization / Content-Type / X-Api-Key 之外带上
// Anthropic-Version / Anthropic-Beta：withAnthropicAuth 正是靠 anthropic-version
// 头识别 Anthropic 客户端（messages.go），预检不放行它，浏览器里的 Anthropic
// 客户端会在预检阶段就被挡掉。
// anthropic-dangerous-direct-browser-access 是 Anthropic 浏览器 SDK 的开关头，
// 不放行它 SDK 自己就拒绝发请求（与服务端鉴权无关）。
func applyCORS(h http.Header, origin string, authRequired bool) bool {
	if !isLocalOrigin(origin, authRequired) {
		return false
	}
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Api-Key, Anthropic-Version, Anthropic-Beta, anthropic-dangerous-direct-browser-access")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Max-Age", "600")
	h.Add("Vary", "Origin") // 响应随 Origin 变化，避免被共享缓存串用
	return true
}
