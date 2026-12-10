package ratelimit

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Decision 是请求路径的限流判定（零值 = 放行）。
type Decision struct {
	Action string `json:"action,omitempty"` // degrade | hold | ""
	Target string `json:"target,omitempty"` // degrade 的目标模型
	Kind   string `json:"kind,omitempty"`   // tokens | pool_credit | accounts
	Reason string `json:"reason,omitempty"`
	Realm  string `json:"realm,omitempty"`
	Model  string `json:"model,omitempty"`
	// RetryAfterSec 是建议重试秒数（窗口内最早有额度滚出的时刻；0 = 不给建议）。
	RetryAfterSec int `json:"retry_after_sec,omitempty"`
}

// Allow 报告这次请求是否原样放行。
func (d Decision) Allow() bool { return d.Action == "" }

// TrackerConfig 装配一个 Tracker。
type TrackerConfig struct {
	// Path 是策略文件路径；空串表示只在内存里跑（测试/未配置持久化时）。
	Path string
	// EventPath 是限流事件账本路径；空串表示只存内存（测试）。
	EventPath string
	Deps      Deps
	// RefreshEvery 是后台重算周期；<=0 用 30s。
	RefreshEvery time.Duration
	Logf         func(format string, args ...any)
}

const defaultRefreshEvery = 30 * time.Second

// chainRow 是某 (域, 模型) 的链缓存，供 6004 逐级降级用。
type chainRow struct {
	steps  []Step
	source string
}

// accountQuotaState 是请求路径要用的账号级配额投影（零锁读取）。
type accountQuotaState struct {
	order    string
	enforce  bool
	excluded map[string]bool
	// resetAt 是该账号该模型最近一次上游 6004 的重置时刻。到点后即使快照里
	// 还留着旧用量，也不再把该号当作“本地配额已满”；下一次 Refresh 会用
	// UsageSince 重新起算。
	resetAt map[string]time.Time
	// resetApplied 表示最近一次 Build 已经按 resetAt 之后的用量重算过该号；
	// 此时即使 resetAt 已过，也必须尊重 Build 得出的“新用量是否又超了”。
	resetApplied map[string]bool
	routable     int
	row          Row
}

// Tracker 是策略 + 快照 + 判定的持有者。
//
// 请求路径上每一次 Decide 都必须是零锁的：选号前已经在做几十件事，
// 不能在这里再抢一把可能被页面 GET（构建整张表，几十毫秒）占住的互斥锁。
// 所以快照与判定表都在后台按 RefreshEvery 预计算，只有写策略（低频）
// 才拿锁并立即重算一次。
type Tracker struct {
	cfg TrackerConfig

	mu          sync.Mutex
	policy      Policy
	lastErr     error
	quotaResets map[string]time.Time // usageKey -> 上游 6004 重置时刻
	events      []LimitEvent         // 最近的真实限流事件（新→旧由 Events 排序）
	lastEventAt time.Time            // 上次把事件账本落盘时的事件时刻（合并写入节流）

	view      atomic.Pointer[View]
	decisions atomic.Pointer[map[string]Decision]
	chains    atomic.Pointer[map[string]chainRow]
	quota     atomic.Pointer[map[string]accountQuotaState]
}

// NewTracker 读取策略文件并算出首份快照。nil 安全：路径为空也能用。
func NewTracker(cfg TrackerConfig) *Tracker {
	if cfg.RefreshEvery <= 0 {
		cfg.RefreshEvery = defaultRefreshEvery
	}
	t := &Tracker{cfg: cfg}
	p, err := LoadPolicy(cfg.Path)
	if err != nil {
		t.lastErr = err
		t.logf("模型限流映射：%v", err)
	}
	if events, eerr := loadLimitEvents(cfg.EventPath); eerr != nil {
		t.lastErr = eerr
		t.logf("模型限流映射：%v", eerr)
	} else {
		t.events = events
	}
	t.policy = NormalizePolicy(p)
	t.Refresh()
	return t
}

func (t *Tracker) logf(format string, args ...any) {
	if t == nil || t.cfg.Logf == nil {
		return
	}
	t.cfg.Logf(format, args...)
}

