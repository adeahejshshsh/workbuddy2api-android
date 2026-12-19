package panel

import (
	"bytes"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// nodeExec / nodePrefix 决定「怎么跑 node」：受限环境里私有目录可能禁止直接 exec，
// 任何二进制/脚本都不能直接 exec，必须由 /system/bin/linker64 代跑。
// 此前这里直接 skip —— 于是**所有**前端检查长期静默跳过，
// v1.27.6 引入的 reqErr 作用域 bug 就是这么漏出去的。
var (
	nodeExec   = "node"
	nodePrefix []string
)

// ensureNodeExec 惰性兜底：测试没先调 nodeBin（或并发把全局冲回默认值）时，
// 直接 exec 私有目录的 node 会 permission denied。这里探测一次并配置好代跑方式。
//
// 为什么必须在 nodeCmd 里兜：用例分散在十几个文件里，靠「每个测试都记得先调
// nodeBin」是维护不住的——漏一个就红，而红的原因是执行方式而非被测逻辑。
var nodeProbed bool

func ensureNodeExec() {
	if nodeProbed || nodeExec != "node" || len(nodePrefix) != 0 {
		return
	}
	nodeProbed = true
	if _, err := exec.Command("node", "--version").CombinedOutput(); err == nil {
		return // 能直接跑，保持 nodeExec="node"
	}
	p, err := exec.LookPath("node")
	if err != nil {
		return
	}
	const linker = "/system/bin/linker64"
	if _, serr := os.Stat(linker); serr != nil {
		return
	}
	if _, verr := exec.Command(linker, p, "--version").CombinedOutput(); verr != nil {
		return
	}
	nodeExec, nodePrefix = linker, []string{p}
}

// nodeCmd 构造跑 node 的命令（自动处理 linker64 代跑）。
func nodeCmd(args ...string) *exec.Cmd {
	ensureNodeExec()
	full := append(append([]string{}, nodePrefix...), args...)
	cmd := exec.Command(nodeExec, full...)
	// 钉死时区：面板按**浏览器本地时区**渲染时间，而 node 进程默认可能是 UTC。
	// 不钉的话「本地时间 → epoch」的断言会随宿主时区漂 8 小时（实测过）。
	cmd.Env = append(os.Environ(), "TZ=Asia/Shanghai")
	return cmd
}

// nodeBin 确保 node 可用（必要时配置 linker64 代跑）；不可用则跳过当前测试。
// 返回值仅用于日志/兼容，实际执行请用 nodeCmd。
func nodeBin(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available; JS checks skipped")
	}
	// 执行方式统一交给 ensureNodeExec 决定（直接 exec / linker 代跑），
	// 这里只负责「跑不起来就跳过」。**不要**在成功分支里回写全局 ——
	// 那会把已经配好的 linker 方案重置回直接 exec，后续测试全部 permission denied。
	ensureNodeExec()
	if out, err := nodeCmd("--version").CombinedOutput(); err != nil {
		t.Skipf("node 不可执行（%v）: %s; JS checks skipped", err, strings.TrimSpace(string(out)))
	}
	return node
}

// TestAppJSSyntax app.js 必须能通过 JS 解析器语法校验。
//
// 为什么需要：app.js 是 go:embed 进二进制的静态资源，Go 编译器不检查其内容——
// 一次对象字面量键名未加引号（Model_chat_GLM5.2 被解析成属性访问 + 数字字面量）
// 就让整个面板白屏，而所有 Go 测试依然全绿。此测试把语法校验前移到 CI。
// 无 node 环境时跳过（不阻塞无 Node 的构建机）。
func TestAppJSSyntax(t *testing.T) {
	nodeBin(t)
	path, err := filepath.Abs("app.js")
	if err != nil {
		t.Fatal(err)
	}
	out, err := nodeCmd("--check", path).CombinedOutput()
	if err != nil {
		t.Fatalf("app.js syntax error:\n%s", out)
	}
}

// TestIndexHTMLNoInlineScript index.html 不得含内联 <script> 块：
// 严格 CSP（script-src 'self'）会拦截内联脚本，页面将完全不可用。
// 外链形式 <script src="..."> 允许。
func TestIndexHTMLNoInlineScript(t *testing.T) {
	p := newTestPanel()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/panel/", nil))
	body := rec.Body.String()

	rest := body
	for {
		idx := strings.Index(rest, "<script")
		if idx < 0 {
			break
		}
		rest = rest[idx:]
		end := strings.Index(rest, ">")
		if end < 0 {
			break
		}
		tag := rest[:end+1]
		if !strings.Contains(tag, "src=") {
			t.Fatalf("index.html contains inline <script> (blocked by CSP): %s", tag)
		}
		rest = rest[end:]
	}
}

