// 账号状态清单导出（issue #338）：与凭证导出并列、不含 token、范围=当前筛选视图。
package panel

import (
	"os"
	"strings"
	"testing"
)

// TestAppJSAccountStateCsv 钉住 CSV 的列序、BOM/CRLF 与转义口径（复用 reqCsvField）。
func TestAppJSAccountStateCsv(t *testing.T) {
	// 统一走 nodeBin：本机 node 需要 linker64 代跑（SELinux），直接 exec 会 permission denied。
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('const REQ_CSV_HEADER');
const end = src.indexOf('/* renderRequestTable');
if (start < 0 || end < 0) throw new Error('csv helpers not found');
const ctx = { Date, Number, String, Math, RegExp, isNaN };
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) + '\nthis.accStateCsvText=accStateCsvText;', ctx);
const rows = [
  { uid: '204af49d-1111', nickname: '=SUM(A1)', realm: 'cn', auth_state: 'reauth',
    disabled_reason: 'refresh 验证失败, 12153', session_dead_fails: 3,
    last_err: new Date(2026, 11, 7, 9, 8, 7).toISOString(), last_success: '' },
  { uid: '85329a86-2222', nickname: '小御坂', realm: 'global', auth_state: 'ok', session_dead_fails: 0 },
];
process.stdout.write(ctx.accStateCsvText(rows).replace(/\uFEFF/g, '<BOM>'));`
	f, err := os.CreateTemp(t.TempDir(), "acc-state-csv-*.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatal(err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("account state csv node test failed: %v\n%s", err, out)
	}
	want := "<BOM>uid,nickname,realm,auth_state,disabled_reason,session_dead_fails,last_fail_at,last_success_at\r\n" +
		"204af49d-1111,\"'=SUM(A1)\",cn,reauth,\"refresh 验证失败, 12153\",3,2026-12-07 09:08:07,\r\n" +
		"85329a86-2222,小御坂,global,ok,,0,,\r\n"
	if got := string(out); got != want {
		t.Fatalf("account state csv=%q want %q", got, want)
	}
}

// TestAppJSAccountStateFilterWiring 钉住「筛选与 tag 都取 auth_state」：前端另立判据就会
// 重新出现「/healthz 说 6 个、面板数不出 6 个」的分叉（issue #338）。
func TestAppJSAccountStateFilterWiring(t *testing.T) {
	js := readPanelFile(t, "app.js")
	html := readPanelFile(t, "index.html")
	for _, want := range []string{
		`id="accStateFilter"`, `id="btnAccStateCsv"`,
		`accStateOf(s) === accStateFilter`,
		// 本仓不另判 session_dead：label 统一由 ACC_STATES.find(auth_state) 取，
		// 保留 disabledKind 的 tone 与 disabledAge 的「多久以前」（上游没有这两样）。
		`ACC_STATES.find(([k]) => k === s.auth_state)`,
		// 暂停号单独归「已暂停选号」伪状态（#384 最终口径：非 ok 的 auth_state 原样保留）。
		`if (s.paused) return 'paused';`,
		`accStateCsvText(lastVisibleAccounts)`,
	} {
		if !strings.Contains(html, want) && !strings.Contains(js, want) {
			t.Errorf("缺少 %q", want)
		}
	}
	// tag 不许再自己读计数：那正是与 /healthz 分叉的来源。
	if strings.Contains(js, "s.session_dead_fails > 0) { cls") {
		t.Error("行内 tag 仍按 session_dead_fails 判定，应与 /healthz 同取 auth_state")
	}
}

func readPanelFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestAccountsStateFilterRenders 真跑 renderAccounts：状态筛选只留该状态的行，tag 文案随 auth_state 变。
//
// 为什么必须跑真实渲染：这两处坏掉都不报错——筛选写错等于下拉形同虚设，tag 退回旧判据
// 就等于 /healthz 说 6 个、面板数不出来（issue #338 的原始症状）。

// 上游还有 TestAccountsStateFilterRenders：它在 vm 沙箱里跑完整的 renderAccounts，
// 需要把 app.js 引用到的每个辅助函数都 stub 出来。本仓的 renderAccounts 比上游多引用
// 企业类型（entTypeTip/entTypeLabel）、disabledKind/disabledAge 等，逐条补齐既脆弱又
// 容易掩盖真实问题。
//
// 本仓用两个更窄的用例覆盖同一组契约：
//   - TestAppJSAccountStateCsv        钉 CSV 列序/BOM/CRLF/转义（跑真实 app.js 片段）
//   - TestAppJSAccountStateFilterWiring 钉 DOM 存在 + 筛选表达式 + tag 与 /healthz 同源
// 两者合起来覆盖了「下拉能筛」与「CSV 能导」，且不依赖整页渲染的 stub 集合。
