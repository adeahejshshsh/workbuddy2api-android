package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// shortenAdvisoryResend 把 11-128 重发的退避压到毫秒级（预算本身不改）。
func shortenAdvisoryResend(t *testing.T) {
	t.Helper()
	oldBase, oldMax := advisoryResendBase, advisoryResendMax
	advisoryResendBase = time.Millisecond
	t.Cleanup(func() { advisoryResendBase, advisoryResendMax = oldBase, oldMax })
}

const advisoryBody = `{"code":"11-128","msg":"request illegal","displayMsg":{"zh":"请求被拦截，请重新发送"}}`

// TestChatAdvisoryBlockResendsSameAccountThenSucceeds 11-128「请求被拦截，请重新发送」
// 是渠道级的**建议重发**暂停：同一账号、同一 body 重发两次通常就过。改前这里 calls=1
// 且账号进 600s 软冷却（健康号被踢出池子，却一次都没重试过）。
func TestChatAdvisoryBlockResendsSameAccountThenSucceeds(t *testing.T) {
	shortenAdvisoryResend(t)
	var calls int
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		if calls <= 2 {
			return 400, advisoryBody, false
		}
		return 200, sseOK, true
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up, MaxRotate: 1, SoftCooldown: time.Hour})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","stream":true,"messages":[{"role":"user","content":"hi"}]}`)))

	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s (want 200 after resends)", rec.Code, rec.Body)
	}
	if calls != 3 {
		t.Errorf("calls=%d want 3（首试 + 2 次重发）", calls)
	}
	if st, _ := p.Status("u1"); st.Cooling || st.Disabled {
		t.Errorf("advisory 拦截不得罚号: %+v", st)
	}
	if body := rec.Body.String(); !strings.Contains(body, "你好") || !strings.Contains(body, "data: [DONE]") {
		t.Errorf("应正常回 SSE: %s", body)
	}
}

// TestChatAdvisoryBlockExhaustedFailsRequestLevel 重发预算耗尽后按请求级错误回 400：
// 不冷却、不换号，上游原文与 gateway_hint 都带上（改前是 calls=1 + 软冷却 + 503）。
func TestChatAdvisoryBlockExhaustedFailsRequestLevel(t *testing.T) {
	shortenAdvisoryResend(t)
	var calls int
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 400, advisoryBody, false
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up, MaxRotate: 1, SoftCooldown: time.Hour})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`)))

	if rec.Code != 400 {
		t.Fatalf("code=%d body=%s (want 400 request-level)", rec.Code, rec.Body)
	}
	if calls != 3 {
		t.Errorf("calls=%d want 3（2 次重发 + 终态）", calls)
	}
	var got struct {
		Error struct {
			Code        string `json:"code"`
			Message     string `json:"message"`
			GatewayHint string `json:"gateway_hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, rec.Body)
	}
	if got.Error.Code != "channel_verification_blocked" {
		t.Errorf("error.code=%q want channel_verification_blocked", got.Error.Code)
	}
	if !strings.Contains(got.Error.Message, "11-128") {
		t.Errorf("error.message 应透传上游原文: %q", got.Error.Message)
	}
	if !strings.Contains(got.Error.GatewayHint, "switching accounts will not help") {
		t.Errorf("gateway_hint 应点名换号无用: %q", got.Error.GatewayHint)
	}
	if st, _ := p.Status("u1"); st.Cooling || st.Disabled {
		t.Errorf("advisory 终态不得罚号: %+v", st)
	}
}

// TestChatOrdinary400NotRetried 钉住「其它 4xx 不重试」：11101 一次就失败。
func TestChatOrdinary400NotRetried(t *testing.T) {
	shortenAdvisoryResend(t)
	var calls int
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 400, `{"code":11101,"msg":"invalid request body"}`, false
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up, MaxRotate: 1, SoftCooldown: time.Hour})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`)))

	if calls != 1 {
		t.Errorf("calls=%d want 1（11101 不得触发重发）", calls)
	}
	if rec.Code != 400 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	var got struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, rec.Body)
	}
	if got.Error.Code != "bad_params" {
		t.Errorf("error.code=%q want bad_params", got.Error.Code)
	}
}

// TestChatAdvisoryBlockCancelledDuringResendStops 客户端在重发等待期间断连：
// 立刻停止重发，也不拿这份 11-128 去罚号。
func TestChatAdvisoryBlockCancelledDuringResendStops(t *testing.T) {
	shortenAdvisoryResend(t)
	advisoryResendBase = time.Second // 若没看 ctx，会真睡 1s
	var calls int
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[{"role":"user","content":"hi"}]}`))
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		cancel() // 第一次被拦后客户端就断连
		return 400, advisoryBody, false
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up, MaxRotate: 1, SoftCooldown: time.Hour})
	h.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))

	if calls != 1 {
		t.Errorf("calls=%d want 1（ctx 已取消，不再重发）", calls)
	}
	if st, _ := p.Status("u1"); st.Cooling || st.Disabled {
		t.Errorf("ctx 取消不得罚号: %+v", st)
	}
}

// ---- 大请求体图片整形（shape.go，默认关闭）----

func shapeImageMsg(url string) string {
	return `{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + url + `"}}]}`
}

