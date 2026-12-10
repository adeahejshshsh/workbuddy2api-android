// Package quotascan 上游模型额度的**主动**扫描。
//
// 与 internal/scheduler/windowprobe.go 的分工（两者刻意分开，不合并）：
//
//   - 窗口探针（windowprobe）管后半段：**已经**撞到 429、知道这条线满了，只等
//     重置时刻到了把新一轮窗口的计时起点钉住；
//   - 本包管前半段：还没撞到 429，主动发一个最小请求去**发现**哪条线已经满了。
//
// 为什么需要前半段：上游每条配额线（账号 × 模型）只有在被真实请求撞到时才会
// "有记录"。在那之前没人知道它离限额还有多远，等真撞上客户端已经吃了一次失败。
//
// 成本是这个功能的主要约束，所以默认关闭（真计费）：
//   - 只扫「近期观测到的模型」（entry.ModelCosts）或显式白名单，不扫全目录；
//   - 每轮只取 batch 条到期的线，串行发，全局并发 1；
//   - next_due 带抖动，新目标按 hash 摊到 30 分钟内，避免整点齐射。
package quotascan

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	// defaultInterval 默认扫描周期。6 小时一次：额度窗口通常按天/按周期重置，
	// 更密只是在为「已经满了但还没到重置点」的线白打上游。
	defaultInterval = 6 * time.Hour
	// minInterval / maxInterval 配置的合法区间。
	minInterval = 30 * time.Minute
	maxInterval = 7 * 24 * time.Hour
	// defaultBatch 每轮最多发几条。
	defaultBatch = 4
	// defaultMaxFails 连续失败这么多次就推到下一个周期（不再短退避）。
	defaultMaxFails = 3
	// flushDebounce 落盘防抖。
	flushDebounce = 30 * time.Second
	// spreadWindow 新目标首次 due 的摊开窗口（避免启动瞬间全扫）。
	spreadWindow = 30 * time.Minute
	// retryMaxDelay 失败退避上限。
	retryMaxDelay = 30 * time.Minute
)

// Result 一次扫描的结论。存字符串而不是 bool：面板要能区分「额度满」和
// 「网络挂了」——前者要等重置，后者下次就重试。
const (
	ResultOK       = "ok"        // 请求通过，这条线还活着
	ResultQuota    = "quota"     // 6004/14003 额度用满（带或不带重置时刻）
	ResultBusy     = "busy"      // 6020/6021/11134 上游容量信号，不算额度满
	ResultTransient = "transient" // 网络/5xx/解析失败：不代表任何额度结论
	ResultDenied   = "denied"    // 401/403/402：账号或权限问题，停止扫这条线
)

// Row 一条配额线的扫描状态。
type Row struct {
	UID   string `json:"uid"`
	Model string `json:"model"`
	Realm string `json:"realm,omitempty"`

	// LastTry / LastOK 上次尝试与上次成功的时刻。
	LastTry time.Time `json:"last_try,omitempty"`
	LastOK  time.Time `json:"last_ok,omitempty"`
	// NextDue 下次到期时刻。重启保留：不清空，避免重启后立刻全扫一遍。
	NextDue time.Time `json:"next_due"`
	// Fails 连续失败计数（成功归零）。
	Fails int `json:"fails,omitempty"`
	// LastResult / LastKind 上次结论（Result* 常量 + 上游原始 code/原因摘要）。
	LastResult string `json:"last_result,omitempty"`
	LastKind   string `json:"last_kind,omitempty"`
	// LastResetAt 上次撞到额度满时上游给的重置时刻（零值 = 没给）。
	LastResetAt time.Time `json:"last_reset_at,omitempty"`
}

// file 落盘结构。
type file struct {
	Version int   `json:"version"`
	Saved   string `json:"saved"`
	Rows    []Row `json:"rows"`
}

