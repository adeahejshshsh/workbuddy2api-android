// 媒体派发前的「扣完本次预估不低于保留线」硬下限（hub 96085081f）。
// 账户级 reserveBlocked 只比「当前余额」：余额 150、保留线 100 的号照样能接一条
// 103 积分的视频，一次就打到 47。这里验新闸门拦得住、边界不误伤。
package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func newMediaPool(t *testing.T, creditsTotal int64, rate map[string]map[string]string) *Pool {
	t.Helper()
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(100)
	p.SetModelRateOf(rates(rate))
	e := &auth.Auth{UID: "m"}
	auth.BackfillRealmFor(e, "cn")
	p.Add(e)
	p.SetCredits("m", 150, creditsTotal)
	return p
}

func TestMediaCostBreachesReserveFloor(t *testing.T) {
	p := newMediaPool(t, 1000, map[string]map[string]string{"cn": {"paid": "1.0"}})
	if a := p.PickExcludingForRealmCost(nil, "paid", "cn", 103); a != nil {
		t.Fatalf("150-103=47 < reserve 100，应拦，got %v", a)
	}
	// 对照组：同一号走既有选号（cost=0）照旧可选——证明拦的是新闸门而不是 reserveBlocked。
	if a := p.PickExcludingForRealm(nil, "paid", "cn"); a == nil {
		t.Fatal("对照组：既有 PickExcludingForRealm 应仍能选中该号")
	}
}

func TestMediaCostExactlyAtReserve(t *testing.T) {
	p := newMediaPool(t, 1000, map[string]map[string]string{"cn": {"paid": "1.0"}})
	// 150-50 = 100 == reserve：不低于保留线，放行。
	if a := p.PickExcludingForRealmCost(nil, "paid", "cn", 50); a == nil {
		t.Fatal("扣完恰好等于保留线应放行，got nil")
	}
}

func TestMediaCostFreeModelExempt(t *testing.T) {
	p := newMediaPool(t, 1000, map[string]map[string]string{"cn": {"free": "0.00"}})
	if a := p.PickExcludingForRealmCost(nil, "free", "cn", 103); a == nil {
		t.Fatal("免费档应豁免保留线，got nil")
	}
}

func TestMediaCostUnknownBalanceNotBlocked(t *testing.T) {
	withNoPickGap(t)
	p := New("")
	p.SetCostExploreInterval(0)
	p.SetReserveCredits(100)
	p.SetModelRateOf(rates(map[string]map[string]string{"cn": {"paid": "1.0"}}))
	e := &auth.Auth{UID: "m"}
	auth.BackfillRealmFor(e, "cn")
	p.Add(e)
	p.SetCredits("m", 150, 0) // creditsTotal=0 = 余额未知
	if a := p.PickExcludingForRealmCost(nil, "paid", "cn", 103); a == nil {
		t.Fatal("余额未知不应按保留线拦（与 reserveBlocked 同口径），got nil")
	}
}

func TestMediaCostFallbackPathRespectsFloor(t *testing.T) {
	p := newMediaPool(t, 1000, map[string]map[string]string{"cn": {"paid": "1.0"}})
	// 唯一号进软冷却：健康候选为空时必须走兜底；兜底同样不能把「扣完跌破保留线」的号捞回来。
	p.Cooldown("m", CoolSoft, 2*time.Minute, "test")
	if a := p.PickExcludingForRealmCost(nil, "paid", "cn", 103); a != nil {
		t.Fatalf("兜底路径也应受预估闸门约束，got %v", a)
	}
}
