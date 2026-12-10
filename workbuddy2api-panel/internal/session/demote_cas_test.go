package session

import (
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/redisstore"
)

// 本文件覆盖 codex review 提出的并发/边界缺口：
//   - Demote 的 lead-CAS（迟到的失败信号不得降级刚成功的号）
//   - 候选全不可用时不得清空历史（P0）
//   - HistoryDepth 中途改变不 panic / 不越界

// newAvailRouter 构造一个"三个号都可用"的路由器（本文件的多数用例只要稳定池）。
func newAvailRouter() *Router {
	return New(Config{
		TTL:       time.Minute,
		Store:     redisstore.Noop{},
		Available: func() []string { return []string{"a1", "a2", "a3"} },
	})
}

// newAvailRouterDepth 同上但可指定 HistoryDepth。
func newAvailRouterDepth(depth int) *Router {
	return New(Config{
		TTL:          time.Minute,
		Store:        redisstore.Noop{},
		Available:    func() []string { return []string{"a1", "a2", "a3"} },
		HistoryDepth: depth,
	})
}

// TestDemoteIsLeadCAS 迟到的 Demote 不得移动已经换主的绑定。
//
// 时序：R1 解析到 a2 → 失败（准备 Demote(a2)）→ 与此同时 R2 在同一 key 上
// 成功并 Bind(a1)，a1 成为 lead → R1 的 Demote(a2) 才落地。
// 若无 CAS，a2 会被移到队尾，a1 反而可能被挤走，下一轮领到冷号。
func TestDemoteIsLeadCAS(t *testing.T) {
	r := newAvailRouter()
	r.Bind("k", "a2")
	r.Bind("k", "a1") // 并发成功路径把 a1 提到首位：列表 [a1 a2]

	if got := r.entriesOf("k"); len(got) != 2 || got[0] != "a1" {
		t.Fatalf("前置不符：期望 [a1 a2], got %v", got)
	}

	// 迟到的失败信号：a2 早已不是 lead，Demote 必须无操作。
	r.Demote("k", "a2")

	got := r.entriesOf("k")
	if len(got) != 2 || got[0] != "a1" || got[1] != "a2" {
		t.Fatalf("非 lead 的迟到 Demote 不得改变顺序, got %v", got)
	}
}

// TestDemoteLeadStillWorks 确认 CAS 没有把正常路径也挡掉。
func TestDemoteLeadStillWorks(t *testing.T) {
	r := newAvailRouter()
	r.Bind("k", "a2")
	r.Bind("k", "a1")

	r.Demote("k", "a1") // a1 是 lead → 应后移

	got := r.entriesOf("k")
	if len(got) != 2 || got[0] != "a2" || got[1] != "a1" {
		t.Fatalf("lead 被降级后应后移, got %v", got)
	}
}

// TestDemoteUnknownUIDIsNoop 降级一个不在列表里的 uid 不得改动任何东西。
func TestDemoteUnknownUIDIsNoop(t *testing.T) {
	r := newAvailRouter()
	r.Bind("k", "a1")
	before := r.entriesOf("k")

	r.Demote("k", "zzz") // 从未服务过本会话

	after := r.entriesOf("k")
	if len(after) != len(before) || after[0] != before[0] {
		t.Fatalf("未知 uid 的 Demote 应无操作, before=%v after=%v", before, after)
	}
}

// TestAllCandidatesUnavailableKeepsHistory P0：全部候选此刻不可用时
// 必须重新分配一个新号，但**不能**把老候选从列表里删掉。
func TestAllCandidatesUnavailableKeepsHistory(t *testing.T) {
	av := &mutableAvail{uids: []string{"a1", "a2", "a3"}}
	r := New(Config{TTL: time.Minute, Store: redisstore.Noop{}, Available: av.fn})
	r.Bind("k", "a2")
	r.Bind("k", "a1") // 列表 [a1 a2]

	// 只剩 a9 可用：老候选全部"此刻不可用"。
	av.set("a9")
	uid, ok := r.ResolveForModel("k", "")
	if !ok {
		t.Fatal("应能分配到新号 a9")
	}
	if uid != "a9" {
		t.Fatalf("应选中唯一可用的 a9, got %q", uid)
	}

	got := r.entriesOf("k")
	if len(got) < 2 {
		t.Fatalf("历史候选被清空了（P0 回归）, got %v", got)
	}
	if got[0] != "a9" {
		t.Fatalf("新号应置于首位, got %v", got)
	}
	// a1/a2 必须还在，只是排到了后面。
	seen := map[string]bool{}
	for _, u := range got {
		seen[u] = true
	}
	for _, want := range []string{"a1", "a2"} {
		if !seen[want] {
			t.Fatalf("暖号 %s 不应被删除, got %v", want, got)
		}
	}
}

// TestHistoryDepthShrinkDoesNotPanic 运行期把深度调小不得 panic。
func TestHistoryDepthShrinkDoesNotPanic(t *testing.T) {
	r := newAvailRouterDepth(5)
	r.Bind("k", "a1")
	r.Bind("k", "a2")
	r.Bind("k", "a3")
	if n := len(r.entriesOf("k")); n != 3 {
		t.Fatalf("depth=5 时应保留 3 个候选, got %d", n)
	}

	r.cfg.HistoryDepth = 1 // 热改小
	r.Bind("k", "a1")      // 触发 clampDepth

	if n := len(r.entriesOf("k")); n != 1 {
		t.Fatalf("depth 调为 1 后应截断为单值, got %d", n)
	}
}

// entriesOf 返回某会话的候选列表快照（测试用；上游定义在 session_test.go）。
func (r *Router) entriesOf(key string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[key]
	if !ok {
		return nil
	}
	out := make([]string, len(e.uids))
	copy(out, e.uids)
	return out
}

// mutableAvail 可在测试中途改 avail 集合的桩（上游定义在 warm_history_test.go）。
type mutableAvail struct {
	mu   sync.Mutex
	uids []string
}

func (m *mutableAvail) fn() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.uids))
	copy(out, m.uids)
	return out
}

func (m *mutableAvail) set(uids ...string) {
	m.mu.Lock()
	m.uids = append([]string(nil), uids...)
	m.mu.Unlock()
}
