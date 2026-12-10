package ratelimit

import (
	"path/filepath"
	"testing"
	"time"
)

func switchDeps() Deps {
	return Deps{
		Now: func() time.Time { return time.Unix(1_800_000_000, 0) },
		Accounts: func() []Account {
			return []Account{
				{UID: "a", Realm: "cn", Credits: 10},
				{UID: "b", Realm: "cn", Credits: 10},
			}
		},
		Realms: func() []string { return []string{"cn"} },
		Models: func(string) []string { return []string{"m1", "m2"} },
		Rates:  func(string) map[string]string { return map[string]string{"m1": "1", "m2": "2"} },
		Usage: func(time.Duration) []UsageRow {
			return []UsageRow{
				{Realm: "cn", UID: "a", Model: "m1", Tokens: 60},
				{Realm: "cn", UID: "b", Model: "m1", Tokens: 10},
			}
		},
	}
}

func TestAccountOverrideAndPartialIsDisplayOnly(t *testing.T) {
	p := Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 100,
		AccountOverrides: []AccountOverride{{UID: "a", Token: 50}},
		OnHit:            OnHitDegrade,
	})}
	v := Build(p, switchDeps())
	row := rowOf(t, v, "cn", "m1")
	if row.Quota.TokenPerPool != 150 {
		t.Fatalf("池级配额应按账号例外求和 = 150，得到 %d", row.Quota.TokenPerPool)
	}
	var a, b AccountRow
	for _, ar := range row.Accounts {
		if ar.UID == "a" {
			a = ar
		}
		if ar.UID == "b" {
			b = ar
		}
	}
	if a.QuotaTokens != 50 || b.QuotaTokens != 100 {
		t.Fatalf("单号例外没有落到账号行：a=%+v b=%+v", a, b)
	}
	if !a.Limited || b.Limited {
		t.Fatalf("只应 a 到线：a.Limited=%v b.Limited=%v", a.Limited, b.Limited)
	}
	if row.LimitState != "partial" {
		t.Fatalf("一个号到线应为 partial，得到 %q", row.LimitState)
	}
	if d := DecisionOf(row); d.Action != "" {
		t.Fatalf("partial 只跳过该号，不能整行降级/停派，得到 %+v", d)
	}
}

func TestQuotaResetRestartsLocalUsage(t *testing.T) {
	now := time.Now()
	var sinceRows []UsageRow
	d := switchDeps()
	d.Now = func() time.Time { return now }
	d.Usage = func(time.Duration) []UsageRow {
		return []UsageRow{{Realm: "cn", UID: "a", Model: "m1", Tokens: 160}}
	}
	d.UsageSince = func(time.Time, time.Duration) []UsageRow { return sinceRows }
	tr := NewTracker(TrackerConfig{Path: filepath.Join(t.TempDir(), "limits.json"), Deps: d})
	if _, err := tr.Save(Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 100,
	})}); err != nil {
		t.Fatal(err)
	}
	if ex := tr.ExcludedAccounts("cn", "m1"); !ex["a"] {
		t.Fatalf("重置前 a 应被本地配额排除，得到 %+v", ex)
	}

	tr.RecordQuotaReset("cn", "a", "m1", now.Add(-time.Minute))
	tr.Refresh()
	if ex := tr.ExcludedAccounts("cn", "m1"); ex["a"] {
		t.Fatalf("6004 重置后旧 160M 不应继续排除 a，得到 %+v", ex)
	}

	sinceRows = []UsageRow{{Realm: "cn", UID: "a", Model: "m1", Tokens: 120}}
	tr.Refresh()
	if ex := tr.ExcludedAccounts("cn", "m1"); !ex["a"] {
		t.Fatalf("重置后新用量 120 超过 100，应重新排除 a，得到 %+v", ex)
	}
}

func TestTrackerExcludedAccountsAndOrder(t *testing.T) {
	tr := NewTracker(TrackerConfig{Path: filepath.Join(t.TempDir(), "limits.json"), Deps: switchDeps()})
	_, err := tr.Save(Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 100,
		AccountOverrides: []AccountOverride{{UID: "a", Token: 50}},
		LimitOrder:       OrderModelFirst,
	})})
	if err != nil {
		t.Fatal(err)
	}
	ex := tr.ExcludedAccounts("cn", "m1")
	if !ex["a"] || ex["b"] {
		t.Fatalf("排除集应只含 a，得到 %+v", ex)
	}
	if !tr.AccountQuotaExceeded("cn", "m1", "a") || tr.AccountQuotaExceeded("cn", "m1", "b") {
		t.Fatal("账号配额判定不对")
	}
	if got := tr.LimitOrder("cn", "m1"); got != OrderModelFirst {
		t.Fatalf("order = %q, want model_first", got)
	}
	if tr.LocalQuotaExhausted("cn", "m1") {
		t.Fatal("只有 a 到线，不应判全满")
	}
	if got := tr.RoutableAccounts("cn", "m1"); got != 2 {
		t.Fatalf("可路由账号数 = %d, want 2", got)
	}
	if got := tr.RoutableAccounts("cn", "unknown"); got != 0 {
		t.Fatalf("未知模型可路由账号数 = %d, want 0", got)
	}
}

