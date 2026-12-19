// Package scheduler 定时任务：签到 / 活跃上报 / 猫猫旅行 / token keepalive 四类独立排程。
// 签到成功后重新查余额，余额 > 0 的冷却账号自动解冻。
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/cst"
	"github.com/linguo2625469/workbuddy2api-panel/internal/session"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/balance"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/quotascan"
	"github.com/linguo2625469/workbuddy2api-panel/internal/safefile"
	"github.com/linguo2625469/workbuddy2api-panel/internal/taskhist"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// Config 调度器依赖。
//
// 任务开关用「禁用」命名而非「启用」：零值 Config 即四类任务都启用（hours 回落默认），
// 与引入开关前的行为逐字一致（老调用方/老测试无需改动）。
type Config struct {
	Pool     *pool.Pool
	Upstream *upstream.Client
	// AccountSpreadSeconds 账号遍历型任务的账号间最小间隔（秒），0 = 关闭。
	AccountSpreadSeconds int
	// AccountSpreadMinutes / AccountSpreadMinGapSeconds 账号级摊开（issue #45 方案 A）：
	// 窗口分钟数 + 同轮相邻账号的最小间隔秒。0 = 关闭（回落旧的串行延迟 accountDelay）。
	AccountSpreadMinutes       int
	AccountSpreadMinGapSeconds int
	// Balance 余额采样记录器（可为 nil = 不采样）。
	// 采样动作挂在 RunBalanceRefreshNow 之后：那里已拿到新鲜余额，不额外打上游。
	Balance *balance.Recorder
	// Tasks 任务历史记录器（可为 nil = 不记录）。见 internal/taskhist。
	// 只记真实尝试：签到/每日活跃/旅行/成长任务/清扫的终态各一行，
	// 门控跳过与纯读轮询不入表（否则一天下来全是噪声，真失败反而被淹）。
	Tasks *taskhist.Store

	// QuotaScan 主动配额扫描状态机（nil = 关闭）。见 internal/quotascan。
	// 与 windowprobe 的分工：探针管「已知满了、等开窗」，扫描管「不知道满没满，去打一枪」。
	QuotaScan           *quotascan.Recorder
	QuotaScanModels     []string // 空 = 用每个账号近期观测到的模型
	QuotaScanBatch      int      // 每轮最多发几条，0 = 用状态机默认
	QuotaScanMaxFails   int      // 连续失败几次推到下一周期，0 = 默认
	QuotaScanMaxPerAcct int      // 每账号最多扫多少个模型，0 = 默认 8
	CheckinHours        []int    // 默认 [9, 21]
	TravelHours         []int    // 默认 [9,21]：一趟派出 + 一趟领奖闭环
	ActivityHours       []int    // 默认 [10]
	KeepaliveHours      []int    // 默认 [22]
	GrowthHours         []int    // 默认 [1]：成长任务队列（Sequential 族每日零点解锁一环，
	// 01:00 自动扫描+执行；避开零点整防解锁竞态）

	// ExpiringSoonWindow 快过期积分窗口：签到/余额刷新查余额时，把到期时间
	// <= now+window 的套餐余额标记为"快过期"（pool 据此做最早到期优先，见
	// entry.creditsEarliestExpiry）。<=0 时不做路由门槛；展示仍使用完整逐包数据。
	ExpiringSoonWindow time.Duration

	// KeepaliveRefreshWindow 周期保活的临期窗口：排程到点的 token 保活只刷新
	// NeedsRefresh(window) 为真的账号（剩余有效期 <= window，或已过期/无 expiry），
	// 避免每天对全部账号轮换 refresh token。面板手动「全部保活」（RunKeepaliveNow）
	// 不受本窗口影响，始终全量刷新。0 = 未配置（New 回落默认 7 天）。
	KeepaliveRefreshWindow time.Duration

	// CheckinDisabled 显式关闭签到排程（对应 config 的 schedule.checkin_enabled=false）。
	// 禁用后不再有任何签到时点。旅行不再搭签到便车（已剥离为独立排程）。
	CheckinDisabled bool
	// TravelDisabled 显式关闭猫猫旅行排程（schedule.travel_enabled=false）。
	TravelDisabled bool
	// ActivityDisabled 显式关闭活跃上报排程（schedule.activity_enabled=false）。
	ActivityDisabled bool
	// KeepaliveDisabled 显式关闭 token 保活排程（schedule.keepalive_enabled=false）。
	KeepaliveDisabled bool
	// GrowthDisabled 显式关闭成长任务自动排程（schedule.growth_enabled=false）。
	GrowthDisabled bool
	// WebActivityDisabled 显式关闭国际版「网页通道」每日活跃腿
	// （schedule.web_activity_enabled=false 为缺省）。上游实测每日 30 积分的判据是
	// 活跃上报本身，网页会话不是必要条件；而这条腿每天为每个国际号建一条真实会话、
	// 占一条活跃名额（上限 10，漏收尾永久少一条）——所以缺省关，要开才开。
	WebActivityDisabled bool

	// IncludeDisabledInTasks 让「保号类」四任务（签到 / 活跃上报 / token 保活 / 余额刷新）
	// 对已禁用（disabled）的账号也执行（schedule.include_disabled_in_tasks）。
	// 缺省 false = 保持「禁用的跳过」既有语义；打开后禁用号照常签到保号，但**仍不参与
	// 选号**——pool.pick 侧的 disabled 过滤与本开关无关。
	IncludeDisabledInTasks bool

	// GrowthHook 成长任务队列执行回调（panel.RunGrowthQueueOnce：扫描全部账号
	// 待办并执行，与面板「执行全部待办」按钮同管线）。调度器只管时点不管实现——
	// panel 在 scheduler 之后构造，用 SetGrowthHook 事后挂载；nil 时到点跳过。
	GrowthHook func()
	// SweepRunner 补领清扫执行回调（panel.RunTaskSweepNow：只 accept 待接受的、
	// 只 claim 已达标未领的，不跑行为链路）。同样由 main 在装配期注入；nil 时跳过。
	SweepRunner func() (int, string)
	// TaskSweepJitterPermill 补领清扫间隔的抖动幅度（千分比，0–500）。
	// 0 = 精确固定间隔（旧行为）；见 humanize.go 的 periodicJitter。
	TaskSweepJitterPermill int
	// RunStampFile 启动补跑去重记录的落盘路径（见 runstamps.go）。空 = 不持久化，
	// 每次重启都补一轮（旧行为）。
	RunStampFile string

	// CreditReminderFile 积分到期提醒的「已发记账」落盘路径（见 credit expiry 段）。
	// 空 = 只记进程内，重启后当天会重发一次。
	CreditReminderFile string

	// Notifier 排程侧通知出口（main 装配期注入 alerting 的 Notify；nil = 只写进程日志）。
	Notifier func(string)
}

// Scheduler 调度器。
type Scheduler struct {
	cfg Config

	// mu/adoptTried 领养当日失败记录：uid → 自然日（CST）。门槛未达的账号当日不再重试，
	// 避免同日多趟对上游重试轰炸；进程重启即清零（无需持久化）。
	mu sync.Mutex
	// taskLocks 每个任务族一把锁（bug P0-3）：同一族不允许两轮并发。
	// runBatch 与面板手动入口共用，key 见 Task* 常量。
	taskLocks sync.Map // key: string → *sync.Mutex
	// family 账号级 × 任务族 的互斥（审查 E4）：族级 taskLocks 挡不住「手动入口 vs 排程」
	// 对同一个号的并发，见 familylock.go。
	family     familyLocks
	adoptTried map[string]string

	// stampMu 串行化补跑标记文件的读写（见 runstamps.go）。
	stampMu sync.Mutex

	// retryMu/retryPending 正在延后补签的账号（checkin_retry.go）：手动与排程签到各自排
	// 补签时去重——同一个号不能被两条补签队列重复打。
	retryMu      sync.Mutex
	retryPending map[string]bool

	// creditReminderMu/creditReminder 积分到期提醒的去重记账（key = uid|YYYY-MM-DD）。
	// 有 CreditReminderFile 时以磁盘为准，这个 map 只在未配置路径时当进程内兜底。
	creditReminderMu sync.Mutex
	creditReminder   map[string]creditReminderMark

	// notifyMu 保护 notify：装配期之后才注入，读取时可能并发。
	notifyMu sync.Mutex
	notify   func(string)

	// authHealMu/authHealAt 余额 401 → refresh 求证的退避时刻（uid → 上次求证成功时刻）。
	// 见 balance_401.go：降级 token 每轮探测都会 401，不做退避就会一天轮换 288 次 RT。
	authHealMu sync.Mutex
	// authHealLogAt 上次打印「跳过 refresh」的时刻：退避期内每 5 分钟一轮探测，
	// 不加限流会把日志刷成 7 行/5 分钟；同一窗口只留一条即可证明退避在工作。
	authHealLogAt map[string]time.Time
	authHealAt    map[string]time.Time

	// schedMu 保护排程参数（时点/开关）；Reconfigure 可在运行期热改（面板保存配置时调用）。
	// rearmSchedule/rearmBalance 是「排程已变，立即重算」通知：Run 与余额刷新循环各自消费，
	// 分别用独立 channel（同 channel 被两个 select 消费会丢信号）。
	schedMu       sync.Mutex
	rearmSchedule chan struct{}
	rearmBalance  chan struct{}
	// rearmSweep 补领清扫间隔热改通知（面板保存配置后立刻按新值重算）。
	rearmSweep chan struct{}

	// sweepInterval 补领清扫间隔（纳秒，0=暂停）；sweepJitter 抖动幅度（千分比）。
	// 与 balanceInterval 同口径：循环每轮现读，热改下一轮生效。
	sweepInterval atomic.Int64
	sweepJitter   atomic.Int64

	// balanceInterval 余额刷新间隔（纳秒，0=暂停）。atomic 读写：执行循环每轮读当前值，
	// SetBalanceInterval 可任意时刻热改（面板保存配置）。
	balanceInterval atomic.Int64

	// quotaScanInterval 主动配额扫描周期（纳秒，0=关闭）。与 balanceInterval 同款：
	// 执行循环每轮读当前值，SetQuotaScanInterval 可热改。
	quotaScanInterval atomic.Int64
	// balanceJitter 余额刷新周期抖动比例（千分比 0-500 = 0-50%，atomic 读写）。
	// >0 时下一轮间隔在 ±frac×interval 内稳定偏移（见 humanize.go），不再精确固定
	// 间隔打卡；账号遍历同时摊开到同量级窗口。0 = 旧行为（精确间隔 + 全并发）。
	balanceJitter atomic.Int64

	// webLeg 网页通道每日活跃的当日去重表（仅国际版，见 webactivity.go）。
	// 放 Scheduler 上而不是包级变量：多实例/测试各自独立，互不污染。
	webLeg webLegDay

	// probeStarted/probeLoops 窗口探针循环的启动幂等（审查 C7-041）。
	// probeLoops 只增不减：用例据它断言「重复装配没有起第二个循环」。
	probeStarted atomic.Bool
	probeLoops   atomic.Int32
	// probeLockSkips/probeIdleRounds 窗口探针的「跳过」统计（W4-02）：
	// 前者=族锁被占用而跳过的次数，后者=整轮零发送（触发硬退避）的轮数。
	// 只用于节流 WARN（持续跳过意味着锁被长期占用或某条路径漏了 End）。
	probeLockSkips  atomic.Int64
	probeIdleRounds atomic.Int64
	// sweepStarted 补领清扫循环的启动幂等（审查 C7-075），语义同上。
	sweepStarted atomic.Bool
	sweepLoops   atomic.Int32
	// balanceStarted 余额刷新循环的启动幂等（审查 C7-007）：此前每次
	// StartBalanceRefresh 都新起一个 goroutine，配置重载/重复装配会让多个余额循环
	// 并存，同一周期把全池余额查询扇出多遍（每遍都是一次真实上游调用）。
	balanceStarted atomic.Bool
	// balanceDueMu/balanceDueAt 后台余额刷新的「分档到期」记账（uid → 本轮被排上的时刻）。
	// 活跃号每轮都到期，空闲号每 balanceIdleRefreshEvery 轮才到期一次。
	balanceDueMu sync.Mutex
	balanceDueAt map[string]time.Time
	// balanceLimitMu/balanceLimit 各 realm 的余额查询 429 连击与退避。上游已经在
	// 限流时继续按分钟级刷，只会延长封锁，故整域停刷一段时间。
	balanceLimitMu sync.Mutex
	balanceLimit   map[string]*balanceRealmLimit
	balanceLoops   atomic.Int32

	// batchWG 在飞的排程批次（审查 C7-006/P-08）：此前到点批次是裸 go func，
	// 进程退出前无人等待，停机窗口内批次被硬杀在写上游的中途。
	batchWG sync.WaitGroup
	// taskRunning 各任务族「当前正在执行」的计数（审查 C7-003）。
	// TaskRunning 此前用 TryLock 探测，会真的把锁抢走一瞬——正好与排程的
	// TryBeginTask 撞车时，那一族整轮被跳过（且当天不重试）。
	taskRunning sync.Map // key: string → *atomic.Int32
}

