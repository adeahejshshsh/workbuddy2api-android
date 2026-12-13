package panel

import (
	"path/filepath"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

// 面板重登同一 uid 之后，「不可续期」标记必须撤掉（issue #370）。
//
// 现场：重登成功（新 AT/RT 落盘）后面板仍显示 renew_dead，因为重登走的是
// saveLoginAuth → Pool.Add，而 Add 对已在池的号是原地复用旧 entry（只换 e.a），
// renewDead 与 12153 连坐计数原样留着。
//
// 变异判据：删掉 saveLoginAuth 里的 ClearSessionDead，本用例红。
func TestSaveLoginAuthClearsRenewDead(t *testing.T) {
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 1000})
	p.MarkRenewDead("u1", "revoked")
	p.NoteSessionDead("u1")
	if st, _ := p.Status("u1"); !st.RenewDead || st.SessionDeadFails != 1 {
		t.Fatalf("前置状态不对：%+v", st)
	}

	dir := t.TempDir()
	pn := New(Config{Pool: p, AuthDir: dir})
	fresh := &auth.Auth{UID: "u1", AccessToken: "at2", ExpiresAt: 2000, FilePath: filepath.Join(dir, "workbuddy-u1.json")}
	if _, err := pn.saveLoginAuth(fresh); err != nil {
		t.Fatal(err)
	}

	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("重登后号应仍在池里")
	}
	if st.RenewDead || st.RenewDeadKind != "" || st.SessionDeadFails != 0 {
		t.Fatalf("重登后不该再挂 renew_dead / 12153 计数：%+v", st)
	}
	if pn.cfg.Pool.AuthByUID("u1").AccessTokenValue() != "at2" {
		t.Fatal("应换上新的 AT")
	}
}
