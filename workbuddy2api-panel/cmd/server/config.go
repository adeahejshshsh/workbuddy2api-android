// config.go 加载 JSON 配置 + 环境变量覆盖。
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/prompt"
)

// Config 顶层配置。
type Config struct {
	Listen string `json:"listen"`  // ":7863"
	APIKey string `json:"api_key"` // 空 = 不鉴权
	// AdminAPIKey 管理员密钥：运维面（/status、/admin/*）与**面板**共用。
	// **与发给下游的 api_key 分开**——面板会导出全池凭据、改写整份配置，
	// 拿客户端 key 当门禁等于「任一客户端 = 全池管理员」。
	//
	// 空 = 运维面回退 api_key（旧行为），但面板的**敏感接口**（导出/配置/导入/登录/
	// 账号增删停改/上游写动作）一律 403，直到配上本字段。
	//
	// 为什么值得单独配：api_key 是要发给下游客户端与 Agent 的，而 /status 会回全池
	// 账号清单（uid/昵称/积分/模型冷却/成本表）、admin 一开还能触发上游动作。
	// 一把 key 打通三面 = 任何一次客户端 key 泄漏都等于全池清单 + 运维写操作一起泄漏。
	AdminAPIKey string `json:"admin_api_key"`
	AuthDir     string `json:"auth_dir"`   // ./auths
	StateFile   string `json:"state_file"` // ./data/state.json

	// Accounts 账号目录相关（热重载，issue #199）。
	Accounts struct {
		// ReloadInterval 账号目录热重载轮询间隔。空 = 默认 10s；"0s" = 关闭轮询
		// （手动接口 POST /panel/api/accounts/reload 仍可用）。
		//
		// 为什么默认开启：外部脚本/另一台机器往 auths/ 同步文件是最常见用法，而重启
		// 进程会丢在途请求。轮询只做 ReadDir + 内容指纹，几十个号是微秒级开销。
		ReloadInterval string `json:"reload_interval"`
		// ReloadDeleteConfirm 文件消失后要连续几轮扫描确认才把账号移出池（默认 2）。
		// 半写文件、临时移走都可能让账号「这一轮看不见」；剔除会写进 state.json，
		// 下次启动也不复活，所以要连续确认。1 = 立即删（不建议）。
		ReloadDeleteConfirm int `json:"reload_delete_confirm"`
	} `json:"accounts"`

	// ReloadIntervalDur 解析后的账号目录轮询间隔（accounts.reload_interval）；0 = 关闭轮询。
	ReloadIntervalDur time.Duration `json:"-"`

	Panel struct {
		// PackageDetailLimit 积分构成页单账号默认展示的最近到期包数；<=0 回落 5。
		PackageDetailLimit int `json:"package_detail_limit"`
		// PollIntervalSec 面板自动刷新间隔（秒）：0 = 缺省 5s；负值 = 关闭自动刷新
		// （只想把面板当监控看、或账号很多时的省电选项）。
		PollIntervalSec int `json:"poll_interval_sec"`
	} `json:"panel"`

	Logging struct {
		// RequestArchiveEnabled 请求元数据 JSONL 归档开关，缺省 true。
		RequestArchiveEnabled bool `json:"request_archive_enabled"`
		// RequestRetentionDays 归档保留天数，缺省 7；<=0 回落默认。
		RequestRetentionDays int `json:"request_retention_days"`
		// RequestArchiveMaxMB 归档总上限（MiB），缺省 100；<=0 回落默认。
		RequestArchiveMaxMB int `json:"request_archive_max_mb"`
		// RequestClientInfo 是否在请求日志（归档事件 + stdout 流水行 + 面板运行
		// 日志）里记录调用来源：客户端 IP 与 User-Agent。缺省 true。
		//
		// 为什么做成开关而不是恒开：来源信息是排查"谁在打网关"的第一手线索，
		// 但它比 token 计数敏感（IP 属个人信息），共享部署/多租户场景可能需要
		// 关掉。关闭后 Event.ClientIP/UserAgent 保持为空，归档里不出现该字段。
		// 热生效（经 livecfg 快照），无需重启。
		RequestClientInfo bool `json:"request_client_info"`
		// RequestArchiveContext 是否把会话上下文（system + messages / 出图 prompt）
		// 记入请求事件，供面板「请求事件日志」展开查看。缺省 false。
		//
		// 为什么缺省关：它比 IP/UA 敏感得多——那是用户**实际发出去的对话内容**。
		// 排查「上游到底收到了什么」时它无可替代，但不该是默认行为。
		// 单个事件上限 16KB（超长按「丢最旧轮次 → 截断最后一条」收敛，保持合法 JSON）。
		// 热生效（经 livecfg 快照），无需重启。
		RequestArchiveContext bool `json:"request_archive_context"`
		// PanelLogEnabled 面板「运行日志」是否按天落盘，缺省 true。
		//
		// 为什么默认开：内存环每频道只有 500 条，一次长会话就能把上午的行冲掉，
		// 重启更是全部归零——「昨天下午那波 429 从几点开始的」这类问题原本无解。
		// 目录建不出来时自动退回纯内存（不是启动失败）。
		PanelLogEnabled bool `json:"panel_log_enabled"`
		// PanelLogRetentionDays 面板日志保留天数，缺省 7；<=0 回落默认。
		PanelLogRetentionDays int `json:"panel_log_retention_days"`
		// PanelLogMaxMB 面板日志总量上限（MiB，按天文件，单文件超限轮转），缺省 50。
		PanelLogMaxMB int `json:"panel_log_max_mb"`
	} `json:"logging"`

	Server struct {
		// ReadTimeout 入站请求读取（含 body 上传）总时长上限（issue #100）。
		// http.Server 的 ReadTimeout 覆盖整个请求读取：大上下文/文件块请求经
		// 反代链转发时上传可超过旧固定值 60s，被掐后客户端拿到
		// 400 "read body: ... i/o timeout"。缺省 "300s"；"0" = 不限制
		//（慢速 body 可无限占用连接，自担风险）；改动需重启进程。
		ReadTimeout string `json:"read_timeout"` // "300s"；"0" = 不限制
		// ShutdownTimeout 优雅关停窗口（收到 SIGTERM / 更新重启时，等在途请求排干的
		// 时限）。长流式 SSE 的合法时长可达分钟级，固定 5s 必然把在途对话掐成连接
		// 重置。缺省 "30s"；"0" = 不等待直接退。改动需重启进程。
		ShutdownTimeout string `json:"shutdown_timeout"`
		// HeadKeepalive 等上游首帧期间向客户端补 SSE 注释帧的间隔。
		// 缺省 "1500ms"；"0" = 关闭（回到首帧否决窗口内零字节的旧行为）。
		// 改动需重启进程。见 internal/server/headkeepalive.go。
		HeadKeepalive string `json:"head_keepalive"`
		// PseudoStream 伪流式：流式请求先把上游完整聚合，成功后再合成 SSE 下发。
		// 流内断流/空完成时客户端还只收到注释帧，可以无损换号；代价是首个内容帧
		// 等到整段生成完成（配合 server.head_keepalive 喂活连接）。缺省 false。
		// 改动需重启进程。
		PseudoStream bool `json:"pseudo_stream"`
		// MaxBodyMB **所有**入站读体端点的请求体上限（MB，review P1-10）。
		// 三态：null/缺省 = 64；0 = 32MB 安全上限；负值 = 报错。
		//
		// 0 曾经表示「真的不限制」，2026-11-05 改掉了：ReadTimeout 只限时间不限体积，
		// body 体积没有任何其它兜底，一个畸形请求就能把进程 OOM 杀掉 —— 连带打断
		// 所有在途 SSE 与整池账号。32MB 远超任何真实请求（100 万 token 的 JSON 约
		// 4MB，20MB 原图转 base64 约 27MB），真要更大就显式填一个更大的数。
		// 用指针而不是 int：0 与"没填"必须可区分（前者是安全上限、后者是默认 64）。
		MaxBodyMB *int `json:"max_body_mb"`
		// RequireAPIKey 缺省 true：api_key 为空时**拒绝所有非回环请求**（W5-04）。
		//
		// 为什么改默认：旧行为是 api_key 为空 = 全开，而 APK 出厂配置与大量自托管
		// 部署根本没配 key —— /v1/*、/v1/models、/status 与整个面板对任何能连上
		// 端口的人开放（同设备任意 App / 反代后的公网）。httpauth.SetAllowEmptyKey
		// 这个闸口此前在生产代码零调用点（死代码），本条把它接上。
		//
		// 保留 true 时的回环豁免：Android 内嵌与单机自托管流量全部来自 127.0.0.1，
		// 连本机也拒会让「漏配 key」变成服务不可用。要完全关掉鉴权（旧行为）显式
		// 设 false，启动日志会打 WARN。
		RequireAPIKey bool `json:"require_api_key"`
	} `json:"server"`

	Cooldown struct {
		// hard_credit / err_threshold / err_cooldown 三个历史键已退役：
		// 硬冷却固定为次日 04:00（CooldownUntilTomorrow4AM），连续错误语义并入熔断器。
		// 旧 config 中的这些键因 JSON 未知字段而自然忽略，不报错。
		SoftRate string `json:"soft_rate"` // "600s"，软限流冷却基数
		// SoftRateMax 软冷却指数退避的封顶，默认 "2h"。
		// 空值回落默认，非法值报错（处理风格同 soft_rate）。
		SoftRateMax string `json:"soft_rate_max"` // "2h"
		// SoftResetMax 上游**权威重置墙钟**（429 文案「将在 … 重置」/ Retry-After 头）
		// 的冷却上限，默认 "24h"。与 soft_rate_max 分工不同，别混用：
		//   - soft_rate_max：不知道上游何时恢复时的**指数退避**封顶（默认 2h）；
		//   - soft_reset_max：上游明确给了恢复时刻时的**合理性上限**，只用来挡明显
		//     荒谬的解析结果（脏缓存文案 / 时钟错乱），不参与退避。
		// 历史坑：这两个语义曾共用一个 soft_rate_max —— 上游文案说「16:26 重置」
		// （10 小时后），我们 2 小时就把号放回池子，冷却一过照旧 6004，客户端一直 429。
		SoftResetMax string `json:"soft_reset_max"` // "24h"
	} `json:"cooldown"`

	Schedule struct {
		// AccountSpreadSeconds 账号遍历型任务的**账号间最小间隔**（秒），
		// 0 = 关闭（同一秒打全池）。默认 0 保持既有行为。
		// 一批任务同一秒打几十个号，上游看到的是「同一瞬间几十个客户端」；
		// 按账号错开能显著降低相关性风控（misakano7545 `3dfe46c3` issue #45）。
		AccountSpreadSeconds int `json:"account_spread_seconds"`
		// AccountSpreadMinutes / AccountSpreadMinGapSeconds 账号级摊开（issue #45 方案 A）：
		// 每号在窗口内的确定性偏移（按「任务|uid|日」哈希），而不是固定节拍。
		// 0 = 关闭（回落 account_spread_seconds 的串行延迟）。
		AccountSpreadMinutes       int   `json:"account_spread_minutes"`
		AccountSpreadMinGapSeconds int   `json:"account_spread_min_gap_seconds"`
		CheckinHours               []int `json:"checkin_hours"`   // [9,21]
		TravelHours                []int `json:"travel_hours"`    // [9,21]
		ActivityHours              []int `json:"activity_hours"`  // [10]
		KeepaliveHours             []int `json:"keepalive_hours"` // [22]
		GrowthHours                []int `json:"growth_hours"`    // [1] 成长任务队列（Sequential 族每日零点解锁，01:00 自动扫描执行）
		// GrowthConcurrency 排程轮次的账号间并发（缺省 1，上限 4）：与面板「执行队列」
		// 同一个并发语义；调高更快的代价是上游风控暴露面。
		GrowthConcurrency int `json:"growth_concurrency"`
		// CheckinEnabled/TravelEnabled/ActivityEnabled/KeepaliveEnabled 显式禁用开关（缺省 true）。
		//
		// 为什么用独立 bool 而不是空数组/哨兵值表意"禁用"：
		//   - 空数组与 null 在老语义里已被"未配置 → 回落默认"占用，改判会静默翻转
		//     所有老 config 的行为（用户只想删掉一行，结果关掉了签到）；bool 缺省 true
		//     则对老配置零影响，向后完全兼容。
		//   - 开关与取值解耦：禁用时仍保留用户显式配的小时，重新启用无需补配。
		//   - 无需猜测哨兵（[-1] 之类），非法小时一律报错并提示改用本开关。
		// 旧 config 里的该键因 JSON 未知字段而自然忽略，不报错。
		CheckinEnabled   bool `json:"checkin_enabled"`   // 缺省 true；false = 关签到
		TravelEnabled    bool `json:"travel_enabled"`    // 缺省 true；false = 完全停猫猫旅行
		ActivityEnabled  bool `json:"activity_enabled"`  // 缺省 true；false = 停活跃上报
		KeepaliveEnabled bool `json:"keepalive_enabled"` // 缺省 true；false = 关 token 保活
		GrowthEnabled    bool `json:"growth_enabled"`    // 缺省 true；false = 关成长任务自动排程

		// IncludeDisabledInTasks 让「保号类」定时任务（签到 / 活跃上报 / token 保活 /
		// 余额刷新）对**已禁用（disabled）**的账号也执行。
		//
		// 为什么需要它：面板「禁用」的语义是「不再参与选号」（见面板确认文案），但这四类
		// 任务此前一律 `if st.Disabled { continue }`，等于把「停用流量」放大成「停止一切
		// 上游保号行为」——被禁用的号拿不到签到积分、不续 token、余额也不再刷新；而
		// ReenableIfCredits 明确不复活 disabled 账号（见 pool.state.go），于是签到这条唯一
		// 的自动回血路径也断了，账号只能靠人工「解冻」回来。
		//
		// 对「一次只放开一个号、用禁用做流量开关」的轮换用法（同 IP 多号防风控），闲置
		// 待命的号恰恰是最需要签到的那批——本开关即为该用法提供出口。
		//
		// 缺省 false = 保持既有行为，对老配置零影响。打开后禁用号仍会签到 / 保活，但
		// **依旧不参与选号**：pool 选号侧的 disabled 过滤不受本开关影响。
		IncludeDisabledInTasks bool `json:"include_disabled_in_tasks"`
		// KeepaliveRefreshWindow 周期 token 保活的临期窗口（如 "720h"=30 天）：排程到点
		// 的保活只刷新剩余有效期 <= 窗口（或已过期/无 expiry）的凭证；面板手动
		// 「全部保活」始终全量，不受影响。空 = 默认 "720h"；非法或 <=0 的值 fail fast。
		//
		// 为什么默认是 720h 而不是早期配置示例里的 168h（20261127 issue #296）：
		// access token 寿命 28 天，而 refresh token 的服务端寿命可能比它更短（实测
		// 一批号不到 12 天就没法 refresh 了）。窗口 7 天意味着刚登录的号前 21 天
		// 一次都不会去试 refresh——等它进窗口时才知道早死了，届时只能重登。720h
		// 覆盖整个 AT 寿命，等价于「每轮保活都刷一遍」；代价是 RT 轮换更频繁、每轮
		// 请求量=池大小，号多且只想省请求的部署可以显式调小。
		KeepaliveRefreshWindow string `json:"keepalive_refresh_window"`

		// 余额后台周期刷新：两次签到时点之间 credits 也能保持新鲜（面板/状态观测用）。
		// 解冻语义同签到（余额 > 0 的冷却账号自动解冻），但不做签到不刷 token。
		// WebActivityEnabled 国际版「网页通道」每日活跃腿（issue #111）。缺省 **false**：
		// 上游实测每日 30 积分的判据是活跃上报本身，网页会话不是必要条件；而这条腿每天
		// 为每个国际号建一条真实会话、占一条活跃名额（上限 10，漏收尾就永久少一条）。
		WebActivityEnabled bool `json:"web_activity_enabled"`
		// WindowProbeEnabled 额度窗口探针：6004 限流的重置时刻到点后，为那个 (账号, 模型)
		// 发一个最小请求把新一轮配额窗口顶开（见 scheduler/windowprobe.go）。
		// 缺省 **false**：探针是真实计费的对话请求，自动发等于替部署花钱，必须显式开。
		WindowProbeEnabled    bool `json:"window_probe_enabled"`
		BalanceRefreshEnabled bool `json:"balance_refresh_enabled"` // 缺省 true；false = 关闭
		BalanceRefreshMinutes int  `json:"balance_refresh_minutes"` // 缺省 5；<=0 回落 5

		// BalanceRefreshJitterPermill 余额刷新周期抖动（千分比，0-500 = 0-50%；缺省 0 = 关闭）。
		//
		// 为什么需要：2026-10-24 上游 11140 集中封禁复盘发现，池内 6 个号在同一出口 IP
		// 上以「每 5 分钟整点一次余额刷新、全账号并发齐射」的完全一致节拍活动 —— 这是
		// 最好认的机器人形状。>0 时下一轮间隔在该比例内稳定抖动，账号遍历同时摊开到
		// 同量级窗口（见 internal/scheduler/humanize.go）。
		BalanceRefreshJitterPermill int `json:"balance_refresh_jitter_permill"`

		// TaskSweepEnabled 补领清扫周期（上游 issue #174）：分钟级只做 accept/claim，
		// 不跑行为链路。缺省 true（不配就生效）；false = 关闭后台周期（面板按钮仍可用）。
		TaskSweepEnabled bool `json:"task_sweep_enabled"`
		// TaskSweepMinutes 清扫间隔分钟（缺省 15；<=0 回落 15）。只在该开关打开时生效。
		TaskSweepMinutes int `json:"task_sweep_minutes"`
		// TaskSweepJitterPermill 清扫间隔抖动（千分比 0-500，缺省 0）：与余额刷新同理，
		// 精确固定间隔是最容易辨认的机器人节拍。
		TaskSweepJitterPermill int `json:"task_sweep_jitter_permill"`
	} `json:"schedule"`

	Global struct {
		// Enabled global realm 路由开关。缺省 true：Realm() 正常把 realm=global/
		// domain=workbuddy.ai 的账号判为 global 并路由 global base/路径。
		// 显式 "enabled": false 关闭（逃生门，纯 CN 锁定：即便 auth 写了 realm=global
		// 也不路由，auth.Realm() 双保险的第一道闸）。纯 CN 部署行为不变：CN 账号
		// 恒判 cn，global base 只在 realm=global 的账号上被使用。
		Enabled bool `json:"enabled"`
		// ChatBase / BillingBase 国际版上游 base 覆盖；空 = 回落内置默认
		// https://www.workbuddy.ai（internal/upstream.defaultGlobalBase）。
		ChatBase    string `json:"chat_base"`
		BillingBase string `json:"billing_base"`
	} `json:"global"`

	// Models 模型目录（上游 PR #225）。
	// Budget 日预算与两道快速闸（移植 58262f31）。三项均 0 = 关闭，老配置零影响。
	Budget struct {
		// DailyBudget 日预算上限（credit）；0 = 不限。
		DailyBudget float64 `json:"daily_budget"`
		// BurstCreditLimit 5 分钟窗口内累计 credit 达此值即拒绝（0 = 关闭）。
		BurstCreditLimit float64 `json:"burst_credit_limit"`
		// CacheLowRate 连续 5 轮缓存命中率低于此百分比即冷却 60s（0 = 关闭）。
		CacheLowRate float64 `json:"cache_low_rate"`
		// StateFile 当日累计值的落盘路径（空 = 只存内存）。
		//
		// 为什么要落盘：日预算此前只在进程内存里，重启即清零 —— 崩溃循环或反复部署下，
		// 唯一的成本止损线等于不存在。落盘后崩溃最多丢 5 秒用量（写入节流）。
		// 注意多副本部署各写各的文件没有意义（需要共享存储），这里只解决单实例重启。
		StateFile string `json:"state_file"`
	} `json:"budget"`

	Models struct {
		// Hidden 不对外暴露的模型黑名单：裸名=两域都藏；"cn:x"/"global:x"=只藏该域。
		// 生效点：/v1/models 列表过滤 + chat 点名拒绝（400 model_unavailable）。改动需重启。
		Hidden []string `json:"hidden"`
		// Allowed 模型白名单（issue #68）：与 hidden 对称的「可能可见」集合。
		// 条目语法一致（裸名=两域；"cn:x"/"global:x"=单域），大小写不敏感（与 hidden
		// 同口径）。空/全空条目 = 不启用（默认放行所有模型，向后兼容）。
		// 生效点与 hidden 共用同一批判据（列表过滤 / capacity 归零 / 点名拒绝）——
		// 漏一处就等于白名单可被绕过。改动需重启。
		Allowed []string `json:"allowed"`
		// Aliases 模型名映射（issue #30）："客户端名=真实模型名"。
		// 客户端只能填固定模型名的 agent 靠它落到真实模型。
		// 键大小写不敏感；裸名键两域生效，cn:/global: 前缀键只在该域生效。
		Aliases []string `json:"aliases"`
		// BareRealm 裸名域偏好（issue #320）："" / "cn" = 裸名固定走 cn 域（现状，
		// 默认值零变化）；"global" = global 有健康号**且**该域目录里确有这个模型才走
		// global，否则回 cn；"auto" = 两域目录都已知时按「可接号数」取多，平手回 cn。
		// 目录未知（未探测/探测失败）的域不参与选择，一律退回 cn —— 宁可回到现状，
		// 也不把裸名打到没有这个模型的域上（上游回请求级 4xx，换号也没用）。
		// 只作用于 chat 主路径；显式 cn: / global: 前缀与别名目标永不被改写。
		// 面板保存后经 livecfg 热生效，无需重启。
		BareRealm string `json:"bare_realm"`
		// Routes 模型路由表（对齐上游 #20）：数组顺序即优先级，首条命中生效。
		// match 对客户端原发裸名做 * / ? 通配（大小写不敏感），不能带域前缀；
		// target 可带 cn: / global: 锁定域（不带 = 只换名、域按现状）；target 不允许
		// 通配。override_catalog=true 时目录已有同名裸模型也强制改写（把裸名钉到
		// 指定渠道），缺省只在目录里没有该名字时生效。只作用于裸名请求：客户端写
		// 了 cn: / global: 前缀就是点名，路由不介入；空 model 回落出的 "auto" 也
		// 不接管。命中后 models.aliases 不再参与。面板保存后经 livecfg 热生效。
		// 缺省为空（不路由，行为零变化）。
		Routes []livecfg.ModelRoute `json:"routes"`
		// MergeAliasesInUsage 统计层模型别名归并：用量页与模型窗口额度按上面的
		// 「模型映射」把客户端名并到真实模型，同一个上游模型不再因为调用名不同分成
		// 多行。只改报表口径、不动路由，保存即热生效。
		MergeAliasesInUsage bool `json:"merge_aliases_in_usage"`
	} `json:"models"`

	// Thinking 网关思考档位策略（issue #18 / #21）。网关按模型声明的
	// supportedEfforts 解析目标档：缺档时补默认档，可按开关以网关优先改写客户端档位；
	// 面板保存后经 upstream.Client.SetEffortPolicy 热生效，无需重启。
	Thinking struct {
		// Enabled 策略总开关。false = 网关完全不碰档位（只剩既有 injectThinking 与降级管线）。
		Enabled bool `json:"enabled"`
		// DefaultEffort 网关目标档："max"（默认，取模型支持的最高档）或
		// low/medium/high/xhigh 等具体档位（模型不支持时落到 ≤ 该档的最高支持档）。
		DefaultEffort string `json:"default_effort"`
		// ClientPriority true = 客户端优先：客户端发了档位就照单全收（含 off），
		// 只在客户端没发时补 DefaultEffort；false = 网关优先，按 OverrideScope 改写。
		ClientPriority bool `json:"client_priority"`
		// OverrideScope 网关优先的作用域（ClientPriority=false 时生效）：
		//   "level"（默认）= 只覆盖档位，客户端「关闭思考」一律尊重；
		//   "all" = 档位与开关一起覆盖：客户端的关闭意图也被改写成开启 + 目标档。
		OverrideScope string `json:"override_scope"`
		// ModelDefaults 按模型覆盖 DefaultEffort：键 "cn:model" / "global:model"
		// （精确到域）或裸 "model"（两域共用）；值 "max"/"high"/…，或 "inherit"
		// 表示不覆盖。
		ModelDefaults map[string]string `json:"model_defaults,omitempty"`
	} `json:"thinking"`

	// Cn 国内版上游 base 覆盖（上游 PR #220）：空 = 回落内置默认
	// https://copilot.tencent.com。base 在启动时注入，改动需重启。
	Cn struct {
		ChatBase    string `json:"chat_base"`
		BillingBase string `json:"billing_base"`
		// BillingFallback 主域 401 时的备用 billing 主机序列（顺序即重试顺序，上游 #360）。
		//
		// **默认空 = 不换域**：把用户 token 发到另一台官方主机属于凭证外发，不该由程序
		// 替运维决定；需要时显式填，例如 ["https://www.codebuddy.cn", "https://copilot.tencent.com"]。
		// 只在 realm=cn、且主域返回「401 + session 失效」时才会走到；显式配了 billing_base
		//（自建/反代）时本条被忽略 —— 备用域是官方站点，不能发给没被选中的主机。
		BillingFallback []string `json:"billing_fallback"`
	} `json:"cn"`

	Upstream struct {
		// TimeoutSeconds 短 RPC（refresh/checkin/balance/FetchModels）总时长上限，默认 120。
		TimeoutSeconds int `json:"timeout_seconds"`
		// HeaderTimeoutSeconds 聊天 SSE 首字节前（响应头）上限；<=0 回落 TimeoutSeconds。
		//
		// 缺省 60（不是 TimeoutSeconds 的 120）：transport.go 那边按 60s 论证过
		// 「MaxRotate=3 的最坏轮转从 6 分钟压到 3 分钟」，而 <=0 回落 120 会让那个
		// 硬化从不生效（三处口径 60/120/60 不一致）。显式配 0 仍可回落 120。
		HeaderTimeoutSeconds int `json:"header_timeout_seconds"`
		// ModelHeaderTimeoutSeconds 按模型覆盖首字节上限（秒）。键可带 realm: 前缀
		// （"cn:glm-5.3-flash"）也可写裸名；命中优先于 header_timeout_seconds。
		// 用途：慢推理模型给 600s，快模型压到 240s，坏号/坏节点更早换，不搞一刀切。
		ModelHeaderTimeoutSeconds map[string]int `json:"model_header_timeout_seconds"`
		// IdleTimeoutSeconds 聊天 SSE 流中空闲上限（活跃吐数据续命不掐）；<=0 回落默认 300。
		IdleTimeoutSeconds int `json:"idle_timeout_seconds"`
		// ModelIdleTimeoutSeconds 按模型/档位覆盖流中空闲上限（秒，1..3600）。键写
		// "模型" 或 "模型|档位"（如 "deepseek-v4.1-flash|high"），可带 realm: 前缀；
		// 命中优先于 idle_timeout_seconds。用途：慢思考模型给 600s，快思考压到 120s。
		ModelIdleTimeoutSeconds map[string]int `json:"model_idle_timeout_seconds"`
		// UserAgent 出站 User-Agent 显式覆盖（非空时全路径生效，优先于默认三段式）。
		// 全部出站请求生效：chat/refresh/checkin/balance/report/travel/FetchModels。
		// 默认值已对齐官方 WorkBuddy 桌面形态（三段式），用户仍可配完全自定义值改写。
		UserAgent string `json:"user_agent"`
		// ClientVersion WorkBuddy 客户端版本段（出站 UA 的 `WorkBuddy/<ver>` 与归属头
		// X-IDE-Version）。空 = 内置默认（对齐官方 CN 5.12.3 / GL 5.11.7 分发包）。
		ClientVersion string `json:"client_version"`
		// ClientVersionGlobal global realm 专用版本段（空 = 内置默认 5.9.4）。
		// CN 与 intl 是两条独立发版线，单值会让一侧 UA 与真实安装包不符。
		// TLSFingerprint 出站 TLS ClientHello 指纹档位："node"（默认，复刻官方
		// Node/OpenSSL 的 JA3/JA4）/ "go"（crypto/tls 原生，排障与回滚用）。
		// 头部做到 100% 一致也只到 HTTP 层 —— TLS 在 HTTP 之前就握手完了。
		TLSFingerprint      string `json:"tls_fingerprint"`
		ClientVersionGlobal string `json:"client_version_global"`
		// CliVersion 出站 UA 中 `CLI/<ver>` 段的版本。空 = 内置默认（CN 包内置 CLI
		// 2.176.0；GL 档见 cli_version_global）。两版分发包自带的 @genie/agent-cli
		// 不同档，用一个全局值会把一侧的 UA 拼成官方不存在的组合。
		CliVersion string `json:"cli_version"`
		// CliVersionGlobal global realm 专用 CLI 版本段（空 = 内置默认 2.165.0）。
		CliVersionGlobal string `json:"cli_version_global"`
		// ClientName 用量归属头取值（X-Product / X-IDE-Name / X-IDE-Type / X-IDE-Version）。
		// 空 = 旧行为 X-Product="SaaS" 不设 X-IDE-*；配 "WorkBuddy" 则四头跟随。
		ClientName string `json:"client_name"`
		// DeviceToken 设备风控 Token（X-Device-Token 头）全局兜底；空 = 不注入。
		// 每号 auth 文件的 device_token 键优先于本项。
		DeviceToken string `json:"device_token"`
		// DeviceTokenFile device token 文件路径兜底（宿主落盘的桌面端 token，5 分钟读取缓存）。
		DeviceTokenFile string `json:"device_token_file"`
		// PassthroughIP 是否透传客户端 IP 给上游（默认 false，反代安全边界）。
		PassthroughIP bool `json:"passthrough_ip"`
		// DNSServers 出站域名解析用的 DNS 服务器（上游 PR #144）：空 = 系统默认。
		// 例：["1.1.1.1", "223.5.5.5"]。改动需重启（Dialer 在启动时构造）。
		DNSServers []string `json:"dns_servers"`
		// DumpDir 非空时把 chat 请求的出站报文 + 上游原始响应落盘（诊断用，见
		// internal/upstream/dump.go）。默认空 = 不落盘：正文含用户提示词。
		DumpDir string `json:"dump_dir"`
		// DumpMaxBytes 落盘文件里「出站请求体」片段的上限，默认 262144（256 KB）。
		// 长会话把 tools 定义排在几百条 messages 之后，256 KB 常在中途截断，
		// 排障时看不到工具声明（issue #44 的反馈）。0 = 用默认值。
		DumpMaxBytes int `json:"dump_max_bytes"`
		// RestrictionHoldSeconds 11140 风控连坐的全池暂停时长（秒），缺省 1800。
		// 上游把「账号存在异常行为」判在设备/出口上：一个请求顺着换号打下去会把
		// 一串账号送进风控（hub #422：一次任务 7 个号全封）。命中 11140 网关一律就地
		// 停手（不换号）；同一 15 分钟窗内出现 2 个不同账号被限制时，再全池暂停这么久
		// （期间 503 + Retry-After）。0 = 关掉全池暂停，只保留「命中即停手」。
		// 改动需重启进程。
		RestrictionHoldSeconds int `json:"restriction_hold_seconds"`
	} `json:"upstream"`

	// Security 入站访问控制（issue #244）。
	Security struct {
		// IPBlacklist 拒绝的客户端 IP / CIDR 列表（一条一项，裸 IP 或 1.2.3.0/24）。
		// 命中即在入口回 403 ip_blocked，**不选号、不进请求日志**——被拦的扫描流量
		// 不该在面板里继续刷屏。/healthz 与 /panel/ 豁免：策略配错时不能让探活失败
		// 触发重启，也不能把运维自己关在门外（改回来只能面板或登机）。
		//
		// 判定用的客户端 IP：直连对端是回环/私网时信 X-Forwarded-For 首段（反代
		// 同机或同私网——Caddy 反代、Docker 桥接都属这类），否则用 TCP 对端地址。
		// 反向代价：反代在**公网另一端**（跨机器 nginx/CDN 直连网关端口）时，看到的
		// 是反代地址，拉黑会连坐它；那种部署要把网关端口收回内网，或改用反代侧封禁。
		// 面板保存后经 livecfg 热生效，无需重启。
		IPBlacklist []string `json:"ip_blacklist"`
	} `json:"security"`

	Features struct {
		// SanitizeBlacklistFingerprints 出站请求体黑名单指纹脱敏（默认 true；false 完全还原）。
		SanitizeBlacklistFingerprints bool `json:"sanitize_blacklist_fingerprints"`
		// SanitizeBrandScope 身份类规则（品牌词 / 身份句式）的作用域：
		//   "identity" = 仅 system/developer（**缺省**），其余角色按用户数据原样透传；
		//   "all"      = 所有消息角色，含 user / assistant / tool —— 会上游改写用户
		//                原文（复述原文、代码里的标识符都会变），慎用。
		// 默认从 all 反转为 identity（issue #318）：这条规则是为 system 里的身份句写的，
		// 套到用户数据上是静默的数据损坏；实测 user 里的品牌词并不触发 11‑-128。
		SanitizeBrandScope string `json:"sanitize_brand_scope"`

		// RedactEnabled 出站 prompt 双向脱敏（issue #378）：messages 里的 API key / 私钥 /
		// JWT / Bearer / 口令赋值与自定义词换成 {{KIND_xxxxxxxx}} 发给上游，回复（流式与
		// 非流式）里的占位符再换回原值；原值只在进程内存里，不落盘不进日志。缺省 false，
		// 面板保存即热生效。
		RedactEnabled bool `json:"redact_enabled"`
		// RedactWords 自定义脱敏词（字面量、区分大小写；少于 2 字符的不生效）。
		RedactWords []string `json:"redact_words"`
		// RedactAllow 从不脱敏值（整值精确匹配，命中则原样发给上游）。
		RedactAllow []string `json:"redact_allow"`

		// LoginBindProxy 加号（OAuth 登录）是否绑定号池出口，缺省 true。
		//
		// true = 登录请求本身也从号池里挑一条启用节点出网，账号落盘后写成该号的
		// 固定绑定；false = 保持旧行为（登录直连，账号未绑定前一切出站按 realm 默认）。
		//
		// 为什么值得默认开：登录那一刻 uid 还不存在，绑定表里没有可查的键，旧行为
		// 必然直连机房 IP；而「先在这个 IP 上注册、之后换成代理用」本身就是风控眼里
		// 的强关联信号，且事后查不出这号是哪个出口注册的。开着它，加号与后续任务
		// 走同一条出口。池里没有任何启用节点时仍回落直连（不能让没配代理的部署
		// 因此加不了号）。热生效（livecfg 快照，取反成 LoginBindOff）。
		LoginBindProxy bool `json:"login_bind_proxy"`

		// ProxyExitLookup 代理健康探测时经该代理查一次出口画像（国家 / 住宅或机房 / ISP，
		// proxypool/intel.go），缺省 false，热生效。每个节点每 6 小时一次第三方请求
		// （ip-api 免费档仅明文 HTTP）。
		ProxyExitLookup bool `json:"proxy_exit_lookup"`

		// TTSEnabled / ASREnabled 官方语音端点（/v1/audio/speech、/v1/audio/transcriptions）
		// 的总开关，缺省 false。
		//
		// 为什么默认关：这两个端点是官方独立端点、不在 /v1/models 目录里，协议来自
		// 官方桌面端包的静态反查（issue #277）—— 关闭时端点仍在，回 403（不是 404），
		// 打开开关即热生效。
		TTSEnabled bool `json:"tts_enabled"`
		ASREnabled bool `json:"asr_enabled"`

		// BusyRetry 6020/6021 渠道排队时，先在网关内按上游 retry_after 等一轮再试一次，
		// 避免把「等 40 秒就好」的排队当成不可重试错误甩给客户端（默认 true）。
		BusyRetry bool `json:"busy_retry"`
		// BusyWaitSeconds 单次排队等待上限（秒，默认 60）。0 = 用默认；负数 = 不等。
		BusyWaitSeconds int `json:"busy_wait_seconds"`

		// RepairDeferredToolArgs 实验特性：修复 DeferredToolCall 的残缺参数——模型把
		// input 写成 JSON 字符串，或参数 JSON 被截断（见 internal/upstream/tool_arg_repair.go）。
		// 只影响 DeferredToolCall，其它工具零改写。默认关闭；启动时读取（改完需重启）。
		RepairDeferredToolArgs bool `json:"repair_deferred_tool_args"`

		EmbeddingsEnabled     bool `json:"embeddings_enabled"`
		WatermarkStripEnabled bool `json:"watermark_strip_enabled"`

		// ThreeDEnabled 混元 3D 生成（POST /v1/3d/* 与 MCP 工具 generate_3d /
		// get_3d_task）的总开关，默认 false。关闭时端点回 403 three_d_disabled，
		// MCP 工具不出现在 tools/list 里。面板保存后经 livecfg 热生效。
		ThreeDEnabled bool `json:"three_d_enabled"`

		// ThreeDTempTokens 手工配置的 `ck_t_` 临时云凭证，键 = 账号 UID，特殊键 "*"
		// 作为兜底。敏感字段：只进内存，不写日志、不回显面板、不进错误信息。
		// 作为自动签发的**手工覆盖**：填了的账号直接用这份凭证，不再签发。
		ThreeDTempTokens map[string]string `json:"three_d_temp_tokens"`

		// ThreeDAutoToken 自动签发临时云凭证（默认 true）。改动需重启生效。
		ThreeDAutoToken bool `json:"three_d_auto_token"`
		// ToolOnlyRescue 「说一句就收尾」的安全续写（只采纳工具调用），默认**关**。
		// 判据只能看「末条是工具结果 + 正文短（<2KB）」，而 agent 循环里的正常收尾
		// 长得一模一样：线上实测把 1608B 的完整回答当成截断，白打一次上游。
		// 打开后还要过 toolOnlyLooksFinished 的语义闸门（末句在预告下一步才救，
		// 见 internal/server/toolonly.go；此前的 server.toolIntentTail 已不存在）。
		ToolOnlyRescue bool `json:"tool_only_rescue"`
		// ToolOnlyEnabled 上游新键 features.toolonly_enabled（上游缺省 true）。
		// 本仓保留自有开关 tool_only_rescue（缺省关）作为默认口径；此键显式 true 时
		// 同样打开安全续写（与 tool_only_rescue 取或），供上游配置直接沿用。
		ToolOnlyEnabled bool `json:"toolonly_enabled,omitempty"`
		// NarrationEnabled 预告式收尾救援的总开关（「……：」「我将…」这类停在半句上就结束
		// 的回复，网关补发一次续写），缺省 **true**。
		//
		// 默认开启是因为 issue #245 的长会话断写确实靠它；但这条救援会往对话里插一条
		// user 消息再打一次上游，agent 类客户端分辨不出它与真实用户输入的区别（issue
		// #273 实测被当成授权执行了 9 分钟工具调用）。不需要的部署关掉即可，关后行为
		// 回到「模型说停就停」，同一请求不再多付一次整段 prompt。热生效。
		NarrationEnabled bool `json:"narration_enabled"`

		// HostedWebSearchEnabled 托管 web_search 的总开关（/v1/responses 的
		// {"type":"web_search"} 与 /v1/messages 的 web_search_20250305），缺省 true。
		//
		// 开着时网关替客户端执行（探测→检索→结果注入），代价是每轮多一次非流式上游
		// 调用——Codex 默认每轮都声明 web_search，不需要搜索的轮次等于双跑一遍、积分
		// 翻倍、客户端首字被探测轮整段拖住（issue #396）。关掉后不探测不检索不注入，
		// 直接按普通对话跑，模型靠自身知识回答。热生效（livecfg 快照，取反成 WebSearchOff）。
		HostedWebSearchEnabled bool `json:"hosted_web_search_enabled"`
	} `json:"features"`

	Prompt struct {
		// Mode passthrough（默认）= 透传客户端原始 system（降级重试仍会切到 Degraded）；
		// custom = 网关用自有系统提示词替换客户端 system/developer；
		// append = 两者并用：开头连续 system/developer 块后插网关 system，既有消息逐字不动（issue #129）。
		Mode string `json:"mode"` // "passthrough" / "custom" / "append"
		// KeepRecentRounds 出站前只保留最近 N 轮历史（0 = 关，缺省）。
		// 一轮 = 一条 user 消息及其后的 assistant/tool 回复；裁剪点落在整轮边界，
		// 不会切开 tool_calls 与配对 tool 结果（切开上游直接 400）；system 全留。
		// 上游实测同一条 4 轮请求 prompt_tokens 958 → 38。
		KeepRecentRounds int `json:"keep_recent_rounds"`
		// File 提示词文件路径；空 = 内置默认 defaultprompt.md；
		// 路径非空但不可读 → 启动报错（fail fast，避免静默回落到内置默认）。
		File string `json:"file"`
		// IdentityOverrideEnabled 仅在 passthrough/append 模式替换客户端 harness 的
		// 身份首句（吸收 qcgzxw `a7f10ad1` / 上游 PR #2）：只改开头连续
		// system/developer 里以 "You are " 开头的**第一句**，其余内容逐字保留。
		// 缺省关闭，不改变既有行为。需重启。
		IdentityOverrideEnabled bool `json:"identity_override_enabled"`
		// IdentityOverrideText 替换后的首句；空值回落到 prompt.DefaultHarnessIdentity。
		IdentityOverrideText string `json:"identity_override_text"`
	} `json:"prompt"`

	// PromptText 解析后的系统提示词文本（custom/append 模式使用）。
	PromptText string `json:"-"`

	Upstash struct {
		URL   string `json:"url"`   // 空 = 纯内存模式；支持完整 rediss:// URL 或 https://xxx.upstash.io host
		Token string `json:"token"` // url 非完整连接串时用于组装 rediss://default:<token>@<host>:6379
	} `json:"upstash"`

	Pool struct {
		MaxInFlight        int    `json:"max_in_flight"`        // 单账号最大在途请求数，0 = 不限
		MaxInFlightGlobal  int    `json:"max_in_flight_global"` // global 域单账号在途上限（WAF 风控紧域压低并发），0 = 回落默认 2
		BreakerThreshold   int    `json:"breaker_threshold"`    // 连续失败次数触发熔断，默认 3
		BreakerCooldown    string `json:"breaker_cooldown"`     // 基础熔断时长，默认 "30m"
		BreakerCooldownMax string `json:"breaker_cooldown_max"` // 指数退避封顶，默认 "6h"
		// 连败降权（issue #114）：ErrClient/传输层这类「不罚号」失败连续计数，达阈
		// 临时出池。与冷却/熔断并存取更长者不叠加。默认 5 次 / 10m。
		DegradeThreshold   int     `json:"degrade_threshold"`    // 连败次数触发降权，默认 5
		DegradeCooldown    string  `json:"degrade_cooldown"`     // 降权时长（固定，非指数退避），默认 "10m"
		DegradeCooldownMax string  `json:"degrade_cooldown_max"` // 降权时长的上限钳制，默认 "2h"（仅当 cooldown 超该值才钳制）
		IdleWeightPerHour  float64 `json:"idle_weight_per_hour"` // 闲置补偿：每小时未用 +0.5 权重
		IdleWeightMax      float64 `json:"idle_weight_max"`      // 闲置补偿封顶，默认 5.0
		// PreferExpiring 快过期积分加权开关，默认 true。开启且 expiring_soon 窗口内
		// 存在有效批次时，该账号选号权重 ×3（虚拟实例，见 pool 路由加权）；
		// 不按到期时间排序、与批次金额无关（issue #101 对齐实现口径）。
		// 关闭后完全不使用到期信息选号。
		PreferExpiring bool `json:"prefer_expiring"`
		// ExpiringSoon 快过期积分窗口（如 "168h"=7天）：签到/余额刷新时，到期时间在
		// 此窗口内的批次令账号命中上述 ×3 加权；窗口开大 → 命中账号变多、
		// 偏好被稀释。空/0 = 禁用该加权门槛。
		ExpiringSoon string `json:"expiring_soon"`
		// CostExploreInterval costTier 条件探索窗口（issue #136 方案 a′）：tier 0
		// 垄断层存在且 tier 1 有成员时，距上次探索 ≥ 窗口则本次 pick 生效层切
		// tier 1-only（探索=搭车改道，零新增上游请求；成功即毕业，失败走既有
		// 错误策略）。默认 "30m"（≤48 次/天/模型）；"0" 关停（完全回到现状行为）；
		// 空值回落默认。
		CostExploreInterval string `json:"cost_explore_interval"`
		// CreditFloor 积分保底：账号余额低于该值时，对实测收费模型（tier 2）不再
		// 参与选号——防止收费请求把余额打穿、连免费模型都 402 冷却到次日签到。
		// tier 0（免费）/ tier 1（无观测）不受限；签到回血越过 floor 自动恢复。
		// 默认 0 = 关闭；负值钳 0。
		// ReserveCredits 保留积分阈值：余额**已知**且 <= 该值的账号停止接单（仍在池中、
		// 照常跑定时任务，充值后自动恢复）。上游余额耗尽会发提醒短信，设阈值即避免被用到 0。
		// 未配置（键缺席）→ 默认 10；显式写 0 = 关闭；从未查到余额的账号不受影响。
		// 指针类型用于区分「未配置」（nil → 默认 10）与「显式 0」（关闭）。
		ReserveCredits *int64 `json:"reserve_credits"`
		// ReserveCreditsSoft 保留积分**软线**：余额 <= 该值只停「新会话」，已绑定在这个号上
		// 的会话继续烧到 reserve_credits（硬线）才换号。默认 0 = 关闭（行为与旧版一致）。
		// 为什么要这条线：上游前缀缓存是按账号算的，一个几十万 token 的会话在临界点被
		// 换号就要整段重算，代价远高于让它把余额烧到硬线（上游 #102）。
		ReserveCreditsSoft int64 `json:"reserve_credits_soft"`
		// ReserveCreditsByRealm 按域覆盖上面的阈值（键 "cn"/"global"，0 = 该域关闭）；
		// 未写的域回落全局值。
		ReserveCreditsByRealm map[string]int64 `json:"reserve_credits_by_realm"`
		// ReserveCreditsByUID 账号级覆盖上面的阈值（对应上游 #68）：键 = uid，值 = 该号
		// 阈值；0 = 该号允许用到 0（「指定号清仓，其他号留底」）。优先级
		// uid > reserve_credits_by_realm > reserve_credits；未写的号照旧回落。
		// 负值/空键视为非法直接剔除（等价未配置）—— 不钳 0：钳 0 会悄悄变成「允许烧穿」。
		ReserveCreditsByUID map[string]int64 `json:"reserve_credits_by_uid"`
		// AccountPriority / AccountShare 账号级路由偏好（issue #62），键 = uid。
		//   account_priority: {"<uid>": 1} 小 = 先消耗；配了的号构成「先烧层」，层内可用时
		//     其余号不接单，层内烧空/冷却/停牌后自动让位给下一层。
		//   account_share: {"<uid>": 70, "<uid2>": 30} 同层内按归一化比例分流量。
		// 非正值由 normalize 剔除（等价未配置）。
		AccountPriority map[string]int     `json:"account_priority"`
		AccountShare    map[string]float64 `json:"account_share"`
		// CreditFloorMaxRate 保底兜底允许的目录倍率上限（issue #30 / PR #2）：
		// 0.2 = 触底号上放行 x0.11 这类便宜模型、x1.62 仍拦；0 = 严格模式；负值钳 0。
		CreditFloorMaxRate float64 `json:"credit_floor_max_rate"`
		// SelectionStrategy 选号策略：weighted（缺省，加权随机）/ round_robin（轮询）/
		// sequential（顺序耗尽：当前号用到不可用才换）。策略只在「已过全部可用性判定」
		// 的候选里决定选哪个——健康/冷却/在途/积分保底/成本分层/账号优先级全部先于它，
		// 所以切到 sequential 也烧不穿 credit_floor。热生效。
		SelectionStrategy string `json:"selection_strategy"`

		CreditFloor int64 `json:"credit_floor"`
		// ModelQuotaSkipPercent 上游 usage.quota 的「该模型 24h 窗口已用百分比」阈值
		// （#305）。达到就把该 (账号, 模型) 停车到这个窗口的重置时刻，不必先撞 6004。
		// 0 = 关闭（默认，行为与旧版一致）；负数钳 0，>100 钳 100。
		// 只对上游下发 usage.quota 的模型生效（免费/促销档 `-free` 那类），付费档没有该
		// 字段。percent 是整数粒度，且 shared_models 非空时只停当前模型。
		ModelQuotaSkipPercent int `json:"model_quota_skip_percent"`
		// 主动配额扫描（internal/quotascan）：默认关闭。周期按合法区间钳制 —— 太密会把
		// 上游打穿、太疏等于没开；0/负数回落默认 360，**不表示关闭**，关闭只由
		// quota_scan_enabled 决定（两个语义分开）。
		QuotaScanEnabled         bool     `json:"quota_scan_enabled"`
		QuotaScanIntervalMinutes int      `json:"quota_scan_interval_minutes"`
		QuotaScanBatch           int      `json:"quota_scan_batch"`
		QuotaScanMaxFails        int      `json:"quota_scan_max_fails"`
		QuotaScanModels          []string `json:"quota_scan_models"`
		// CreditFloorByRealm 积分保底按域覆盖（issue #147）：键只认 "cn"/"global"，
		// 未写的域回落 CreditFloor，写 0 = 该域关闭保底。
		//
		// 动机：留 1000 分养号的国内池和只留 350 分接低流量的国际池，此前只能共用
		// 一个阈值 —— 要么国内号被过度消耗，要么国际号被过度保护。
		CreditFloorByRealm map[string]int64 `json:"credit_floor_by_realm,omitempty"`
		// BalanceWindow 窗口用量调度窗口（issue #112）：>0 时按 (账号, 模型) 本窗口
		// 已花的 token 反比降权，把热点号打散；"0" 关停（行为同旧版）。缺省 1h。
		BalanceWindow string `json:"balance_window"`
		// DailyCreditLimit 每账号每日积分预算：单账号当日累计实扣 usage.credit（跨模型
		// 求和）达到该值后不再被选号，粘性路径同样拒绝（handler 解绑后走普通轮换），
		// 次日 0 点（CST，见 internal/cst）自动恢复。0 = 关闭（默认，行为与引入前一致）。
		// 与 budget.daily_credit_limit 的分工：那是整池闸，这是单账号闸；两者都开时
		// 谁先到顶谁生效。float64：上游 credit 是小数，10 次 0.1 级扣费要能累加。
		DailyCreditLimit float64 `json:"daily_credit_limit"`
		// ModelFallback 模型降级路由表：key = 客户端请求的模型（裸名），
		// value = 该模型被 6004 模型级限流时改用的等价模型。
		// 例：{"deepseek-v4.1-flash": "deepseek-v4-flash"}。
		//
		// 语义：等价模型是同一底层能力、只是计价不同；便宜的那个被限流时改用
		// 稍贵的继续服务（可用性优先），限流解除后自动回原模型（不写持久状态）。
		// 只对 6004 生效；11102/11101/普通 429/5xx 都不降级。缺省 nil = 不降级。
		ModelFallback map[string]string `json:"model_fallback"`
	} `json:"pool"`

	SessionSticky struct {
		Enabled    bool   `json:"enabled"`     // 默认 true
		TTL        string `json:"ttl"`         // 会话绑定 TTL，默认 "30m"
		GCInterval string `json:"gc_interval"` // 会话 GC 周期，默认 "5m"
		// HistoryDepth 每个会话保留几个候选账号（MRU 列表长度），默认 3。
		HistoryDepth int `json:"history_depth"`
		// MaxMessages 超过该消息条数的请求不参与粘性（0 = 不限）。
		MaxMessages int `json:"max_messages"`
	} `json:"session_sticky"`

	// 解析后
	SoftRateDur            time.Duration `json:"-"`
	SoftRateMaxDur         time.Duration `json:"-"`
	SoftResetMaxDur        time.Duration `json:"-"`
	BreakerCooldownDur     time.Duration `json:"-"`
	BreakerCooldownMaxD    time.Duration `json:"-"`
	DegradeCooldownDur     time.Duration `json:"-"`
	DegradeCooldownMaxD    time.Duration `json:"-"`
	SessionTTL             time.Duration `json:"-"`
	SessionGCInterval      time.Duration `json:"-"`
	BalanceRefreshInterval time.Duration `json:"-"` // 0 = 不启动（enabled=false）
	// TaskSweepInterval 解析后的补领清扫间隔；0 = 不启动（task_sweep_enabled=false）。
	TaskSweepInterval time.Duration `json:"-"`
	ExpiringSoonDur   time.Duration `json:"-"`
	// KeepaliveRefreshWindowDur 解析后的周期保活临期窗口；空回落 720h，<=0 报错。
	KeepaliveRefreshWindowDur time.Duration `json:"-"`
	// CostExploreIntervalDur 解析后的 costTier 探索窗口（issue #136）；0 = 关停。
	CostExploreIntervalDur time.Duration `json:"-"`
	// ServerReadTimeoutDur 解析后的入站请求读取上限（issue #100）；0 = 不限制。
	ServerReadTimeoutDur time.Duration `json:"-"`
	// ShutdownTimeoutDur 解析后的优雅关停窗口；<=0 = 不等待在途请求直接退。
	ShutdownTimeoutDur time.Duration `json:"-"`
	// HeadKeepaliveDur 解析后的首帧心跳间隔（缺省 1.5s，0 = 关闭）。
	HeadKeepaliveDur time.Duration `json:"-"`
	// ServerMaxBodyMB 所有入站读体端点的请求体上限（MB）；0 = 用 32MB 安全上限。
	ServerMaxBodyMB int `json:"-"`
	// RestrictionHoldDur 解析后的 11140 连坐全池暂停时长；0 = 只停手不暂停。
	RestrictionHoldDur time.Duration `json:"-"`
	// BudgetStateFile 解析后的积分闸落盘路径（空 = 只存内存）。
	BudgetStateFile string `json:"-"`
	// MetricsEnabled 暴露 GET /metrics（Prometheus 文本 0.0.4）。缺省关闭：
	// 指标含池健康分布，不该默认对外暴露。
	MetricsEnabled bool `json:"metrics_enabled"`
	// Admin 运维接口（手动补跑排程）与操作审计。整段缺省关闭——它能让调用者
	// 立刻对全池账号发起上游动作，不该默认对外暴露。
	Admin struct {
		// Enabled 注册 POST /admin/tasks/{name}/run。
		Enabled bool `json:"enabled"`
		// AuditEnabled 把每次 /admin 操作追加一行 JSONL（谁、何时、对什么、结果）。
		AuditEnabled bool `json:"audit_enabled"`
		// AuditFile 审计日志路径；缺省 ./data/admin_audit.log。
		AuditFile string `json:"audit_file"`
	} `json:"admin"`

	// Alerting 账号池可用性阈值告警（见 internal/alert）。整段缺省关闭。
	//
	// 语义是「连续 N 个 tick 都坏才告警，连续 M 个 tick 都恢复才解除」——单次抖动
	// 不该把人半夜叫起来；webhook 用 HMAC-SHA256 签（X-WB2A-Signature），接收方可验真。
	Alerting struct {
		Enabled    bool   `json:"enabled"`
		WebhookURL string `json:"webhook_url"`
		// Secret 非空时给每个 POST 加 HMAC-SHA256 签名头。
		Secret string `json:"secret"`
		// IntervalSeconds 采样间隔（缺省 30s）；TimeoutSeconds 单次 POST 超时（缺省 5s）。
		IntervalSeconds int `json:"interval_seconds"`
		TimeoutSeconds  int `json:"timeout_seconds"`
		// StartupGraceSeconds 启动宽限（缺省 30s）：刚起来池还没填完，别立刻报「健康号不足」。
		StartupGraceSeconds int `json:"startup_grace_seconds"`
		// MinHealthyCN / MinHealthyGlobal 该域健康号下限；<=0 = 不检查该域。
		MinHealthyCN     int `json:"min_healthy_cn"`
		MinHealthyGlobal int `json:"min_healthy_global"`
		// RecoverHealthy 解除告警的健康号数（缺省 1）。
		RecoverHealthy int `json:"recover_healthy"`
		// BreakerThreshold 两域熔断号合计达此值告警；<=0 = 不检查。
		BreakerThreshold int `json:"breaker_threshold"`
		// ForTicks / ClearTicks 连续坏 / 连续好各需几个 tick 才改状态（缺省 2 / 2）。
		ForTicks   int `json:"for_ticks"`
		ClearTicks int `json:"clear_ticks"`
		// SendResolve 恢复时也推一条 resolve（缺省不推，只推 alert）。
		SendResolve bool `json:"send_resolve"`
		// PoolPctThreshold 额度池使用率告警阈值（issue #400，model_limits 的
		// pool.pct）；<= 0 = 关闭（默认关：pct 是推算额度，可能长时间 > 1）。
		PoolPctThreshold float64 `json:"pool_pct_threshold"`
		// PoolPctModels 逗号分隔模型全名（如 cn:deepseek-v4.1-flash）；空 = 全部行。
		PoolPctModels string `json:"pool_pct_models"`
	} `json:"alerting"`

	// Watchdog 上游目录改版监控：定期对「客户端实际看到的 /v1/models」取指纹，
	// 变了就经告警通道通知（未配 webhook 时只写日志）。缺省关闭——只在「想第一时间
	// 知道上游改了目录」时有价值，开了才有轮询成本。
	Watchdog struct {
		Enabled         bool `json:"enabled"`
		IntervalSeconds int  `json:"interval_seconds"`
	} `json:"watchdog"`
}