// New 构建。
func New(cfg Config) *Scheduler {
	if len(cfg.CheckinHours) == 0 {
		cfg.CheckinHours = []int{9, 21}
	}
	if len(cfg.TravelHours) == 0 {
		cfg.TravelHours = []int{9, 21}
	}
	if len(cfg.ActivityHours) == 0 {
		cfg.ActivityHours = []int{10}
	}
	if len(cfg.KeepaliveHours) == 0 {
		cfg.KeepaliveHours = []int{22}
	}
	// GrowthHours 也必须给默认值（bug #6）：其余五个槽位都有，唯独它没有 ——
	// 空值时 nextFire(now, nil) 返回零时间，被 `if sl.at.IsZero() { continue }`
	// 跳过，成长任务**永远不会被排到**且没有任何日志。main.go 传了 [1] 所以线上
	// 不显形，但任何直接 scheduler.New 的装配（测试/工具/二次开发）都会踩。
	if len(cfg.GrowthHours) == 0 {
		cfg.GrowthHours = []int{1}
	}
	if cfg.KeepaliveRefreshWindow == 0 {
		cfg.KeepaliveRefreshWindow = 7 * 24 * time.Hour
	}
	return &Scheduler{
		cfg:            cfg,
		adoptTried:     make(map[string]string),
		rearmSchedule:  make(chan struct{}, 1),
		rearmBalance:   make(chan struct{}, 1),
		rearmSweep:     make(chan struct{}, 1),
		creditReminder: make(map[string]creditReminderMark),
		notify:         cfg.Notifier,
	}
}

// ExpiringSoonWindow 返回当前快过期路由窗口（读取时与热配置写在 schedMu 下同步）。
func (s *Scheduler) ExpiringSoonWindow() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.ExpiringSoonWindow
}

// SetExpiringSoonWindow 热更新快过期路由窗口。窗口变化时清空池内旧快照，避免在下一轮
// 余额刷新覆盖前，继续用旧窗口得出的最早到期顺序选号。
func (s *Scheduler) SetExpiringSoonWindow(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.schedMu.Lock()
	changed := s.cfg.ExpiringSoonWindow != d
	s.cfg.ExpiringSoonWindow = d
	poolRef := s.cfg.Pool
	s.schedMu.Unlock()
	if changed && poolRef != nil {
		poolRef.ClearExpiringSnapshots()
	}
}

// keepaliveRefreshWindow 返回周期保活的临期窗口（配置快照）。
func (s *Scheduler) keepaliveRefreshWindow() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.KeepaliveRefreshWindow
}

// SetKeepaliveRefreshWindow 热更新周期保活的临期窗口（schedule.keepalive_refresh_window，
// 面板保存配置后调用）。<=0 视为不过滤（等价全量刷新）。
func (s *Scheduler) SetKeepaliveRefreshWindow(d time.Duration) {
	s.schedMu.Lock()
	s.cfg.KeepaliveRefreshWindow = d
	s.schedMu.Unlock()
}

// Reconfigure 热更新排程参数（面板保存配置后调用）：改时点/开关并通知运行中的循环重算。
// 空 hours 视为「未配置」保留原值（与 config.normalize 的回落语义一致）。
// SetGrowthHook 挂载/替换成长任务队列回调（panel 构造晚于 scheduler，事后接线）。
func (s *Scheduler) SetGrowthHook(fn func()) {
	s.schedMu.Lock()
	s.cfg.GrowthHook = fn
	s.schedMu.Unlock()
}

// SetNotifier 后置注入排程侧通知出口（main 里 alerting Monitor 比 Scheduler 晚创建）。
// nil（或未注入）= 只写进程日志。
func (s *Scheduler) SetNotifier(fn func(string)) {
	s.notifyMu.Lock()
	s.notify = fn
	s.notifyMu.Unlock()
}

// notifier 当前通知出口；未注入返回 nil。
func (s *Scheduler) notifier() func(string) {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	return s.notify
}

// includeDisabledInTasks 返回保号类任务是否应覆盖禁用账号（配置快照，供循环开头取一次）。
func (s *Scheduler) includeDisabledInTasks() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.IncludeDisabledInTasks
}

// SetIncludeDisabledInTasks 热更新「保号类任务是否覆盖禁用账号」
// （schedule.include_disabled_in_tasks）。
// 用独立 setter 而非并入 Reconfigure：后者已有 12 个位置参数，继续追加会让调用点难以
// 校对；本开关语义独立（只影响账号过滤，不影响时点），单独设值更清晰。
func (s *Scheduler) SetIncludeDisabledInTasks(v bool) {
	s.schedMu.Lock()
	s.cfg.IncludeDisabledInTasks = v
	s.schedMu.Unlock()
}

func (s *Scheduler) Reconfigure(checkinHours, travelHours, activityHours, keepaliveHours, growthHours []int,
	checkinDisabled, travelDisabled, activityDisabled, keepaliveDisabled, growthDisabled bool) {
	s.schedMu.Lock()
	if len(checkinHours) > 0 {
		s.cfg.CheckinHours = checkinHours
	}
	if len(travelHours) > 0 {
		s.cfg.TravelHours = travelHours
	}
	if len(activityHours) > 0 {
		s.cfg.ActivityHours = activityHours
	}
	if len(keepaliveHours) > 0 {
		s.cfg.KeepaliveHours = keepaliveHours
	}
	if len(growthHours) > 0 {
		s.cfg.GrowthHours = growthHours
	}
	s.cfg.CheckinDisabled = checkinDisabled
	s.cfg.TravelDisabled = travelDisabled
	s.cfg.ActivityDisabled = activityDisabled
	s.cfg.KeepaliveDisabled = keepaliveDisabled
	s.cfg.GrowthDisabled = growthDisabled
	s.schedMu.Unlock()
	poke(s.rearmSchedule)
	poke(s.rearmBalance)
}

// skipBehaviorTask 企业上下文（企业版 / 企业切换会话）不做**行为类**任务
// （上游 PR #162）：上游 /v2/report 对这类会话返回 200 却**静默丢弃**，
// 任务进度永不跳动、连登/签到无效，跑了纯粹白烧配额且没有任何报错。
// 额度查询、保活、签到照常（它们有显式错误或读端点可用）。
func (s *Scheduler) skipBehaviorTask(a *auth.Auth) bool {
	if a == nil {
		return false
	}
	// 人工定性为个人版但令牌仍是企业切换会话：按用户意图照常跑，但留一行 WARN——
	// 上游对这类会话可能「返回 200 却静默丢弃」，进度不动时这行是唯一线索。
	if auth.NormalizeEnterpriseOverride(a.EnterpriseOverride) == "personal" && a.IsEnterpriseToken() {
		log.Printf("WARN: scheduler: %s 已人工设为个人版，但令牌是企业切换会话（token_source=enterprise_switch）；"+
			"行为类任务可能被上游静默丢弃（进度不动即此原因）", logfmt.Label(a.UID, a.NicknameValue()))
		return false
	}
	if !a.IsEnterpriseSession() {
		return false
	}
	log.Printf("scheduler: %s 处于企业上下文（token_source=enterprise_switch），跳过行为类任务",
		logfmt.Label(a.UID, a.NicknameValue()))
	return true
}

