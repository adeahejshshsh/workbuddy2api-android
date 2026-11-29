// Package auth 解析 WorkBuddy auth 文件（嵌套形/扁平形双形态），
// 提供 refresh 后的原子写回。
package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

// ErrStaleSnapshot 本次落盘被拒绝：磁盘上的凭证比手里的快照更新（审查 A4）。
//
// 为什么需要这个哨兵：双实例共享 ./auths 时（容器 + 本机同时跑、滚动发布的两副本），
// A 实例刚把 refresh token 轮换并落盘，B 实例手里还是轮换前的快照；B 一旦整份写回，
// A 的新 RT 就被覆盖成**已被上游消费**的旧 RT → 账号掉线，且面板上只显示「需要重新登录」，
// 没有任何线索指向并发写。这里宁可让调用方拿到一个可识别的错误（重读后再决定写什么），
// 也不允许静默覆盖：落盘失败是可重试的，令牌丢失是不可逆的。
var ErrStaleSnapshot = errors.New("auth: stale snapshot refused (磁盘上的凭证更新，放弃覆盖)")

// ErrEncryptedDowngrade 拒绝把明文快照写进 $wbEncrypted 加密文件（审查 W2-C2-17）。
//
// 为什么单独一个哨兵：加密文件被明文覆盖是**静默的安全属性降级**——功能上 token 还在、
// 面板一切正常，只有桌面端那条登录链被写坏、凭据从此躺在磁盘上明文可读。给它一个可
// 识别的错误，才能让上层（面板导入、热重载）说清「为什么这次没写进去」。
var ErrEncryptedDowngrade = errors.New("auth: refuse to overwrite $wbEncrypted file with plaintext")

// Auth 是归一化后的账号凭证（来源可以是插件 OAuth 嵌套形或手写扁平形）。
type Auth struct {
	// mu 串行化 RefreshToken 写与 SaveAtomic 读，防止并发写回半更新 token。
	mu sync.RWMutex // 读多写少：日志路径并发读 Nickname/凭证，写只在 refresh 与 SetNickname

	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // Unix 秒
	Domain       string
	// realm 账号域（"cn" / "global"），落盘于 auth.realm（嵌套形）或顶层 realm（扁平形）。
	// 空 = 缺省：Realm() 按 domain 后缀回落，最终恒非空。
	//
	// 命名注记：Go 不允许字段与方法同名，持久化字段用未导出 realm，计算访问器用
	// 导出的 Realm()（跨包调用全部走方法）。Parse/SaveAtomic/login 在包内读写字段。
	realm        string
	UID          string
	EnterpriseID string
	// EnterpriseOverride 人工覆盖「是否企业版」："" = 自动判定，否则 "enterprise" / "personal"。
	//
	// 为什么需要人工覆盖：自动判据依赖上游给的 type 与 enterpriseId，而国服个人号常带
	// 一个默认租户的 enterpriseId（曾把整批个人号判成企业版，签到/成长全被门控）。
	// 上游字段不可信时，只能由人来定性；覆盖值落盘（account.enterprise_override），
	// 重启与热重载都保持。
	EnterpriseOverride string

	// AccountType 上游 account.type（personal / ultimate / exclusive / …）。
	// 企业版判定的**权威判据**：官方 CLI 的 isPersonalAccount 只看这一项，
	// isEnterpriseEditionAccount 则是「type ∈ {ultimate, exclusive} **或** enterpriseId 非空」。
	// 本仓曾只看 enterpriseId，于是把「带 enterpriseId 但 type=personal」的国服个人号
	// 判成企业版（签到/成长任务被门控掉）。空 = 旧文件没有该字段，回落到 enterpriseId。
	AccountType string
	Nickname    string
	FilePath    string // 来源文件；refresh 后原子写回此处

	// DeviceToken 设备风控 Token（X-Device-Token 头），来源 auth 文件的 device_token 键。
	// 缺省为空 = 不注入该头（容器内无桌面端 Turing SDK 的常见部署）。
	// 手写扁平形 auth 文件可直接写 "device_token": "..."；插件 OAuth 嵌套形
	// 顶层 device_token 也会被解析（与桌面端共用状态文件的部署方式）。
	DeviceToken string

	// wbSealed 来源是 $wbEncrypted 加密文件时，原本被信封包住的字段路径 → 信封 suite
	// （形如 "auth.accessToken" → 1）；wbDoc 是解密后的整份文档（UseNumber 保留数字原文），
	// 回写以它为底——只覆盖本包管理的字段，桌面端自己的字段（phoneNumber、uin 等）原样保留。
	// expiresAtMillis 记录来源文件里 expiresAt 的单位（毫秒），回写按同一单位写回。
	// 三者都只在解析时设定一次，nil 表示明文来源（走既有回写路径）。
	//
	// 值从 bool 改成 uint32（审查 W2-C2-33）：解封时用的是信封自己的 suite，封装时却硬编码
	// suite=1；某个字段若原本是 suite=2，回写后桌面端按自己的 suite 算 AAD 就解不开了
	// （表现为「插件把桌面端的登录态写坏了」）。记下原 suite，封装按原值还原。
	wbSealed        map[string]uint32
	wbDoc           map[string]any
	expiresAtMillis bool

	// diskRT / diskRawSHA / diskRawOK 记录本对象**最后一次确认过的磁盘版本**（审查 A4）。
	//
	// 为什么需要：LoadDirReport 解析完文件后要写回 realm 标识，而「解析 → 写回」之间有
	// 整段窗口。容器与本机双实例共享 ./auths 时（滚动发布、panel+gateway 同时跑），
	// 另一实例可能正好在这段窗口里把 refresh token 轮换掉；拿解析时的快照整份
	// SaveAtomic 就把新 RT 覆盖回旧值 —— 旧 RT 已被上游消费，账号当场「需要重新登录」，
	// 日志里却没有任何痕迹。三个字段的作用：
	//   - diskRT：解析时文件里的 refresh token（写前重读用它判断「令牌版本被换过没」）；
	//   - diskRawSHA/diskRawOK：解析时原始字节的 sha256，realm 迁移用它做 CAS
	//     （磁盘内容逐字节一致才允许写），比令牌比较更严。
	// 每次成功落盘后由 SaveAtomic 更新为刚写入的 RT，避免把「自己刚写的版本」
	// 误判成别人的写入。
	diskRT     string
	diskRawSHA [32]byte
	diskRawOK  bool
}

// NicknameValue 加锁读取 Nickname。
//
// 为什么需要：SetNickname（面板同步昵称）在 a.mu 内改写该字段，而所有日志与状态
// 快照都在锁外直读 a.Nickname —— 这是真实数据竞争（review P1-9）。AccessToken /
// RefreshToken / Domain 早已提供加锁读取器，Nickname 当初漏了。
func (a *Auth) NicknameValue() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.Nickname
}

// EnterpriseOverrideValue 加锁读取人工覆盖值（"" = 自动判定）。
//
// 为什么需要（审查 W2-C2-20）：EnterpriseOverride 是导出字段，写侧 SetEnterpriseOverride
// 在 a.mu 内改写、读侧 IsEnterprise / IsEnterpriseSession 原来裸读，构成真实数据竞争
// （-race 可复现）。面板改定性瞬间，并发请求可能按旧值或撕裂值判定企业版，成长任务
// 门控随之抖动。读侧统一走这个访问器，写侧保持加锁。
func (a *Auth) EnterpriseOverrideValue() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.EnterpriseOverride
}

// Lock 供同进程内其他包（upstream.RefreshToken）在改写 Auth 字段期间加锁。
func (a *Auth) Lock() { a.mu.Lock() }

// Unlock 释放 a.Lock 获取的锁。
func (a *Auth) Unlock() { a.mu.Unlock() }

// 读访问器一律用 RLock（issue ISSUE-09）：这些方法在**每请求出站头构造**与
// **每次选号**（pool.mu 持锁下调 Realm()）里被调用，用写锁会让同账号并发请求
// 在写锁上排队。写方（RefreshToken / BackfillRealm）仍是 Lock，语义不变。
//
// AccessTokenValue 加锁读取 AccessToken（出站请求头一律经此取值，勿直读字段）。
//
// 为什么必须加锁：RefreshToken 在 a.mu 内改写 AccessToken/RefreshToken/Domain/ExpiresAt
// （client.go「第 2 段（锁内）：校验快照一致后写回」），而所有出站请求头构造
// （ChatHeaders / BillingHeaders / fetchEnterpriseModels / fetchV3Models /
// global_models）与调度器的 token 检查都在锁外直读这些字段。生产上两侧真会并发：
// Scheduler.RunKeepaliveNow 定时对**每个**非禁用账号刷新（与是否有在途请求无关），
// 而 handler 正基于**同一个** *auth.Auth 指针构造请求头（Pool.AuthByUID/List 返回的
// 就是池内同一个对象）。无同步直读构成数据竞争（go test -race 实证）。
func (a *Auth) AccessTokenValue() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.AccessToken
}

