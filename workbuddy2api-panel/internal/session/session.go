// Package session 会话粘性路由：同一会话（conversationId / metadata 键）尽量绑定同一账号。
//
// 设计参考 antigravityProxyGo internal/session（fast-path RLock / 双段分配 / TTL / 持久化），
// 但改为纯内存 + redisstore 异步镜像：
//   - 命中走 RLock 快查（绝大多数请求已绑定）；
//   - 未命中/失效走写锁 re-check 后分配，避免同 key 并发重复分配（TOCTOU 防护）；
//   - 分配优先"空闲账号"（未绑定任何会话的可用号）哈希，其次全池哈希（双段策略）；
//   - LastActive 滚动续期，TTL 过期由后台 GC 或快路径惰性过期清理；
//   - 每次绑定变更 fire-and-forget 镜像到 redisstore（防重启丢粘性）。
package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/jsonscan"
	"github.com/linguo2625469/workbuddy2api-panel/internal/redisstore"
)

// entry 单条会话绑定。
//
// uids 是**有序的候选列表**（MRU：最近成功服务过该会话的号在前），不是单值。
// 为什么不是单值：上游 prompt cache 按账号隔离，被降级的号只是「此刻不可用」
// （429 软冷却 600s / 在途占满 / 该模型被 6004 限额），冷却结束后它仍然握着这段
// 会话的前缀缓存。单值绑定 + 一刀切删除会让下一个请求按哈希落到一个从没见过
// 的号上，整段前缀 100% miss。保留历史后，降级只把该号后移（Demote），等它恢复
// 就能原地复用缓存。
//
// 列表长度受 Config.HistoryDepth 限制（默认 3；1 = 单值，与历史行为一致）。
type entry struct {
	uids       []string
	lastActive time.Time
}

// lead 返回列表首位的 uid（无绑定时空串）。单值语义的调用方（touch 的 CAS 校验、
// 观测日志）用它，避免到处写 uids[0]。
func (e entry) lead() string {
	if len(e.uids) == 0 {
		return ""
	}
	return e.uids[0]
}

// has 报告 uid 是否在候选列表内。
func (e entry) has(uid string) bool {
	for _, u := range e.uids {
		if u == uid {
			return true
		}
	}
	return false
}

// Config 路由依赖；Available 返回"可用账号"（healthy 且未占满在途）的有序 uid 列表，
// 由 pool.AvailableUIDs 提供。Store 可为 redisstore.Noop（纯内存）。
type Config struct {
	TTL        time.Duration
	GCInterval time.Duration
	// HistoryDepth 每个会话保留几个候选账号（MRU 列表长度）。<=0 用 DefaultHistoryDepth。
	HistoryDepth int
	// MaxMessages 超过该消息条数的请求不参与粘性绑定（0 = 不限，默认）。
	MaxMessages int
	Store       redisstore.Store
	Available   func() []string
	// AvailableForModel 按请求模型返回"在该模型上可用"的账号（healthy 且未占满在途，
	// 且未被该模型限流/限额）。nil 时回落 Available（无模型维度，行为与引入前一致）。
	//
	// 为什么粘性需要模型维度：绑定只记 uid，而同一个会话可能换模型。账号被 6004
	// 模型级限额后对**其他模型**仍可用（issue #31 豁免），此时若只按账号级可用性
	// 校验，会话会被钉在这个号上反复失败——正是"限额后换不动号"的观感来源。
	AvailableForModel func(model string) []string
	// IsAvailableForModel 单点校验（可选）：非 nil 时快路径只查绑定的那个 uid，
	// 不再为一次命中构建整池集合（bug #13）。为 nil 时退回 AvailableForModel 全集。
	IsAvailableForModel func(model, uid string) bool
}

// Router 会话粘性路由器。
// maxSessionEntries 内存里会话绑定表的硬上限（审查 P2 无界增长）。
//
// 键是客户端可控的（conversation_id / prompt_cache_key / 内容派生），一个脚本就能用
// 海量唯一键把这张表顶爆；TTL 到期才回收，期间内存与 /status 输出都跟着涨。超过上限时
// 按 lastActive 淘汰最旧的一批（TTL 内但更久没用过的先走）。
const maxSessionEntries = 20000

type Router struct {
	mu      sync.RWMutex
	entries map[string]entry
	cfg     Config
	stop    chan struct{}
	// stopped StopGC 之后置位（审查 S9）：关停顺序若错（先 StopGC 后仍有在途请求），
	// 表会继续被写但再没人回收 —— 无界增长且无人管。置位后 Resolve 退化为
	// 「不写表、只按可用池轮换」，Bind 变 no-op，语义与「没有粘性」一致。
	stopped bool
}

