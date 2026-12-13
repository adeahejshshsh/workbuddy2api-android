package panel

// 到期提醒里「禁用 / 暂停号」的标注（上游 8e2ff9d6 的语义，按本仓快照版结构落地）。
//
// 这条为什么值得钉：冻结号不参与选号、积分无法消耗，却和可用号一起算「到期前日均需耗」，
// 会把到期压力算高（上游实测 25 个号里 10 个禁用，占未到期批次 35%）。而余额后台刷新会
// **跳过**禁用号，这些行的数据停在最后一次成功刷新，日期一过又被静默丢掉 —— 看起来像
// 「积分被消耗了」。所以必须：标「不可消耗」、日均需耗留 —，但**保留日期与金额**。
//
// 变异判据：把 renderExpirySnapshot 里的 frozen 分支删掉（无论按 disabled/paused 判，
// 还是把 daily 改回无条件计算），本用例红。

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

	if strings.Count(body, "不可消耗") < 2 {
		t.Fatalf("禁用/暂停号应各带一处「不可消耗」标注，got %s", body)
	}
	if !strings.Contains(body, "已禁用") || !strings.Contains(body, "已暂停") {
		t.Fatalf("两种冻结原因要能区分，got %s", body)
	}
	// 冻结号的日均需耗必须是「—」，且明确写不可消耗；可用号仍照常给数值。
	if !strings.Contains(body, "到期前日均需耗 <b>—</b>（不可消耗）") {
		t.Fatalf("冻结号日均需耗应为 —，got %s", body)
	}
	if strings.Count(body, "到期前日均需耗 ≥<b>") != 1 {
		t.Fatalf("只有可用号才该算日均需耗，got %s", body)
	}
	// 日期与金额不能因为冻结就藏起来：那是「到期前重登」的真实行动信号。
	for _, want := range []string{"900", "300"} {
		if !strings.Contains(body, want) {
			t.Fatalf("冻结号的金额 %s 不该被隐藏，got %s", want, body)
		}
	}
	if !strings.Contains(body, "其中 2 个不可消耗") {
		t.Fatalf("说明行应带不可消耗数量，got %s", body)
	}
}
