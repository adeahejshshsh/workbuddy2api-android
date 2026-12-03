package safefile

import (
	"os"
	"path/filepath"
	"testing"
)

var bom = []byte{0xEF, 0xBB, 0xBF}

// hub#62 类比：带 BOM 的合法 JSON 不该被当成「文件坏了」。
func TestReadStripsBOM(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	body := []byte(`{"api_key":"sk-1"}`)

	// 无 .bak：BOM 文件本身就该读出来
	if err := os.WriteFile(p, append(bom, body...), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Read(p, nil)
	if err != nil {
		t.Fatalf("BOM 文件读失败: %v", err)
	}
	if string(got) != string(body) {
		t.Fatalf("BOM 未剥干净: %q", got)
	}

	// BOM 正文 + 好 .bak：正文优先，不回落 .bak
	_ = os.WriteFile(p+".bak", []byte(`{"api_key":"stale"}`), 0o600)
	got, err = Read(p, nil)
	if err != nil {
		t.Fatalf("BOM + .bak 读失败: %v", err)
	}
	if string(got) != string(body) {
		t.Fatalf("应读正文而非 .bak: %q", got)
	}
}

// WriteKeep 遇到 BOM 正文：内容其实是好的，应留成 .bak 而不是丢进 .bad。
func TestWriteKeepKeepsBOMBodyAsBak(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	body := []byte(`{"api_key":"sk-1"}`)
	if err := os.WriteFile(p, append(bom, body...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteKeep(p, []byte(`{"api_key":"sk-2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bak, err := os.ReadFile(p + ".bak")
	if err != nil {
		t.Fatalf("BOM 正文没进 .bak: %v", err)
	}
	if string(bak) != string(body) {
		t.Fatalf(".bak 内容 = %q, want %q", bak, body)
	}
	if _, err := os.Stat(p + ".bad-"); err == nil {
		t.Log("存在 .bad 文件（不应有）")
	}
	// 用 Read 收尾：现在正文是干净 JSON
	got, err := Read(p, nil)
	if err != nil || string(got) != `{"api_key":"sk-2"}` {
		t.Fatalf("覆盖后读回 = %q, %v", got, err)
	}
}