// New 构建路由器。若 cfg.Store 为 nil 则用 Noop（纯内存）；cfg.Available 为 nil 视为空池。
// TTL/GCInterval 非正取默认（30m / 5m）——main 从 config 解析后传入，这里兜底。
func New(cfg Config) *Router {
	if cfg.Store == nil {
		cfg.Store = redisstore.Noop{}
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 30 * time.Minute
	}
	if cfg.GCInterval <= 0 {
		cfg.GCInterval = 5 * time.Minute
	}
	if cfg.MaxMessages < 0 {
		cfg.MaxMessages = 0
	}
	if cfg.HistoryDepth <= 0 {
		cfg.HistoryDepth = DefaultHistoryDepth
	}
	return &Router{entries: map[string]entry{}, cfg: cfg}
}

// DefaultHistoryDepth 每个会话默认保留的候选账号数（MRU 列表长度）。
// 3 是经验值：够覆盖「当前号冷却中 + 一个已失败的号」的常见情形，又不至于让
// 池小的部署（2~3 个号）把所有号都当成"暖号"而失去降级意义。
const DefaultHistoryDepth = 3

// StartGC 启动后台 GC goroutine（幂等）。进程退出时调 StopGC。
//
// stop channel 必须在启 goroutine 前捕获到**局部变量**：goroutine 在 select 里
// 每轮重新求值 r.stop 是无锁读，而 StopGC 持写锁把它置 nil——既是数据竞争
// （-race 可复现），又会在读到 nil 后让该 case 永久阻塞（nil channel 永不就绪），
// 于是关停彻底失效：goroutine 再也不会退出，ticker 无限触发 gcOnce（goroutine
// 泄漏 + 关停后仍持续 GC）。捕获局部变量后，close(stop) 与 select 观测的是同一个
// channel，StopGC 一定能让 goroutine 退出。
func (r *Router) StartGC() {
	r.mu.Lock()
	if r.stop != nil {
		r.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	r.stop = stop
	r.mu.Unlock()

	go func() {
		t := time.NewTicker(r.cfg.GCInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				r.gcOnce(time.Now())
			}
		}
	}()
}

// StopGC 停止后台 GC（幂等）。
func (r *Router) StopGC() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	if r.stop != nil {
		close(r.stop)
		r.stop = nil
	}
}

// LoadFromStore 启动时从 redisstore 恢复绑定（内存覆盖本地，读操作仅此处发生）。
// 已有本地绑定被保留——Redis 仅为恢复备份，本地一旦建立即为权威。
func (r *Router) LoadFromStore() {
	binds := r.cfg.Store.LoadBinds()
	if len(binds) == 0 {
		return
	}
	now := time.Now()
	r.mu.Lock()
	loaded := 0
	for key, uid := range binds {
		if _, exists := r.entries[key]; exists {
			continue
		}
		r.entries[key] = entry{uids: []string{uid}, lastActive: now}
		r.trimLocked()
		loaded++
	}
	r.mu.Unlock()
	if loaded > 0 {
		log.Printf("[session] 从 Redis 恢复 %d 条粘性会话绑定", loaded)
	}
}

// Resolve 返回会话 key 应绑定的账号 uid，ok=false 表示当前无可用账号。
// 无模型维度（等价于 ResolveForModel(key, "")），保留给不关心模型的调用方。
func (r *Router) Resolve(key string) (string, bool) {
	return r.ResolveForModel(key, "")
}

