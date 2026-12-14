package panel

// 导入前批次备份 + 整批回滚（上游 #362 的备份部分）。
//
// 这是「导错了能不能救回来」的唯一保障，所以用例直接走真实写盘：
// 覆盖导入 → 凭据文件被换掉 → 回滚 → 文件字节级回到原来那份。
//
// 三个契约：
//   - 备份发生在**任何写盘之前**，备份失败整批中止；
//   - 回滚还原凭据文件 + 池成员 + 分组/备注，且**不**还原冷却剩余时间
//     （时间衰减量按回滚那一刻重算）；
//   - 同一批次重复回滚 409（避免把「已还原」的批次再按旧快照覆盖一次新数据）。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func backupPanel(t *testing.T) (*Panel, *pool.Pool, string, *auth.Auth) {
	t.Helper()
	dir := t.TempDir()
	pl := pool.New("")
	a := &auth.Auth{UID: "u-1", AccessToken: "AT-ORIG", RefreshToken: "RT-ORIG",
		ExpiresAt: 1893456000, Domain: "www.codebuddy.cn", Nickname: "orig"}
	a.FilePath = filepath.Join(dir, "workbuddy-u-1.json")
	if err := a.SaveAtomic(); err != nil {
		t.Fatalf("写初始凭据: %v", err)
	}
	pl.Add(a)
	return New(Config{Version: "test", Pool: pl, AuthDir: dir, AdminAPIKey: "k"}), pl, dir, a
}

func importOverwrite(t *testing.T, pn *Panel) map[string]any {
	t.Helper()
	// expires_at 比原件更晚：池内 upsert 的判据是「ExpiresAt 更大才算新」（W4-12），
	// 相同有效期会被当成旧副本静默丢弃 —— 那样这个用例就测不到「覆盖」。
	payload := `[{"uid":"u-1","access_token":"AT-NEW","refresh_token":"RT-NEW",` +
		`"expires_at":1893459600,"domain":"www.codebuddy.cn","nickname":"new"}]`
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte(payload))
	mw.Close()
	req := httptest.NewRequest("POST", "/panel/api/import/cockpit", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	pn.importCockpit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("导入失败 code=%d body=%s", rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func panelPost(t *testing.T, pn *Panel, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", target, bytes.NewReader([]byte(body)))
	req.Header.Set("Authorization", "Bearer k")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, req)
	return rec
}

func TestImportBackupThenRollbackRestoresFile(t *testing.T) {
	pn, pl, dir, a := backupPanel(t)
	path := a.FilePath
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	res := importOverwrite(t, pn)
	backupID, _ := res["backup_id"].(string)
	if backupID == "" || !transferBackupIDRe.MatchString(backupID) {
		t.Fatalf("导入应回 backup_id，got %v", res["backup_id"])
	}

	// 文件确实被覆盖了（否则这个用例证明不了任何事）。
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(orig, after) {
		t.Fatal("导入后凭据文件应已变化")
	}
	if got := pl.AuthByUID("u-1").RefreshTokenValue(); got != "RT-NEW" {
		t.Fatalf("池里应是新 RT，got %q", got)
	}

	// 列表能看到这一批。
	req := httptest.NewRequest("GET", "/panel/api/accounts/transfer/backups", nil)
	req.Header.Set("Authorization", "Bearer k")
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("列表 code=%d body=%s", rec.Code, rec.Body)
	}
	var list struct {
		Backups []struct {
			BackupID string `json:"backup_id"`
			Accounts int    `json:"accounts"`
		} `json:"backups"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Backups) != 1 || list.Backups[0].BackupID != backupID || list.Backups[0].Accounts != 1 {
		t.Fatalf("列表不对：%+v", list.Backups)
	}

	// 回滚：文件字节级回到原来那份。
	rec = panelPost(t, pn, "/panel/api/accounts/transfer/rollback",
		fmt.Sprintf(`{"backup_id":%q}`, backupID))
	if rec.Code != http.StatusOK {
		t.Fatalf("回滚 code=%d body=%s", rec.Code, rec.Body)
	}
	var rb map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &rb)
	if rb["ok"] != true || rb["restored"] != float64(1) {
		t.Fatalf("回滚结果不对：%v", rb)
	}
	restored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(orig, restored) {
		t.Fatalf("回滚后文件应与原来一致：\n got=%s\nwant=%s", restored, orig)
	}
	if got := pl.AuthByUID("u-1").RefreshTokenValue(); got != "RT-ORIG" {
		t.Fatalf("池里应回到原 RT，got %q", got)
	}

	// 重复回滚：409（不能拿旧快照再覆盖一次新数据）。
	rec = panelPost(t, pn, "/panel/api/accounts/transfer/rollback",
		fmt.Sprintf(`{"backup_id":%q}`, backupID))
	if rec.Code != http.StatusConflict {
		t.Fatalf("重复回滚应 409，got %d body=%s", rec.Code, rec.Body)
	}
	_ = dir
}

// TestRollbackRemovesNewlyImportedAccounts 本次新建的号：回滚 = 出池 + 删文件。
func TestRollbackRemovesNewlyImportedAccounts(t *testing.T) {
	dir := t.TempDir()
	pl := pool.New("")
	pn := New(Config{Version: "test", Pool: pl, AuthDir: dir, AdminAPIKey: "k"})

	payload := `[{"uid":"u-9","access_token":"AT-9","refresh_token":"RT-9",` +
		`"expires_at":1893456000,"domain":"www.codebuddy.cn","nickname":"nine"}]`
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "accounts.json")
	_, _ = fw.Write([]byte(payload))
	mw.Close()
	req := httptest.NewRequest("POST", "/panel/api/import/cockpit", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	pn.importCockpit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("导入 code=%d body=%s", rec.Code, rec.Body)
	}
	var res map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	id, _ := res["backup_id"].(string)
	if id == "" {
		t.Fatal("应回 backup_id")
	}
	if _, ok := pl.Status("u-9"); !ok {
		t.Fatal("导入后池里应有 u-9")
	}
	file := pl.AuthByUID("u-9").FilePath

	rec = panelPost(t, pn, "/panel/api/accounts/transfer/rollback", fmt.Sprintf(`{"backup_id":%q}`, id))
	if rec.Code != http.StatusOK {
		t.Fatalf("回滚 code=%d body=%s", rec.Code, rec.Body)
	}
	if _, ok := pl.Status("u-9"); ok {
		t.Fatal("回滚后新建号应出池")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("回滚后凭据文件应被删除（err=%v）", err)
	}
}

// TestRollbackRejectsBadID backup_id 格式不对直接 400（不能拿它去拼路径）。
func TestRollbackRejectsBadID(t *testing.T) {
	pn := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir(), AdminAPIKey: "k"})
	rec := panelPost(t, pn, "/panel/api/accounts/transfer/rollback", `{"backup_id":"../../etc"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code=%d want 400", rec.Code)
	}
}
