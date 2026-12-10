package panel

// quotascan.go 主动配额扫描的面板侧：只读快照 + 手动触发一轮。
//
// 两个端点都不改扫描策略（周期/开关在配置文件），只做「看得见」与「点一下」。
// 手动触发走后台 goroutine：一次扫描可能覆盖几百条配额线，同步做完会把 HTTP
// 请求挂住；前端改为轮询快照看进度。
//
// 并发口径：running 只用来防重复点击，不强求互斥——两个 goroutine 同时扫
// 同一批线只会多打几次上游，不会写坏状态（状态机每行独立）。

import (
	"net/http"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/quotascan"
)

// quotaScanRunState 手动触发的运行态（不持久化）。
type quotaScanRunState struct {
	mu      sync.Mutex
	running bool
	since   time.Time
	last    time.Time // 上次结束时刻
	sent    int       // 上轮发出的探针数
}

func (s *quotaScanRunState) tryStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return false
	}
	s.running = true
	s.since = time.Now()
	return true
}

func (s *quotaScanRunState) finish(sent int) {
	s.mu.Lock()
	s.running = false
	s.sent = sent
	s.last = time.Now()
	s.mu.Unlock()
}

func (s *quotaScanRunState) snapshot() (running bool, since, last time.Time, sent int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running, s.since, s.last, s.sent
}

// quotaScan 快照端点。
//
// 同时带出「能不能手动触发」：功能关着的时候前端要显示「未启用」而不是一个
// 点了没反应的按钮。Snapshot 为 nil 时 rows 返回空数组（不是 null），前端不用判空。
func (p *Panel) quotaScan(w http.ResponseWriter, r *http.Request) {
	running, since, last, sent := p.qsRun.snapshot()
	resp := map[string]any{
		"enabled":  p.cfg.QuotaScanEnabled != nil && p.cfg.QuotaScanEnabled(),
		"running":  running,
		"interval": p.cfg.QuotaScanIntervalMinutes,
		"batch":    p.cfg.QuotaScanBatch,
		"last_run": last,
		"last_sent": sent,
		"rows":     []quotascan.Row{},
	}
	if running {
		resp["started_at"] = since
	}
	if p.cfg.QuotaScan != nil {
		rows := p.cfg.QuotaScan.Snapshot()
		if rows == nil {
			rows = []quotascan.Row{}
		}
		resp["rows"] = rows
	}
	writeJSON(w, http.StatusOK, resp)
}

// quotaScanRun 手动触发一轮扫描。
//
// 202 + 立刻返回：扫描本身可能要几十秒到几分钟，挂住请求只会让浏览器超时。
// 前端收到 202 后轮询 quotaScan 看 running/sent 变化。
// 已在跑时返回 409，让前端把按钮置灰而不是排队堆请求。
func (p *Panel) quotaScanRun(w http.ResponseWriter, r *http.Request) {
	if p.cfg.QuotaScan == nil || p.cfg.RunQuotaScan == nil {
		writeErr(w, http.StatusNotImplemented, "quota scan not enabled")
		return
	}
	if !p.qsRun.tryStart() {
		writeErr(w, http.StatusConflict, "quota scan already running")
		return
	}
	go func() {
		n := p.cfg.RunQuotaScan()
		p.qsRun.finish(n)
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true})
}
