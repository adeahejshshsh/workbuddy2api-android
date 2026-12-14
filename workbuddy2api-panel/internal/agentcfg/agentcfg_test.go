package agentcfg

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClientsCoverSevenAndUnique(t *testing.T) {
	clients := Clients()
	if len(clients) != 7 {
		t.Fatalf("客户端数量 = %d，want 7", len(clients))
	}
	seen := map[string]bool{}
	for _, c := range clients {
		if c.ID == "" || c.Label == "" || c.Desc == "" {
			t.Errorf("客户端字段不完整：%+v", c)
		}
		if c.Protocol != "openai" && c.Protocol != "anthropic" {
			t.Errorf("%s: protocol = %q", c.ID, c.Protocol)
		}
		if seen[c.ID] {
			t.Errorf("客户端 id 重复：%s", c.ID)
		}
		seen[c.ID] = true
	}
	// 返回值是副本：调用方改不到内部表。
	clients[0].Label = "改了"
	if Clients()[0].Label == "改了" {
		t.Error("Clients() 返回了内部表引用")
	}
}

func TestGenerateAllClients(t *testing.T) {
	const key = "sk-test-123"
	for _, c := range Clients() {
		res, err := Generate(Request{
			Client:  c.ID,
			BaseURL: "https://gw.example.com/v1/",
			APIKey:  key,
			Model:   "glm-5.2",
		})
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		if res.Client != c.ID || res.Label != c.Label || res.Protocol != c.Protocol {
			t.Errorf("%s: 元信息未回填：%+v", c.ID, res)
		}
		if res.RootURL != "https://gw.example.com" {
			t.Errorf("%s: root_url = %q", c.ID, res.RootURL)
		}
		if res.BaseURL != "https://gw.example.com/v1" || res.V1URL != res.BaseURL {
			t.Errorf("%s: base_url/v1_url = %q/%q", c.ID, res.BaseURL, res.V1URL)
		}
		if !res.KeyIncluded {
			t.Errorf("%s: key_included = false", c.ID)
		}
		if len(res.Files) == 0 || len(res.Notes) == 0 {
			t.Fatalf("%s: files=%d notes=%d", c.ID, len(res.Files), len(res.Notes))
		}
		var joined strings.Builder
		for _, f := range res.Files {
			if f.Path == "" || f.Format == "" || f.Mode != "merge" || f.Content == "" {
				t.Errorf("%s: 文件字段不完整：%+v", c.ID, f)
			}
			joined.WriteString(f.Content)
		}
		if !strings.Contains(joined.String(), key) {
			t.Errorf("%s: 片段里没有密钥", c.ID)
		}
		if !strings.Contains(joined.String(), res.RootURL) {
			t.Errorf("%s: 片段里没有网关地址", c.ID)
		}
	}
}

func TestGenerateFilePaths(t *testing.T) {
	// 路径对齐 wb_agents.py:CLIENTS；改这里等于改用户机器上的目标文件，必须显式。
	want := map[string][]string{
		"claude-code": {"~/.claude/settings.json"},
		"codex":       {"~/.codex/config.toml", "~/.codex/auth.json"},
		"opencode":    {"~/.config/opencode/opencode.json"},
		"dsh":         {"~/.dsh/settings.yaml", "~/.dsh/.credentials.yaml"},
		"crush":       {"~/.config/crush/crush.json"},
		"zcode":       {"~/.zcode/v2/provider_config.json"},
		"hermes":      {"~/.hermes/config.yaml", "~/.hermes/.env"},
	}
	for id, paths := range want {
		res, err := Generate(Request{Client: id, BaseURL: "https://gw.example.com", APIKey: "k"})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if len(res.Files) != len(paths) {
			t.Fatalf("%s: files = %d，want %d", id, len(res.Files), len(paths))
		}
		for i, p := range paths {
			if res.Files[i].Path != p {
				t.Errorf("%s: files[%d] = %q，want %q", id, i, res.Files[i].Path, p)
			}
		}
	}
}

func TestGenerateClaudeCodeUsesRootURL(t *testing.T) {
	res, err := Generate(Request{Client: "claude-code", BaseURL: "https://gw.example.com/v1", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 || res.Files[0].Path != "~/.claude/settings.json" {
		t.Fatalf("files = %+v", res.Files)
	}
	var doc struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(res.Files[0].Content), &doc); err != nil {
		t.Fatalf("content 不是合法 JSON：%v\n%s", err, res.Files[0].Content)
	}
	// Claude Code 自己补 /v1，这里必须是根地址。
	if doc.Env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" {
		t.Errorf("ANTHROPIC_BASE_URL = %q", doc.Env["ANTHROPIC_BASE_URL"])
	}
	if doc.Env["ANTHROPIC_AUTH_TOKEN"] != "k" {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q", doc.Env["ANTHROPIC_AUTH_TOKEN"])
	}
}

