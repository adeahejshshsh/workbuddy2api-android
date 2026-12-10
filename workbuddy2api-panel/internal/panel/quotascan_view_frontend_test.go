package panel

// 额度扫描视图的前端契约（结构级）。
//
// 为什么用「大括号配对」而不是 strings.Contains：本次实测踩到的缺陷是
//
//	if ($('btnQuotaScan')) $('btnQuotaScan').onclick = runQuotaScan;
//
// 被写进了 runQuotaScan 的**函数体内部**——源码里明明有这行字，字符串断言会绿，
// 但 onclick 永远不执行，用户点「立即扫描一次」毫无反应（真机 DOM 里
// btn.onclick 为 null 才暴露）。所以这里必须判「在函数体之外」。
//
// 渲染逻辑本身（统计计数、空态、未启用禁用）已用真实浏览器 + CDP 验过，
// 不在单测里重复搭一套 DOM 桩。

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// funcBody 返回 name 这个函数定义体的内容（大括号内），找不到返回 false。
func funcBody(src, name string) (string, bool) {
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

func TestQuotaScanBindingOutsideRunFunc(t *testing.T) {
	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)

	// 1) 绑定必须存在（否则按钮永远没反应）。
	if !strings.Contains(src, "$('btnQuotaScan').onclick = runQuotaScan") {
		t.Fatalf("找不到「立即扫描一次」的 onclick 绑定")
	}

	// 2) 绑定不能在 runQuotaScan 函数体内——这是本用例存在的唯一理由。
	body, ok := funcBody(src, "runQuotaScan")
	if !ok {
		t.Fatalf("找不到 runQuotaScan 函数定义")
	}
	if strings.Contains(body, "btnQuotaScan').onclick") {
		t.Fatalf("onclick 绑定被写进了 runQuotaScan 函数体内，永远不会执行")
	}

	// 3) 同理，搜索框的 oninput 也不能在函数体内。
	if strings.Contains(body, "qsQ').oninput") {
		t.Fatalf("qsQ 的 oninput 绑定被写进了 runQuotaScan 函数体内")
	}
}

// TestQuotaScanViewWiring 视图接线：导航项、容器、标题都在。
func TestQuotaScanViewWiring(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	h := string(html)
	for _, want := range []string{
		`data-view="quotascan"`, // 导航项
		`id="view-quotascan"`,   // 视图容器
		`id="qsBody"`,           // 表格体
		`id="btnQuotaScan"`,     // 手动触发按钮
		`id="qsStats"`,          // 统计条
	} {
		if !strings.Contains(h, want) {
			t.Fatalf("index.html 缺少 %s", want)
		}
	}
	app, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	a := string(app)
	for _, want := range []string{
		"quotascan: '额度扫描'",        // TITLES 注册
		"if (v === 'quotascan')",   // go() 分发
		"function renderQuotaScan", // 渲染函数
		"async function loadQuotaScan",
		"async function runQuotaScan",
	} {
		if !strings.Contains(a, want) {
			t.Fatalf("app.js 缺少 %s", want)
		}
	}
}

// TestQuotaScanStateRenders 真跑 renderQuotaScan：状态列与「可用/已满」都读 last_result。
//
// 为什么必须跑真实渲染：issue #342 就是三处字段名写成 last_kind（成功时为空串），
// 页面恒显「未知」、可用/已满恒 0，而同行的「说明」列读的是 last_result 所以正常 ——
// 上面两条结构用例全绿，因为代码里确实有那几行字，只是读错了字段。
func TestQuotaScanStateRenders(t *testing.T) {
	node := nodeBin(t) // 本仓：node 需经 linker64 代跑，直接 exec 会 permission denied
	script := `const fs = require('fs'), vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const s = src.indexOf('/* ── 主动额度扫描');
const e = src.indexOf('/* 事件绑定放在本块末尾');
if (s < 0 || e < 0) throw new Error('quotascan block not found');
const els = {};
const el = k => (els[k] = els[k] || { textContent: '', value: '', innerHTML: '', disabled: false });
const stubs = {
  overviewData: { accounts: [] }, $: el, esc: x => String(x == null ? '' : x), ago: () => '刚刚', setTimeout: () => 0, clearTimeout: () => {},
  // 额度扫描行现在走 remarkName（有备注时显示「备注 + 原标识」）：沙箱里原样返回 html。
  remarkName: (uid, html) => 'RM[' + uid + ']' + html };
vm.createContext(stubs);
vm.runInContext(src.slice(s, e) + '\nthis.render = renderQuotaScan;', stubs);
const row = (uid, result, kind) => ({ uid, model: 'deepseek-v4.1-flash', realm: 'cn',
  last_result: result, last_kind: kind, last_try: '2026-12-08T00:00:00Z', last_ok: '2026-12-08T00:00:00Z', fails: 0 });
stubs.render({ enabled: true, rows: [row('ok1', 'ok', ''), row('full1', 'quota', '11106')] });
const out = { body: els.qsBody.innerHTML, stats: els.qsStats.innerHTML };
process.stdout.write(JSON.stringify(out));`
	f, err := os.CreateTemp(t.TempDir(), "qsrender-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	_ = node
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	var got struct {
		Body  string `json:"body"`
		Stats string `json:"stats"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad json: %v\n%s", err, out)
	}

	// 额度扫描行的账号单元格必须经过 remarkName（有备注时显示「备注 + 原标识」，
	// 而不是一串裸 uid）—— 否则填了备注在扫描表里看不到，等于白填。
	if !strings.Contains(got.Body, "RM[ok1]") || !strings.Contains(got.Body, "RM[full1]") {
		t.Fatalf("额度扫描行未经 remarkName 渲染: %s", got.Body)
	}
	// 统计卡：可用 1 / 已满 1（读错字段时是 0 / 0）。
	if !strings.Contains(got.Stats, "可用</span><b>1</b>") {
		t.Errorf("统计卡「可用」应为 1（last_result=ok 的行），实际 %s", got.Stats)
	}
	if !strings.Contains(got.Stats, "已满</span><b>1</b>") {
		t.Errorf("统计卡「已满」应为 1（last_result=quota 的行），实际 %s", got.Stats)
	}
	// 状态列：ok 行显示「可用」而不是「未知」；quota 行显示「额度满」。
	if !strings.Contains(got.Body, "tag ok\">可用") {
		t.Errorf("last_result=ok 的行状态应为「可用」，实际 %s", got.Body)
	}
	if !strings.Contains(got.Body, "额度满") {
		t.Errorf("last_result=quota 的行状态应为「额度满」，实际 %s", got.Body)
	}
	if strings.Contains(got.Body, ">未知<") {
		t.Errorf("不应有行落到「未知」——那是读了 last_kind 的症状：%s", got.Body)
	}
}
