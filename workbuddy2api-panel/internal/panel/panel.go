// Package panel 内嵌式 Web 管理面板：账号池总览、单号运维（解冻/禁用/签到/
// 刷新余额/移除）、浏览器内 OAuth 添加账号（免重启热加载进池）、手动批量
// 签到/保活，以及运行日志环形缓冲（镜像 log 包与 chat 表格日志）。
//
// 设计约束：
//   - 前端 go:embed 单文件（index.html），无任何外部构建依赖，与二进制同体部署；
//   - 鉴权复用网关 api_key（Bearer），与 /v1/* 同一口径；api_key 为空 = 不鉴权
//     （仅本机/私网使用）。面板 HTML 本身无秘密，可匿名加载，密钥只发给 /panel/api/*；
//   - 不改写既有池语义：所有运维操作落到 pool 已有入口（Revive/Disable/Remove...），
//     添加账号走 auth.SaveAtomic + pool.Add，重启后与 auths/ 目录天然对齐。
package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/balance"
	"github.com/linguo2625469/workbuddy2api-panel/internal/credithist"
	"github.com/linguo2625469/workbuddy2api-panel/internal/httpauth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/proxypool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/quotascan"
	"github.com/linguo2625469/workbuddy2api-panel/internal/ratelimit"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/taskhist"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"github.com/linguo2625469/workbuddy2api-panel/internal/usage"
)

// Config 面板依赖（main 装配注入）。
type Config struct {
	Pool     *pool.Pool
	Upstream *upstream.Client
	// ProxyPool 号池出口（可选）。非 nil 时「加号」登录本身也走代理，并在账号
	// 落盘后钉成该号的固定绑定（features.login_bind_proxy，缺省开）。
	ProxyPool *proxypool.Manager
	Scheduler *scheduler.Scheduler // 手动触发签到/保活；nil 时对应接口返回 501
	AuthDir   string               // OAuth 登录完成后凭证落盘目录
	APIKey    string               // 空 = 不鉴权（与主服务同语义）；与 Live 同时给出时 Live 优先
	// AdminAPIKey 面板专用门禁（admin_api_key）。**与下游客户端那把 api_key 分开**：
	// 此前面板只认 api_key，于是「发给下游 Agent 的 key」等同于「全池管理员」——
	// 任一客户端都能导出全池 refresh token、改写整份配置、删号停号。
	//
	// 语义：
	//   - 配了 → /panel/* 全部要求这把 key；
	//   - 没配 → 读接口回落到 api_key（保持既有部署可用），但**敏感接口一律 403**：
	//     导出凭据、读写配置、导入、OAuth 登录、账号增删停改、以及任何上游写动作。
	//     启动日志会打一条 WARN 提示补上 admin_api_key。
	AdminAPIKey string
	RedisMode   string // "upstash" / "noop"，仅观测透出
	Version     string // 面板版本号（展示用）

	// CreditHistory 积分历史账本（只读展示；写入由 upstream 的余额观察者完成）。
	// nil 时接口返回空列表，不影响其它功能。（qcgzxw `826aaded`）
	CreditHistory *credithist.Ledger

	// Live 运行期可变配置（在线改配置立即生效）。
	Live *livecfg.Holder

	// ConfigPath config.json 路径与加载器（配置页读写用）。
	// LoadConfig 返回解析后的配置对象（前端展示/校验用，具体类型由 main 注入的闭包决定）；
	// nil 时配置页返回 501。
	ConfigPath string
	LoadConfig func() (any, error)

	// GrowthConcurrency 排程成长队列的账号间并发（schedule.growth_concurrency，
	// 缺省 1，上限 4）。与面板「执行队列」按钮同一个并发语义：调高更快，代价是
	// 上游风控暴露面。0 当作 1。
	GrowthConcurrency int
	// SaveConfig 校验并落盘配置，返回需要重启才能生效的字段列表；随后由 main 注入的
	// ApplyConfig 闭包完成热生效（池参数/排程/密钥/脱敏）。error 时配置不写盘。
	SaveConfig func(raw []byte) (restartRequired []string, err error)

	// StickyCount 返回粘性会话绑定数；nil 时报告 0。
	StickyCount func() int

	// Tasks 任务历史读取源（见 internal/taskhist）；nil 时 /panel/api/tasks 返回 501。
	// 只读：写入在 scheduler，面板只管展示。
	Tasks *taskhist.Store

	// 主动配额扫描（见 internal/quotascan）：全部可为零值，视图随之降级。
	QuotaScan                *quotascan.Recorder
	RunQuotaScan             func() int
	QuotaScanEnabled         func() bool
	QuotaScanIntervalMinutes int
	QuotaScanBatch           int

	// RescueToday 今日各类救援次数（narration/toolonly/starved）；nil 时不上报。
	// 用来把「今天怎么突然多花了钱」变成面板上一眼能看到的数（issue #273）。
	RescueToday func() map[string]int

	// ReleaseRestriction 立即解除 11140 风控连坐的域级暂停（见 server/restrict.go）；
	// nil 时该接口返回 501。返回「域 → 原本剩余时长」，空 map = 本来就没暂停。
	ReleaseRestriction func() map[string]string

	// Usage 逐请求用量记录器（nil = 用量接口返回 501）。
	Usage *usage.Recorder
	// RequestLog 请求指标与归档（nil = 对应接口返回 501）。
	RequestLog *reqlog.Recorder

	// InstanceIDPath 实例标识文件路径（W6-H-02）。空 = <ConfigPath 同目录>/data/instance_id，
	// 与 Android 壳的 files/gateway/data/instance_id 同一个文件；两者都空则接口 500。
	InstanceIDPath string

	// ProbeFile 模型输出上限探测结果文件（scripts/probe_max_tokens.py --panel-out
	// 写入；空或文件不存在 = model_probes 端点返回空集，面板不显示任何实测标注）。
	// 只读展示：网关不解析、不依赖其内容做任何路由/出站决策。
	ProbeFile string

	// SkipFile 任务跳过名单落盘路径（v1.22.0，默认 <state 同目录>/task_skip.json）。
	// 记 attempt 开关与"反复执行仍无进展"的 (账号,任务码)；空 = 只存内存（不落盘）。
	SkipFile string
	// Balance 余额趋势采样记录器（nil = 该视图返回 501）
	Balance *balance.Recorder
	// ModelFallback 模型降级路由表（读 live 快照，支持热更）。nil = 未配置。
	// 面板据它在限流提示里标注「已路由至 X」—— 否则用户看到「v4.1 限流」
	// 会以为服务断了，实际请求已被自动改道到等价模型继续服务。
	ModelFallback func() map[string]string
	// ModelLimits 模型限流映射 tracker（internal/ratelimit 的唯一实例，与网关共用）。
	// nil = 未启用：页面回 503「模型限流映射未启用」，请求路径不做本地判定。
	ModelLimits *ratelimit.Tracker
}

// Panel 管理面板 handler。挂载方式：外层 mux Handle("/panel/", panel)，
// 本 mux 的 pattern 均带 /panel 前缀（外层不做前缀剥离）。
type Panel struct {
	cfg     Config
	mux     *http.ServeMux
	started time.Time
	logs    *Ring
	// quotaScanRun 手动触发的运行态（见 quotascan.go）。
	qsRun quotaScanRunState

	// growthConc 排程成长队列的账号间并发（schedule.growth_concurrency 热改）。
	// atomic 而非 cfg 字段：面板保存配置后立刻生效，不用重启；0 = 回落 1。
	growthConc atomic.Int64

	// convMu/convCache* 对话归集的短 TTL 缓存（usage_conversations.go 同款用途）：
	// 归集要读整个归档（上限 100MB），面板却是秒级轮询；没有缓存等于每轮都读一遍。
	// 键含窗口与 limit，TTL 见 convCacheTTL。
	convMu       sync.Mutex
	convCacheKey string
	convCacheAt  time.Time
	convCache    *reqlog.ConversationReport

	// jobMu/taskJobs 账号级后台任务作业记录（taskjobs.go）：每账号一条最新作业，
	// 落盘到 state 同目录。nil = 未启动（测试/嵌入用法），所有 hook 自动跳过。
	jobMu    sync.Mutex
	taskJobs *jobStore

	// —— 账号目录热重载（reload.go）——
	// reloadMu 同时守护「重载扫描/对齐」与「登录/导入/新增 Key 的落盘+入池」两条路径，
	// 让它们互斥：重载刚扫完还没 upsert 完时插进来的 Add，可能被同一轮的删除判据当成
	// 「文件不存在」而抹掉。锁序固定 proxyAccountMu → reloadMu → pool.mu。
	reloadMu            sync.Mutex
	reloadMissing       map[string]int // uid → 连续缺席轮数（达 confirm 才删）
	reloadInterval      time.Duration  // 轮询间隔（0 = 关闭轮询，手动接口仍可用）
	reloadDeleteConfirm int            // 删除需连续确认的轮数
	reloadLastAt        time.Time
	reloadLast          ReloadResult
	reloadFingerprint   string // 上次成功重载后的目录内容指纹

	// idxOnce/idxBody/idxETag 版本化 index.html 的实例级缓存（review #24）：
	// 此前是包级单例，进程内构造第二个 Panel（测试/嵌入/多实例）会拿到第一个
	// Panel 的版本串与 ETag，导致 app.js?v= 与响应体错配。
	idxOnce sync.Once
	idxBody []byte
	idxETag string

	// logins 进行中的 OAuth 设备授权会话（state → 会话信息）。
	// poll 成功或超时（loginTTL）后剔除；另有 loginMaxSessions 硬上限（W2-LG-01），
	// 反复 POST /login/start 不会再无界堆积。
	loginMu sync.Mutex
	// 注意必须是**指针** map：loginSession 带可变字段（consumed），值类型 map 里
	// 取出来的是副本，改副本不会回写 —— 防重入标记会永远失效（review H1）。
	logins map[string]loginSession

	// softRateMu/softRateUntil 上游软限流（429）的账号级冷却截止：撞过一次就记下来，
	// 同一轮里后续任务动作直接快失败，不每个动作都再睡一遍 —— 一轮全量任务有几十个
	// 动作，逐个睡会让后台作业卡住几十分钟，还占着 taskLocks 把手动触发一起堵死。
	softRateMu    sync.Mutex
	softRateUntil map[string]time.Time

	// taskMu/taskLocks 一键完成任务的 per-account 互斥：同一账号的任务动作
	// （单任务 / 全量）同时只允许一条在跑。重复点击直接返回 409"仍在执行"，
	// 而不是并发跑两遍浪费上游请求（动作虽幂等，expert 系每遍含 8 次真实对话）。
	// 不同账号之间不互斥（并行照旧）。TryLock 语义，锁条目常驻（账号数有界）。
	taskMu    sync.Mutex
	taskLocks map[string]*sync.Mutex

	// 任务中心执行队列（taskcenter.go）。
	queueOnce sync.Once
	q         *queueState

	// 任务跳过名单（taskgate.go）：attempt 开关 + 反复无效的 (账号,任务码) 跳过。
	skipOnce sync.Once
	skip     *skipStore

	// campaignMu 活动查询与领奖同一时刻只跑一轮（campaign.go）。
	campaignMu sync.Mutex
	// configWriteMu 串行化「读配置 → 改一项 → 写回」的读改写（W2-MD-01）。
	// model_effort / model_hidden 都是这个形状：并发两次设置（两个标签页、连点、
	// 后台也在写）时后写者覆盖前者，用户另一项设置静默丢失。SaveConfig 的深合并
	// 只保护「未提交的兄弟键」，保护不了同一键的并发值。
	configWriteMu sync.Mutex
	// modelRuleMu 串行化规则批量挂载的「add + del」两步（W4F1-077）：并发请求
	// 交错会看到「只挂了一半」的中间态。
	modelRuleMu sync.Mutex
	// creditRefreshSem 领奖后异步刷余额的在飞上限（W2-AT-02）：每项领奖都会触发
	// 一次上游额度查询，批量领奖 + 上游变慢时 goroutine 线性堆积。满了就跳过本次
	// 刷新（下一次余额刷新/手动点「余额」会补上），绝不阻塞任务链。
	creditRefreshSem chan struct{}
	// campaignCacheMu/campaignCache 活动进度查询的短时缓存（campaign.go）。
	campaignCacheMu sync.Mutex
	campaignCache   campaignCacheEntry
	// taskLive 实时任务快照与「同一时刻只跑一轮」的闸门（tasklive.go）。
	// 挂在实例上而不是包级变量：缓存天然随面板实例走，测试之间也不会互相污染。
	taskLive liveCache

	// routeTable routes() 注册的全部路由（method + 模式），**注册顺序**。
	//
	// 为什么要有它（C-01 / W3-01）：敏感接口判定此前是「列举敏感路径」，漏一条就是
	// 静默放行，而 60 多条路由靠人眼对齐必然漏（实测漏了 12 条写接口）。有了这份
	// 表，判定与测试都能**遍历注册信息**，而不是维护第二份手写清单：
	//   - ServeHTTP 的判定改为「查表 → 默认敏感」，未登记路径同样敏感；
	//   - admin_key_test.go 遍历本表，断言「每条非 GET 都判敏感」。
	routeTable []panelRoute

	// bootstrapToken 管理员密钥自举的一次性令牌（W3-02）。
	// 只在进程内存里，用后置空；bootstrapMu 守护它对「读 + 置空」的并发。
	bootstrapToken string
	bootstrapMu    sync.Mutex

	// logExportSem 日志导出并发闸门（W3-14）：容量 1，抢不到直接 429。
	// 导出要把整区间现打包进临时文件，几个并发就能把磁盘与 IO 打满。
	logExportSem chan struct{}

	// instanceMu/instanceID 实例标识（instance.go）的进程内缓存与生成锁。
	// 缓存的是「已经读成功或写成功」的值；读失败不缓存，下一次重试。
	instanceMu sync.Mutex
	instanceID string
}

