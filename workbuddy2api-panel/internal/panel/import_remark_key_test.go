package panel

// 导入侧的两条上游语义（#373：`4ba936cb`）：
//   1. 备份里带备注（remark / note）就写回本地备注；**备份没带就绝不清空本地**。
//   2. 单键静态 API Key（ck_/pt_，常见于 BuddyRelay 一类导出）也要能导入，
//      uid 缺省时按 addAPIKey 同一口径派生成 apikey-<id>。
//
// 变异判据：删掉 commit 里的 SetRemark → 用例 1、2 红；把 rt=="" 的静态 Key 分支
// 改回「一律拒掉」→ 用例 3 红。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func importOne(t *testing.T, p *Panel, filename, payload string) (imported, skipped int, errs []string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	mw.Close()
	req := httptest.NewRequest("POST", "/panel/api/import/cockpit", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	p.importCockpit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Imported int      `json:"imported"`
		Skipped  int      `json:"skipped"`
		Errors   []string `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v (%s)", err, rec.Body.String())
	}
	return out.Imported, out.Skipped, out.Errors
}

// TestImportCockpitWritesRemark 备份带 remark 时写回备注（运维手写的说明跨实例迁移要跟着走）。
func TestImportCockpitWritesRemark(t *testing.T) {
	p := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir()})
	payload := `[{"id":"1","uid":"u-r1","nickname":"N1","access_token":"AT-r1",
	  "refresh_token":"RT-r1","expires_at":4102444800000,"domain":"workbuddy.cn",
	  "remark":"甲方专用"}]`
	imported, skipped, errs := importOne(t, p, "exp.json", payload)
	if imported != 1 || skipped != 0 {
		t.Fatalf("imported=%d skipped=%d errs=%v", imported, skipped, errs)
	}
	st, ok := p.cfg.Pool.Status("u-r1")
	if !ok {
		t.Fatal("账号应在池里")
	}
	if st.Remark != "甲方专用" {
		t.Fatalf("备注没写回: %q", st.Remark)
	}
}

// TestImportCockpitNoteKeyAndKeepsLocal 两种键名同义（remark / note）；备份没带备注时
// 必须保留本地备注 —— 覆盖导入的是凭证，不是备注。
func TestImportCockpitNoteKeyAndKeepsLocal(t *testing.T) {
	p := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir()})
	base := `[{"id":"1","uid":"u-r2","nickname":"N2","access_token":"AT-r2",
	  "refresh_token":"RT-r2","expires_at":4102444800000,"domain":"workbuddy.cn"%s}]`

	// 先导一次带 note 的：note 与 remark 同义。
	if imported, skipped, errs := importOne(t, p, "e1.json", fmt.Sprintf(base, `,"note":"来自 note 键"`)); imported != 1 || skipped != 0 {
		t.Fatalf("imported=%d skipped=%d errs=%v", imported, skipped, errs)
	}
	if st, _ := p.cfg.Pool.Status("u-r2"); st.Remark != "来自 note 键" {
		t.Fatalf("note 键应映射成备注: %q", st.Remark)
	}

	// 本地改成别的备注，再导一次**不带备注**的同一份备份：本地不能被清空。
	p.cfg.Pool.SetRemark("u-r2", "本地手写")
	if imported, _, errs := importOne(t, p, "e2.json", fmt.Sprintf(base, "")); imported != 1 {
		t.Fatalf("二次导入 imported=%d errs=%v", imported, errs)
	}
	if st, _ := p.cfg.Pool.Status("u-r2"); st.Remark != "本地手写" {
		t.Fatalf("备份没带备注却把本地清空了: %q", st.Remark)
	}
}

// TestImportCockpitAcceptsStaticAPIKey 单键静态 Key（无 refresh_token、无 uid）要能导入，
// uid 由 key 的 id 段派生；没有 RT 可轮换，所以不参与覆盖求证。
func TestImportCockpitAcceptsStaticAPIKey(t *testing.T) {
	p := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir()})
	payload := `[{"id":"k1","token":"ck_abc123.secret-part","remark":"静态 Key"}]`
	imported, skipped, errs := importOne(t, p, "keys.json", payload)
	if imported != 1 || skipped != 0 {
		t.Fatalf("静态 Key 导入被拒: imported=%d skipped=%d errs=%v", imported, skipped, errs)
	}
	if got := p.cfg.Pool.AuthByUID("apikey-abc123"); got == nil {
		t.Fatalf("应按 apikey-<id> 派生 uid，池里没有；现有 uid=%v", uidsOf(p))
	} else if !got.IsAPIKey() {
		t.Fatalf("导入的账号应被判为静态 Key: %q", got.AccessTokenValue())
	}
	if st, ok := p.cfg.Pool.Status("apikey-abc123"); !ok || st.Remark != "静态 Key" {
		t.Fatalf("静态 Key 的备注同样要写回: ok=%v %+v", ok, st)
	}
}

// TestImportCockpitRejectsOAuthTokenWithoutRefresh 普通 OAuth access token 单独出现
// （有 at 无 rt）仍要拒掉：它无法刷新，导进来就是一个很快会死的号。
func TestImportCockpitRejectsOAuthTokenWithoutRefresh(t *testing.T) {
	p := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir()})
	payload := `[{"id":"o1","uid":"u-oauth","access_token":"plain-oauth-token","domain":"workbuddy.cn"}]`
	imported, skipped, errs := importOne(t, p, "oauth.json", payload)
	if imported != 0 || skipped != 1 {
		t.Fatalf("缺 refresh_token 的 OAuth 凭据应被拒: imported=%d skipped=%d errs=%v", imported, skipped, errs)
	}
}

func uidsOf(p *Panel) []string {
	out := []string{}
	for _, st := range p.cfg.Pool.List() {
		out = append(out, st.UID)
	}
	return out
}