// RecordQuotaReset 记录该账号该模型最近一次上游 6004 的重置时刻。
//
// 本地额度账本是独立的 24h 滑动窗口；6004 如果只冷却 10 分钟 / 2 小时，
// 冷却结束时旧用量仍在窗口里，会把已经恢复的号继续挡住。记录 resetAt 后，
// Build 在到点后从该时刻重新起算用量，冷却结束即可重新参与选号。
func (t *Tracker) RecordQuotaReset(realm, uid, model string, at time.Time) {
	if t == nil || at.IsZero() {
		return
	}
	t.mu.Lock()
	if t.quotaResets == nil {
		t.quotaResets = map[string]time.Time{}
	}
	t.quotaResets[usageKey(realm, uid, model)] = at
	t.mu.Unlock()
}

// Start 起后台刷新循环。ctx 取消即退出（随进程关闭一起走）。
func (t *Tracker) Start(ctx context.Context) {
	if t == nil {
		return
	}
	go func() {
		tk := time.NewTicker(t.cfg.RefreshEvery)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				t.Refresh()
			}
		}
	}()
}

// Refresh 重算快照、判定表与链缓存。写策略后立即调用，让页面与请求路径同时生效。
func (t *Tracker) Refresh() {
	if t == nil {
		return
	}
	t.mu.Lock()
	p := clonePolicy(t.policy)
	resets := make(map[string]time.Time, len(t.quotaResets))
	for k, v := range t.quotaResets {
		resets[k] = v
	}
	t.mu.Unlock()

	deps := t.cfg.Deps
	if len(resets) > 0 {
		deps.QuotaResetAt = func(realm, uid, model string) time.Time {
			return resets[usageKey(realm, uid, model)]
		}
	}
	v := Build(p, deps)
	decisions := make(map[string]Decision, len(v.Rows))
	chains := make(map[string]chainRow, len(v.Rows))
	quotas := make(map[string]accountQuotaState, len(v.Rows))
	for _, row := range v.Rows {
		key := decideKey(row.Realm, row.Model)
		d := Decision{}
		if !p.OnlyObserve {
			d = DecisionOf(row)
		}
		d.Realm, d.Model = row.Realm, row.Model
		decisions[key] = d
		chains[key] = chainRow{steps: row.Chain, source: row.ChainSource}
		st := accountQuotaState{
			order:        row.LimitOrder,
			enforce:      !p.OnlyObserve && row.Source == SourceManual && row.OnHit != OnHitPassthrough,
			row:          row,
			excluded:     map[string]bool{},
			resetAt:      map[string]time.Time{},
			resetApplied: map[string]bool{},
		}
		if st.order == "" {
			st.order = OrderAccountFirst
		}
		for _, a := range row.Accounts {
			if !a.Routable {
				continue
			}
			st.routable++
			if deps.QuotaResetAt != nil {
				if resetAt := deps.QuotaResetAt(row.Realm, a.UID, row.Model); !resetAt.IsZero() {
					st.resetAt[a.UID] = resetAt
					if !time.Now().Before(resetAt) && deps.UsageSince != nil {
						st.resetApplied[a.UID] = true
					}
				}
			}
			if a.QuotaTokens > 0 && a.Tokens >= a.QuotaTokens {
				st.excluded[a.UID] = true
			}
		}
		quotas[key] = st
	}
	t.view.Store(&v)
	t.decisions.Store(&decisions)
	t.chains.Store(&chains)
	t.quota.Store(&quotas)
}

// View 返回最近一次快照（只读；调用方不得修改其中的切片）。
func (t *Tracker) View() View {
	if t == nil {
		return View{Presets: Presets(), Summary: map[string]RealmSummary{}}
	}
	if v := t.view.Load(); v != nil {
		return *v
	}
	return View{Presets: Presets(), Summary: map[string]RealmSummary{}}
}