// Default 默认配置。
func Default() *Config {
	c := &Config{
		// 默认只监听回环（review H7）：默认值决定绝大多数部署的实际暴露面，
		// ":7863" + 空密钥 = 同网段任何人都能白嫖账号、调面板接口、读日志。
		// 要对外提供服务必须显式改成 0.0.0.0:7863 **并**配置 api_key（见 checkListenKey）。
		Listen:    "127.0.0.1:7863",
		APIKey:    "",
		AuthDir:   "./auths",
		StateFile: "./data/state.json",
	}
	c.Cooldown.SoftRate = "600s"
	c.Cooldown.SoftRateMax = "2h"
	c.Cooldown.SoftResetMax = "24h"
	// 思考档位策略缺省：按模型最高档补缺档请求，但客户端显式档位优先，
	// 且不覆盖客户端的关闭思考意图。
	c.Thinking.Enabled = true
	c.Thinking.DefaultEffort = "max"
	c.Thinking.ClientPriority = true
	c.Thinking.OverrideScope = "level"
	c.Server.ReadTimeout = "300s"
	// W5-04：默认失败关闭（非回环必须带 key）。显式 false 才回到旧的全开行为。
	c.Server.RequireAPIKey = true
	c.Panel.PackageDetailLimit = 5
	c.Logging.RequestArchiveEnabled = true
	c.Logging.RequestRetentionDays = 7
	c.Logging.RequestArchiveMaxMB = 100
	// 缺省 true 靠显式赋值实现（同 Schedule 开关）：JSON 里键缺席时字段保留此值，
	// 只有显式 false 才关闭来源记录。
	c.Logging.RequestClientInfo = true
	c.Accounts.ReloadInterval = "10s"
	c.Accounts.ReloadDeleteConfirm = 2
	c.Logging.PanelLogEnabled = true
	c.Logging.PanelLogRetentionDays = 7
	c.Logging.PanelLogMaxMB = 50
	c.Schedule.CheckinHours = []int{9, 21}
	c.Schedule.TravelHours = []int{9, 21}
	c.Schedule.ActivityHours = []int{10}
	c.Schedule.KeepaliveHours = []int{22}
	// 周期保活临期窗口默认 7 天：排程保活只刷新一周内到期的凭证，其余账号不动。
	c.Schedule.KeepaliveRefreshWindow = "720h"
	c.Schedule.GrowthHours = []int{1}
	// 开关「缺省 true」靠这几行实现：Load 先取 Default() 再 json.Unmarshal 覆盖，
	// 键缺席（或为 null）时字段原样保留 true，只有显式 false 才关。
	c.Schedule.CheckinEnabled = true
	c.Schedule.GrowthEnabled = true
	c.Schedule.TravelEnabled = true
	c.Schedule.ActivityEnabled = true
	c.Schedule.KeepaliveEnabled = true
	c.Server.ShutdownTimeout = "30s"
	c.Schedule.BalanceRefreshEnabled = true
	c.Schedule.BalanceRefreshMinutes = 5
	// 补领清扫缺省开：它是唯一能兜住「达标那一刻没人点按钮」的通路，关掉等于让奖励
	// 一直挂着直到下次有人手动执行同一任务（可能几天后）。
	c.Schedule.TaskSweepEnabled = true
	c.Schedule.TaskSweepMinutes = 15
	// 11140 连坐暂停缺省 30 分钟：一个请求顺着换号把整池送进风控的代价远高于停半小时。
	c.Upstream.RestrictionHoldSeconds = 1800
	// 人味化开关缺省关闭：旧部署行为逐字不变，要开的人显式配。
	c.Schedule.BalanceRefreshJitterPermill = 0
	c.Upstream.TimeoutSeconds = 120
	c.Upstream.HeaderTimeoutSeconds = 60
	// HeaderTimeoutSeconds/IdleTimeoutSeconds 默认 0（未设置态），回落见 normalize()。
	c.Upstream.HeaderTimeoutSeconds = 0
	c.Upstream.IdleTimeoutSeconds = 0
	// Global.Enabled 缺省 true（纯 CN 行为不变：CN 账号恒判 cn，global base 不被使用）；
	// ChatBase/BillingBase 缺省空（回落内置默认）。
	c.Global.Enabled = true
	c.Features.SanitizeBlacklistFingerprints = true
	// 预告式收尾救援缺省开启（issue #245 的长会话断写靠它）；agent 客户端可关（#273）。
	c.Features.NarrationEnabled = true
	// 托管 web_search 缺省开启（Claude Code / Codex 的联网能力靠它）；嫌探测轮太贵的可关（#396）。
	c.Features.HostedWebSearchEnabled = true
	c.Features.SanitizeBrandScope = "identity"
	// 6020/6021 排队等待（见 internal/server/handler.go 的 ErrUpstreamBusy 分支）：
	// 缺省等一轮（60s 上限），避免把上游明说「40 秒后再来」的排队秒变成客户端可见失败。
	c.Features.BusyRetry = true
	c.Features.BusyWaitSeconds = 60
	// 加号绑定号池出口缺省开启：登录也走代理，落盘后钉成该号的固定绑定。
	// 显式 false 回到「登录直连」，供出口不支持登录域名的部署（如只放行 workbuddy.cn
	// 的线路登录 codebuddy.ai 站点会 503）按需关掉。
	c.Features.LoginBindProxy = true
	// 3D 临时凭证自动签发缺省 true：打开 three_d_enabled 即开箱可用，无须手工收集
	// ck_t_。显式 false 退回「只用手工凭证表」。
	c.Features.ThreeDAutoToken = true
	c.Prompt.Mode = "passthrough" // 缺省 passthrough：透传客户端原始 system（对齐上游；custom 由用户显式选择）
	// 身份首句替换缺省关闭（老配置无该键 → false），但文本预置默认值，
	// 面板勾选后无需再填。
	c.Prompt.IdentityOverrideText = prompt.DefaultHarnessIdentity
	c.Pool.MaxInFlight = 3
	// MaxInFlightGlobal 缺省 2：global 域 WAF 风控更紧，压低单号并发（WAF 403 修复
	// P1-1）；0/负数 normalize 回落默认（与 max_in_flight 的 0=不限语义不同，分档键
	// 的 0 没有合理语义，回退分档默认最稳）。
	c.Pool.MaxInFlightGlobal = 2
	c.Pool.BreakerThreshold = 3
	c.Pool.BreakerCooldown = "30m"
	c.Pool.BreakerCooldownMax = "6h"
	c.Pool.DegradeThreshold = 5
	c.Pool.DegradeCooldown = "10m"
	c.Pool.DegradeCooldownMax = "2h"
	c.Pool.IdleWeightPerHour = 0.5
	c.Pool.IdleWeightMax = 5.0
	c.Pool.PreferExpiring = true
	c.Pool.ExpiringSoon = "168h" // 快过期窗口默认 7 天：官方活动奖励积分多在两周内过期
	// costTier 探索默认 30m（issue #136：垄断破除 + 搭车改道零新增请求）；"0" 关停。
	c.Pool.CostExploreInterval = "30m"
	c.SessionSticky.Enabled = true
	c.SessionSticky.TTL = "30m"
	c.SessionSticky.GCInterval = "5m"
	c.Admin.AuditFile = "./data/admin_audit.log"
	c.Budget.StateFile = "./data/budget.json"
	c.Alerting.IntervalSeconds = 30
	c.Alerting.TimeoutSeconds = 5
	c.Alerting.StartupGraceSeconds = 30
	c.Alerting.MinHealthyCN = 1
	c.Alerting.RecoverHealthy = 1
	c.Alerting.ForTicks = 2
	c.Alerting.ClearTicks = 2
	c.Watchdog.IntervalSeconds = 3600 // 目录变化是低频事件，一小时一次足够
	return c
}