// ResolveForModel 返回会话 key 在该模型上应绑定的账号 uid。
// 命中且账号在该模型可用 → 滚动 lastActive 并直接返回；否则（绑定号已冷却/占满/
// 被该模型限流）走重新分配。
//
// 为什么必须带模型：绑定只记 uid，同一个会话可能换模型；账号被 6004 模型级限额后
// 对其他模型仍可用（见 pool.healthyForModel 的 softRateModel 豁免）。若只按账号级
// 可用性校验，会话会被钉在一个"对当前模型不可用"的号上反复失败。
func (r *Router) ResolveForModel(key, model string) (string, bool) {
	now := time.Now()
	// 快路径用单点校验（bug #13）：命中时不必为整池建集合 + 排序。
	// 慢路径才需要全集，届时按需构建（避免"命中也要付全量扫描"的固定开销）。
	var available map[string]bool
	usable := func(uid string) bool {
		if r.cfg.IsAvailableForModel != nil {
			return r.cfg.IsAvailableForModel(model, uid)
		}
		if available == nil {
			available = r.availableSet(model)
		}
		return available[uid]
	}

	// ── Fast path: RLock 快查 ──────────────────────────────
	r.mu.RLock()
	e, found := r.entries[key]
	r.mu.RUnlock()
	if found && !expired(e, now, r.cfg.TTL) {
		if usable(e.lead()) {
			// 续期节流：滑动过期不需要毫秒精度，而每次 touch 都要拿写锁 + 一次
			// Redis 镜像写。此前每个命中请求都做一遍 —— 全池并发请求串行在同一把
			// 写锁上，还把异步写放大成「每请求一次」（review M5/H5）。
			if now.Sub(e.lastActive) >= minTouchInterval {
				r.touch(key, e.lead(), now)
			}
			return e.lead(), true
		}
		// 绑定号已冷却/占满 → 失效，落入慢路径重分配。
	}

	// ── Slow path: 写锁 re-check 后分配 ────────────────────
	//
	// 锁外先取可用集合（bug-07）：这是唯一需要 pool 锁的部分，绝不能放在会话写锁里。
	// 否则所有其他会话的命中 / Bind / Unbind（handler 每请求一次）都要等这次全池
	// 扫描 + 排序结束；而 pool.Flush（每 5s 持池写锁做磁盘 IO）一旦拿住池锁，
	// 整张会话表就跟着被堵在磁盘 IO 后面 —— 表现为面板上「偶发整秒卡顿」。
	uids := r.availableSlice(model)
	if len(uids) == 0 {
		return "", false
	}
	avail := make(map[string]bool, len(uids))
	for _, u := range uids {
		avail[u] = true
	}

	// bound 快照在**读锁**下构建（审查 S1）：此前这段遍历写在写锁里，表越大单次持锁
	// 越久，所有快路径的 RLock 都被排队 —— 新会话风暴时全站吞吐崩塌（注释当时只把
	// pool 的锁移出，漏了自身这层 O(N) 扫描）。读锁可与快路径并发；快照只是启发式
	// （用来挑「还没被占用的号」），略旧几微秒无妨。
	bound := r.snapshotBound(now)

	r.mu.Lock()
	// 待写的 Redis 镜像：**解锁后**才写（Store 是异步队列，持锁写会把所有请求
	// 串行在队列上）。用 defer 统一处理，每条 return 路径只登记 pending。
	var pendingKey, pendingLead string
	defer func() {
		r.mu.Unlock()
		if pendingKey != "" {
			r.cfg.Store.SetBind(pendingKey, pendingLead, r.cfg.TTL)
		}
	}()
	if r.stopped {
		// 已关停：不写表（否则无界增长且无人回收），按可用池做无状态轮换（审查 S9）。
		return uids[hashIndex(key, len(uids))], true
	}

	// re-check：并发同 key 可能已被其他 goroutine 分配好。
	// 锁内只读本地 avail，不再回头调 pool（bug-07）。
	if e2, found2 := r.entries[key]; found2 && !expired(e2, now, r.cfg.TTL) {
		// 按 MRU 顺序探测历史候选：首位不可用时，后面的号可能还握着这段会话的
		// 前缀缓存（只是刚才被软冷却/占满）。命中谁就把谁提到首位 —— 原首位留在
		// 列表里当 fallback，等它恢复后仍可原地复用缓存。
		hit := ""
		for _, uid := range e2.uids {
			if !avail[uid] {
				continue
			}
			hit = uid
			break
		}
		if hit != "" {
			promoted := promote(e2.uids, hit)
			r.entries[key] = entry{uids: promoted, lastActive: now}
			r.trimLocked()
			// ⚠️ 不在这里写 Redis 镜像：本函数用 defer Unlock，再手动 Unlock 会 double
			// unlock（`sync: unlock of unlocked mutex`，在 go test 里表现为整个包 hang）。
			// 镜像写延到函数返回后（见 ResolveForModel 的 defer）。
			pendingKey, pendingLead = key, promoted[0]
			return hit, true
		}
		// 不删 entries：老候选保留在列表尾部 —— 冷却结束后仍握着这段会话的前缀缓存，
		// 下次 MRU 探测能把它们重新提回首用（删掉等于永久丢掉，P0 回归）。
		// Redis 镜像仍要删：它指向此刻不可用的号，重启后不该被读回来（bug #10）。
		// 必须同时删 Redis 镜像（bug #10）：Unbind/gcOnce 都成对调了 DelBind，
		// 这一处漏了 —— 重启后 LoadFromStore 会把旧绑定读回来，会话又被钉到那个
		// 不可用的号上（表现为「重启后某会话持续 503 / 换不动号」），要等 TTL 到期。
		r.cfg.Store.DelBind(key)
	}

	// 双段策略：优先"空闲账号"（未被任何会话绑定的可用号），其次全池。
	// bound 已在上面的读锁里构建好（审查 S1）；过期绑定不计入占用（bug 9）。
	var idle []string
	for _, u := range uids {
		if !bound[u] {
			idle = append(idle, u)
		}
	}
	pool2 := idle
	if len(pool2) == 0 {
		pool2 = uids
	}
	uid := pool2[hashIndex(key, len(pool2))]

	prev, existed := r.entries[key]
	var next []string
	if existed {
		next = r.clampDepth(append([]string{uid}, prev.uids...))
	} else {
		next = []string{uid}
	}
	r.entries[key] = entry{uids: next, lastActive: now}
	r.trimLocked()
	if existed && prev.lead() != uid {
		r.cfg.Store.DelBind(key)
	}
	r.cfg.Store.SetBind(key, uid, r.cfg.TTL)
	return uid, true
}