// TestAppJSTopLevelSmoke app.js 顶层求值冒烟（v1.11.3/1.11.4 两连炸后补的运行时闸门）：
// node + DOM 桩执行 app.js（含按 hash 落到各视图的 go() 顶层调用），抓 TDZ/
// ReferenceError 类运行时错误——Go 侧 frontend_test 不执行 JS，语法层检查对此全盲。
// 无 node 的环境跳过（CI/精简机不受影响）；harness 与 app.js 同判（app.js 顶层
// start() 的 setInterval 会让 node 事件循环不退出，故成功路径显式 exit(0)）。
func TestAppJSTopLevelSmoke(t *testing.T) {
	nodeBin(t)
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; },
  apply() { return inert; },
  construct() { return inert; },
  has() { return true; },
});
const sandbox = new Proxy({
  location: { hash: process.env.SMOKE_HASH || '#taskscenter' },
  history: { replaceState() {} },
  localStorage: { getItem: () => null, setItem() {} },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  document: { querySelectorAll: () => [], querySelector: () => inert, getElementById: () => inert, addEventListener() {}, documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: () => new Promise(() => {}),
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
try {
  vm.runInContext(src, sandbox, { filename: 'app.js' });
  console.log('SMOKE OK');
  process.exit(0);
} catch (e) {
  console.log('SMOKE FAIL:', (e && e.stack ? e.stack : e).toString().split('\n').slice(0, 5).join('\n'));
  process.exit(1);
}
`
	hf, err := os.CreateTemp(t.TempDir(), "smoke-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hf.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	hf.Close()
	for _, hash := range []string{"#taskscenter", "#accounts", "#usage", "#models", "#agents", "#config", "#logs", "#packages"} {
		cmd := nodeCmd(hf.Name(), "app.js")
		cmd.Dir = "."                                 // 测试工作目录 = internal/panel
		cmd.Env = append(cmd.Env, "SMOKE_HASH="+hash) // 保留 nodeCmd 设好的 TZ
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("app.js 顶层求值 %s 崩溃: %v\n%s", hash, err, out)
		}
		if !bytes.Contains(out, []byte("SMOKE OK")) {
			t.Fatalf("app.js smoke %s 未通过:\n%s", hash, out)
		}
	}
}

// 积分扣除维度的格式必须稳定，且缺样本/缺匹配 Token 时不能伪造比例。
func TestAppJSCreditDimensionFormatting(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
	const start = src.indexOf('function trimFixed');
const end = src.indexOf('function usKpi');
if (start < 0 || end < 0) throw new Error('credit helpers not found');
// overviewData 是 remarkOf 的服务端数据源（备注优先读它）；沙箱里给空池，
// 让 remarkText/remarkName 能跑通而不改变被测行为。
const ctx = { Number, String, RegExp, overviewData: { accounts: [] } };
vm.createContext(ctx);
vm.runInContext(
  src.slice(start, end) +
  '\nthis.fmtCredit=fmtCredit; this.fmtCreditRatio=fmtCreditRatio; this.fmtModelRate=fmtModelRate;',
  ctx
);
process.stdout.write(JSON.stringify({
  credit: ctx.fmtCredit(1.25),
  zero: ctx.fmtCredit(0),
  hundred: ctx.fmtCredit(100),
  ratio: ctx.fmtCreditRatio(12.5, 2, 400),
  noSamples: ctx.fmtCreditRatio(12.5, 0, 400),
  noTokens: ctx.fmtCreditRatio(12.5, 2, 0),
  rate: ctx.fmtModelRate('0.5'),
  noRate: ctx.fmtModelRate(''),
}));`
	f, err := os.CreateTemp(t.TempDir(), "credit-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("credit formatting node test failed: %v\n%s", err, out)
	}
	const want = `{"credit":"1.25","zero":"0","hundred":"100","ratio":"12.5 / 1M","noSamples":"—","noTokens":"—","rate":"x0.5","noRate":"—"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("credit formatting=%s want %s", out, want)
	}
}

// 模型限流时间必须同时支持上游 reset_at、网关 until 和无重置时间三种形态。
func TestAppJSRateLimitMeta(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function dur(');
const end = src.indexOf('function rateLimitRowsHtml');
if (start < 0 || end < 0) throw new Error('rate limit helpers not found');
const ctx = { Date, Number, String, Math };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.rateLimitMeta=rateLimitMeta;', ctx);
const now = new Date(2026, 8, 28, 14, 0, 0).getTime();
const reset = new Date(2026, 8, 28, 16, 0, 0).getTime();
const until = new Date(2026, 8, 28, 15, 0, 0).getTime();
const rate = ctx.rateLimitMeta({ model: 'glm-5.3', kind: 'rate_limit', reset_at: new Date(reset).toISOString(), until: new Date(until).toISOString() }, now);
const unavailable = ctx.rateLimitMeta({ model: 'missing', kind: 'model_unavailable', until: new Date(until).toISOString() }, now);
const unknown = ctx.rateLimitMeta({ model: 'glm-5.3', kind: 'rate_limit' }, now);
process.stdout.write(JSON.stringify({
  rate: rate.detail,
  unavailable: unavailable.detail,
  unknown: unknown.detail,
}));`
	f, err := os.CreateTemp(t.TempDir(), "rate-limit-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("rate-limit formatting node test failed: %v\n%s", err, out)
	}
	// 上游 issue #171 问题二：until < resetAt 时主文字双时刻明示、倒计时跟随 until。
	const want = `{"rate":"网关 2026-09-28 15:00 起重试（剩余 1时00分） · 上游称 2026-09-28 16:00 恢复","unavailable":"该账号无此模型（不重试）","unknown":"预计解封时间未知"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("rate-limit formatting=%s want %s", out, want)
	}
}

// 请求记录行必须紧凑、可读，并带上调用来源（IP / UA）；来源缺失时以 — 兜底。
func TestAppJSRequestLogFormatting(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const escStart = src.indexOf('function esc(');
const escEnd = src.indexOf('function ago(');
const fmtStart = src.indexOf('function fmtTok(');
const fmtEnd = src.indexOf('function usKpi(');
const reqStart = src.indexOf('function requestLogText');
const reqEnd = src.indexOf('function fmtBytes');
if ([escStart, escEnd, fmtStart, fmtEnd, reqStart, reqEnd].some(v => v < 0)) throw new Error('request log helpers not found');
const ctx = { Date, Number, String, Math, RegExp, isNaN };
vm.createContext(ctx);
vm.runInContext(
  src.slice(escStart, escEnd) + src.slice(fmtStart, fmtEnd) + src.slice(reqStart, reqEnd) +
  '\nthis.requestLogText=requestLogText;',
  ctx
);
const time = new Date(2026, 8, 28, 14, 5, 6).toISOString();
const good = { time, status: 200, outcome: 'success', model: 'glm-5.3', account: '账号(uid8)', duration_ms: 1250, total_tokens: 2300, credit_known: true, credit: 0.12, request_id: 'req-1', client_ip: '203.0.113.7', user_agent: 'python-requests/2.31.0' };
const noSource = { ...good, request_id: 'req-3', client_ip: '', user_agent: '' };
const cached = { ...good, request_id: 'req-2', cache_hit_tokens: 2257, cache_miss_tokens: 43 };
process.stdout.write(JSON.stringify({
  good: ctx.requestLogText(good),
  noSource: ctx.requestLogText(noSource),
  cached: ctx.requestLogText(cached),
}));`
	f, err := os.CreateTemp(t.TempDir(), "request-log-format-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("request log formatting node test failed: %v\n%s", err, out)
	}
	text := "14:05:06 | 200 成功 | glm-5.3 | 账号(uid8) | 203.0.113.7 | python-requests/2.31.0 | 1.25s | 2.3k tok | 0.12 credit | req-1"
	noSource := "14:05:06 | 200 成功 | glm-5.3 | 账号(uid8) | — | — | 1.25s | 2.3k tok | 0.12 credit | req-3"
	cached := "14:05:06 | 200 成功 | glm-5.3 | 账号(uid8) | 203.0.113.7 | python-requests/2.31.0 | 1.25s | 2.3k tok | 0.12 credit | 命中 98.1% | req-2"
	want := `{"good":` + strconv.Quote(text) + `,"noSource":` + strconv.Quote(noSource) + `,"cached":` + strconv.Quote(cached) + `}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("request log formatting=%s want %s", out, want)
	}
}

// 请求记录筛选：IP / UA / 模型 / 账号 / 请求 ID 的包含匹配（空格分词 AND）+ 结果精确匹配。
func TestAppJSRequestMatch(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function reqMatch');
const end = src.indexOf('function reqOutcomeTag');
if (start < 0 || end < 0) throw new Error('reqMatch not found');
const ctx = {};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.reqMatch=reqMatch;', ctx);
const base = { outcome: 'success', client_ip: '203.0.113.7', user_agent: 'python-requests/2.31.0', model: 'cn:glm-5.3', account: '示例(uid8)', request_id: 'req-1' };
const other = { outcome: 'http_error', client_ip: '198.51.100.4', user_agent: 'Mozilla/5.0 Chrome/120', model: 'global:hy3', account: '甲(uid9)', request_id: 'req-2' };
const rows = [base, other];
const pick = f => rows.filter(e => ctx.reqMatch(e, f)).map(e => e.request_id);
process.stdout.write(JSON.stringify({
  all: pick({ q: '', outcome: '' }),
  byIP: pick({ q: '203.0.113', outcome: '' }),
  byUA: pick({ q: 'chrome/120', outcome: '' }),
  byModel: pick({ q: 'glm', outcome: '' }),
  multiKw: pick({ q: 'glm success', outcome: '' }),
  multiMiss: pick({ q: 'glm chrome', outcome: '' }),
  byOutcome: pick({ q: '', outcome: 'http_error' }),
  combined: pick({ q: '198.51', outcome: 'http_error' }),
}));`
	f, err := os.CreateTemp(t.TempDir(), "request-filter-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("request filter node test failed: %v\n%s", err, out)
	}
	// q 对 outcome 不参与匹配（outcome 有独立下拉），multiKw 里的 success 命中不了任何字段。
	const want = `{"all":["req-1","req-2"],"byIP":["req-1"],"byUA":["req-2"],"byModel":["req-1"],"multiKw":[],"multiMiss":[],"byOutcome":["req-2"],"combined":["req-2"]}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("request filter=%s want %s", out, want)
	}
}

// 模型按条件查询：域 / 能力 / 档位 / 价格 / 关键词，以及倍率、上下文、输出排序。
func TestAppJSModelFilter(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function mdRateValue');
const end = src.indexOf('function mdRowHtml');
if (start < 0 || end < 0) throw new Error('model filter helpers not found');
const ctx = { Number, String, Array, Object, isFinite, parseFloat };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.mdMatch=mdMatch; this.mdSortList=mdSortList; this.mdRateValue=mdRateValue;', ctx);
const models = [
  { id: 'cn:glm-5.2', name: 'GLM-5.2', vendor: 'Zhipu', tags: ['视觉'], supports_tool_call: true, supports_images: true, supports_reasoning: true, can_disable_thinking: true, supported_efforts: ['high', 'xhigh'], default_effort: 'high', is_default: false, credits: '0.79', promo_factor: 0.5, promo_credits: '0.40', promo_label: '夜间折扣', context_length: 1000000, max_output_tokens: 131000 },
  { id: 'cn:hy3', name: 'Hy3', supports_tool_call: true, supports_images: true, supports_reasoning: true, can_disable_thinking: false, supported_efforts: ['low', 'high'], default_effort: 'high', is_default: false, credits: '0', promo_factor: 0, promo_credits: '0', promo_label: '限时免费', context_length: 192000, max_output_tokens: 64000 },
  { id: 'global:hy3', name: 'Hy3 Global', supports_tool_call: false, supports_images: false, supports_reasoning: false, supported_efforts: [], is_default: false, credits: '0.11', context_length: 1000000, max_output_tokens: 393000 },
  { id: 'cn:auto', name: 'Auto', supports_tool_call: true, supports_images: true, supports_reasoning: true, is_default: true, credits: null, context_length: 256000, max_output_tokens: 32000 },
];
const ids = list => list.map(m => m.id);
const filter = f => ids(ctx.mdSortList(models.filter(m => ctx.mdMatch(m, f)), f));
process.stdout.write(JSON.stringify({
  all: ids(models),
  realm: filter({ realm: 'cn' }),
  tool: filter({ cap: 'tool' }),
  vision: filter({ cap: 'vision' }),
  reasoning: filter({ cap: 'reasoning' }),
  isDefault: filter({ cap: 'default' }),
  effortOff: filter({ effort: 'off' }),
  effortLow: filter({ effort: 'low' }),
  free: filter({ promo: 'free' }),
  promo: filter({ promo: 'promo' }),
  discount: filter({ promo: 'discount' }),
  q: filter({ q: 'glm zhipu' }),
  qMiss: filter({ q: 'glm nosuch' }),
  sortRate: filter({ sort: 'rate' }),
  sortContext: filter({ sort: 'context' }),
  sortOutput: filter({ sort: 'output' }),
  sortName: filter({ sort: 'name' }),
  rateFree: ctx.mdRateValue(models[1]),
  rateMissing: ctx.mdRateValue(models[3]),
}));`
	f, err := os.CreateTemp(t.TempDir(), "model-filter-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("model filter node test failed: %v\n%s", err, out)
	}
	const want = `{"all":["cn:glm-5.2","cn:hy3","global:hy3","cn:auto"],` +
		`"realm":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"tool":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"vision":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"reasoning":["cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"isDefault":["cn:auto"],` +
		`"effortOff":["cn:glm-5.2"],` +
		`"effortLow":["cn:hy3"],` +
		`"free":["cn:hy3"],` +
		`"promo":["cn:glm-5.2","cn:hy3"],` +
		`"discount":["cn:glm-5.2"],` +
		`"q":["cn:glm-5.2"],` +
		`"qMiss":[],` +
		`"sortRate":["cn:hy3","global:hy3","cn:glm-5.2","cn:auto"],` +
		`"sortContext":["cn:glm-5.2","global:hy3","cn:auto","cn:hy3"],` +
		`"sortOutput":["global:hy3","cn:glm-5.2","cn:hy3","cn:auto"],` +
		`"sortName":["cn:auto","cn:glm-5.2","cn:hy3","global:hy3"],` +
		`"rateFree":0,"rateMissing":null}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("model filter=%s\nwant %s", out, want)
	}
}

// 1017 版本徽标：WorkBuddy 目录里的 deepseek 4.1 flash（cn: / global: / -sg 三条线）都要标上，
// 而 v4（非 v4.1）、glm、auto 这些一条都不能误标。判据靠 mdModelKey 归一化，
// 所以顺带把「带 realm 前缀 + 大小写混写 + 空格分隔」这种脏输入也钉住。
func TestAppJSModel1017Badge(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const MD_1017_KEYS');
const end = src.indexOf('function renderModels');
if (start < 0 || end < 0) throw new Error('1017 helpers not found');
const ctx = { Number, String, Array, Object, isFinite, parseFloat };
ctx.esc = s => String(s == null ? '' : s);
ctx.rateCell = () => '';
ctx.outCell = () => '';
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.is1017Model=is1017Model; this.mdRowHtml=mdRowHtml; this.mdModelKey=mdModelKey;', ctx);
const has = m => ctx.mdRowHtml(m, null).indexOf('>1017<') >= 0;
const cases = [
  ['cn:deepseek-v4.1-flash', 'CN:Deepseek-V4.1-Flash', true],
  ['global:deepseek-v4.1-flash', 'Deepseek-V4.1-Flash', true],
  ['global:deepseek-v4.1-flash-sg', 'Deepseek-V4.1-Flash-SG', true],
  ['deepseek-flash', 'DeepSeek-V4.1-Flash', true],
  ['cn:deepseek-v4-flash', 'Deepseek-V4-Flash', false],
  ['cn:glm-5.3', 'GLM-5.3', false],
  ['cn:auto', 'Auto', false],
  ['', '', false],
];
const out = cases.map(([id, name, want]) => {
  const got = has({ id, name });
  return (got === want ? 'ok' : 'FAIL') + ' ' + (id || '<空>') + '=' + got;
});
out.push('key=' + ctx.mdModelKey('  CN: Deepseek V4.1 Flash '));
out.push('pred=' + ctx.is1017Model({ id: 'global:deepseek-v4.1-flash-sg', name: '' }));
process.stdout.write(out.join('|'));`
	f, err := os.CreateTemp(t.TempDir(), "model-1017-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("1017 badge node test failed: %v\n%s", err, out)
	}
	const want = `ok cn:deepseek-v4.1-flash=true|` +
		`ok global:deepseek-v4.1-flash=true|` +
		`ok global:deepseek-v4.1-flash-sg=true|` +
		`ok deepseek-flash=true|` +
		`ok cn:deepseek-v4-flash=false|` +
		`ok cn:glm-5.3=false|` +
		`ok cn:auto=false|` +
		`ok <空>=false|` +
		`key=deepseek-v4.1-flash|pred=true`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("1017 badge=%s\nwant %s", out, want)
	}
}

// 用量时序图的柱体类名不得叫 bar：账号池的积分条是 .bar{height:3px}，而 SVG2 里
// height 是 rect 的 CSS 几何属性——同名类会把每根柱子压成 3px 高，图看起来"没数据"。
// 这个坑只能在浏览器里看出来，所以在这里钉住类名。
func TestAppJSUsageChartBarClass(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function parsePointTime');
const end = src.indexOf('let usageRateWarmAt'); // fmtTokTip 已按报告 #11 删除，用其后继作边界
const escStart = src.indexOf('function esc(');
const escEnd = src.indexOf('function ago(');
const fmtStart = src.indexOf('function fmtTok(');
const fmtEnd = src.indexOf('function usKpi(');
if ([start, end, escStart, escEnd, fmtStart, fmtEnd].some(v => v < 0)) throw new Error('usage chart helpers not found');
const host = { innerHTML: '', textContent: '' };
const ctx = {
  Date, Number, String, Math, RegExp, isNaN, Set, Array, Object, Infinity,
  document: { getElementById: () => host },
  $: () => host,
};
vm.createContext(ctx);
vm.runInContext(src.slice(escStart, escEnd) + src.slice(fmtStart, fmtEnd) + src.slice(start, end) +
  '\nthis.renderUsageChart=renderUsageChart;', ctx);
const series = [
  { t: '2026-09-30T09', scope: 'hour', prompt_tokens: 35, completion_tokens: 16, total_tokens: 51, requests: 1 },
  { t: '2026-09-30T11', scope: 'hour', prompt_tokens: 978324, completion_tokens: 20621, total_tokens: 998945, requests: 39 },
  { t: '2026-09-30T13', scope: 'hour', prompt_tokens: 27400952, completion_tokens: 104913, total_tokens: 27505865, requests: 200 },
];
ctx.renderUsageChart(series);
const svg = host.innerHTML;
process.stdout.write(JSON.stringify({
  hasUsbar: svg.includes('class="usbar"'),
  hasBareBar: /class="bar"/.test(svg),
  hasGradient: svg.includes('usGradP') && svg.includes('usGradC'),
  barCount: (svg.match(/class="usbar"/g) || []).length,
  hasPeak: svg.includes('峰值'),
  hasAvg: svg.includes('均值'),
  emptyState: (function () { ctx.renderUsageChart([]); return host.innerHTML.includes('us-empty'); })(),
}));`
	f, err := os.CreateTemp(t.TempDir(), "usage-chart-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("usage chart node test failed: %v\n%s", err, out)
	}
	const want = `{"hasUsbar":true,"hasBareBar":false,"hasGradient":true,"barCount":6,"hasPeak":true,"hasAvg":true,"emptyState":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("usage chart=%s\nwant %s", out, want)
	}
}

// 时间范围控件：预设 → 查询参数的映射。要点：
//   - 「今天」必须发浏览器本地时区的 00:00（服务端时区未必一致），且不带 to；
//   - 滚动预设 rolling=true 发 hours（服务端整点对齐），rolling=false 折算成 from；
//   - 「全部历史」两者都不发；「自定义」发用户挑的 from/to。
func TestAppJSTimeRangeQuery(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const TRANGE_PRESETS');
const end = src.indexOf('function rateLimitMeta');
if (start < 0 || end < 0 || end < start) throw new Error('trange helpers not found');
const host = { innerHTML: '' };
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams,
  document: { getElementById: () => host },
  $: () => host,
  esc: s => String(s == null ? '' : s),
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) +
  '\nthis.trangeState=trangeState; this.trangeQuery=trangeQuery; this.trangeLabel=trangeLabel; this.trangeMidnight=trangeMidnight;', ctx);
