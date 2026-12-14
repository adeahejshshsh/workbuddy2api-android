// 保留积分「软线」（reserve_credits_soft）：跌破软线只停**新会话**，已经绑定在该号
// 上的会话继续烧到硬线（reserve_credits）才换号。上游前缀缓存按账号算，几十万 token
// 的会话在临界点被换走就要整段重算（上游 #102）。
package pool

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestReserveSoftStopsNewSessionsOnly 软线挡新会话、放行已绑定会话。
// 缺这条断言，软线可能退化成「什么都不拦」或「连老会话也拦」而测试仍然绿。
func TestReserveSoftStopsNewSessionsOnly(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(10)
	p.SetReserveCreditsSoft(100)
	p.Add(&auth.Auth{UID: "mid"})
	p.SetCredits("mid", 90, 500) // 软线以下、硬线以上

	if a := p.PickExcluding(nil); a != nil {
		t.Fatalf("新会话：credits=90 <= 软线 100 不该再分配，got %s", a.UID)
	}
	if a := p.PickByUIDForModel("mid", ""); a == nil {
		t.Fatal("已绑定会话应继续用到硬线 10，got nil")
	}
}

// TestReserveSoftStillHonoursHardLine 硬线对老会话照旧生效：烧穿到硬线就必须换号，
// 软线只是把「提前换」挪后，不是取消保护。
func TestReserveSoftStillHonoursHardLine(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(10)
	p.SetReserveCreditsSoft(100)
	p.Add(&auth.Auth{UID: "broke"})
	p.SetCredits("broke", 5, 500)

	if a := p.PickByUIDForModel("broke", ""); a != nil {
		t.Fatalf("credits=5 <= 硬线 10 时老会话也必须让路，got %s", a.UID)
	}
}

// TestReserveSoftOffKeepsOldBehaviour 软线未配（0）= 关闭，与旧版一致。
func TestReserveSoftOffKeepsOldBehaviour(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(10)
	p.Add(&auth.Auth{UID: "mid"})
	p.SetCredits("mid", 90, 500)

	if a := p.PickExcluding(nil); a == nil {
		t.Fatal("软线关闭时 credits=90 > 硬线 10，应照旧接新会话")
	}
}

// TestReserveSoftBelowHardLineStillUsesHard 软线配得比硬线**低**时不能放宽：
// 两者都该按更严的硬线判（软线是「提前停」的线，不是「允许烧更深」的线）。
// 「要烧到底」由账号级覆盖（reserve_credits_by_uid）表达，它压过软线，见
// TestReserveUIDSoftLineYields。
func TestReserveSoftBelowHardLineStillUsesHard(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(100)
	p.SetReserveCreditsSoft(10)
	p.Add(&auth.Auth{UID: "low"})
	p.SetCredits("low", 50, 500) // 软线 10 之上、硬线 100 之下

	if a := p.PickExcluding(nil); a != nil {
		t.Fatalf("软线低于硬线时新会话仍应按硬线 100 拦下，got %s", a.UID)
	}
}