// panelRoute 一条已注册的面板路由。path 是注册模式原文（可能含 {uid} / {$}），
// 判定时用它查豁免表，路径匹配时按 Go 1.22 ServeMux 的段语义展开。
type panelRoute struct {
	method string
	path   string
}

// tryLockAccount 尝试锁定账号的任务执行；已在执行返回 false。
func (p *Panel) tryLockAccount(uid string) bool {
	p.taskMu.Lock()
	if p.taskLocks == nil {
		p.taskLocks = make(map[string]*sync.Mutex)
	}
	mu := p.taskLocks[uid]
	if mu == nil {
		mu = &sync.Mutex{}
		p.taskLocks[uid] = mu
	}
	p.taskMu.Unlock()
	return mu.TryLock()
}

// unlockAccount 释放账号任务锁（与 tryLockAccount 配对）。
func (p *Panel) unlockAccount(uid string) {
	p.taskMu.Lock()
	mu := p.taskLocks[uid]
	p.taskMu.Unlock()
	if mu != nil {
		mu.Unlock()
	}
}

// loginTTL 授权 URL 的最长有效期：超时的 state 直接回收，
// 防止"开了添加账号弹窗就走开"的会话永久滞留。
const loginTTL = 15 * time.Minute

// loginMaxSessions 同时在飞的登录会话上限（W2-LG-01）：每条都要打一次上游
// auth/state，且只在下次 start / poll 命中时才回收 —— 不设上限就是无界放大。
// 面板是单管理员使用，几十个并发弹窗已远超真实用量。
const loginMaxSessions = 64

// loginSession 进行中的 OAuth 会话：创建时刻 + realm（cn/global，用于落盘与端点切换）。
type loginSession struct {
	created time.Time
	realm   string // "cn" / "global"，缺省 cn
	// site 登录站点（cn/intl/workbuddy，对齐官方域表）。决定 poll 用哪套端点：
	// 国际域 codebuddy.ai 与 workbuddy.ai 同后端不同主机，混用会把请求打到非签发域。
	// 空 = 老会话/未指定，按 cn 处理（siteOrDefault 归一）。
	site string
	// proxyID 本次登录出站钉住的号池节点（空 = 直连）。登录开始时选一次、poll 的
	// 三个端点都用它，账号落盘后再写成该号的固定绑定（见 bindLoginProxy）：加号用的
	// 出口与之后做任务用的出口必须是同一条，否则「先在这条 IP 上注册、再换一条用」
	// 本身就是风控眼里的强关联信号，也查不出这号是哪个出口注册的。
	proxyID string
	// processing 该 state 正在落盘（含签到/余额校验等副作用）。前端每 3s 轮询，而成功
	// 分支的副作用可能耗时数秒：没有这个闸门，第二个并发 poll 会把整段流程再跑一遍。
	processing bool
	// lastMsg 上一次落日志的上游结果。前端每 3s 一轮、最长 loginTTL，逐轮记日志会
	// 把 15 分钟刷成 300 行，真正的一次性错误反被淹掉；只在结果变化时记一行。
	lastMsg string
}

// New 构建面板。
func New(cfg Config) *Panel {
	if cfg.RedisMode == "" {
		cfg.RedisMode = "noop"
	}
	p := &Panel{
		cfg:     cfg,
		mux:     http.NewServeMux(),
		started: time.Now(),
		logs:    NewRing(500),
		logins:  map[string]loginSession{},
		// 热重载的缺席计数表：nil map 上写会 panic（重载首轮就写）。
		reloadMissing:       map[string]int{},
		reloadDeleteConfirm: 2,
		// 容量 8：与余额刷新的上游 QPS 同量级（见 refreshCreditsAsync）。
		creditRefreshSem: make(chan struct{}, 8),
		// 容量 1：同一时刻只允许一个日志打包（W3-14）。
		logExportSem: make(chan struct{}, 1),
	}
	p.growthConc.Store(int64(cfg.GrowthConcurrency))
	// 自举令牌要在面板可服务之前就绪（adminkey.go）：否则首个请求撞上空令牌，
	// 引导入口会给出「令牌不可用」这种莫名其妙的结果。
	p.initBootstrapToken()
	p.routes()
	return p
}

// SetGrowthConcurrency 热改排程成长队列的并发（面板保存配置后调用；<=0 回落 1）。
func (p *Panel) SetGrowthConcurrency(n int) {
	if n <= 0 {
		n = 1
	}
	if n > 4 {
		n = 4
	}
	p.growthConc.Store(int64(n))
}

// Logs 返回日志环形缓冲（main 经 MultiWriter 镜像 log 与 chat 表格日志进来）。
// withLiveFlags 给模型条目补运行期标记（每次响应按 live 快照现算，不写进 60s
// 缓存：面板里切换「下游可见」或改思考档位策略后，同一缓存周期内也要立刻看到变化）。
//
//   - hidden：是否对下游暴露（models.hidden）；
//   - gateway_policy_enabled：思考档位策略是否开启（关闭时行内「网关档位」下拉置灰）；
//   - gateway_effort：按当前策略算出的**实际会注入的档位**——先按
//     model_defaults → 全局 default_effort 求目标档，再由模型真实支持的档位解析
//     （与出站 applyEffortPolicy 同一套 ResolveGatewayEffort，列表与注入不再漂移）。
//
// 返回浅拷贝切片，缓存条目本身不被改写——并发请求共享同一份缓存。
func (p *Panel) withLiveFlags(entries []map[string]any) []map[string]any {
	var hidden map[string]struct{}
	policy := upstream.EffortPolicy{}
	if p.cfg.Live != nil {
		s := p.cfg.Live.Load()
		hidden = s.HiddenModels
		policy = upstream.EffortPolicy{
			Enabled:        s.ThinkingEnabled,
			DefaultEffort:  s.ThinkingDefaultEffort,
			ClientPriority: s.ThinkingClientPriority,
			OverrideScope:  s.ThinkingOverrideScope,
			ModelDefaults:  s.ThinkingModelDefaults,
		}.Normalized()
	}
	out := make([]map[string]any, len(entries))
	for i, e := range entries {
		cp := make(map[string]any, len(e)+3)
		for k, v := range e {
			cp[k] = v
		}
		if id, ok := e["id"].(string); ok {
			_, hide := hidden[id]
			cp["hidden"] = hide
			cp["gateway_policy_enabled"] = policy.Enabled
			realm, bare, hasRealm := strings.Cut(id, ":")
			if !hasRealm {
				realm, bare = "", id
			}
			supported, _ := e["supported_efforts"].([]string)
			want := policy.DefaultEffortFor(realm, bare)
			if eff := upstream.ResolveGatewayEffort(want, supported); eff != "" {
				cp["gateway_effort"] = eff
			}
			// 目标档独立给出（即使解析不出实际档也保留）：前端拿它与 gateway_effort
			// 对比，判断「这个模型会降级吗」，进而给默认档下拉做聚合提示。
			if want != "" {
				cp["gateway_effort_wanted"] = want
			}
		}
		out[i] = cp
	}
	return out
}

func (p *Panel) Logs() *Ring { return p.logs }

// route 注册一条路由，并把它记进 routeTable（C-01）。
//
// 为什么不在每个 handler 上另外标注「是否敏感」：注释会漂移，而注册表不会 ——
// 只要注册了就一定进表，判定与测试都读同一份数据。pattern 用 Go 1.22 的
// "METHOD /path" 形态；没有方法前缀时按 GET 记（ServeMux 的默认语义）。
func (p *Panel) route(pattern string, h http.HandlerFunc) {
	method, path := http.MethodGet, pattern
	if i := strings.IndexByte(pattern, ' '); i > 0 {
		method = strings.ToUpper(strings.TrimSpace(pattern[:i]))
		path = strings.TrimSpace(pattern[i+1:])
	}
	p.routeTable = append(p.routeTable, panelRoute{method: method, path: path})
	p.mux.HandleFunc(pattern, h)
}

// matchRoute 在注册表里找同样 method 且路径匹配的路由。
//
// 只按**注册信息**匹配，不信任请求里的形态：ServeMux 自己还会做 301 归一
// （/panel → /panel/），那些请求在这里匹配不到，于是走「默认敏感」的兜底。
func (p *Panel) matchRoute(method, path string) (panelRoute, bool) {
	for _, rt := range p.routeTable {
		if rt.method == method && routePatternMatch(rt.path, path) {
			return rt, true
		}
	}
	return panelRoute{}, false
}

// routePatternMatch 按 ServeMux 的段语义匹配一条注册模式。
//
// {name} 匹配一个非空段；{$} 只匹配「路径到此为止」（即结尾多一个空段）。
// 面板没有用 {name...} 通配，出现了也按普通段处理 —— 宁可匹配不上（默认敏感）。
func routePatternMatch(pattern, path string) bool {
	ps := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	xs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(ps) != len(xs) {
		return false
	}
	for i, seg := range ps {
		if seg == "{$}" {
			return i == len(ps)-1 && xs[i] == ""
		}
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			if xs[i] == "" {
				return false
			}
			continue
		}
		if seg != xs[i] {
			return false
		}
	}
	return true
}