// poke 非阻塞发一次唤醒信号（已有待处理信号则忽略，语义等价）。
func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// nextFire 返回 now 之后最近的一个整点触发时间；hours 为本地小时（0-23）。
func nextFire(now time.Time, hours []int) time.Time {
	var earliest time.Time
	for _, h := range hours {
		t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, now.Location())
		// 整点相等按「已过」处理并滚到次日 —— 这是**既有设计**，不是 bug（报告 #6 误报）：
		// TestNextFire 显式断言 `exact match should roll to next day`。改成重跑当刻
		// 会让「刚跑完立刻重算下一次」变成同一时点二次触发（签到/汇报都是幂等的，
		// 但白打一轮上游）。进程恰在 xx:00:00.000 启动的概率可忽略。
		if !t.After(now) {
			// 跨日必须**重建日期**（BUG-04）：Add(24h) 加的是绝对时长，碰上夏令时
			// 切换日会偏一小时（春季次日 09:00 变 10:00、秋季变 08:00），
			// 夜猫子那种窗口任务会提前触发、整轮白跑还计一次失败。
			t = time.Date(now.Year(), now.Month(), now.Day()+1, h, 0, 0, 0, now.Location())
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest
}

// taskKind 调度任务类型。
type taskKind int

const (
	taskCheckin taskKind = iota
	taskTravel
	taskActivity
	taskKeepalive
	taskGrowth
)

// String 任务族的稳定名字（落盘去重记录 / 日志用）。与面板的 Task* 常量同名。
func (k taskKind) String() string {
	switch k {
	case taskCheckin:
		return "checkin"
	case taskTravel:
		return "travel"
	case taskActivity:
		return "activity"
	case taskKeepalive:
		return "keepalive"
	case taskGrowth:
		return "growth"
	default:
		return "task"
	}
}

// 任务族键：面板包看不到未导出的 taskKind，手动入口按字符串共用同一把锁（bug P0-3）。
const (
	TaskCheckin   = "checkin"
	TaskTravel    = "travel"
	TaskActivity  = "activity"
	TaskKeepalive = "keepalive"
	TaskGrowth    = "growth"
	TaskBalance   = "balance"
	// TaskSweep 补领清扫族：后台 ticker 与面板按钮共用一锁，两路同时扇出会双倍打上游。
	TaskSweep = "sweep"
)

// taskKindKey taskKind → 任务族键。
func taskKindKey(k taskKind) string {
	switch k {
	case taskCheckin:
		return TaskCheckin
	case taskTravel:
		return TaskTravel
	case taskActivity:
		return TaskActivity
	case taskKeepalive:
		return TaskKeepalive
	case taskGrowth:
		return TaskGrowth
	}
	return ""
}

// TryBeginTask 尝试占用某个任务族；false = 上一轮还在跑。
// 面板手动入口用它决定回 409 还是开跑。
func (s *Scheduler) TryBeginTask(key string) bool {
	if key == "" {
		return true
	}
	m, _ := s.taskLocks.LoadOrStore(key, &sync.Mutex{})
	if !m.(*sync.Mutex).TryLock() {
		return false
	}
	// 占锁成功后同步计数：TaskRunning 只读这个计数，不再 TryLock 探测（审查 C7-003）。
	s.runningCounter(key).Add(1)
	return true
}

// runningCounter 取某任务族的「正在执行」计数器（懒建）。
func (s *Scheduler) runningCounter(key string) *atomic.Int32 {
	v, _ := s.taskRunning.LoadOrStore(key, &atomic.Int32{})
	return v.(*atomic.Int32)
}

// TaskRunning 报告某任务族当前是否在跑（**不**占锁）。
//
// 实现是读计数，不再是「试着 TryLock 再立刻释放」（审查 C7-003）：TryLock 探测
// 在「锁恰好空着」的瞬间会**真的把锁抢走**，与同一毫秒里排程的 TryBeginTask 撞车
// 时后者返回 false → 该族整轮被跳过，只留一行 log，当天不重试（missedToday 认为
// 已跑过）。面板每 2s 轮询一次，命中窗口虽小但后果是整天漏跑。
func (s *Scheduler) TaskRunning(key string) bool {
	if key == "" || s == nil {
		return false
	}
	v, ok := s.taskRunning.Load(key)
	if !ok {
		return false
	}
	return v.(*atomic.Int32).Load() > 0
}

// EndTask 释放 TryBeginTask 占用的任务族锁。
func (s *Scheduler) EndTask(key string) {
	if key == "" {
		return
	}
	if m, ok := s.taskLocks.Load(key); ok {
		m.(*sync.Mutex).Unlock()
		// 计数下限夹 0：EndTask 与 TryBeginTask 的配对由调用方保证（panel 恒为
		// 「Try 成功才 defer End」），但少一次 Begin 不该把计数打成负数让
		// TaskRunning 永久误报「在跑」。
		for {
			c := s.runningCounter(key)
			cur := c.Load()
			if cur <= 0 || c.CompareAndSwap(cur, cur-1) {
				break
			}
		}
	}
}

// plannedSlot 一类任务的下一个触发时点（零时点 = 未配小时数 = 不跑）。
type plannedSlot struct {
	kind taskKind
	at   time.Time
}

// enabledSlots 枚举启用任务族的下一个触发时点，是「有哪些任务族」的唯一口径。
// nextWake（排程）与 missedToday（启动补跑）共用：两处各写一份枚举，正是
// 「同一件事两套纪律」的温床——新增第七类任务时漏改一处，补跑会静默少一类，
// 而这类缺口在日志里看不见（sheng-du0521 的「三十号误杀」复盘同源）。
func (s *Scheduler) enabledSlots(now time.Time) []plannedSlot {
	type spec struct {
		off   bool
		hours []int
		kind  taskKind
	}
	s.schedMu.Lock()
	specs := []spec{
		{s.cfg.CheckinDisabled, s.cfg.CheckinHours, taskCheckin},
		{s.cfg.TravelDisabled, s.cfg.TravelHours, taskTravel},
		{s.cfg.ActivityDisabled, s.cfg.ActivityHours, taskActivity},
		{s.cfg.KeepaliveDisabled, s.cfg.KeepaliveHours, taskKeepalive},
		{s.cfg.GrowthDisabled, s.cfg.GrowthHours, taskGrowth},
	}
	s.schedMu.Unlock()

	out := make([]plannedSlot, 0, len(specs))
	for _, sp := range specs {
		if sp.off {
			continue
		}
		out = append(out, plannedSlot{kind: sp.kind, at: nextFire(now, sp.hours)})
	}
	return out
}

// missedToday 返回「今天的时点已全部过去」的启用任务族（下一次触发已落到别的日子）。
// 进程停机跨过时点后重启时用它补跑——迟到唤醒补跑只管「进程活着、timer 被睡眠冻结」，
// 管不到进程本身没在跑。各任务按天幂等（夜猫子等窗口类自带守卫），补一轮无副作用。
//
// shortcut: 判据只看「下一次触发是否落在今天」，跨零点窗口（夜猫子 23:00–08:00）
// 若在 00:00–08:00 之间重启，昨夜那一轮不会被补——真有这种重启再升级判据。
func (s *Scheduler) missedToday(now time.Time) []taskKind {
	var out []taskKind
	for _, sl := range s.enabledSlots(now) {
		if sl.at.IsZero() {
			continue // 未配小时数：本来就不跑
		}
		if sl.at.Year() != now.Year() || sl.at.YearDay() != now.YearDay() {
			if s.ranToday(sl.kind, now) {
				continue // 今天已补跑过一轮：重启不该再把同样的请求打一遍
			}
			out = append(out, sl.kind)
		}
	}
	return out
}

// nextWake 返回 now 之后最近的唤醒时刻，以及该时刻需要执行的全部任务。
// 多类任务若配到同一小时（如签到与旅行都含 9），该时刻多类任务需一并执行。
// 已显式禁用的任务不进候选（nextFire 对其零值返回零时间，nextWake 再跳过零时点）。
// 排程参数在 schedMu 下快照，与 Reconfigure 的并发写隔离。
func (s *Scheduler) nextWake(now time.Time) (time.Time, []taskKind) {
	slots := s.enabledSlots(now)
	var earliest time.Time
	for _, sl := range slots {
		if sl.at.IsZero() {
			continue
		}
		if earliest.IsZero() || sl.at.Before(earliest) {
			earliest = sl.at
		}
	}
	if earliest.IsZero() {
		return time.Time{}, nil
	}
	var kinds []taskKind
	for _, sl := range slots {
		if !sl.at.IsZero() && sl.at.Equal(earliest) {
			kinds = append(kinds, sl.kind)
		}
	}
	return earliest, kinds
}

// wakeupGraceDelay 迟到唤醒补跑的派发前网络宽限：Windows Modern Standby exit 后
// 网络栈/DNS 1-2s 才恢复（issue #152 实测 dial tcp lookup no such host 与
// Kernel-Power 507 standby exit ≤1s 重合），宽限 5s 覆盖 90%+ 唤醒场景。
// 只对迟到补跑生效（准点触发零延迟），零配置。测试可缩短（与
// travelAccountDelay「测试可置 0」同口径）。
var wakeupGraceDelay = 5 * time.Second

// wakeupLateThreshold 迟到判定阈值：now 晚于槽位计划时刻超过 1s 才算迟到补跑。
// 毫秒级抖动（timer 正常触发的偏移量级）不算，避免准点触发被误宽限。
const wakeupLateThreshold = 1 * time.Second

// awaitWakeupGrace 迟到唤醒补跑派发前的网络宽限：槽位时刻已过点超过阈值
// （机器刚从睡眠唤醒）时先等满 wakeupGraceDelay 让网络栈/DNS 就绪再派发。
// 准点/阈值内抖动零延迟直接放行。ctx 取消立即返回 false（优雅停机不等宽限
// 睡满，本批放弃，下轮 nextWake 照旧从"现在"起算）。返回是否继续派发。
func awaitWakeupGrace(ctx context.Context, planned time.Time) bool {
	if late := time.Since(planned); late <= wakeupLateThreshold {
		return ctx.Err() == nil // 准点触发：零延迟放行
	}
	log.Printf("wakeup grace %s: late catch-up for slot %s", wakeupGraceDelay, planned.Format("15:04"))
	return sleepCtx(ctx, wakeupGraceDelay)
}

// wallclockCheckStep 墙钟校验段长：等待槽位时单次 timer 的最大时长，每段醒来用
// 墙钟重判是否到点。值是「时点精度」与「空闲唤醒频率」的折中——60s 段内时点
// 偏差上限 60s，对签到/保活类任务足够。
const wallclockCheckStep = time.Minute

// slotWake waitSlot 的三态结果。
type slotWake int

const (
	slotFired  slotWake = iota // 墙钟已到达计划时点：补跑本批
	slotRearm                  // 排程已变（Reconfigure）：上层重算下一次唤醒
	slotCancel                 // ctx 取消：上层优雅退出
)

// waitSlot 分段等待到 next 的**墙钟**时刻（next 由 nextFire 用 time.Date 构造、
// 不携带单调读数，time.Until 对它是纯墙钟差）。
//
// 为什么不一把 time.NewTimer(time.Until(next)) 睡到底：timer 的等待基于单调时钟，
// macOS / Windows Modern Standby 睡眠会冻结它——睡眠时长不足整个等待时，fire
// 被顺延「睡眠时长」（墙钟已过点、timer 还要继续等），时点被错过且不会立即补跑；
// 睡眠时长超过整个等待时倒是无害的（唤醒瞬间 timer 到期，awaitWakeupGrace 补跑）。
// 分段睡、每段醒来用墙钟重判，把冻结的影响限制在一段之内：睡眠结束后的第一段
// 末尾必然发现「墙钟已越过时点」并立即补跑，偏差上限 = step + 睡眠落段余量。
//
// ctx 取消 / rearmSchedule（在线改配置重排）在每段的 select 里随时返回，段长
// 不影响两者响应性。返回三态见 slotWake。
func (s *Scheduler) waitSlot(ctx context.Context, next time.Time, step time.Duration) slotWake {
	for {
		wallRemain := time.Until(next)
		if wallRemain <= 0 {
			return slotFired
		}
		d := wallRemain
		if d > step {
			d = step
		}
		timer := time.NewTimer(d)
		select {
		case <-ctx.Done():
			timer.Stop()
			return slotCancel
		case <-s.rearmSchedule:
			timer.Stop()
			return slotRearm
		case <-timer.C:
			// 段末回到循环顶用墙钟重判：正常推进时若干段后到点；单调时钟被
			// 睡眠冻结时，墙钟大幅前进，至多一段之后即到点补跑。
		}
	}
}

// Run 主循环，阻塞直到 ctx 取消。
// Reconfigure 触发 rearmSchedule 时提前唤醒重算（新时点/开关立即生效）。
func (s *Scheduler) Run(ctx context.Context) {
	// 停机要等在飞批次收尾（审查 C7-006/P-08）：到点批次是后台 goroutine，此前
	// Run 返回时它们仍在写上游，进程被硬杀在「签到到一半 / 保活轮换 RT 到一半」，
	// runstamps 标记也可能写一半。这里限时等待——上游慢时不能把停机窗口拖成无限。
	defer s.waitBatches(batchShutdownWait)
	// 启动补跑：进程停机（部署 / 重启 / 崩溃）跨过今天的时点，迟到唤醒补跑救不了
	// ——它只管进程活着时 timer 被睡眠冻结。这里补一轮：各任务按天幂等，
	// 窗口类（夜猫子）自带守卫，重复一轮不会打出无意义请求。
	// 用 cst.Now()（review #11）：主循环的时点一律按 CST 解释（nextFire 用入参的
	// Location 构造时刻）。此处传 time.Now() 时，UTC 容器/海外 VPS 上
	// checkin_hours=[9] 会被解释成本地 09:00（CST 17:00），日界也按本地日算 ——
	// 启动补跑在错误的时刻触发/漏触发，补跑标记的「今天」与上游自然日错位。
	if missed := s.missedToday(cst.Now()); len(missed) > 0 {
		log.Printf("启动补跑：%v（今天的时点已过）", missed)
		if !sleepCtx(ctx, wakeupGraceDelay) {
			return // 开机瞬间网络/DNS 可能未就绪（同 issue #152 的宽限口径）
		}
		if done := s.runBatch(ctx, missed); len(done) > 0 {
			s.markRan(done, cst.Now())
		}
	}
	for {
		// 用北京时间算时点（misakano7545 `025cc107`）：上游的「今天」是北京自然日，
		// 而网关可能跑在 UTC 主机上 —— 配 activity_hours=[10] 实际会在 CST 18:00 跑。
		next, kinds := s.nextWake(cst.Now())
		if next.IsZero() {
			// 四类任务全部禁用：不空转，等重排通知（在线改配置重新启用）或退出信号。
			select {
			case <-ctx.Done():
				return
			case <-s.rearmSchedule:
				continue
			}
		}
		switch s.waitSlot(ctx, next, wallclockCheckStep) {
		case slotCancel:
			return
		case slotRearm:
			continue // 排程已变：重算下一次唤醒
		case slotFired:
			// 到点任务在排程时确定（不依赖唤醒时刻的小时数），迟到唤醒也不会漏跑。
			// 迟到唤醒（睡眠跨过槽位时刻，timer 在唤醒瞬间才到期）先等网络宽限：
			// 唤醒瞬间 DNS 未就绪，零宽限派发等于把唯一一次补跑机会打在注定失败
			// 的窗口里（issue #152）；准点触发零延迟不受影响。
			if !awaitWakeupGrace(ctx, next) {
				return // ctx 取消：放弃本批，优雅退出
			}
			// 唤醒时全部并行派发：每类一个 goroutine，慢任务族（如活跃上报
			// 多号 × 间隔 ≈ 数分钟睡眠）不再阻塞同槽其他任务族；返回前等全部
			// 任务收尾（下一轮 nextWake 照旧从"现在"起算，多轮重叠的风险与
			// 串行版相同——nextWake 只挑现在之后的时点）。
			// 异步派发（bug #13）：runBatch 末尾 wg.Wait() 会阻塞主循环，主循环随后用
			// time.Now() 重算下一次唤醒 —— 若这批任务跨过了下一个时点，那次直接被跳过
			// （checkin 末尾串跑 streak 管家 + 800ms/号节流，46 号就是数分钟）。
			// 改为后台跑，主循环立刻回到 waitSlot 继续等下一个时点；
			// 同族任务重入由 runBatch 内部的任务族互斥语义承担（各族自身幂等）。
			// 正常排程也要写补跑标记（review #20）：此前 markRan 只在启动补跑
			// 分支调用，当天 09:00 正常跑完后重启，missedToday 仍认为「时点已过且
			// 未补跑」→ 再对全池打一轮。现在每批跑完即记账，一天重启多次不再翻倍。
			s.batchWG.Add(1) // 先 Add 再 go：避免 Run 侧的 Wait 与派发交错（审查 C7-006）
			go func(kinds []taskKind) {
				defer s.batchWG.Done()
				// 只标记**真正跑完**的族（见 runBatch 返回值的语义）：此前无论跳过
				// 还是被取消都记「今天已跑」，一次重启窗口就能吃掉当天一整轮签到/保活。
				if done := s.runBatch(ctx, kinds); len(done) > 0 {
					s.markRan(done, cst.Now())
				}
			}(kinds)
		}
	}
}

// batchShutdownWait 停机时等在飞排程批次的上限（审查 C7-006/P-08）。
// 取 5s：run.sh 的停机预算只有 8s，等满也不能把它吃掉；上游慢的批次本来就该被
// 放弃（各族幂等，下次排程/重启补跑会重来）。
const batchShutdownWait = 5 * time.Second

// waitBatches 限时等待在飞排程批次收尾（审查 C7-006/P-08）。
//
// 超时后放弃等待并记 WARN：调用方（Run）此时已经在返回路径上，进程即将退出，
// 唯一正确的事是让日志说清楚「哪些批次被强杀」，而不是无限期拖住停机。
func (s *Scheduler) waitBatches(d time.Duration) {
	done := make(chan struct{})
	go func() {
		s.batchWG.Wait()
		close(done)
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		log.Printf("WARN: scheduler: 停机等待 %s 后仍有排程批次在跑，放弃等待（各族幂等，下次补跑）", d)
	}
}

// runBatch 并行派发一批任务（同一唤醒时刻的多类任务），等全部完成返回。
// ctx 取消时由各任务内部的可取消等待快速收尾。
//
// 返回**真正执行完成**的族：任务族互斥抢不到（上一轮仍在跑）、panic 兜底、
// ctx 已取消三种情况都不算完成。调用方只对这些族写「今天已跑」标记 ——
// 此前无条件 markRan，一次重启窗口（09:00 触发时收到 SIGTERM，goroutine 秒退）
// 就会写下 checkin=今天，重启后 missedToday 判定「已补跑」，当天整轮签到不再执行，
// 而且没有任何报错。
func (s *Scheduler) runBatch(ctx context.Context, kinds []taskKind) []taskKind {
	var wg sync.WaitGroup
	var mu sync.Mutex
	done := make([]taskKind, 0, len(kinds))
	for _, k := range kinds {
		wg.Add(1)
		go func(k taskKind) {
			defer wg.Done()
			// 任务族互斥（bug P0-3）：此前 runBatch 完全没锁，而签到/活跃一轮在慢上游
			// 下可达几十分钟，跨过下一个时点就两批并发跑同一批账号 —— 重复签到、
			// 重复上报、日志与状态互相覆盖，还更容易触发上游 WAF 频控。
			key := taskKindKey(k)
			if !s.TryBeginTask(key) {
				log.Printf("scheduler: %s 上一轮仍在执行，跳过本轮", key)
				return
			}
			defer s.EndTask(key)
			// panic 兜底：这些 goroutine 不是 net/http 起的，Go 不会替它们 recover，
			// 一次 panic 打死的是整个网关（与上一轮修的任务队列同类问题）。
			defer func() {
				if r := recover(); r != nil {
					log.Printf("ERR: scheduler: %s 执行 panic: %v", key, r)
				}
			}()
			switch k {
			case taskCheckin:
				s.RunCheckinNowCtx(ctx, true)
			case taskTravel:
				s.RunTravelNowCtx(ctx, true)
			case taskActivity:
				s.runActivity(ctx, true)
			case taskKeepalive:
				// 排程路径必须走 selective（审查 E5）：此前调的是公开入口
				// `RunKeepaliveNowCtx(ctx, true)`，而它固定 selective=false —— 于是
				// `keepalive_refresh_window`（main 注入、面板可热改）在生产路径**完全没生效**，
				// 每天 22:00 仍给全池每个号换一次 RT（46 号 = 46 次），正是 PR #244 想避免的
				// 风控面。公开入口保持「手动 = 全量」的语义不动，排程走这个内部方法。
				s.runKeepalive(ctx, true, true)
			case taskGrowth:
				// 成长任务队列：回调在 panel 侧异步启动（返回不等执行完），nil 未挂载则跳过。
				s.schedMu.Lock()
				hook := s.cfg.GrowthHook
				s.schedMu.Unlock()
				if hook != nil {
					hook()
				}
			}
			// 到这里说明这个族真的跑完了（没被互斥挡、没 panic）。ctx 已取消的话
			// 各任务族是「收尾返回」而非「跑完」，不能算数。
			if ctx.Err() == nil {
				mu.Lock()
				done = append(done, k)
				mu.Unlock()
			}
		}(k)
	}
	wg.Wait()
	return done
}

// sleepCtx 可取消的等待：ctx 取消立即返回 false（优雅停机不必等限速睡醒），
// 等满返回 true。d<=0 立即放行。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// RunCheckinNow 立即对所有账号执行签到 + 余额刷新 + 解冻。
// 冷却中的账号也参与（签到就是为了解冻它们）；禁用账号默认跳过——
// 若 schedule.include_disabled_in_tasks 打开则一并执行（禁用只关选号，不停保号）。
// 旅行已从签到剥离为独立排程（travel_hours），不再搭签到便车。
// 末尾追加连登管家（streak.go）：可兑换档位自动兑换 + 抽奖次数自动抽完——
// 连登兑换按天数解锁，挂在每日签到后即「到天数那天自动完成兑换→抽奖闭环」。
// checkinAccountDelay 全量签到的账号间节流（issue ISSUE-04）。
// 每个号两次上游调用，46 号部署一次签到就是 92 个请求连发 → 上游频控 → WAF 403
// → 账号软冷却 → 次日再撞，形成自激。与 travel/activity 的 800ms 同口径；
// 测试把它置 0。
var checkinAccountDelay = 800 * time.Millisecond

func (s *Scheduler) RunCheckinNow() {
	s.RunCheckinNowCtx(context.Background(), false)
}

// RunCheckinNowCtx 带 ctx 的全量签到（bug #11）：账号间节流用传入 ctx，
// SIGTERM / 停机时不必把剩余账号的 0.8s 全睡完（此前传 Background，
// sleepCtx 永远返回 true，`if !... { return }` 是死代码）。
func (s *Scheduler) RunCheckinNowCtx(ctx context.Context, spread bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	expiringSoon := s.ExpiringSoonWindow()
	includeDisabled := s.includeDisabledInTasks()
	var pending []string // 瞬时失败、待 10/40 分钟补签的账号
	plan := s.spreadPlan(taskCheckin, spread, cst.Now())
	for _, st := range plan.order(s.cfg.Pool.List()) {
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.RefreshTokenValue() == "" {
			continue
		}
		// 账号级摊开（issue #45 方案 A）：等本号在窗口内的偏移时刻再动手；
		// 没配摊开窗口时回落到签到族的固定间隔（见 accountPace）。
		//
		// **必须放在国际版分支之前**（审查 E4）：此前 global 号在这里 `continue`，
		// 完全跳过下面的 accountPace —— 一个池子里只要国际号占多数，它们就会在同一秒
		// 连发，正是 checkinAccountDelay 要防的 WAF 频控形态。
		if !s.accountPace(ctx, plan, st.UID, checkinAccountDelay) {
			return // 停机/取消：不再把剩余账号的等待全睡完
		}
		// 国际版签到：**不是**「无签到体系」—— checkin-activity-status 与
		// daily-checkin 两个端点在国际域都存在（2026-10-29 复验：前者 200，后者在
		// 活动未开启时 400 code=10001），国际客户端源码里也有 checkinStatus /
		// claimDailyCheckin 两个方法。与 CN 的差别只在**判据**：国际版活动长期处于
		// 未配置状态（active=false），盲发写请求只会每天撞一次 10001、白多一次风控面。
		// 故国际版走「先查 status，仅 active 且当日未签才 claim」（见 checkin_global.go）。
		if a.IsGlobal() {
			// 国际版签到（审查 C7-085：改为带 ctx 与返回值，瞬时失败也进补签队列）。
			done, err := s.checkinGlobal(ctx, a)
			if !done && err != nil && upstream.IsTransientBilling(err) {
				pending = append(pending, st.UID)
			}
			// **不 continue**（审查 C7-002 / 10.13 P-07）：global 号的权威余额只由
			// 5 分钟余额刷新覆盖，签到轮次跳过余额查询 → credit_floor 与面板额度在
			// 「余额循环被关停 / 被族锁跳过」时长期陈旧，而且与下面 CN 分支的语义不
			// 对称（企业号明确写了「不 continue」的理由）。余额口径按 realm 分流
			// （upstream.UserResourceDetailedWithExpiryCtx 的 globalOn 分支走
			// summary 三件套），不会拿 CN 的 Accounts 树去解析国际号。
		} else if a.SupportsPersonalEndpoints() {
			// 企业版无签到体系：上游对 POST /v2/billing/meter/daily-checkin 直接
			// 400 code 10001「企业账号不支持该操作」。跳过签到，但**不 continue**——
			// 下方余额查询照常跑（企业额度走 get-enterprise-user-usage 口径，且是
			// credit_floor 判定与面板额度展示的唯一数据源）。
			done, err := s.checkinOne(ctx, a, st.UID)
			// 瞬时失败（上游 500 + 「请稍后重试」）收进补签队列：2s/4s 的内联重试
			// 覆盖不了分钟级沉降，而错过后要等 12 小时后的下一次排程。
			if !done && err != nil && upstream.IsTransientBilling(err) {
				pending = append(pending, st.UID)
			}
		}
		// 分桶查余额：配置窗口内的积分单独标记，同时记录最早未来到期批次。
		remain, total, expiring, earliestAt, earliestRemaining, err := s.cfg.Upstream.UserResourceDetailedWithExpiryCtx(ctx, a, expiringSoon)
		if err != nil {
			log.Printf("user-resource %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			continue
		}
		s.cfg.Pool.ReenableIfCredits(st.UID, remain, total)
		s.cfg.Pool.SetCreditsDetailed(st.UID, remain, total, expiring, earliestAt, earliestRemaining)
	}
	// 补签只在本批结束后起一次后台循环（ctx 取消即退，不阻塞返回）。
	if queued := s.queueCheckinRetry(pending); len(queued) > 0 {
		go s.checkinRetryLoop(ctx, queued)
	}
	// 连登管家与主循环共用 ctx：账号间节流被取消（停机/客户端断连）时整轮都不会执行。
	// 此前静默跳过，日志里看不出「连登这轮为什么没跑」（报告 #13）。
	if ctx.Err() != nil {
		log.Printf("scheduler: 签到主循环已取消，连登管家本轮跳过: %v", ctx.Err())
	} else {
		s.RunStreakBonusNowCtx(ctx)
	}
}

// RunActivityNow 立即对池内所有可用账号执行一次对话活跃上报。
// 禁用账号默认跳过（schedule.include_disabled_in_tasks 打开时一并上报）；
// 无 AccessToken 的跳过；账号间限速 activityAccountDelay。
// CN 与 global 账号**都上报**（PR #45 实测国际版 /v2/report 在 workbuddy.ai 上
// code=0 OK，点亮连登）；一条上报同时点亮 growth 连登 + 解锁 first_buddy 任务。
// 上报成功后续跑 streak 自检（checkActivityStreak）：回读连登天数，发现
// 「上报 200 但 streak 没涨」的静默丢弃（只读 oracle，不做重试）。
// RunActivityNow 是无 ctx 的外部入口（面板/测试一次性触发）；排程主循环走
// runActivity（ctx 取消时立即放弃剩余账号，不等限速睡满）。
func (s *Scheduler) RunActivityNow() {
	s.runActivity(context.Background(), false)
}

// runActivity 活跃上报遍历，随 ctx 取消立即退出。
func (s *Scheduler) runActivity(ctx context.Context, spread bool) {
	includeDisabled := s.includeDisabledInTasks()
	// 网页腿的整批预算（审查 C7-070）：单号 180s 串行，46 号最坏 2.7 小时，
	// TaskActivity 族锁被长期占用。截止时刻在循环开头算一次，超出后本批不再跑腿，
	// 但**活跃上报照旧**（两条腿在上游各自独立，缺一条不该连带丢掉另一条）。
	webDeadline := s.webActivityBatchDeadline(cst.Now())
	webBudgetLogged := false
	plan := s.spreadPlan(taskActivity, spread, cst.Now())
	for _, st := range plan.order(s.cfg.Pool.List()) {
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.AccessTokenValue() == "" {
			continue
		}
		if s.skipBehaviorTask(a) {
			continue
		}
		// 企业版跳过活跃上报：/v2/report 本身返回 200（不报错），但它唯一的作用是
		// 点亮 growth 连登天数 / 解锁 first_buddy 领养——这两者对企业号都是 403
		// （「growth system is only available for personal users」），即**零收益**。
		// 该类"静默无效"最易被忽略（日志无异常），故显式跳过，不给上游多发一次请求。
		if !a.SupportsPersonalGrowth() {
			continue
		}
		// global 账号同样上报（PR #45 实测国际版 /v2/report 在 workbuddy.ai 上 code=0 OK，
		// 点亮连登）；realmBase 路由/头由 upstream.billingJSON/BillingHeaders 按 realm 切，
		// 无需改动 upstream。此处曾按「D4 门控：global 无活跃体系」跳过 global，实测该
		// 判断不成立——国际版 /v2/report 可用，跳过即国际版账号永远点不亮连登（上游
		// a190252 同口径修复）。checkin/travel 的 global 门控不受影响，仍跳过。
		// 账号级摊开（review #3）：等本号在窗口内的偏移时刻；未配窗口时回落到
		// 活跃上报族的固定间隔（见 accountPace）。
		if !s.accountPace(ctx, plan, st.UID, activityAccountDelay) {
			return // 优雅停机：不等限速睡满，剩余账号下轮再报
		}
		// 拼上账号标识（bug #12）：原来是纯毫秒时间戳，46 个号里同毫秒处理 2 个以上
		// 就拿到**同一个** conversation id —— 上游按 conversation 聚合活跃事件，
		// 重复 id 可能被去重/合并，表现为"报了 N 个号，连登只涨了一部分"。
		cid := session.NewConversationID()
		if err := s.cfg.Upstream.ReportChatActivity(a, cid, ""); err != nil {
			log.Printf("activity %s: %v", logfmt.Label(a.UID, a.NicknameValue()), err)
			continue
		}
		s.checkActivityStreak(a) // 上报成功 → 回读 streak 自检
		// 国际版另有网页通道腿（issue #111）：上报只点亮连登，每日 30/50 积分认的是
		// 「跑完的网页 agent 会话」。**放在上报之外** —— 上报偶发失败不该连带丢掉当日
		// 积分（两条腿在上游是各自独立的判据）。国内版在 runWebActivityLeg 内部按
		// IsGlobal 直接返回，零上游调用。
		if !s.webActivityDisabled() {
			if !webDeadline.IsZero() && !time.Now().Before(webDeadline) {
				if !webBudgetLogged {
					log.Printf("INFO: activity: 网页通道腿本批预算 %s 已用完，剩余账号本批跳过（下一个时点再跑）", webActivityBatchBudget)
					webBudgetLogged = true
				}
			} else {
				s.runWebActivityLegWithin(ctx, a, webDeadline)
			}
		}
	}
}

// SetWebActivityDisabled 热改国际版网页活跃腿开关（面板保存配置后调用）。
func (s *Scheduler) SetWebActivityDisabled(disabled bool) {
	s.schedMu.Lock()
	s.cfg.WebActivityDisabled = disabled
	s.schedMu.Unlock()
}

// webActivityDisabled 读开关（schedMu 保护：Reconfigure 可热改）。
func (s *Scheduler) webActivityDisabled() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.WebActivityDisabled
}

// checkActivityStreak 上报成功后回读连登天数（只读 oracle，发现静默失败）。
// 背景：REPORT-active-map.md §2 实测「上报 200 但静默丢弃」（缺 userId 时 progress 不动），
// 上报 200 ≠ streak 计分——需要回读验证闭环。
// 异常检测口径：days==0 → warn（report OK but streak.days=0 (silent drop?)）；
// GET 失败 → warn 但不影响主流程（上报本身已成功，按天幂等，不做重试）。
// 日志每号一行、一眼可 grep：`activity %s: streak days=%d`（成功也打，方便对账）。
// 返回 true 表示「上报 OK 但 streak 可疑」（days==0 或回读失败），供测试断言。
func (s *Scheduler) checkActivityStreak(a *auth.Auth) bool {
	days, err := s.cfg.Upstream.GrowthStreak(a)
	if err != nil {
		log.Printf("activity %s: streak check failed (report OK): %v", logfmt.Label(a.UID, a.NicknameValue()), err)
		return true
	}
	if days == 0 {
		log.Printf("activity %s: report OK but streak.days=0 (silent drop?)", logfmt.Label(a.UID, a.NicknameValue()))
		return true
	}
	log.Printf("activity %s: streak days=%d", logfmt.Label(a.UID, a.NicknameValue()), days)
	return false
}

// RunKeepaliveNow 立即对所有账号刷新 token；session 死亡的自动禁用。
// 禁用账号默认跳过；若 schedule.include_disabled_in_tasks 打开，禁用号也会续期 token
// （这是轮换用法下把闲置号保持可用的关键），但**不再对已禁用的号重复计数 12153**——
// 它已经是终态，再计一次只会打出一行「— 禁用」的误导日志。
// 12153 禁用走 Pool.NoteSessionDead 的**连续计数**语义：一次刷新失败不再立即杀号，
// 连续 sessionDeadThreshold 次（3 次）才禁用（P0-1：13 个 disabled 号全是历史误判）。
// 刷新成功 → ClearSessionDead 清计数（错误判定的账号有复活路径）。
// keepaliveAccountDelay 账号间节流（变量供测试缩短）。
// 签到/旅行/活跃/夜猫子/连登兑换都有同款延迟，唯独 keepalive 是裸循环 ——
// 46 个号在 22:00 一次性连发 46 个 refresh，正是仓库多处注释列为 WAF 频控
// 触发条件的形态（bug 7）。
var keepaliveAccountDelay = 800 * time.Millisecond

// accountDelay 账号遍历型任务的账号间等待：配置了 schedule.account_spread_seconds
// 就用它，否则回落**该任务自己的**延迟变量（misakano7545 `3dfe46c3` issue #45）。
//
// fallback 必须按任务传入，不能统一成一个常量：测试靠把 activityAccountDelay /
// travelAccountDelay 置 0 来免等待，统一后测试会**真的睡**（整包跑成分钟级）。
func (s *Scheduler) accountDelay(fallback time.Duration) time.Duration {
	if s.cfg.AccountSpreadSeconds > 0 {
		return time.Duration(s.cfg.AccountSpreadSeconds) * time.Second
	}
	return fallback
}

// accountPace 账号间节奏：spread 计划优先（窗口内错峰），计划为空（未配置
// schedule.account_spread_seconds / 手动触发）时回落到**该任务族的固定间隔**。
//
// 为什么必须有回落：四个 xxxAccountDelay 变量此前只有 streak 一个调用点，四类任务
// 全靠 spreadPlan —— 而 account_spread_seconds 在 config.json / config.example.json
// 里都没配，spreadPlan 恒返回 nil、wait 恒立即返回。于是默认部署下签到/活跃/保活/
// 旅行是**全池同秒连发**（46 个号背靠背，runKeepalive 还是 46 次 refresh 连发），
// 正是本文件自己写的那条自激链：连发 → 上游频控 → WAF 403 → 软冷却 → 次日再撞。
//
// fallback 按任务传入（测试靠把四个变量置 0 免等待，统一成一个常量会让用例真睡）。
func (s *Scheduler) accountPace(ctx context.Context, plan *accountSpread, uid string, fallback time.Duration) bool {
	if plan != nil {
		return plan.wait(ctx, uid)
	}
	return sleepCtx(ctx, s.accountDelay(fallback))
}

// RunKeepaliveNow 无 ctx 版本（保留给旧调用方）。
func (s *Scheduler) RunKeepaliveNow() { s.RunKeepaliveNowCtx(context.Background(), false) }

// RunKeepaliveNowCtx 带 ctx：停机时可打断，账号之间做节流。
// RunKeepaliveNowCtx 带 ctx 的**全量**保活（面板/外部手动入口）：selective=false 恒刷新
// 全池，不受 keepalive_refresh_window 限制。
//
// 注意别拿它当排程路径用（审查 E5）：排程要的是「只刷快过期的号」，那条路走
// runKeepalive(ctx, spread, true)。此前 runBatch 误用了本方法，导致临期窗口配置零效果。
func (s *Scheduler) RunKeepaliveNowCtx(ctx context.Context, spread bool) {
	s.runKeepalive(ctx, spread, false)
}

// runKeepalive 保活遍历。
//
// selective=true（排程到点）时只刷新「剩余有效期 <= keepalive_refresh_window」的账号
// （移植上游 PR #244）：350+ 号每天全量换 RT 既没必要也放大风控面。
// NeedsRefresh 对已过期 / 无 expiry 恒真，天然兜底。
func (s *Scheduler) runKeepalive(ctx context.Context, spread, selective bool) {
	includeDisabled := s.includeDisabledInTasks()
	plan := s.spreadPlan(taskKeepalive, spread, cst.Now())
	for _, st := range plan.order(s.cfg.Pool.List()) {
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.RefreshTokenValue() == "" {
			continue
		}
		// 临期窗口门控（PR #244）：排程路径只刷快过期的号；手动入口恒全量。
		// 窗口 <= 0 视为不过滤（等价全量）—— 配置 normalize 会拒绝 <=0，但裸用
		// Config 的测试/嵌入路径不该因此变成「一个都不刷」。
		if selective {
			if w := s.keepaliveRefreshWindow(); w > 0 && !a.NeedsRefresh(w) {
				continue
			}
		}
		// 账号级摊开：等本号在窗口内的偏移时刻；未配窗口时回落到保活族的固定间隔
		// （保活是 46 次 refresh 连发，最需要节流的一族，见 accountPace）。
		if !s.accountPace(ctx, plan, st.UID, keepaliveAccountDelay) {
			return // 停机/取消：立刻退出
		}
		// 账号级族锁（审查 E4）：余额 401 的求证刷新也抢这一把（见 balance_401.go），
		// 两条路径并发轮换同一个 RT 会让后到的那个拿着已作废的 RT 去换 → 健康号被判死。
		if !s.TryBeginAccountTask(st.UID, TaskKeepalive) {
			continue // 该号正在别处刷新：本轮让位
		}
		err := s.cfg.Upstream.RefreshToken(a)
		s.EndAccountTask(st.UID, TaskKeepalive)
		if err != nil {
			var ue *upstream.Error
			// refresh token 失效 ≠ 账号不可用：AT 还没过期时 chat 仍正常（issue #83）。
			// 这种号既不计 session dead（连续 3 次保活就会禁用掉健康号），也不打 WARN——
			// 面板的错误汇总按 WARN 聚合，打 WARN 会让「保活失败」一直挂在页面上。
			if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead && upstream.SessionDeadButUsable(a) {
				s.cfg.Pool.MarkRenewDead(st.UID, upstream.RefreshDeadKind(ue))
				log.Printf("INFO: keepalive %s: refresh token 已失效（%s）但 access token 仍有效，本轮跳过（对话仍可用）",
					logfmt.Label(st.UID, st.Nickname), upstream.RefreshDeadKind(ue))
				continue
			}
			log.Printf("keepalive %s: %v", logfmt.Label(st.UID, st.Nickname), err)
			if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead && !st.Disabled {
				if s.cfg.Pool.NoteSessionDead(st.UID) {
					log.Printf("keepalive %s: 连续 %d 次 12153 session dead — 禁用", logfmt.Label(st.UID, st.Nickname), pool.SessionDeadThreshold())
				}
			}
			continue
		}
		s.cfg.Pool.ClearSessionDead(st.UID) // 刷新成功清误判计数，失败不该累计
		if err := a.SaveAtomicRetry(); err != nil {
			log.Printf("WARN: keepalive %s save: %v", logfmt.Label(st.UID, st.Nickname), err)
		}
	}
}

// RunBalanceRefreshNow 并发查询余额并更新池内 credits。
// 账号范围：默认跳过禁用账号；schedule.include_disabled_in_tasks 打开时一并刷新
// （轮换用法下据此判断下一个该启用谁）。注意 ReenableIfCredits 对 disabled 是
// no-op，所以本开关**不会**导致禁用号被自动解冻——它只让已有账号的积分保持新鲜。
// 解冻语义与签到一致（ReenableIfCredits：余额 > 0 的冷却账号自动解冻），
// 但不做签到、不刷新 token——只让"积分"这个观测量保持新鲜。
// 供两类入口复用：后台周期任务（StartBalanceRefresh）与面板手动全量刷新。
// 余额刷新的活跃/空闲分档与渠道级 429 退避（上游 #366 → modelmux 的
// refreshIntervalOf / nextRateLimitState）。
//
// 为什么需要：此前每一轮（默认 5 分钟）都把全池启用号查一遍，不管它是刚服务过流量
// 还是闲了一整天。额度查询本身也是一次上游登录态请求：闲置号按活跃节奏查只会白烧
// 请求、并抬高被按查询频率限流的概率；真撞上 429 之后继续按原节奏刷，还会把限流
// 窗口越拖越长。
//
// 两条判据，都不新增对外配置：
//   - 分档：最近 balanceActiveWindow 内服务过流量（或当前在途）算活跃，每轮都刷；
//     其余算空闲，每 balanceIdleRefreshEvery 轮刷一次（首见的号立即刷）。
//   - 429 退避：同一 realm 连续 balanceRateLimitStreak 轮全部 429 → 整域停刷
//     balanceRateLimitBackoff，退避期内一次查询都不发；任意一次成功即清零。
const (
	// balanceIdleRefreshEvery 空闲号每几轮查一次余额（以 balanceInterval 为单位）。
	balanceIdleRefreshEvery = 3
	// balanceActiveWindow 判活跃的窗口：最近一次成功出站在这个窗口内即视为活跃。
	balanceActiveWindow = 30 * time.Minute
	// balanceRateLimitStreak 同一 realm 连续几轮余额查询全 429 后整域停刷。
	balanceRateLimitStreak = 2
	// balanceRateLimitBackoff 整域停刷时长。
	balanceRateLimitBackoff = 10 * time.Minute
)

// balanceRealmLimit 一个 realm 的余额查询 429 连击与退避截止（仅进程内，重启清零）。
type balanceRealmLimit struct {
	streak int
	until  time.Time
}

// balanceTickInterval 后台刷新的基准间隔。循环没起（测试 / 手动入口）时按配置缺省
// 5 分钟算，分档尺度不会因为 balanceInterval=0 退化成「永远到期」。
func (s *Scheduler) balanceTickInterval() time.Duration {
	if d := time.Duration(s.balanceInterval.Load()); d > 0 {
		return d
	}
	return 5 * time.Minute
}

// balanceAccountActive 报告账号最近是否还在服务流量（决定分档）。
func balanceAccountActive(st pool.Status, now time.Time) bool {
	if st.InFlight > 0 {
		return true
	}
	return !st.LastSuccessTime.IsZero() && now.Sub(st.LastSuccessTime) < balanceActiveWindow
}

// balanceDue 报告该账号本轮是否到期；到期即记账，同一轮里并发 goroutine 不会重复查。
func (s *Scheduler) balanceDue(uid string, active bool, now time.Time, interval time.Duration) bool {
	every := interval
	if !active {
		every *= balanceIdleRefreshEvery
	}
	s.balanceDueMu.Lock()
	defer s.balanceDueMu.Unlock()
	if t, ok := s.balanceDueAt[uid]; ok && now.Sub(t) < every {
		return false
	}
	if s.balanceDueAt == nil {
		s.balanceDueAt = make(map[string]time.Time)
	}
	s.balanceDueAt[uid] = now
	return true
}

// balanceLimitUntil realm 的 429 退避截止（零值 = 未退避）。
func (s *Scheduler) balanceLimitUntil(realm string, now time.Time) time.Time {
	s.balanceLimitMu.Lock()
	defer s.balanceLimitMu.Unlock()
	st := s.balanceLimit[realm]
	if st == nil || !st.until.After(now) {
		return time.Time{}
	}
	return st.until
}

// noteBalanceQueryResult 记一轮某个 realm 的查询结果（每轮只记一次，不是每号一次）：
// 429 累加连击、到阈值设置退避；任意成功清零。返回新设置的退避截止（未触发为零值）。
func (s *Scheduler) noteBalanceQueryResult(realm string, rateLimited bool, now time.Time) time.Time {
	s.balanceLimitMu.Lock()
	defer s.balanceLimitMu.Unlock()
	if s.balanceLimit == nil {
		s.balanceLimit = make(map[string]*balanceRealmLimit)
	}
	st := s.balanceLimit[realm]
	if st == nil {
		st = &balanceRealmLimit{}
		s.balanceLimit[realm] = st
	}
	if !rateLimited {
		st.streak, st.until = 0, time.Time{}
		return time.Time{}
	}
	st.streak++
	if st.streak < balanceRateLimitStreak {
		return time.Time{}
	}
	if !st.until.After(now) {
		st.until = now.Add(balanceRateLimitBackoff)
	}
	return st.until
}

// balanceRateLimited 报告余额查询失败是否属于上游限流（HTTP 429 或业务码限流）。
func balanceRateLimited(err error) bool {
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		return false
	}
	return ue.Status == http.StatusTooManyRequests || ue.Kind == upstream.ErrSoftRate
}