// Recorder 并发安全的扫描状态记录器（仿 internal/balance.Recorder 的形状）。
type Recorder struct {
	mu   sync.Mutex
	path string
	rows map[string]*Row // key = uid + "\x1f" + model

	interval time.Duration
	batch    int
	maxFails int

	dirty    bool
	lastSave time.Time

	clock func() time.Time

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// Open 打开（或新建）状态文件。path 为空返回 nil（= 功能关闭）。
func Open(path string) *Recorder {
	if path == "" {
		return nil
	}
	r := &Recorder{
		path:     path,
		rows:     map[string]*Row{},
		interval: defaultInterval,
		batch:    defaultBatch,
		maxFails: defaultMaxFails,
		clock:    time.Now,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	r.load()
	go r.flusher()
	return r
}

func key(uid, model string) string { return uid + "\x1f" + model }

func (r *Recorder) load() {
	if r == nil {
		return
	}
	b, err := os.ReadFile(r.path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("WARN: [quotascan] 读取状态失败: %v", err)
		}
		return
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		// 坏文件不该让功能起不来：日志 + 从空开始（下次 flush 会覆盖）。
		log.Printf("WARN: [quotascan] 状态文件解析失败，从空开始: %v", err)
		return
	}
	for i := range f.Rows {
		row := f.Rows[i]
		if row.UID == "" || row.Model == "" {
			continue
		}
		cp := row
		r.rows[key(row.UID, row.Model)] = &cp
	}
	log.Printf("INFO: [quotascan] 载入 %d 条配额线状态", len(r.rows))
}

// SetParams 更新扫描参数（热生效）。非法值回落默认，不报错。
func (r *Recorder) SetParams(interval time.Duration, batch, maxFails int) {
	if r == nil {
		return
	}
	if interval < minInterval || interval > maxInterval {
		interval = defaultInterval
	}
	if batch <= 0 {
		batch = defaultBatch
	}
	if maxFails <= 0 {
		maxFails = defaultMaxFails
	}
	r.mu.Lock()
	r.interval, r.batch, r.maxFails = interval, batch, maxFails
	r.mu.Unlock()
}

// Interval / Batch / MaxFails 供调用方读当前参数（日志与测试）。
func (r *Recorder) Interval() time.Duration {
	if r == nil {
		return defaultInterval
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.interval
}

// Seed 按「要求的 (uid, model) 集合」补齐缺失的线。
//
// 已存在的行走 next_due 不变（重启/改配置不该重置进度）；新增的按 hash 摊到
// spreadWindow 内，避免同一秒全扫。返回新增条数。
func (r *Recorder) Seed(targets []Row) int {
	if r == nil {
		return 0
	}
	now := r.clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	added := 0
	for _, t := range targets {
		if t.UID == "" || t.Model == "" {
			continue
		}
		k := key(t.UID, t.Model)
		if _, ok := r.rows[k]; ok {
			continue
		}
		due := now.Add(spreadFor(k))
		r.rows[k] = &Row{
			UID: t.UID, Model: t.Model, Realm: t.Realm,
			NextDue: due,
		}
		added++
	}
	if added > 0 {
		r.dirty = true
	}
	return added
}

// spreadFor 由 key 的 hash 决定首次 due 的偏移（确定性：同一账号+模型每次
// 重启都落在同一位置，不会因为重启顺序变化而漂移）。
func spreadFor(k string) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(k))
	frac := float64(h.Sum32()%1000) / 1000.0
	return time.Duration(frac * float64(spreadWindow))
}

// Due 返回到期待扫的线，按 next_due 升序，最多 batch 条。
//
// blocked 由调用方给（池侧判据：账号停用/暂停/冷却中/窗口已登记），这里只做
// 「到期 + 未阻塞」的过滤，不重复实现业务判据。
func (r *Recorder) Due(blocked func(uid, model string) bool) []Row {
	if r == nil {
		return nil
	}
	now := r.clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Row, 0, len(r.rows))
	for _, row := range r.rows {
		if row.NextDue.After(now) {
			continue
		}
		if blocked != nil && blocked(row.UID, row.Model) {
			// 被阻塞的线也要推进 next_due，否则每轮都被取出来判一次。
			// 推一整个周期：阻塞通常意味着这条线已经有别的东西在管（窗口探针/
			// 账号冷却），短期内再扫没有意义。
			row.NextDue = now.Add(jitter(r.interval))
			r.dirty = true
			continue
		}
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NextDue.Before(out[j].NextDue) })
	if r.batch > 0 && len(out) > r.batch {
		out = out[:r.batch]
	}
	return out
}