const q = (preset, rolling) => {
  ctx.trangeState('t').preset = preset;
  return ctx.trangeQuery('t', rolling).toString();
};
const secOf = d => String(Math.floor(d.getTime() / 1000));
const approx = (qs, wantSec) => {
  const m = /(?:^|&)from=(\d+)/.exec(qs);
  return m && Math.abs(Number(m[1]) - wantSec) < 120;
};
const now = Date.now();
const todayQ = q('today', true);
process.stdout.write(JSON.stringify({
  todayIsMidnight: todayQ === 'from=' + secOf(ctx.trangeMidnight()),
  todayNoTo: !/to=/.test(todayQ),
  rolling24: q('24', true),
  rolling72: q('72', true),
  rolling0: q('0', true),
  log0: q('0', false),
  log24From: approx(q('24', false), Math.floor((now - 24 * 3600e3) / 1000)),
  log24HasHours: /hours=/.test(q('24', false)),
  log7dFrom: approx(q('168', false), Math.floor((now - 168 * 3600e3) / 1000)),
  custom: (function () {
    const st = ctx.trangeState('t');
    st.preset = 'custom';
    st.from = new Date(2026, 8, 30, 9, 0, 0);
    st.to = new Date(2026, 8, 30, 18, 30, 0);
    return ctx.trangeQuery('t', true).toString();
  })(),
  labelCustom: ctx.trangeLabel('t'),
  labelToday: (function () { ctx.trangeState('t').preset = 'today'; return ctx.trangeLabel('t'); })(),
}));`
	f, err := os.CreateTemp(t.TempDir(), "trange-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("time range node test failed: %v\n%s", err, out)
	}
	// 与 nodeCmd 的 TZ=Asia/Shanghai 对齐：用固定 +08:00 而非 time.Local，
	// 否则 CI 跑在 UTC 时这条断言必然漂 8 小时。
	cst := time.FixedZone("CST", 8*3600)
	local := func(h, m int) string {
		return strconv.FormatInt(time.Date(2026, 9, 30, h, m, 0, 0, cst).Unix(), 10)
	}
	want := `{"todayIsMidnight":true,"todayNoTo":true,` +
		// rolling0 必须是 "hours=0"（显式全部历史）。此前期望值是空串——那恰好把
		// issue #121 的错误行为固化成了断言：空 query 会被后端的 72 小时缺省接管，
		// 于是「全部历史」显示成「近 3 天」。
		// log0 仍为空：请求记录端点没有缺省窗口，不传 from/to 就是全部历史。
		`"rolling24":"hours=24","rolling72":"hours=72","rolling0":"hours=0","log0":"",` +
		`"log24From":true,"log24HasHours":false,"log7dFrom":true,` +
		`"custom":"from=` + local(9, 0) + `&to=` + local(18, 30) + `",` +
		`"labelCustom":"9-30 09:00 → 9-30 18:30","labelToday":"今天"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("time range=%s\nwant %s", out, want)
	}
}

// 配置表单与 CFG_MAP 必须一一对应，且面板声称"可在线改"的热生效键必须真的
// 出现在表单里。
//
// 为什么需要：`logging.request_client_info` 曾经在表单里存在过，后来在某次改动中
// 被连带删掉，而 Go 侧的配置键、livecfg 热生效通路、README 的描述都还在——面板
// 少了一个开关而 Go 测试全绿，只有人肉点开配置页才会发现。这里把"表单字段 ↔
// CFG_MAP"与"关键热改键必须在表单里"两条都钉住。
func TestConfigFormMatchesCFGMap(t *testing.T) {
	src, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(src)
	htmlBytes, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)

	// CFG_MAP 块（下面两条检查共用）。
	mapBlock := js[strings.Index(js, "const CFG_MAP = {"):]
	mapBlock = mapBlock[:strings.Index(mapBlock, "\n};")]
	// 不能按行首匹配：CFG_MAP 里多个键写在同一行（`a: [...], b: [...]`），只有行首
	// 那个带换行缩进。按「前面是行首或分隔符」判定才不漏。
	inMap := func(name string) bool {
		return regexp.MustCompile(`(?:^|[\s,{])` + regexp.QuoteMeta(name) + `:\s*\[`).MatchString(mapBlock)
	}

	// 1) 表单里的每个 name 都要有 CFG_MAP 条目（否则收集/回填都拿不到它）。
	form := html[strings.Index(html, `<form id="cfgForm">`):]
	form = form[:strings.Index(form, "</form>")]
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`name="([a-z_0-9]+)"`).FindAllStringSubmatch(form, -1) {
		names[m[1]] = true
	}
	if len(names) == 0 {
		t.Fatal("未从配置表单解析出任何 name 字段")
	}
	for n := range names {
		if !inMap(n) {
			t.Errorf("表单字段 %q 在 CFG_MAP 里没有条目（保存时会被静默丢弃）", n)
		}
	}

	// 2) CFG_MAP 里的每个键都要在表单里有控件（否则回填/保存是空转）。
	for _, m := range regexp.MustCompile(`(?:^|[\s,{])([a-z_0-9]+):\s*\[`).FindAllStringSubmatch(mapBlock, -1) {
		if !names[m[1]] {
			t.Errorf("CFG_MAP 键 %q 在配置表单里没有对应控件", m[1])
		}
	}

	// 3) 明确断言这一个键：后端有配置项、README 说面板可改，UI 不能少。
	if !strings.Contains(js, "request_client_info: ['logging', 'request_client_info']") {
		t.Error("CFG_MAP 缺 request_client_info 条目")
	}
	if !names["request_client_info"] {
		t.Error("配置表单缺「记录调用来源」开关（logging.request_client_info）")
	}
	// 归档上下文开关同理：后端有配置项，面板请求记录页靠它决定能不能展开看原文。
	if !strings.Contains(js, "request_archive_context: ['logging', 'request_archive_context']") {
		t.Error("CFG_MAP 缺 request_archive_context 条目")
	}
	if !names["request_archive_context"] {
		t.Error("配置表单缺「记录请求上下文」开关（logging.request_archive_context）")
	}
}

// 同到期时间按面额降序；其余未用完包与零/负余额包分别聚合。
func TestAppJSDetailGroups(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const PK_DEFAULT_DETAIL_LIMIT');
const end = src.indexOf('function renderPackages');
if (start < 0 || end < 0) throw new Error('detail group functions not found');
const ctx = { Date, Math, Number, String, Map, Array, Object, isFinite };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.pkDetailGroups = pkDetailGroups; this.pkDetailLimit = pkDetailLimit;', ctx);
const input = [
  { id: 'small-late', size: 100, remain: 1, expires_at: 400 },
  { id: 'zero-early-b', size: 200, remain: 0, expires_at: 200 },
  { id: 'small-early', size: 100, remain: 2, expires_at: 200 },
  { id: 'large-unknown', size: 300, remain: 3, end_time: '' },
  { id: 'zero-early-a', size: 200, remain: -1, expires_at: 200 },
  { id: 'small-unknown', size: 100, remain: 1, end_time: '' },
  { id: 'large-early', size: 300, remain: 4, expires_at: 200 },
  { id: 'zero-late', size: 300, remain: 0, expires_at: 300 },
];
const before = input.map(p => p.id).join(',');
const out = ctx.pkDetailGroups(input, 2);
process.stdout.write(JSON.stringify({
  visible: out.visible.map(p => p.id),
  rest: out.rest.map(p => p.id),
  used: out.used.map(p => p.id),
  restSize: out.restSize,
  restRemain: out.restRemain,
  usedSize: out.usedSize,
  defaultLimit: ctx.pkDetailLimit({}),
  configuredLimit: ctx.pkDetailLimit({ panel: { package_detail_limit: 7 } }),
  unchanged: input.map(p => p.id).join(',') === before,
}));`
	f, err := os.CreateTemp(t.TempDir(), "detail-groups-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("detail groups node test failed: %v\n%s", err, out)
	}
	const want = `{"visible":["large-early","small-early"],"rest":["small-late","large-unknown","small-unknown"],"used":["zero-early-b","zero-early-a","zero-late"],"restSize":500,"restRemain":5,"usedSize":700,"defaultLimit":5,"configuredLimit":7,"unchanged":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("detail groups=%s want %s", out, want)
	}
}

