package server

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/ratelimit"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

type switchCall struct {
	model string
	auth  string
}

type switchUpstream struct {
	mu      sync.Mutex
	calls   []switchCall
	replies []struct {
		status int
		body   string
	}
}

func (s *switchUpstream) client() *upstream.Client {
	return &upstream.Client{HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var obj map[string]any
		model := ""
		if json.Unmarshal(raw, &obj) == nil {
			model, _ = obj["model"].(string)
		}
		s.mu.Lock()
		s.calls = append(s.calls, switchCall{model: model, auth: r.Header.Get("Authorization")})
		idx := len(s.calls) - 1
		if idx >= len(s.replies) {
			idx = len(s.replies) - 1
		}
		rep := s.replies[idx]
		s.mu.Unlock()
		ct := "application/json"
		if strings.HasPrefix(rep.body, "data: ") {
			ct = "text/event-stream"
		}
		return &http.Response{
			StatusCode: rep.status,
			Header:     http.Header{"Content-Type": []string{ct}},
			Body:       io.NopCloser(strings.NewReader(rep.body)),
		}, nil
	})}}
}

func (s *switchUpstream) seenModels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.calls))
	for _, c := range s.calls {
		out = append(out, c.model)
	}
	return out
}

func newSwitchTracker(t *testing.T, order string, chain []string, usage func() []ratelimit.UsageRow) *ratelimit.Tracker {
	t.Helper()
	tr := ratelimit.NewTracker(ratelimit.TrackerConfig{
		Path: filepath.Join(t.TempDir(), "limits.json"),
		Deps: ratelimit.Deps{
			Now:    time.Now,
			Realms: func() []string { return []string{"cn"} },
			Models: func(string) []string { return []string{"m1", "m2", "m3"} },
			Rates:  func(string) map[string]string { return map[string]string{"m1": "1", "m2": "2", "m3": "3"} },
			Accounts: func() []ratelimit.Account {
				return []ratelimit.Account{{UID: "u1", Realm: "cn"}, {UID: "u2", Realm: "cn"}}
			},
			Usage: func(time.Duration) []ratelimit.UsageRow { return usage() },
		},
	})
	p := ratelimit.Policy{
		Default: ratelimit.Normalize(ratelimit.ModelLimit{
			Source: ratelimit.SourceManual, TokenQuotaPerAccount: 200_000_000, ChainMode: ratelimit.ChainOff,
		}),
		Overrides: []ratelimit.ModelLimit{{
			Realm: "cn", Model: "m1", LimitOrder: order, Chain: chain,
		}},
	}
	if _, err := tr.Save(p); err != nil {
		t.Fatal(err)
	}
	return tr
}

func newSwitchHandler(tr *ratelimit.Tracker, up *upstream.Client, rotate int) *Handler {
	p := testPoolWith(
		&auth.Auth{UID: "u1", AccessToken: "at-u1", ExpiresAt: 9999999999},
		&auth.Auth{UID: "u2", AccessToken: "at-u2", ExpiresAt: 9999999999},
	)
	return NewHandler(Config{Pool: p, Upstream: up, MaxRotate: rotate, ModelLimits: tr})
}

func Test6004AccountFirstUsesNextAccountSameModel(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{{429, rateLimit6004Body}, {200, okChatSSE}}}
	tr := newSwitchTracker(t, ratelimit.OrderAccountFirst, []string{"m2"}, func() []ratelimit.UsageRow { return nil })
	h := newSwitchHandler(tr, up.client(), 1)
	rec := doFallbackChat(h, "m1")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if got := up.seenModels(); len(got) != 2 || got[0] != "m1" || got[1] != "m1" {
		t.Fatalf("先换号应两次同模型，得到 %v", got)
	}
	// 只断言「有一条 upstream_6004」：哪个号先拿到 429 取决于上游桩的消费顺序，
	// 不是这条用例要验的东西（CI 上 u1/u2 的先后与本地不同）。本仓也不合并重复事件
	// （上游 0ee5119f 的合并逻辑未移植），所以不假设条数。
	events := tr.Events()
	hit := false
	for _, e := range events {
		if e.Source == "upstream_6004" {
			hit = true
			break
		}
	}
	if !hit {
		t.Fatalf("6004 未记录成事件: %+v", events)
	}
}

