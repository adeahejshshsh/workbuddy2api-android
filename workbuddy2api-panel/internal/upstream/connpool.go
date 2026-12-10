// connpool.go 按「账号凭据」隔离出站连接池。
//
// 为什么需要它：Go 的 *http.Transport 按 (scheme, host, port, proxy) 复用空闲
// 连接。面上看是效率优化，实际是个身份泄漏面——同一个上游主机下，账号 A 用完
// 的连接会被账号 B 捡走，于是一条 TCP/TLS 连接上先后出现两个不同的
// Authorization。本项目其余部分都在做「每账号一台设备」的指纹复刻（TLS 指纹、
// 头序、头集合），连接层如果共池，前面那些工作等于白做。
//
// 做法：在 Transport 这一维上按凭据分实例。选它而不是自定义 RoundTripper，
// 是因为 Transport 内部已经按 (scheme,host,port,proxy) 建了 connectMethodKey，
// 我们只需再切一刀；而 RoundTripper 分流要多一层热路径查表，且会打破
// SetDNSDialer / SetTLSFingerprint / proxypool 对 Transport.(*http.Transport)
// 的断言（它们要原地改写拨号闭包）。
//
// 凭据口径取 sha256(realm \x00 UID)，在 do() 里从 *auth.Auth 算，**不读请求头**：
//   - 沙箱 token 请求（webagent）与账号 AT 请求同 UID → 同一键，不拆分；
//   - AT 轮换不影响键，避免刷新后白白重建连接；
//   - a == nil（登录前、匿名探活）→ 空键，回落基座 Transport，行为与改动前一致。
//
// 开关 conn_pool_per_credential=false 时全部走基座，等价于改动前。
package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// credKey 返回账号的连接池键：sha256(realm \x00 uid) 的前 16 个 hex 字符。
//
// 用 UID 而不是 access token：AT 会轮换（每次 refresh 都换），拿 AT 当键等于每次
// 刷新都弃掉一整池已经建好的连接；沙箱 token 更是每次会话都不同，会把同一个号
// 拆成多个池。
//
// UID 为空时（历史扁平账号文件）退化为空串——回落基座单池。这是刻意的：宁可
// 退回改动前的行为，也不要用一个不稳定的键把连接池打散成碎片。
func credKey(a *auth.Auth) string {
	if a == nil {
		return ""
	}
	uid := a.UID
	if uid == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(a.Realm() + "\x00" + uid))
	return hex.EncodeToString(sum[:8])
}

// credPoolEntry 一个凭据对应的 Transport 与其最近使用时刻（供 LRU/超龄淘汰）。
type credPoolEntry struct {
	tr   *http.Transport
	used time.Time
}

// credPools 按凭据键管理 Transport 实例。
//
// base 是基座 Transport（Client.HTTP 原来那个），键为空或功能关闭时直接用它。
// 派生池由 base.Clone() 得到：Clone 会复制 DialContext / DialTLSContext /
// MaxIdleConns 等全部配置，后续 SetDNSDialer / SetTLSFingerprint 改基座后调用
// closeAll() 让池按新配置重建。
type credPools struct {
	mu      sync.Mutex
	base    *http.Transport
	entries map[string]*credPoolEntry
	enabled bool
	max     int           // 0 = 不限；超限按最久未用淘汰
	idle    time.Duration // 池级空转淘汰；0 = 不淘汰（连接本身仍由 IdleConnTimeout 回收）
}

// 派生池的空闲预算（见 transport() 里的说明）。
const (
	derivedMaxIdleConns   = 4
	derivedMaxIdlePerHost = 2
)

func newCredPools(base *http.Transport) *credPools {
	return &credPools{base: base, entries: map[string]*credPoolEntry{}, enabled: true}
}

// SetEnabled 热切换开关。关闭时清空并回收全部派生池（在途请求不受影响——
// CloseIdleConnections 只关空闲连接）。
func (p *credPools) SetEnabled(on bool) {
	p.mu.Lock()
	if p.enabled == on {
		p.mu.Unlock()
		return
	}
	p.enabled = on
	old := p.entries
	p.entries = map[string]*credPoolEntry{}
	p.mu.Unlock()
	for _, e := range old {
		e.tr.CloseIdleConnections()
	}
}

// SetLimits 热改容量与空转淘汰阈值。
// 改上限后立刻按新值裁剪：否则把 512 调到 64 时，已有的 512 个池会一直留到
// 下次有新账号出现才被淘汰（面板上改了但看不出效果）。
func (p *credPools) SetLimits(max int, idle time.Duration) {
	p.mu.Lock()
	p.max, p.idle = max, idle
	p.mu.Unlock()
	p.evict()
}

// SetBase 换基座（SetDNSDialer / SetTLSFingerprint 改完拨号闭包后调用）并丢弃
// 全部派生池——旧池仍指着旧拨号器，留着就等于配置没生效。
func (p *credPools) SetBase(base *http.Transport) {
	p.mu.Lock()
	p.base = base
	old := p.entries
	p.entries = map[string]*credPoolEntry{}
	p.mu.Unlock()
	for _, e := range old {
		e.tr.CloseIdleConnections()
	}
}