// snapshotBound 在读锁下复制一份「当前被占用」的 uid 集合（审查 S1）。
// 过期绑定不算占用（bug 9）：过期条目要等 gcOnce（默认 5 分钟）或再次访问同一 key
// 才清，期间它把 uid 一直钉成「非空闲」，idle 集合被低估，第二段「全池哈希」被迫
// 提前生效 —— TTL 配大、号少时，新会话总是撞在同一批"看起来都被占着"的号上。
// 读路径只判断不删除，清理仍交给 gcOnce。
func (r *Router) snapshotBound(now time.Time) map[string]bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	bound := make(map[string]bool, len(r.entries))
	for _, v := range r.entries {
		if expired(v, now, r.cfg.TTL) {
			continue
		}
		for _, u := range v.uids {
			bound[u] = true
		}
	}
	return bound
}

// minTouchInterval 快路径滚动 lastActive 的最小间隔（滑动续期节流）。
const minTouchInterval = 5 * time.Second

// promote 把 uid 提到列表首位（已存在则去重后置顶）。
func promote(uids []string, uid string) []string {
	out := make([]string, 0, len(uids)+1)
	out = append(out, uid)
	for _, u := range uids {
		if u != uid {
			out = append(out, u)
		}
	}
	return out
}

// clampDepth 把候选列表截断到 HistoryDepth（超出部分是最久未用的号）。
func (r *Router) clampDepth(uids []string) []string {
	depth := r.cfg.HistoryDepth
	if depth <= 0 {
		depth = DefaultHistoryDepth
	}
	if len(uids) <= depth {
		return uids
	}
	return uids[:depth]
}

// touch 滚动 lastActive 并异步镜像（只在快路径命中时写最后一次）。
func (r *Router) touch(key, uid string, now time.Time) {
	r.mu.Lock()
	cur, ok := r.entries[key]
	if !ok || cur.lead() != uid {
		// 归属已变就别写回去（bug 8）：并发换号的时序是「A 快路径命中 uid1 →
		// B 因 uid1 失败轮转到 uid2 并 Bind → A 的续期迟到」，无条件覆盖会把会话
		// 钉回那个刚失败的号（连 Redis 绑定一起写错，重启后恢复的还是错绑定）。
		r.mu.Unlock()
		return
	}
	r.entries[key] = entry{uids: []string{uid}, lastActive: now}
	r.mu.Unlock()
	r.cfg.Store.SetBind(key, uid, r.cfg.TTL)
}

// Bind 显式把会话 key 绑定到 uid（幂等覆盖旧值），并异步镜像到 redisstore。
// 供"粘性跟随最终成功号"用：请求成功返回前，把会话重绑到实际成功的账号，让多轮对话下一跳稳定
// 收敛到"对该会话持续成功的号"（对齐 antigravity 语义）。空 key 直接返回（无会话则不绑）。
func (r *Router) Bind(key, uid string) {
	if key == "" || uid == "" {
		return
	}
	now := time.Now()
	r.mu.Lock()
	old, existed := r.entries[key]
	var uids []string
	switch {
	case existed && old.has(uid):
		uids = r.clampDepth(promote(old.uids, uid))
	case existed:
		uids = r.clampDepth(append([]string{uid}, old.uids...))
	default:
		uids = []string{uid}
	}
	r.entries[key] = entry{uids: uids, lastActive: now}
	r.mu.Unlock()
	// 节流镜像写（bug #9）：handler 每次 chat 成功都调本方法，而无条件 SetBind 会
	// 把 Redis 异步队列（1024 条 / 8 worker）打满 —— 丢的不只是绑定，
	// pool.SaveState 的快照也走同一个队列，会一起丢。touch 早有 minTouchInterval，
	// 这里对齐：绑定值没变且在窗口内就不重复镜像。
	if existed && old.lead() == uid && now.Sub(old.lastActive) < minTouchInterval {
		return
	}
	r.cfg.Store.SetBind(key, uid, r.cfg.TTL)
}