func TestGenerateCodexEscapesModel(t *testing.T) {
	res, err := Generate(Request{Client: "codex", BaseURL: "https://gw.example.com", APIKey: "k", Model: `a"b\c`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Files[0].Content, `model = "a\"b\\c"`) {
		t.Errorf("model 未按 TOML basic string 转义：\n%s", res.Files[0].Content)
	}
}

func TestGenerateOpenCodeModelLabel(t *testing.T) {
	res, err := Generate(Request{
		Client: "opencode", BaseURL: "https://gw.example.com", APIKey: "k",
		Models: []string{"glm-5.2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Files[0].Content, `"name": "glm-5.2 wb"`) {
		t.Errorf("缺少选择器短标签：\n%s", res.Files[0].Content)
	}
}

func TestGenerateNoKeyUsesPlaceholder(t *testing.T) {
	res, err := Generate(Request{Client: "hermes", BaseURL: "https://gw.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if res.KeyIncluded {
		t.Fatal("key_included 应为 false")
	}
	var all strings.Builder
	for _, f := range res.Files {
		all.WriteString(f.Content)
	}
	if !strings.Contains(all.String(), "redacted") {
		t.Errorf("应写入占位符，实际：\n%s", all.String())
	}
	if len(res.Notes) < 2 { // 一条鉴权提示 + 至少一条客户端提示
		t.Errorf("notes = %v", res.Notes)
	}
}

func TestGenerateRejects(t *testing.T) {
	cases := []struct {
		name string
		req  Request
		want string
	}{
		{"未知客户端", Request{Client: "nope", BaseURL: "https://gw.example.com"}, "未知客户端"},
		{"空地址", Request{Client: "codex"}, "base_url 不能为空"},
		{"非 http", Request{Client: "codex", BaseURL: "ftp://gw.example.com"}, "只支持 http/https"},
		{"缺主机", Request{Client: "codex", BaseURL: "https://"}, "缺少主机名"},
		{"带账号", Request{Client: "codex", BaseURL: "https://u:p@gw.example.com"}, "用户名/密码"},
		{"密钥换行", Request{Client: "codex", BaseURL: "https://gw.example.com", APIKey: "a\nb"}, "含换行"},
	}
	for _, tc := range cases {
		if _, err := Generate(tc.req); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v，want 含 %q", tc.name, err, tc.want)
		}
	}
}

func TestNormalizeBase(t *testing.T) {
	cases := []struct{ in, root, v1 string }{
		{"https://gw.example.com", "https://gw.example.com", "https://gw.example.com/v1"},
		{"https://gw.example.com/", "https://gw.example.com", "https://gw.example.com/v1"},
		{"https://gw.example.com/v1", "https://gw.example.com", "https://gw.example.com/v1"},
		{"https://gw.example.com/v1/", "https://gw.example.com", "https://gw.example.com/v1"},
		{"http://gw.example.com:7863/api/v1", "http://gw.example.com:7863/api", "http://gw.example.com:7863/api/v1"},
		{"  https://gw.example.com  ", "https://gw.example.com", "https://gw.example.com/v1"},
	}
	for _, tc := range cases {
		root, v1, err := normalizeBase(tc.in)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if root != tc.root || v1 != tc.v1 {
			t.Errorf("%q: root=%q v1=%q，want %q/%q", tc.in, root, v1, tc.root, tc.v1)
		}
	}
}

func TestNormalizeModelsDedupAndTruncate(t *testing.T) {
	long := strings.Repeat("m", maxModelLen+50)
	cjk := strings.Repeat("模", 100) // 300 字节，且 200 不是 rune 边界
	got := normalizeModels([]string{"glm-5.2", " glm-5.2 ", "", "glm-5.2", long, cjk})
	if len(got) != 3 {
		t.Fatalf("got %d 项：%v", len(got), got)
	}
	if got[0] != "glm-5.2" {
		t.Errorf("got[0] = %q", got[0])
	}
	if len(got[1]) != maxModelLen {
		t.Errorf("长模型未截到 %d 字节：%d", maxModelLen, len(got[1]))
	}
	if strings.ToValidUTF8(got[2], "") != got[2] {
		t.Errorf("中文模型被切成半个 rune：%q", got[2])
	}
}

func TestNormalizeModelsCapsCount(t *testing.T) {
	in := make([]string, maxModels+20)
	for i := range in {
		in[i] = "m" + string(rune('a'+i%26)) + itoa(i)
	}
	if got := normalizeModels(in); len(got) != maxModels {
		t.Fatalf("len = %d，want %d", len(got), maxModels)
	}
}

// itoa 避免为一个测试引入 strconv。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
