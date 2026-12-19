package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func mkRealmAuth(uid, realm string) *auth.Auth {
	domain := "www.codebuddy.cn"
	if realm == "global" {
		domain = "www.workbuddy.ai"
	}
	return &auth.Auth{UID: uid, AccessToken: "at-" + uid, ExpiresAt: time.Now().Add(24 * time.Hour).Unix(), Domain: domain}
}

// Status 透出在途上限：面板「3 / 3 满」判定的唯一依据。
func TestStatusInFlightMaxFollowsRealm(t *testing.T) {
	p := New("")
	p.Add(mkRealmAuth("cn1", "cn"))
	p.Add(mkRealmAuth("g1", "global"))
	p.SetMaxInFlight(5)
	p.SetMaxInFlightGlobal(2)
	get := func(uid string) int {
		s, ok := p.Status(uid)
		if !ok {
			t.Fatalf("uid %s 不在 Status 里", uid)
		}
		return s.InFlightMax
	}
	if got := get("cn1"); got != 5 {
		t.Fatalf("cn 上限 = %d, want 5", got)
	}
	if got := get("g1"); got != 2 {
		t.Fatalf("global 上限 = %d, want 2", got)
	}
}

func TestStatusInFlightMaxUnlimited(t *testing.T) {
	p := New("")
	p.Add(mkRealmAuth("cn1", "cn"))
	p.SetMaxInFlight(0)
	s, ok := p.Status("cn1")
	if !ok {
		t.Fatal("账号应在 Status 里")
	}
	if s.InFlightMax != 0 {
		t.Fatalf("不限时 InFlightMax = %d, want 0", s.InFlightMax)
	}
}
