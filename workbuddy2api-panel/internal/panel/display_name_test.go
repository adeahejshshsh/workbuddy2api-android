package panel

// 显示名判定的三档回落（上游 0d040ef7 的语义）。
//
// 为什么值得钉：账号名此前由三十多个调用点各拼一份（uid8 / '未命名' / uid / "昵称 uid8"），
// 同一个号在不同页面显示不同名字 —— 没写备注的号尤其明显。判定收进 remarkName /
// remarkNameWithUID 之后，任何调用点都不该再自己拼兜底。
//
// 变异判据：把 remarkName 里的 nicknameOf 分支删掉（退回 nameHtml），本用例红；
// 把 remarkNameWithUID 的 ghost 去掉，也红。

import (
	"os"
	"strings"
	"testing"
)

func TestAppJSDisplayNameFallback(t *testing.T) {
	nodeBin(t)
	script := `const fs = require('fs');
const vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const start = src.indexOf('function remarkKey(');
const end = src.indexOf('function storeRemarks(');
if (start < 0 || end < 0) throw new Error('display-name helpers not found');
const ctx = {
  String, Math, JSON, Array,
  esc: s => String(s),
  overviewData: {accounts: [
    {uid: 'u-remark', nickname: 'NickA', remark: '备注A'},
    {uid: 'u-nick', nickname: 'NickB'},
    {uid: 'u-bare'},
  ]},
  remarksAll: () => ({}),
};
vm.createContext(ctx);
vm.runInContext("'use strict';\n" + src.slice(start, end) +
  '\nthis.remarkName=remarkName;this.remarkNameWithUID=remarkNameWithUID;this.nicknameOf=nicknameOf;', ctx);
process.stdout.write(JSON.stringify({
  // 有备注：备注 + 原标识虚体
  withRemark: ctx.remarkName('u-remark', 'FALLBACK'),
  // 没备注但有昵称：直接用昵称，不再显示 uid8 兜底
  nickOnly: ctx.remarkName('u-nick', 'u-nick8x'),
  // 只有 uid8：退回调用点的兜底
  bare: ctx.remarkName('u-bare', 'u-bare8x'),
  // 只有一列账号的表：昵称 + uid8 虚体（定位得到）
  withUID: ctx.remarkNameWithUID('u-nick', 'u-nick8x'),
  // 备注存在时 withUID 与 remarkName 同形
  withUIDRemark: ctx.remarkNameWithUID('u-remark', 'u-remark8x'),
}));`
	f, err := os.CreateTemp(t.TempDir(), "display-name-*.cjs")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	if _, err := f.WriteString(script); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.Close()
	out, err := nodeCmd(f.Name(), "app.js").CombinedOutput()
	if err != nil {
		t.Fatalf("display-name node test failed: %v\n%s", err, out)
	}
	body := string(out)

	for _, want := range []string{
		`"withRemark":"备注A<span class=\"rm-ghost\">FALLBACK</span>"`,
		`"nickOnly":"NickB"`,
		`"bare":"u-bare8x"`,
		`"withUID":"NickB<span class=\"rm-ghost\">u-nick8x</span>"`,
		`"withUIDRemark":"备注A<span class=\"rm-ghost\">u-remark8x</span>"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺少 %s\n got %s", want, body)
		}
	}
}