func (s *Scheduler) RunBalanceRefreshNow() { s.RunBalanceRefreshNowCtx(context.Background()) }

// RunBalanceRefreshNowCtx 带 ctx 的余额刷新（bug B14）：sem 抢占与账号间节流都可取消，
// 否则 SIGTERM 时可能卡在 sem 上直到超时。
//
// 这是**手动**入口（面板「刷新余额」）：不做人味化错峰 —— 人点的刷新本身就是人味，
// 而且让按钮背后的操作凭空慢出几十秒（错峰窗口可达 frac×间隔）毫无意义。
func (s *Scheduler) RunBalanceRefreshNowCtx(ctx context.Context) {
	s.runBalanceRefreshNowCtx(ctx, false, false)
}

// runBalanceRefreshDue 后台周期入口：只刷本轮到期的号（活跃/空闲分档），并整域跳过
// 429 退避中的 realm。面板手动刷新**不**走这里（人点的操作要立即全量生效）。
func (s *Scheduler) runBalanceRefreshDue(ctx context.Context) {
	s.runBalanceRefreshNowCtx(ctx, true, true)
}

// runBalanceRefreshNowCtx 实际执行体。spread=true 时按 humanize 窗口把账号起跑错开
// （仅后台周期路径用：要打散的是机械节拍，不是人点的操作）。
func (s *Scheduler) runBalanceRefreshNowCtx(ctx context.Context, spread, dueOnly bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	interval := s.balanceTickInterval()
	var wg sync.WaitGroup
	// 并发闸门（review P1-11）：此前每个账号一个 goroutine，46 个号就是 46 路并发
	// 打上游；余额刷新默认每 5 分钟一轮，多账号部署下会与 chat 请求争同一个出口
	// IP 的 WAF 频控窗口（仓库里多处为 WAF 403 做了专门设计，这里却是裸并发）。
	// 与面板 packages/syncNicknames 的 sem=3 同口径。
	sem := make(chan struct{}, 3)
	expiringSoon := s.ExpiringSoonWindow()
	includeDisabled := s.includeDisabledInTasks()
	// 账号遍历错峰窗口：量级 = frac×interval。仅后台周期路径启用（见入口注释）；
	// 未启用抖动时恒 0（全并发 = 旧行为）。
	//
	// roundStart 是本轮锚点：每号的起跑时刻 = 锚点 + 它自己的偏移，等待量取「距目标
	// 还差多少」。**不能**逐个 sleep 自己的偏移 —— 派发循环是串行的，偏移会累加：
	// 46 个号 × 平均 30s（60s 窗口）≈ 23 分钟一轮，比不错峰还糟（一轮间隔才 5 分钟，
	// 后面几轮全被任务族锁挡掉）。
	var stagger time.Duration
	var roundStart time.Time
	if spread {
		stagger = spreadIntervalStagger(time.Duration(s.balanceInterval.Load()), s.balanceJitterFrac())
		roundStart = time.Now()
	}
	// 每个 realm 本轮的结果（成功 / 429），轮末统一更新连击。
	type realmOutcome struct{ ok, limited bool }
	var outMu sync.Mutex
	outcomes := map[string]*realmOutcome{}
	noteRealm := func(realm string, err error) {
		outMu.Lock()
		defer outMu.Unlock()
		o := outcomes[realm]
		if o == nil {
			o = &realmOutcome{}
			outcomes[realm] = o
		}
		switch {
		case err == nil:
			o.ok = true
		case balanceRateLimited(err):
			o.limited = true
		}
	}
dispatch:
	for _, st := range s.cfg.Pool.List() {
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil {
			continue
		}
		realm := a.Realm()
		if dueOnly {
			if until := s.balanceLimitUntil(realm, now); !until.IsZero() {
				continue // 该域还在 429 退避里：连查都不查
			}
			if !s.balanceDue(st.UID, balanceAccountActive(st, now), now, interval) {
				continue
			}
		}
		// 取消时不要提前 return（bug #10）：已经起飞的 goroutine 还在跑并占着 sem，
		// 提前返回会让下一轮再建一个新 sem，老一批与新一批并发叠加 = 闸门失效。
		// 这里只跳出派发循环，末尾统一 wg.Wait()。
		// 账号级起跑错峰（人味化，humanize.go）：并发齐射改为窗口内逐号错开，消除
		// 「同一秒全池同动作」的时间指纹。窗口 = frac×interval（抖动关闭时为 0，
		// 行为与旧版逐字一致）。在抢 sem **之前**等：抢到再睡会占着并发槽空转。
		if stagger > 0 {
			// key 里带轮次（审查 C7-083，见 humanize.go 的 balanceStaggerKey）：
			// 此前 key 只有 "bal|"+uid，每轮同一账号的偏移完全相同，上游看到的仍是
			// 「同 IP 上 N 个号以完全相同的顺序与间隔刷新」。
			if wait := time.Until(roundStart.Add(spreadStaggerDelay(stagger, balanceStaggerKey(st.UID, roundStart)))); wait > 0 {
				if !sleepCtx(ctx, wait) {
					break dispatch // 取消：剩余账号下一轮再刷
				}
			}
		}
		select {
		case sem <- struct{}{}: // 限并发：满 3 路就等，不堆 goroutine
		case <-ctx.Done():
			break dispatch
		}
		wg.Add(1)
		go func(a *auth.Auth, uid, realm string) {
			defer wg.Done()
			defer func() { <-sem }()
			// 内层 goroutine 同样要兜底（bug 1）：否则单个号的响应解析异常 = 整进程退出。
			defer func() {
				if r := recover(); r != nil {
					log.Printf("ERR: scheduler: balance uid=%s panic: %v", uid, r)
				}
			}()
			remain, total, expiring, earliestAt, earliestRemaining, err := s.cfg.Upstream.UserResourceDetailedWithExpiryCtx(ctx, a, expiringSoon)
			if dueOnly {
				noteRealm(realm, err)
			}
			if err != nil {
				log.Printf("balance %s: %v", logfmt.Label(uid, a.NicknameValue()), err)
				// 401 的登录态求证（见 balance_401.go）：余额刷新是池内唯一的分钟级健康
				// 观测量，只写日志的话上游批量注销会话后，号在面板上仍显示「可用」，
				// 要等保活连败满阈（≈3 天）才转 disabled。
				s.noteBalanceAuthFailure(a, uid, err)
				return
			}
			s.cfg.Pool.ReenableIfCredits(uid, remain, total)
			s.cfg.Pool.SetCreditsDetailed(uid, remain, total, expiring, earliestAt, earliestRemaining)
			// 余额采样：这里已拿到新鲜余额，顺手记一点（不额外打上游）。
			// 内部按 30 分钟节流，故多数刷新周期不会落点。
			if s.cfg.Balance != nil {
				s.cfg.Balance.SetName(uid, a.NicknameValue())
				if s.cfg.Balance.Add(uid, remain) {
					log.Printf("balance-sample %s: credits=%d", uid, remain)
				}
			}
		}(a, st.UID, realm)
	}
	wg.Wait()
	// 轮末统一记连击：本轮有任一成功即清零；整轮全 429 才 +1（按**轮**计而不是按号计，
	// 否则一个 realm 里 2 个号同时 429 就算「连续两轮被限流」，退避来得太早）。
	for realm, o := range outcomes {
		switch {
		case o.ok:
			s.noteBalanceQueryResult(realm, false, time.Now())
		case o.limited:
			if until := s.noteBalanceQueryResult(realm, true, time.Now()); !until.IsZero() {
				log.Printf("WARN: balance 域 %s 连续 %d 轮 429 → 停刷余额 %s（上游已在限流，继续按分钟级刷只会延长封锁）",
					realm, balanceRateLimitStreak, balanceRateLimitBackoff)
			}
		}
	}
	// 余额快照刚写完，顺手看一眼到期批次（见文件末尾 credit expiry 段）。
	s.checkCreditExpiryReminders(cst.Now())
}

