package pool

import (
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 积分线规则（issue #309）：同一条黑名单，积分低于线的号被拦、高于线的号照旧能用。
//
// 用户要的是「同样一批号，有的还有 3000 分、有的只剩几百」时，让低分的号别去跑贵模型，
// 而不是把贵模型整体关掉。所以拦不拦必须看运行期余额，不能展开进 ruleDeny。
func TestRuleMinCreditsBlocksOnlyBelowLine(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "poor"})
	p.Add(&auth.Auth{UID: "rich"})
	p.SetCreditsDetailed("poor", 500, 500, 0, time.Time{}, 0)
	p.SetCreditsDetailed("rich", 5000, 5000, 0, time.Time{}, 0)

	rule, err := p.UpsertRule(ModelRule{
		Name: "贵模型-低分不跑", Mode: RuleModeDeny,
		Models: []string{"expensive", "cn:expensive-cn"}, MinCredits: 1000,
	})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p.AssignRules("poor", []string{rule.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}
	if _, err := p.AssignRules("rich", []string{rule.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}

	if !p.RuleBlocked("poor", "expensive") {
		t.Fatal("低于积分线的号应被拦")
	}
	if p.RuleBlocked("rich", "expensive") {
		t.Fatal("高于积分线的号不该被拦（这正是这条规则存在的意义）")
	}
	// 域前缀同样生效，且**只**拦规则里列出的模型。
	if !p.RuleBlocked("poor", "cn:expensive-cn") {
		t.Fatal("cn: 前缀的条目也要按积分线生效")
	}
	if p.RuleBlocked("poor", "cheap") {
		t.Fatal("规则之外的模型不该被拦")
	}

	// 余额涨过线（充值/到账）→ 立刻解除，无需改规则。
	p.SetCreditsDetailed("poor", 1500, 1500, 0, time.Time{}, 0)
	if p.RuleBlocked("poor", "expensive") {
		t.Fatal("余额涨过积分线后应立刻能用")
	}
}

// 积分线 0 = 不看积分（老规则行为逐字不变）。
func TestRuleMinCreditsZeroIgnoresBalance(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.SetCreditsDetailed("u1", 999999, 999999, 0, time.Time{}, 0)
	r, err := p.UpsertRule(ModelRule{Name: "硬黑", Mode: RuleModeDeny, Models: []string{"m"}})
	if err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}
	if _, err := p.AssignRules("u1", []string{r.ID}); err != nil {
		t.Fatalf("AssignRules: %v", err)
	}
	if !p.RuleBlocked("u1", "m") {
		t.Fatal("没有积分线时黑名单必须一直生效")
	}
}

// 白名单 + 积分线直接拒绝：语义变成「低分号只能用这几个」，与黑名单那条路不同，
// 展开也做不到按余额切换——不猜运维想要哪一个。
func TestRuleMinCreditsRejectedOnAllowList(t *testing.T) {
	p := New("")
	_, err := p.UpsertRule(ModelRule{
		Name: "白名单带积分线", Mode: RuleModeAllow,
		Models: []string{"cheap"}, MinCredits: 1000,
	})
	if err == nil || !strings.Contains(err.Error(), "积分线只支持黑名单") {
		t.Fatalf("allow + 积分线应被拒绝，得到 err=%v", err)
	}
	if _, err := p.UpsertRule(ModelRule{
		Name: "负线", Mode: RuleModeDeny, Models: []string{"m"}, MinCredits: -1,
	}); err == nil {
		t.Fatal("负积分线应被拒绝")
	}
}
