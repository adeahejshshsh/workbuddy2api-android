package session

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/redisstore"
)

// 本文件覆盖「暖号历史」相关语义：MRU 列表、Demote、深度截断、以及
// HistoryDepth=1 时退回单值绑定（与引入本特性之前的行为一致）。

// routerWithDepth 构造带 HistoryDepth 的路由器。
func routerWithDepth(store redisstore.Store, avail []string, ttl time.Duration, depth int) *Router {
	return New(Config{
		TTL:          ttl,
		Store:        store,
		Available:    func() []string { return avail },
		HistoryDepth: depth,
	})
}

// mutableAvail 可在测试中随时改变"哪些号可用"的可用性闭包。
type mutableAvail struct {
	uids []string
}

func (m *mutableAvail) fn() []string { return append([]string(nil), m.uids...) }
func (m *mutableAvail) set(u ...string) {
	m.uids = append([]string(nil), u...)
}

// entriesOf 读取某 key 的候选列表（包内断言用）。
func (r *Router) entriesOf(key string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[key]
	if !ok {
		return nil
	}
	return append([]string(nil), e.uids...)
}

// TestDemoteKeepsCandidateAndFallsBack 验证核心诉求：
// 绑定号被降级后仍留在列表里；等它恢复可用时，会话能原地回到它（缓存复用）。
func TestDemoteKeepsCandidateAndFallsBack(t *testing.T) {
	av := &mutableAvail{uids: []string{"a1", "a2"}}
	r := New(Config{
		TTL:       time.Minute,
		Store:     redisstore.Noop{},
		Available: av.fn,
	})

	// 初始：a1 被选中（池里两个号，谁在前取决于哈希，先直接 Bind 定死）。
	r.Bind("conv", "a1")
	if got := r.entriesOf("conv"); len(got) != 1 || got[0] != "a1" {
		t.Fatalf("初始绑定应为 [a1], got %v", got)
	}

	// 模拟 handler 的失败路径：a1 此刻不可用 → Demote。
	// 注意 Demote 只在列表有多个候选时才真正后移，所以先让 a2 进列表。
	r.Bind("conv", "a2") // 模拟"粘性跟随"到 a2（列表变 [a2 a1]）
	if got := r.entriesOf("conv"); len(got) != 2 || got[0] != "a2" || got[1] != "a1" {
		t.Fatalf("Bind 新号应置于首位并保留旧候选, got %v", got)
	}

	// a2 此刻不可用，Demote(a2) → 列表 [a1 a2]，a2 没被删。
	r.Demote("conv", "a2")
	got := r.entriesOf("conv")
	if len(got) != 2 || got[0] != "a1" || got[1] != "a2" {
		t.Fatalf("Demote 后应为 [a1 a2]（保留暖号）, got %v", got)
	}

	// a2 恢复可用后，Resolve 应当能重新选中它（说明它没被丢弃）。
	av.set("a2") // 只有 a2 可用
	uid, ok := r.ResolveForModel("conv", "")
	if !ok || uid != "a2" {
		t.Fatalf("a2 恢复后应能命中, got %q ok=%v", uid, ok)
	}
	if got := r.entriesOf("conv"); got[0] != "a2" {
		t.Fatalf("命中后 a2 应回到首位, got %v", got)
	}
}

// TestDemoteSingleCandidateKeepsBinding 唯一候选降级时不得删除绑定。
func TestDemoteSingleCandidateKeepsBinding(t *testing.T) {
	r := routerWithDepth(redisstore.Noop{}, []string{"a1"}, time.Minute, 3)
	r.Bind("conv", "a1")
	if kept := r.Demote("conv", "a1"); !kept {
		t.Fatal("唯一候选降级后应仍保留绑定")
	}
	got := r.entriesOf("conv")
	if len(got) != 1 || got[0] != "a1" {
		t.Fatalf("唯一候选不应被删除, got %v", got)
	}
}

// TestHistoryDepthClamp 候选列表长度受 HistoryDepth 限制。
func TestHistoryDepthClamp(t *testing.T) {
	r := routerWithDepth(redisstore.Noop{}, []string{"a1", "a2", "a3", "a4"}, time.Minute, 2)
	for _, u := range []string{"a1", "a2", "a3", "a4"} {
		r.Bind("conv", u)
	}
	got := r.entriesOf("conv")
	if len(got) != 2 {
		t.Fatalf("HistoryDepth=2 时列表长度应为 2, got %v", got)
	}
	if got[0] != "a4" {
		t.Fatalf("最近绑定的号应在首位, got %v", got)
	}
}

// TestHistoryDepthOneIsLegacyBehavior HistoryDepth=1 必须退回单值绑定。
func TestHistoryDepthOneIsLegacyBehavior(t *testing.T) {
	r := routerWithDepth(redisstore.Noop{}, []string{"a1", "a2"}, time.Minute, 1)
	r.Bind("conv", "a1")
	r.Bind("conv", "a2")
	got := r.entriesOf("conv")
	if len(got) != 1 || got[0] != "a2" {
		t.Fatalf("HistoryDepth=1 应为单值绑定, got %v", got)
	}
	// 降级唯一候选：保持原样（不能变成空绑定）。
	r.Demote("conv", "a2")
	if got := r.entriesOf("conv"); len(got) != 1 || got[0] != "a2" {
		t.Fatalf("单值模式下降级不应删绑定, got %v", got)
	}
}

// TestAllCandidatesUnavailableReassigns 全部候选不可用 → 重新分配（不清空则死锁）。
func TestAllCandidatesUnavailableReassigns(t *testing.T) {
	av := &mutableAvail{uids: []string{"a1", "a2"}}
	r := New(Config{TTL: time.Minute, Store: redisstore.Noop{}, Available: av.fn})
	r.Bind("conv", "a1")
	r.Bind("conv", "a2")

	// 换成全新的号 a3（a1/a2 都不可用）。
	av.set("a3")
	uid, ok := r.ResolveForModel("conv", "")
	if !ok || uid != "a3" {
		t.Fatalf("全部候选不可用时应重新分配, got %q ok=%v", uid, ok)
	}
	// ★新号置顶，但老候选必须保留（等它们冷却结束仍能原地复用前缀缓存）。
	// 删掉整段历史等于把本特性白做——codex review P0。
	got := r.entriesOf("conv")
	if len(got) != 3 || got[0] != "a3" {
		t.Fatalf("重新分配后应为 [a3 a2 a1]（新号置顶+老候选保留）, got %v", got)
	}
	// 且必须被 clampDepth 截断到 HistoryDepth（默认 3）。
	if len(got) > DefaultHistoryDepth {
		t.Fatalf("候选数应 ≤ HistoryDepth=%d, got %d", DefaultHistoryDepth, len(got))
	}
}

// TestResolvePrefersHistoricalCandidate 首位不可用时优先复用历史候选，
// 而不是直接哈希到池里任意一个（这是暖号机制的价值所在）。
func TestResolvePrefersHistoricalCandidate(t *testing.T) {
	av := &mutableAvail{uids: []string{"a1", "a2", "a3"}}
	r := New(Config{TTL: time.Minute, Store: redisstore.Noop{}, Available: av.fn})
	r.Bind("conv", "a1")
	r.Bind("conv", "a2") // 列表 [a2 a1]

	// a2 不可用，a1 仍可用 → 必须回到 a1（历史候选），而不是 a3。
	av.set("a1", "a3")
	uid, ok := r.ResolveForModel("conv", "")
	if !ok || uid != "a1" {
		t.Fatalf("应优先复用历史候选 a1, got %q", uid)
	}
}