func Test6004ModelFirstUsesSameAccountNextModel(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{{429, rateLimit6004Body}, {200, okChatSSE}}}
	tr := newSwitchTracker(t, ratelimit.OrderModelFirst, []string{"m2"}, func() []ratelimit.UsageRow { return nil })
	h := newSwitchHandler(tr, up.client(), 3)
	rec := doFallbackChat(h, "m1")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if got := up.seenModels(); len(got) != 2 || got[0] != "m1" || got[1] != "m2" {
		t.Fatalf("先换模型应先 m1 再 m2，得到 %v", got)
	}
}

func Test6004ModelFirstChainExhaustedReturnsOriginalModel(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{{429, rateLimit6004Body}, {429, rateLimit6004Body}, {429, rateLimit6004Body}, {200, okChatSSE}}}
	tr := newSwitchTracker(t, ratelimit.OrderModelFirst, []string{"m2", "m3"}, func() []ratelimit.UsageRow { return nil })
	h := newSwitchHandler(tr, up.client(), 5)
	rec := doFallbackChat(h, "m1")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	got := up.seenModels()
	want := []string{"m1", "m2", "m3", "m1"}
	if len(got) != len(want) {
		t.Fatalf("模型序列=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("模型序列=%v want %v", got, want)
		}
	}
}

func TestLocalQuotaPrefiltersAccountBeforePick(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{{200, okChatSSE}}}
	tr := newSwitchTracker(t, ratelimit.OrderAccountFirst, nil, func() []ratelimit.UsageRow {
		return []ratelimit.UsageRow{{Realm: "cn", UID: "u1", Model: "m1", Tokens: 200_000_000}}
	})
	h := newSwitchHandler(tr, up.client(), 1)
	rec := doFallbackChat(h, "m1")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.calls) != 1 || up.calls[0].auth != "Bearer at-u2" {
		t.Fatalf("应只打健康号 u2，实际 %+v", up.calls)
	}
}

func Test6004ModelFirstSecondAccountKeepsChain(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{
		{429, rateLimit6004Body}, {429, rateLimit6004Body}, {429, rateLimit6004Body},
		{429, rateLimit6004Body}, {200, okChatSSE},
	}}
	tr := newSwitchTracker(t, ratelimit.OrderModelFirst, []string{"m2", "m3"}, func() []ratelimit.UsageRow { return nil })
	h := newSwitchHandler(tr, up.client(), 6)
	// 顺序耗尽策略让 u1 先把 m1→m2→m3 走完，再轮到 u2；否则加权随机可能
	// 在中间换号，测不到「B 的链不能被 A 的去重表挡住」。
	h.cfg.Pool.SetStrategy(pool.StrategySequentialExhaust)
	rec := doFallbackChat(h, "m1")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	got := up.seenModels()
	want := []string{"m1", "m2", "m3", "m1", "m2"}
	if len(got) != len(want) {
		t.Fatalf("模型序列=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("模型序列=%v want %v", got, want)
		}
	}
}

func Test6004AccountFirstLastAccountStillFallsBack(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{
		{429, rateLimit6004Body}, {429, rateLimit6004Body}, {200, okChatSSE},
	}}
	tr := newSwitchTracker(t, ratelimit.OrderAccountFirst, []string{"m2"}, func() []ratelimit.UsageRow { return nil })
	h := newSwitchHandler(tr, up.client(), 1)
	h.cfg.Pool.SetStrategy(pool.StrategySequentialExhaust)
	rec := doFallbackChat(h, "m1")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	got := up.seenModels()
	want := []string{"m1", "m1", "m2"}
	if len(got) != len(want) {
		t.Fatalf("模型序列=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("模型序列=%v want %v", got, want)
		}
	}
}

