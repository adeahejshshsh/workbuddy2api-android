package server

// 归档事件带对话归集键（上游 #369）：面板「一次对话花了多少」的数据源。
//
// 来源必须分开标：客户端声明的 conversation_id 是确定性事实，网关按内容派生的键
// 是推测 —— 混成同一类会让「同一句开场白开两个对话」被并成一笔而看不出原因。

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

func TestChatArchivesConversationKey(t *testing.T) {
	r := reqlog.New(reqlog.Config{Enabled: true, Dir: t.TempDir(), FileMaxBytes: 1 << 20})
	defer r.Close()
	p := testPoolWith(&auth.Auth{UID: "a", AccessToken: "at-a", ExpiresAt: 9999999999})
	up := newFakeUpstream(t, func(string) (int, string, bool) { return 200, sseOK, true })
	h := NewHandler(Config{Pool: p, Upstream: up, RequestLog: r})

	body := `{"model":"m1","messages":[{"role":"user","content":"hi"}],` +
		`"metadata":{"conversation_id":"conv-42"}}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := r.ReadArchive(10, reqlog.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range rows {
			if e.ConversationKey == "" {
				continue
			}
			if e.ConversationKey != "conv-42" {
				t.Fatalf("会话键应取客户端声明的 conversation_id，got %q", e.ConversationKey)
			}
			if e.ConversationSource != reqlog.ConversationSourceID {
				t.Fatalf("来源应为 %s，got %q", reqlog.ConversationSourceID, e.ConversationSource)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("归档里没有带会话键的事件")
}

// TestConversationKeyOfStripsCallerScope 本仓会话键带 caller 作用域（"<caller>\x00<key>"）：
// 归档不能写控制字符，替换成 "/" 后同一 caller 内仍稳定归集。
func TestConversationKeyOfStripsCallerScope(t *testing.T) {
	if got := conversationKeyOf("client-a\x00conv-1"); got != "client-a/conv-1" {
		t.Fatalf("got %q", got)
	}
	if got := conversationKeyOf("plain"); got != "plain" {
		t.Fatalf("无作用域应原样返回，got %q", got)
	}
}
