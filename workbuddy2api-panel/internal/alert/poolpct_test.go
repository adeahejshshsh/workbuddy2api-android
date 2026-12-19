package alert

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type pctSrc struct {
	fakeSrc
	rows []PoolPctRow
}

func (p *pctSrc) PoolPctRows() []PoolPctRow { return p.rows }

// 额度池使用率（issue #400）：≥ 阈值边沿触发一次、不逐 tick 刷屏；回落到阈值下发恢复通知。
func TestPoolPctRuleFiresEdgeAndResolves(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		w.WriteHeader(204)
	}))
	defer srv.Close()
	src := &pctSrc{rows: []PoolPctRow{{
		Model: "cn:deepseek-v4.1-flash", Pct: 1.2, UsedTokens: 240_000_000, QuotaTokens: 200_000_000,
		WindowSec: 86400, LimitedAccounts: 2, ResetAt: "2026-12-18T00:00:00Z",
	}}}
	m := New(Config{
		Enabled: true, WebhookURL: srv.URL, StartupGrace: time.Nanosecond,
		ForTicks: 1, ClearTicks: 1, SendResolve: true, Interval: time.Hour, Timeout: time.Second,
		PoolPctThreshold: 0.9, PoolPctModels: "cn:deepseek-v4.1-flash",
	}, src)
	now := m.startedAt.Add(time.Second)
	m.Tick(now)
	m.Tick(now.Add(time.Second)) // 仍在阈值上：边沿已触发，不重复发
	src.rows[0].Pct = 0.5
	m.Tick(now.Add(2 * time.Second))

	if len(bodies) != 2 {
		t.Fatalf("posts=%d want 2 (alert + resolve): %v", len(bodies), bodies)
	}
	if !strings.Contains(bodies[0], `"event":"alert"`) || !strings.Contains(bodies[0], `"rule":"pool_pct_high"`) ||
		!strings.Contains(bodies[0], "cn:deepseek-v4.1-flash") || !strings.Contains(bodies[0], "120.0%") ||
		!strings.Contains(bodies[0], "limited accounts 2") || !strings.Contains(bodies[0], "threshold 90%") ||
		!strings.Contains(bodies[0], "window resets ~2026-12-18T00:00:00Z") {
		t.Fatalf("alert body=%s", bodies[0])
	}
	if !strings.Contains(bodies[1], `"event":"resolve"`) || !strings.Contains(bodies[1], "50.0%") {
		t.Fatalf("resolve body=%s", bodies[1])
	}
}

// 阈值 <= 0（默认）不建规则；pool_pct_models 只盯列出的模型全名；不实现可选接口的源跳过。
func TestPoolPctRuleOffFilteredAndSkipped(t *testing.T) {
	src := &pctSrc{rows: []PoolPctRow{{Model: "cn:deepseek-v4.1-flash", Pct: 2}}}
	ruleByID := func(m *Monitor) *rule {
		for _, r := range m.rules {
			if r.id == "pool_pct_high" {
				return r
			}
		}
		return nil
	}
	if m := New(Config{Enabled: true, WebhookURL: "http://127.0.0.1:1/x", Interval: time.Hour, PoolPctModels: "cn:deepseek-v4.1-flash"}, src); ruleByID(m) != nil {
		t.Fatal("threshold=0 不应建 pool_pct_high 规则")
	}
	// 只盯别的模型：不触发。
	if _, bad, _, _, _ := ruleByID(New(Config{PoolPctThreshold: 0.9, PoolPctModels: "cn:other"}, src)).sample(src); bad {
		t.Fatal("unwatched model should not fire")
	}
	// 模型名列表支持中文逗号 / 空白分隔。
	if _, bad, _, _, _ := ruleByID(New(Config{PoolPctThreshold: 0.9, PoolPctModels: " cn:a，cn:deepseek-v4.1-flash "}, src)).sample(src); !bad {
		t.Fatal("watched model should fire")
	}
	// 源不实现 PoolPctSource：跳过且不误报。
	if _, bad, recovered, _, _ := ruleByID(New(Config{PoolPctThreshold: 0.9}, fakeSrc{})).sample(fakeSrc{}); bad || !recovered {
		t.Fatalf("source without PoolPctRows bad=%v recovered=%v", bad, recovered)
	}
}

// 飞书 / Lark 群机器人只认 text 消息格式；其它 webhook 保持原 Payload JSON。
func TestAlertFeishuPayload(t *testing.T) {
	for _, u := range []string{
		"https://open.feishu.cn/open-apis/bot/v2/hook/abc",
		"https://open.larksuite.com/open-apis/bot/v2/hook/abc",
	} {
		if !isFeishuWebhook(u) {
			t.Errorf("isFeishuWebhook(%q)=false", u)
		}
	}
	for _, u := range []string{
		"https://hooks.example.com/x", "https://example.com/open.feishu.cn/x", "https://evilfeishu.cn/x",
	} {
		if isFeishuWebhook(u) {
			t.Errorf("isFeishuWebhook(%q)=true", u)
		}
	}
	m := New(Config{Enabled: true, WebhookURL: "https://open.feishu.cn/open-apis/bot/v2/hook/abc"}, fakeSrc{})
	body, err := m.buildBody(Payload{Service: "workbuddy2api", Event: "alert", Rule: "pool_pct_high", Severity: "warning", Message: "m line"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		MsgType string `json:"msg_type"`
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body=%s: %v", body, err)
	}
	if got.MsgType != "text" || !strings.Contains(got.Content.Text, "[workbuddy2api] alert pool_pct_high (warning)") ||
		!strings.Contains(got.Content.Text, "m line") {
		t.Fatalf("feishu body=%s", body)
	}
	generic := New(Config{Enabled: true, WebhookURL: "https://hooks.example.com/x"}, fakeSrc{})
	body, err = generic.buildBody(Payload{Event: "alert", Rule: "pool_pct_high", Message: "m line"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"rule":"pool_pct_high"`) || !strings.Contains(string(body), `"event":"alert"`) {
		t.Fatalf("generic body=%s", body)
	}
}