// Demote 把 uid 从候选列表里降到**末位**（账号级失败时调用）。
//
// 与 Unbind 的区别：Unbind 把整个会话解绑，下次重新哈希 —— 那是「内容/请求级失败」
// 的处置（换哪个号都一样）。账号级失败（冷却、限流、额度）只说明**这个号**不行，
// 会话本身没问题，把它降到末位、让下一个暖号顶上即可：既不丢前缀缓存，也不会因为
// 一次失败就把整条候选链丢掉重新哈希到冷号上。
func (r *Router) Demote(key, uid string) bool {
	if key == "" || uid == "" {
		return false
	}
	now := time.Now()
	r.mu.Lock()
	e, found := r.entries[key]
	if !found || !e.has(uid) {
		r.mu.Unlock()
		return found
	}
	if len(e.uids) <= 1 {
		e.lastActive = now
		r.entries[key] = e
		lead := e.lead()
		r.mu.Unlock()
		r.cfg.Store.SetBind(key, lead, r.cfg.TTL)
		return true
	}
	demoted := make([]string, 0, len(e.uids))
	for _, u := range e.uids {
		if u != uid {
			demoted = append(demoted, u)
		}
	}
	demoted = append(demoted, uid)
	r.entries[key] = entry{uids: demoted, lastActive: now}
	lead := demoted[0]
	// 新首位本身也不可用时不写镜像：否则 Redis 存着一个死号，下一个请求的 Resolve
	// 又把可用号提回首用再写一次，一个请求两次 SetBind，列表来回抖。
	mirror := true
	if r.cfg.Available != nil {
		avail := r.availableSet("")
		if !avail[lead] {
			mirror = false
		}
	}
	r.mu.Unlock()
	if mirror {
		r.cfg.Store.SetBind(key, lead, r.cfg.TTL)
	}
	return true
}

// Unbind 解除会话绑定（请求失败时调用，让该会话下次重新分配）。返回是否存在。
func (r *Router) Unbind(key string) bool {
	r.mu.Lock()
	_, found := r.entries[key]
	if found {
		delete(r.entries, key)
	}
	r.mu.Unlock()
	if found {
		r.cfg.Store.DelBind(key)
	}
	return found
}

// Count 返回当前绑定数（供 /status 观测）。
func (r *Router) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.entries)
}

// gcOnce 清理 TTL 过期的绑定，并镜像删除。
// trimLocked 超过 maxSessionEntries 时按 lastActive 淘汰最旧的一批（调用方持写锁）。
// 只删内存副本，不动 Store 里的持久绑定（那边有自己的 TTL，删了反而会让别的实例丢绑定）。
func (r *Router) trimLocked() {
	n := len(r.entries)
	if n <= maxSessionEntries {
		return
	}
	// 淘汰到 90% 水位：避免每插入一条都触发一次全表扫描。
	target := maxSessionEntries / 10 * 9
	type kv struct {
		key string
		at  time.Time
	}
	all := make([]kv, 0, n)
	for k, e := range r.entries {
		all = append(all, kv{k, e.lastActive})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	for i := 0; i < n-target; i++ {
		delete(r.entries, all[i].key)
	}
}

func (r *Router) gcOnce(now time.Time) int {
	r.mu.Lock()
	var expiredKeys []string
	for key, e := range r.entries {
		if now.Sub(e.lastActive) > r.cfg.TTL {
			expiredKeys = append(expiredKeys, key)
		}
	}
	for _, key := range expiredKeys {
		delete(r.entries, key)
	}
	r.mu.Unlock()
	for _, key := range expiredKeys {
		r.cfg.Store.DelBind(key)
	}
	return len(expiredKeys)
}

// availableSet 把 AvailableForModel(model) 的有序列表转集合（快路径命中校验用）。
func (r *Router) availableSet(model string) map[string]bool {
	uids := r.availableSlice(model)
	set := make(map[string]bool, len(uids))
	for _, u := range uids {
		set[u] = true
	}
	return set
}

// availableSlice 安全调用 AvailableForModel；未注入时回落 Available（nil 视空池）。
func (r *Router) availableSlice(model string) []string {
	if r.cfg.AvailableForModel != nil {
		return r.cfg.AvailableForModel(model)
	}
	if r.cfg.Available == nil {
		return nil
	}
	return r.cfg.Available()
}

func expired(e entry, now time.Time, ttl time.Duration) bool {
	return now.Sub(e.lastActive) > ttl
}

// hashIndex FNV-1a 哈希取模（antigravity 双段分配的稳定散列）。
func hashIndex(key string, n int) int {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h ^= uint32(key[i])
		h *= 16777619
	}
	return int(h % uint32(n))
}