// ExpiresAtValue 加锁读取 ExpiresAt（RefreshToken 在锁内改写它）。
func (a *Auth) ExpiresAtValue() int64 {
	if a == nil {
		return 0
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.ExpiresAt
}

// DomainValue 加锁读取 Domain（同 AccessTokenValue：RefreshToken 在锁内改写它）。
func (a *Auth) DomainValue() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.Domain
}

// RefreshTokenValue 加锁读取 RefreshToken（同 AccessTokenValue：RefreshToken 在锁内
// 改写它）。调度器的「有无凭证」前置守卫（checkin/keepalive/travel 的
// `a.RefreshToken == ""`）必须经此取值，勿直读字段。
func (a *Auth) RefreshTokenValue() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.RefreshToken
}

// globalEnabled 全局开关：global realm 是否路由（D5 双保险）。
// 默认开启（与 config global.enabled 缺省 true 一致）：Realm() 正常按显式 realm/
// domain 判定 global/cn。显式 SetGlobalEnabled(false)（config "enabled": false）关闭
// → 逃生门：纯 CN 部署，即便 auth 文件写了 realm=global 或 domain 为 .workbuddy.ai
// 也恒判 cn——「关了才锁死」的单一闸口集中收敛在 Realm()/IsGlobal() 里。
var globalEnabled atomic.Bool

func init() { globalEnabled.Store(true) }

// SetGlobalEnabled 注入 global realm 路由开关（false = 锁死纯 CN，逃生门）。
func SetGlobalEnabled(enabled bool) { globalEnabled.Store(enabled) }

// GlobalEnabled 报告 global realm 路由开关当前状态（测试/运维观测）。
func GlobalEnabled() bool { return globalEnabled.Load() }

// Realm 返回账号的归一化域：显式 Realm=="global" 或 domain 后缀 .workbuddy.ai → "global"，
// 否则 "cn"。显式 global 优先于 domain 回落（D1）。
// 全局开关 SetGlobalEnabled(false) 时恒 "cn"（逃生门：纯 CN 锁定，不影响默认行为）。
// 空 realm + 空 domain → "cn"（老 CN 凭证零回归）。
func (a *Auth) Realm() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.realmLocked()
}

// realmLocked Realm 的无锁内部实现：仅限**已持 a.mu** 的调用方使用（sync.Mutex 不可重入，
// 锁内再调 Realm() 会自锁）。realm 由 BackfillRealm 改写、Domain 由 RefreshToken 在锁内
// 改写，故读取必须与写方同锁（理由见 AccessTokenValue 注释）。
func (a *Auth) realmLocked() string {
	if !globalEnabled.Load() {
		return "cn"
	}
	if strings.TrimSpace(a.realm) == "global" || isGlobalDomain(a.Domain) {
		return "global"
	}
	return "cn"
}

// ResolveRealm 归一化 realm（cn/global）：显式非空优先，否则按原始 domain 推断
// （isGlobalDomain）。不受逃生门影响（逃生门是路由锁，不应影响标识判定）；
// domain 也为空 → "cn"（老 CN 凭证零回归）。
func ResolveRealm(explicit, domain string) string {
	if r := strings.TrimSpace(explicit); r != "" {
		return r
	}
	if isGlobalDomain(domain) {
		return "global"
	}
	return "cn"
}

// BackfillRealm 为缺省 realm 标识的账号持久化补标识：a.realm 为空时按「原始 domain 推断」
// 写回（cn/global），返回 (是否有变更, 归一化后的 realm)。已有标识不动（幂等）。
//
// 注意用 isGlobalDomain(a.Domain) 直接推断，而非 Realm()——Realm() 在逃生门
// （SetGlobalEnabled(false)）下恒降级 cn，把 global 账号写死成 cn 会永久污染凭证
// （逃生门是纯 CN 部署的临时锁，不应改写落盘数据）。domain 也为空时写 "cn"（老 CN 凭证）。
func (a *Auth) BackfillRealm() (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if strings.TrimSpace(a.realm) != "" {
		return false, a.realm
	}
	r := ResolveRealm("", a.Domain)
	a.realm = r
	return true, r
}

// RealmStored 直读持久化的 realm 标识（可能为空 = 未 backfill 的旧文件，Realm() 会 fallback）。
func (a *Auth) RealmStored() string {
	a.mu.RLock() // 只读（bug B4）
	defer a.mu.RUnlock()
	return a.realm
}

// BackfillRealmFor 显式写入 realm 标识（包外登录路径使用：panel login 已知用户选了
// global，直接落盘 realm=global，不依赖 domain 后缀推断）。realm 需为 cn/global，
// 非法值报错（防写脏）。返回是否发生变更。
func BackfillRealmFor(a *Auth, realm string) (bool, error) {
	if a == nil {
		return false, fmt.Errorf("nil auth")
	}
	switch strings.TrimSpace(realm) {
	case "cn", "global":
	default:
		return false, fmt.Errorf("realm must be cn/global, got %q", realm)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.realm == realm {
		return false, nil
	}
	a.realm = realm
	return true, nil
}

// IsGlobal 报告账号是否属于 global realm（= Realm() == "global"）。
func (a *Auth) IsGlobal() bool { return a.Realm() == "global" }

// IsEnterprise 报告账号是否为企业版（auth 文件带非空 enterpriseId）。
//
// 企业版**没有个人成长体系**：签到 / 成长任务 / 连登管家 / 猫猫旅行 / 夜猫子
// 在上游一律被拒——实测（2026-10-07，同一时刻 A/B 对照）：
//   - POST /v2/billing/meter/daily-checkin                → 400 code 10001「企业账号不支持该操作」
//   - POST /billing/meter/claim-gift / claim-compensation → 400 code 10001 同上
//   - GET  /activity/growth/{streak,buddy/info,heatmap,lottery/summary}
//     与 GET /v2/activity/growth/tasks                    → 403「growth system is only available for personal users」
//
// 因此引用处（scheduler 五类任务 + panel 成长任务/签到入口）必须与 IsGlobal 门控
// 并列跳过，避免每日对注定失败的端点空发请求、面板按钮必然报错。
//
// 不受影响的能力：选号派发、保活（token 刷新）、额度查询（企业额度改走
// /v2/billing/meter/get-enterprise-user-usage，见 upstream.enterpriseResource）。
//
// 判据顺序（与官方 CLI 对齐）：
//  1. type = personal → **个人号**，即使带了 enterpriseId 也不算企业版。
//     国服个人号常带一个 enterpriseId（个人空间/默认租户），只认它会把任意账号判成企业版；
//  2. type = ultimate / exclusive → 企业版（官方 isEnterpriseEditionAccount 的同款白名单）；
//  3. type 缺失（旧 auth 文件）→ 回落到 enterpriseId 非空（且不是占位值）。
//
// 直读字段（EnterpriseID/AccountType 自 Parse 后不再改写，与 upstream 读取方式一致），
// 无需加锁——Realm() 加锁是因为 realm/Domain 会被 RefreshToken 在锁内改写。
func (a *Auth) IsEnterprise() bool {
	if a == nil {
		return false
	}
	// 人工覆盖优先：上游字段不可信时（个人号带默认租户 enterpriseId），只能由人定性。
	// 经访问器加锁读（审查 W2-C2-20）：SetEnterpriseOverride 在 a.mu 内改写该字段，
	// 这里原来裸读 —— 面板改定性的一瞬间，并发请求可能按旧值/撕裂值判定企业版。
	switch NormalizeEnterpriseOverride(a.EnterpriseOverrideValue()) {
	case "enterprise":
		return true
	case "personal":
		return false
	}
	switch strings.ToLower(strings.TrimSpace(a.AccountType)) {
	case "personal":
		return false
	case "ultimate", "exclusive":
		return true
	}
	return NormalizeEnterpriseID(a.EnterpriseID) != ""
}

// NormalizeEnterpriseOverride 归一人工覆盖值：只接受 enterprise / personal，
// 其余（含空、拼错）一律 "" = 自动判定。写错一个词不该把账号判成企业版。
func NormalizeEnterpriseOverride(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "enterprise", "ent", "biz", "企业", "企业版":
		return "enterprise"
	case "personal", "person", "individual", "个人", "个人版":
		return "personal"
	default:
		return ""
	}
}

// firstNonEmptyStr 取第一个 trim 后非空的字符串（兼容同义键并存）。
func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// enterpriseIDPlaceholders 上游/插件把「没有企业」写成过这些值，一律按空处理。
var enterpriseIDPlaceholders = map[string]bool{
	"0": true, "-": true, "null": true, "nil": true, "none": true, "undefined": true,
	"false": true, "personal": true, "个人": true, "无": true,
}