// Record 写入一次扫描结论，并按结论计算下次 due。
//
// 关键：**只有额度满（ResultQuota）才缩短到「重置时刻 + 1 分钟」以外的特殊处理**
// —— 实际上撞到额度满时 caller 会同时登记窗口，后续由窗口探针接管；这里把
// next_due 推到一个完整周期，避免和探针抢同一条线。
func (r *Recorder) Record(uid, model, result, kind string, resetAt time.Time) {
	if r == nil {
		return
	}
	now := r.clock()
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[key(uid, model)]
	if !ok {
		// 不在表里（配置改了白名单 / 账号换了模型）：忽略，不凭空造行。
		return
	}
	row.LastTry = now
	row.LastResult = result
	row.LastKind = kind
	switch result {
	case ResultOK:
		row.LastOK = now
		row.Fails = 0
		row.NextDue = now.Add(jitter(r.interval))
	case ResultQuota:
		row.Fails = 0
		row.LastResetAt = resetAt
		// 有重置时刻就等到那之后（窗口探针会在那个点主动开窗）；没给就一个周期后。
		if !resetAt.IsZero() && resetAt.After(now) {
			row.NextDue = resetAt.Add(time.Minute)
		} else {
			row.NextDue = now.Add(jitter(r.interval))
		}
	case ResultTransient:
		row.Fails++
		if row.Fails >= r.maxFails {
			row.NextDue = now.Add(jitter(r.interval))
		} else {
			row.NextDue = now.Add(backoff(row.Fails, r.interval))
		}
	case ResultBusy, ResultDenied:
		row.Fails++
		row.NextDue = now.Add(jitter(r.interval))
	default:
		row.NextDue = now.Add(jitter(r.interval))
	}
	r.dirty = true
}

// backoff 第 n 次失败后的等待：2^n 分钟封顶 retryMaxDelay，且不超过一个周期。
func backoff(n int, interval time.Duration) time.Duration {
	d := time.Duration(1<<uint(min(n, 5))) * time.Minute
	if d > retryMaxDelay {
		d = retryMaxDelay
	}
	if d > interval {
		d = interval
	}
	return d
}

// jitter 给周期加 ±10% 抖动：同一批 target 不会永远在同一秒醒来。
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	permill := 100 // 10%
	delta := int64(d) * int64(rand.IntN(2*permill+1)-permill) / 1000
	return d + time.Duration(delta)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Snapshot 返回全部行的副本（面板展示用），按 next_due 升序。
func (r *Recorder) Snapshot() []Row {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Row, 0, len(r.rows))
	for _, row := range r.rows {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].NextDue.Equal(out[j].NextDue) {
			return out[i].NextDue.Before(out[j].NextDue)
		}
		if out[i].UID != out[j].UID {
			return out[i].UID < out[j].UID
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// Drop 删除一条线（账号删了 / 模型下架）。
func (r *Recorder) Drop(uid, model string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if _, ok := r.rows[key(uid, model)]; ok {
		delete(r.rows, key(uid, model))
		r.dirty = true
	}
	r.mu.Unlock()
}

// DropUID 删除某账号的全部线（账号被移除时调用）。
func (r *Recorder) DropUID(uid string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	for k, row := range r.rows {
		if row.UID == uid {
			delete(r.rows, k)
			r.dirty = true
		}
	}
	r.mu.Unlock()
}

func (r *Recorder) flusher() {
	defer close(r.done)
	t := time.NewTicker(flushDebounce)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			r.flush()
			return
		case <-t.C:
			r.flush()
		}
	}
}

func (r *Recorder) flush() {
	r.mu.Lock()
	if !r.dirty {
		r.mu.Unlock()
		return
	}
	rows := make([]Row, 0, len(r.rows))
	for _, row := range r.rows {
		rows = append(rows, *row)
	}
	r.dirty = false
	r.lastSave = r.clock()
	r.mu.Unlock()

	f := file{Version: 1, Saved: r.clock().Format(time.RFC3339), Rows: rows}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		log.Printf("WARN: [quotascan] 序列化失败: %v", err)
		return
	}
	// 原子替换：先写临时文件再 rename。半截文件会让下次启动丢掉全部进度。
	tmp := r.path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		log.Printf("WARN: [quotascan] 建目录失败: %v", err)
		return
	}
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("WARN: [quotascan] 写临时文件失败: %v", err)
		return
	}
	if err := os.Rename(tmp, r.path); err != nil {
		log.Printf("WARN: [quotascan] 落盘失败: %v", err)
	}
}

// Close 停止后台刷新并做最后一次落盘。
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() {
		close(r.stop)
		<-r.done
	})
}

// Describe 单行摘要（启动日志用）。
func (r *Recorder) Describe() string {
	if r == nil {
		return "未启用"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("%d 条线，周期 %v，每轮 %d 条，连续失败 %d 次推周期",
		len(r.rows), r.interval, r.batch, r.maxFails)
}