// Load 从文件读，再用 WB2A_* env 覆盖。
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		// 目录检查：Docker bind mount 在宿主机文件缺失时会静默创建同名目录，
		// 直接 ReadFile 会报 "Incorrect function" 之类晦涩错误，这里给出可操作提示。
		if st, statErr := os.Stat(path); statErr == nil && st.IsDir() {
			return nil, fmt.Errorf("config %s 是目录而非文件——"+
				"Docker 部署时若宿主机缺少 config.json，bind mount 会创建同名目录。"+
				"请删除该目录（程序会自动生成带随机 api_key 的配置），或手工放一份自己的 config.json", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		// Windows 记事本「UTF-8 带 BOM」保存的配置在这里必须先剥：下面直接
		// ApplyJSON，json.Unmarshal 见到 \ufeff 就报 invalid character、启动 Fatalf。
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		// 只做 JSON 覆盖，**不校验**（bug P0-1）：ParseConfigInto 内部会 normalize，
		// 而 normalize 里的 checkListenKey 要看 api_key —— 此时 applyEnv 还没跑，
		// "文件里只写 listen、密钥走 WB2A_API_KEY" 这种最常见的容器部署会直接
		// 报「必须配置非空 api_key」起不来，尽管环境变量里明明有。
		if err := ApplyJSON(raw, c); err != nil {
			return nil, err
		}
	}
	applyEnv(c) // 必须在 normalize 之前
	if err := c.normalize(); err != nil {
		return nil, err
	}
	return c, nil
}