// NormalizeEnterpriseID 归一企业 ID：去空白；占位值（"0"/"null"/"personal"…）视为没有。
//
// 为什么要归一：这些值非空，直接判 `!= ""` 会把个人号算成企业版 —— 面板显示「企业版」
// 且签到/成长任务被门控，用户看到的就是「所有号都成了企业版」。
func NormalizeEnterpriseID(raw string) string {
	v := strings.TrimSpace(raw)
	if enterpriseIDPlaceholders[strings.ToLower(v)] {
		return ""
	}
	return v
}

// isGlobalDomain 判定 domain 是否指向 www.workbuddy.ai 家族。
// 同时接受裸域 workbuddy.ai 与任意子域（HasSuffix("www.workbuddy.ai") 或裸域本身）。
func isGlobalDomain(d string) bool {
	d = strings.ToLower(strings.TrimSpace(d))
	if d == "workbuddy.ai" || strings.HasSuffix(d, ".workbuddy.ai") {
		return true
	}
	// 官方 CLI 国际站域（product.json externalDomain: www.codebuddy.ai）。与
	// workbuddy.ai 同后端不同主机名，但 domain 落盘值不同——不认它会把国际站账号
	// 误判成 cn（显式 realm 键可兜住面板登录的账号，手写 auth 文件则直接错域路由，
	// 而 token 只在签发域可用）。
	return d == "codebuddy.ai" || strings.HasSuffix(d, ".codebuddy.ai")
}

// NeedsRefresh 报告 token 是否将在 within 内过期（或已过期/无 expiry）。
func (a *Auth) NeedsRefresh(within time.Duration) bool {
	// 只读判定用 RLock（bug B4）：这是 chat 热路径每请求都要调的（handler 里
	// acct.NeedsRefresh(...)），用写锁会让同账号并发请求在这里串行化。
	a.mu.RLock()
	defer a.mu.RUnlock()
	// 静态 API Key 永不刷新（refresh 端点只认 OAuth 设备流）：恒 false，否则请求
	// 路径会先 refresh、失败后把该号当坏号冷却换号 —— Key 本身是好的。
	// 判定只读 AccessToken，RLock 足够。
	if a.isAPIKeyLocked() {
		return false
	}
	if a.ExpiresAt <= 0 {
		return true
	}
	return time.Now().Add(within).Unix() >= a.ExpiresAt
}

// Parse 兼容两种磁盘形态：
//
//	嵌套形 {"auth":{...},"account":{...}}  （插件 OAuth 输出）
//	扁平形 {"accessToken":...,"uid":...}   （手写/旧版）
func Parse(raw []byte) (*Auth, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty auth storage")
	}
	// 新版桌面端把 auth 字段换成 $wbEncrypted 信封（见 wbencrypted.go）。
	// 解密后再按原两形态解析；未加密文件原样返回，不吃这条路径。
	dec, wbSealed, wbDoc, derr := decryptWBEncrypted(raw)
	if derr != nil {
		return nil, derr
	}
	raw = dec
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("storage_parse_error: %w", err)
	}
	// 来源文件的 expiresAt 是毫秒还是秒：按解密后（或原始）文档里的量级判断。
	expiresMillis := false
	if wbDoc != nil {
		if millis, ok := wbExpiresAtMillis(wbDoc); ok {
			expiresMillis = millis
		}
	}
	var a Auth
	if _, nested := probe["auth"]; nested {
		var n struct {
			Auth struct {
				AccessToken  string `json:"accessToken"`
				RefreshToken string `json:"refreshToken"`
				ExpiresAt    int64  `json:"expiresAt"`
				Domain       string `json:"domain"`
				Realm        string `json:"realm"`
			} `json:"auth"`
			Account struct {
				UID          string `json:"uid"`
				EnterpriseID string `json:"enterpriseId"`
				Type         string `json:"type"`
				Nickname     string `json:"nickname"`
				// 人工覆盖（本仓扩展键）：旧版本文件没有它 → 空 = 自动判定。
				EnterpriseOverride  string `json:"enterprise_override"`
				EnterpriseOverride2 string `json:"enterpriseOverride"`
			} `json:"account"`
			// DeviceToken 顶层 device_token（嵌套形与扁平形共用；手写时无需嵌进 auth 对象）。
			DeviceToken string `json:"device_token"`
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a = Auth{
			AccessToken:        n.Auth.AccessToken,
			RefreshToken:       n.Auth.RefreshToken,
			ExpiresAt:          n.Auth.ExpiresAt,
			Domain:             n.Auth.Domain,
			realm:              n.Auth.Realm,
			UID:                n.Account.UID,
			EnterpriseID:       NormalizeEnterpriseID(n.Account.EnterpriseID),
			AccountType:        strings.TrimSpace(n.Account.Type),
			Nickname:           n.Account.Nickname,
			EnterpriseOverride: NormalizeEnterpriseOverride(firstNonEmptyStr(n.Account.EnterpriseOverride, n.Account.EnterpriseOverride2)),
			DeviceToken:        n.DeviceToken,
		}
	} else {
		var f struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			Domain       string `json:"domain"`
			Realm        string `json:"realm"`
			UID          string `json:"uid"`
			EnterpriseID string `json:"enterpriseId"`
			Type         string `json:"type"`
			Nickname     string `json:"nickname"`
			DeviceToken  string `json:"device_token"`
			// 人工覆盖（本仓扩展键）。扁平形是旧版本/手写文件的形态，必须同口径读。
			EnterpriseOverride  string `json:"enterprise_override"`
			EnterpriseOverride2 string `json:"enterpriseOverride"`
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("storage_parse_error: %w", err)
		}
		a = Auth{
			AccessToken:        f.AccessToken,
			RefreshToken:       f.RefreshToken,
			ExpiresAt:          f.ExpiresAt,
			Domain:             f.Domain,
			realm:              f.Realm,
			UID:                f.UID,
			EnterpriseID:       NormalizeEnterpriseID(f.EnterpriseID),
			AccountType:        strings.TrimSpace(f.Type),
			Nickname:           f.Nickname,
			DeviceToken:        f.DeviceToken,
			EnterpriseOverride: NormalizeEnterpriseOverride(firstNonEmptyStr(f.EnterpriseOverride, f.EnterpriseOverride2)),
		}
	}
	if strings.TrimSpace(a.AccessToken) == "" {
		return nil, fmt.Errorf("parse_error: missing accessToken")
	}
	// 凭据形态校验（审查 W2-C2-29）：只拦**控制字符**与超长值，不做白名单正则 ——
	// 上游既有 JWT（含 . - _），也有 ck_/pt_ 前缀的静态 Key，收紧字符集只会误杀。
	// 必须拦的理由：值会被下游拼进 HTTP 头，含 \r\n 即构成头注入原语（Go 的
	// Header.Set 会拒绝非法值，但手写报文/代理层转发不一定）。
	if err := validateCredentialString("accessToken", a.AccessToken); err != nil {
		return nil, err
	}
	if err := validateCredentialString("refreshToken", a.RefreshToken); err != nil {
		return nil, err
	}
	// 归一在两条解析分支**汇合之后**（嵌套形/扁平形都要覆盖）：只归一其中一条，
	// 另一种形态的凭据照样会把到期时间推到公元 58800 年。
	a.ExpiresAt = normalizeExpiresAt(a.ExpiresAt)
	if len(wbSealed) > 0 {
		a.wbSealed, a.wbDoc, a.expiresAtMillis = wbSealed, wbDoc, expiresMillis
	}
	return &a, nil
}

// maxCredentialLen 凭据字符串长度上限（审查 W2-C2-29）。
// 真实 JWT 在 1-2KB 量级，8KB 留足余量；超长值几乎必然是脏数据/注入尝试，
// 让它进内存只会被原样拼进请求头。
const maxCredentialLen = 8192

// validateCredentialString 校验凭据字段不含控制字符且长度合理（审查 W2-C2-29）。
//
// 只做这两件事：控制字符（\r \n \t \x00 等）会被下游拼进 HTTP 头形成头注入，
// 长度上限挡住把整份文件塞进 token 的脏数据。字符集保持开放（JWT 的 .-_、
// 静态 Key 的 ck_/pt_ 前缀都能过）。
func validateCredentialString(field, v string) error {
	if v == "" {
		return nil
	}
	if len(v) > maxCredentialLen {
		return fmt.Errorf("parse_error: %s too long (%d bytes)", field, len(v))
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 || c == 0x7f {
			return fmt.Errorf("parse_error: %s contains control character 0x%02x at %d", field, c, i)
		}
	}
	return nil
}