// transport 返回 key 对应的 Transport。key 为空或功能关闭时返回基座。
func (p *credPools) transport(key string) *http.Transport {
	if key == "" {
		return p.base
	}
	now := time.Now()
	p.mu.Lock()
	if !p.enabled {
		base := p.base
		p.mu.Unlock()
		return base
	}
	if e := p.entries[key]; e != nil {
		e.used = now
		tr := e.tr
		p.mu.Unlock()
		return tr
	}
	tr := p.base.Clone()
	// 派生池继承基座的 100/20 空闲预算，N 个账号就会放大 N 倍（容器 nofile 常是
	// 1024，而本网关照例跑几百上千号）。单账号并发聊天的真实需求是 1~2 条，
	// 按账号压到 4/2：够并发，又不至于把 fd 吃光。
	tr.MaxIdleConns = derivedMaxIdleConns
	tr.MaxIdleConnsPerHost = derivedMaxIdlePerHost
	p.entries[key] = &credPoolEntry{tr: tr, used: now}
	p.mu.Unlock()
	// 建完再做淘汰：新键刚放进去，不能被自己挤掉。
	p.evict()
	return tr
}

// evictLocked 按容量与超龄淘汰派生池。只关空闲连接，在途请求继续跑完。
// evict 按容量与超龄淘汰派生池（内部自行加锁；调用方不要持锁进来）。
func (p *credPools) evict() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	var victims []*http.Transport
	if p.idle > 0 {
		for k, e := range p.entries {
			if now.Sub(e.used) > p.idle {
				victims = append(victims, e.tr)
				delete(p.entries, k)
			}
		}
	}
	if p.max > 0 && len(p.entries) > p.max {
		// 按 used 升序挑最久未用的，多退少补。
		for len(p.entries) > p.max {
			var oldestKey string
			var oldest time.Time
			for k, e := range p.entries {
				if oldestKey == "" || e.used.Before(oldest) {
					oldestKey, oldest = k, e.used
				}
			}
			if e := p.entries[oldestKey]; e != nil {
				victims = append(victims, e.tr)
				delete(p.entries, oldestKey)
			}
		}
	}
	for _, tr := range victims {
		tr.CloseIdleConnections()
	}
}

// closeAll 丢弃全部派生池（DNS/TLS 配置变更、开关关闭时用）。
func (p *credPools) closeAll() {
	p.mu.Lock()
	old := p.entries
	p.entries = map[string]*credPoolEntry{}
	p.mu.Unlock()
	for _, e := range old {
		e.tr.CloseIdleConnections()
	}
}

// closeKey 只回收一个凭据的池（请求失败时用，别清别人的）。
func (p *credPools) closeKey(key string) {
	if key == "" {
		return
	}
	p.mu.Lock()
	e := p.entries[key]
	if e != nil {
		delete(p.entries, key)
	}
	p.mu.Unlock()
	if e != nil {
		e.tr.CloseIdleConnections()
	}
}

// baseTransport 读基座（transport()/SetBase 可能并发改它，故统一走锁内读）。
func (p *credPools) baseTransport() *http.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.base
}

// size 返回当前派生池数量（供 /status 与测试断言）。
func (p *credPools) size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// clientFor 复制 client 并换上该账号专属的 Transport。
//
// 复制而不是改原 client：client 是全局共享的，改它的 Transport 会让所有并发
// 请求都跟着变。*http.Client 的复制成本只有几个指针，热路径上可以接受。
func (c *Client) clientFor(base *http.Client, a *auth.Auth) *http.Client {
	if c.connPools == nil || base == nil {
		return base
	}
	tr := c.connPools.transport(credKey(a))
	if tr == nil || tr == c.connPools.base {
		return base
	}
	cp := *base
	cp.Transport = tr
	return &cp
}

// CloseIdleFor 回收某账号的空闲连接（该账号失败后别牵连其他账号）。
func (c *Client) CloseIdleFor(a *auth.Auth) {
	if c.connPools == nil {
		return
	}
	c.connPools.closeKey(credKey(a))
}

// Configure 应用连接池配置（热生效，main 每次配置重载时调用）。
//
// enabled=false 时立即丢弃全部派生池并回落基座单池——这是回退开关，
// 必须真的清干净，否则已经建好的池会继续隔离（看着没生效）。
func (c *Client) ConfigureConnPool(enabled bool, maxIdentities int, idleSeconds int) {
	if c.connPools == nil {
		return
	}
	c.connPools.SetEnabled(enabled)
	c.connPools.SetLimits(maxIdentities, time.Duration(idleSeconds)*time.Second)
}

// ConnPoolSize 返回当前派生池数量（供 /status 与测试）。
func (c *Client) ConnPoolSize() int {
	if c.connPools == nil {
		return 0
	}
	return c.connPools.size()
}
