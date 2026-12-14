package reqlog

// 对话级积分归集（上游 #369）：回答「一次对话花了多少」。
//
// 三个容易做错的点都钉住：
//   - 归集键必须**带来源**：客户端声明的会话键与网关派生键不能并成一笔，
//     否则同一句开场白开的两个对话会被算成一笔；
//   - 没有会话键的事件单列 unattributed（出图/音频/旧归档行），不能悄悄并进
//     某个对话把别人的账算到它头上；
//   - 扫描预算超了要报 Partial，而不是假装覆盖了整个窗口。

import (
	"testing"
	"time"
)

func convRecorder(t *testing.T) *Recorder {
	t.Helper()
	return New(Config{Enabled: true, Dir: t.TempDir(), FileMaxBytes: 1 << 20})
}

// waitConversations 轮询直到归集到 want 个对话（写循环是异步的）。
func waitConversations(t *testing.T, r *Recorder, want int) ConversationReport {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var last ConversationReport
	for time.Now().Before(deadline) {
		rep, err := r.Conversations(Filter{}, 50)
		if err != nil {
			t.Fatalf("Conversations: %v", err)
		}
		last = rep
		if len(rep.Conversations) == want {
			return rep
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("归集 %d 个对话（want %d）: %+v", len(last.Conversations), want, last)
	return last
}

func TestConversationsGatherByKeyAndSource(t *testing.T) {
	r := convRecorder(t)
	defer r.Close()
	base := time.Now().Add(-time.Minute)
	r.Record(Event{Time: base, OK: true, Status: 200, Model: "m1", Account: "acc(u1)",
		ConversationKey: "conv-a", ConversationSource: ConversationSourceID,
		PromptTokens: 100, CompletionTokens: 50, Credit: 2.5, HasCredit: true})
	r.Record(Event{Time: base.Add(time.Second), OK: true, Status: 200, ModelEff: "m2", Account: "acc2(u2)",
		ConversationKey: "conv-a", ConversationSource: ConversationSourceID,
		PromptTokens: 200, CompletionTokens: 60, Credit: 1.5, HasCredit: true})
	// 同键不同来源：派生键必须单列（客户端恰好声明了同形字符串时也不能合并）。
	r.Record(Event{Time: base.Add(2 * time.Second), OK: false, Status: 502, Model: "m1",
		ConversationKey: "conv-a", ConversationSource: ConversationSourceDerived,
		PromptTokens: 10, CompletionTokens: 0})
	// 无键：进 unattributed。
	r.Record(Event{Time: base.Add(3 * time.Second), OK: true, Status: 200, Model: "img",
		PromptTokens: 7, CompletionTokens: 3})

	rep := waitConversations(t, r, 2)
	if !rep.Enabled {
		t.Fatal("归档开着时 Enabled 必须为 true")
	}
	// 按上次出现时间倒序：derived 那条（+2s）在 id 那条（+1s）之前。
	first, second := rep.Conversations[0], rep.Conversations[1]
	if first.Source != ConversationSourceDerived || second.Source != ConversationSourceID {
		t.Fatalf("来源没分开：%+v", rep.Conversations)
	}
	if second.Requests != 2 || second.PromptTokens != 300 || second.CompletionTokens != 110 {
		t.Fatalf("同键同源应加总：%+v", second)
	}
	if second.Credit != 4.0 || second.CreditSamples != 2 {
		t.Fatalf("积分只累计有观测的样本：%+v", second)
	}
	if second.Errors != 0 {
		t.Fatalf("成功事件不该计错：%+v", second)
	}
	// 模型名优先取实际出站的 ModelEff。
	if len(second.Models) != 2 || second.Models[0] != "m1" || second.Models[1] != "m2" {
		t.Fatalf("models 应含 m1/m2：%+v", second.Models)
	}
	if len(second.Accounts) != 2 {
		t.Fatalf("accounts 应含两个号：%+v", second.Accounts)
	}
	if rep.Unattributed.Requests != 1 || rep.Unattributed.PromptTokens != 7 {
		t.Fatalf("无键事件应进 unattributed：%+v", rep.Unattributed)
	}
	if rep.ConversationsTotal != 2 {
		t.Fatalf("ConversationsTotal=%d want 2", rep.ConversationsTotal)
	}
}

func TestConversationsDisabledArchive(t *testing.T) {
	r := New(Config{Enabled: false})
	defer r.Close()
	rep, err := r.Conversations(Filter{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Enabled {
		t.Fatal("归档关闭时 Enabled 应为 false（前端据此显示「不可用」）")
	}
	if rep.Conversations == nil {
		t.Fatal("必须回 [] 而不是 null（面板要能和「没有对话」分开）")
	}
}

func TestConversationsPartialWhenBudgetExceeded(t *testing.T) {
	old := conversationScanMaxBytes
	conversationScanMaxBytes = 1 // 读过一个文件后立刻超预算
	defer func() { conversationScanMaxBytes = old }()

	// 小文件上限强制轮转：预算按「文件」累计，同一文件里再多事件也测不出 Partial。
	r := New(Config{Enabled: true, Dir: t.TempDir(), FileMaxBytes: 32})
	defer r.Close()
	base := time.Now().Add(-time.Minute)
	r.Record(Event{Time: base, Status: 200, Model: "m", ConversationKey: "c1", ConversationSource: ConversationSourceKey})
	waitConversations(t, r, 1)

	// 再写第二个文件，预算只够一个文件 → Partial。
	r.Record(Event{Time: base.Add(time.Minute), Status: 200, Model: "m", ConversationKey: "c2", ConversationSource: ConversationSourceKey})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rep, err := r.Conversations(Filter{}, 50)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Partial {
			return // 超预算如实上报
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("超预算应置 Partial")
}

func TestConversationsLimitClamp(t *testing.T) {
	r := convRecorder(t)
	defer r.Close()
	base := time.Now().Add(-time.Minute)
	for i := 0; i < 3; i++ {
		r.Record(Event{Time: base.Add(time.Duration(i) * time.Second), Status: 200, Model: "m",
			ConversationKey: "c" + string(rune('a'+i)), ConversationSource: ConversationSourceKey})
	}
	rep := waitConversations(t, r, 3)
	// limit 只截返回行，不改变 ConversationsTotal。
	small, err := r.Conversations(Filter{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(small.Conversations) != 2 || small.ConversationsTotal != 3 {
		t.Fatalf("limit 截行但总数不变：rows=%d total=%d", len(small.Conversations), small.ConversationsTotal)
	}
	if len(rep.Conversations) != 3 {
		t.Fatalf("默认应回全部 3 个：%d", len(rep.Conversations))
	}
}