// expiresAtMillisThreshold 区分「秒」与「毫秒」时间戳的分界（1e11）。
//
// 单位到 1e11 秒已是公元 5138 年，真实凭证不可能；而 1e11 毫秒 = 1973 年，
// 毫秒制当前值（~1.8e12）远在其上。阈值取在两者之间，不会误判任一侧。
const expiresAtMillisThreshold = 100_000_000_000

// normalizeExpiresAt 把上游凭据的 expiresAt 归一到 Unix 秒。
//
// 为什么需要：官方 CodeBuddy CLI 的凭据文件写的是**毫秒**（实测 1795254516410），
// 而本仓与旧插件 OAuth 落盘的是**秒**。直接按秒解释毫秒会把到期时间推到公元
// 58800 年 → NeedsRefresh 恒 false → token 永不刷新 → 到期后账号静默失效
// （表现为「用了一个月突然全部 401」，极难排查）。导入官方凭据是本仓支持的用法，
// 所以解析入口必须归一，而不是靠使用者手改文件。
func normalizeExpiresAt(v int64) int64 {
	if v > expiresAtMillisThreshold {
		return v / 1000
	}
	return v
}

// SaveAtomic 以嵌套形原子写回 FilePath（tmp + rename），保持嵌套形（插件可读）格式。
// SaveAtomic 把当前凭证原子写回磁盘。
//
// 锁内**只做快照**，磁盘 I/O 全在锁外（bug #13）：原先全程持 a.mu 做
// ReadFile + MarshalIndent + 写文件 + rename，而 pool.pick 持有池写锁并调用
// e.a.Realm()（需要 a.mu.RLock）—— 一次 token 落盘就会把全池选号堵住；
// 22:00 全量保活 46 个号依次落盘时，chat 请求会出现周期性卡顿。
//
// 并发写同一文件由调用方串行化（RefreshToken 与 SetNickname 各自有写前校验），
// 且每次写的都是完整快照 + 原子替换，最坏结果是后写者覆盖先写者，不会写坏文件。
// 防御：accessToken 为空时拒绝写回，避免误用空凭证覆盖有效文件。
func (a *Auth) SaveAtomic() error {
	a.mu.Lock()
	if strings.TrimSpace(a.AccessToken) == "" {
		uid := a.UID
		a.mu.Unlock()
		return fmt.Errorf("save refused: empty accessToken (uid=%s)", uid)
	}
	if a.FilePath == "" {
		a.mu.Unlock()
		return fmt.Errorf("no FilePath set")
	}
	snap := authFileSnapshot{
		path:            a.FilePath,
		uid:             a.UID,
		accessToken:     a.AccessToken,
		refreshToken:    a.RefreshToken,
		expiresAt:       a.ExpiresAt,
		domain:          a.Domain,
		realm:           a.realm,
		enterpriseID:    NormalizeEnterpriseID(a.EnterpriseID),
		accountType:     strings.TrimSpace(a.AccountType),
		entOverride:     NormalizeEnterpriseOverride(a.EnterpriseOverride),
		nickname:        a.Nickname,
		deviceToken:     a.DeviceToken,
		wbSealed:        a.wbSealed,
		wbDoc:           a.wbDoc,
		expiresAtMillis: a.expiresAtMillis,
		baselineRT:      a.diskRT,
	}
	a.mu.Unlock()
	if err := writeAuthSnapshot(snap); err != nil {
		return err
	}
	// 落盘成功 → 磁盘上「我们确认过的版本」就是本次快照（审查 A4）。不更新的话，
	// 下一次写盘会把「自己刚写的新 RT」当成别人的写入，误报 ErrStaleSnapshot。
	a.mu.Lock()
	a.diskRT = snap.refreshToken
	a.diskRawSHA = [32]byte{}
	a.diskRawOK = false // 内容已变（至少 realm 可能被改写），旧的字节摘要作废
	a.mu.Unlock()
	return nil
}

// noteDiskState 记录「这份快照来自磁盘上的这些字节」（审查 A4）。
// LoadDirReport 解析完一个文件后立刻调用：之后的 realm 迁移与 SaveAtomic 都以它为
// 「我读到的版本」，写前重读磁盘一比对就知道中间有没有别的实例插进来写。
func (a *Auth) noteDiskState(raw []byte) {
	if a == nil {
		return
	}
	sum := sha256.Sum256(raw)
	a.mu.Lock()
	a.diskRT = a.RefreshToken
	a.diskRawSHA = sum
	a.diskRawOK = true
	a.mu.Unlock()
}

// authFileSnapshot SaveAtomic 锁内取出的落盘快照（锁外 I/O 只读它）。
type authFileSnapshot struct {
	path                                          string
	uid, accessToken, refreshToken, domain, realm string
	enterpriseID, accountType, nickname           string
	entOverride                                   string
	deviceToken                                   string
	expiresAt                                     int64
	// wbSealed/wbDoc/expiresAtMillis 加密来源文件的回写底稿（见 wbOverlay）：
	// wbSealed 非 nil 表示本来要封回信封；值是该字段原信封的 suite（审查 W2-C2-33）。
	wbSealed        map[string]uint32
	wbDoc           map[string]any
	expiresAtMillis bool
	// baselineRT 本对象上一次确认过的磁盘 refresh token（审查 A4）。空 = 没读过磁盘
	// （手工构造的 Auth、面板新建的号），此时只按「磁盘过期时刻是否更晚」判断陈旧。
	baselineRT string
}

