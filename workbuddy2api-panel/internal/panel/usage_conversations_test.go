package panel

// GET /panel/api/usage/conversations（上游 #369 的面板入口）。
//
// 两个契约值得钉：
//   - 归档关闭时是 enabled=false + 空列表（前端显示「不可用」），**不是** 5xx，
//     也不是 null —— 面板要能和「没有对话」分开；
//   - 结果按 TTL 缓存：归档扫描是 MB 级磁盘读，而面板是秒级轮询。
// 依赖没接（RequestLog=nil）才是 501。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

func convGet(t *testing.T, pn *Panel, target string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("GET", target, nil)
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
	}
	return rec, body
}

func TestUsageConversationsDisabledArchive(t *testing.T) {
	r := reqlog.New(reqlog.Config{Enabled: false})
	defer r.Close()
	pn := New(Config{Version: "test", RequestLog: r})
	rec, body := convGet(t, pn, "/panel/api/usage/conversations")
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if body["enabled"] != false {
		t.Fatalf("归档关闭时 enabled 应为 false：%v", body)
	}
	if _, ok := body["conversations"].([]any); !ok {
		t.Fatalf("conversations 必须是数组（不能是 null）：%v", body["conversations"])
	}
}

func TestUsageConversationsRequiresLogger(t *testing.T) {
	pn := New(Config{Version: "test"})
	rec, _ := convGet(t, pn, "/panel/api/usage/conversations")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("未接归档应 501，got %d", rec.Code)
	}
}

func TestUsageConversationsCachesWithinTTL(t *testing.T) {
	r := reqlog.New(reqlog.Config{Enabled: true, Dir: t.TempDir(), FileMaxBytes: 1 << 20})
	defer r.Close()
	r.Record(reqlog.Event{Time: time.Now(), Status: 200, Model: "m",
		ConversationKey: "c1", ConversationSource: reqlog.ConversationSourceKey})

	// 先在 reqlog 侧等落盘（写循环是异步的）：面板端点带 5s TTL 缓存，若先打面板
	// 会把「空归档」缓存住，之后的轮询全都命中缓存 —— 那测的就不是归集了。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rep, err := r.Conversations(reqlog.Filter{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Conversations) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	pn := New(Config{Version: "test", RequestLog: r})
	_, first := convGet(t, pn, "/panel/api/usage/conversations")
	if n, _ := first["conversations"].([]any); len(n) != 1 {
		t.Fatalf("应归集到 1 个对话：%v", first)
	}
	// 再写一条：TTL 内仍返回缓存（不重新扫描）。
	r.Record(reqlog.Event{Time: time.Now(), Status: 200, Model: "m",
		ConversationKey: "c2", ConversationSource: reqlog.ConversationSourceKey})
	time.Sleep(100 * time.Millisecond) // 给写循环落盘
	_, cached := convGet(t, pn, "/panel/api/usage/conversations")
	if n, _ := cached["conversations"].([]any); len(n) != 1 {
		t.Fatalf("TTL 内应返回缓存（仍是 1 个对话），got %v", cached["conversations"])
	}
}
