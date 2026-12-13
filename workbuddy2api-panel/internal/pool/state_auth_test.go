package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestAuthStateOf 锁死 authStateOf 的枚举映射。
//
// 这个函数是监控、告警、面板三方共用的唯一判据（不要再各自解析 reason 文案），
// 所以用表驱动把它钉死：改判据就必须改这张表，评审也一眼能看出语义变化。
func TestAuthStateOf(t *testing.T) {
	cases := []struct {
		name string
		e    *entry
		want string
	}{
		{"正常", &entry{}, "ok"},
		{"禁用-11140 风控", &entry{disabled: true, reason: "403 code 11140 restricted"}, "restricted"},
		{"禁用-unusual activity", &entry{disabled: true, reason: "unusual activity detected"}, "restricted"},
		{"禁用-违规", &entry{disabled: true, reason: "账号违规被封禁"}, "restricted"},
		{"禁用-session 失效", &entry{disabled: true, reason: "12153 session dead"}, "reauth"},
		{"禁用-refresh 失效", &entry{disabled: true, reason: "refresh token revoked"}, "reauth"},
		{"禁用-需重新登录", &entry{disabled: true, reason: "登录态失效，请重新登录"}, "reauth"},
		{"禁用-其它原因", &entry{disabled: true, reason: "manual"}, "disabled"},
		{"RT 已死但 AT 有效", &entry{renewDead: true}, "renew_dead"},
		{"累计 401 未达阈值", &entry{sessionDeadFails: 2}, "session_dead"},
		{"禁用优先于 renewDead", &entry{disabled: true, reason: "refresh token revoked", renewDead: true}, "reauth"},
	}
	for _, c := range cases {
		if got := authStateOf(c.e); got != c.want {
			t.Errorf("%s: authStateOf=%q want %q", c.name, got, c.want)
		}
	}
}

// TestAuthSummaryCounts 验证 AuthSummary 的分桶口径。
//
// 关键不变量：
//   - reauth/restricted 只数**已禁用**的号，且互斥（restricted 优先）
//   - renew_dead 只数**未禁用**的号，AT 剩余寿命进 7d/3d 桶
//   - session_dead 只数未禁用、且计数 > 0 的号
//   - zero_credit 是 credits<=0；low_credit 是 0<credits<50
func TestAuthSummaryCounts(t *testing.T) {
	p := New("")
	now := time.Now()

	// 2 个待重登（禁用 + session 类原因）
	p.Add(&auth.Auth{UID: "reauth1"})
	p.Add(&auth.Auth{UID: "reauth2"})
	p.Disable("reauth1", "12153 session dead")
	p.Disable("reauth2", "refresh token revoked")

	// 1 个封禁
	p.Add(&auth.Auth{UID: "banned"})
	p.Disable("banned", "403 code 11140 restricted")

	// 1 个 RT 已死、AT 还剩 5 天 → 进 7d，不进 3d
	p.Add(&auth.Auth{UID: "renewdead", ExpiresAt: now.Add(5 * 24 * time.Hour).Unix()})
	p.MarkRenewDead("renewdead", "revoked")
	p.SetCredits("renewdead", 1000, 0) // 排除额度分层干扰

	// 1 个 RT 已死、AT 还剩 2 天 → 7d 和 3d 都进
	p.Add(&auth.Auth{UID: "renewdead3d", ExpiresAt: now.Add(2 * 24 * time.Hour).Unix()})
	p.MarkRenewDead("renewdead3d", "revoked")
	p.SetCredits("renewdead3d", 1000, 0)

	// 1 个未禁用但累计了 401
	p.Add(&auth.Auth{UID: "session"})
	p.NoteSessionDead("session")
	p.SetCredits("session", 1000, 0)

	// 额度分层：0 分 / 49 分 / 50 分
	p.Add(&auth.Auth{UID: "zero"})
	p.SetCredits("zero", 0, 0)
	p.Add(&auth.Auth{UID: "low"})
	p.SetCredits("low", 49, 0)
	p.Add(&auth.Auth{UID: "exact50"})
	p.SetCredits("exact50", 50, 0)

	s := p.AuthSummary()
	if s.ReauthRequired != 2 {
		t.Errorf("reauth_required=%d want 2", s.ReauthRequired)
	}
	if s.Restricted != 1 {
		t.Errorf("restricted=%d want 1", s.Restricted)
	}
	if s.RenewDead != 2 {
		t.Errorf("renew_dead=%d want 2", s.RenewDead)
	}
	if s.AccessExpiring7d != 2 {
		t.Errorf("access_expiring_7d=%d want 2", s.AccessExpiring7d)
	}
	if s.AccessExpiring3d != 1 {
		t.Errorf("access_expiring_3d=%d want 1", s.AccessExpiring3d)
	}
	if s.SessionDead != 1 {
		t.Errorf("session_dead=%d want 1", s.SessionDead)
	}
	if s.ZeroCredit != 1 {
		t.Errorf("zero_credit=%d want 1（只有显式 0 分那个）", s.ZeroCredit)
	}
	if s.LowCredit != 1 {
		t.Errorf("low_credit=%d want 1 (49 分算低分，50 分不算)", s.LowCredit)
	}
}

// TestAuthSummaryEmptyPool 空池不能 panic，也不能给出非零债务。
func TestAuthSummaryEmptyPool(t *testing.T) {
	s := New("").AuthSummary()
	if s.ReauthRequired != 0 || s.Restricted != 0 || s.RenewDead != 0 ||
		s.SessionDead != 0 || s.AccessExpiring7d != 0 || s.AccessExpiring3d != 0 {
		t.Fatalf("空池应为零值: %+v", s)
	}
}