func (p *Panel) routes() {
	p.route("GET /panel/{$}", p.index)
	p.route("POST /panel/api/model_hidden", p.setModelHidden)
	p.route("POST /panel/api/model_effort", p.setModelEffort)
	p.route("GET /panel/theme.js", p.themeScript)
	p.route("GET /panel/app.js", p.appScript)
	p.route("GET /panel/api/credit_history", p.creditHistory)
	// 实例身份探针（instance.go）：唯一免鉴权的 API，只回环、只回随机 id。
	p.route("GET /panel/api/instance", p.instanceInfo)
	p.route("GET /panel/api/overview", p.overview)
	p.route("GET /panel/api/logs", p.logsHandler)
	// 落盘日志按区间导出（zip）：事故复盘「把最近三天发我」不必登设备翻文件。
	p.route("GET /panel/api/logs/export", p.logsExportHandler)
	// 账号目录热重载（reload.go）：POST 手动对齐一次，GET 看上次结果。
	// 人工定性是否企业版（覆盖上游自动判定；落 auth 文件）。
	p.route("POST /panel/api/accounts/{uid}/enterprise", p.accountEnterpriseOverride)
	p.route("POST /panel/api/accounts/reload", p.reloadAccounts)
	p.route("GET /panel/api/accounts/reload", p.reloadStatus)
	// 错误观测：把日志环里的 WARN/ERR 按「账号 × 错误类型」聚合（见 errors.go）。
	// 与日志同源、零新增存储——原始日志里几十行同质 WARN，人眼抓不到真正重要的差异。
	p.route("GET /panel/api/model_limits", p.modelLimits)
	p.route("POST /panel/api/model_limits/policy", p.modelLimitsPolicy)
	p.route("POST /panel/api/model_limits/preview", p.modelLimitsPreview)
	p.route("POST /panel/api/model_limits/export", p.modelLimitsExport)
	p.route("GET /panel/api/error_summary", p.errorSummary)
	p.route("GET /panel/api/request_metrics", p.requestMetrics)
	p.route("GET /panel/api/request_logs", p.requestLogs)
	// 清空请求事件归档（issue #160）：日志留存归运营自己管，别只能等定期 prune。
	p.route("POST /panel/api/request_logs/clear", p.requestLogsClear)
	p.route("GET /panel/api/models", p.models)
	// 单模型测试：把一次最小对话钉在指定账号上（issue #334）。旁路观测，不动选号状态。
	p.route("POST /panel/api/models/test", p.modelTest)
	// (账号 × 模型) 手动开关：运维显式禁用某账号的某模型（永久语义，仅手动解）。
	// 与上游触发的临时冷却（6004/11102）正交，且手动优先。
	p.route("POST /panel/api/accounts/{uid}/model_toggle", p.modelToggle)
	// 模型规则（面板「模型规则」页）：一批模型的黑/白名单，挂到账号上即刻影响选号。
	// 与 model_toggle 的手动单点开关并存，两者任一命中都会把该 (账号, 模型) 判为不可用。
	p.route("GET /panel/api/model_rules", p.modelRules)
	p.route("POST /panel/api/model_rules", p.modelRuleSave)
	p.route("POST /panel/api/model_rules/delete", p.modelRuleDelete)
	p.route("POST /panel/api/model_rules/apply", p.modelRuleApply)
	p.route("POST /panel/api/accounts/{uid}/model_rules", p.accountModelRules)
	// 手动关闭的模型清单（只读）：原生控制台/脚本据此显示当前开关状态，
	// 不必先 POST 一次才知道。
	p.route("GET /panel/api/accounts/{uid}/models_off", p.accountModelsOff)
	// 封禁账号探活：只读探测上游是否已解封，不 revive、不参与选号。
	p.route("POST /panel/api/accounts/{uid}/probe_ban", p.accountProbeBan)
	p.route("POST /panel/api/login/start", p.loginStart)
	p.route("GET /panel/api/login/poll", p.loginPoll)
	p.route("GET /panel/api/login/regions", p.loginRegions)
	p.route("POST /panel/api/import/cockpit", p.importCockpit)
	// 导出凭据：与导入同构，导出的文件可直接粘回「导入 JSON」页签（见 export.go）。
	p.route("GET /panel/api/export/accounts", p.exportAccounts)
	// 账号搬运的批次备份 / 回滚：导入前留原件快照，导错了能整批还原（transfer_backup.go）。
	p.route("GET /panel/api/accounts/transfer/backups", p.transferBackups)
	p.route("POST /panel/api/accounts/transfer/rollback", p.transferRollback)
	p.route("POST /panel/api/accounts/{uid}/revive", p.accountRevive)
	// 只解冷却（可选 {"model":"..."} 只解一个模型），不碰 disabled/paused/熔断（上游 #687）。
	p.route("POST /panel/api/accounts/{uid}/clear_cooldown", p.accountClearCooldown)
	p.route("POST /panel/api/accounts/{uid}/remark", p.accountRemark)
	// 账号分组标签（issue #159）：纯管理维度，落 state.json，供面板按组筛选与组内批量。
	p.route("POST /panel/api/accounts/{uid}/group", p.accountGroup)
	p.route("POST /panel/api/accounts/{uid}/disable", p.accountDisable)
	p.route("POST /panel/api/accounts/{uid}/pause", p.accountPause)
	p.route("POST /panel/api/accounts/{uid}/resume", p.accountResume)
	p.route("POST /panel/api/accounts/{uid}/checkin", p.accountCheckin)
	p.route("POST /panel/api/accounts/{uid}/balance", p.accountBalance)
	p.route("POST /panel/api/accounts/{uid}/remove", p.accountRemove)
	p.route("GET /panel/api/accounts/{uid}/tasks", p.accountTasks)
	p.route("POST /panel/api/accounts/{uid}/tasks/accept", p.accountTaskAccept)
	p.route("POST /panel/api/accounts/{uid}/tasks/accept_all", p.taskAcceptAll)
	p.route("POST /panel/api/accounts/{uid}/tasks/claim", p.accountTaskClaim)
	p.route("POST /panel/api/accounts/{uid}/tasks/auto", p.accountTaskAuto)
	p.route("POST /panel/api/accounts/{uid}/tasks/auto_all", p.accountTaskAutoAll)
	// 跳过名单 / 尝试型任务开关。任务中心界面已下线，但这个开关仍被 autotask 的
	// 三个入口（单任务、全部、accept_all）读取：不注册路由时 setAllowAttempt /
	// skipClear 永远调不到，attemptAllowed() 恒 false，尝试型任务被永久锁死，
	// 而 409 文案还指向一个不存在的界面。保留为纯 API 入口（可用 curl 开）。
	p.route("GET /panel/api/tasks/skip", p.tasksSkipState)
	// 账号级后台任务作业（上游 taskjobs.go 同路径）：最近一轮全账号 + 单账号最新。
	p.route("GET /panel/api/tasks/jobs", p.taskJobsList)
	p.route("GET /panel/api/quotascan", p.quotaScan)
	p.route("POST /panel/api/quotascan/run", p.quotaScanRun)
	p.route("GET /panel/api/accounts/{uid}/tasks/job", p.accountTaskJob)
	// 实时任务（tasklive.go）：直接向每个启用账号查一次任务表并按 TTL 缓存，供看板
	// 定时轮询。与 tasks/jobs（后台作业结果）、tasks/scan_all（手动扫描）互补 ——
	// 那两个都要有人先动一下，这里不需要。
	p.route("GET /panel/api/tasks/live", p.tasksLive)
	p.route("POST /panel/api/tasks/skip", p.tasksSkipState)
	// 任务中心/队列链路（issue ISSUE-15）：界面已下线，但四个 handler 一直存在且
	// 没注册路由 —— 等于整条链路是死代码，而调度器的成长排程又依赖其中的
	// RunGrowthQueueOnce。这里把 API 挂上（纯 curl 可用，不依赖 UI）。
	p.route("POST /panel/api/tasks/scan_all", p.tasksScanAll)
	p.route("POST /panel/api/tasks/run_queue", p.tasksRunQueue)
	p.route("POST /panel/api/tasks/claim_sweep", p.claimSweep)
	p.route("GET /panel/api/queue", p.tasksQueueStatus)
	p.route("GET /panel/api/school/vouchers", p.schoolVouchers)
	// 运营活动（星巴克等）：批量读进度 + 批量领已达标的奖励。
	// 只做「读 + 领」——任务本身要客户端真实会话，服务端侧伪造不计数。
	p.route("GET /panel/api/campaign", p.campaignStatus)
	p.route("POST /panel/api/campaign/claim", p.campaignClaim)
	p.route("POST /panel/api/checkin_all", p.checkinAll)
	p.route("POST /panel/api/travel_all", p.travelAll)
	p.route("POST /panel/api/accounts/{uid}/travel", p.accountTravel)
	p.route("POST /panel/api/activity_all", p.activityAll)
	p.route("POST /panel/api/keepalive_all", p.keepaliveAll)
	p.route("POST /panel/api/balance_all", p.balanceAll)
	p.route("GET /panel/api/packages", p.packages)
	p.route("GET /panel/api/balance_history", p.balanceHistory)
	p.route("POST /panel/api/accounts/add_apikey", p.addAPIKey)
	p.route("GET /panel/api/usage", p.usage)
	p.route("POST /panel/api/usage/save", p.usageSave)
	// 对话级积分归集：一次对话花了多少（只读，扫请求归档，受归档保留期限制）。
	p.route("GET /panel/api/usage/conversations", p.usageConversations)
	p.route("GET /panel/api/model_probes", p.modelProbes)
	p.route("GET /panel/api/config", p.getConfig)
	// 客户端接入：只生成「路径 + 片段」，不写盘（面板可能在容器里，碰不到客户端机器）。
	p.route("GET /panel/api/agent_config", p.agentConfig)
	p.route("POST /panel/api/config", p.saveConfig)
	// 管理员密钥自举（adminkey.go）：不在 panelSensitivePath 里 —— 它的用途恰恰是
	// 让「还没配 admin_api_key」的部署能把钥匙配进去，否则门锁上、钥匙锁在屋里。
	// 安全性由「只接受回环 + 已配过即关闭」保证，不靠这把门禁。
	p.route("POST /panel/api/admin_key", p.adminKeyBootstrap)
}

// ServeHTTP 统一入口：先写安全响应头再分发，保证页面、静态资源、API
// 与 401 错误响应全都带上（API 也可能在浏览器里被直接打开）。
func (p *Panel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	// 面板请求体硬上限。此前全仓没有 MaxBytesReader：task_codes 数组可以无限增长、
	// 账号导入能整份读进内存，而面板默认 api_key 为空时连凭证都不用带，等于给同网段
	// 任何人对本机内存做放大攻击。32MB 留给导入上传（超过即 413），纯 JSON 接口在
	// 解码前再用 limitJSONBody 收紧到 1MB。
	//
	// 注意 /v1/chat/completions 不在这里：那是 server 包的路由，无上限是有意设计
	// （长上下文请求本身就是大 body）。
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, panelMaxBodyBytes)
	}
	// 跨站写闸门（W3-03）：非 GET 先验同源与 Content-Type，再进鉴权。
	//
	// 为什么两道都要：`api_key` 为空是文档化的部署形态（此时没有任何凭据），
	// 任意网页都能用 `Content-Type: text/plain` + `mode:'no-cors'` 发一个**简单请求**
	// —— 浏览器不预检、不回读响应，但请求本身照发：清空账号池、停号、改配置。
	// 只挡 Origin 不够（老 WebView 不发 Origin 的情况要用 Referer / Sec-Fetch-Site 兜），
	// 只挡 Content-Type 也不够（表单编码同样是简单请求）。
	//
	// 放行原则（别把 curl 用户挡死）：不带 Origin/Referer/Sec-Fetch-Site 的请求
	// —— curl、脚本、移动端 —— 一律放行，它们本来就不携带浏览器自动凭证。
	if !panelPublicPath(r.URL.Path) && r.Method != http.MethodGet && r.Method != http.MethodHead {
		if msg := panelCrossSiteDenyReason(r); msg != "" {
			writeErr(w, http.StatusForbidden, msg)
			return
		}
		if msg := panelContentTypeDenyReason(r); msg != "" {
			writeErr(w, http.StatusUnsupportedMediaType, msg)
			return
		}
	}
	// 鉴权**默认拒绝**：除 panelPublicPath 里那几条（静态资源 + 实例探针）外，
	// 一切 /panel 请求先验 Bearer，再分发。
	//
	// 此前是 60 多条路由逐条包 withAuth —— 哪天新增一条忘了包，就是**静默匿名公开**：
	// 失效方向不安全，而且从代码上看不出来。收到这里之后，「未登记」的语义是 401
	// 而不是 404，也顺带不暴露路径是否存在。
	if !panelPublicPath(r.URL.Path) {
		key, dedicated := p.apiKey()
		switch {
		case key == "":
			// 空 key 的语义**不在这里自己判**（W5-04）：统一走 httpauth 的开关，
			// 否则两侧会分叉（server 按 require_api_key 拒绝非回环，面板却全放行）。
			// AllowEmptyKey()=true（默认）= 既有「没配 key 就不鉴权」；
			// false = 只放行回环（Android 内嵌形态的全部流量都是回环），
			// 反代/局域网直接 401 —— 判定只看 RemoteAddr，忽略 X-Forwarded-For。
			if !httpauth.AllowEmptyKey() && !httpauth.VerifyBearer(r, "") {
				writeErr(w, http.StatusUnauthorized,
					"api_key_required：未配置 api_key，当前只接受本机回环访问（请设置 api_key 或改为回环访问）")
				return
			}
		case !dedicated && p.isSensitiveRequest(r.Method, r.URL.Path):
			writeErr(w, http.StatusForbidden,
				"admin_key_required：该接口会导出凭据或改写状态，必须用独立的 admin_api_key；"+
					"当前面板仍在用下游 api_key 当门禁")
			return
		case !httpauth.VerifyBearer(r, key):
			writeErr(w, http.StatusUnauthorized, "invalid_api_key")
			return
		}
	}
	p.mux.ServeHTTP(w, r)
}

// 面板请求体上限：整体 32MB（导入上传），JSON 接口 1MB。
const (
	panelMaxBodyBytes = 32 << 20
	panelMaxJSONBytes = 1 << 20
)

// limitJSONBody 把纯 JSON 接口的请求体收紧到 1MB（解码前调用）。
func limitJSONBody(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, panelMaxJSONBytes)
	}
}

// panelCrossSiteDenyReason 非 GET 的同源校验（W3-03）。返回空串 = 放行。
//
// 判定顺序（浏览器一定会带其中至少一个）：
//  1. Origin：必须与 r.Host **完全一致**（含端口）—— 只比 host 名会让
//     http://127.0.0.1:其他端口 的本地页面通过；
//  2. 无 Origin 但有 Referer：取它的 host 与 r.Host 比；
//  3. 两者都无：看 Sec-Fetch-Site，same-origin / none 放行，其余拒绝
//     （拿不到任何可验证信号时，宁可拒绝浏览器发来的跨站写）；
//  4. 三个头都没有：放行（curl / 脚本 / 移动端原生请求）。
//
// 不用 X-Forwarded-* 判断：那是客户端可写的。反代若改写了 Host，面板应当只监听
// 回环（W6-H-03），此时浏览器发的 Origin 与 Host 自然一致。
func panelCrossSiteDenyReason(r *http.Request) string {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return "cross_site_rejected：Origin 无法解析（只接受同源请求）"
		}
		if !strings.EqualFold(u.Host, r.Host) {
			return "cross_site_rejected：跨站写请求被拒绝（Origin " + u.Host + " ≠ " + r.Host + "）"
		}
		return ""
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" {
			return "cross_site_rejected：Referer 无法解析（只接受同源请求）"
		}
		if !strings.EqualFold(u.Host, r.Host) {
			return "cross_site_rejected：跨站写请求被拒绝（Referer " + u.Host + " ≠ " + r.Host + "）"
		}
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
	case "", "same-origin", "none":
		// "" = 非浏览器客户端（curl/脚本）：没有浏览器自动附带的东西，放行。
		// none = 地址栏直达 / 书签，同源语义。
		return ""
	default:
		return "cross_site_rejected：缺少 Origin/Referer 且 Sec-Fetch-Site=" +
			r.Header.Get("Sec-Fetch-Site") + "，拒绝跨站写请求"
	}
}

// panelContentTypeDenyReason 非 GET 的 Content-Type 白名单（W3-03）。返回空串 = 放行。
//
// 只收三种：
//   - application/json：面板自己的 fetch 全走它；
//   - 空：无 body 的 POST（例如「暂停/恢复」这类纯路径动作），curl -X POST 也是这种；
//   - multipart/form-data：账号导入上传（import.go 的 FormData）。
//
// 明确拒绝 text/plain 与 application/x-www-form-urlencoded —— 它们与 multipart 一样
// 都是 CORS「简单请求」，能在不预检的情况下跨站发出；挡掉前两个最常见的形态，
// 再叠加同源校验，就不存在「网页直接写管理接口」的路径了。
//
// 唯一的例外见下方：**零长度 body** 的表单编码放行。原因是 Android 的
// HttpURLConnection 会给「没有 body 的 POST」自己补一个
// `Content-Type: application/x-www-form-urlencoded` —— OkHttp 的 HttpEngine 只要
// hasRequestBody() 为真就补默认类型，而 HttpURLConnectionImpl 对 POST 恒挂一个
// EMPTY_REQUEST_BODY，于是「没有 body」在线上被写成「表单编码的空 body」。
// 空 body 不携带任何字段，跨站表单能做的事和「没有 body 的 POST」完全一样，
// 同源闸门（Origin/Referer/Sec-Fetch-Site）照旧是前置条件；不放行这条，
// 只是把每一台原生客户端（签到 / 刷额度 / 一键完成）全部打成 415。
func panelContentTypeDenyReason(r *http.Request) string {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if ct == "" {
		return ""
	}
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	switch ct {
	case "application/json", "multipart/form-data":
		return ""
	}
	if ct == "application/x-www-form-urlencoded" && requestHasNoBody(r) {
		return ""
	}
	// 收到什么类型放在最前面：壳里的 toast 会把长文案截断，把真正有用的
	// 「到底收到的是哪个类型」留在可见区。
	return "unsupported_media_type：收到 " + ct +
		"（面板写接口只接受 application/json 或 multipart/form-data）"
}