// StartBalanceRefresh 后台周期性余额刷新（独立 ticker goroutine，ctx 取消即停）。
// interval<=0 = 起步即暂停，但**循环照样创建**（bug P0-2）：此前直接 return，
// 协程根本没建，之后面板把 schedule.balance_refresh_enabled 打开并保存时，
// SetBalanceInterval 只 poke(rearmBalance) —— 那个 channel 没有任何监听者，
// 余额永不后台刷新，只能重启进程。循环体本身已经能处理 cur<=0（等 rearm），
// 所以这里不需要提前返回。
// 独立于 Run 的小时制排程：余额是分钟级观测量，不值得为它扩展 nextFire 的粒度。
// 运行期可用 SetBalanceInterval 热改间隔（下一轮生效）。
func (s *Scheduler) StartBalanceRefresh(ctx context.Context, interval time.Duration) {
	if interval < 0 {
		interval = 0
	}
	// 启动幂等（审查 C7-007）：此前每次调用都无条件 `go func`，配置重载或重复
	// 装配会让多个余额循环并存 —— 同一周期把全池余额查询扇出多遍，每遍都是真实
	// 上游调用（46 号 × N 个循环）。二次调用只更新间隔。
	if !s.balanceStarted.CompareAndSwap(false, true) {
		log.Printf("scheduler: 余额刷新循环已启动，仅更新间隔")
		s.balanceInterval.Store(int64(interval))
		poke(s.rearmBalance)
		return
	}
	s.balanceLoops.Add(1)
	s.balanceInterval.Store(int64(interval))
	go func() {
		// 用哨兵初值而不是 0（报告 #12）：启动时就暂停（interval=0）时
		// `cur != logged` 恒假，「暂停中显示 0s」那条日志永远打不出来，
		// 与注释描述相反。用 -1 保证第一次一定打。
		logged := time.Duration(-1)
		balRound := 0 // 余额刷新的轮次计数（只用于抖动 key，见下）
		for {
			cur := time.Duration(s.balanceInterval.Load())
			// 人味化抖动：间隔在 ±frac×interval 内偏移（每轮重取，进程种子稳定），
			// 不再精确固定间隔打卡。基准间隔不变（热改/暂停语义不受影响）。
			// key 必须**随轮次变化**：jitterFrac 的散列输入是「key + 进程种子」，
			// key 恒为 "bal" 时每轮算出的偏移完全相同 —— 那不是「间隔在抖」，而是
			// 「恒定间隔 + 一个固定相位」，防机械节拍的目标根本没达成（只是把 5 分钟
			// 变成了 5 分 47 秒这种新的恒定值）。用「第几轮」进 key：同一轮内稳定
			// （重排/热改不会跳），跨轮才变。
			balRound++
			delay := cur + periodicJitter(cur, s.balanceJitterFrac(),
				fmt.Sprintf("bal:%d", balRound))
			if delay < 0 {
				delay = 0
			}
			if cur != logged {
				log.Printf("scheduler: 余额后台刷新每 %s（暂停中显示 0s）", cur)
				logged = cur
			}
			if cur <= 0 {
				// 被热改暂停：等重排通知（重新启用时唤醒）或退出。
				select {
				case <-ctx.Done():
					return
				case <-s.rearmBalance:
					continue
				}
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-s.rearmBalance:
				timer.Stop() // 间隔已变：立刻按新值重算
			case <-timer.C:
				// 与面板「刷新余额」共用任务族锁（bug P0-3）：两路同时扇出会双倍打上游。
				if s.TryBeginTask(TaskBalance) {
					// EndTask 必须 defer + 整条链要 recover（bug 1）：`RunBalanceRefreshNowCtx`
					// 里只要 panic 一次（上游响应形状变化、索引越界），任务族锁就永久不释放
					// —— 面板「刷新余额」此后恒 409、后台周期刷新彻底停摆，而且没有任何日志。
					// 同理：这个 goroutine 不是 net/http 起的，panic 无人 recover 就是整个
					// 进程退出（同仓 panel 的各条后台路径都加了兜底，唯独这里漏了）。
					func() {
						defer s.EndTask(TaskBalance)
						defer func() {
							if r := recover(); r != nil {
								log.Printf("ERR: scheduler: balance refresh panic: %v", r)
							}
						}()
						// 必须用 Ctx 版本（bug-05）：无 ctx 版固定 Background，
						// SIGTERM 后 sem 抢占与账号间请求都不会被打断，最多拖 46×30s，
						// 把最后一次 Flush 挤进强杀窗口（正是 run.sh 8s 预算要保护的）。
						s.runBalanceRefreshDue(ctx) // 后台周期：打散机械节拍 + 只刷到期号
					}()
				}
			}
		}
	}()
}