// ApplyJSON 只把 JSON 覆盖到 c 上，不做 normalize（不校验、不补默认）。
//
// 调用方必须自己保证顺序：ApplyJSON → applyEnv → normalize。
// 顺序错了就会出现「env 里的密钥还没生效、校验已经用文件里的空值把你拦下」（bug P0-1）。
func ApplyJSON(raw []byte, c *Config) error {
	if err := json.Unmarshal(raw, c); err != nil {
		// 容错重试（回归修复）：面板表单曾把 logging.request_retention_days 以
		// **字符串**提交（input 没写 type=number），config.json 里落成 "7"，
		// 下次启动就是这个错：
		//   parse config: json: cannot unmarshal string into Go struct field
		//   Config.logging.request_retention_days of type int
		// 网关直接起不来。前端已修，这里兜住**已经在盘上的坏文件**：
		// 只纠正明确知道的数值字段（不做全局类型猜测 —— 那会把 "123" 这类
		// 合法字符串字段也改掉），纠正后重试一次。
		if fixed, names, ok := coerceNumericStrings(raw); ok {
			if err2 := json.Unmarshal(fixed, c); err2 == nil {
				log.Printf("WARN: config 里 %s 被存成了字符串，已按数字解析"+
					"（在面板里重新保存一次即可写回数字）", strings.Join(names, ", "))
				return nil
			}
		}
		return fmt.Errorf("parse config: %w", err)
	}
	return nil
}