// 精确剩余天数聚合、账号内按总余额钳制、无到期批次不进入图表。
func TestAppJSExpirySummary(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const PK_ACCOUNT_COLORS');
const end = src.indexOf('function renderExpiryDistribution');
if (start < 0 || end < 0) throw new Error('expiry summary functions not found');
const ctx = { Date, Math, Number, String, Map, Array, Object, isFinite };
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.summarizeCreditDays = summarizeCreditDays; this.pkAccountColorMap = pkAccountColorMap;', ctx);
const day = 86400000, now = 100000;
const out = ctx.summarizeCreditDays([
  { uid: 'a', remain: 100, packages: [
    { name: 'soon-a', remain: 30, expires_at: now + day },
    { name: 'later', remain: 70, expires_at: now + 7 * day },
  ] },
  { uid: 'b', remain: 55, packages: [
    { name: 'soon-b', remain: 20, expires_at: now + day },
    { name: 'unknown', remain: 5, end_time: '' },
  ] },
  { uid: 'err', error: 'offline' },
], now);
process.stdout.write(JSON.stringify({
  rows: out.rows.map(row => ({ days: row.days, credits: row.credits })),
  accountCount: out.accountCount,
  unavailable: out.unavailable,
  colorA: ctx.pkAccountColorMap([{ uid: 'b' }, { uid: 'a' }]).get('a'),
  colorB: ctx.pkAccountColorMap([{ uid: 'a' }, { uid: 'b' }]).get('b'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "expiry-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry summary node test failed: %v\n%s", err, out)
	}
	const want = `{"rows":[{"days":1,"credits":50},{"days":7,"credits":70}],"accountCount":3,"unavailable":1,"colorA":"#4f8cff","colorB":"#25b08b"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry summary=%s want %s", out, want)
	}
}
func TestIndexHTMLConfigInputsUnique(t *testing.T) {
	p := newTestPanel()
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest("GET", "/panel/", nil))
	body := rec.Body.String()

	re := regexp.MustCompile(`<input[^>]*>`)
	nameRe := regexp.MustCompile(`\sname="([^"]+)"`)
	typeRe := regexp.MustCompile(`\stype="([^"]+)"`)
	seen := map[string]int{}
	for _, tag := range re.FindAllString(body, -1) {
		nm, ty := nameRe.FindStringSubmatch(tag), typeRe.FindStringSubmatch(tag)
		// radio 组靠同名互斥，重复是正确写法；其余同名会互相覆盖。
		if nm == nil || (ty != nil && ty[1] == "radio") {
			continue
		}
		seen[nm[1]]++
	}
	if len(seen) == 0 {
		t.Fatal("no named inputs found in index.html")
	}
	for name, n := range seen {
		if n > 1 {
			t.Errorf("input name=%q 出现 %d 次（同名会互相覆盖，只保留一个）", name, n)
		}
	}
}

// TestAppJSIdsExistInHTML 钉住「app.js 里 $('id') 引用的字面 id 必须在 index.html 里存在」。
// 为什么需要：元素缺失时 $('x').innerHTML = ... 抛 TypeError，而 loadLogs 这类函数把它吞在
// try/catch 里 —— 症状是整块视图静默空白（运行日志在合并 PR #87 时就丢过一次），
// 而所有 Go 测试与 JS 语法检查全绿。
// 到期分布每行是 <details>：summary 里仍是色条 + 该日合计，展开后逐段给出
// 账号 / 来源 / 金额 / 到期时间（issue #294：段宽接近时肉眼分不出 27 和 30）。
func TestAppJSExpiryRowsExpandToAmounts(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const PK_ACCOUNT_COLORS');
// 切片终点取 renderPackages：本仓的 pkDetailCompare 排在 renderExpiryDistribution
// **之前**（渲染入口集中在 pk* 区块末尾），用上游的 pkDetailCompare 当终点会把
// 被测函数切在区间外，harness 直接 ReferenceError。
const end = src.indexOf('function renderPackages');
if (start < 0 || end < start) throw new Error('expiry render functions not found');
const host = { innerHTML: '' };
const ctx = {
  Date, Math, Number, String, Map, Array, Object, isFinite,
  $: () => host,
  esc: s => String(s),
  fmtTok: n => String(n),
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) +
  '\nthis.renderExpiryDistribution = renderExpiryDistribution;', ctx);
const day = 86400000, now = 100000;
ctx.renderExpiryDistribution([
  { uid: 'a', nickname: 'acct-a', remain: 100, packages: [
    { name: 'soon-a', remain: 30, expires_at: now + day },
    { name: 'later', remain: 70, expires_at: now + 7 * day },
  ] },
  { uid: 'b', nickname: 'acct-b', remain: 55, packages: [
    { name: 'soon-b', remain: 20, expires_at: now + day },
  ] },
], now);
const html = host.innerHTML;
process.stdout.write(JSON.stringify({
  rows: (html.match(/<details class="pk-expiry-row">/g) || []).length,
  summaries: (html.match(/<\/summary>/g) || []).length,
  details: (html.match(/class="pk-expiry-detail"/g) || []).length,
  lines: (html.match(/<div><i style="background:[^"]+"><\/i><b>/g) || []).length,
  amounts: ['<b>30</b>', '<b>20</b>', '<b>70</b>'].filter(s => html.includes(s)).length,
  names: ['acct-a', 'acct-b'].filter(s => html.includes(s)).length,
  totalStillThere: html.includes('<b>50</b>') && html.includes('<b>70</b>'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "expiry-rows-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry rows node test failed: %v\n%s", err, out)
	}
	const want = `{"rows":2,"summaries":2,"details":2,"lines":3,"amounts":3,"names":2,"totalStillThere":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry rows=%s want %s", out, want)
	}
}

// 为什么需要：合并上游 PR #87 时，排版重构版的图例（prompt/completion·均值）与 fork
// 的图例（prompt/completion/缓存命中率）两条被同时留下 —— 同一张图上并排两套重复条目，
// 用户读到「prompt completion 缓存命中率」和「prompt completion 均值」两种口径，无从
// 判断该信哪个。图例是纯静态 HTML：Go 测试与 JS 语法检查全绿，浏览器也不报错，回归
// 只能靠这条断言拦。
func TestUsageChartSingleLegend(t *testing.T) {
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	body := string(html)
	// 定位「Token 时序」那张图的卡头：页面上有多个 .uschart-hd（余额趋势也用同一套样式），
	// 只按 class 找会命中第一个（余额水位），导致图例断言永远看到 0 项 ——
	// 20261021 把「余额趋势」视图插到它前面时即踩到。改用「Token 时序」这个标签文本锚定。
	start := strings.Index(body, `class="uschart-hd">`)
	if start < 0 {
		t.Fatal("index.html 里没有 uschart-hd 卡头")
	}
	// 从每个 uschart-hd 开始找，选取其片段里含「Token 时序」的那个
	for {
		end := strings.Index(body[start:], "</div>")
		if end < 0 {
			t.Fatal("uschart-hd 卡头没有闭合的 </div>")
		}
		if strings.Contains(body[start:start+end], "Token 时序") {
			hd := body[start : start+end]
			if n := strings.Count(hd, `class="legend"`); n != 1 {
				t.Errorf("Token 时序卡头应只有 1 条图例，实际 %d 条（重复图例=同一张图两种口径）", n)
			}
			for _, item := range []string{"prompt", "completion", "缓存命中率", "均值"} {
				if n := strings.Count(hd, item); n != 1 {
					t.Errorf("图例项 %q 在卡头出现 %d 次，应为 1 次", item, n)
				}
			}
			return
		}
		next := strings.Index(body[start+1:], `class="uschart-hd">`)
		if next < 0 {
			t.Fatal("未找到「Token 时序」卡头")
		}
		start = start + 1 + next
	}
}

// TestAppJSCollectConfigClearable 钉住 collectConfig 的空串语义（吸收上游 10e17ef）。
//
// 覆盖型字段（user_agent / prompt_file）空串必须照发：漏发会让面板显示"已保存"
// 而 config.json 里的值没变（issue #102 附带发现 2）。
//
// 同时钉住反面：其余文本字段空串仍然不下发。这条同样重要——若哪天为了修上面那个
// 问题改成"所有空串都发"，表单里任何一个没填的框都会变成"请清空"，静默抹掉配置。

func TestAppJSIdsExistInHTML(t *testing.T) {
	app, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	// dynamicIds 运行时才拼进 DOM 的 id（账号行、任务行里的按钮由 render* 生成），
	// 不可能出现在 index.html 的静态骨架里 —— 它们由各自的渲染用例覆盖。
	dynamicIds := map[string]bool{
		"btnRemarks": true, // 账号池批量操作条：备注/分组按钮按行生成
	}
	n := 0
	for _, m := range regexp.MustCompile(`\$\('([A-Za-z0-9_-]+)'\)`).FindAllStringSubmatch(string(app), -1) {
		n++
		if dynamicIds[m[1]] {
			continue
		}
		if !strings.Contains(string(html), `id="`+m[1]+`"`) {
			t.Errorf("app.js 引用的 id 在 index.html 里不存在: %s", m[1])
		}
	}
	if n == 0 {
		t.Fatal("没有从 app.js 里扫到任何 id 引用，正则可能失效")
	}
}
func TestAppJSCollectConfigClearable(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const CFG_MAP');
const end = src.indexOf('/* Go 时长字段即时校验');
if (start < 0 || end < 0 || end < start) throw new Error('collectConfig region not found');
const mk = v => ({ type: 'text', value: v });
const cfgForm = { elements: {
  listen: mk(''),
  api_key: mk('secret'),
  user_agent: mk(''),
  prompt_file: mk(''),
  checkin_hours: mk(''),
}};
const ctx = {
  Date, Number, String, Math, Map, Array, Object, isNaN, URLSearchParams, Set,
  document: { getElementById: id => (id === 'cfgForm' ? cfgForm : null) },
  $: id => (id === 'cfgForm' ? cfgForm : null),
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.collectConfig = collectConfig;', ctx);
const out = ctx.collectConfig();
const has = (o, k) => Object.prototype.hasOwnProperty.call(o || {}, k);
process.stdout.write(JSON.stringify([
  has(out.upstream, 'user_agent'), (out.upstream || {}).user_agent,
  has(out.prompt, 'file'), (out.prompt || {}).file,
  has(out, 'listen'),
  has(out.schedule, 'checkin_hours'),
  out.api_key
]));`
	f, err := os.CreateTemp(t.TempDir(), "cfgc-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("collectConfig node test failed: %v\n%s", err, out)
	}
	// [user_agent 已发, 其值, prompt.file 已发, 其值, listen 未发, checkin_hours 未发, api_key]
	const want = `[true,"",true,"",false,false,"secret"]`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("collectConfig=%s want %s", strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSExpirySortedByExpiry 到期提醒按「最近到期」升序，且不分域（issue #125）。
//
// 后端 /panel/api/packages 是按**余额降序**返回的，恰好把 CN 账号都排在前面、
// global 排在末尾，看上去像"按域分组"，实际只是余额顺序。本用例刻意按这个形态构造
// 输入（余额高的到期最晚、global 余额最低），若前端不重排就会保持该顺序而失败。
//
// 日期按「今天 +N 天」生成而不是写死：写死的话过了那天用例就会自己失效。
func TestAppJSExpirySortedByExpiry(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function expBatches');
const end = src.indexOf('async function loadExpiry');
if (start < 0 || end < 0 || end < start) throw new Error('expiry region not found');
// expBatches 现在依赖 pkExpiryMs（把 end_time 归一到 CST 日期）。**不能**把切片起点
// 往前挪到 pkExpiryMs —— 中间夹着带顶层副作用的代码（$().addEventListener），
// 在 vm 里会 TypeError。这里单独精确切出该函数（到下一个顶层 function 为止）拼上。
const pkStart = src.indexOf('function pkExpiryMs');
const pkEnd = src.indexOf('\nfunction ', pkStart + 20);
if (pkStart < 0 || pkEnd < 0 || pkEnd < pkStart) throw new Error('pkExpiryMs not found');
const pkSrc = src.slice(pkStart, pkEnd);
const sink = { innerHTML: '', textContent: '', hidden: true };
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: () => sink,
  Date, Math, Number, String, Map, Array, Object, isNaN,
  lastPackages: null, lastPackagesAt: 0,
};
vm.createContext(ctx);
vm.runInContext(pkSrc + '\n' + src.slice(start, end) + '\nthis.renderExpiry = renderExpiry;', ctx);
const iso = n => {
  const d = new Date(); d.setHours(0, 0, 0, 0); d.setDate(d.getDate() + n);
  const p = x => String(x).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate());
};
const pack = (days, amount) => ({ end_time: iso(days) + ' 00:00:00', remain: amount });
// 模拟后端顺序：余额降序 → CN 高余额在前且到期最晚，global 最少且最快到期。
const d = { accounts: [
  { uid: 'a', nickname: 'cn-late',  realm: 'cn',     packages: [pack(16, 900)] },
  { uid: 'b', nickname: 'cn-mid',   realm: 'cn',     packages: [pack(12, 700)] },
  { uid: 'c', nickname: 'gl-soon',  realm: 'global', packages: [pack(2, 500)] },
  { uid: 'd', nickname: 'no-expiry', realm: 'cn',    packages: [pack(-3, 100)] },
  { uid: 'e', nickname: 'broken',   realm: 'cn',     error: 'offline' },
] };
ctx.renderExpiry(d);
const names = [...sink.innerHTML.matchAll(/<span class="exp-nm">([^<]*)<\/span>/g)].map(m => m[1]);
process.stdout.write(JSON.stringify(names));`
	f, err := os.CreateTemp(t.TempDir(), "expsort-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry sort node test failed: %v\n%s", err, out)
	}
	// 最快到期的排最前（跨域）；无 7 天内到期的与查询失败的排最后。
	const want = `["gl-soon","cn-mid","cn-late","no-expiry","broken"]`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry order=%s\nwant %s", strings.TrimSpace(string(out)), want)
	}
}

// TestAppJSExpirySnapshotRenders 到期卡片用 overview 快照即可渲染（issue #137）。
//
// 此前的死锁：卡片在 index.html 上写死 hidden，而唯一解除隐藏的语句在
// renderExpiry() 末尾——该函数只有点「检查」才被调用。按钮本身就在隐藏卡片里，
// 用户看不见也点不到，于是"积分到期提醒"这个功能等于不存在。
//
// 修复引入 renderExpirySnapshot()：吃 /overview 响应里的 credits_earliest_expiry /
// credits_earliest_remaining（state.json 现成数据，零上游请求），并显式设
// expBox.hidden = false。本用例钉住两件事：
//  1. 只给 overview 形态的输入（没有 packages 字段）也能出内容；
//  2. 渲染后 expBox.hidden 必须为 false——把这句删掉（还原 bug）测试就必须 FAIL。
func TestAppJSExpirySnapshotRenders(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderExpirySnapshot');
const end = src.indexOf('async function loadExpiry');
if (start < 0 || end < 0 || end < start) throw new Error('expiry snapshot region not found');
const sinks = {};
const mk = id => (sinks[id] = { innerHTML: '', textContent: '', hidden: true });
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: id => (sinks[id] || mk(id)),
  Date, Math, Number, String, Map, Array, Object, isNaN,
};
vm.createContext(ctx);
// hasRealTime 定义在文件靠前的公共区（ago() 也用），单独切出来注入，
// 不能从它开始切整段 —— 那会把顶层 $('keyForm').addEventListener 之类的
// 副作用代码一起带进 vm，而测试桩没有 addEventListener。
const hStart = src.indexOf('function hasRealTime');
const hEnd = src.indexOf('function ago(');
const helper = (hStart >= 0 && hEnd > hStart) ? src.slice(hStart, hEnd) : '';
vm.runInContext(helper + src.slice(start, end) + '\nthis.renderExpirySnapshot = renderExpirySnapshot;', ctx);
const day = n => {
  const d = new Date(); d.setHours(0, 0, 0, 0); d.setDate(d.getDate() + n);
  return d.toISOString();
};
// overview 形态：没有 packages 数组，只有到期快照字段。
const d = { accounts: [
  { uid: 'aaaaaaaa-1', nickname: '秋',     credits: 4099,
    credits_earliest_expiry: day(2),  credits_earliest_remaining: 499 },
  { uid: 'bbbbbbbb-2', nickname: '秋千易', credits: 3243,
    credits_earliest_expiry: day(30), credits_earliest_remaining: 43 },
  { uid: 'cccccccc-3', nickname: '长期包', credits: 900,
    credits_earliest_expiry: null,    credits_earliest_remaining: 0 },
] };
ctx.renderExpirySnapshot(d);
const html = sinks['expList'] ? sinks['expList'].innerHTML : '';
const names = [...html.matchAll(/<span class="exp-nm">([^<]*)<\/span>/g)].map(m => m[1]);
// 2 天到期的应排最前（红），30 天其次，无到期信息的排最后。
const wantNames = JSON.stringify(['秋', '秋千易', '长期包']);
const gotNames = JSON.stringify(names);
process.stdout.write(JSON.stringify({
  visible: sinks['expBox'] ? sinks['expBox'].hidden === false : false,
  rows: names.length,
  order: gotNames === wantNames,
  got: gotNames,
  want: wantNames,
}));`
	f, err := os.CreateTemp(t.TempDir(), "expsnap-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry snapshot node test failed: %v\n%s", err, out)
	}
	const want = `{"visible":true,"rows":3,"order":true,"got":"[\"秋\",\"秋千易\",\"长期包\"]","want":"[\"秋\",\"秋千易\",\"长期包\"]"}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("expiry snapshot=%s\nwant %s（visible 必须为 true，否则卡片仍隐藏）",
			strings.TrimSpace(string(out)), want)
	}
}

// TestPanelIndexExpiryBoxNotHidden 到期卡片在 HTML 骨架里不得带 hidden 属性（issue #137）。
//
// 与上一个用例互补：app.js 侧有 renderExpirySnapshot 兜底，HTML 侧若仍写死 hidden，
// 用户在首次 overview 返回前（以及 JS 加载失败时）看到的依然是空白。这个断言就是
// 那个曾经卡住整个功能的属性——把它加回去测试必须 FAIL。
func TestPanelIndexExpiryBoxNotHidden(t *testing.T) {
	b, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	// 定位到期卡片那一行，只检查它自己，避免误伤其他合法的 hidden 元素。
	idx := strings.Index(string(b), `id="expBox"`)
	if idx < 0 {
		t.Fatal(`index.html missing id="expBox"`)
	}
	lineStart := strings.LastIndex(string(b[:idx]), "\n") + 1
	lineEnd := strings.Index(string(b[idx:]), "\n")
	if lineEnd < 0 {
		lineEnd = len(b) - idx
	}
	line := string(b[lineStart : idx+lineEnd])
	if strings.Contains(line, "hidden") {
		t.Fatalf(`expBox 元素不得带 hidden（issue #137 死锁根因），实际行：%s`, strings.TrimSpace(line))
	}
}