// writeAuthSnapshot 把快照写成 auth 文件（全部 I/O 在此，不持 a.mu）。
func writeAuthSnapshot(s authFileSnapshot) error {
	// 写前重读磁盘，判快照是否已过期（审查 A4 / W2-C2-18）。这一步必须在**两条分支
	// 之前**：加密分支同样会整份改写文件，一样能把别人刚轮换的 RT 盖回去。
	if err := refuseStaleSnapshot(s); err != nil {
		return err
	}
	// 加密来源（$wbEncrypted）：以解密后的原文档为底，只覆盖本包管理的字段，再按解密时
	// 同样的规则整树封回信封。这条路径**不能**走下面的明文合并——那会把凭据以明文落盘，
	// 也会丢掉桌面端自己的字段（phoneNumber、uin 等）。
	if s.wbSealed != nil {
		doc := wbOverlay(s)
		if err := sealForSave(doc, s.wbSealed); err != nil {
			return fmt.Errorf("密封 %s 失败: %w", s.path, err)
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		if err := ReplaceAtomic(s.path, raw, 0o600); err != nil {
			return fmt.Errorf("写入 %s 失败: %w", s.path, err)
		}
		return nil
	}
	// 先读回原文件，保留用户/插件手写的未知键（review P2-14）：此前只重写已知
	// 字段，第一次 token 刷新后用户在文件里加的键就静默消失了。读取失败（文件
	// 不存在/损坏）时从空 map 起，行为与旧版一致。
	doc := map[string]any{}
	if prevRaw, rerr := os.ReadFile(s.path); rerr == nil {
		_ = json.Unmarshal(prevRaw, &doc)
		// 文件内容是 JSON `null` 时 Unmarshal 会把 doc 置成 nil map（不是留空 map），
		// 后面 doc[key] = dst 直接 panic（报告 #1）。这里补回空 map。
		if doc == nil {
			doc = map[string]any{}
		}
	}
	// 已知键覆盖、子对象里的**未知键保留**（bug #11）：此前 `doc["auth"] = map{...}`
	// 是整组替换，用户在 auth/account 里手写的扩展键（自定义域字段、附加 token）
	// 一次 refresh 后就消失 —— 而上面的注释承诺的是"保留手写的未知键"。
	putMerged := func(key string, known map[string]any) {
		dst := map[string]any{}
		if old, ok := doc[key].(map[string]any); ok {
			for k, v := range old {
				dst[k] = v
			}
		}
		for k, v := range known {
			dst[k] = v
		}
		doc[key] = dst
	}
	putMerged("auth", map[string]any{
		"accessToken":  s.accessToken,
		"refreshToken": s.refreshToken,
		"expiresAt":    s.expiresAt,
		"domain":       s.domain,
		"realm":        s.realm,
	})
	account := map[string]any{
		"uid":          s.uid,
		"enterpriseId": s.enterpriseID,
		"nickname":     s.nickname,
	}
	// type 只在已知时写回（旧文件/上游没给就别塞空串，避免与插件读写口径漂移）。
	if s.accountType != "" {
		account["type"] = s.accountType
	}
	// 人工覆盖同理：只在设了值时写回；清空时把新旧两种写法都从 account 里删掉，
	// 否则文件里留着 "enterprise_override": "" 会被外部工具读成「显式设了空」。
	if s.entOverride != "" {
		account["enterprise_override"] = s.entOverride
	}
	putMerged("account", account)
	if s.entOverride == "" {
		if m, ok := doc["account"].(map[string]any); ok {
			delete(m, "enterprise_override")
			delete(m, "enterpriseOverride")
		}
		delete(doc, "enterprise_override")
		delete(doc, "enterpriseOverride")
	}
	// 扁平形遗留键必须清掉（bug 16）：把扁平文件升级成嵌套形时只 putMerged 了
	// auth/account，顶层的 accessToken/refreshToken/... 原样留着 —— 功能上暂时正确
	// （Parse 优先读嵌套形），但文件里永久多一份旧 token，任何按扁平键读的外部
	// 工具/插件都会拿到过期凭证。只删已知键，用户手写的未知键继续保留。
	for _, k := range []string{
		"accessToken", "refreshToken", "expiresAt", "domain", "realm",
		"uid", "enterpriseId", "nickname",
	} {
		delete(doc, k)
	}
	// DeviceToken 非空才写回顶层 device_token：避免在无该字段的旧文件里引入空键
	// （保持与插件 OAuth 输出形状一致，插件读取忽略未知键）。
	if s.deviceToken != "" {
		doc["device_token"] = s.deviceToken
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	// 用公共的原子替换（含单文件 bind mount 的 EBUSY 兜底，bug #4）。
	if err := ReplaceAtomic(s.path, raw, 0o600); err != nil {
		// Docker bind-mount 权限问题的典型现场：容器内 app 用户（uid 10001）
		// 对宿主机挂载目录无写权限。给出可操作指引而不是裸 syscall 错误。
		msg := fmt.Sprintf("写入 %s 失败: %v", s.path, err)
		if errors.Is(err, fs.ErrPermission) {
			msg += "\n（Docker 部署：容器内用户对宿主机挂载目录无写权限。解法任选：" +
				"1) 以本机 uid 运行容器：PUID=$(id -u) PGID=$(id -g) docker compose up -d；" +
				"2) sudo chown -R 10001:10001 ./auths ./data ./config.json；" +
				"3) compose 设 user: \"0:0\" 以 root 运行）"
		}
		return errors.New(msg)
	}
	return nil
}

// refuseStaleSnapshot 写前重读磁盘，判断手里的快照是不是已经被别人甩在后面（审查 A4）。
//
// 判据（保守，只拦「确定是别人更新」的情形，避免误伤正常刷新）：
//  1. 磁盘上根本没有 refresh token，或令牌与快照/上次确认的版本一致 → 放行；
//  2. 令牌不同且磁盘的 expiresAt **更晚** → 另一个实例刚轮换过（轮换必然带来更晚的
//     到期时刻）→ 拒绝，返回 ErrStaleSnapshot。
//
// 刻意**不**把「令牌不同且到期时刻相同」当陈旧：正常刷新链里快照的 RT 一定比磁盘新，
// 而到期时刻相同只可能是同一秒内的两次刷新，无法区分谁更新；误判会打断刷新落盘。
//
// 也刻意**不**拦「快照没有 RT 而磁盘有」：那是「整体替换」的语义（面板用静态 API Key
// 覆盖同 uid 的 OAuth 号、重新导入一份导出），是用户的显式动作，不是陈旧快照；
// 拦住它只会让面板报一个看不懂的错。
func refuseStaleSnapshot(s authFileSnapshot) error {
	if s.path == "" {
		return nil
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		// 文件不存在（首次落盘）或读不动（权限问题留给 ReplaceAtomic 报）：没有可覆盖的内容。
		return nil
	}
	if s.wbSealed == nil && bytes.Contains(raw, []byte(`"$wbEncrypted"`)) {
		// 磁盘是加密文件、手里却是明文快照：写下去就把桌面端的信封抹成明文
		// （审查 W2-C2-17 的最终后果）。宁可报错，也不做静默降级。
		return fmt.Errorf("%w: %s", ErrEncryptedDowngrade, s.path)
	}
	disk, derr := Parse(raw)
	if derr != nil || disk == nil {
		// 磁盘此刻解析不了（另一实例写到一半 / 用户手改坏了）：我们的完整快照反而是修复。
		return nil
	}
	diskRT, diskExp := disk.RefreshTokenValue(), disk.ExpiresAtValue()
	if diskRT == "" || diskRT == s.refreshToken || diskRT == s.baselineRT {
		return nil
	}
	if diskExp > s.expiresAt {
		return fmt.Errorf("%w: %s 磁盘上的 refresh token 更新（disk.expiresAt=%d > snap.expiresAt=%d）",
			ErrStaleSnapshot, s.path, diskExp, s.expiresAt)
	}
	return nil
}

// atomicSeq 原子替换的临时文件名序号（bug-01：唯一临时名，避免并发写交错）。
var atomicSeq atomic.Uint64

// ReplaceAtomic 用 tmp 原子替换 path，并对「单文件 bind mount」做 EBUSY 兜底。
//
// 为什么需要（bug #4）：Docker 用 `-v ./data/state.json:/app/data/state.json` 这种
// 单文件挂载时，rename 到挂载点恒返回 EBUSY，state.json / auths 的落盘会静默失败
// （冷却截止、熔断计数、成本账本只留内存，重启全丢）。config.json 早已单独处理了
// 这种情况，state/auth 一直没同步 —— 抽成公共函数三处共用。
//
// 返回 nil 表示内容已落盘（原子替换成功，或 bind mount 原地覆写成功）。
func ReplaceAtomic(path string, raw []byte, mode os.FileMode) error {
	// 临时名必须唯一（bug-01）：固定 `path+".tmp"` 时，同一账号的两个并发 SaveAtomic
	// 会共用同一个临时文件 —— A 截断并写完后，B 截断、只写了一半，此时 A 的 rename
	// 把**半截内容**换成正式文件（文件长度正常，JSON 已损坏），下次启动 LoadDir
	// Parse 失败后静默跳过 → 面板上少一个号，日志里没有任何提示。
	// v1.27.6 把 SaveAtomic 的磁盘 I/O 挪出 a.mu（性能修复）后，这条竞争才真正可达。
	tmp := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), atomicSeq.Add(1))
	// 写临时文件后**先 fsync 再 rename**（misakano7545 `4356a346`）：只 rename 不 fsync
	// 时，掉电可能留下「文件名已换、内容还在页缓存」的半截文件 —— 表现为下次启动
	// 解析失败、账号/冷却状态整段丢失。这一处修好，auth 与 pool 两条落盘路径同时受益。
	if err := writeFileSync(tmp, raw, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err == nil {
		// rename 之后补一次父目录 fsync（审查 W2-C2-24）：文件内容已 fsync，但目录项
		// 可能还在页缓存里，掉电后 rename 会丢失、回退到旧文件（旧 token）。注释里
		// 「已落盘」的承诺要靠这一步才成立。目录 fsync 失败不影响返回值（有些文件系统
		// 不支持，属于尽力而为）。
		syncDir(filepath.Dir(path))
		return nil
	} else if !errors.Is(err, syscall.EBUSY) {
		_ = os.Remove(tmp)
		return err
	}
	// bind mount：原地覆写（tmp 里是完整新内容）
	if err := overwriteInPlace(path, raw, mode); err != nil {
		// 失败也要删 tmp（审查 W2-C2-23）：tmp 里是**完整明文凭据**，而它不匹配
		// workbuddy*.json，没有任何扫描口径会碰到它 —— 留在磁盘上就是一份永不清理的
		// 凭据副本，随备份/镜像扩散。
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Remove(tmp)
	return nil
}

// overwriteInPlace 对已存在的文件原地覆写（单文件 bind mount 的 EBUSY 兜底路径）。
//
// 单独抽出来是为了让「权限位修正」这条逻辑可测（审查 W2-C2-22）：EBUSY 现场无法在
// 测试里构造，但这段代码本身可以直调。
func overwriteInPlace(path string, raw []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	// 已存在的文件 mode 参数无效（审查 W2-C2-22）：O_TRUNC 原地覆写不改权限位。
	// 旧版本/外部工具建的 0644 auth 文件会因此长期全局可读，而正常 rename 路径是
	// 0600 —— 两条路径权限不一致。显式 chmod 收敛到同一口径。
	if cerr := f.Chmod(mode); cerr != nil {
		_ = f.Close()
		return cerr
	}
	if _, werr := f.Write(raw); werr != nil {
		_ = f.Close()
		return werr
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		return serr
	}
	return f.Close()
}

// syncDir 尽力 fsync 目录（rename 的目录项落盘，审查 W2-C2-24）。
// 失败不报错：部分文件系统/Android 分区对目录 fsync 返回 EINVAL，此时退回
// 「内容已 fsync」的既有保证，不影响主流程。
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// SaveAtomicRetry 在 SaveAtomic 基础上做有界重试（0/100ms/300ms）。
//
// 为什么需要：refresh 成功后上游已经轮换了 RT，新 token 只在内存里；如果这一次
// 落盘失败（磁盘瞬时满、bind-mount 抖动），进程重启会拿旧 RT 去刷新——旧 RT 可能
// 已被消费，账号直接进入「需要重新登录」。重试把瞬时失败挡掉；仍失败由调用方
// 打 ERR（错误汇总可见），至少不让问题静默。
func (a *Auth) SaveAtomicRetry() error {
	var err error
	for i, delay := range []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond} {
		if i > 0 {
			time.Sleep(delay)
		}
		if err = a.SaveAtomic(); err == nil {
			return nil
		}
	}
	return err
}

// LoadDir 扫描并解析 dir 下 workbuddy*.json；解析失败的文件静默跳过（启动日志由调用方统计）。
// 顺带做 realm 标识存量迁移：对空 realm 的 auth 自动 backfill（原始 domain 推断）并 SaveAtomic
// 落盘，一次性把旧文件补上 realm 键。单个文件写失败不阻断启动（log WARN 继续），
// 避免历史 auth 目录个别文件不可写时整个服务起不来。
func LoadDir(dir string) ([]*Auth, error) {
	r, err := LoadDirReport(dir)
	if err != nil {
		return nil, err
	}
	return r.Auths, nil
}

// AdoptNewer 用 src（同一账号从磁盘新读出的凭证）原地更新 a，仅当 src 的令牌更新时才动。
// 返回是否更新。
//
// 为什么原地改而不是换指针：池里的 *Auth 被在途请求与令牌刷新共享，刷新在 a.mu 内原地
// 写新令牌。换成一个从文件读出的新对象有两种坏结果：扫描早于刷新写回时，新对象带的是
// 已被轮换作废的 refresh token；刷新还在旧对象上进行时，结果写进了没人用的对象。
// 所以只在锁内、只在磁盘上的令牌更新（过期时刻更晚，典型为外部重新登录）时拷字段。
// 过期时刻都为 0 的静态 API Key 以令牌不同为准。
func (a *Auth) AdoptNewer(src *Auth) bool {
	if a == src {
		return false
	}
	src.mu.Lock()
	in := Auth{
		AccessToken: src.AccessToken, RefreshToken: src.RefreshToken, ExpiresAt: src.ExpiresAt,
		Domain: src.Domain, realm: src.realm, EnterpriseID: src.EnterpriseID,
		Nickname: src.Nickname, DeviceToken: src.DeviceToken,
		// wbSealed/wbDoc/expiresAtMillis 必须一起搬（审查 W2-C2-17）。
		// 不搬的后果：池里这份对象来自明文文件（wbSealed=nil），而磁盘已经被换成
		// $wbEncrypted 文件；采纳后下一次 SaveAtomic 走明文分支，把加密文件**原地
		// 改写成明文** —— 凭据加密保护静默降级，桌面端那条登录链同时被写坏。
		// 这三个字段解析后只读（wbOverlay 会 clone），共享引用安全。
		wbSealed: src.wbSealed, wbDoc: src.wbDoc, expiresAtMillis: src.expiresAtMillis,
		// 磁盘版本基线跟着被采纳的快照走：src 就是「刚从磁盘读出来的那份」，
		// 采纳之后本对象认的版本就是它（审查 A4）。
		diskRT: src.RefreshToken, diskRawSHA: src.diskRawSHA, diskRawOK: src.diskRawOK,
	}
	src.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if in.AccessToken == "" || in.AccessToken == a.AccessToken {
		return false
	}
	if in.ExpiresAt <= a.ExpiresAt && !(in.ExpiresAt == 0 && a.ExpiresAt == 0) {
		return false
	}
	a.AccessToken, a.RefreshToken, a.ExpiresAt = in.AccessToken, in.RefreshToken, in.ExpiresAt
	a.Domain, a.realm, a.EnterpriseID = in.Domain, in.realm, in.EnterpriseID
	a.Nickname, a.DeviceToken = in.Nickname, in.DeviceToken
	a.wbSealed, a.wbDoc, a.expiresAtMillis = in.wbSealed, in.wbDoc, in.expiresAtMillis
	a.diskRT, a.diskRawSHA, a.diskRawOK = in.diskRT, in.diskRawSHA, in.diskRawOK
	return true
}

// LoadReport 一次账号目录扫描的结果。
//
// ParseError 非空表示「本次有文件读不动/解析不了」：账号可能**还在**，只是这一轮
// 看不见。热重载必须据此放弃删除（见 panel/reload.go）——半写文件被当成「文件已删」
// 会把在池账号踢掉，而剔除结果会持久化，下次启动也不复活。
type LoadReport struct {
	Auths      []*Auth
	Files      int
	ParseError []string // "文件名: 原因"
}

// LoadDirReport 同 LoadDir，另外回报文件数与解析失败的条目（热重载用来判断能否删号）。
func LoadDirReport(dir string) (LoadReport, error) {
	// 目录不存在视为空目录；其余读目录错误（挂载掉了、权限丢了）原样返回。filepath.Glob 会把
	// 这类 I/O 错误吞成「0 个文件」，热重载随后就把整个池删光，所以这里改用 os.ReadDir。
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return LoadReport{}, err
	}
	// 顺手清扫崩溃/失败路径留下的临时文件（审查 W2-C2-23）：里面有完整明文 token，
	// 且不在 workbuddy*.json 的扫描口径内，否则会永久躺在磁盘上随备份扩散。
	sweepStaleTemps(dir)
	var files []string
	// 文件类型/大小闸（W5-05）：此前只判 !IsDir()，于是 auths/ 下一个名为
	// workbuddy*.json 的 FIFO 会让 os.ReadFile 永久阻塞 —— 进程卡在监听端口之前，
	// 端口不监听且没有任何日志；/dev/zero 的符号链接或 GB 级文件则直接 OOM。
	// 用 e.Info()（lstat 语义）只认普通文件，并设 1MB 上限（auth 文件正常几 KB）。
	// 被跳过的条目计入 ParseError：热重载据此「只增不删」，不会把在池账号误删。
	const maxAuthFileBytes = 1 << 20
	var skipped []string
	for _, e := range entries {
		if ok, _ := filepath.Match("workbuddy*.json", e.Name()); !ok {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			log.Printf("WARN: auth 文件取属性失败，已跳过: %s: %v", e.Name(), ierr)
			skipped = append(skipped, e.Name()+": stat: "+ierr.Error())
			continue
		}
		if !info.Mode().IsRegular() {
			log.Printf("WARN: auth 文件不是普通文件（FIFO/设备/符号链接等），已跳过: %s（mode=%s）",
				e.Name(), info.Mode().Type())
			skipped = append(skipped, e.Name()+": not a regular file")
			continue
		}
		if info.Size() > maxAuthFileBytes {
			log.Printf("WARN: auth 文件超过 %d 字节上限，已跳过: %s（%d 字节）",
				maxAuthFileBytes, e.Name(), info.Size())
			skipped = append(skipped, e.Name()+": file too large")
			continue
		}
		files = append(files, filepath.Join(dir, e.Name()))
	}
	report := LoadReport{Files: len(files), ParseError: skipped}
	// seenUID 重复 UID 检测：同 UID 出现在多个文件时（双 realm 同名 UID 概率近零）
	// 打 WARN 告警含两文件路径，由「后载入者胜出」保持现状行为（不改变加载结果）。
	seenUID := make(map[string]string, len(files))
	var out []*Auth
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			report.ParseError = append(report.ParseError, filepath.Base(f)+": read: "+err.Error())
			continue
		}
		a, err := Parse(raw)
		if err != nil {
			report.ParseError = append(report.ParseError, filepath.Base(f)+": "+err.Error())
			continue
		}
		// 缺 uid 的文件一律不进池（bug #1）：pool 以 UID 作 map key，空 key 会让
		// auths/ 下所有缺 uid 的文件互相顶替（只有第一个能进，其余被 seenUID 当重复
		// 丢弃），而面板路由 /panel/api/accounts/{uid}/... 也匹配不到空路径段 ——
		// 结果是「能发请求，但复活/禁用/签到/删除全点不动」，流水日志里 UID8 只剩 "-"。
		// 与 Parse 的 "missing accessToken" 同口径：宁可跳过并告警，也不留半残的号。
		if strings.TrimSpace(a.UID) == "" {
			log.Printf("WARN: auth 文件缺 uid，已跳过（补 \"uid\" 字段后重启即恢复）：%s", f)
			// 计入「本轮有文件不可用」：热重载据此只增不删，避免把在池同号误删。
			report.ParseError = append(report.ParseError, filepath.Base(f)+": missing uid")
			continue
		}
		a.FilePath = f
		// 记下「这份快照来自磁盘上的哪一份字节」（审查 A4）：后面的 realm 迁移要按这个
		// 摘要做 CAS，SaveAtomic 也靠它认出「磁盘已经被别的实例换过版本」。
		a.noteDiskState(raw)
		if prev, ok := seenUID[a.UID]; ok {
			// 真的去重（bug-4）：此前只打日志、两条都 append，而 pool.upsertLocked 是
			// "后写覆盖" → 实际保留的是**后出现的**文件，与日志说的"保留 prev"相反。
			// 保留先出现的（files 已排序，结果确定），并如实说明丢弃了谁。
			log.Printf("WARN: uid %s duplicated — 保留 %s，丢弃 %s（不同 realm 同名 UID？）",
				logfmt.Label(a.UID, a.NicknameValue()), prev, f)
			continue
		}
		seenUID[a.UID] = f
		out = append(out, a)
	}
	// 只给「胜出的那一份」做 realm 迁移落盘（上游 1414e9f7 的同款约束）。本仓的胜出判定
	// 更早一步：上面 seenUID 直接把后来的同 uid 文件**丢弃**（保留先出现的），所以 out 里
	// 每个 uid 只有一份，落败文件根本不在这里——不会出现「给落败文件写盘刷新 mtime、
	// 下次启动胜负翻面」的问题。这里的 winner 判据保留成显式不变量：将来若改成
	// 「全部载入 + 后写覆盖」，它会自动兜住。
	winner := make(map[string]*Auth, len(out))
	for _, a := range out {
		winner[a.UID] = a
	}
	for _, a := range out {
		if winner[a.UID] != a || a.RealmStored() != "" {
			continue
		}
		if changed, r := a.BackfillRealm(); changed {
			// 迁移落盘改用 saveRealmMigration（审查 A4 / W2-C2-18）：这里原来调
			// a.SaveAtomic()，即「拿解析时的整份快照」重写文件。双实例共享 auths/ 时，
			// 另一实例可能刚好在解析与写回之间把 refresh token 轮换掉，整份快照就把它
			// 覆盖成**已被上游消费**的旧 RT —— 账号掉线，日志里只有一行「补 realm」。
			// 现在：先按解析时的字节摘要做 CAS（磁盘被改过就放弃），再只写 realm 单键。
			if err := a.saveRealmMigration(); err != nil {
				if errors.Is(err, ErrStaleSnapshot) {
					log.Printf("WARN: auth %s realm 迁移跳过（磁盘已被其他实例更新，不覆盖）: %v",
						logfmt.Label(a.UID, a.NicknameValue()), err)
					continue
				}
				log.Printf("WARN: auth %s realm backfill save: %v", logfmt.Label(a.UID, a.NicknameValue()), err)
			} else if r == "global" {
				log.Printf("auth %s 存量迁移: 补 realm=global（domain=%s）", logfmt.Label(a.UID, a.NicknameValue()), a.Domain)
			}
		}
	}
	report.Auths = out
	return report, nil
}

