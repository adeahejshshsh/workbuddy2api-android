package panel

// 账号搬运的 ZIP 形态与逐个勾选（上游 #362）。
//
// 为什么这些边界必须钉：
//   - 成员名是**用户可控输入**：`../` 与绝对路径在解包时就是任意文件写；
//   - 符号链接会被 archive/zip 当成内容读出来（读到的是目标路径字符串），
//     拿它当账号 JSON 只会变成一条看不懂的 400；
//   - 解压炸弹：成员数/单成员/解包总量三道闸都在**读取前**判；
//   - 勾选索引越界必须报错 —— 静默忽略会让用户以为「勾了 3 个只进来 2 个」。

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"os"
	"net/http/httptest"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func TestTransferZipRoundTrip(t *testing.T) {
	pkg, err := buildTransferZip([]transferEntry{
		{name: "accounts.json", data: []byte(`[{"uid":"u1"}]`)},
		{name: "_manifest.tsv", data: []byte("id\tnickname\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !isZipBytes(pkg) {
		t.Fatal("导出结果应带 ZIP 魔数")
	}
	entries, err := readTransferArchive(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].name != "accounts.json" {
		t.Fatalf("只应读回 JSON 成员：%+v", entries)
	}
	if string(entries[0].data) != `[{"uid":"u1"}]` {
		t.Fatalf("内容不一致：%q", entries[0].data)
	}
}

func TestReadTransferArchiveRejectsUnsafe(t *testing.T) {
	cases := []struct{ name, member string }{
		{"zip-slip", "../evil.json"},
		{"绝对路径", "/etc/passwd.json"},
		{"反斜杠", `dir\evil.json`},
		{"空段", "a//b.json"},
		{"点段", "a/./b.json"},
		{"控制字符", "a/\x01b.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			w, _ := zw.Create(tc.member)
			_, _ = w.Write([]byte(`[]`))
			_ = zw.Close()
			if _, err := readTransferArchive(buf.Bytes()); err == nil {
				t.Fatalf("成员名 %q 应被拒绝", tc.member)
			}
		})
	}
}

func TestReadTransferArchiveRejectsSymlink(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{Name: "link.json"}
	hdr.SetMode(os.ModeSymlink | 0o777) // 符号链接
	w, _ := zw.CreateHeader(hdr)
	_, _ = w.Write([]byte("/etc/passwd"))
	_ = zw.Close()
	if _, err := readTransferArchive(buf.Bytes()); err == nil {
		t.Fatal("符号链接应被拒绝")
	}
}

func TestReadTransferArchiveRejectsOversizedJSON(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("big.json")
	_, _ = w.Write(bytes.Repeat([]byte(" "), wbTransferJSONBytes+1))
	_ = zw.Close()
	if _, err := readTransferArchive(buf.Bytes()); err == nil {
		t.Fatal("超大 JSON 成员应被拒绝")
	}
}

func TestReadTransferArchiveRequiresJSON(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("only.txt")
	_, _ = w.Write([]byte("hi"))
	_ = zw.Close()
	if _, err := readTransferArchive(buf.Bytes()); err == nil {
		t.Fatal("没有 JSON 成员应报错")
	}
}

func TestParseSelectedIndexes(t *testing.T) {
	all, err := parseSelectedIndexes("", 3)
	if err != nil || !all[0] || !all[1] || !all[2] {
		t.Fatalf("空 = 全选：%v %v", all, err)
	}
	sel, err := parseSelectedIndexes("1,2", 3)
	if err != nil {
		t.Fatal(err)
	}
	if sel[0] || !sel[1] || !sel[2] {
		t.Fatalf("勾选结果不对：%v", sel)
	}
	if _, err := parseSelectedIndexes("3", 3); err == nil {
		t.Fatal("越界索引必须报错（静默忽略会骗用户）")
	}
	if _, err := parseSelectedIndexes("x", 3); err == nil {
		t.Fatal("非数字必须报错")
	}
}

func TestParseUIDList(t *testing.T) {
	got := parseUIDList([]string{"u1,u2", "u2", " u3 "})
	if len(got) != 3 || got[0] != "u1" || got[1] != "u2" || got[2] != "u3" {
		t.Fatalf("去重与 trim 不对：%v", got)
	}
}

// TestExportThenImportZipEndToEnd 导出的 ZIP 原样喂回导入接口：账号数一致。
func TestExportThenImportZipEndToEnd(t *testing.T) {
	src, _ := exportFixture(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/panel/api/export/accounts?format=zip", nil)
	src.exportAccounts(rec, req)
	if rec.Code != 200 {
		t.Fatalf("导出失败 code=%d body=%s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type=%q", ct)
	}
	pkg := rec.Body.Bytes()
	entries, err := readTransferArchive(pkg)
	if err != nil {
		t.Fatalf("导出的包读不回来：%v", err)
	}
	if len(entries) != 1 || entries[0].name != "accounts.json" {
		t.Fatalf("包里应只有 accounts.json（manifest 被忽略）：%+v", entries)
	}

	dst := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir()})
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "accounts.zip")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(pkg)
	mw.Close()
	req2 := httptest.NewRequest("POST", "/panel/api/import/cockpit", &body)
	req2.Header.Set("Content-Type", mw.FormDataContentType())
	rec2 := httptest.NewRecorder()
	dst.importCockpit(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("ZIP 导入被拒 code=%d body=%s", rec2.Code, rec2.Body)
	}
	var res struct {
		Imported int `json:"imported"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &res)
	if res.Imported != 2 {
		t.Fatalf("imported=%d want 2（body=%s）", res.Imported, rec2.Body)
	}
}

// TestImportZipSelectedIndexes 逐个勾选：只导入勾中的那一个。
func TestImportZipSelectedIndexes(t *testing.T) {
	src, _ := exportFixture(t)
	rec := httptest.NewRecorder()
	src.exportAccounts(rec, httptest.NewRequest("GET", "/panel/api/export/accounts?format=zip", nil))
	pkg := rec.Body.Bytes()

	dst := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir()})
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "accounts.zip")
	_, _ = fw.Write(pkg)
	_ = mw.WriteField("selected_indexes", "0")
	mw.Close()
	req := httptest.NewRequest("POST", "/panel/api/import/cockpit", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec2 := httptest.NewRecorder()
	dst.importCockpit(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec2.Code, rec2.Body)
	}
	var res struct {
		Imported int `json:"imported"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &res)
	if res.Imported != 1 {
		t.Fatalf("勾 1 个应只导入 1 个，got %d（body=%s）", res.Imported, rec2.Body)
	}
}

// TestImportZipSlipRejectedThroughHandler 不安全的成员名走 handler 也要 400。
func TestImportZipSlipRejectedThroughHandler(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("../evil.json")
	_, _ = w.Write([]byte(`[{"uid":"x","refresh_token":"rt"}]`))
	_ = zw.Close()

	dst := New(Config{Version: "test", Pool: pool.New(""), AuthDir: t.TempDir()})
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "evil.zip")
	_, _ = fw.Write(buf.Bytes())
	mw.Close()
	req := httptest.NewRequest("POST", "/panel/api/import/cockpit", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	dst.importCockpit(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("zip-slip 应 400，got %d body=%s", rec.Code, rec.Body)
	}
}