// numericStringFields 面板表单可能以字符串提交的数值字段（section, key）。
//
// 为什么要列出来：前端 input 的类型决定 collectConfig 是发数字还是发字符串，
// 漏写 type="number" 就会把 "7" 写进 config.json，而 Go 侧字段是 int —— 解析
// 直接失败，表现出来的却是「网关起不来」。这张表只用于**容错解码**，
// 不是校验白名单。
var numericStringFields = [][2]string{
	{"logging", "request_retention_days"},
	{"logging", "request_archive_max_mb"},
	{"panel", "package_detail_limit"},
	{"pool", "max_in_flight"},
	{"pool", "max_in_flight_global"},
	{"pool", "breaker_threshold"},
	{"pool", "degrade_threshold"},
	{"pool", "credit_floor"},
	{"pool", "balance_window"},
	{"schedule", "balance_refresh_minutes"},
	{"schedule", "account_spread_seconds"},
	{"upstream", "timeout_seconds"},
	{"upstream", "header_timeout_seconds"},
	{"upstream", "idle_timeout_seconds"},
	{"upstream", "model_idle_timeout_seconds"},
	// 这两个在 **pool** 段（config.go 的 Pool.IdleWeightPerHour/Max），
	// 早先挂到 upstream 段的话永远命中不到真实字段 —— 报告 #1。
	{"pool", "idle_weight_per_hour"},
	{"pool", "idle_weight_max"},
}

// coerceNumericStrings 把这些字段上「看起来是数字的字符串」改回 JSON 数字。
// 返回纠正后的字节、被纠正的字段名、是否发生了纠正。
//
// 用 UseNumber 读，未改动的数字原样保留（避免 float64 往返改变精度/写法）。
func coerceNumericStrings(raw []byte) ([]byte, []string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, nil, false
	}
	var fixed []string
	for _, pair := range numericStringFields {
		sec, _ := root[pair[0]].(map[string]any)
		if sec == nil {
			continue
		}
		str, ok := sec[pair[1]].(string)
		if !ok {
			continue
		}
		t := strings.TrimSpace(str)
		if t == "" {
			continue
		}
		if _, err := strconv.ParseFloat(t, 64); err != nil {
			continue // 不是数字就不动，交给正常报错
		}
		sec[pair[1]] = json.Number(t)
		fixed = append(fixed, pair[0]+"."+pair[1])
	}
	if len(fixed) == 0 {
		return nil, nil, false
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, nil, false
	}
	return out, fixed, true
}

