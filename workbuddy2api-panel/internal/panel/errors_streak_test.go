package panel

// 活跃上报的自检行不能算「上报失败」（issue #317）。
//
// `activity <号>: report OK but streak.days=0` 里上报本身已经 200，这是回读连登天数
// 的只读自检没对上。归到「活跃上报失败」会让人去查账号，而账号完全正常。

import "testing"

func TestStreakSelfCheckIsNotActivityFailure(t *testing.T) {
	for _, line := range []string{
		"WARN: activity 132****1486(1788189d): report OK but streak.days=0 (silent drop?)",
		"WARN: activity 191****3021(ad35f8f2): streak check failed (report OK): json: cannot unmarshal string",
	} {
		kind, _, sev := kindOf(line)
		if kind != "活跃自检未对上（上报已 200）" {
			t.Errorf("%q 归类=%q want 活跃自检未对上（上报已 200）", line, kind)
		}
		if sev != sevInfo {
			t.Errorf("%q 严重度=%q want %q（上报已成功，不该进 bad/warn）", line, sev, sevInfo)
		}
	}
	// 对照：真的上报失败仍是「活跃上报失败」。
	kind, _, sev := kindOf("WARN: activity 132****1486(1788189d): upstream 429 soft_rate")
	if kind != "限流/额度" || sev != sevBad {
		t.Errorf("真限流归类=%q sev=%q want 限流/额度 bad", kind, sev)
	}
	if k, _, _ := kindOf("WARN: activity 132****1486(1788189d): transport error: connection refused"); k != "传输失败" {
		t.Errorf("真传输失败归类=%q want 传输失败", k)
	}
}
