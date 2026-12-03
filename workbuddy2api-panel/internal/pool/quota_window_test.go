package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestNoteModelQuotaParksUntilWindowReset 上游 usage.quota 报来的「已用百分比」达到阈值
// 时，该 (账号, 模型) 停车到窗口重置时刻；阈值以下的观测不动选号（#305）。
// 单账号池里「该模型无号可服务」= 已被停车，所以直接用 ModelBlockedForRealm 观测。
func TestNoteModelQuotaParksUntilWindowReset(t *testing.T) {
	const model = "hy4-flash"
	parked := func(p *Pool) bool { return p.ModelBlockedForRealm(model, "").Blocked }

	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	reset := time.Now().Add(2 * time.Hour)

	p.SetModelQuotaSkipPercent(0) // 关闭：任何百分比都不停车
	p.NoteModelQuota("u1", model, 99, reset)
	if parked(p) {
		t.Fatal("阈值为 0（关闭）时不该停车")
	}

	p.SetModelQuotaSkipPercent(90)
	p.NoteModelQuota("u1", model, 89, reset)
	if parked(p) {
		t.Fatal("89% 未达 90% 阈值，不该停车")
	}

	p.NoteModelQuota("u1", model, 90, reset)
	if !parked(p) {
		t.Fatal("达到阈值应立即停车")
	}
	blk := p.ModelBlockedForRealm(model, "")
	if blk.Reason != QuotaWindowReasonPrefix+"90% used" {
		t.Fatalf("Reason=%q want %q", blk.Reason, QuotaWindowReasonPrefix+"90% used")
	}
	if !blk.Until.Equal(reset) {
		t.Fatalf("Until=%v want %v", blk.Until, reset)
	}
	// 只停这个模型：同号别的模型照常可用（与 6004 同口径）。
	if p.ModelBlockedForRealm("glm-5.3", "").Blocked {
		t.Fatal("模型级停车不得波及同号其它模型")
	}

	// 已经结束的窗口不留下停车（下一次响应会给新百分比）。
	p2 := New("")
	p2.Add(&auth.Auth{UID: "u1"})
	p2.SetModelQuotaSkipPercent(50)
	p2.NoteModelQuota("u1", model, 60, time.Now().Add(-time.Second))
	if p2.ModelBlockedForRealm(model, "").Blocked {
		t.Fatal("已结束的窗口不该停车")
	}
}