// ParseConfigInto 把 JSON 覆盖到 c 上并 normalize（不做 env、不读文件）。
// 面板保存配置走这条路径：与 Load 完全同一套解析/校验逻辑，避免两处漂移。
// UTF-8 BOM 在这里剥（saveConfig 用 os.ReadFile 直读，不过 safefile.Read）。
func ParseConfigInto(raw []byte, c *Config) (*Config, error) {
	// Windows 记事本「UTF-8 带 BOM」保存的配置会让 json 解析直接报
	// invalid character '\ufeff'（启动 Fatalf、面板保存拒绝）。在读取边界剥掉。
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if err := ApplyJSON(raw, c); err != nil {
		return nil, err
	}
	if err := c.normalize(); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseConfig 基于默认值解析一段配置 JSON（等价于 Load 的文件分支，但不读环境变量）。
func ParseConfig(raw []byte) (*Config, error) {
	return ParseConfigInto(raw, Default())
}

// WriteDefault 在 path 落一份推荐配置（首次运行自动生成，双击即开免手工复制样例）。
// 值取自 Default()（含超时/熔断/签到排程等推荐值），api_key 用 crypto/rand 随机生成：
// 安全默认优于示例占位符（listen 绑定 0.0.0.0，空 key 会把网关裸暴露给局域网）。
// 返回生成的 key 供启动日志透出。已存在时经 O_EXCL 原子拒绝，绝不改写用户配置。
func WriteDefault(path string) (string, error) {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("gen api_key: %w", err)
	}
	key := "sk-" + base64.RawURLEncoding.EncodeToString(raw)
	c := Default()
	c.APIKey = key
	_ = c.normalize() // Default() 全合法，normalize 仅补齐 header/idle 超时的展示值
	out, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal config: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("mkdir config dir: %w", err)
		}
	}
	// O_EXCL 原子拒绝覆盖：即使调用方漏判"不存在"，也绝不悄悄改写用户已有配置。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(out); err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	// 必须 Sync 再 Close（bug #15）：这是 O_EXCL 生成的「唯一一份密钥」，
	// 掉电/进程被强杀时可能留下 0 字节或半截 config.json，下次启动 Load 直接
	// 报 parse config，而密钥无处可寻。与 auth.ReplaceAtomic 的写分支同口径。
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("sync config: %w", err)
	}
	return key, nil
}

func applyEnv(c *Config) {
	if v := os.Getenv("WB2A_LISTEN"); v != "" {
		c.Listen = v
	}
	if v := os.Getenv("WB2A_API_KEY"); v != "" {
		c.APIKey = v
	}
	if v := os.Getenv("WB2A_REQUIRE_API_KEY"); v != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			c.Server.RequireAPIKey = b
		}
	}
	if v := os.Getenv("WB2A_AUTH_DIR"); v != "" {
		c.AuthDir = v
	}
	if v := os.Getenv("WB2A_STATE_FILE"); v != "" {
		c.StateFile = v
	}
	if v := os.Getenv("WB2A_SCHEDULE_BALANCE_REFRESH_JITTER_PERMILL"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			c.Schedule.BalanceRefreshJitterPermill = n
		}
	}
	if v := os.Getenv("WB2A_TLS_FINGERPRINT"); v != "" {
		c.Upstream.TLSFingerprint = v
	}
	if v := os.Getenv("WB2A_SOFT_RATE"); v != "" {
		c.Cooldown.SoftRate = v
	}
	if v := os.Getenv("WB2A_SOFT_RATE_MAX"); v != "" {
		c.Cooldown.SoftRateMax = v
	}
	if v := os.Getenv("WB2A_SOFT_RESET_MAX"); v != "" {
		c.Cooldown.SoftResetMax = v
	}
	if v := os.Getenv("WB2A_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.TimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_HEADER_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.HeaderTimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_IDLE_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.IdleTimeoutSeconds = n
		}
	}
	if v := os.Getenv("WB2A_THINKING_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Thinking.Enabled = b
		}
	}
	if v := os.Getenv("WB2A_THINKING_DEFAULT_EFFORT"); v != "" {
		c.Thinking.DefaultEffort = v
	}
	if v := os.Getenv("WB2A_THINKING_CLIENT_PRIORITY"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Thinking.ClientPriority = b
		}
	}
	if v := os.Getenv("WB2A_THINKING_OVERRIDE_SCOPE"); v != "" {
		c.Thinking.OverrideScope = v
	}
	if v := os.Getenv("WB2A_USER_AGENT"); v != "" {
		c.Upstream.UserAgent = v
	}
	if v := os.Getenv("WB2A_CLIENT_VERSION"); v != "" {
		c.Upstream.ClientVersion = v
	}
	if v := os.Getenv("WB2A_CLI_VERSION"); v != "" {
		c.Upstream.CliVersion = v
	}
	if v := os.Getenv("WB2A_CLIENT_NAME"); v != "" {
		c.Upstream.ClientName = v
	}
	if v := os.Getenv("WB2A_DEVICE_TOKEN"); v != "" {
		c.Upstream.DeviceToken = v
	}
	if v := os.Getenv("WB2A_DEVICE_TOKEN_FILE"); v != "" {
		c.Upstream.DeviceTokenFile = v
	}
	if v := os.Getenv("WB2A_DUMP_UPSTREAM"); v != "" {
		c.Upstream.DumpDir = v
	}
	if v := os.Getenv("WB2A_PASSTHROUGH_IP"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Upstream.PassthroughIP = b
		}
	}
	if v := os.Getenv("WB2A_SANITIZE_FINGERPRINTS"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Features.SanitizeBlacklistFingerprints = b
		}
	}
	if v := os.Getenv("WB2A_SANITIZE_BRAND_SCOPE"); v != "" {
		c.Features.SanitizeBrandScope = v
	}
	if v := os.Getenv("WB2A_REPAIR_DEFERRED_TOOL_ARGS"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Features.RepairDeferredToolArgs = b
		}
	}
	if v := os.Getenv("WB2A_EMBEDDINGS"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Features.EmbeddingsEnabled = b
		}
	}
	if v := os.Getenv("WB2A_PROMPT_MODE"); v != "" {
		c.Prompt.Mode = v
	}
	if v := os.Getenv("WB2A_PROMPT_FILE"); v != "" {
		c.Prompt.File = v
	}
	if v := os.Getenv("WB2A_EXPIRING_SOON"); v != "" {
		c.Pool.ExpiringSoon = v
	}
	if v := os.Getenv("WB2A_PREFER_EXPIRING"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Pool.PreferExpiring = b
		}
	}
	// 运维接口与审计：与上游同名 env，便于容器/脚本一键开。
	if v := os.Getenv("WB2A_ADMIN_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Admin.Enabled = b
		}
	}
	if v := os.Getenv("WB2A_ADMIN_AUDIT_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Admin.AuditEnabled = b
		}
	}
	if v := os.Getenv("WB2A_ADMIN_AUDIT_FILE"); v != "" {
		c.Admin.AuditFile = v
	}
	if v := os.Getenv("WB2A_METRICS_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.MetricsEnabled = b
		}
	}
	// 告警：webhook 地址/密钥不适合写进配置文件（会跟着仓库走），优先走 env。
	if v := os.Getenv("WB2A_ALERTING_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Alerting.Enabled = b
		}
	}
	if v := os.Getenv("WB2A_ALERTING_WEBHOOK"); v != "" {
		c.Alerting.WebhookURL = v
	}
	if v := os.Getenv("WB2A_ALERTING_SECRET"); v != "" {
		c.Alerting.Secret = v
	}
	if v := os.Getenv("WB2A_ALERTING_MIN_HEALTHY_CN"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Alerting.MinHealthyCN = n
		}
	}
	if v := os.Getenv("WB2A_ALERTING_MIN_HEALTHY_GLOBAL"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Alerting.MinHealthyGlobal = n
		}
	}
	if v := os.Getenv("WB2A_ALERTING_POOL_PCT_THRESHOLD"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			c.Alerting.PoolPctThreshold = f
		}
	}
	if v := os.Getenv("WB2A_ALERTING_POOL_PCT_MODELS"); v != "" {
		c.Alerting.PoolPctModels = v
	}
	if v := os.Getenv("WB2A_WATCHDOG_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.Watchdog.Enabled = b
		}
	}
	if v := os.Getenv("WB2A_WATCHDOG_INTERVAL_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			c.Watchdog.IntervalSeconds = n
		}
	}
}

// placeholderKeys 已知的占位密钥：示例配置里的值，等于没有密钥。
var placeholderKeys = map[string]bool{"test_key": true, "CHANGE_ME": true, "changeme": true}

// checkListenKey 拒绝「非回环监听 + 空/占位密钥」的组合（review H7）。
func (c *Config) checkListenKey() error {
	if strings.TrimSpace(c.Listen) == "" || c.Listen == ":" {
		// 归一化后仍为空/只有冒号：ListenAndServe 会报 "missing port in address"，
		// 那条错误指不到"配置漏填 listen"这个真实原因（review 观察项 2）。
		return fmt.Errorf("listen: 为空（请填 127.0.0.1:7863 或 0.0.0.0:7863）")
	}
	if isLoopbackListen(c.Listen) {
		return nil // 只给本机用：裸奔可接受（也正是 APK 内的形态）
	}
	k := strings.TrimSpace(c.APIKey)
	if k == "" || placeholderKeys[k] {
		shown := k
		if shown == "" {
			shown = "（空）"
		}
		return fmt.Errorf("api_key: listen=%q 不是回环地址，必须配置非空且非占位的 api_key（当前 %s）。"+
			"生成一个：openssl rand -hex 24；或把 listen 改成 127.0.0.1:7863 只给本机用", c.Listen, shown)
	}
	return nil
}

// isLoopbackListen 判断监听地址是否只对本机开放。
// 解析不出来的（"7863"、""、"0.0.0.0:7863"）一律按「对外」处理——宁可多要一个密钥。
func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr // 没有端口段时 SplitHostPort 报错，直接拿整串判
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// normalizeSelectionStrategy 归一选号策略名。与 pool.NormalizeStrategy 同口径，
// 但 config 层不 import pool（依赖方向），所以这里重写一份；两处取值集合由
// config_test 的断言对齐。
func normalizeSelectionStrategy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "round_robin", "rr", "round-robin", "roundrobin":
		return "round_robin"
	case "sequential", "sequential_exhaust", "seq", "exhaust", "sequentialexhaust":
		return "sequential"
	default:
		return "weighted"
	}
}

// normalizeModelRoutes 去掉两端空白并校验 models.routes。写错的值静默跳过等于
// 「配了不生效」，所以保存时就点名第几项：
//   - match / target 不能为空；
//   - target 不能带通配（通配目标等于把请求发到不存在的名字上，上游只会回 4xx）；
//   - match 不能带 cn:/global: 前缀（match 永远对裸名匹配，带前缀永远命中不了；
//     要锁渠道请写在 target 上）；
//   - target 一旦带前缀，只认 cn:/global:，且前缀后必须有模型名（写错前缀会被
//     当成裸名 `globall:x` 原样发给上游，错误现场离配置太远）。
func (c *Config) normalizeModelRoutes() error {
	for i := range c.Models.Routes {
		rt := &c.Models.Routes[i]
		rt.Match, rt.Target = strings.TrimSpace(rt.Match), strings.TrimSpace(rt.Target)
		if rt.Match == "" || rt.Target == "" {
			return fmt.Errorf("models.routes[%d]: match 和 target 都不能为空", i)
		}
		if strings.ContainsAny(rt.Target, "*?") {
			return fmt.Errorf("models.routes[%d]: target %q 不能带通配", i, rt.Target)
		}
		if prefix, _, cut := strings.Cut(rt.Match, ":"); cut && (prefix == "cn" || prefix == "global") {
			return fmt.Errorf("models.routes[%d]: match %q 不能带域前缀，锁渠道请写在 target 上", i, rt.Match)
		}
		if prefix, bare, cut := strings.Cut(rt.Target, ":"); cut {
			if prefix != "cn" && prefix != "global" {
				return fmt.Errorf("models.routes[%d]: target %q 的前缀只能是 cn: 或 global:", i, rt.Target)
			}
			if strings.TrimSpace(bare) == "" {
				return fmt.Errorf("models.routes[%d]: target %q 缺少模型名", i, rt.Target)
			}
		}
	}
	return nil
}