func Test6004ModelFirstChainTailQuotaReturnsOriginalModel(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{
		{429, rateLimit6004Body}, {200, okChatSSE},
	}}
	tr := newSwitchTracker(t, ratelimit.OrderModelFirst, []string{"m2"}, func() []ratelimit.UsageRow {
		return []ratelimit.UsageRow{
			{Realm: "cn", UID: "u1", Model: "m2", Tokens: 200_000_000},
			{Realm: "cn", UID: "u2", Model: "m2", Tokens: 200_000_000},
		}
	})
	h := newSwitchHandler(tr, up.client(), 5)
	h.cfg.Pool.SetStrategy(pool.StrategySequentialExhaust)
	rec := doFallbackChat(h, "m1")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	got := up.seenModels()
	want := []string{"m1", "m1"}
	if len(got) != len(want) {
		t.Fatalf("模型序列=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("模型序列=%v want %v", got, want)
		}
	}
}

func TestLocalQuotaAllExhaustedReturns429(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{{200, okChatSSE}}}
	tr := newSwitchTracker(t, ratelimit.OrderAccountFirst, nil, func() []ratelimit.UsageRow {
		return []ratelimit.UsageRow{
			{Realm: "cn", UID: "u1", Model: "m1", Tokens: 200_000_000},
			{Realm: "cn", UID: "u2", Model: "m1", Tokens: 200_000_000},
		}
	})
	h := newSwitchHandler(tr, up.client(), 1)
	rec := doFallbackChat(h, "m1")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "local_quota_exhausted") {
		t.Fatalf("body=%s", rec.Body)
	}
	if len(up.seenModels()) != 0 {
		t.Fatalf("全满不应打上游，实际 %v", up.seenModels())
	}
	events := tr.Events()
	if len(events) == 0 || events[0].Source != "local_quota" {
		t.Fatalf("本地全满未记录成事件: %+v", events)
	}
}

func TestHoldDoesNotUse6004Fallback(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{
		{429, rateLimit6004Body}, {429, rateLimit6004Body}, {200, okChatSSE},
	}}
	tr := newSwitchTracker(t, ratelimit.OrderAccountFirst, []string{"m2"}, func() []ratelimit.UsageRow { return nil })
	p := tr.Policy()
	for i := range p.Overrides {
		if p.Overrides[i].Realm == "cn" && p.Overrides[i].Model == "m1" {
			p.Overrides[i].OnHit = ratelimit.OnHitHold
		}
	}
	if _, err := tr.Save(p); err != nil {
		t.Fatal(err)
	}
	h := newSwitchHandler(tr, up.client(), 3)
	h.cfg.Pool.SetStrategy(pool.StrategySequentialExhaust)
	rec := doFallbackChat(h, "m1")
	if rec.Code != http.StatusTooManyRequests && rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	for _, m := range up.seenModels() {
		if m == "m2" {
			t.Fatalf("on_hit=hold 不应走备用模型，实际序列=%v", up.seenModels())
		}
	}
}

func TestHoldLocalQuotaWithChainReturns429(t *testing.T) {
	up := &switchUpstream{replies: []struct {
		status int
		body   string
	}{{200, okChatSSE}}}
	tr := newSwitchTracker(t, ratelimit.OrderAccountFirst, []string{"m2"}, func() []ratelimit.UsageRow {
		return []ratelimit.UsageRow{
			{Realm: "cn", UID: "u1", Model: "m1", Tokens: 200_000_000},
			{Realm: "cn", UID: "u2", Model: "m1", Tokens: 200_000_000},
		}
	})
	p := tr.Policy()
	for i := range p.Overrides {
		if p.Overrides[i].Realm == "cn" && p.Overrides[i].Model == "m1" {
			p.Overrides[i].OnHit = ratelimit.OnHitHold
		}
	}
	if _, err := tr.Save(p); err != nil {
		t.Fatal(err)
	}
	h := newSwitchHandler(tr, up.client(), 2)
	rec := doFallbackChat(h, "m1")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if len(up.seenModels()) != 0 {
		t.Fatalf("on_hit=hold + 本地全满不应打上游或备用模型，实际 %v", up.seenModels())
	}
}