// TestAppJSChartTooltipInsideBar 图表 tooltip 必须挂在每根柱子内部（issue #128）。
//
// <title> 在 SVG 里描述的是**父元素**。此前它被平铺在 <svg> 根下（<rect> 是自闭合的，
// 无法包含子节点），于是整张图共用一个 tooltip —— 浏览器取第一个 —— 悬停任何柱子都
// 显示同一份数据。这类问题不报错、不影响渲染，只靠肉眼看很容易漏。
//
// 断言结构：<g> 数量 == 数据点数，且每个 <g> 紧跟一个 <title>；同时确认没有
// 游离在 <g> 之外的 <title>。
func TestAppJSChartTooltipInsideBar(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function parsePointTime');
const chartStart = src.indexOf('function renderUsageChart');
if (start < 0 || chartStart < 0) throw new Error('chart functions not found');
let end = src.indexOf('\nfunction ', chartStart + 10);
if (end < 0) end = src.length;
const sinks = {};
const mk = id => (sinks[id] = { innerHTML: '', textContent: '' });
const ctx = {
  esc: s => String(s == null ? '' : s),
  fmtTok: v => String(v == null ? 0 : v),
  $: id => (sinks[id] || mk(id)),
  Date, Math, Number, String, Map, Array, Object, isNaN, Infinity, isFinite, Set,
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.renderUsageChart = renderUsageChart;', ctx);
const series = [];
for (let h = 0; h < 5; h++) {
  const d = new Date(); d.setHours(d.getHours() - (4 - h), 0, 0, 0);
  const iso = d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' +
              String(d.getDate()).padStart(2, '0') + 'T' + String(d.getHours()).padStart(2, '0');
  series.push({ t: iso, scope: 'hour', prompt_tokens: (h + 1) * 100,
                completion_tokens: (h + 1) * 10, total_tokens: (h + 1) * 110, requests: h + 1 });
}
ctx.renderUsageChart(series);
const svg = sinks['usChart'] ? sinks['usChart'].innerHTML : '';
const groups = svg.match(/<g><title>/g) || [];
const titles = svg.match(/<title>[^<]*<\/title>/g) || [];
// 游离的 <title>：前面不是 <g>（即仍平铺在根下）
const loose = (svg.match(/(?:<rect[^>]*\/>|<\/g>)<title>/g) || []).length;
process.stdout.write(JSON.stringify({
  points: series.length, groups: groups.length, titles: titles.length, loose: loose,
}));`
	f, err := os.CreateTemp(t.TempDir(), "charttip-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("chart tooltip node test failed: %v\n%s", err, out)
	}
	const want = `{"points":5,"groups":5,"titles":5,"loose":0}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("chart tooltip structure=%s\nwant %s（groups 应等于数据点数，loose 应为 0）",
			strings.TrimSpace(string(out)), want)
	}
}