// saveRealmMigration 只把 realm 标识写回磁盘，绝不整份覆盖凭证（审查 A4 / W2-C2-18）。
//
// 两条防线，缺一不可：
//  1. **CAS**：重读磁盘，与解析时的字节摘要逐字节比对。不一致就说明这份快照已经过期
//     （另一实例轮换了 RT、用户手改了文件），直接返回 ErrStaleSnapshot，什么都不写。
//     这比「比较令牌版本」更严：连 realm 之外的任何改动都算冲突。
//  2. **单键写**：过了 CAS 也只改 auth.realm / 顶层 realm 一个键，其余字段按**磁盘上的
//     当前内容**原样保留。这样即使 CAS 与 rename 之间还有极小的竞争窗口，最坏结果也只是
//     realm 键被覆盖，不可能把别人的新 refresh token 写回旧值。
//
// 没有字节摘要时（手工构造的 Auth，例如面板新建后调 BackfillRealmFor）退回
// refuseStaleSnapshot 的版本比较口径，行为与 SaveAtomic 一致。
func (a *Auth) saveRealmMigration() error {
	a.mu.Lock()
	if a.FilePath == "" {
		a.mu.Unlock()
		return fmt.Errorf("no FilePath set")
	}
	path, realm := a.FilePath, a.realm
	sealed := a.wbSealed
	sum, haveSum := a.diskRawSHA, a.diskRawOK
	fallback := authFileSnapshot{
		path: path, refreshToken: a.RefreshToken, expiresAt: a.ExpiresAt,
		baselineRT: a.diskRT, wbSealed: a.wbSealed,
	}
	a.mu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if haveSum {
		if got := sha256.Sum256(raw); got != sum {
			return fmt.Errorf("%w: %s 解析之后被修改过，放弃 realm 迁移", ErrStaleSnapshot, path)
		}
	} else if err := refuseStaleSnapshot(fallback); err != nil {
		return err
	}
	out, err := rewriteRealmOnly(raw, realm, sealed)
	if err != nil {
		return err
	}
	if err := ReplaceAtomic(path, out, 0o600); err != nil {
		return err
	}
	a.mu.Lock()
	a.diskRT = a.RefreshToken
	a.diskRawSHA = sha256.Sum256(out)
	a.diskRawOK = true
	a.mu.Unlock()
	return nil
}