func (c *Config) normalize() error {
	if c.Alerting.PoolPctThreshold < 0 {
		return fmt.Errorf("alerting.pool_pct_threshold: 负值 %v 无意义（0 = 关闭）", c.Alerting.PoolPctThreshold)
	}
	var err error
	// 监听面 × 密钥一致性守卫放在 listen 归一化**之后**（见本函数末尾）：
	// 归一化会把 "7863" 补成 ":7863"，在此之前判定会把"还没补冒号"的形态当成
	// 对外地址，报错信息与真实原因错位（review 观察项 2）。
	if c.Panel.PackageDetailLimit <= 0 {
		c.Panel.PackageDetailLimit = 5
	}
	if c.Logging.RequestRetentionDays <= 0 {
		c.Logging.RequestRetentionDays = 7
	}
	// 面板日志保留参数：<=0 回落缺省（把保护悄悄关成 0 天/0 MiB 没有语义）。
	// 账号目录热重载：间隔解析失败 fail fast（静默回落 10s 会让「我关了轮询」变成
	// 「它还在动」）；确认次数 <=0 回落 2，1 合法（立即删，不建议但允许）。
	if c.Accounts.ReloadDeleteConfirm <= 0 {
		c.Accounts.ReloadDeleteConfirm = 2
	}
	// 主动配额扫描参数：周期按合法区间钳制（30min ~ 7d），0/负数回落 360。
	switch {
	case c.Pool.QuotaScanIntervalMinutes <= 0:
		c.Pool.QuotaScanIntervalMinutes = 360
	case c.Pool.QuotaScanIntervalMinutes < 30:
		c.Pool.QuotaScanIntervalMinutes = 30
	case c.Pool.QuotaScanIntervalMinutes > 10080:
		c.Pool.QuotaScanIntervalMinutes = 10080
	}
	if c.Pool.QuotaScanBatch <= 0 {
		c.Pool.QuotaScanBatch = 4
	}
	if c.Pool.QuotaScanMaxFails <= 0 {
		c.Pool.QuotaScanMaxFails = 3
	}
	// 裸名域偏好（issue #320）：写错的值静默跳过等于「配了不生效」，保存时就点名。
	switch v := strings.ToLower(strings.TrimSpace(c.Models.BareRealm)); v {
	case "", "cn", "global", "auto":
		c.Models.BareRealm = v
	default:
		return fmt.Errorf("models.bare_realm: %q 不是合法档位（留空 / cn / global / auto）", c.Models.BareRealm)
	}
	if err = c.normalizeModelRoutes(); err != nil {
		return err
	}
	raw := strings.TrimSpace(c.Accounts.ReloadInterval)
	if raw == "" {
		raw = "10s"
	}
	d, derr := time.ParseDuration(raw)
	if derr != nil {
		return fmt.Errorf("accounts.reload_interval: %q 不是合法时长（例：10s / 1m / 0s）", c.Accounts.ReloadInterval)
	}
	if d < 0 {
		return fmt.Errorf("accounts.reload_interval: 不能为负（关闭轮询请写 \"0s\"）")
	}
	c.Accounts.ReloadInterval = raw
	c.ReloadIntervalDur = d

	if c.Logging.PanelLogRetentionDays <= 0 {
		c.Logging.PanelLogRetentionDays = 7
	}
	if c.Logging.PanelLogMaxMB <= 0 {
		c.Logging.PanelLogMaxMB = 50
	}
	if c.Logging.RequestArchiveMaxMB <= 0 {
		c.Logging.RequestArchiveMaxMB = 100
	}
	// 面板日志的回落与请求归档各管各的：request_archive_max_mb<=0 不能顺手把
	// panel_log_enabled 的显式 false 改回 true（false 是合法取值，不回落）。
	if c.Logging.PanelLogRetentionDays <= 0 {
		c.Logging.PanelLogRetentionDays = 7
	}
	if c.Logging.PanelLogMaxMB <= 0 {
		c.Logging.PanelLogMaxMB = 50
	}
	// 入站读取上限（issue #100）：空值回落默认 300s；"0" 合法（不限制）；
	// 负值无语义，fail fast（静默钳 0 会把保护悄悄关掉）。
	if c.Server.ReadTimeout == "" {
		c.Server.ReadTimeout = "300s"
	}
	if c.ServerReadTimeoutDur, err = time.ParseDuration(c.Server.ReadTimeout); err != nil {
		return fmt.Errorf("server.read_timeout: %w", err)
	}
	// 首帧心跳间隔：空回落 1.5s（等上游首帧期间补 SSE 注释帧，见 headkeepalive.go）；
	// "0" 合法（关闭）；负值 fail fast。
	if c.Server.HeadKeepalive == "" {
		c.Server.HeadKeepalive = "1500ms"
	}
	if c.HeadKeepaliveDur, err = time.ParseDuration(c.Server.HeadKeepalive); err != nil {
		return fmt.Errorf("server.head_keepalive: %q %w", c.Server.HeadKeepalive, err)
	}
	if c.HeadKeepaliveDur < 0 {
		return fmt.Errorf("server.head_keepalive: 负时长 %q 无意义", c.Server.HeadKeepalive)
	}
	// 排队等待上限：0 回落缺省 60s；负数合法（= 不等，直接把排队交给客户端）；
	// 超过 Retry-After 上报上限（600s）没有意义也无从验证，fail fast。
	if c.Features.BusyWaitSeconds == 0 {
		c.Features.BusyWaitSeconds = 60
	}
	if c.Features.BusyWaitSeconds > 600 {
		return fmt.Errorf("features.busy_wait_seconds: %d 超出允许范围 1–600", c.Features.BusyWaitSeconds)
	}
	// 优雅关停窗口：空回落 30s（分钟级在途 SSE 远比旧的固定 5s 常见）；"0" 合法
	// （立即退）；负值 fail fast。
	if c.Server.ShutdownTimeout == "" {
		c.Server.ShutdownTimeout = "30s"
	}
	if c.ShutdownTimeoutDur, err = time.ParseDuration(c.Server.ShutdownTimeout); err != nil {
		return fmt.Errorf("server.shutdown_timeout: %w", err)
	}
	if c.ShutdownTimeoutDur < 0 {
		return fmt.Errorf("server.shutdown_timeout: 负时长 %q 无意义（0 = 不等待）", c.Server.ShutdownTimeout)
	}
	switch {
	case c.Server.MaxBodyMB == nil:
		c.ServerMaxBodyMB = 64 // 缺省：远超真实长上下文，只挡内存炸弹
	case *c.Server.MaxBodyMB < 0:
		return fmt.Errorf("server.max_body_mb: 负值 %d 无意义（0 = 32MB 安全上限，null = 默认 64）", *c.Server.MaxBodyMB)
	default:
		c.ServerMaxBodyMB = *c.Server.MaxBodyMB // 0 = 由 handler 回落 32MB 安全上限
	}
	// 11140 连坐暂停时长：0 = 关闭（只保留命中即停手），负值无意义。
	if c.Upstream.RestrictionHoldSeconds < 0 {
		return fmt.Errorf("upstream.restriction_hold_seconds: 负值 %d 无意义（0 = 关闭）", c.Upstream.RestrictionHoldSeconds)
	}
	c.RestrictionHoldDur = time.Duration(c.Upstream.RestrictionHoldSeconds) * time.Second
	// 积分闸落盘路径：空字符串显式表示「只存内存」（测试/无盘部署），不回落默认。
	c.BudgetStateFile = c.Budget.StateFile
	if c.ServerReadTimeoutDur < 0 {
		return fmt.Errorf("server.read_timeout: 负时长 %q 无意义", c.Server.ReadTimeout)
	}
	// 空值回落（bug P1-2）：与 breaker_cooldown / degrade_cooldown / soft_rate_max 同一口径。
	// 此前这三个字段没兜底，config 里写 "" （用户以为"删掉=用默认"）会让
	// ParseDuration("") 失败、进程直接起不来。
	if c.Cooldown.SoftRate == "" {
		c.Cooldown.SoftRate = "600s"
	}
	if c.SoftRateDur, err = time.ParseDuration(c.Cooldown.SoftRate); err != nil {
		return fmt.Errorf("cooldown.soft_rate: %w", err)
	}
	// 空值回落默认 2h（Default() 已置值；此兜底覆盖显式 "" 与 Default() 被绕过的场景）。
	if c.Cooldown.SoftRateMax == "" {
		c.Cooldown.SoftRateMax = "2h"
	}
	if c.SoftRateMaxDur, err = time.ParseDuration(c.Cooldown.SoftRateMax); err != nil {
		return fmt.Errorf("cooldown.soft_rate_max: %w", err)
	}
	// 上游权威重置墙钟的合理性上限（默认 24h）：空值回落、非法值 fail fast，
	// 口径与 soft_rate_max 一致。应当明显大于 soft_rate_max，否则退化成旧行为。
	if c.Cooldown.SoftResetMax == "" {
		c.Cooldown.SoftResetMax = "24h"
	}
	if c.SoftResetMaxDur, err = time.ParseDuration(c.Cooldown.SoftResetMax); err != nil {
		return fmt.Errorf("cooldown.soft_reset_max: %w", err)
	}
	// 预算闸的取值校验：负值无语义，缓存率是百分比。
	if c.Budget.DailyBudget < 0 {
		return fmt.Errorf("budget.daily_budget: %v 不得为负；0 = 不限", c.Budget.DailyBudget)
	}
	if c.Budget.BurstCreditLimit < 0 {
		return fmt.Errorf("budget.burst_credit_limit: %v 不得为负；0 = 关闭", c.Budget.BurstCreditLimit)
	}
	if c.Budget.CacheLowRate < 0 || c.Budget.CacheLowRate > 100 {
		return fmt.Errorf("budget.cache_low_rate: %v 须在 0-100 之间（百分比）；0 = 关闭", c.Budget.CacheLowRate)
	}
	// 空值回落必须在 ParseDuration **之前**（issue B4）：`ParseDuration("")` 直接
	// 返回 invalid duration，配置里写 `"degrade_cooldown": ""` 会让进程启动失败，
	// 而下面那段"空值回落默认"的分支永远走不到。口径与 soft_rate_max 一致：
	// 空 → 回落默认，非法 → fail fast。
	if c.Pool.BreakerCooldown == "" {
		c.Pool.BreakerCooldown = "30m"
	}
	if c.Pool.BreakerCooldownMax == "" {
		c.Pool.BreakerCooldownMax = "6h"
	}
	if c.Pool.DegradeCooldown == "" {
		c.Pool.DegradeCooldown = "10m"
	}
	if c.Pool.DegradeCooldownMax == "" {
		c.Pool.DegradeCooldownMax = "2h"
	}
	if c.BreakerCooldownDur, err = time.ParseDuration(c.Pool.BreakerCooldown); err != nil {
		return fmt.Errorf("pool.breaker_cooldown: %w", err)
	}
	if c.BreakerCooldownMaxD, err = time.ParseDuration(c.Pool.BreakerCooldownMax); err != nil {
		return fmt.Errorf("pool.breaker_cooldown_max: %w", err)
	}
	if c.DegradeCooldownDur, err = time.ParseDuration(c.Pool.DegradeCooldown); err != nil {
		return fmt.Errorf("pool.degrade_cooldown: %w", err)
	}
	if c.DegradeCooldownMaxD, err = time.ParseDuration(c.Pool.DegradeCooldownMax); err != nil {
		return fmt.Errorf("pool.degrade_cooldown_max: %w", err)
	}
	if c.SessionSticky.TTL == "" { // 空值回落（bug P1-2）
		c.SessionSticky.TTL = "30m"
	}
	if c.SessionSticky.GCInterval == "" {
		c.SessionSticky.GCInterval = "5m"
	}
	if c.SessionTTL, err = time.ParseDuration(c.SessionSticky.TTL); err != nil {
		return fmt.Errorf("session_sticky.ttl: %w", err)
	}
	if c.SessionGCInterval, err = time.ParseDuration(c.SessionSticky.GCInterval); err != nil {
		return fmt.Errorf("session_sticky.gc_interval: %w", err)
	}
	// 负值视为「用默认」：HistoryDepth 0/负 → session.New 内取 3；MaxMessages 负 → 不限。
	if c.SessionSticky.HistoryDepth < 0 {
		c.SessionSticky.HistoryDepth = 0
	}
	// 快过期窗口：空 = 禁用（ExpiringSoonDur 0）；非空必须可解析（拼写错误 fail fast）。
	if c.Pool.ExpiringSoon != "" {
		if c.ExpiringSoonDur, err = time.ParseDuration(c.Pool.ExpiringSoon); err != nil {
			return fmt.Errorf("pool.expiring_soon: %w", err)
		}
	}
	if c.ExpiringSoonDur < 0 {
		c.ExpiringSoonDur = 0
		c.Pool.ExpiringSoon = "0"
	}
	// costTier 探索窗口（issue #136）：空值回落默认 30m（Default 已置；此兜底覆盖
	// 显式 ""）；"0" 是合法值（关停，完全回到现状行为），不回落；负值钳 0 同关停
	//（"−5m" 无合理语义）。
	if c.Pool.CostExploreInterval == "" {
		c.Pool.CostExploreInterval = "30m"
	}
	if c.CostExploreIntervalDur, err = time.ParseDuration(c.Pool.CostExploreInterval); err != nil {
		return fmt.Errorf("pool.cost_explore_interval: %w", err)
	}
	if c.CostExploreIntervalDur < 0 {
		// 负值钳 0 时同步回写字符串（bug #14）：与 expiring_soon 的处理同口径。
		// 否则配置里仍留 "-5m"，面板保存后写盘还是负值、重启再钳一次，
		// 而 restartRequiredFields 不含该键，用户看不到任何提示。
		c.CostExploreIntervalDur = 0
		c.Pool.CostExploreInterval = "0"
	}
	// 积分保底：负值钳 0（= 关闭）。0 是合法默认（关闭），无需空值回落。
	if c.Pool.CreditFloor < 0 {
		c.Pool.CreditFloor = 0
	}
	// 选号策略按别名归一（rr / round-robin / seq 等），未知值回落 weighted ——
	// 写错一个策略名不该让网关起不来，但必须**真的**落到 weighted 而不是空字符串。
	c.Pool.SelectionStrategy = normalizeSelectionStrategy(c.Pool.SelectionStrategy)
	if c.Pool.CreditFloorMaxRate < 0 {
		c.Pool.CreditFloorMaxRate = 0
	}
	// 每账号每日积分预算：0 = 关闭（默认），负值钳 0（老配置误写不炸启动）。
	// 不设非零默认是有意的——钱相关开关，升级不该静默开始拒流。
	if c.Pool.DailyCreditLimit < 0 {
		c.Pool.DailyCreditLimit = 0
	}
	// 保留积分（issue #147 同族）：nil = 未配置 → 默认 10；显式 0 = 关闭。
	switch {
	case c.Pool.ReserveCredits == nil:
		v := int64(10)
		c.Pool.ReserveCredits = &v
	case *c.Pool.ReserveCredits < 0:
		*c.Pool.ReserveCredits = 0
	}
	// 软线负值归零：0 = 关闭 = 新老会话都按硬线判（旧行为）。
	if c.Pool.ReserveCreditsSoft < 0 {
		c.Pool.ReserveCreditsSoft = 0
	}
	// 账号级保留积分覆盖：空键与负值剔除（0 是合法值：该号允许用到 0）。
	for uid, v := range c.Pool.ReserveCreditsByUID {
		if strings.TrimSpace(uid) == "" || v < 0 {
			delete(c.Pool.ReserveCreditsByUID, uid)
		}
	}
	for k, v := range c.Pool.ReserveCreditsByRealm {
		if k != "cn" && k != "global" {
			delete(c.Pool.ReserveCreditsByRealm, k)
			continue
		}
		if v < 0 {
			c.Pool.ReserveCreditsByRealm[k] = 0
		}
	}
	// 账号优先级/占比（issue #62）：非正值视为「未配置」直接剔除——0 在这里不是有意义的
	// 配置（既不是「最低优先级」也不是「零占比」），留着会让语义有两种解释。
	for uid, pr := range c.Pool.AccountPriority {
		if pr <= 0 {
			delete(c.Pool.AccountPriority, uid)
		}
	}
	for uid, sh := range c.Pool.AccountShare {
		if sh <= 0 {
			delete(c.Pool.AccountShare, uid)
		}
	}
	// 按域覆盖表：剔非法键（只认 cn/global）、负值归零；清空后留 nil（= 全部回落全局）。
	if len(c.Pool.CreditFloorByRealm) > 0 {
		clean := make(map[string]int64, 2)
		for k, v := range c.Pool.CreditFloorByRealm {
			if k != "cn" && k != "global" {
				continue
			}
			if v < 0 {
				v = 0
			}
			clean[k] = v
		}
		if len(clean) == 0 {
			c.Pool.CreditFloorByRealm = nil
		} else {
			c.Pool.CreditFloorByRealm = clean
		}
	}
	if c.Pool.BreakerThreshold <= 0 {
		c.Pool.BreakerThreshold = 3
	}
	// 连败降权参数缺省归一（非法/未设置回落默认，与 breaker_threshold 同风格）。
	// DegradeCooldown / DegradeCooldownMax 的空值回落已在上面的 duration 段做过
	// （bug P2-1：这里原有一份重复判断，且那时值早已被 ParseDuration 用过，永不命中）。
	if c.Pool.DegradeThreshold <= 0 {
		c.Pool.DegradeThreshold = 5
	}
	// global 在途分档（报告 #9）：`0` 是**有效值** = 不分档、回落 max_in_flight
	// （pool.SetMaxInFlightGlobal 的既定语义）。此前 `<= 0` 一律改成 2，
	// 配置里根本表达不出「不分档」，max_in_flight=8 时 global 号被静默压到 2 路。
	// 只有负数才是非法值，回落默认 2（WAF 403 修复 P1-1）。
	if c.Pool.MaxInFlightGlobal < 0 {
		c.Pool.MaxInFlightGlobal = 2
	}
	if c.Pool.IdleWeightPerHour <= 0 {
		c.Pool.IdleWeightPerHour = 0.5
	}
	if c.Pool.IdleWeightMax <= 0 {
		c.Pool.IdleWeightMax = 5.0
	}
	if c.Upstream.TimeoutSeconds <= 0 {
		c.Upstream.TimeoutSeconds = 120
	}
	// header 缺省回落 timeout（保"首字节前换号"既有语义）；idle 缺省走内置大值。
	// 任务书约定：0 一律视为"未设置"走默认，真正的"禁用"留待后续（避免歧义）。
	if c.Upstream.HeaderTimeoutSeconds <= 0 {
		c.Upstream.HeaderTimeoutSeconds = c.Upstream.TimeoutSeconds
	}
	if len(c.Upstream.ModelHeaderTimeoutSeconds) > 0 {
		clean := make(map[string]int, len(c.Upstream.ModelHeaderTimeoutSeconds))
		for k, v := range c.Upstream.ModelHeaderTimeoutSeconds {
			key := strings.ToLower(strings.TrimSpace(k))
			if key == "" || v <= 0 || v > 3600 {
				return fmt.Errorf("upstream.model_header_timeout_seconds[%q]: 须为 1..3600 秒", k)
			}
			clean[key] = v
		}
		c.Upstream.ModelHeaderTimeoutSeconds = clean
	}
	if c.Upstream.IdleTimeoutSeconds <= 0 {
		c.Upstream.IdleTimeoutSeconds = 300
	}
	if len(c.Upstream.ModelIdleTimeoutSeconds) > 0 {
		clean := make(map[string]int, len(c.Upstream.ModelIdleTimeoutSeconds))
		for k, v := range c.Upstream.ModelIdleTimeoutSeconds {
			key := strings.ToLower(strings.TrimSpace(k))
			if key == "" || v <= 0 || v > 3600 {
				return fmt.Errorf("upstream.model_idle_timeout_seconds[%q]: 须为 1..3600 秒", k)
			}
			clean[key] = v
		}
		c.Upstream.ModelIdleTimeoutSeconds = clean
	}
	// 只有端口（"7863"）→ 补成 ":7863"；只有主机名（"localhost"）→ 明确报错（bug #14）。
	// 原先一律补冒号会把 "localhost" 变成 ":localhost"，ListenAndServe 报 unknown port，
	// 错误文本指不到 listen 配置项。
	if !strings.HasPrefix(c.Listen, ":") && !strings.Contains(c.Listen, ":") {
		if _, perr := strconv.Atoi(c.Listen); perr == nil {
			c.Listen = ":" + c.Listen
		} else if c.Listen != "" {
			return fmt.Errorf("listen: %q 缺少端口（写成 127.0.0.1:7863 或 :7863）", c.Listen)
		}
	}
	// 监听面 × 密钥一致性守卫（review H7，位置在归一化之后）：默认 listen 是
	// 全网卡形态，配空密钥/占位密钥时同网段任何人都能白嫖账号积分、调面板接口
	// （含移除账号）、读日志里的昵称/UID/来源 IP。只允许回环监听裸奔。
	if err := c.checkListenKey(); err != nil {
		return err
	}
	// 空数组与 null 反序列化后覆盖掉 Default() 的排程值（键缺席才保留），在此补齐。
	// 空 = 未配置 → 回落默认；「禁用」一律走 *_enabled=false，两者互不混淆。
	if len(c.Schedule.CheckinHours) == 0 {
		c.Schedule.CheckinHours = []int{9, 21}
	}
	if len(c.Schedule.TravelHours) == 0 {
		c.Schedule.TravelHours = []int{9, 21}
	}
	if len(c.Schedule.ActivityHours) == 0 {
		c.Schedule.ActivityHours = []int{10}
	}
	if len(c.Schedule.KeepaliveHours) == 0 {
		c.Schedule.KeepaliveHours = []int{22}
	}
	// 周期保活临期窗口：空回落默认 720h（Default 已置，兜底显式 ""）；非法值
	// fail fast（拼写错误静默吞掉等于窗口变 0 → 全量刷新，违背本字段意图）；
	// <=0 无合理语义（0/负值想全量应直接删键），报错。
	if c.Schedule.KeepaliveRefreshWindow == "" {
		c.Schedule.KeepaliveRefreshWindow = "720h"
	}
	if c.KeepaliveRefreshWindowDur, err = time.ParseDuration(c.Schedule.KeepaliveRefreshWindow); err != nil {
		return fmt.Errorf("schedule.keepalive_refresh_window: %w", err)
	}
	if c.KeepaliveRefreshWindowDur <= 0 {
		return fmt.Errorf("schedule.keepalive_refresh_window: %q 必须为正时长（如 720h）", c.Schedule.KeepaliveRefreshWindow)
	}
	if len(c.Schedule.GrowthHours) == 0 {
		c.Schedule.GrowthHours = []int{1}
	}
	// 补领清扫：启用时 minutes<=0 回落默认 15；关闭时 interval 保持 0（不启动）。
	if c.Schedule.TaskSweepEnabled {
		if c.Schedule.TaskSweepMinutes <= 0 {
			c.Schedule.TaskSweepMinutes = 15
		}
		c.TaskSweepInterval = time.Duration(c.Schedule.TaskSweepMinutes) * time.Minute
	}
	// 余额后台刷新：启用时 minutes<=0 回落默认 5；关闭时 interval 保持 0（不启动）。
	if c.Schedule.BalanceRefreshEnabled {
		if c.Schedule.BalanceRefreshMinutes <= 0 {
			c.Schedule.BalanceRefreshMinutes = 5
		}
		c.BalanceRefreshInterval = time.Duration(c.Schedule.BalanceRefreshMinutes) * time.Minute
	}
	// 人味化参数：越界 fail-fast（与 validateScheduleHours 同口径 —— 静默夹紧会把
	// 一个配错的数字藏起来，用户以为开了抖动其实配的是 5000‰）。
	if err := c.normalizeBrandScope(); err != nil {
		return err
	}
	// 排程/面板旋钮的钳制：并发是上游风控暴露面（上限 4），刷新间隔填大值会把浏览器
	// 打爆（±3600s 封顶，负值语义是「关闭自动刷新」，方向要保留）。
	switch {
	case c.Schedule.GrowthConcurrency <= 0:
		c.Schedule.GrowthConcurrency = 1
	case c.Schedule.GrowthConcurrency > 4:
		c.Schedule.GrowthConcurrency = 4
	}
	if c.Panel.PollIntervalSec > 3600 {
		c.Panel.PollIntervalSec = 3600
	}
	if c.Panel.PollIntervalSec < -3600 {
		c.Panel.PollIntervalSec = -3600
	}
	if err := c.validateScheduleHumanize(); err != nil {
		return err
	}
	if err := c.validateScheduleHours(); err != nil {
		return err
	}
	return c.normalizePrompt()
}