// TestShapeChatBodyDedupKeepsNewest 同图按内容去重只留最新一份，其余字段（model、
// role 等）原样保留。
func TestShapeChatBodyDedupKeepsNewest(t *testing.T) {
	body := []byte(`{"model":"m","messages":[` + shapeImageMsg("img:old") + `,` + shapeImageMsg("img:old") + `,` + shapeImageMsg("img:new") + `]}`)
	out, res := shapeChatBody(body, ShapeOptions{MaxBytes: 1 << 20, MaxImages: 64})
	if res.Deduped != 1 || res.Dropped != 0 || res.Evicted != 0 {
		t.Fatalf("res=%+v want 只去重一张", res)
	}
	if !json.Valid(out) {
		t.Fatalf("整形后不是合法 JSON: %s", out)
	}
	if n := strings.Count(string(out), `"img:old"`); n != 1 {
		t.Errorf(`"img:old" 出现 %d 次，want 1（保留最新那份）: %s`, n, out)
	}
	if !strings.Contains(string(out), `"img:new"`) || !strings.Contains(string(out), `"model":"m"`) {
		t.Errorf("其余字段/新图必须保留: %s", out)
	}
}

// TestShapeChatBodyCapsImageCount 张数上限只留最新 N 张，更早的图被丢掉。
func TestShapeChatBodyCapsImageCount(t *testing.T) {
	body := []byte(`{"model":"m","messages":[` + shapeImageMsg("img:1") + `,` + shapeImageMsg("img:2") + `,` + shapeImageMsg("img:3") + `]}`)
	out, res := shapeChatBody(body, ShapeOptions{MaxBytes: 1 << 20, MaxImages: 2})
	if res.Dropped != 1 || res.Deduped != 0 {
		t.Fatalf("res=%+v want 丢最早一张", res)
	}
	s := string(out)
	if strings.Contains(s, `"img:1"`) || !strings.Contains(s, `"img:2"`) || !strings.Contains(s, `"img:3"`) {
		t.Errorf("应只保留最新两张: %s", s)
	}
}

// TestShapeChatBodyEvictsOldestOverBudget 超字节预算时从最旧的图开始换文字占位，
// 图丢光仍超预算才置 OverBudget（由 handler 回 413）。
func TestShapeChatBodyEvictsOldestOverBudget(t *testing.T) {
	big := strings.Repeat("x", 2000)
	body := []byte(`{"model":"m","messages":[` + shapeImageMsg("img:old:"+big) + `,` + shapeImageMsg("img:new:"+big) + `]}`)
	out, res := shapeChatBody(body, ShapeOptions{MaxBytes: 3000, MaxImages: 64})
	if res.Evicted != 1 {
		t.Fatalf("res=%+v want 恰好换掉最旧一张", res)
	}
	if res.OverBudget {
		t.Errorf("换掉一张后应进预算: res=%+v len=%d", res, len(out))
	}
	s := string(out)
	if strings.Contains(s, "img:old:") || !strings.Contains(s, "img:new:") || !strings.Contains(s, "image omitted") {
		t.Errorf("应丢最旧、留最新、留占位: %s", s[:min(len(s), 300)])
	}
	// 预算小到放不下任何图：全部换成占位，仍超（这个 body 的骨架 >64 字节）→ 413。
	_, res = shapeChatBody(body, ShapeOptions{MaxBytes: 64, MaxImages: 64})
	if !res.OverBudget || res.ImagesAfter != 0 {
		t.Errorf("res=%+v want OverBudget 且图已丢光", res)
	}
}

// TestChatShapeOverBudgetReturns413 整形后仍超预算：413 + payload_too_large +
// 可执行提示（开新会话/放宽 WB2A_SHAPE_MAX_BYTES）。
func TestChatShapeOverBudgetReturns413(t *testing.T) {
	var calls int
	up := newFakeUpstream(t, func(authz string) (int, string, bool) {
		calls++
		return 200, sseOK, true
	})
	p := testPoolWith(&auth.Auth{UID: "sh1", AccessToken: "at-sh1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up, Shape: ShapeOptions{MaxBytes: 64}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"glm-5.2","messages":[{"role":"user","content":"`+strings.Repeat("长", 200)+`"}]}`)))

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("code=%d body=%s want 413", rec.Code, rec.Body)
	}
	if calls != 0 {
		t.Errorf("calls=%d want 0（超预算不发上游）", calls)
	}
	var got struct {
		Error struct {
			Code        string `json:"code"`
			GatewayHint string `json:"gateway_hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, rec.Body)
	}
	if got.Error.Code != "payload_too_large" {
		t.Errorf("error.code=%q want payload_too_large", got.Error.Code)
	}
	if !strings.Contains(got.Error.GatewayHint, "WB2A_SHAPE_MAX_BYTES") {
		t.Errorf("gateway_hint 应给出可执行出路: %q", got.Error.GatewayHint)
	}
}

// TestChatShapeDisabledLeavesBodyUntouched 默认关闭：不配 Shape，出站 body 与客户端
// 发来的逐字节一致（零回归的主用例）。
func TestChatShapeDisabledLeavesBodyUntouched(t *testing.T) {
	sent := `{"model":"glm-5.2","stream":true,"messages":[` + shapeImageMsg("img:old") + `,` + shapeImageMsg("img:old") + `]}`
	var got []byte
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			got, _ = io.ReadAll(r.Body)
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sseOK)),
			}, nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	p := testPoolWith(&auth.Auth{UID: "sh2", AccessToken: "at-sh2", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(sent)))

	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if strings.Count(string(got), "img:old") != 2 {
		t.Errorf("关闭整形时不得动 body: %s", got)
	}
}
