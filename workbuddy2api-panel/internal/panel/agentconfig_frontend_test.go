package panel

// 「客户端接入」页的前端接线（结构级）。
//
// 只断言「入口存在且在正确的函数里」：页面渲染细节靠浏览器验，不在单测里
// 重复搭 DOM 桩。函数体用大括号配对判定，避免「字符串出现了但写进了别的
// 函数体」这种字符串断言抓不到的缺陷（同 quotascan_view_frontend_test.go）。

import (
	"os"
	"strings"
	"testing"
)

// agentFuncBody 返回 name 函数体（大括号内），找不到返回 false。
// 不复用 quotascan 的 funcBody：两个测试文件互不依赖，删哪个都不会编译不过。
func agentFuncBody(src, name string) (string, bool) {
	i := strings.Index(src, "function "+name+"(")
	if i < 0 {
		return "", false
	}
	open := strings.Index(src[i:], "{")
	if open < 0 {
		return "", false
	}
	open += i
	depth := 0
	for j := open; j < len(src); j++ {
		switch src[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[open+1 : j], true
			}
		}
	}
	return "", false
}

func TestAgentConfigFrontendNavAndView(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	for _, want := range []string{
		`data-view="agents"`,
		`id="view-agents"`,
		`id="acClient"`,
		`id="acOut"`,
		`id="btnAcGen"`,
		`.ac-pre {`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html 缺 %s", want)
		}
	}
}

func TestAgentConfigFrontendWiring(t *testing.T) {
	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)

	if !strings.Contains(src, "agents: '客户端接入'") {
		t.Fatal("TITLES 缺 agents")
	}

	goBody, ok := agentFuncBody(src, "go")
	if !ok {
		t.Fatal("找不到 go() 函数体")
	}
	if !strings.Contains(goBody, "if (v === 'agents') loadAgentConfig();") {
		t.Errorf("go() 没有分发到 loadAgentConfig")
	}

	for _, name := range []string{"loadAgentConfig", "genAgentConfig", "renderAgentConfig", "copyAgentFile"} {
		if _, ok := agentFuncBody(src, name); !ok {
			t.Errorf("app.js 缺函数 %s", name)
		}
	}

	// 绑定必须在函数体外，否则按钮永远不会被挂上 onclick。
	genBody, _ := agentFuncBody(src, "genAgentConfig")
	idx := strings.Index(src, "$('btnAcGen').onclick")
	if idx < 0 {
		t.Fatal("找不到 btnAcGen 的 onclick 绑定")
	}
	if strings.Contains(genBody, "$('btnAcGen').onclick") {
		t.Error("btnAcGen 的绑定被写进了 genAgentConfig 函数体内")
	}

	if !strings.Contains(src, "navigator.clipboard.writeText") {
		t.Error("复制按钮没有走 navigator.clipboard")
	}
	if !strings.Contains(src, `class="ac-pre"`) {
		t.Error("片段没有套 .ac-pre 预格式块")
	}
}