// bug #1 回归：renderRequestTable 会被筛选防抖/下拉 change 单独调用，
// 它必须能在"请求记录为空"时正常渲染 —— 此前它引用了 loadLogs 的局部变量 reqErr，
// 空列表（归档关闭/无请求/筛选无命中，最常见场景）直接抛 ReferenceError。
//
// 顶层 smoke 抓不到这类问题：hash 落到 #logs 时 loadLogs 的 fetch 是永不 resolve 的
// promise，renderRequestTable 根本不会被调用。这里显式调它。
func TestRenderRequestTableWithEmptyEntries(t *testing.T) {
	nodeBin(t)
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; }, apply() { return inert; }, construct() { return inert; }, has() { return true; },
});
const sandbox = new Proxy({
  location: { hash: '#taskscenter' },
  history: { replaceState() {} },
  localStorage: { getItem: () => null, setItem() {} },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  document: { querySelectorAll: () => [], querySelector: () => inert, getElementById: () => inert, addEventListener() {}, documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: () => new Promise(() => {}),
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
vm.runInContext(src, sandbox, { filename: 'app.js' });
// 空列表渲染（bug #1 的触发条件）
try {
  vm.runInContext('reqEntries = []; reqErrText = ""; renderRequestTable();', sandbox, { filename: 'probe-empty.js' });
} catch (e) {
  console.log('EMPTY FAIL:', (e && e.message) || e); process.exit(1);
}
// 有错误文案时也要能渲染（bug #7 的展示分支）
try {
  vm.runInContext('reqErrText = "boom"; renderRequestTable();', sandbox, { filename: 'probe-err.js' });
} catch (e) {
  console.log('ERR FAIL:', (e && e.message) || e); process.exit(1);
}
console.log('RT OK');
process.exit(0);
`
	hf, err := os.CreateTemp(t.TempDir(), "rt-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hf.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	hf.Close()
	cmd := nodeCmd(hf.Name(), "app.js")
	cmd.Dir = "."
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("RT OK")) {
		t.Fatalf("renderRequestTable 空列表渲染失败: %v\n%s", err, out)
	}
}

// TestAppJSModelBusyTag 模型行渲染行为：busy/congested 必须出标签（bad 色），
// idle/normal 与缺字段必须安静——「模型与档位」是唯一能看到 congested/unavailable 的地方。
// 行为断言而非字符串断言：后者在 `if (false)` 这种「代码在但永远不跑」下仍会通过。
func TestAppJSModelBusyTag(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('// 上游模型繁忙度（/v2/chat/busy）文案');
const end = src.indexOf('function renderModels()');
if (start < 0 || end < start) throw new Error('busy block not found');
const ctx = {
  esc: (s) => String(s == null ? '' : s),
  rateCell: () => '<td></td>',
  outCell: () => '<td></td>',
  // mdRowHtml 里还会调这两个（1017 版本徽标、上游可用性标签），定义在切片区间之外。
  // node 跑不起来时这些用例会 skip，于是缺桩一直没暴露 —— 2026-10-31 CI 首跑抓到。
  is1017Model: () => false,
  mdAvailabilityTag: () => '',
};
vm.createContext(ctx);
vm.runInContext(src.slice(start, end) + '\nthis.rowHtml = mdRowHtml;', ctx);
const base = { id: 'cn:glm-5.2', supported_efforts: [], image_generation: false };
const out = {
  congested: ctx.rowHtml({ ...base, busy: 'congested' }, null),
  busy: ctx.rowHtml({ ...base, busy: 'busy' }, null),
  idle: ctx.rowHtml({ ...base, busy: 'idle' }, null),
  normal: ctx.rowHtml({ ...base, busy: 'normal' }, null),
  none: ctx.rowHtml(base, null),
};
process.stdout.write(JSON.stringify({
  congestedBad: out.congested.includes('拥堵') && out.congested.includes('tag bad'),
  busyWarn: out.busy.includes('繁忙') && out.busy.includes('tag warn'),
  idleQuiet: !out.idle.includes('拥堵') && !out.idle.includes('繁忙'),
  normalQuiet: !out.normal.includes('拥堵') && !out.normal.includes('繁忙'),
  noneQuiet: !out.none.includes('拥堵') && !out.none.includes('繁忙'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "busy-tag-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// node 可能找得到但**执行不了**（受限环境里私有目录 exec 被拒）：
	// 与其他 JS 用例同口径，先真跑一次 --version 再决定跳过。
	if _, err := nodeCmd("--version").Output(); err != nil {
		t.Skipf("node 不可执行（%v）; JS checks skipped", err)
	}
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("model busy tag node test failed: %v\n%s", err, out)
	}
	const want = `{"congestedBad":true,"busyWarn":true,"idleQuiet":true,"normalQuiet":true,"noneQuiet":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("繁忙度标签渲染不符:\n got=%s\nwant=%s", strings.TrimSpace(string(out)), want)
	}
}

// renderEventContext 只认 archiveContext 写出的三种键（system / messages / prompt）：
// 缺上下文时给提示而不是空白弹窗，content 是数组时原样 JSON（不拆结构）。
func TestAppJSRenderEventContext(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const escStart = src.indexOf('function esc(');
const start = src.indexOf('function renderEventContext(');
const end = src.indexOf('if ($(\'reqBody\'))', start);
if (escStart < 0 || start < 0 || end < 0) throw new Error('renderEventContext not found');
const ctx = { JSON, String, Object };
vm.createContext(ctx);
vm.runInContext(src.slice(escStart, src.indexOf('\n}', escStart) + 2) +
  src.slice(start, end) + '\nthis.renderEventContext = renderEventContext;', ctx);

const empty = ctx.renderEventContext(null);
if (!empty.includes('ev-ctx-empty')) throw new Error('缺上下文时应给提示块: ' + empty);

const html = ctx.renderEventContext({
  system: 'S',
  prompt: 'P',
  messages: [{ role: 'user', content: 'hello' }, { role: 'assistant', content: [{ type: 'text', text: 'hi' }] }]
});
for (const want of ['system', 'prompt', 'user', 'assistant', 'hello']) {
  if (!html.includes(want)) throw new Error('缺 ' + want + ': ' + html);
}
if (html.includes('undefined')) throw new Error('渲染出 undefined: ' + html);
if (!html.includes('&quot;type&quot;')) throw new Error('多模态块应原样 JSON 展示: ' + html);
console.log('ok');
`
	f, err := os.CreateTemp(t.TempDir(), "render-event-context-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("renderEventContext node test failed: %v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("renderEventContext=%s want ok", out)
	}
}

// TestAppJSBalanceWindowFilterWired 钉住「余额趋势」的窗口选择器与刷新按钮**真的接了事件**。
//
// 为什么需要（上游 issue #186）：这两个控件在 index.html 里一直都在，loadBalance 也会读
// `#bhWindow.value`，但没人给它们绑事件的话，只有切视图才会重跑一次 —— 用户改窗口、
// 点刷新全都没反应，看起来就是「时间筛选器失效」。本仓这两个绑定在 623be89 / 7601c9c
// 就已存在，但一直没有用例钉住，任何一次重排 app.js 都可能把它们弄丢。
//
// 判据是行为而非字面：在 node + DOM 桩里调用绑上去的处理函数，看它有没有按当前窗口值
// 去取数据，而不是 grep 源码里有没有那两行。
func TestAppJSBalanceWindowFilterWired(t *testing.T) {
	nodeBin(t) // 需要 linker 代跑时，nodeBin 会把 nodeExec/nodePrefix 配好
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; }, apply() { return inert; }, construct() { return inert; }, has() { return true; },
});
// 只有这两个控件给真对象：要读回 app.js 绑上去的 onchange/onclick 并调用它们。
const els = {};
function el(id) {
  if (!els[id]) els[id] = { id, value: '', innerHTML: '', textContent: '', style: {}, className: '', setAttribute() {}, getAttribute() { return null; }, querySelectorAll() { return []; }, addEventListener() {}, appendChild() {} };
  return els[id];
}
const fetched = [];
// 先把两个控件建出来：撤掉接线时 getElementById 不会被子调用，桩里没有它们就会
// 以「桩没拿到」这种看不清的错失败，而真正想说的是「没绑事件」。
el('bhWindow'); el('btnBalHist');
const sandbox = new Proxy({
  location: { hash: '#accounts' },   // 不要在加载期就落到 balhist，否则请求数是脏的
  history: { replaceState() {} },
  localStorage: { getItem: () => null, setItem() {} },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  document: { getElementById: id => (id === 'bhWindow' || id === 'btnBalHist') ? el(id) : inert,
    querySelectorAll: () => [], querySelector: () => inert, addEventListener() {},
    documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: u => { fetched.push(String(u)); return new Promise(() => {}); },  // 永不 resolve：只验「有请求发出」
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, WeakMap, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
try { vm.runInContext("'use strict';\n" + src, sandbox, { filename: 'app.js' }); }
catch (e) { console.log('LOAD FAIL: ' + (e && e.stack ? e.stack : e)); process.exit(2); }

function fail(m) { console.log('FAIL: ' + m); process.exit(1); }
const w = els.bhWindow, b = els.btnBalHist;
if (!w) fail('桩没拿到 #bhWindow');
if (typeof w.onchange !== 'function') fail('#bhWindow 没有绑定 onchange —— 改了窗口不会重新取数');
w.value = '1'; w.onchange();
if (!fetched.some(u => u.indexOf('/panel/api/balance_history?days=1') >= 0))
  fail('改窗口后没有按 days=1 取数，实际请求：' + JSON.stringify(fetched));
if (!b) fail('桩没拿到 #btnBalHist');
if (typeof b.onclick !== 'function') fail('#btnBalHist 没有绑定 onclick —— 刷新按钮是死的');
const before = fetched.length;
w.value = '7'; b.onclick();
if (fetched.length <= before) fail('点刷新没有重新取数');
const last = fetched[fetched.length - 1];
if (last.indexOf('days=7') < 0) fail('刷新用的是过期的窗口值，实际请求：' + last);
console.log('OK');
process.exit(0);
`
	f, err := os.CreateTemp(t.TempDir(), "balwire-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("余额趋势控件接线测试失败: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("OK")) {
		t.Fatalf("余额趋势控件接线未通过:\n%s", out)
	}
}

// TestAppJSImportPickFlow 导入页「先选文件、再导入」的两步流：选没选中必须看得见。
//
// 为什么要有这条：换包名后用户要拿 auths/*.json 迁账号，而 WebView 的 <input type=file>
// 依赖壳实现 onShowFileChooser。壳那边一旦没把文件交回来，页面只会显示「未选择文件」，
// 用户完全分不清是选择器坏了还是导入失败。所以 UI 必须把「已选 N 个」显式渲染出来，
// 并且导入按钮在没有文件时是禁用的。
func TestAppJSImportPickFlow(t *testing.T) {
	nodeBin(t)
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; }, apply() { return inert; }, construct() { return inert; }, has() { return true; },
});
// 只给导入页这几个控件真对象，其余照旧 inert。
const els = {};
function el(id, init) {
  if (!els[id]) els[id] = Object.assign({ id, textContent: '', value: '', files: null,
    hidden: false, disabled: false, style: {}, className: '',
    click() { this.clicked = (this.clicked || 0) + 1; },
    setAttribute() {}, getAttribute() { return null; }, addEventListener() {}, appendChild() {} }, init || {});
  return els[id];
}
el('importPick'); el('btnImportFiles'); el('importFile', { files: null }); el('btnPickFiles');
const sandbox = new Proxy({
  location: { hash: '#accounts' },
  history: { replaceState() {} },
  localStorage: { getItem: () => null, setItem() {} },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  document: { getElementById: id => (els[id] ? els[id] : inert),
    querySelectorAll: () => [], querySelector: () => inert, addEventListener() {},
    documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: () => new Promise(() => {}),
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, WeakMap, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
try { vm.runInContext("'use strict';\n" + src, sandbox, { filename: 'app.js' }); }
catch (e) { console.log('LOAD FAIL: ' + (e && e.stack ? e.stack : e)); process.exit(2); }

function fail(m) { console.log('FAIL: ' + m); process.exit(1); }
const pick = els.importPick, btn = els.btnImportFiles, input = els.importFile;

// ① 初始态：按钮禁用 + 明确说「还没有选择文件」
if (btn.disabled !== true) fail('没有文件时导入按钮应禁用，实际 disabled=' + btn.disabled);
if (String(pick.textContent).indexOf('还没有选择文件') < 0) fail('初始提示不对：' + pick.textContent);

// ② 选两个文件后：按钮解禁、文案给出数量与文件名（用户据此确认真的选中了）
input.files = [{ name: 'workbuddy-u1.json' }, { name: 'workbuddy-u2.json' }];
if (typeof input.onchange !== 'function') fail('#importFile 没有绑定 onchange');
input.onchange();
if (btn.disabled !== false) fail('选了文件后按钮应可用');
if (String(pick.textContent).indexOf('已选 2 个') < 0) fail('未显示已选数量：' + pick.textContent);
if (String(pick.textContent).indexOf('workbuddy-u1.json') < 0) fail('未显示文件名：' + pick.textContent);
if (String(btn.textContent).indexOf('2') < 0) fail('按钮文案没跟上数量：' + btn.textContent);

// ③ 「选择文件」按钮要把点击转给隐藏的 input（WebView 里只能靠它唤起选择器）
els.btnPickFiles.click();
if (!els.btnPickFiles.clicked) fail('「选择文件」按钮没有绑定 click');
console.log('OK');
process.exit(0);
`
	f, err := os.CreateTemp(t.TempDir(), "impflow-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("导入页两步流测试失败: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("OK")) {
		t.Fatalf("导入页两步流未通过:\n%s", out)
	}
}

// TestAppJSSwitchAddTabHidesLoginCTA 「添加账号」的底部按钮必须跟页签走。
//
// 现场（截图反馈）：切到「导入 JSON」页，底部仍挂着「获取授权链接」——用户会以为导入
// 也得先走一遍 OAuth。底部三个按钮里只有「关闭」是两条流程共用的。
func TestAppJSSwitchAddTabHidesLoginCTA(t *testing.T) {
	nodeBin(t)
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; }, apply() { return inert; }, construct() { return inert; }, has() { return true; },
});
const els = {};
function el(id) {
  if (!els[id]) els[id] = { id, hidden: false, disabled: false, textContent: '', value: '', files: null,
    style: {}, className: '', setAttribute() {}, getAttribute() { return null; },
    addEventListener() {}, appendChild() {}, querySelectorAll() { return []; } };
  return els[id];
}
['addTabLogin','addTabImport','btnStartLogin','btnCopyUrl','btnOpenUrl','btnCloseAdd'].forEach(el);
// 与 index.html 的初始状态对齐：复制/打开链接默认隐藏（否则「链接已就绪」判定会反）
els.btnCopyUrl.hidden = true; els.btnOpenUrl.hidden = true;
const tabs = [
  { dataset: { tab: 'login' }, classList: { toggle() {} } },
  { dataset: { tab: 'import' }, classList: { toggle() {} } },
];
const sandbox = new Proxy({
  location: { hash: '#accounts' }, history: { replaceState() {} },
  localStorage: { getItem: () => null, setItem() {} },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  document: { getElementById: id => (els[id] ? els[id] : inert),
    querySelectorAll: sel => (sel === '#addTabs .tab' ? tabs : []),
    querySelector: () => inert, addEventListener() {},
    documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: () => new Promise(() => {}),
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, WeakMap, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
try { vm.runInContext("'use strict';\n" + src, sandbox, { filename: 'app.js' }); }
catch (e) { console.log('LOAD FAIL: ' + (e && e.stack ? e.stack : e)); process.exit(2); }

function fail(m) { console.log('FAIL: ' + m); process.exit(1); }
if (typeof sandbox.switchAddTab !== 'function') fail('switchAddTab 未定义');

sandbox.switchAddTab('login');
if (els.btnStartLogin.hidden) fail('登录页应显示「获取授权链接」');
if (els.addTabLogin.hidden) fail('登录页应可见');
if (!els.addTabImport.hidden) fail('导入页此时应隐藏');

sandbox.switchAddTab('import');
if (!els.btnStartLogin.hidden) fail('导入页仍显示「获取授权链接」（截图里的问题）');
if (els.addTabImport.hidden) fail('导入页应可见');
if (!els.addTabLogin.hidden) fail('登录页此时应隐藏');

// 链接已就绪（复制链接可见）时，回到登录页不该再冒出「获取授权链接」
els.btnCopyUrl.hidden = false;
sandbox.switchAddTab('login');
if (!els.btnStartLogin.hidden) fail('链接已就绪时仍显示「获取授权链接」，会重复发起授权');

// 没有链接时回到登录页要能重新发起
els.btnCopyUrl.hidden = true;
sandbox.switchAddTab('import');
sandbox.switchAddTab('login');
if (els.btnStartLogin.hidden) fail('没有链接时回到登录页应恢复「获取授权链接」');
console.log('OK');
process.exit(0);
`
	f, err := os.CreateTemp(t.TempDir(), "addtab-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("页签按钮联动测试失败: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("OK")) {
		t.Fatalf("页签按钮联动未通过:\n%s", out)
	}
}

// TestAppJSExportAccountsFlow 导出已登录账号：拿到 JSON 后要能看见、能复制。
//
// 为什么主路径是「复制」而不是下载：WebView 里 <a download> 不生效（宿主没实现
// DownloadListener），点下载链接毫无反应 —— 和之前文件选择器那个坑同源。所以判据是
// 「textarea 里有内容 + 复制按钮出现 + 提示写明条数」，下载链接只当附加项。
func TestAppJSExportAccountsFlow(t *testing.T) {
	nodeBin(t)
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; }, apply() { return inert; }, construct() { return inert; }, has() { return true; },
});
const els = {};
function el(id, init) {
  if (!els[id]) els[id] = Object.assign({ id, hidden: false, disabled: false, textContent: '', value: '',
    rows: 6, files: null, href: '', download: '', style: {}, className: '',
    focus() {}, select() { this.selected = true; },
    setAttribute() {}, getAttribute() { return null; }, addEventListener() {}, appendChild() {} }, init || {});
  return els[id];
}
['btnExportAccounts','btnCopyExport','exportDownload','exportHint','exportOut'].forEach(el);
el('btnCopyExport', { hidden: true });
el('exportDownload', { hidden: true });
el('exportHint', { hidden: true });
el('exportOut', { hidden: true });

const exported = JSON.stringify([{ uid: 'u-1', refresh_token: 'RT-1' }, { uid: 'u-2', refresh_token: 'RT-2' }], null, 2);
let calls = 0;
const sandbox = new Proxy({
  location: { hash: '#accounts' }, history: { replaceState() {} },
  localStorage: { getItem: () => 'k', setItem() {} },
  navigator: { clipboard: { writeText: (t) => { sandbox.__copied = t; return Promise.resolve(); } } },
  document: { getElementById: id => (els[id] ? els[id] : inert),
    querySelectorAll: () => [], querySelector: () => inert, addEventListener() {},
    documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: (u) => {
    // 只数导出请求：页面加载时还会打 /panel/api/overview，混在一起断言会误判
    if (String(u).indexOf('/panel/api/export/accounts') < 0) return new Promise(() => {});
    calls++;
    return Promise.resolve({
      ok: true,
      text: () => Promise.resolve(exported),
      headers: { get: () => 'attachment; filename="workbuddy-accounts-x.json"' },
    });
  },
  URL: { createObjectURL: () => 'blob:fake' },
  Blob: function (parts) { this.parts = parts; },
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, WeakMap, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
try { vm.runInContext("'use strict';\n" + src, sandbox, { filename: 'app.js' }); }
catch (e) { console.log('LOAD FAIL: ' + (e && e.stack ? e.stack : e)); process.exit(2); }

(async () => {
  function fail(m) { console.log('FAIL: ' + m); process.exit(1); }
  if (typeof els.btnExportAccounts.onclick !== 'function') fail('「导出已登录账号」没有绑定 click');

  await els.btnExportAccounts.onclick();
  if (calls !== 1) fail('没有请求导出接口');
  if (els.exportOut.hidden) fail('导出后文本框仍隐藏');
  if (String(els.exportOut.value).indexOf('u-1') < 0) fail('文本框里没有导出内容：' + els.exportOut.value);
  if (els.btnCopyExport.hidden) fail('复制按钮没有出现');
  if (String(els.exportHint.textContent).indexOf('2 个账号') < 0) fail('提示没写条数：' + els.exportHint.textContent);
  if (els.exportDownload.href !== 'blob:fake') fail('下载链接没设上');
  if (String(els.exportDownload.download).indexOf('workbuddy-accounts-') < 0) fail('下载文件名没取到');

  // 复制：把 textarea 内容写进剪贴板
  await els.btnCopyExport.onclick();
  if (String(sandbox.__copied || '').indexOf('u-2') < 0) fail('复制的内容不对');

  console.log('OK');
  process.exit(0);
})().catch(e => { console.log('FAIL: ' + (e && e.stack ? e.stack : e)); process.exit(1); });
`
	f, err := os.CreateTemp(t.TempDir(), "exportflow-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("导出流程测试失败: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("OK")) {
		t.Fatalf("导出流程未通过:\n%s", out)
	}
}

// TestAppJSExportSavesToDownloads 「导出已登录账号」要真的落到系统「下载」文件夹。
//
// 为什么要走 JS 桥：WebView 里 <a download> 不生效（宿主没实现 DownloadListener），
// 而 blob: URL 宿主读不到内容 —— 网页自己下载这条路在 App 内根本走不通。所以判据是
// 「调用了 WB2API.saveJson，并把返回的落盘路径显示给用户」。
func TestAppJSExportSavesToDownloads(t *testing.T) {
	nodeBin(t)
	harness := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const inert = new Proxy(function () {}, {
  get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
  set() { return true; }, apply() { return inert; }, construct() { return inert; }, has() { return true; },
});
const els = {};
function el(id, init) {
  if (!els[id]) els[id] = Object.assign({ id, hidden: false, disabled: false, textContent: '', value: '',
    rows: 6, files: null, href: '', download: '', style: {}, className: '',
    focus() {}, select() {}, setAttribute() {}, getAttribute() { return null; },
    addEventListener() {}, appendChild() {} }, init || {});
  return els[id];
}
['btnExportAccounts','btnCopyExport','exportDownload','exportHint','exportOut'].forEach(el);
el('btnCopyExport', { hidden: true }); el('exportDownload', { hidden: true });
el('exportHint', { hidden: true }); el('exportOut', { hidden: true });

const exported = JSON.stringify([{ uid: 'u-1', refresh_token: 'RT-1' }], null, 2);
let savedName = '', savedBody = '';
const bridge = {
  saveJson: (name, content) => { savedName = name; savedBody = content; return 'ok|Download/' + name; },
};
const sandbox = new Proxy({
  location: { hash: '#accounts' }, history: { replaceState() {} },
  localStorage: { getItem: () => 'k', setItem() {} },
  navigator: { clipboard: { writeText: () => Promise.resolve() } },
  document: { getElementById: id => (els[id] ? els[id] : inert),
    querySelectorAll: () => [], querySelector: () => inert, addEventListener() {},
    documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '' },
  fetch: (u) => String(u).indexOf('/panel/api/export/accounts') < 0
    ? new Promise(() => {})
    : Promise.resolve({ ok: true, text: () => Promise.resolve(exported),
        headers: { get: () => 'attachment; filename="workbuddy-accounts-20261107.json"' } }),
  URL: { createObjectURL: () => 'blob:fake' },
  Blob: function (p) { this.parts = p; },
  WB2API: bridge,
  addEventListener() {}, removeEventListener() {},
  matchMedia: () => ({ matches: false, addEventListener() {} }),
  setInterval, clearInterval, setTimeout, clearTimeout,
  console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, WeakMap, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, Symbol, Proxy, Reflect,
}, { get(t, k) { return t[k]; }, has() { return true; } });
sandbox.window = sandbox; sandbox.globalThis = sandbox;
vm.createContext(sandbox);
try { vm.runInContext("'use strict';\n" + src, sandbox, { filename: 'app.js' }); }
catch (e) { console.log('LOAD FAIL: ' + (e && e.stack ? e.stack : e)); process.exit(2); }

(async () => {
  function fail(m) { console.log('FAIL: ' + m); process.exit(1); }
  await els.btnExportAccounts.onclick();
  if (!savedName) fail('没有调用 JS 桥 saveJson（文件不会落到下载文件夹）');
  if (savedName.indexOf('workbuddy-accounts-') < 0) fail('传给桥的文件名不对: ' + savedName);
  if (String(savedBody).indexOf('u-1') < 0) fail('传给桥的内容不是导出结果');
  if (String(els.exportHint.textContent).indexOf('下载') < 0)
    fail('提示里没有告诉用户存到哪了：' + els.exportHint.textContent);
  if (!els.exportDownload.hidden) fail('已落盘时不该再显示网页下载链接');
  console.log('OK');
  process.exit(0);
})().catch(e => { console.log('FAIL: ' + (e && e.stack ? e.stack : e)); process.exit(1); });
`
	f, err := os.CreateTemp(t.TempDir(), "exportsave-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(harness); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("导出落盘测试失败: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("OK")) {
		t.Fatalf("导出落盘未通过:\n%s", out)
	}
}

// 「每日变化」柱状图：每根柱子必须自带 <title> 子节点。
// 挂在 <svg> 根下（兄弟节点）时浏览器把它当整图说明，所有柱子共用第一条 ——
// 表现是「悬停任意柱子永远是同一行」（issue #289）。空 <g> 包裹同样没有可悬停几何。
// 故断言：标题数 == 柱子数、互不相同、且全部出现在 <rect> 开闭标签之间。
func TestAppJSDailyBarsTitlePerBar(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
// 按函数名切片：本仓库 app.js 里这些 helper 的定义顺序与上游不同（bhIsDead 在
// disabledAge 之后），所以不能按固定区间切，只能逐个取「定义到下一条 function 之前」。
function sliceFn(name) {
  const i = src.indexOf('function ' + name + '(');
  if (i < 0) throw new Error('missing function ' + name);
  const j = src.indexOf('\nfunction ', i + 1);
  return src.slice(i, j < 0 ? src.length : j);
}
const helpers = ['esc', 'ago', 'disabledAge', 'acctStateOf', 'bhIsDead', 'bhColorOf', 'measureWidth', 'lineWidthFor', 'fmtNum', 'fmtTokens', 'renderDailyBars']
  .map(sliceFn).join('\n');
const host = { innerHTML: '', clientWidth: 760 };
const legendHost = { innerHTML: '' };
const ctx = {
  Date, Number, String, Math, RegExp, isNaN, Set, Map, Array, Object, Infinity, JSON,
  CHART_FALLBACK_W: 760,
  BH_COLORS: ['#111', '#222', '#333'],
  overviewData: { accounts: [] },
  getComputedStyle: () => ({ paddingLeft: '0', paddingRight: '0' }),
  document: { getElementById: id => (id === 'bhDailyLegend' ? legendHost : host) },
  $: id => (id === 'bhDailyLegend' ? legendHost : host),
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + helpers + '\nthis.renderDailyBars=renderDailyBars;', ctx);
ctx.renderDailyBars([
  { uid: 'a', name: 'A', daily: [{ day: '2026-11-16', change: -455, full: false }, { day: '2026-11-17', change: 0, full: true }] },
  { uid: 'b', name: 'B', daily: [{ day: '2026-11-16', change: 120, full: true }, { day: '2026-11-17', change: -30, full: true }] },
]);
const svg = host.innerHTML;
const titles = [...svg.matchAll(/<title>([\s\S]*?)<\/title>/g)].map(m => m[1]);
process.stdout.write(JSON.stringify({
  barCount: (svg.match(/<rect/g) || []).length,
  closedRects: (svg.match(/<\/rect>/g) || []).length,
  titleCount: titles.length,
  uniqueTitles: new Set(titles).size,
  aTitles: titles.filter(x => x.startsWith('A ')).length,
  bTitles: titles.filter(x => x.startsWith('B ')).length,
  incompleteWarn: titles.filter(x => x.includes('采样不完整')).length,
}));`
	f, err := os.CreateTemp(t.TempDir(), "daily-bars-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("daily bars node test failed: %v\n%s", err, out)
	}
	// 4 根柱（含 A 的零值底痕）各一条自己的标题；不完整日只有 A/11-16 那一条带警告。
	const want = `{"barCount":4,"closedRects":4,"titleCount":4,"uniqueTitles":4,` +
		`"aTitles":2,"bTitles":2,"incompleteWarn":1}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("daily bars=%s\nwant %s", out, want)
	}
}

// 错误汇总「已读」（issue #288）：标记存本机 localStorage，按 last_unix 比较
// （last 只有 HH:MM:SS，跨天不可比）。断言：标记之前的行带 is-read 前缀、
// 之后的保持原样、note 里报出已读条数、隐藏已读时整行收起来。
func TestAppJSErrorSummaryReadMark(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const escStart = src.indexOf('function esc(');
const escEnd = src.indexOf('function ago(');
const start = src.indexOf('function renderErrorSummary');
const end = src.indexOf('function renderEventContext');
if ([escStart, escEnd, start, end].some(v => v < 0)) throw new Error('error summary region not found');
const els = {};
const store = { 'wb2api.errReadAt': '1700000000' };
const ctx = {
  String, Math, Number,
  localStorage: { getItem: k => (k in store ? store[k] : null) },
  $: id => (els[id] = els[id] || { innerHTML: '', textContent: '' }),
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(escStart, escEnd) + src.slice(start, end) +
  '\nthis.renderErrorSummary=renderErrorSummary;', ctx);
ctx.renderErrorSummary({ scanned: 2, updated_at: '12:00:00', rows: [
  { sev: 'warn', kind: 'k1', count: 1, sample: 'old', last_unix: 1699999999 },
  { sev: 'warn', kind: 'k2', count: 1, sample: 'new', last_unix: 1700000001 },
]});
const body = els.errBody.innerHTML;
const note1 = els.errNote.textContent;
store['wb2api.errHideRead'] = '1';
ctx.renderErrorSummary({ scanned: 2, updated_at: '12:00:00', rows: [
  { sev: 'warn', kind: 'k1', count: 1, sample: 'old', last_unix: 1699999999 },
  { sev: 'warn', kind: 'k2', count: 1, sample: 'new', last_unix: 1700000001 },
]});
process.stdout.write(JSON.stringify({
  readDimmed: body.includes('class="is-read lv-w"') && body.split('is-read').length === 2,
  freshUntouched: body.includes('class="lv-w"'),
  notedReadCount: note1.includes('已读 1'),
  hiddenKeepsFresh: els.errBody.innerHTML.includes('new') && !els.errBody.innerHTML.includes('old'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "errsum-read-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("error summary read-mark node test failed: %v\n%s", err, out)
	}
	const want = `{"readDimmed":true,"freshUntouched":true,"notedReadCount":true,"hiddenKeepsFresh":true}`
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("read-mark=%s\nwant %s", out, want)
	}
}

// TestReqModelCellRealmTag 请求记录的模型单元格要标出落域（issue #320）：
// 裸名在两域都有，只有 realm 能回答「这条打到了谁」。老归档行没有该键时**不臆测**。
func TestReqModelCellRealmTag(t *testing.T) {
	js := readPanelFile(t, "app.js")
	for _, want := range []string{
		`e.realm === 'global'`,
		`<span class="realm-tag">国际版</span>`,
		`<span class="realm-tag">国内版</span>`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("reqModelCell 缺少 %q", want)
		}
	}
	// 空 realm 不许落成「国内版」：那会让升级前的旧行看起来像 cn。
	if strings.Contains(js, `(e.realm || 'cn')`) {
		t.Error("空 realm 不应被当成 cn —— 旧行会显示成错误的域")
	}
}

// TestAppJSTokenUnitToggle 用量单位切换（52d814ae + 5e5553fa）：默认英文；
// 点击后中英文格式化同步生效并持久化 localStorage；刷新恢复中文。
func TestAppJSTokenUnitToggle(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
function run(initUnit) {
  const store = initUnit ? { 'wb2api.tokenUnit': initUnit } : {};
  const listeners = {};
  const btn = { textContent: '', addEventListener(ev, fn) { listeners[ev] = fn; } };
  const inert = new Proxy(function () {}, {
    get(t, k) { if (k === Symbol.toPrimitive) return () => ''; return inert; },
    set() { return true; }, apply() { return inert; }, construct() { return inert; }, has() { return true; },
  });
  const ctx = {
    location: { hash: '#usage' }, history: { replaceState() {} },
    localStorage: {
      getItem: k => (k in store ? store[k] : null),
      setItem: (k, v) => { store[k] = String(v); },
      removeItem: k => { delete store[k]; },
    },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    navigator: { clipboard: { writeText: () => Promise.resolve() } },
    document: {
      querySelectorAll: () => [], querySelector: () => inert,
      getElementById: id => (id === 'btnTokenUnit' ? btn : inert),
      addEventListener() {}, documentElement: inert, head: inert, body: inert, createElement: () => inert, cookie: '',
    },
    fetch: () => new Promise(() => {}), addEventListener() {}, removeEventListener() {},
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    setInterval: () => 0, clearInterval() {}, setTimeout: () => 0, clearTimeout() {},
    console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, WeakMap, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, Symbol, Proxy, Reflect,
  };
  ctx.window = ctx; ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(src + "\nthis.__api = { formatTokenCount, fmtTok, toggleTokenUnit, getStyle: () => tokenUnitStyle };", ctx, { filename: 'app.js' });
  return { btn, listeners, store, api: ctx.__api };
}
const a = run(null);
const out = { initLabel: a.btn.textContent, enFmt: a.api.formatTokenCount(187100000), enUsage: a.api.fmtTok(187100000) };
a.listeners.click();
out.zhLabel = a.btn.textContent;
out.zhStore = a.store['wb2api.tokenUnit'];
out.zhFmt = a.api.formatTokenCount(187100000);
out.zhUsage = a.api.fmtTok(187100000);
out.zhSmall = a.api.formatTokenCount(5000);
const b = run('zh');
out.restoredLabel = b.btn.textContent;
out.restoredFmt = b.api.formatTokenCount(125000);
process.stdout.write(JSON.stringify(out));`
	f, err := os.CreateTemp(t.TempDir(), "token-unit-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("token unit toggle test failed: %v\n%s", err, out)
	}
	got := strings.TrimSpace(string(out))
	for _, want := range []string{
		`"initLabel":"单位：英文"`, `"enFmt":"187.1m"`, `"enUsage":"187.10M"`,
		`"zhLabel":"单位：中文"`, `"zhStore":"zh"`, `"zhFmt":"1.9亿"`, `"zhUsage":"1.87亿"`,
		`"zhSmall":"5000"`, `"restoredLabel":"单位：中文"`, `"restoredFmt":"12.5万"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("token unit 输出缺少 %q: %s", want, got)
		}
	}
}

// TestPanelSync20261219FeaturesUpstream 面板新功能静态回归：
// 单位按钮/在途分式/吐字速率图/余额降采样/侧栏收起/首屏 theme 恢复。
func TestPanelSync20261219FeaturesUpstream(t *testing.T) {
	for _, f := range []string{"app.js", "index.html", "theme.js"} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
	app, _ := os.ReadFile("app.js")
	html, _ := os.ReadFile("index.html")
	theme, _ := os.ReadFile("theme.js")
	a, h, th := string(app), string(html), string(theme)
	for _, want := range []string{
		"function inFlightCell", "in_flight_max", "function toggleTokenUnit", "zhTokenUnits",
		"function renderUsageSpeedChart", "function decimate", "LS_NAV_COLLAPSED", "btnNavCollapse",
		"data-kpi-act",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("app.js 缺少 %q", want)
		}
	}
	for _, want := range []string{
		`id="btnTokenUnit"`, `id="usSpeedChart"`, `id="btnGitHub"`, `id="btnNavCollapse"`,
		`id="sideNav"`, `aria-controls="sideNav"`, `class="sw sw-spd"`, `speedline`, `nav-collapsed`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("index.html 缺少 %q", want)
		}
	}
	if !strings.Contains(th, "wb2api.navCollapsed") || !strings.Contains(th, "nav-collapsed") {
		t.Error("theme.js 未在首屏恢复侧栏收起状态")
	}
	for _, bad := range []string{"transition: grid-template-columns"} {
		if strings.Contains(h, bad) {
			t.Errorf("index.html 不应包含 %q", bad)
		}
	}
}
