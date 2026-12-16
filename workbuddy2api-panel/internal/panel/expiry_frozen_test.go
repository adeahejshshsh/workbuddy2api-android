package panel

// 到期提醒三档（上游 44f8f3df，按本仓快照版结构落地）：可用 / 已暂停 / 已禁用。
//
// 已禁用：不参与选号、余额后台刷新还会跳过，积分无法消耗 → 日均需耗留 —、标「不可消耗」，
// 但保留日期与金额（到期前重登是行动信号）。
// 已暂停：只影响派发，签到 / 保活 / 余额刷新照常，恢复选号后积分仍能在到期前用 →
// 照常算日均需耗，只加「已暂停 · 暂不消耗」标签。
//
// 变异判据：把暂停号也按禁用处理（日均 — 或标不可消耗）、或把禁用号改回算日均，本用例红。

import (
	"os"
	"strings"
	"testing"
)

func TestAppJSExpiryFrozenAccounts(t *testing.T) {
	nodeBin(t) // 走 linker64 中介，裸 exec.LookPath("node") 会 permission denied
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function renderExpirySnapshot(d) {');
const end = src.indexOf('async function loadExpiry(');
if (start < 0 || end < 0) throw new Error('renderExpirySnapshot not found');
const ctx = {
  Number, String, Math, Date, JSON,
  esc: s => String(s),
  fmtTok: n => String(n),
  hasRealTime: s => !!s,
  expList: { innerHTML: '' },
  expNote: { textContent: '' },
  expBox: { hidden: true },
};
ctx.$ = id => ctx[id];
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) +
  '\nthis.renderExpirySnapshot=renderExpirySnapshot;', ctx);
const day = n => {
  const d = new Date(Date.now() + n * 86400000);
  const p2 = x => String(x).padStart(2, '0');
  return d.getFullYear() + '-' + p2(d.getMonth() + 1) + '-' + p2(d.getDate());
};
ctx.renderExpirySnapshot({accounts: [
  {uid: 'ok1', nickname: 'OK1', credits_earliest_expiry: day(5) + 'T00:00:00+08:00', credits_earliest_remaining: 100},
  {uid: 'd1', nickname: 'D1', disabled: true, credits_earliest_expiry: day(2) + 'T00:00:00+08:00', credits_earliest_remaining: 900},
  {uid: 'p1', nickname: 'P1', paused: true, credits_earliest_expiry: day(1) + 'T00:00:00+08:00', credits_earliest_remaining: 300},
]});
process.stdout.write(JSON.stringify({html: ctx.expList.innerHTML, note: ctx.expNote.textContent}));`
	f, err := os.CreateTemp(t.TempDir(), "expiry-frozen-*.cjs")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("expiry-frozen node test failed: %v\n%s", err, out)
	}
	body := string(out)

	if !strings.Contains(body, "已禁用·不可消耗") {
		t.Fatalf("禁用号应标「已禁用·不可消耗」，got %s", body)
	}
	if !strings.Contains(body, "已暂停 · 暂不消耗") {
		t.Fatalf("暂停号应标「已暂停 · 暂不消耗」，got %s", body)
	}
	// 禁用号日均需耗必须是「—」（仅此一处）；可用号与暂停号都照常给数值（两处）。
	if strings.Count(body, "到期前日均需耗 <b>—</b>（不可消耗）") != 1 {
		t.Fatalf("只有禁用号的日均需耗应为 —，got %s", body)
	}
	if strings.Count(body, "到期前日均需耗 ≥<b>") != 2 {
		t.Fatalf("可用号与暂停号都该算日均需耗，got %s", body)
	}
	if strings.Contains(body, "已暂停 · 暂不消耗") && strings.Contains(body, "已暂停·不可消耗") {
		t.Fatalf("暂停号不该被标成「不可消耗」，got %s", body)
	}
	// 日期与金额不能因为冻结就藏起来：那是「到期前重登」的真实行动信号。
	for _, want := range []string{"900", "300"} {
		if !strings.Contains(body, want) {
			t.Fatalf("冻结号的金额 %s 不该被隐藏，got %s", want, body)
		}
	}
	if !strings.Contains(body, "1 个已暂停（仍可恢复），1 个已禁用不可消耗") {
		t.Fatalf("说明行应分列已暂停与已禁用数量，got %s", body)
	}
}