// requestHasNoBody：请求确实没有任何字节的 body（Content-Length: 0 且非分块）。
// ContentLength == -1（分块或未知）一律算「有 body」，走严格判定。
func requestHasNoBody(r *http.Request) bool {
	if r.ContentLength != 0 {
		return false
	}
	return len(r.TransferEncoding) == 0
}

// withAuth 与 server 包同口径的 Bearer 鉴权（经 httpauth 常量时间比较）；
// api_key 为空时放行。密钥经 livecfg 快照读取：面板里改了 api_key，下一个请求
// 即用新值（无需重启）。
// panelPublicPath 免鉴权的路径：三个页面本体 + 一个只回环的实例身份探针。
//
// **一张写死的完整路径表**，不做前缀匹配 —— 避免「/panel/api 前缀一放开就全放开」
// 这类事故。表里除静态资源外只有 /panel/api/instance，它有独立的三条硬约束
// （只回环 / 只回随机 id / 不回显请求，见 instance.go），是因为壳必须在拿到任何
// 密钥之前就能调它。新增任何其它 API / 数据接口都必须走鉴权。
func panelPublicPath(p string) bool {
	switch p {
	case "/panel/", "/panel/theme.js", "/panel/app.js":
		return true
	case "/panel/api/instance":
		// 唯一的 API 例外（W6-H-02）：Android 壳要在**拿到任何密钥之前**确认
		// 「对面是本进程拉起的网关」，否则就只能凭「URL 是 127.0.0.1」把
		// admin key 注入一个占位进程的页面。它只回一个 32 hex 随机串、只接受
		// 回环（handler 自己判 RemoteAddr），不回显任何请求参数 —— 不构成
		// 「数据接口」。新增其它 API 仍然必须走鉴权。
		return true
	}
	return false
}

// apiKey 当前生效的**面板**密钥：优先 admin_api_key（Live 热值优先），没有则回落
// 网关 api_key（兼容既有部署）。返回的第二个值表示「面板有独立管理员密钥」。
func (p *Panel) apiKey() (key string, dedicated bool) {
	if p.cfg.Live != nil {
		snap := p.cfg.Live.Load()
		if k := snap.AdminAPIKey; k != "" {
			return k, true
		}
		if k := snap.APIKey; k != "" {
			return k, false
		}
		// 快照两个字段都空时回落到静态配置（W2-AU-02）：结构体的零值语义是
		// fail-open（key=="" 即不鉴权），任何一处构建 livecfg.Snapshot 漏填
		// APIKey 的改动都会让面板静默变成匿名可达。当前三处构建点都填了，
		// 但这条回落是「漏填也不会开门」的唯一保证。
	}
	if p.cfg.AdminAPIKey != "" {
		return p.cfg.AdminAPIKey, true
	}
	return p.cfg.APIKey, false
}

// panelReadOnlyExempt 只读观测接口的**显式豁免表**（C-01 / W3-01）。
//
// 方向是「默认敏感 + 列举豁免」，而不是此前的「列举敏感 + 默认放行」：后者漏一条
// 就是静默放行（实测漏了 12 条写接口：model_hidden / model_effort / model_rules* /
// request_logs/clear / *_all / usage/save，持客户端 key 即可改配置、删规则、清审计）。
//
// 入表条件（三条都满足才收）：
//   - GET：不改任何状态；
//   - 不导出凭据、不回显密钥、不触发上游动作；
//   - 不含个人可识别信息以外的运维秘密（uid/积分/用量这类只读观测可以）。
//
// 特别注意**不要**往里加：request_logs（含 client_ip / UA）、logs/export（整包审计）、
// credit_history、config、login/*、accounts/{uid}/* —— 它们要么是审计面、要么可写。
var panelReadOnlyExempt = map[string]struct{}{
	"GET /panel/api/overview":        {},
	"GET /panel/api/logs":            {},
	"GET /panel/api/models":          {},
	"GET /panel/api/usage":           {},
	"GET /panel/api/error_summary":   {},
	"GET /panel/api/request_metrics": {},
	"GET /panel/api/model_probes":    {},
	"GET /panel/api/packages":        {},
	"GET /panel/api/balance_history": {},
	"GET /panel/api/queue":           {},
	"GET /panel/api/tasks/live":      {},
	"GET /panel/api/school/vouchers": {},
	"GET /panel/api/campaign":        {},
}

// panelNonGetExempt 非 GET 的**唯一**豁免：管理员密钥自举入口。
//
// 它在「还没有 admin_api_key」时被调用，此时任何基于 admin key 的门禁都只会把
// 钥匙锁在屋里。它的安全性由 adminkey.go 的**一次性 bootstrap_token** 保证
// （W3-02），不靠这条门禁 —— 所以这里是白名单上唯一的非 GET 例外，改动必须
// 同时在 admin_key_test.go 的豁免清单里登记。
const panelNonGetExempt = "POST /panel/api/admin_key"

// panelSensitivePath 报告一个**已注册**路由是否敏感：没有独立 admin_api_key 时
// 敏感路由一律 403（只剩客户端 key 的部署也能看只读页）。
//
// 实现是纯豁免表查询 —— 默认 true。W3-21 顺手清掉了此前那个
// `strings.Count(...) >= 0` 的恒真子表达式。
func panelSensitivePath(method, path string) bool {
	if _, ok := panelReadOnlyExempt[method+" "+path]; ok {
		return false
	}
	if method+" "+path == panelNonGetExempt {
		return false
	}
	return true
}

// isSensitiveRequest 是 ServeHTTP 用的判定入口（C-01）：先查**注册表**，再查豁免表。
//
// 两步的意义：
//  1. 未登记的路径（404 / ServeMux 的 301 归一 / 将来新增但忘了登记）一律敏感，
//     不会因为「没匹配到规则」而落进放行分支；
//  2. 命中登记后按**注册时的 method + 模式**判，而不是请求里的原始 path ——
//     请求写 /panel/api/../api/export/accounts 这类花样匹配不上注册表，直接敏感。
func (p *Panel) isSensitiveRequest(method, path string) bool {
	if rt, ok := p.matchRoute(method, path); ok {
		return panelSensitivePath(rt.method, rt.path)
	}
	// 未登记：保守判敏感。GET 的静态资源在 panelPublicPath 已经放行，不走这里。
	return true
}

// expiringSoonWindow 返回调度器当前生效的快过期路由窗口；测试面板无调度器时返回 0。
func (p *Panel) expiringSoonWindow() time.Duration {
	if p.cfg.Scheduler == nil {
		return 0
	}
	return p.cfg.Scheduler.ExpiringSoonWindow()
}

// ---------------------------------------------------------------------------
// 只读接口
// ---------------------------------------------------------------------------

// overview 总览：池计数 + 每账号状态 + 面板元信息。
func (p *Panel) overview(w http.ResponseWriter, r *http.Request) {
	// 用 WithPaused 而不是 CountsDetailed：后者把暂停号并进 disabled（/status 的
	// 「不可用」口径），而概况卡片要分开展示（issue #125）。
	total, healthy, cooling, disabled, paused, inFlightFull := p.cfg.Pool.CountsDetailedWithPaused()
	sticky := 0
	if p.cfg.StickyCount != nil {
		sticky = p.cfg.StickyCount()
	}
	// 余额刷新是异步长任务：前端要知道「还在跑」才能正确轮询（报告 #21）。
	balanceRefreshing := p.cfg.Scheduler != nil && p.cfg.Scheduler.TaskRunning(scheduler.TaskBalance)
	authKey, panelDedicated := p.apiKey()
	writeJSON(w, http.StatusOK, map[string]any{
		"balance_refreshing": balanceRefreshing,
		"model_fallback":     p.modelFallbackTable(), // 面板标注「已路由至」
		"version":            p.cfg.Version,
		"uptime_sec":         int(time.Since(p.started).Seconds()),
		"auth_required":      authKey != "",
		// empty_key_only_loopback（W5-04）：空 key 且已开启「只放行回环」——
		// 前端据此显示红色横幅（反代/局域网会 401，用户得知道）。
		"empty_key_only_loopback": authKey == "" && !httpauth.AllowEmptyKey(),
		// at_rest_key（W5-03）：at-rest 密钥来源的**元数据**（不含密钥材料）。
		// 直接调 auth.AtRestKeySource()，与 /status 是同一个数据源，不重复实现判定。
		"at_rest_key": auth.AtRestKeySource(),
		// admin_key_set 面板是否已有独立的管理员密钥。前端据此显示「设置管理员密钥」
		// 横幅（adminkey.go 的自举入口只在 false 时可用）。
		"admin_key_set":   panelDedicated,
		"redis_mode":      p.cfg.RedisMode,
		"sticky_sessions": sticky,
		// 今日救援次数（issue #273）：每条救援都要多打一次上游、重付整段 prompt。
		"rescue_today":   p.rescueToday(),
		"total":          total,
		"healthy":        healthy,
		"cooling":        cooling,
		"disabled":       disabled,
		"paused":         paused,
		"in_flight_full": inFlightFull,
		"accounts":       p.cfg.Pool.List(),
		// model_locks 模型级限流全清单（哪些模型不能用、锁了几个号、还要锁多久）：
		// 与 accounts 的账号池视图互补，前端「模型锁池」表直接渲染。无锁时为 null。
		"model_locks": p.cfg.Pool.ModelLockView(),
	})
}

// rescueToday 今日各类救援次数；未接回调（或跨天归零后）为空对象。
func (p *Panel) rescueToday() map[string]int {
	if p.cfg.RescueToday == nil {
		return map[string]int{}
	}
	return p.cfg.RescueToday()
}

// 日志环分页参数（W3-15）。
//
// 前端 5 秒一轮拉全环（500 条 × 每频道），高 QPS 下每轮都是几百 KB 的 JSON
// 重新序列化 + 一次整表 innerHTML 重建。默认 200 条已远超一屏（面板只渲染可见
// 的一段），要更早的历史该用 logs/export 拿落盘文件。
const (
	logsDefaultLimit = 200
	logsMaxLimit     = 500
)

// logsHandler 返回日志环形缓冲快照（时间升序，含频道标记 chat/task/sys）。
//
// ?limit=N 取**最近** N 条（1..500，缺省 200）；total 是环内总条数，供前端显示
// 「已显示最近 N / 共 M 条」。
func (p *Panel) logsHandler(w http.ResponseWriter, r *http.Request) {
	limit := logsDefaultLimit
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, "limit 需为正整数")
			return
		}
		if n > logsMaxLimit {
			n = logsMaxLimit
		}
		limit = n
	}
	entries := p.logs.Snapshot()
	total := len(entries)
	if len(entries) > limit {
		// 环内是时间升序：截尾保留最新的一段。
		entries = entries[len(entries)-limit:]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"total":   total,
		"limit":   limit,
	})
}

// errorSummary 把日志环里的 WARN/ERR 按「账号 × 类型」聚合（见 errors.go）。
// 与日志同源、零新增存储：环里有几行就聚合几行。
func (p *Panel) errorSummary(w http.ResponseWriter, r *http.Request) {
	entries := p.logs.Snapshot()
	lines := make([]LogLine, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, LogLine{Text: e.Text, TS: e.TS})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rows":       AggregateErrors(lines),
		"scanned":    len(entries),
		"updated_at": time.Now().Format("15:04:05"),
	})
}

// requestMetrics 返回进程内请求指标、最近 100 条与归档状态。
func (p *Panel) requestMetrics(w http.ResponseWriter, r *http.Request) {
	if p.cfg.RequestLog == nil {
		writeErr(w, http.StatusNotImplemented, "request logger not available")
		return
	}
	writeJSON(w, http.StatusOK, p.cfg.RequestLog.Snapshot())
}