// SetBalanceInterval 热改余额刷新间隔；<=0 表示暂停循环（面板关闭该开关时）。
func (s *Scheduler) SetBalanceInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.balanceInterval.Store(int64(d))
	poke(s.rearmBalance)
}

// SetBalanceJitter 热改余额刷新的周期抖动比例（千分比；<0 或 >500 归一到边界）。
func (s *Scheduler) SetBalanceJitter(permill int) {
	if permill < 0 {
		permill = 0
	}
	if permill > 500 {
		permill = 500
	}
	s.balanceJitter.Store(int64(permill))
}

// balanceJitterFrac 当前生效的抖动比例（千分比 → 比例）。
func (s *Scheduler) balanceJitterFrac() float64 {
	return float64(s.balanceJitter.Load()) / 1000
}

// ── 积分到期主动提醒 ────────────────────────────────────────────────────────
//
// 本仓余额快照只保存每个账号最早已到期批次（CreditsEarliestExpiry /
// CreditsEarliestRemaining，无上游 ExpiryBucket 子系统）。这里按该最早批次提前 3 天
// 提醒，同一批次最多 3 次（D-3/D-2/D-1），同一天不重复发，已过期/已消失的批次记账
// 自动清掉。
const (
	creditExpiryAdvanceDays  = 3
	creditExpiryMaxReminders = 3
	creditExpiryNotifyHour   = 9
	creditExpiryMaxLines     = 20
)