// ExtractKey 从请求体提取会话键；按下列顺序依次尝试，找不到时回退到
// 内容派生的稳定键（见 deriveKey），仍为空则返回空串（绝不失败）。
//  1. metadata.conversation_id
//  2. metadata.conversationId
//  3. conversation_id
//  4. conversationId
//  5. prompt_cache_key（OpenAI 前缀缓存键，见下）
//  6. 派生键：system 提示词 + 首条用户消息的哈希（客户端不发会话 id 时的回退，
//     带 user_id 的请求不派生——见下方契约说明）
//
// 前 5 项均为 conversation 维度（对话级）。metadata.user_id 不再作为粘性键
// （P1-anti-monopoly 剔除）：user 维度粒度过粗——一个 user 的全部并行对话
// 会钉同一账号（粘性范围远大于上游 prompt cache 的对话级边界），且曾抢占顶层
// conversation_id 的优先级。剔除后发 user_id 的客户端回落加权轮换（与无标识
// 客户端同路径），旧 user_id 绑定靠 TTL 自然过期，键消失不产生脏绑定。
//
// issue #35：客户端实际发 camelCase 的 conversationId，此前只识别 snake_case，
// 导致粘性路由不命中、同对话轮转不同账号、上游上下文缓存 miss。现两种命名均识别，
// snake_case 优先级高于 camelCase（同值不同名命中同一对话时返回相同值，天然不混用）。
//
// 第 5 项 prompt_cache_key：pi-ai 驱动的客户端（dsh 等）把会话 ID 放在这个 OpenAI
// 前缀缓存字段里（而非 conversation_id），网关在 upstream 侧本就认它（见
// InjectPromptCacheKey 优先级 1：客户端自带则原值保留）。纳入识别后，这类客户端
// 无需改配置即可命中粘性。置于显式会话键之后、派生键之前，绝不抢占 conversation
// 维度的优先级。
//
// 派生键的 user_id 抑制（P1-anti-monopoly 契约在 fallback 路径的延伸）：body 携带
// metadata.user_id 或顶层 user_id 时**不派生**。ExtractKey 有意剔除 user_id 作粘性键
// （user 维度粒度过粗——一个 user 的全部并行对话会被钉到同一账号），若派生路径不设
// 此闸，只发 user_id 的请求会借内容哈希重新获得粘性，使该契约在 fallback 路径失效
// （上游 #169 同款回归修正）。这类客户端回落加权轮换。
// TooLongForStick 消息条数超过 max 的请求不参与粘性（max<=0 = 不限）。
//
// 超长会话本身前缀缓存价值低，而粘性会让它长期占住一个号。数不清（非法 body /
// 没有 messages 数组）时**不做判断**，保持原行为 —— 不要把一个畸形请求当成 0 条。
func TooLongForStick(body []byte, max int) bool {
	if max <= 0 {
		return false
	}
	n, ok := jsonscan.CountMessages(body, max)
	if !ok {
		return false
	}
	return n > max
}

func ExtractKey(body []byte) string {
	return ExtractKeyScoped(body, "")
}

// ExtractKeyScoped 与 ExtractKey 相同，但把**显式会话键**也按调用方命名空间隔离
// （审查 A5）：`conversation_id` / `conversationId` / `prompt_cache_key` 此前原值直接当
// 全局键，多租户/转售部署下任一客户端复用他人的 id 就能把受害者的会话钉到自己选的账号，
// 或者抢占键让受害者被钉到攻击者账号上；prompt cache 槽也会互相覆盖。
//
// caller 为空 = 不隔离（单租户/未配网关 key 的部署保持既有行为）。
func ExtractKeyScoped(body []byte, caller string) string {
	k := extractRawKey(body)
	if k == "" || caller == "" {
		return k
	}
	return caller + "\x00" + k
}

// SessionHeader 客户端声明的会话 ID 请求头（对齐上游 BuddyHub 的 X-BuddyHub-Session-ID）。
//
// 为什么需要它：内容派生键取 system + 首条 user，客户端（Hermes 等）压缩上下文后这两个
// 位置的内容都会被改写，派生键随之漂移 —— 压缩前后被分到不同账号，而上游 prompt cache
// 按账号隔离（cache_key 掺 uid），整段前缀直接 miss。显式声明的会话 ID 不随压缩变化，
// 是压缩前后仍是「同一会话」的唯一稳定来源。
const SessionHeader = "X-BuddyHub-Session-ID"