// requestLogs 从 JSONL 归档读取最近请求；limit 默认 200、最大 1000。
// 支持按 outcome/account/model/client_ip/user_agent 过滤（字符串字段为包含匹配）
// 与 from/to 时间区间（闭区间，unix 秒或 RFC3339）——面板「运行日志」的筛选框、
// 来源查询与「今天 / 自定义区间」都走这里。
func (p *Panel) requestLogs(w http.ResponseWriter, r *http.Request) {
	if p.cfg.RequestLog == nil {
		writeErr(w, http.StatusNotImplemented, "request logger not available")
		return
	}
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 1000 {
		limit = 1000
	}
	q := r.URL.Query()
	rows, err := p.cfg.RequestLog.ReadArchive(limit, reqlog.Filter{
		Outcome:   q.Get("outcome"),
		Account:   q.Get("account"),
		Model:     q.Get("model"),
		ClientIP:  q.Get("client_ip"),
		UserAgent: q.Get("user_agent"),
		From:      parseTimeParam(q.Get("from")),
		To:        parseTimeParam(q.Get("to")),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 空结果回 []（而不是 JSON null）：前端把 null 与"归档关闭"混在一起会走错分支，
	// 显示成不满足筛选条件的最近请求。
	if rows == nil {
		rows = []reqlog.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": rows, "limit": limit})
}

// requestLogsClear 清空归档目录里的请求事件文件（面板「清空归档」）。
// 只删 requests-*.jsonl，与定期 prune 同口径；目录里的其它文件不碰。
// 删除由归档写循环执行（它是文件句柄的唯一持有者），所以这一步是串行的、不会把
// 正在写的文件删成「已删除但仍在写」。
func (p *Panel) requestLogsClear(w http.ResponseWriter, r *http.Request) {
	if p.cfg.RequestLog == nil {
		writeErr(w, http.StatusNotImplemented, "request logger not available")
		return
	}
	res, err := p.cfg.RequestLog.Purge()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("panel: 清空请求事件归档，删除 %d 个文件（%d 字节）", res.Files, res.Bytes)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "files": res.Files, "bytes": res.Bytes})
}

// models 实时查询上游模型列表与 reasoning 实际档位（直连上游，不读路由层 1h 缓存）：
// 回答"该模型到底支持哪几档思考"。顺带刷新 client 的 effort 降级能力缓存。
// 与 /v1/models 同口径的双域输出：CN 域模型加 "cn:" 前缀、global 域加 "global:" 前缀
// （gateway 路由协议，前端显示的 id 就是调用时要填的完整 model 值）。
// 各域独立探测、独立容错：某域无可用账号则整域跳过；两域全空时才报错
// （有错误明细回 502，一个账号都没有回 503）。
func (p *Panel) models(w http.ResponseWriter, r *http.Request) {
	out := make([]map[string]any, 0)
	var fetchErrs []string
	// 账号等级闸门（modeltier.go）：默认把"池内每个号都用不了"的模型摘掉；
	// ?all=1 时保留并打 tier_denied 标记（面板上有个开关）。hiddenTier 供前端提示。
	showHidden := r.URL.Query().Get("all") == "1"
	hiddenTier := 0

	// CN 域：有可用 CN 账号才查（此前无条件 Pool.Pick()+FetchModels——选中 global
	// 账号时打 CN 端点必然失败，混合池表现为偶发 502，纯 global 池必炸）。
	var cnAcct, globalAcct *auth.Auth // 供下方模型繁忙度复用同一批账号
	if uids := p.cfg.Pool.AvailableUIDsForRealm("cn"); len(uids) > 0 {
		// 取凭证失败要回退到下一个 uid，并记录真实原因（bug B20）：
		// AvailableUIDsForRealm 与 AuthByUID 是两次独立加锁查询，若两次之间该账号
		// 被移除/SyncToDir 剔除，原先静默跳过该域 → 最终 503「没有可用账号」，
		// 而池里其实还有别的号，日志里也没有任何线索。
		acct := p.cfg.Pool.PickExistingAuth(uids)
		cnAcct = acct // 供下方模型繁忙度复用同一批账号（不额外选号）
		if acct == nil {
			fetchErrs = append(fetchErrs, fmt.Sprintf("cn: %d 个可用账号在查询间隙被移除", len(uids)))
		}
		if acct != nil {
			infos, err := p.cfg.Upstream.FetchModels(acct)
			if err != nil {
				fetchErrs = append(fetchErrs, "cn: "+err.Error())
			} else {
				for _, mi := range infos {
					if skip, tag := p.tierHidden(mi.ID, "cn", showHidden); skip {
						hiddenTier++ // 计数：前端据此提示「已按账号等级隐藏 N 个」
						continue
					} else if tag {
						e := panelModelEntry("cn", mi, mi.Efforts, mi.DefaultEffort, p.cfg.Upstream.HTTP)
						e["tier_denied"] = true
						out = append(out, e)
						continue
					}
					out = append(out, panelModelEntry("cn", mi, mi.Efforts, mi.DefaultEffort, p.cfg.Upstream.HTTP))
				}
			}
		}
	}

	// global 域：路由开关开且有可用 global 账号才查（独立目录端点，FetchGlobalModelInfos；
	// Upstream.GlobalEnabled 是探测侧同一道闸，与 main 装配的 config global.enabled 一致）。
	if p.cfg.Upstream.GlobalEnabled {
		if uids := p.cfg.Pool.AvailableUIDsForRealm("global"); len(uids) > 0 {
			// 同 CN 域：取凭证失败回退下一个 uid 并记录原因（bug B20）。
			gAcct := p.cfg.Pool.PickExistingAuth(uids)
			globalAcct = gAcct
			if gAcct == nil {
				fetchErrs = append(fetchErrs, fmt.Sprintf("global: %d 个可用账号在查询间隙被移除", len(uids)))
			}
			if acct := gAcct; acct != nil {
				infos := p.cfg.Upstream.FetchGlobalModelInfos(acct)
				if len(infos) == 0 {
					// 区分"探测在飞"与"真的空"（bug #18）：fetchGlobalModelsOnce 的
					// in-flight 去重对后来者返回 nil（设计上不打上游），此前一律写成
					// "上游未返回可用模型" —— 连点两次"刷新模型"就会拿到一句假错误。
					if p.cfg.Upstream.GlobalProbeInFlight() {
						fetchErrs = append(fetchErrs, "global: 目录探测进行中，请稍后重试")
					} else if names := p.cfg.Upstream.FetchGlobalModels(acct); len(names) > 0 {
						// 窄表形态（review #14）：目录只回了字符串数组，FetchGlobalModelInfos
						// 返回 nil 但名字是有的（/v1/models 也会列出裸条目）。此前一律报
						// 「上游未返回可用模型」，同一份目录面板报错、API 却有模型。
						efforts, defaults := p.cfg.Upstream.GlobalEffortSnapshot()
						for _, n := range names {
							if skip, _ := p.tierHidden(n, "global", showHidden); skip {
								hiddenTier++
								continue
							}
							out = append(out, panelModelEntry("global",
								upstream.ModelInfo{ID: n, Name: n}, efforts[n], defaults[n], p.cfg.Upstream.HTTP))
						}
					} else {
						fetchErrs = append(fetchErrs, "global: 上游未返回可用模型")
					}
				} else {
					efforts, defaults := p.cfg.Upstream.GlobalEffortSnapshot()
					for _, mi := range infos {
						if skip, tag := p.tierHidden(mi.ID, "global", showHidden); skip {
							hiddenTier++
							continue
						} else if tag {
							e := panelModelEntry("global", mi, efforts[mi.ID], defaults[mi.ID], p.cfg.Upstream.HTTP)
							e["tier_denied"] = true
							out = append(out, e)
							continue
						}
						out = append(out, panelModelEntry("global", mi, efforts[mi.ID], defaults[mi.ID], p.cfg.Upstream.HTTP))
					}
				}
			}
		}
	}

	// 出图模型：目录按 tag 把它们从**对话**列表剔掉了（/v1/models 同样单列），面板
	// 「模型与档位」也必须看得到——否则用户不知道有哪些能调。字段与对话模型同口径，
	// 另加 image_generation 标记（前端据此标「出图」）。视频不列：没有网关端点。
	//
	// 倍率：上游对图片模型**不报**倍率（全字段实测：v3 目录里 gpt-image-2.5-sunburst
	// 只有 id/name/tags，连 credits 键都没有；企业端点不列媒体模型），所以空倍率那一格
	// 用**我们自己账本里的实扣值**兜底（credit_by_model 的 credits/credit_samples）。
	// 实测 0.55 credit/张 vs 国内混元目录牌价 x5.00 —— 两个数都不是编的，来源不同故分列：
	// 说明：出图/生成类模型（目录里被 tag 剔出对话列表的那批）本仓未移植，
	// 因此这里不再有「补列 image_generation 模型」的循环 —— 早前移植时留下的空
	// for 与随之无人读取的 measured 映射已一并删除（review #5）。
	// 模型繁忙度（官方 /v2/chat/busy，只读观测，见 upstream/modelbusy.go）：与目录同一批
	// 账号查，附到对应域的行上。查不到就不填字段（不编造）；失败只并入 fetchErrs（目录本身
	// 已经拿到了，不该因为繁忙度查询失败把整个视图打成 502）。
	for realm, acct := range map[string]*auth.Auth{"cn": cnAcct, "global": globalAcct} {
		if acct == nil {
			continue
		}
		prefix := realm + ":"
		var ids []string
		for _, e := range out {
			if id, _ := e["id"].(string); strings.HasPrefix(id, prefix) {
				ids = append(ids, strings.TrimPrefix(id, prefix))
			}
		}
		if len(ids) == 0 {
			continue
		}
		levels, err := p.cfg.Upstream.ModelBusy(acct, ids)
		if err != nil {
			fetchErrs = append(fetchErrs, realm+" busy: "+err.Error())
			continue
		}
		for _, e := range out {
			if id, _ := e["id"].(string); strings.HasPrefix(id, prefix) {
				if lv := levels[strings.TrimPrefix(id, prefix)]; lv != "" {
					e["busy"] = lv
				}
			}
		}
	}

	// 付费变体（ModelRateLimitCap.paidId，见 upstream/clientpick.go）：客户端菜单把它们
	// 并进 freeId 那一行；面板这里再列一次是因为面板列表自己拼（不读 /v1/models），
	// 且这行要和其它行一样带繁忙度/倍率上下文（#310）。放在繁忙度之后：付费 id 不参与
	// /v2/chat/busy 观测（它本就不是菜单行，多送一个 id 只会换来一条无意义的失败）。
	for _, realm := range []string{"cn", "global"} {
		if realm == "global" && !p.cfg.Upstream.GlobalEnabled {
			continue
		}
		for _, mi := range p.cfg.Upstream.PaidVariantModels(realm) {
			if skip, _ := p.tierHidden(mi.ID, realm, showHidden); skip {
				continue
			}
			e := panelModelEntry(realm, mi, nil, "", nil)
			e["paid_variant_of"] = realm + ":" + mi.PaidVariantOf
			out = append(out, e)
		}
	}

	if len(out) == 0 {
		if len(fetchErrs) > 0 {
			writeErr(w, http.StatusBadGateway, "fetch models: "+strings.Join(fetchErrs, "; "))
			return
		}
		// 池里有号、只是每个号对这个域的所有模型都被 11158 学成 deny：此前落
		// 503「请先添加账号」，把人引去查账号（方向全错）。这不是服务不可用，
		// 是「你这批号用不了这些模型」，给 200 + 空列表 + 说明。
		if hiddenTier > 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":          true,
				"models":      p.withLiveFlags(out),
				"hidden_tier": hiddenTier,
				"note":        "所有模型都被账号等级闸门隐藏（上游 11158：当前账号类型不支持）；勾选「显示等级不支持的模型」可查看",
			})
			return
		}
		writeErr(w, http.StatusServiceUnavailable, "没有可用账号：请先在面板添加账号再查询")
		return
	}
	// 单域失败时也要把原因带回去（BUG-5）：此前 fetchErrs 只在 out 为空时才用，
	// CN 失败 / global 成功时 out 非空 → 直接 200，列表少了一半却没有任何提示，
	// 面板与 /v1/models 的差异无从解释。
	resp := map[string]any{"ok": true, "models": p.withLiveFlags(out), "hidden_tier": hiddenTier}
	if len(fetchErrs) > 0 {
		resp["errors"] = fetchErrs
		resp["note"] = "部分域查询失败（列表可能不完整）：" + strings.Join(fetchErrs, "；")
	}
	writeJSON(w, http.StatusOK, resp)
}

// panelModelEntry 构造单个模型条目（两域共用）：id 带 realm 前缀（调用值即显示值），
// context_length / max_output_tokens 走四级查找链，effort 档位按 realm 域取
// EffortListing（远端权威 ∪ 静态兜底表）——与 /v1/models 同一口径，两侧不再漂移。
// tierHidden 账号等级闸门判定（给 p.models 用）：
// 返回 (是否跳过, 是否需要打 tier_denied 标记)。
func (p *Panel) tierHidden(model, realm string, showHidden bool) (skip bool, tag bool) {
	if p.cfg.Pool == nil || !p.cfg.Pool.ModelDeniedForAllAccountsInRealm(model, realm) {
		return false, false
	}
	if showHidden {
		return false, true
	}
	return true, false
}

func panelModelEntry(realm string, mi upstream.ModelInfo, remoteEfforts []string, remoteDefault string, httpc *http.Client) map[string]any {
	entry := map[string]any{
		"id":   realm + ":" + mi.ID,
		"name": mi.Name,
		// 这两个字段稍后可能被 EffortListing 覆盖；**先不写**，避免 mi 侧为空时
		// 输出 `"supported_efforts": null`（报告 #14）—— /v1/models 是省略字段，
		// 同名字段两处形态要一致。
		"can_disable_thinking": mi.CanDisableThinking,
		"supports_reasoning":   mi.SupportsReasoning,
		"supports_images":      mi.SupportsImages,
		"credits":              mi.Credits,
		"description":          mi.Description,
		"tags":                 mi.Tags,
		"vendor":               mi.Vendor,
		"tier":                 mi.Tier,
		"is_default":           mi.IsDefault,
		"supports_tool_call":   mi.SupportsToolCall,
		"only_reasoning":       mi.OnlyReasoning,
		"reasoning_effort":     mi.ReasoningEffort,
		"reasoning_summary":    mi.ReasoningSummary,
	}
	// 限时优惠（modelPromotions）：credits 是牌价，promo_* 是当前生效折扣
	//（WorkBuddy 客户端显示的就是这个生效价）。前端据此显示「生效价+标签+划线牌价」。
	if mi.PromoFactor != nil {
		entry["promo_factor"] = *mi.PromoFactor
		entry["promo_credits"] = mi.PromoCredits
	}
	if mi.PromoLabel != "" {
		entry["promo_label"] = mi.PromoLabel
	}
	if mi.PromoNote != "" {
		entry["promo_note"] = mi.PromoNote
	}
	if mi.MaxAllowedSize > 0 {
		entry["max_allowed_size"] = mi.MaxAllowedSize
	}
	entry["context_length"] = upstream.ContextWindowListingV4(mi.ID, mi.ContextWindow, httpc)
	if mo, ok := upstream.MaxOutputTokensListingV4(mi.ID, mi.MaxTokens, httpc); ok {
		entry["max_output_tokens"] = mo
	}
	if efforts, def := upstream.EffortListing(realm, mi.ID, remoteEfforts, remoteDefault); efforts != nil {
		entry["supported_efforts"] = efforts
		if def != "" {
			entry["default_effort"] = def
		}
	} else {
		// 未命中静态表：有值才写，空值省略（与 /v1/models 同口径）
		if len(mi.Efforts) > 0 {
			entry["supported_efforts"] = mi.Efforts
		}
		if mi.DefaultEffort != "" {
			entry["default_effort"] = mi.DefaultEffort
		}
	}
	return entry
}