// rewriteRealmOnly 在磁盘原文上只改 realm 一个键，其余字节语义（字段、信封、桌面端
// 自有键、数字原文）全部保留。
//
// 为什么不用 writeAuthSnapshot：那条路径以「内存快照」为底整份重写，正是 A4 的成因。
// 这里以**磁盘原文**为底，改动面收窄到单个键。sealed 里若有 "auth.realm"/"realm"，
// 说明桌面端把 realm 也封在信封里，写回必须重新封装（审查 W2-C2-33 的同一口径）。
func rewriteRealmOnly(raw []byte, realm string, sealed map[string]uint32) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // 保留 uin/expiresAt 这类大整数的原文，别经 float64 丢精度
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("realm 迁移: %s 不是合法 JSON: %w", "auth", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("realm 迁移: 文档为 null")
	}
	holder, keyPath := doc, "realm"
	if nested, ok := doc["auth"].(map[string]any); ok {
		holder, keyPath = nested, "auth.realm"
	}
	if suite, ok := sealed[keyPath]; ok {
		env, err := sealWBValueSuite(realm, suite)
		if err != nil {
			return nil, err
		}
		holder["realm"] = env
	} else {
		holder["realm"] = realm
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("realm 迁移: %w", err)
	}
	return out, nil
}

// sweepStaleTemps 清扫目录里超过 1 小时的 `*.tmp.<pid>.<seq>` 残留（审查 W2-C2-23）。
//
// 为什么需要：ReplaceAtomic 的临时文件里是**完整明文凭据**，进程在 write 与 rename
// 之间崩溃、或 bind-mount 兜底失败时都会留下它；而它不匹配 workbuddy*.json，没有任何
// 扫描口径会碰到它。1 小时的阈值保证不会误删另一个实例正在写的临时文件。
func sweepStaleTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), ".tmp.") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || info.ModTime().After(cutoff) {
			continue
		}
		if rmErr := os.Remove(filepath.Join(dir, e.Name())); rmErr == nil {
			log.Printf("auth: 清理残留临时文件 %s（含明文凭据，崩溃/失败路径遗留）", e.Name())
		}
	}
}

// IsEnterpriseSession 报告当前凭证是否处于「企业上下文」（上游 PR #162）：
// 账号本身是企业版，或 AccessToken 签发自**企业切换会话**（JWT payload 带
// token_source=enterprise_switch —— 浏览器在企业空间状态下完成 OAuth 时签发）。
//
// 为什么单独一站：企业切换会话与真企业版的上游表现不同 —— 成长任务列表/额度查询
// 等**读端点照常**，但 /v2/report 行为事件**返回 200 却被静默丢弃**（任务进度永不
// 跳动、连登/签到无效）。不跳过的话，队列每轮白跑全部行为任务且无任何报错。
//
// 每次现解码 JWT（RefreshToken 会整体换发，企业切换状态可能翻转；解码只是一次
// base64 + 小 JSON，成本可忽略）。
// IsEnterpriseSession 账号是否处于「企业上下文」（没有个人成长体系）。
//
// **只看账号定性（IsEnterprise），不看令牌的 token_source。**
//
// 这里踩过一个代价很大的坑：此前把 `token_source=enterprise_switch` 也当判据，
// 理由是「这类会话上游会静默丢弃」。2026-11-29 对一个带该字段的 CN 个人号实测上游：
// accept → `{"ok":true}`、claim → `already_claimed`，上游完全正常受理——令牌的
// **签发渠道**不等于账号类型，那个理由从未被验证过，却让任务入口直接 501、
// 调度器跳过行为类任务，等于凭一个字段的猜测静默废掉一批正常号。
//
// 令牌来源仍可用 IsEnterpriseToken() 单独观测（Status.EnterpriseSession 用它），
// 但**不参与任何判定**。
func (a *Auth) IsEnterpriseSession() bool {
	if a == nil {
		return false
	}
	return a.IsEnterprise()
}