// headerKeyPrefix 头派生键的命名空间：与显式会话 id（原值）和内容派生键（"d-"）隔离，
// 避免客户端头值恰好长得像另一类键时被混用。
const headerKeyPrefix = "h-"

// ExtractKeyWithHeaderScoped 与 ExtractKeyScoped 相同，但优先采用客户端声明的会话头。
//
// 头非空即视为「客户端明确说这就是同一会话」，优先于 body 里的任何键与内容派生键
// （对齐上游：session_hint 非空时直接以它为会话键）。头值做 sha256 派生而不是原值入键：
// 客户端字符串长度/字符集不受控，直接进内存 map 与 Redis 键既无界也可能带分隔符；
// 派生后恒为定长 hex，且同一头值恒得同值。
//
// 与上游的差异：本仓保留 caller 作用域（ExtractKeyScoped 的既有不变量）—— 同一头值在
// 不同调用方之间不共用粘性键，否则多客户端复用同一个 SDK 默认值时会互相抢号。
// 空 body 也认头：纯工具续写/无 messages 的请求仍要保持会话。
func ExtractKeyWithHeaderScoped(body []byte, sessionID, caller string) string {
	if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
		sum := sha256.Sum256([]byte(sessionID))
		k := headerKeyPrefix + hex.EncodeToString(sum[:16])
		if caller == "" {
			return k
		}
		return caller + "\x00" + k
	}
	return ExtractKeyScoped(body, caller)
}

// extractRawKey 原有的取值逻辑（不动优先级）。
func extractRawKey(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return ""
	}
	if meta, ok := obj["metadata"].(map[string]any); ok {
		if v := strOrEmpty(meta["conversation_id"]); v != "" {
			return v
		}
		if v := strOrEmpty(meta["conversationId"]); v != "" {
			return v
		}
	}
	if v := strOrEmpty(obj["conversation_id"]); v != "" {
		return v
	}
	if v := strOrEmpty(obj["conversationId"]); v != "" {
		return v
	}
	// 5. prompt_cache_key：OpenAI 系的会话级前缀缓存键，语义就是"同一会话复用同一
	//    前缀"，与粘性诉求同源。放显式会话键之后、派生键之前，不抢占优先级。
	if v := strOrEmpty(obj["prompt_cache_key"]); v != "" {
		return v
	}
	// 派生回退闸：带 user 维度标识的请求不派生（契约见上）。
	if hasUserIDKey(obj) {
		return ""
	}
	return deriveKey(obj)
}

// hasUserIDKey 报告已解析 body 是否携带 user 维度标识（metadata.user_id 或顶层
// user_id，非空字符串才算）。只用于派生回退闸（ExtractKey）；解析失败按无处理。
func hasUserIDKey(obj map[string]any) bool {
	if meta, ok := obj["metadata"].(map[string]any); ok {
		if strOrEmpty(meta["user_id"]) != "" {
			return true
		}
	}
	return strOrEmpty(obj["user_id"]) != ""
}

// derivedKeyPrefix 派生键前缀，与显式会话 id 的命名空间隔离：
// 即便客户端恰好传了形如 "d-<hex>" 的显式 id 也不至于与派生键混淆（显式 id 优先返回）。
const derivedKeyPrefix = "d-"

// IsDerivedKey 报告 key 是不是 DeriveCacheKey（内部 deriveKey）产出的内容派生键（d- 前缀）。
// 归档的对话归集要标来源：派生键是网关按内容推测的，不能和客户端声明的会话键混成
// 一类 —— 同一句开场白开两个对话会被并成一笔，面板得能看出这一点。
func IsDerivedKey(key string) bool {
	return strings.HasPrefix(key, derivedKeyPrefix)
}

// DeriveCacheKey 仅供 prompt_cache_key / X-Conversation-ID 的会话段使用：与
// ExtractKey 的第 6 项同源（system + 首条 user 的哈希），但**不设 user_id 闸**。
//
// 为什么需要它：ExtractKey 对带 user_id 的请求返回空串，那是「不把 user 钉到某个账号」
// 的契约（user 维度太粗）；但空串会让 prompt_cache_key 退化成**每账号一个常量槽**
// （buildCacheKey(uid, "")），同一账号上所有对话互相覆盖前缀缓存——交错对话时每个
// 切换点都是一次大前缀全 miss（实测上报：glm-5.3 120k 上下文周期性命中 0.2%）。
// 缓存槽按对话隔离与账号绑定是两件事：本函数只影响前者，粘性绑定仍看 ExtractKey。
func DeriveCacheKey(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return ""
	}
	return deriveKey(obj)
}