// modelProbes 返回模型输出上限的探测结果（scripts/probe_max_tokens.py --panel-out
// 写入的契约文件），供前端在「模型与档位」的实测列做风险标注。
//
// 设计边界：纯只读透传——文件缺失/未配置返回空集（面板退化为无标注，与历史行为
// 一致），网关自身不解析字段语义、不据此做任何路由或出站决策；上游改了限制后
// 重跑一次工具、下次查询即刷新，无需重启网关。
func (p *Panel) modelProbes(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"probes": map[string]json.RawMessage{}, "exists": false}
	if p.cfg.ProbeFile == "" {
		writeJSON(w, http.StatusOK, out)
		return
	}
	raw, err := os.ReadFile(p.cfg.ProbeFile)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, out)
			return
		}
		writeErr(w, http.StatusInternalServerError, "read probes: "+err.Error())
		return
	}
	var f struct {
		Version int                        `json:"version"`
		Probes  map[string]json.RawMessage `json:"probes"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		writeErr(w, http.StatusBadGateway, "parse probes: "+err.Error())
		return
	}
	if f.Probes == nil {
		f.Probes = map[string]json.RawMessage{}
	}
	out["probes"] = f.Probes
	out["exists"] = true
	if fi, err := os.Stat(p.cfg.ProbeFile); err == nil {
		out["updated_at"] = fi.ModTime().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------------------
// 账号运维
// ---------------------------------------------------------------------------

// accountRevive 手动复活：清禁用 + 冷却 + 熔断（运维口径无条件恢复）。
func (p *Panel) accountRevive(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	// 直接用 Revive 的返回值判存在（bug 14）：此前先 Status 再 Revive，两次独立
	// 加锁查询之间的窗口里账号被移走就会「404 之后又复活了一个不存在的号」，
	// 而且 Revive 的 bool 被丢弃，两处口径不一致。
	if !p.cfg.Pool.Revive(uid) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	log.Printf("panel: revive uid=%s（人工清除禁用/冷却/熔断）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountClearCooldown 只解冷却：body 可选 {"model":"glm-5.3"}，给了就只删该模型
// 的冷却条目；不给则清整个冷却域（账号级 until + 全部模型条目）。
//
// 与 accountRevive 的分工是刻意的：revive 是「无条件恢复」（含 disabled / paused /
// 熔断），本入口只碰冷却，解一个模型的 6004 不该把禁用号顺带放回池子。
func (p *Panel) accountClearCooldown(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if _, ok := p.cfg.Pool.Status(uid); !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req) // 空 body / 非法 JSON 按「清整个冷却域」处理
	}
	// 面板展示的模型名可能是 routeModel 形态（"global:xxx"），而 modelCooldowns
	// 的键是裸名（handler.applyErrorPolicy 写入前 SplitRealmPrefix 过）。
	_, model := upstream.SplitRealmPrefix(strings.TrimSpace(req.Model))
	p.cfg.Pool.ClearCooldown(uid, model)
	log.Printf("panel: clear_cooldown uid=%s model=%q（人工解冷却，不动禁用/暂停/熔断）", uid, model)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model": model})
}

// accountDisable 人工禁用（不再参与选号，需面板 revive 或重登恢复）。
func (p *Panel) accountDisable(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if _, ok := p.cfg.Pool.Status(uid); !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	// 可选 body {reason}：补录真实原因（历史禁用、按上游判定结果禁用等）。
	// 缺省沿用「面板手动禁用（管理员操作）」——原先把这句写死，任何来源的禁用
	// 在面板上都显示成管理员操作，运维分不清该不该点解冻。
	reason := ""
	if r.Body != nil {
		var reqBody struct {
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&reqBody); err == nil {
			reason = strings.TrimSpace(reqBody.Reason)
		}
	}
	if reason == "" {
		reason = "面板手动禁用（管理员操作）"
	}
	p.cfg.Pool.Disable(uid, reason)
	// W3-06：reason 来自请求体，原样进日志 = 可以用 \n 伪造整行日志（日志是排障与
	// 审计的唯一依据），也可以塞几十 MB 把单行撑爆。统一过 sanitizeLogText
	// （剥 \n/\r + Bearer 脱敏 + 8KB 上限）。
	log.Printf("panel: disable uid=%s（人工禁用：%s）", sanitizeLogText(uid), sanitizeLogText(reason))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountPause 暂停选号：账号退出选号候选，但**照常参与**签到 / 活跃上报 / 保活 /
// 余额刷新。与 disable 的区别：不写 reason、不清冷却域、不重置计数——账号是「临时
// 让位」而非「判死」，点「恢复选号」即可立刻回到池子（无需重登或解冻）。
func (p *Panel) accountPause(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if !p.cfg.Pool.Pause(uid) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	log.Printf("panel: pause uid=%s（暂停选号，保号任务照常）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountResume 解除暂停选号（幂等，对未暂停账号为空操作）。
func (p *Panel) accountResume(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if !p.cfg.Pool.Resume(uid) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	log.Printf("panel: resume uid=%s（恢复参与选号）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// accountCheckin 单号签到：DailyCheckin + 余额查询解冻（已签到等业务错误不阻塞余额刷新），
// 与 scheduler.RunCheckinNow 的单号语义一致。
func (p *Panel) accountCheckin(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	checkinMsg := ""
	checkinDone := false
	checkinSkipped := false // 无签到体系（global/企业）：不是失败，也不是"签到完成"（bug-13）
	// checkin_state 是「这次签到到底发生了什么」的权威答复，四态见 upstream.CheckinState：
	// checked（本次真签到、上游发了积分）/ already（今天早就签过、一个积分都没发）/
	// pending（上游处理中，可稍后重试）/ failed。前端据此出文案与配色 —— 只凭
	// checkin_done 会把 already 和 checked 说成同一句话。
	checkinState := ""
	checkinCredit, checkinCreditKnown := 0, false
	// 企业版无签到体系（上游 400 code 10001「企业账号不支持该操作」）：不发起该调用，
	// 端点退化为「刷新额度」——企业额度走 get-enterprise-user-usage 口径（见 upstream）。
	// 前端对企业号不渲染「签到」按钮；此处是 API 侧防御（外部脚本/旧缓存前端仍可能调用）。
	if a.IsGlobal() {
		// 国际版账号没有签到体系（bug-01）：daily-checkin 端点只存在于 CN 域，
		// 对 global 号打过去必然 404。调度器侧早有 D4 门控，面板单号入口漏了 ——
		// 同一个事实在两处口径不一致，用户看到的是"网关坏了"。
		checkinMsg = "国际版账号无签到体系（已跳过签到，仅刷新额度）"
		checkinSkipped = true
	} else if a.IsEnterprise() {
		checkinMsg = "企业账号无签到体系（已跳过签到，仅刷新额度）"
		checkinSkipped = true
	} else if a.IsAPIKey() {
		// 静态 API Key 账号没有个人身份（review #15）：DailyCheckin 必然被上游拒。
		// 其他入口都用 SupportsPersonalEndpoints()，这里补上同一判据 —— 前端已隐藏
		// 按钮，但外部脚本/旧缓存前端仍可能调这个端点。
		checkinMsg = "静态 API Key 账号无个人身份（已跳过签到，仅刷新额度）"
		checkinSkipped = true
	} else {
		// 回执四态：只凭 error 会把 already / checked 说成同一句（bug #13 的根因）。
		receipt, err := p.cfg.Upstream.CheckinReceipt(a)
		checkinState = string(receipt.State)
		checkinMsg = receipt.Msg
		if checkinMsg == "" && err != nil {
			checkinMsg = err.Error() // 其它业务错误照常回显，同时继续查余额
		}
		// 幂等拒绝（already）同样是「今日已签」，标记后按钮显示「已签」。
		if receipt.State == upstream.CheckinChecked || receipt.State == upstream.CheckinAlready {
			p.cfg.Pool.NoteCheckinDone(uid)
			checkinDone = true
		}
		// 积分只取上游这次真实发放的数：already 没发、失败更没发，都不能给数字。
		if receipt.State == upstream.CheckinChecked && receipt.CreditKnown {
			checkinCredit, checkinCreditKnown = receipt.Credit, true
		}
	}
	resp := map[string]any{"ok": true, "checkin_done": checkinDone, "checkin_state": checkinState}
	if checkinCreditKnown {
		resp["checkin_credit"] = checkinCredit
	}
	if checkinSkipped {
		resp["checkin_skipped"] = true // 前端据此显示"已跳过"而不是"签到完成/失败"
	}
	if a.IsEnterprise() {
		resp["enterprise"] = true
	}
	if a.IsGlobal() {
		resp["realm"] = "global"
	}
	if checkinMsg != "" {
		resp["checkin_message"] = checkinMsg
	}
	remain, total, expiring, earliestAt, earliestRemaining, err := p.cfg.Upstream.UserResourceDetailedWithExpiry(a, p.expiringSoonWindow())
	if err != nil {
		resp["balance_error"] = err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	p.cfg.Pool.ReenableIfCredits(uid, remain, total)
	p.cfg.Pool.SetCreditsDetailed(uid, remain, total, expiring, earliestAt, earliestRemaining)
	resp["credits"] = remain
	resp["credits_total"] = total
	log.Printf("panel: checkin uid=%s msg=%q credits=%d/%d", uid, checkinMsg, remain, total)
	writeJSON(w, http.StatusOK, resp)
}

// accountBalance 单号余额刷新：更新余额与到期快照，不触碰冷却状态。
func (p *Panel) accountBalance(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	remain, total, expiring, earliestAt, earliestRemaining, err := p.cfg.Upstream.UserResourceDetailedWithExpiry(a, p.expiringSoonWindow())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "user resource: "+err.Error())
		return
	}
	p.cfg.Pool.SetCreditsDetailed(uid, remain, total, expiring, earliestAt, earliestRemaining)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credits": remain, "credits_total": total})
}

// accountRemove 移除账号：**先删 auth 文件，成功后才出池**。
//
// 顺序反过来的话（旧实现），删除失败时账号已经从池里消失并落了盘，下次启动
// LoadDir 又把文件读回来 —— 账号「复活」成一个状态全空的新号（review P2-15）。
// 现在删除失败就地 500、池内条目原样保留，用户能看到真实原因。
func (p *Panel) accountRemove(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	// 删除必须与热重载的「扫描-对齐」轮次互斥（W2C4-01）：此前全程不持 reloadMu，
	// 与 reload.go 的扫描可交错 —— 扫描轮已读到该文件、删完之后才 upsert，账号会
	// 在内存里复活（页面出现幽灵号）；反向顺序还会把残留文件当新号再加一遍。
	// 锁序与 reload 一致：reloadMu → pool.mu（AuthByUID 已在锁外取好，见上）。
	p.reloadMu.Lock()
	defer p.reloadMu.Unlock()
	if a.FilePath != "" {
		if err := os.Remove(a.FilePath); err != nil && !os.IsNotExist(err) {
			log.Printf("panel: remove uid=%s 失败（auth 文件删不掉: %v）", uid, err)
			writeErr(w, http.StatusInternalServerError,
				"删除凭证文件失败，账号未移除（否则重启会被重新读回）: "+err.Error())
			return
		}
	}
	p.cfg.Pool.Remove(uid)
	log.Printf("panel: remove uid=%s（已删除凭证文件并出池）", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------------------
// 批量任务
// ---------------------------------------------------------------------------

// checkinAll 手动触发全量签到（异步执行，进度看日志区/账号状态变化）。
func (p *Panel) checkinAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	if !p.cfg.Scheduler.TryBeginTask(scheduler.TaskCheckin) {
		writeErr(w, http.StatusConflict, "上一轮全量签到仍在执行（同一任务族不允许并发两轮），请等它结束")
		return
	}
	go func() {
		defer p.cfg.Scheduler.EndTask(scheduler.TaskCheckin)
		// panic 兜底（bug P0-1）：这些 goroutine 不是 net/http 起的，Go 不会替它们
		// recover —— 任务链里全是弱类型解析上游响应，一次 panic 死的是整个网关进程
		// （在途请求与未落盘状态一起没）。LIFO 下先 recover 再 EndTask，与 balanceAll 一致。
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panel: 全量签到 panic: %v", rec)
			}
		}()
		p.cfg.Scheduler.RunCheckinNow()
	}()
	log.Printf("panel: 手动全量签到已触发（猫猫旅行是独立排程，需另点「旅行巡检」）")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// travelAll 手动触发全量猫猫旅行巡检（异步执行）。
func (p *Panel) travelAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	if !p.cfg.Scheduler.TryBeginTask(scheduler.TaskTravel) {
		writeErr(w, http.StatusConflict, "上一轮旅行巡检仍在执行，请等它结束")
		return
	}
	go func() {
		defer p.cfg.Scheduler.EndTask(scheduler.TaskTravel)
		// panic 兜底（bug P0-1）：这些 goroutine 不是 net/http 起的，Go 不会替它们
		// recover —— 任务链里全是弱类型解析上游响应，一次 panic 死的是整个网关进程
		// （在途请求与未落盘状态一起没）。LIFO 下先 recover 再 EndTask，与 balanceAll 一致。
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panel: 全量旅行巡检 panic: %v", rec)
			}
		}()
		p.cfg.Scheduler.RunTravelNow()
	}()
	log.Printf("panel: 手动全量旅行巡检已触发")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// accountTravel POST /panel/api/accounts/{uid}/travel：单号推进一趟猫猫旅行（issue #227）。
// 与 checkin 同构——同步返回，外部调度器据此知道这一号本轮有没有动。门控在
// Scheduler.RunTravelNowFor 里（禁用/暂停/无 refresh token/global/企业一律跳过）。
func (p *Panel) accountTravel(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	uid := r.PathValue("uid")
	if p.cfg.Pool.AuthByUID(uid) == nil {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	// 账号级互斥（review #18）：按号端点与全池旅行可能并发跑同一账号，
	// 并发时同一号可能被派出两次或重复领奖。
	if !p.tryLockAccount(uid) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "ran": false, "skipped": true,
			"skip_reason": "该账号有任务在执行中，请稍后再试",
		})
		return
	}
	defer p.unlockAccount(uid)
	ran := p.cfg.Scheduler.RunTravelNowFor(uid)
	if !ran {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "ran": false, "skipped": true,
			"skip_reason": "禁用/无 refresh token/国际区/企业版账号不参与旅行（暂停选号的账号照常参与）",
		})
		return
	}
	log.Printf("panel: 按号旅行巡检 uid=%s 完成", uid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ran": true})
}

// activityAll 手动触发全量活跃上报（异步执行；点亮连登 + 解锁领养前置）。
func (p *Panel) activityAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	if !p.cfg.Scheduler.TryBeginTask(scheduler.TaskActivity) {
		writeErr(w, http.StatusConflict, "上一轮活跃上报仍在执行，请等它结束")
		return
	}
	go func() {
		defer p.cfg.Scheduler.EndTask(scheduler.TaskActivity)
		// panic 兜底（bug P0-1）：这些 goroutine 不是 net/http 起的，Go 不会替它们
		// recover —— 任务链里全是弱类型解析上游响应，一次 panic 死的是整个网关进程
		// （在途请求与未落盘状态一起没）。LIFO 下先 recover 再 EndTask，与 balanceAll 一致。
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panel: 全量活跃上报 panic: %v", rec)
			}
		}()
		p.cfg.Scheduler.RunActivityNow()
	}()
	log.Printf("panel: 手动全量活跃上报已触发")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// keepaliveAll 手动触发全量 token 保活（异步执行）。
func (p *Panel) keepaliveAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	if !p.cfg.Scheduler.TryBeginTask(scheduler.TaskKeepalive) {
		writeErr(w, http.StatusConflict, "上一轮 token 保活仍在执行，请等它结束")
		return
	}
	go func() {
		defer p.cfg.Scheduler.EndTask(scheduler.TaskKeepalive)
		// panic 兜底（bug P0-1）：这些 goroutine 不是 net/http 起的，Go 不会替它们
		// recover —— 任务链里全是弱类型解析上游响应，一次 panic 死的是整个网关进程
		// （在途请求与未落盘状态一起没）。LIFO 下先 recover 再 EndTask，与 balanceAll 一致。
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panel: 全量保活 panic: %v", rec)
			}
		}()
		p.cfg.Scheduler.RunKeepaliveNow()
	}()
	log.Printf("panel: 手动全量保活已触发")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// balanceAll 手动全量刷新余额：起 goroutine 立刻返回，结果由前端轮询 overview 拿。
//
// 为什么改异步（bug #9）：此前同步等全部账号查完 —— 并发上限 3、每号最长 30s，
// 46 个号在上游慢时最坏 ≈ 7 分钟。其它 *_all 端点都是「起 goroutine 立刻回 200」，
// 只有它同步；前端 fetch 无超时，用户点「刷新余额」后按钮一直转，浏览器/代理还可能
// 先掐断这条长请求（面板报错但服务端仍在跑）。
//
// 日志带调用来源：这条路径**只能**由面板「刷新」按钮触发，运维看到「没人点也刷新了」
// 时无从判断是谁打的（issue #249），把来源地址与 UA 打出来即可区分浏览器误触、
// 开着旧标签页的机器、或持有面板 key 的脚本。异步形态下 handler 已经返回，所以
// 必须在起 goroutine 之前把这两个值取出来（r 不保证在 handler 返回后仍可读）。
func (p *Panel) balanceAll(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "scheduler not available")
		return
	}
	if !p.cfg.Scheduler.TryBeginTask(scheduler.TaskBalance) {
		writeErr(w, http.StatusConflict, "上一轮余额刷新仍在执行，请稍后再试")
		return
	}
	src, ua := r.RemoteAddr, r.UserAgent()
	go func() {
		defer p.cfg.Scheduler.EndTask(scheduler.TaskBalance)
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panel: 全量余额刷新 panic: %v", rec)
			}
		}()
		// 用带 ctx 的版本并加时间上界（BUG-9）：无 ctx 版固定 Background，
		// 46 个号、并发 3、单号最长 30s 时最坏 ≈ 7 分钟；给它一个 10 分钟上界，
		// 至少不会无限期挂着（进程级可取消 ctx 需要更大改造，见 changelog）。
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		p.cfg.Scheduler.RunBalanceRefreshNowCtx(ctx)
		p.syncNicknames()
		log.Printf("panel: 手动全量余额刷新完成 src=%s ua=%q", src, ua)
	}()
	log.Printf("panel: 手动全量余额刷新已触发（异步）")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": true})
}

// syncNicknames 手动刷新时的昵称同步（issue #94：上游改名免重登）。
// 只在面板手动「刷新」路径调用——后台余额定时器不触发（用户明确要求资料接口
// 仅手动触达）。逐号拉 /console/account，只取 nickname（手机号等敏感字段在
// upstream.FetchAccountProfile 内即被丢弃）；单号失败静默跳过，不打断余额刷新
// 的既有结果。
func (p *Panel) syncNicknames() {
	type job struct {
		uid string
		a   *auth.Auth
	}
	var jobs []job
	for _, st := range p.cfg.Pool.List() {
		if st.Disabled {
			continue
		}
		if a := p.cfg.Pool.AuthByUID(st.UID); a != nil && a.AccessTokenValue() != "" {
			jobs = append(jobs, job{uid: st.UID, a: a})
		}
	}
	if len(jobs) == 0 {
		return
	}
	var (
		mu      sync.Mutex
		updated int
		failed  int
		sem     = make(chan struct{}, 3)
		wg      sync.WaitGroup
	)
	for _, j := range jobs {
		// 先抢信号量再起 goroutine（bug-11）：此前在 goroutine 内抢，46 个号就是
		// 46 个 goroutine 同时创建、43 个阻塞在 sem 上 —— 并发上限形同虚设。
		//
		// 这里**刻意**不接 ctx（对照 review bug 7）：本函数由「手动刷新」在回完
		// 200 之后的独立 goroutine 里调用，用户早已拿到「已触发」的回执 ——
		// 没有活着的连接可断，按断连取消只会把刷新做一半，反而更难解释。
		sem <- struct{}{}
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			// panic 兜底（bug #14）：这些 goroutine 不是 net/http 起的，recover 管不到，
			// 一次 panic 死的是整个网关进程（在途请求与未落盘状态一起没）。
			defer func() {
				if r := recover(); r != nil {
					log.Printf("ERR: [panel] syncNicknames panic uid=%s: %v", j.a.UID, r)
				}
			}()
			defer func() { <-sem }()
			nick, err := p.cfg.Upstream.FetchAccountProfile(j.a)
			if err != nil {
				mu.Lock()
				failed++
				mu.Unlock()
				return
			}
			if p.cfg.Pool.SetNickname(j.uid, nick) {
				mu.Lock()
				updated++
				mu.Unlock()
			}
		}(j)
	}
	wg.Wait()
	if updated > 0 || failed > 0 {
		log.Printf("panel: 昵称同步：更新 %d 个，失败 %d 个（未变化不计数）", updated, failed)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// usage 返回逐请求用量聚合。统计窗口三选一：
//   - from/to（unix 秒）：显式区间，用于「今天」与「自定义」——区间由浏览器按
//     本地时区算好再发，服务端时区与浏览器不一致时「今天」才不会被算错；
//   - hours：滚动窗口（默认 72，上限 1440=60 天），卡片汇总/按域/按账号/按模型/
//     时序**全部**按该窗口统计；显式 hours=0 表示全部历史（含 90 天前折叠出的日桶）；
//   - 都不给：等同于 hours=72（保持旧调用方行为）。
func (p *Panel) usage(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Usage == nil {
		writeErr(w, http.StatusNotImplemented, "usage recorder not available")
		return
	}
	q := r.URL.Query()
	win := usage.Window{}
	win.From = parseTimeParam(q.Get("from"))
	win.To = parseTimeParam(q.Get("to"))
	if win.From.IsZero() && win.To.IsZero() {
		win.Hours = 72
		if v := q.Get("hours"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				win.Hours = n
			}
		}
		if win.Hours > 1440 {
			win.Hours = 1440
		}
	}
	// 昵称仅用于展示，取自池快照（不含任何凭证）。
	nicks := map[string]string{}
	for _, s := range p.cfg.Pool.List() {
		if s.Nickname != "" {
			nicks[s.UID] = s.Nickname
		}
	}
	var currentRate func(realm, model string) string
	if p.cfg.Upstream != nil {
		currentRate = p.cfg.Upstream.ModelRate
	}
	writeJSON(w, http.StatusOK, p.cfg.Usage.SnapshotWindow(win, nicks, currentRate))
}

// parseTimeParam 解析时间查询参数：unix 秒（前端默认）或 RFC3339（便于手工调
// 接口/写脚本）。空串与非法值都返回零值 = 该侧不设界，不报错——区间参数是可选
// 增强，拼错一个 from 不该让整页用量打不开。
func parseTimeParam(v string) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n <= 0 {
			return time.Time{}
		}
		// 兼容秒与毫秒（前端可能直接把 Date.now() 传上来）。
		if n > 1e12 {
			return time.UnixMilli(n)
		}
		return time.Unix(n, 0)
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", v, time.Local); err == nil {
		return t
	}
	return time.Time{}
}

// usageSave 立即把内存中的用量桶落盘（正常由后台 30s 防抖刷新负责）。
// convCacheTTL 对话归集缓存的存活时间。面板 5 秒轮询一次，而归集要按文件从新到旧
// 读归档（默认预算 32MB）；缓存把「每轮一次全量扫描」压成「TTL 内最多一次」。
const convCacheTTL = 5 * time.Second

// usageConversations 返回按会话键归集的用量：一次对话花了多少。
//
// 只读、扫请求归档，受归档保留期与扫描预算限制（见 reqlog.Conversations）。
// limit 默认 50、最大 200；支持 account / model / from / to 过滤，与 request_logs
// 同口径。归档关闭时 enabled=false + 空列表：前端据此显示「不可用」，而不是
// 「没有对话」。
func (p *Panel) usageConversations(w http.ResponseWriter, r *http.Request) {
	if p.cfg.RequestLog == nil {
		writeErr(w, http.StatusNotImplemented, "request logger not available")
		return
	}
	q := r.URL.Query()
	limit := 50
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	// 缓存键用原始查询串而不是解析后的时间：解析会丢掉「非法参数」与「没给参数」
	// 的区别（两者归一到同一份结果没问题，但缓存键跟着解析值走会多算/少算）。
	cacheKey := strings.Join([]string{
		strconv.Itoa(limit), q.Get("account"), q.Get("model"), q.Get("from"), q.Get("to"),
	}, "\x00")
	p.convMu.Lock()
	if p.convCache != nil && p.convCacheKey == cacheKey && time.Since(p.convCacheAt) < convCacheTTL {
		rep := *p.convCache
		p.convMu.Unlock()
		writeJSON(w, http.StatusOK, rep)
		return
	}
	p.convMu.Unlock()

	rep, err := p.cfg.RequestLog.Conversations(reqlog.Filter{
		Account: q.Get("account"),
		Model:   q.Get("model"),
		From:    parseTimeParam(q.Get("from")),
		To:      parseTimeParam(q.Get("to")),
	}, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	p.convMu.Lock()
	p.convCache, p.convCacheKey, p.convCacheAt = &rep, cacheKey, time.Now()
	p.convMu.Unlock()
	writeJSON(w, http.StatusOK, rep)
}

func (p *Panel) usageSave(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Usage == nil {
		writeErr(w, http.StatusNotImplemented, "usage recorder not available")
		return
	}
	p.cfg.Usage.Save()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// packages 返回全部账号的积分包构成，供「积分构成」视图对比。
//
// 逐个账号向上游查（并发有上限，避免瞬时打满上游限流），失败只在对应账号上
// 标 error，不影响其它账号——一个号 token 失效不该让整页空白。
func (p *Panel) packages(w http.ResponseWriter, r *http.Request) {
	accts := p.cfg.Pool.List()
	type row struct {
		UID      string                   `json:"uid"`
		Nickname string                   `json:"nickname"`
		Realm    string                   `json:"realm"`
		Remain   int64                    `json:"remain"`
		Size     int64                    `json:"size"`
		Packages []upstream.CreditPackage `json:"packages"`
		// Plan/PlanEvidence 账号套餐分类（见 pool.ClassifyPlan）：包名派生，无包时 unknown。
		// 账号的「来头」决定稳定性——免费版额度最小、最容易撞 6004；活动号积分全靠赠送，
		// 用完就没了；标准版有正式订阅。面板标出来，运维一眼知道该指望哪个号。
		Plan         pool.PlanKind `json:"plan"`
		PlanEvidence string        `json:"plan_evidence,omitempty"`
		Error        string        `json:"error,omitempty"`
	}
	out := make([]row, len(accts))
	// 结果按下标写回，靠 UID 非空区分「未派发」：空 uid 的行会被静默丢弃，
	// 页面少一行且无提示（报告 #14）。这里统计一下，最后打一条 WARN。
	droppedRows := 0

	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	ctx := r.Context()
dispatch:
	for i, s := range accts {
		// 抢槽放在 go 之前（bug-09）：此前在 goroutine 内抢，N 个账号就瞬时创建 N 个
		// goroutine、N-3 个阻塞在 channel 上，并发上限只限住了上游、没限住资源。
		// 抢槽要能被客户端断连打断（bug 7）：此前裸阻塞，用户关页面/断网后 handler
		// 仍会把剩余账号全部查完（46 号、并发 3、单号 30s ≈ 7 分钟），上游一条不少照打。
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break dispatch
		}
		wg.Add(1)
		go func(i int, s pool.Status) {
			defer wg.Done()
			defer func() { // panic 兜底（bug #14）
				if r := recover(); r != nil {
					log.Printf("ERR: [panel] packages panic uid=%s: %v", s.UID, r)
					out[i] = row{UID: s.UID, Nickname: s.Nickname, Realm: s.Realm, Error: "内部错误"}
				}
			}()
			defer func() { <-sem }()

			if ctx.Err() != nil {
				return // 起飞前就已断连：这一条不用打了
			}
			it := row{UID: s.UID, Nickname: s.Nickname, Realm: s.Realm}
			a := p.cfg.Pool.AuthByUID(s.UID)
			if a == nil {
				it.Error = "account not loaded"
				out[i] = it
				return
			}
			packs, remain, size, err := p.cfg.Upstream.CreditPackages(a)
			if err != nil {
				it.Error = err.Error()
				out[i] = it
				return
			}
			it.Packages = packs
			it.Remain = remain
			it.Size = size
			// 套餐分类由包名派生（pool.ClassifyPlan）：匹配不上就是 unknown，不猜。
			names := make([]string, 0, len(packs))
			for _, pk := range packs {
				names = append(names, pk.Name)
			}
			it.Plan, it.PlanEvidence = pool.ClassifyPlan(names)
			out[i] = it
		}(i, s)
	}
	wg.Wait()

	// 断连/停机提前跳出派发循环时，未派发的下标仍是零值 row{uid:""}（bug 6）。
	// 直接回出去就是一堆空账号行；按 schoolVouchers 的同口径过滤掉。
	res := make([]row, 0, len(out))
	for _, it := range out {
		if it.UID != "" {
			res = append(res, it)
		} else {
			droppedRows++
		}
	}
	// 丢的是「未派发」还是「派发了但 uid 为空」分不清，所以只说数量（报告 #14）。
	// 数量恒等于未派发数时说明是断连提前退出，属正常；多于它才可疑。
	if droppedRows > 0 && ctx.Err() == nil {
		log.Printf("WARN: [panel] packages: %d 行因 uid 为空被丢弃（已派发但无 uid，页面会少行）", droppedRows)
	}
	// 余额降序：多的在前，便于和少的对比。
	sort.SliceStable(res, func(i, j int) bool { return res[i].Remain > res[j].Remain })
	writeJSON(w, http.StatusOK, map[string]any{"accounts": res})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	// 序列化失败必须报 500（bug #2）：此前 `raw, _ :=` 吞掉错误照样 200 + 0 字节，
	// 前端 api() 的 `await r.json().catch(()=>({}))` 会把它吞成 {}，r.ok 仍为 true
	// —— 页面"没报错但什么都没变"。server 包同名函数已修，这份是漏改的副本。
	raw, err := json.Marshal(v)
	if err != nil {
		log.Printf("ERR: [panel] writeJSON marshal 失败: %v", err)
		http.Error(w, `{"ok":false,"error":"internal error: response encode failed"}`,
			http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}

// accountRemark 设置账号运维备注（上游 PR #178）。纯本地标注，不触发任何上游调用。
func (p *Panel) accountRemark(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	var body struct {
		Remark string `json:"remark"`
	}
	limitJSONBody(w, r)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if !p.cfg.Pool.SetRemark(uid, body.Remark) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "remark": strings.TrimSpace(body.Remark)})
}

// accountGroup 设置 / 清除账号分组标签（body: {"group":"..."}，空串 = 取消分组）。
// 纯管理维度：不参与选号 / 计费 / 鉴权，只影响面板按组筛选与组内批量操作。
// 返回库里真正落下的值 —— 超长会被池层截断，前端据此回显而不是显示用户输入的原值。
func (p *Panel) accountGroup(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	var body struct {
		Group string `json:"group"`
	}
	limitJSONBody(w, r)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if !p.cfg.Pool.SetGroup(uid, body.Group) {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	group := ""
	if st, ok := p.cfg.Pool.Status(uid); ok {
		group = st.Group
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "group": group})
}

// creditHistory 输出积分变动流水（新的在前）。
//
// 只读：写入由 upstream 的余额观察者（credithist.Ledger.Observe）在每次**真实查到**
// 余额后完成 —— 签到 / 活跃上报 / 旅行 / 保活 / 面板手动刷新全覆盖，因为这些渠道
// 上游都不落金额日志，比对余额是唯一可靠口径（qcgzxw `826aaded`）。
//
// 参数：limit（默认 200）、uid（可选，按账号过滤）。
func (p *Panel) creditHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 200
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			// 必须封顶（报告 #7）：这个值直接做 make 的容量，`?limit=100000000`
			// 会一次性申请巨量内存 —— 一个 query 参数就能把进程打爆。
			if n > 2000 {
				n = 2000
			}
			limit = n
		}
	}
	uid := strings.TrimSpace(q.Get("uid"))
	if p.cfg.CreditHistory == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []any{}, "total": 0})
		return
	}
	entries := p.cfg.CreditHistory.Read(0) // 全量，再按 uid 过滤后截断
	out := make([]credithist.Entry, 0, limit)
	for _, e := range entries {
		if uid != "" && e.UID != uid {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out, "total": len(entries)})
}

// modelFallbackTable 返回降级路由表（nil = 未配置）。面板用它把「已路由至 X」
// 标注到限流行上 —— 否则用户看到「v4.1 限流」会以为服务断了，实际请求已被改道。
func (p *Panel) modelFallbackTable() map[string]string {
	if p.cfg.ModelFallback == nil {
		return nil
	}
	return p.cfg.ModelFallback()
}

// modelToggle 手动开关某 (账号, 模型) 组合。
//
// 语义：这是**人工意图**（永久），与 modelCooldowns（上游触发、临时、过期自动删）
// 正交。手动关掉的组合自动机制不能恢复 —— 见 internal/pool/toggle.go 的说明。
//
// model 接受带前缀形式（cn:gpt-4）也接受裸名；入库前统一剥前缀，与出站口径一致
// （上游只认裸名，且带前缀存会在模型改名/换域时对不上）。
func (p *Panel) modelToggle(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if _, ok := p.cfg.Pool.Status(uid); !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	var req struct {
		Model string `json:"model"`
		Off   bool   `json:"off"`
		Note  string `json:"note"`
	}
	// 请求体收紧（W2C4-02）：本 handler 此前漏了 limitJSONBody，只受 ServeHTTP 的
	// 32MB 全局上限约束 —— 鉴权后即可反复触发 32MB 级 JSON 解码的内存放大。
	limitJSONBody(w, r)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		writeErr(w, http.StatusBadRequest, "model is required")
		return
	}
	// 剥 realm 前缀（review #6）：只认 cn: / global:，不能按第一个冒号盲切 ——
	// qwen:7b 这类合法裸名会被截成 7b，与 resolveModel/splitRealmPrefixFold 口径
	// 不一致，modelOff 记录与选号时传的模型名永远对不上（开关显示成功但不生效）。
	if i := strings.Index(model, ":"); i > 0 {
		switch strings.ToLower(model[:i]) {
		case "cn", "global":
			model = model[i+1:]
		}
	}
	if req.Off {
		if !p.cfg.Pool.SetModelOff(uid, model, req.Note) {
			writeErr(w, http.StatusBadRequest, "set model off failed")
			return
		}
	} else {
		p.cfg.Pool.SetModelOn(uid, model)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "uid": uid, "model": model, "off": req.Off,
		"list": p.cfg.Pool.ModelOffOf(uid),
	})
}

// accountModelsOff GET /panel/api/accounts/{uid}/models_off —— 该账号手动关闭的模型。
//
// 为什么单开一个只读接口：model_toggle 的响应里带 list，但那是「刚改完」的快照；
// 界面首次打开、或另一个客户端改过之后，必须能重新读一次。塞进 /status 会让每次
// 概览轮询都带上全池的 modelOff 明细（账号多时纯属噪音）。
func (p *Panel) accountModelsOff(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if _, ok := p.cfg.Pool.Status(uid); !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	list := p.cfg.Pool.ModelOffOf(uid)
	if list == nil {
		list = []pool.ModelOffEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uid": uid, "list": list})
}

// balanceHistory 返回余额采样序列，供「余额趋势」视图画折线。
// days 查询参数控制窗口（默认 30，上限 30 = detailedKeep；更早的数据已折叠为日粒度，
// 传更大值也只能拿到日粒度点）。
func (p *Panel) balanceHistory(w http.ResponseWriter, r *http.Request) {
	if p.cfg.Balance == nil {
		writeErr(w, http.StatusNotImplemented, "balance recorder not available")
		return
	}
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			days = n
		}
	}
	if days > 30 {
		days = 30
	}
	since := time.Now().AddDate(0, 0, -days)
	// 昵称仅用于展示，取自池快照（不含任何凭证）；实时值优先，历史值兜底。
	// 昵称与域仅用于展示，取自池快照（不含任何凭证）；实时值优先，历史值兜底。
	// realm 必须在 Snapshot 前注入：cn 与 global 的积分不同源、不可互换，
	// 跨域求和语义不成立，前端需按域分组渲染。
	for _, st := range p.cfg.Pool.List() {
		if st.Nickname != "" {
			p.cfg.Balance.SetName(st.UID, st.Nickname)
		}
		if st.Realm != "" {
			p.cfg.Balance.SetRealm(st.UID, st.Realm)
		}
	}
	series, now := p.cfg.Balance.Snapshot(since)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"now":    now.Format(time.RFC3339),
		"days":   days,
		"series": series,
	})
}

// accountProbeBan 探测被封禁账号在上游是否已解封（**只读**，不改池状态）。
//
// 为什么需要（用户需求）：账号被 11140「账号存在异常行为」判死后，唯一的确认方式
// 是反复 revive —— 但每次 revive 都会让账号重新参与选号、立刻再撞 11140，
// 反复触发可能加重上游风控判定。需要一个「不惊动它」的问法。
//
// 用什么探：UserResource（余额查询）是最轻的只读端点，不占在途、不记连败、
// 不参与选号，且 11140 会在这里原样返回（上游 auth/auth_forbidden 在 billing
// 侧同样生效）。不用 chat —— 那会占在途、记连败、可能被计入风控。
//
// 判据（网关 401 的求证与 chat 路径同一套：upstream.VerifySessionByRefresh）：
//   - 200            → 已解封（可以 revive 了）
//   - 11140/封禁类   → 仍被封（继续等）
//   - 401/session    → 不是封禁问题，是登录失效（该重登）
//   - 其它           → 无结论（网络/限流等，稍后再试）
//
// 不写任何池状态：探测是观测行为，不该改变账号的可用性判断 —— 否则运维点一下
// 探活就把号放回池子，等于变相 revive。
func (p *Panel) accountProbeBan(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	st, ok := p.cfg.Pool.Status(uid)
	if !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	a := p.cfg.Pool.AuthByUID(uid)
	if a == nil {
		writeErr(w, http.StatusNotFound, "account credentials not found")
		return
	}
	resp := map[string]any{
		"ok":           true,
		"uid":          uid,
		"nickname":     st.Nickname,
		"was_disabled": st.Disabled,
		"was_reason":   st.DisabledReason,
		"probed_at":    time.Now().Format(time.RFC3339),
	}
	if p.cfg.Upstream == nil {
		resp["verdict"] = "unknown"
		resp["detail"] = "upstream client not configured"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	_, _, err := p.cfg.Upstream.UserResource(a)
	// 网关 401 的响应体是 APISIX 的 HTML 页，**封禁（11140）与登录失效看起来完全
	// 一样**，单看 401 分不出来。refresh 才是权威判词。
	if err != nil && isSessionDeadErr(err) {
		switch p.cfg.Upstream.VerifySessionByRefresh(a) {
		case upstream.VerifyAlive:
			// 会话仍活：401 是风控/封禁拦截，不是登录失效。
			resp["verdict"] = "blocked"
			resp["detail"] = err.Error()
			resp["advice"] = "会话仍有效，但请求被上游风控拦截（可能仍是 11140 封禁）—— 继续观察，勿反复 revive"
			log.Printf("panel: probe_ban uid=%s → 被拦截但会话有效（refresh ok）", uid)
			writeJSON(w, http.StatusOK, resp)
			return
		case upstream.VerifyInconclusive:
			resp["verdict"] = "inconclusive"
			resp["detail"] = err.Error()
			resp["advice"] = "refresh 未给出明确判词（网络/限流等），稍后再试"
			log.Printf("panel: probe_ban uid=%s → 无明确结论", uid)
			writeJSON(w, http.StatusOK, resp)
			return
		}
		// VerifyDead：落到下面的 session_dead 分支。
	}
	switch {
	case err == nil:
		resp["verdict"] = "lifted"
		resp["advice"] = "上游已解封，可以点「解冻」恢复使用"
		log.Printf("panel: probe_ban uid=%s → 已解封", uid)
	case isAccountFaultErr(err):
		resp["verdict"] = "still_banned"
		resp["detail"] = err.Error()
		resp["advice"] = "仍被封禁，继续等待；勿反复 revive（可能加重风控）"
		log.Printf("panel: probe_ban uid=%s → 仍被封", uid)
	case isSessionDeadErr(err):
		resp["verdict"] = "session_dead"
		resp["detail"] = err.Error()
		resp["advice"] = "不是封禁问题，是登录态失效 —— 需重新登录"
		log.Printf("panel: probe_ban uid=%s → 登录失效（非封禁）", uid)
	default:
		resp["verdict"] = "inconclusive"
		resp["detail"] = err.Error()
		resp["advice"] = "无明确结论（网络/限流等），稍后再试"
		log.Printf("panel: probe_ban uid=%s → 无结论: %v", uid, err)
	}
	writeJSON(w, http.StatusOK, resp)
}

// isAccountFaultErr 判断错误是否为账号级封禁/风控（11140 request illegal 等）。
func isAccountFaultErr(err error) bool {
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		return false
	}
	return ue.Kind == upstream.ErrAccountFault
}

// isSessionDeadErr 判断错误是否为登录态失效。
func isSessionDeadErr(err error) bool {
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		return false
	}
	return ue.Kind == upstream.ErrSessionDead
}