// creditReminderMark 一个到期批次（uid|日期）的已发记账。
type creditReminderMark struct {
	Count   int    `json:"count"`
	LastDay string `json:"last_day"`
}

// creditExpiryItem 本轮要提醒的一行。
type creditExpiryItem struct {
	key      string
	who      string
	date     string
	daysLeft int
	remain   int64
}

// checkCreditExpiryReminders 扫一遍池内最早到期批次，按去重规则发一条汇总通知。
// 返回本次记账（= 已提醒）的批次数。由余额刷新在快照写完之后调用。
func (s *Scheduler) checkCreditExpiryReminders(now time.Time) int {
	if s.cfg.Pool == nil {
		return 0
	}
	now = now.In(cst.Loc)
	if now.Hour() < creditExpiryNotifyHour {
		return 0
	}
	today := cst.Day(now)

	s.creditReminderMu.Lock()
	defer s.creditReminderMu.Unlock()

	marks := s.loadCreditRemindersLocked()
	var items []creditExpiryItem
	for _, st := range s.cfg.Pool.List() {
		// 禁用号不提醒：不接单，积分冻结在池里，等 revive 后下一轮会照常提醒。
		if st.Disabled {
			continue
		}
		if st.CreditsEarliestExpiry.IsZero() || st.CreditsEarliestRemaining <= 0 {
			continue
		}
		exp := st.CreditsEarliestExpiry.In(cst.Loc)
		date := exp.Format("2006-01-02")
		if date < today {
			continue
		}
		daysLeft := dayDiff(today, date)
		if daysLeft > creditExpiryAdvanceDays {
			continue
		}
		key := st.UID + "|" + date
		m := marks[key]
		if m.Count >= creditExpiryMaxReminders || m.LastDay == today {
			continue
		}
		who := logfmt.Label(st.UID, st.Nickname)
		items = append(items, creditExpiryItem{
			key: key, who: who, date: date, daysLeft: daysLeft, remain: st.CreditsEarliestRemaining,
		})
	}
	if len(items) == 0 {
		return 0
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].date != items[j].date {
			return items[i].date < items[j].date
		}
		return items[i].who < items[j].who
	})

	msg := creditExpiryMessage(items)
	log.Printf("credit-expiry: %s", msg)
	if fn := s.notifier(); fn != nil {
		fn(msg)
	}
	for _, it := range items {
		marks[it.key] = creditReminderMark{Count: marks[it.key].Count + 1, LastDay: today}
	}
	s.saveCreditRemindersLocked(marks, today)
	return len(items)
}