// Policy 返回当前策略副本。
func (t *Tracker) Policy() Policy {
	if t == nil {
		return DefaultPolicy()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return clonePolicy(t.policy)
}

// Err 返回最近一次加载/落盘错误（页面顶部提示用），成功一次即清空。
func (t *Tracker) Err() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastErr
}

// Save 校验并落盘策略，成功后立即重算快照。
func (t *Tracker) Save(p Policy) (Policy, error) {
	if t == nil {
		return p, fmt.Errorf("模型限流映射未启用")
	}
	p = NormalizePolicy(p)
	p.UpdatedAt = time.Now().UTC()
	if err := Validate(p); err != nil {
		return t.Policy(), err
	}
	if err := SavePolicy(t.cfg.Path, p); err != nil {
		t.mu.Lock()
		t.lastErr = err
		t.mu.Unlock()
		return t.Policy(), err
	}
	t.mu.Lock()
	t.policy = p
	t.lastErr = nil
	t.mu.Unlock()
	t.Refresh()
	return clonePolicy(p), nil
}

// Upsert 新增/替换一条覆盖项（作用域为域+模型时；全空的域与模型表示改默认项）。
func (t *Tracker) Upsert(l ModelLimit) (Policy, error) {
	if t == nil {
		return l2p(l), fmt.Errorf("模型限流映射未启用")
	}
	n := Normalize(l)
	if err := ValidateLimit(n); err != nil {
		return t.Policy(), err
	}
	p := t.Policy()
	if n.Realm == "" && n.Model == "" {
		p.Default = n
		return t.Save(p)
	}
	replaced := false
	for i := range p.Overrides {
		if sameScope(p.Overrides[i], n) {
			p.Overrides[i] = n
			replaced = true
			break
		}
	}
	if !replaced {
		p.Overrides = append(p.Overrides, n)
	}
	return t.Save(p)
}

// SetLimitOrder 只改某层的 6004 处理顺序，不碰该层其它字段。
// order 为空表示「继承上一层」；默认层为空时归一化为 account_first。
func (t *Tracker) SetLimitOrder(realm, model, order string) (Policy, error) {
	if t == nil {
		return DefaultPolicy(), fmt.Errorf("模型限流映射未启用")
	}
	order = strings.ToLower(strings.TrimSpace(order))
	if order != "" && order != OrderAccountFirst && order != OrderModelFirst {
		return t.Policy(), fmt.Errorf("未知 6004 处理顺序 %q", order)
	}
	p := t.Policy()
	if strings.TrimSpace(realm) == "" && strings.TrimSpace(model) == "" {
		p.Default.LimitOrder = order
		if p.Default.LimitOrder == "" {
			p.Default.LimitOrder = OrderAccountFirst
		}
		return t.Save(p)
	}
	want := NormalizeOverride(ModelLimit{Realm: realm, Model: model, LimitOrder: order})
	for i := range p.Overrides {
		if sameScope(p.Overrides[i], want) {
			p.Overrides[i].LimitOrder = order
			return t.Save(p)
		}
	}
	if order == "" {
		return p, nil
	}
	p.Overrides = append(p.Overrides, want)
	return t.Save(p)
}

// SetOnlyObserve 切换全局总闸：true = 只观察（本地不拦/不改道），false = 手动策略生效。
func (t *Tracker) SetOnlyObserve(observe bool) (Policy, error) {
	if t == nil {
		return DefaultPolicy(), fmt.Errorf("模型限流映射未启用")
	}
	p := t.Policy()
	p.OnlyObserve = observe
	return t.Save(p)
}

// Delete 删除一条覆盖项（按域+模型匹配，忽略大小写）。
func (t *Tracker) Delete(realm, model string) (Policy, error) {
	if t == nil {
		return DefaultPolicy(), fmt.Errorf("模型限流映射未启用")
	}
	want := Normalize(ModelLimit{Realm: realm, Model: model})
	p := t.Policy()
	kept := make([]ModelLimit, 0, len(p.Overrides))
	for _, o := range p.Overrides {
		if sameScope(o, want) {
			continue
		}
		kept = append(kept, o)
	}
	p.Overrides = kept
	return t.Save(p)
}