// IsEnterpriseToken 令牌本身是否来自企业切换会话（token_source=enterprise_switch）。
//
// 与 IsEnterpriseSession 的区别：那个还会看账号是否被定性为企业版；这个只看令牌，
// 用于「人工设成个人版、但令牌确实是企业会话」这种冲突场景的告警。
func (a *Auth) IsEnterpriseToken() bool {
	return a != nil && jwtTokenSource(a.AccessTokenValue()) == "enterprise_switch"
}

// jwtTokenSource 从 JWT 的 payload 段取 token_source（非 JWT / 解不出 → 空串）。
func jwtTokenSource(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var payload struct {
		TokenSource string `json:"token_source"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	return strings.TrimSpace(payload.TokenSource)
}

// writeFileSync 写文件并 fsync 落盘（rename 前必须先落盘，见 ReplaceAtomic 注释）。
func writeFileSync(path string, raw []byte, mode os.FileMode) error {
	// O_NOFOLLOW（审查 A3）：临时文件名是 `path.tmp.<pid>.<seq>`，同机可预置同名符号链接
	// 把这次写入重定向到任意路径（例如覆盖别人的 config.json）。O_EXCL 顺带保证「只创建
	// 新文件」，不会跟随已存在的东西。
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL | syscall.O_NOFOLLOW
	f, err := os.OpenFile(path, flags, mode)
	if errors.Is(err, fs.ErrExist) {
		// 极端情况下序号/profile 撞名：退一步用 O_TRUNC 但**仍不跟随符号链接**，
		// 否则就等于把这条路径整个放弃（O_TRUNC 会跟随链接）。
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, mode)
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// apiTokenPrefixes 静态 API Key 的前缀集合：ck_（CodeBuddy 控制台签发）与
// pt_（官方 CLI @tencent-ai/codebuddy-code 另有该前缀）。
//
// 官方 CLI 的判据是 tokenType === "ApiKey" 且 token 以这两个前缀之一开头；auth
// 文件不持久化 tokenType（refresh 只认 OAuth 设备流，静态 Key 无法刷新），前缀是
// 落盘形态里唯一稳定、跨进程一致的判据。
var apiTokenPrefixes = []string{"ck_", "pt_"}

// isAPIKeyToken 判 token 是否以静态 API Key 前缀开头。
func isAPIKeyToken(at string) bool {
	for _, p := range apiTokenPrefixes {
		if strings.HasPrefix(at, p) {
			return true
		}
	}
	return false
}

// isAPIKeyLocked IsAPIKey 的无锁内部实现：仅限**已持 a.mu** 的调用方使用
// （sync.Mutex 不可重入，锁内再调 AccessTokenValue 会自锁）。
func (a *Auth) isAPIKeyLocked() bool { return isAPIKeyToken(a.AccessToken) }

// IsAPIKey 报告账号是否为静态 API Key 账号（AccessToken 以 ck_/pt_ 开头）。
//
// 静态 Key 直接可用（Authorization: Bearer <key>），但它**没有**个人账号身份：
// 签到 / 成长任务 / 连登 / 旅行 / 夜猫子一律不适用，额度只能走企业口径端点
// （个人 get-user-resource 对静态 Key 返回空 Accounts），见 UsesEnterpriseBilling。
func (a *Auth) IsAPIKey() bool {
	if a == nil {
		return false
	}
	return isAPIKeyToken(a.AccessTokenValue())
}

// UsesEnterpriseBilling 报告额度查询是否该走企业口径端点
// （/v2/billing/meter/get-enterprise-user-usage）。
//
// 企业版与静态 API Key 同属此列：个人 get-user-resource 对二者均返回空 Accounts，
// 额度必须走企业口径，否则余额恒为 0 → 积分保底把可用号当成耗尽号挡掉。
func (a *Auth) UsesEnterpriseBilling() bool { return a.IsEnterprise() || a.IsAPIKey() }

// SupportsPersonalGrowth 报告账号是否具备个人成长体系（签到 / 成长任务 / 连登管家 /
// 猫猫旅行 / 夜猫子）。企业版与静态 API Key 都没有该体系。
func (a *Auth) SupportsPersonalGrowth() bool { return !a.IsEnterprise() && !a.IsAPIKey() }

// SupportsPersonalEndpoints 报告账号是否可调用「签到 / 任务列表」这类显式报错的个人端点。
// 与 SupportsPersonalGrowth（执行类门控）刻意分开命名：判据相同、语义不同。
func (a *Auth) SupportsPersonalEndpoints() bool { return !a.IsEnterprise() && !a.IsAPIKey() }

// SetEnterpriseOverride 设置人工覆盖（"" = 自动判定），并落盘。
//
// 落盘是刻意的：覆盖值只活在内存里的话，进程重启/热重载后又会按上游字段判回去，
// 用户会看到「我明明改过，怎么又变回企业版了」。
func (a *Auth) SetEnterpriseOverride(v string) error {
	norm := NormalizeEnterpriseOverride(v)
	a.mu.Lock()
	a.EnterpriseOverride = norm
	a.mu.Unlock()
	return a.SaveAtomic()
}

// wbExpiresAtMillis 判断文档里的 expiresAt 是毫秒还是秒：>= 1e12 视为毫秒
// （秒级到 1e12 要公元 33658 年，实际不可能是秒）。
//
// 阈值与 normalizeExpiresAt **共用**同一个常量（审查 W2-C2-26）：两处原来分别是 1e12
// 与 1e11，落在 [1e11, 1e12) 的值会被前者当毫秒（÷1000）却又被这里当秒（回写不 ×1000），
// 结果凭证被写回成 1/1000 → 立刻过期 → 每次请求都刷新，放大上游调用与风控计数。
func wbExpiresAtMillis(doc map[string]any) (bool, bool) {
	holder := doc
	if nested, ok := doc["auth"].(map[string]any); ok {
		holder = nested
	}
	v, ok := holder["expiresAt"]
	if !ok {
		return false, false
	}
	switch t := v.(type) {
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n > expiresAtMillisThreshold, true
		}
	case float64:
		return t > expiresAtMillisThreshold, true
	}
	return false, false
}

// wbOverlay 加密来源文件的回写底稿：解密后原文档的副本，把本包管理的字段写回它们
// 原来的位置（嵌套形在 auth / account 下，扁平形在顶层）。原文没有、值又为空的字段不新增，
// 其余桌面端字段原样保留；expiresAt 按来源的单位写回。
func wbOverlay(s authFileSnapshot) map[string]any {
	doc := cloneJSON(s.wbDoc).(map[string]any)
	authObj, nested := doc["auth"].(map[string]any)
	accObj := doc
	if nested {
		if accObj, _ = doc["account"].(map[string]any); accObj == nil {
			accObj = map[string]any{}
			doc["account"] = accObj
		}
	} else {
		authObj = doc
	}
	set := func(m map[string]any, k string, v any, empty bool) {
		if _, has := m[k]; has || !empty {
			m[k] = v
		}
	}
	exp, expOK := s.expiresAt, true
	if s.expiresAtMillis {
		// 溢出保护（审查 W2-C2-27）：上游/手改文件把 expiresAt 写成接近 int64 上限时，
		// ×1000 溢出成负数 → 落盘一个「已过期」时间 → 每次请求都刷新。此时宁可不写
		// 这个字段（保留磁盘原值），也不写坏。
		if s.expiresAt > math.MaxInt64/1000 {
			expOK = false
		} else {
			exp = s.expiresAt * 1000
		}
	}
	set(authObj, "accessToken", s.accessToken, false)
	set(authObj, "refreshToken", s.refreshToken, s.refreshToken == "")
	if expOK {
		set(authObj, "expiresAt", exp, s.expiresAt == 0)
	}
	set(authObj, "domain", s.domain, s.domain == "")
	set(authObj, "realm", s.realm, s.realm == "")
	set(accObj, "uid", s.uid, s.uid == "")
	set(accObj, "enterpriseId", s.enterpriseID, s.enterpriseID == "")
	set(accObj, "nickname", s.nickname, s.nickname == "")
	set(doc, "device_token", s.deviceToken, s.deviceToken == "")
	return doc
}

// cloneJSON 深拷贝 JSON 解码出的值（map / slice 递归，其余是不可变的标量）。
func cloneJSON(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, x := range t {
			m[k] = cloneJSON(x)
		}
		return m
	case []any:
		s := make([]any, len(t))
		for i, x := range t {
			s[i] = cloneJSON(x)
		}
		return s
	}
	return v
}