// creditExpiryMessage 组装一条人话通知。
func creditExpiryMessage(items []creditExpiryItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "积分到期提醒：%d 个批次将在 %d 天内过期", len(items), creditExpiryAdvanceDays)
	shown := items
	if len(shown) > creditExpiryMaxLines {
		shown = shown[:creditExpiryMaxLines]
	}
	for _, it := range shown {
		left := "今天到期"
		if it.daysLeft > 0 {
			left = fmt.Sprintf("还剩 %d 天", it.daysLeft)
		}
		fmt.Fprintf(&b, "\n- %s：%d 积分，%s到期（%s）", it.who, it.remain, left, it.date)
	}
	if n := len(items) - len(shown); n > 0 {
		fmt.Fprintf(&b, "\n- …… 另有 %d 个批次未列出（详见面板「积分到期提醒」）", n)
	}
	return b.String()
}

// dayDiff to-from 的自然日差（两个日期都按 CST 零点解析）。解析失败按「还早」处理。
func dayDiff(from, to string) int {
	a, err1 := time.ParseInLocation("2006-01-02", from, cst.Loc)
	b, err2 := time.ParseInLocation("2006-01-02", to, cst.Loc)
	if err1 != nil || err2 != nil {
		return 1 << 30
	}
	return int(math.Round(b.Sub(a).Hours() / 24))
}

// loadCreditRemindersLocked 读记账（调用方持 creditReminderMu）。
func (s *Scheduler) loadCreditRemindersLocked() map[string]creditReminderMark {
	if s.cfg.CreditReminderFile == "" {
		if s.creditReminder == nil {
			s.creditReminder = map[string]creditReminderMark{}
		}
		return s.creditReminder
	}
	out := map[string]creditReminderMark{}
	if raw, err := safefile.Read(s.cfg.CreditReminderFile, nil); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// saveCreditRemindersLocked 先清掉已过期批次的记账（到期日 < 今天）再落盘。
func (s *Scheduler) saveCreditRemindersLocked(marks map[string]creditReminderMark, today string) {
	for k := range marks {
		if i := strings.LastIndexByte(k, '|'); i >= 0 && k[i+1:] < today {
			delete(marks, k)
		}
	}
	if s.cfg.CreditReminderFile == "" {
		s.creditReminder = marks
		return
	}
	raw, err := json.Marshal(marks)
	if err == nil {
		err = safefile.Write(s.cfg.CreditReminderFile, raw, 0o600)
	}
	if err != nil {
		log.Printf("scheduler: 积分提醒记账落盘失败（重启后当天会重发一次）: %v", err)
	}
}