// ApplyPreset 套用内置预设。
func (t *Tracker) ApplyPreset(id string) (Policy, error) {
	if t == nil {
		return DefaultPolicy(), fmt.Errorf("模型限流映射未启用")
	}
	p, err := ApplyPreset(t.Policy(), id)
	if err != nil {
		return t.Policy(), err
	}
	return t.Save(p)
}

// Reset 回到出厂口径（跟随上游）。
func (t *Tracker) Reset() (Policy, error) {
	if t == nil {
		return DefaultPolicy(), fmt.Errorf("模型限流映射未启用")
	}
	return t.Save(DefaultPolicy())
}

// Decide 返回该 (域, 模型) 此刻的判定。零值 = 放行；未启用或行不存在也放行
// （限流是加性能力，不能因为查不到就把请求拦住）。
func (t *Tracker) Decide(realm, model string) Decision {
	if t == nil {
		return Decision{}
	}
	tbl := t.decisions.Load()
	if tbl == nil {
		return Decision{}
	}
	if d, ok := (*tbl)[decideKey(realm, model)]; ok {
		return d
	}
	return Decision{}
}

// quotaResetPassed 报告该账号该模型的 6004 重置时刻是否已到。到点后旧用量
// 不再算作“本地已满”；即使快照还没刷新，也先按可用处理，避免冷却结束后
// 还被缓存里的旧用量多挡一个 Refresh 周期。
func quotaResetPassed(st accountQuotaState, uid string, now time.Time) bool {
	if st.resetApplied[uid] {
		return false
	}
	at, ok := st.resetAt[uid]
	return ok && !at.IsZero() && !now.Before(at)
}