// normalizePrompt 校验 prompt.mode 并按 file 加载提示词文本（custom/append 模式）。
//
// mode 非法（非 passthrough/custom/append）启动报错，避免静默回落到某一分支；
// custom/append 模式下 file 非空但不可读 → 报错（fail fast），file 空 → 用内置默认
// （两模式共用同一加载路径，PromptText 均非空）。
// passthrough 模式不加载文本（透传客户端原始 system，文本在降级时用 prompt.Degraded）。
// ModelHeaderTimeoutDurations 把按模型的首字节秒表转成 duration 表。
// 键在 normalize() 里已归一为小写裸名/带前缀形式，这里直接透传。
func (c *Config) ModelHeaderTimeoutDurations() map[string]time.Duration {
	if len(c.Upstream.ModelHeaderTimeoutSeconds) == 0 {
		return nil
	}
	out := make(map[string]time.Duration, len(c.Upstream.ModelHeaderTimeoutSeconds))
	for k, v := range c.Upstream.ModelHeaderTimeoutSeconds {
		if v > 0 {
			out[k] = time.Duration(v) * time.Second
		}
	}
	return out
}

// ModelIdleTimeoutDurations 把按模型/档位的空闲秒表转成 duration 表。
func (c *Config) ModelIdleTimeoutDurations() map[string]time.Duration {
	if len(c.Upstream.ModelIdleTimeoutSeconds) == 0 {
		return nil
	}
	out := make(map[string]time.Duration, len(c.Upstream.ModelIdleTimeoutSeconds))
	for k, v := range c.Upstream.ModelIdleTimeoutSeconds {
		if v > 0 {
			out[k] = time.Duration(v) * time.Second
		}
	}
	return out
}

func (c *Config) normalizePrompt() error {
	switch m := strings.ToLower(strings.TrimSpace(c.Prompt.Mode)); m {
	case "", "passthrough":
		c.Prompt.Mode = "passthrough"
	case "custom":
		c.Prompt.Mode = "custom"
	case "append":
		c.Prompt.Mode = "append"
	default:
		return fmt.Errorf("prompt.mode: %q 不是合法值（passthrough / custom / append）", c.Prompt.Mode)
	}
	if c.Prompt.Mode == "custom" || c.Prompt.Mode == "append" {
		text, err := prompt.Load(c.Prompt.Mode, c.Prompt.File)
		if err != nil {
			return err
		}
		c.PromptText = text
	}
	return nil
}

// validateScheduleHours 校验排程小时落在 0-23。
//
// 为什么不用 `[-1]` 之类的哨兵值表意"禁用"：非法小时被静默吞掉时，用户以为关掉了签到，
// 实际可能被当成另一个整点照常执行；这里直接快速失败，并在错误信息里指向正确的开关
// （checkin_enabled / keepalive_enabled），避免用户靠猜哨兵值来配。
// validateScheduleHumanize 校验人味化参数（抖动千分比 / 夜间参与上限）。
// 越界直接报错而不是夹紧：静默夹紧会把配错的数字藏起来（配 5000‰ 以为开了强抖动，
// 实际被夹到 500 也仍然是 50%，用户永远发现不了自己写错）。
// normalizeBrandScope 归一身份类规则作用域：空 → "all"（缺省，旧行为）；
// 大小写/空白归一；未知取值 fail-fast —— 静默回退会把用户明确写的 "identity"
// 悄悄变成 "all"（前者是为了不改用户数据，后者会改，语义相反）。
func trimRedactList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c *Config) normalizeBrandScope() error {
	switch v := strings.ToLower(strings.TrimSpace(c.Features.SanitizeBrandScope)); v {
	case "", "all":
		c.Features.SanitizeBrandScope = "identity"
	case "identity":
		c.Features.SanitizeBrandScope = "identity"
	default:
		return fmt.Errorf("features.sanitize_brand_scope: %q 非法（all = 所有消息角色；identity = 仅 system/developer）", c.Features.SanitizeBrandScope)
	}
	// 出站脱敏词表归一（issue #378）：去空白、丢空项。
	c.Features.RedactWords = trimRedactList(c.Features.RedactWords)
	c.Features.RedactAllow = trimRedactList(c.Features.RedactAllow)
	// 入站黑名单逐项校验（issue #244）：写错的条目静默跳过等于假安全——运维以为
	// 封了，实际一条没生效。宁可保存时就 400 点名第几项。
	for i, entry := range c.Security.IPBlacklist {
		s := strings.TrimSpace(entry)
		if s == "" {
			continue
		}
		if _, err := netip.ParsePrefix(s); err != nil {
			if _, aerr := netip.ParseAddr(s); aerr != nil {
				return fmt.Errorf("security.ip_blacklist 第 %d 项 %q 不是合法 IP 或 CIDR", i+1, s)
			}
		}
	}
	return nil
}

func (c *Config) validateScheduleHumanize() error {
	if v := c.Schedule.BalanceRefreshJitterPermill; v < 0 || v > 500 {
		return fmt.Errorf("schedule.balance_refresh_jitter_permill 必须在 0-500（千分比，500 = ±50%%），当前 %d", v)
	}
	if v := c.Schedule.TaskSweepJitterPermill; v < 0 || v > 500 {
		return fmt.Errorf("schedule.task_sweep_jitter_permill 必须在 0-500（千分比，500 = ±50%%），当前 %d", v)
	}
	return nil
}

func (c *Config) validateScheduleHours() error {
	// 任务已显式禁用时不再校验它的小时（BUG-7）：错误文案自己写着「如要关闭该任务
	// 请设 schedule.X_enabled=false」，用户照做之后如果 hours 里还留着哨兵值，
	// 启动会直接失败 —— 文案与行为自相矛盾。
	if c.Schedule.CheckinEnabled {
		if err := checkHourRange("schedule.checkin_hours", "checkin_enabled", c.Schedule.CheckinHours); err != nil {
			return err
		}
	}
	if c.Schedule.TravelEnabled {
		if err := checkHourRange("schedule.travel_hours", "travel_enabled", c.Schedule.TravelHours); err != nil {
			return err
		}
	}
	if c.Schedule.ActivityEnabled {
		if err := checkHourRange("schedule.activity_hours", "activity_enabled", c.Schedule.ActivityHours); err != nil {
			return err
		}
	}
	if c.Schedule.KeepaliveEnabled {
		if err := checkHourRange("schedule.keepalive_hours", "keepalive_enabled", c.Schedule.KeepaliveHours); err != nil {
			return err
		}
	}
	if c.Schedule.GrowthEnabled {
		return checkHourRange("schedule.growth_hours", "growth_enabled", c.Schedule.GrowthHours)
	}
	return nil
}

func checkHourRange(field, switchKey string, hours []int) error {
	for _, h := range hours {
		if h < 0 || h > 23 {
			return fmt.Errorf("%s: %d 不是合法小时（0-23）；如要关闭该任务请设 schedule.%s=false", field, h, switchKey)
		}
	}
	return nil
}