// deriveKey 从消息内容派生稳定会话键：SHA-256(system 文本 + 首条 user 文本) 前 16 字节。
//
// 为什么用「system + 首条 user」而不是全部消息：
//   - 多轮对话里历史消息每轮追加，全量哈希会每轮变化 → 粘性完全失效；
//   - system 与首条 user 在一次对话中恒定，足以区分不同对话；
//   - 同一会话多轮请求 → 同一键 → 稳定粘住同一账号（上游 prompt 缓存命中）。
//
// 取不到用户文本（纯图片等）时返回空串：不粘性，退回普通轮换（安全降级）。
func deriveKey(obj map[string]any) string {
	msgs, ok := obj["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return ""
	}
	systemText, firstUserText := "", ""
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			continue
		}
		text := messageText(msg["content"])
		switch strOrEmpty(msg["role"]) {
		case "system", "developer":
			if systemText == "" {
				systemText = text
			}
		case "user":
			if firstUserText == "" {
				// 首条 user 用内容签名（ids.go contentSignature）而非纯文本提取：
				// 纯图片轮（无 text part）在 messageText 下恒空串 → 派生键失效
				//（首图会话的粘性盲区）；签名口径下图片 part 以 [type:摘要] 入键。
				firstUserText = userContentSignature(msg["content"])
			}
		}
		if firstUserText != "" && systemText != "" {
			break // 都已拿到：停止遍历长历史
		}
	}
	if firstUserText == "" {
		return "" // 无用户消息：无从归属会话
	}
	// 掺入调用方（user_id）：键只由 system + 首条 user 决定时，不同下游用户的开场白
	// 相同就会撞同一个键、被钉到同一个账号（#234）。掺入后不同用户不再合并，同一用户
	// 的同一段对话仍然稳定 —— 这是把维度**加细**，不是退回「user 一维」。
	sum := sha256.Sum256([]byte(callerIDOf(obj) + "\x00" + systemText + "\x00" + firstUserText))
	return derivedKeyPrefix + hex.EncodeToString(sum[:16])
}

// callerIDOf 请求侧能拿到的「谁在发」：metadata.user_id 优先，其次顶层 user_id。
// 都没有返回空串（键与掺入前一致，老客户端零回归）。
func callerIDOf(obj map[string]any) string {
	if meta, ok := obj["metadata"].(map[string]any); ok {
		if v := strOrEmpty(meta["user_id"]); v != "" {
			return v
		}
	}
	return strOrEmpty(obj["user_id"])
}

// userContentSignature 把已解析的 content（any）转回 RawMessage 后取**会话级稳定**
// 签名，供 deriveKey（粘性键）专用。与 TurnKey 的 contentSignature（全文摘）不同：
// 文本 part 照常拼接；非文本 part 只入 "[type]" 占位**不入内容摘要**——同一逻辑
// 图片的 URL 逐轮变化（签名 URL/重编码 base64）是真实场景，内容摘要入键会让
// 派生键随轮漂移、粘性名存实亡（fork 既有契约：image url changes must not
// break derived key stability）。占位仍能区分"有无图片/图片数量"，纯图片首条
// 消息（无 text part）由此可派生非空键（首图会话粘性盲区修复，对齐上游 G1
// 的目标语义而保留 fork 的稳定性口径）。marshal 失败按无内容处理（不伪造）。
func userContentSignature(content any) string {
	raw, err := json.Marshal(content)
	if err != nil {
		return ""
	}
	st := strings.TrimSpace(string(raw))
	if st == "" || st == "null" {
		return ""
	}
	if st[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) != nil {
			return ""
		}
		return str
	}
	if st[0] != '[' {
		return ""
	}
	var parts []json.RawMessage
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	hasNonText := false
	for _, pr := range parts {
		var p struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(pr, &p) != nil {
			return ""
		}
		if p.Type == "" || p.Type == "text" {
			b.WriteString(p.Text)
			continue
		}
		hasNonText = true
		b.WriteString("\n[" + p.Type + "]\n")
	}
	out := b.String()
	if !hasNonText {
		return out
	}
	return strings.TrimSpace(out)
}

// messageText 提取消息 content 的文本表示。
// 兼容：字符串 / [{type:"text",text:"..."}] 数组（OpenAI 多模态）；其他类型取空。
func messageText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		var sb strings.Builder
		for _, part := range v {
			if p, ok := part.(map[string]any); ok {
				sb.WriteString(strOrEmpty(p["text"]))
			}
		}
		return sb.String()
	}
	return ""
}

// strOrEmpty 把 JSON 字符串字段安全转 string（非字符串类型返回空）。
func strOrEmpty(v any) string {
	s, _ := v.(string)
	return s
}