// ExcludedAccounts 返回该 (域, 模型) 本地配额已到线、选号前应跳过的账号。
// 只投影 token 配额；调用方应只在 manual（生效）行上使用。
func (t *Tracker) ExcludedAccounts(realm, model string) map[string]bool {
	if t == nil {
		return nil
	}
	tbl := t.quota.Load()
	if tbl == nil {
		return nil
	}
	st, ok := (*tbl)[decideKey(realm, model)]
	if !ok || !st.enforce || len(st.excluded) == 0 {
		return nil
	}
	now := time.Now()
	out := make(map[string]bool, len(st.excluded))
	for uid := range st.excluded {
		if quotaResetPassed(st, uid, now) {
			continue
		}
		out[uid] = true
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AccountQuotaExceeded 报告某账号在该模型上是否已达到本地 token 配额。
func (t *Tracker) AccountQuotaExceeded(realm, model, uid string) bool {
	if t == nil {
		return false
	}
	tbl := t.quota.Load()
	if tbl == nil {
		return false
	}
	st, ok := (*tbl)[decideKey(realm, model)]
	if !ok || !st.enforce || !st.excluded[uid] {
		return false
	}
	return !quotaResetPassed(st, uid, time.Now())
}

// RoutableAccounts 返回该 (域, 模型) 当前可路由的账号数；未知模型返回 0。
// 供请求路径决定“先换号”最多试几个号：0 配额的自动预算用它，避免把大池子
// 的换号预算写死成一个与池规模无关的常数。
func (t *Tracker) RoutableAccounts(realm, model string) int {
	if t == nil {
		return 0
	}
	tbl := t.quota.Load()
	if tbl == nil {
		return 0
	}
	st, ok := (*tbl)[decideKey(realm, model)]
	if !ok {
		return 0
	}
	return st.routable
}

// LocalQuotaExhausted 报告该 (域, 模型) 是否所有可路由账号都已到本地 token 配额。
func (t *Tracker) LocalQuotaExhausted(realm, model string) bool {
	if t == nil {
		return false
	}
	tbl := t.quota.Load()
	if tbl == nil {
		return false
	}
	st, ok := (*tbl)[decideKey(realm, model)]
	if !ok || !st.enforce || st.routable <= 0 {
		return false
	}
	now := time.Now()
	active := 0
	for uid := range st.excluded {
		if !quotaResetPassed(st, uid, now) {
			active++
		}
	}
	return active >= st.routable
}

// LimitOrder 返回该 (域, 模型) 生效的 6004 处理顺序；未知模型按 account_first。
func (t *Tracker) LimitOrder(realm, model string) string {
	if t == nil {
		return OrderAccountFirst
	}
	tbl := t.quota.Load()
	if tbl == nil {
		return OrderAccountFirst
	}
	if st, ok := (*tbl)[decideKey(realm, model)]; ok && st.order != "" {
		return st.order
	}
	return OrderAccountFirst
}

// RowOf 返回该 (域, 模型) 的最近快照行；不存在时 ok=false。
func (t *Tracker) RowOf(realm, model string) (Row, bool) {
	if t == nil {
		return Row{}, false
	}
	tbl := t.quota.Load()
	if tbl == nil {
		return Row{}, false
	}
	st, ok := (*tbl)[decideKey(realm, model)]
	return st.row, ok
}

// NextChainTarget 给上游 6004 用：返回链上第一个还没试过的模型（空 = 没有下一级）。
// tried 由调用方维护，避免多级降级在同一轮里原地打转。
func (t *Tracker) NextChainTarget(realm, model string, tried map[string]bool) string {
	steps, _ := t.ChainOf(realm, model)
	for _, s := range steps {
		if tried[s.Model] || sameModel(s.Model, model) {
			continue
		}
		return s.Model
	}
	return ""
}

// ChainOf 返回该 (域, 模型) 的降级链与来源。
func (t *Tracker) ChainOf(realm, model string) ([]Step, string) {
	if t == nil {
		return nil, ChainSourceNone
	}
	tbl := t.chains.Load()
	if tbl == nil {
		return nil, ChainSourceNone
	}
	if row, ok := (*tbl)[decideKey(realm, model)]; ok {
		return row.steps, row.source
	}
	return nil, ChainSourceNone
}

// Preview 用当前策略预览某 (域, 模型)。
func (t *Tracker) Preview(realm, model string) Preview {
	if t == nil {
		return Preview{Realm: realm, Model: model}
	}
	return PreviewWith(t.Policy(), t.cfg.Deps, realm, model)
}

// PreviewPolicy 用一份未落盘的候选策略预览（页面的「按上游推算」按钮）。
func (t *Tracker) PreviewPolicy(p Policy, realm, model string) Preview {
	if t == nil {
		return Preview{Realm: realm, Model: model}
	}
	return PreviewWith(p, t.cfg.Deps, realm, model)
}

// Export 生成「提交给上游」的策略包。
func (t *Tracker) Export() Bundle {
	if t == nil {
		return Bundle{Version: 1, Policy: DefaultPolicy()}
	}
	return BuildBundle(t.Policy(), t.View())
}

func decideKey(realm, model string) string {
	return normalizeRealm(realm) + "/" + strings.ToLower(strings.TrimSpace(model))
}

func sameScope(a, b ModelLimit) bool {
	return strings.EqualFold(strings.TrimSpace(a.Realm), strings.TrimSpace(b.Realm)) &&
		strings.EqualFold(strings.TrimSpace(a.Model), strings.TrimSpace(b.Model))
}

func clonePolicy(p Policy) Policy {
	out := p
	if len(p.Overrides) > 0 {
		out.Overrides = make([]ModelLimit, len(p.Overrides))
		for i, o := range p.Overrides {
			if len(o.Chain) > 0 {
				o.Chain = append([]string(nil), o.Chain...)
			}
			if len(o.AccountOverrides) > 0 {
				o.AccountOverrides = append([]AccountOverride(nil), o.AccountOverrides...)
			}
			out.Overrides[i] = o
		}
	}
	if len(p.Default.Chain) > 0 {
		out.Default.Chain = append([]string(nil), p.Default.Chain...)
	}
	if len(p.Default.AccountOverrides) > 0 {
		out.Default.AccountOverrides = append([]AccountOverride(nil), p.Default.AccountOverrides...)
	}
	return out
}

func l2p(l ModelLimit) Policy {
	return Policy{Default: Normalize(l)}
}
