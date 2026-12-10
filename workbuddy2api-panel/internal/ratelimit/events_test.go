package ratelimit

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLimitEventPersistsAndSorts(t *testing.T) {
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "limit_events.json")
	tr := NewTracker(TrackerConfig{
		Path:      filepath.Join(dir, "limits.json"),
		EventPath: eventPath,
		Deps:      switchDeps(),
	})
	now := time.Now()
	tr.RecordLimitEvent(LimitEvent{
		At: now.Add(-time.Minute), Realm: "cn", UID: "a", Model: "m1",
		Source: "upstream_6004", Tokens: 120, Credits: 1.5, CreditSamples: 1,
	})
	tr.RecordLimitEvent(LimitEvent{
		At: now, Realm: "cn", UID: "b", Model: "m1",
		Source: "upstream_429", Tokens: 80,
	})

	events := tr.Events()
	if len(events) != 2 {
		t.Fatalf("事件数 = %d, want 2: %+v", len(events), events)
	}
	if events[0].UID != "b" || events[1].UID != "a" {
		t.Fatalf("事件应按新→旧排序，得到 %+v", events)
	}

	reloaded := NewTracker(TrackerConfig{
		Path:      filepath.Join(dir, "limits.json"),
		EventPath: eventPath,
		Deps:      switchDeps(),
	})
	if got := reloaded.Events(); len(got) != 2 || got[0].UID != "b" {
		t.Fatalf("事件账本重启后未恢复: %+v", got)
	}
}

func TestSetAccountQuotaCreatesAndRemovesOverride(t *testing.T) {
	dir := t.TempDir()
	tr := NewTracker(TrackerConfig{Path: filepath.Join(dir, "limits.json"), Deps: switchDeps()})
	if _, err := tr.Save(Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 100,
	})}); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.SetAccountQuota("cn", "m1", "a", 50); err != nil {
		t.Fatal(err)
	}
	row, ok := tr.RowOf("cn", "m1")
	if !ok {
		t.Fatal("找不到 m1 行")
	}
	var got int64
	for _, a := range row.Accounts {
		if a.UID == "a" {
			got = a.QuotaTokens
		}
	}
	if got != 50 {
		t.Fatalf("a 的单号配额 = %d, want 50", got)
	}
	if _, err := tr.SetAccountQuota("cn", "m1", "a", 0); err != nil {
		t.Fatal(err)
	}
	row, _ = tr.RowOf("cn", "m1")
	for _, a := range row.Accounts {
		if a.UID == "a" && a.QuotaTokens != 100 {
			t.Fatalf("删除例外后 a 应回到 100，得到 %d", a.QuotaTokens)
		}
	}
}

func TestUsageSnapshotKeepsCreditSamples(t *testing.T) {
	d := switchDeps()
	d.Usage = func(time.Duration) []UsageRow {
		return []UsageRow{{
			Realm: "cn", UID: "a", Model: "m1",
			Tokens: 60, Credits: 12.5, CreditSamples: 3,
		}}
	}
	tr := NewTracker(TrackerConfig{Path: filepath.Join(t.TempDir(), "limits.json"), Deps: d})
	got := tr.UsageSnapshot("cn", "a", "m1")
	if got.Tokens != 60 || got.Credits != 12.5 || got.CreditSamples != 3 {
		t.Fatalf("UsageSnapshot = %+v, want tokens=60 credits=12.5 samples=3", got)
	}
}

func TestAccountRowSplitsUpstreamAndLocalSource(t *testing.T) {
	d := switchDeps()
	now := time.Unix(1_800_000_000, 0)
	d.Now = func() time.Time { return now }
	d.Accounts = func() []Account {
		return []Account{{
			UID: "a", Realm: "cn", Credits: 10,
			RateLimited: []RateLimit{{Model: "m1", Kind: "6004", Until: now.Add(time.Hour), Reason: `{"code":6004}`}},
		}, {UID: "b", Realm: "cn", Credits: 10}}
	}
	d.Usage = func(time.Duration) []UsageRow {
		return []UsageRow{
			{Realm: "cn", UID: "a", Model: "m1", Tokens: 60, CreditSamples: 2, Credits: 4},
			{Realm: "cn", UID: "b", Model: "m1", Tokens: 10},
		}
	}
	v := Build(Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 50,
	})}, d)
	row := rowOf(t, v, "cn", "m1")
	var a AccountRow
	for _, ar := range row.Accounts {
		if ar.UID == "a" {
			a = ar
		}
	}
	if !a.UpstreamLimited || !a.LocalLimited || a.LimitSource != "upstream_6004" {
		t.Fatalf("a 来源拆分错误: %+v", a)
	}
	if row.UpstreamLimitedAccounts != 1 || row.LocalLimitedAccounts != 1 {
		t.Fatalf("行来源计数错误: up=%d local=%d", row.UpstreamLimitedAccounts, row.LocalLimitedAccounts)
	}
}

func TestUpstreamLimitSource(t *testing.T) {
	if got := upstreamLimitSource("6004", "quota"); got != "upstream_6004" {
		t.Fatalf("6004 kind = %q", got)
	}
	if got := upstreamLimitSource("rate_limit", `{"code":6004,"msg":"x"}`); got != "upstream_6004" {
		t.Fatalf("6004 reason = %q", got)
	}
	if got := upstreamLimitSource("429", "too many requests"); got != "upstream_429" {
		t.Fatalf("429 = %q", got)
	}
}