func TestPassthroughDoesNotExcludeOverQuota(t *testing.T) {
	tr := NewTracker(TrackerConfig{Path: filepath.Join(t.TempDir(), "limits.json"), Deps: switchDeps()})
	_, err := tr.Save(Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 50, OnHit: OnHitPassthrough,
	})})
	if err != nil {
		t.Fatal(err)
	}
	if ex := tr.ExcludedAccounts("cn", "m1"); len(ex) != 0 {
		t.Fatalf("passthrough 不应跳过超配额账号，得到 %+v", ex)
	}
	if tr.LocalQuotaExhausted("cn", "m1") {
		t.Fatal("passthrough 不应把模型判成全满")
	}
}

func TestOnlyObserveDisablesLocalEnforcement(t *testing.T) {
	tr := NewTracker(TrackerConfig{Path: filepath.Join(t.TempDir(), "limits.json"), Deps: switchDeps()})
	if _, err := tr.Save(Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 5,
	})}); err != nil {
		t.Fatal(err)
	}
	if ex := tr.ExcludedAccounts("cn", "m1"); len(ex) != 2 {
		t.Fatalf("生效时两个号都应被排除，得到 %+v", ex)
	}
	if d := tr.Decide("cn", "m1"); d.Action == "" {
		t.Fatal("生效时全满应有本地 429 判定")
	}
	if _, err := tr.SetOnlyObserve(true); err != nil {
		t.Fatal(err)
	}
	if ex := tr.ExcludedAccounts("cn", "m1"); len(ex) != 0 {
		t.Fatalf("仅观察时不应跳过账号，得到 %+v", ex)
	}
	if tr.AccountQuotaExceeded("cn", "m1", "a") {
		t.Fatal("仅观察时账号不应被判超配额")
	}
	if tr.LocalQuotaExhausted("cn", "m1") {
		t.Fatal("仅观察时不应判全满")
	}
	if d := tr.Decide("cn", "m1"); d.Action != "" {
		t.Fatalf("仅观察时不应本地拦截，得到 %+v", d)
	}
	if _, err := tr.SetOnlyObserve(false); err != nil {
		t.Fatal(err)
	}
	if ex := tr.ExcludedAccounts("cn", "m1"); len(ex) != 2 {
		t.Fatalf("切回生效应恢复排除，得到 %+v", ex)
	}
}

func TestSetLimitOrderDefaultAndOverride(t *testing.T) {
	tr := NewTracker(TrackerConfig{Path: filepath.Join(t.TempDir(), "limits.json"), Deps: switchDeps()})
	if _, err := tr.SetLimitOrder("", "", OrderModelFirst); err != nil {
		t.Fatal(err)
	}
	if got := EffectiveLimit(tr.Policy(), "cn", "m1").LimitOrder; got != OrderModelFirst {
		t.Fatalf("默认 order = %q, want model_first", got)
	}
	if _, err := tr.SetLimitOrder("cn", "m1", OrderAccountFirst); err != nil {
		t.Fatal(err)
	}
	if got := EffectiveLimit(tr.Policy(), "cn", "m1").LimitOrder; got != OrderAccountFirst {
		t.Fatalf("覆盖 order = %q, want account_first", got)
	}
	if got := EffectiveLimit(tr.Policy(), "cn", "m2").LimitOrder; got != OrderModelFirst {
		t.Fatalf("未覆盖模型应继承 model_first，得到 %q", got)
	}
}

func TestTokenQuotaPctFollowsAdaptedQuota(t *testing.T) {
	deps := switchDeps()
	now := deps.Now()
	deps.Accounts = func() []Account {
		return []Account{{
			UID: "a", Realm: "cn",
			RateLimited: []RateLimit{{Model: "m1", Until: now.Add(time.Hour), Kind: "6004"}},
		}}
	}
	deps.Usage = func(time.Duration) []UsageRow {
		return []UsageRow{{Realm: "cn", UID: "a", Model: "m1", Tokens: 180_000_000}}
	}
	p := Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPct: 90, OnHit: OnHitHold,
	})}
	v := Build(p, deps)
	row := rowOf(t, v, "cn", "m1")
	// 200M 先按 6004 收紧到 198M，再乘 90% = 178.2M。
	if got := row.Quota.TokenPerAccount; got != 178_200_000 {
		t.Fatalf("token 配额 = %d, want 178200000", got)
	}
	if row.Quota.TokenQuotaPct != 90 {
		t.Fatalf("pct = %d, want 90", row.Quota.TokenQuotaPct)
	}
	if row.Quota.TokenPerPool != 178_200_000 {
		t.Fatalf("池级配额 = %d, want 178200000", row.Quota.TokenPerPool)
	}
}

func TestTokenQuotaPctAppliesToExplicitQuota(t *testing.T) {
	p := Policy{Default: Normalize(ModelLimit{
		Source: SourceManual, TokenQuotaPerAccount: 180_000_000, TokenQuotaPct: 90,
	})}
	v := Build(p, switchDeps())
	row := rowOf(t, v, "cn", "m1")
	if row.Quota.Inferred {
		t.Fatal("显式配额不应标成推算")
	}
	if got := row.Quota.TokenPerAccount; got != 162_000_000 {
		t.Fatalf("180M × 90%% = 162M，得到 %d", got)
	}
	if row.Quota.TokenQuotaPct != 90 {
		t.Fatalf("pct = %d, want 90", row.Quota.TokenQuotaPct)
	}
}
