package panel

import (
	"strings"
	"testing"
)

// 账号池多选 + 批量暂停/恢复选号（上游 c00df85c）与主题三态（1f1e9fa9）的接线守卫。
func TestAccMultiSelectAndThemeWiring(t *testing.T) {
	js := readPanelFile(t, "app.js")
	html := readPanelFile(t, "index.html")
	for _, want := range []string{
		`const accSel = new Set()`,
		`function syncAccSelBar()`,
		`data-acc-sel="`,
		`input[data-acc-sel]`,
		`async function runSelBatch(`,
		`data-sact="keep"`,
		`id="accSelAll"`,
		`id="accSelBar"`,
		`id="accSelCnt"`,
	} {
		if !strings.Contains(js, want) && !strings.Contains(html, want) {
			t.Errorf("缺少多选接线 %q", want)
		}
	}
	// 勾选态由集合重画，空快照不得清掉已选（与 accGroupFilter 同款守卫）。
	for _, want := range []string{
		`if (accSel.size && lastAccountsList.length) {`,
		`all.checked = vis > 0 && picked === vis;`,
		`all.indeterminate = picked > 0 && picked < vis;`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("缺少勾选守卫 %q", want)
		}
	}
	// 主题三态：点回 auto 要删键（不再两态翻转）。
	for _, want := range []string{
		`theme === 'light' ? 'dark' : 'auto'`,
		`localStorage.removeItem(LS_THEME)`,
		`mqTheme.addEventListener('change'`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("缺少主题三态接线 %q", want)
		}
	}
}

// 请求记录页的推理筛选接线（上游 cc8fb0c1 的语义，落在本仓请求记录表）。
func TestRequestLogEffortFilterWiring(t *testing.T) {
	js := readPanelFile(t, "app.js")
	html := readPanelFile(t, "index.html")
	for _, want := range []string{
		`id="reqEffort"`, `<option value="off">关闭思考</option>`,
		`function eventEffortOffReq(`, `s === 'off' || s === 'none' || s === 'disabled'`,
		`eventEffortOff(e) !== (f.effort === 'off')`,
		`$('reqEffort').onchange`,
	} {
		if !strings.Contains(js, want) && !strings.Contains(html, want) {
			t.Errorf("缺少推理筛选接线 %q", want)
		}
	}
}
