package pool

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 延迟感知路由的用例。
//
// 为什么值得测（20261127 实测背景）：选号此前完全不看延迟 —— 两个号 82%/59% 的
// 请求首字节 >4s（均值 8.6s / 6.6s）却拿到最多流量，两个 0% 慢的号只分到零星请求，
// 整体 tok/s 被拖到 34。加这个乘数就是为了治它。
//
// 最该守住的两条：
//  1. **无样本不降权** —— 否则新号永远选不到（冷启动饿死）。
//  2. **有下限** —— 慢号压到 0 会既失去兜底、又永远拿不到样本证明自己变快
//     （weightOfScaled 里删掉的「成功率 ×3」正是死在「永不恢复」上）。

func newEntry(uid string) *entry {
	return &entry{a: &auth.Auth{UID: uid}}
}

// TestLatencyFactorNoSampleIsNeutral 无样本 → 1.0（不奖不罚）。
func TestLatencyFactorNoSampleIsNeutral(t *testing.T) {
	p := New("")
	e := newEntry("u1")
	if got := p.latencyFactor(e, 0); got != 1.0 {
		t.Fatalf("无样本因子 = %v, want 1.0（冷启动不得降权，否则新号永远选不到）", got)
	}
}

// TestLatencyFactorDecaysWithLatency 越慢乘数越小，且单调。
func TestLatencyFactorDecaysWithLatency(t *testing.T) {
	p := New("")
	var prev float64 = 2 // 大于任何可能值，保证单调下降
	for _, ms := range []float64{800, 1500, 2000, 4000, 8600} {
		e := newEntry("u")
		e.hasLatency = true
		e.latencyEWMA = ms
		f := p.latencyFactor(e, 0)
		if f >= prev {
			t.Fatalf("延迟 %vms 因子 %v 未低于上档 %v（应单调下降）", ms, f, prev)
		}
		if f <= 0 {
			t.Fatalf("延迟 %vms 因子 %v 必须 >0", ms, f)
		}
		prev = f
	}
}

// TestLatencyFactorFloor 极慢也不低于下限，保证慢号仍有兜底与自证机会。
func TestLatencyFactorFloor(t *testing.T) {
	p := New("")
	e := newEntry("u")
	e.hasLatency = true
	e.latencyEWMA = 600000 // 10 分钟，荒谬值
	if got := p.latencyFactor(e, 0); got != latencyWeightFloor {
		t.Fatalf("极慢因子 = %v, want 下限 %v（压到 0 会让慢号永无翻身）", got, latencyWeightFloor)
	}
}

// TestNoteLatencyEWMAConverges 快号持续喂快样本 → EWMA 收敛到快值。
func TestNoteLatencyEWMAConverges(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	for i := 0; i < 20; i++ {
		p.NoteLatency("u1", 1000)
	}
	p.mu.Lock()
	got := p.byUID["u1"].latencyEWMA
	p.mu.Unlock()
	if got < 990 || got > 1010 {
		t.Fatalf("EWMA = %v, want ≈1000（20 个同值样本后应收敛）", got)
	}
}

// TestNoteLatencyRecoversAfterBecomingFast ⭐ 关键：慢号变快后 EWMA 能爬回来。
//
// 这是与「累计平均」的核心区别 —— 后者一旦记下 8 秒，之后喂多少 1 秒都拉不回来，
// 账号就被永久压权。EWMA 必须遗忘。
func TestNoteLatencyRecoversAfterBecomingFast(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})

	for i := 0; i < 10; i++ {
		p.NoteLatency("u1", 8600) // 先用 10 个慢样本把它压下去
	}
	p.mu.Lock()
	slow := p.byUID["u1"].latencyEWMA
	p.mu.Unlock()
	if slow < 7000 {
		t.Fatalf("慢样本后 EWMA = %v, want 接近 8600", slow)
	}

	for i := 0; i < 30; i++ {
		p.NoteLatency("u1", 1000) // 变快：30 个快样本
	}
	p.mu.Lock()
	fast := p.byUID["u1"].latencyEWMA
	p.mu.Unlock()
	if fast > 1500 {
		t.Fatalf("变快后 EWMA = %v, want <1500 —— EWMA 必须遗忘旧样本，否则账号被永久压权", fast)
	}
	if fast >= slow {
		t.Fatalf("EWMA 未下降（%v → %v）", slow, fast)
	}
}

// TestNoteLatencyIgnoresNonPositive 0/负值不得污染（非流式传 0）。
func TestNoteLatencyIgnoresNonPositive(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.NoteLatency("u1", 0)
	p.NoteLatency("u1", -5)
	p.mu.Lock()
	e := p.byUID["u1"]
	has, v := e.hasLatency, e.latencyEWMA
	p.mu.Unlock()
	if has || v != 0 {
		t.Fatalf("非正值被计入（has=%v ewma=%v）—— 非流式 0 会误判成「极快」", has, v)
	}
}

// TestLatencyAffectsWeight 集成：慢号的实际选号权重应低于快号。
func TestLatencyAffectsWeight(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "fast"})
	p.Add(&auth.Auth{UID: "slow"})
	for i := 0; i < 20; i++ {
		p.NoteLatency("fast", 1200)
		p.NoteLatency("slow", 8600)
	}

	p.mu.Lock()
	ef := p.byUID["fast"]
	es := p.byUID["slow"]
	wf := p.weightOfScaled(ef, 1000, time.Now(), 1, 0)
	ws := p.weightOfScaled(es, 1000, time.Now(), 1, 0)
	p.mu.Unlock()

	if ws >= wf {
		t.Fatalf("慢号权重 %v 未低于快号 %v —— 延迟乘数没生效", ws, wf)
	}
	// 两者余额/闲置相同（都刚 Add，credits 0、lastUsed 零值），
	// 所以权重比应完全由延迟乘数决定。
	ratio := wf / ws
	if ratio < 2 {
		t.Fatalf("快慢权重比 = %.2f, want ≥2（1.2s vs 8.6s 应拉开关差距）", ratio)
	}
}

// TestLatencyRelativeRefIgnoresGlobalSlowdown ⭐ 核心：全员一起变慢时不降权。
//
// 这是 20261127 首版翻车的直接教训：固定 2000ms 基准下，上游整体排队会让所有号
// 一起超过基准，于是每个号都被降权 —— 但相对份额完全没变（都乘了同一个系数），
// 白白改了绝对权重、还可能影响与其它因子的配比。
func TestLatencyRelativeRefIgnoresGlobalSlowdown(t *testing.T) {
	p := New("")
	fast := newEntry("f")
	slow := newEntry("s")
	fast.hasLatency, fast.latencyEWMA = true, 1200
	slow.hasLatency, slow.latencyEWMA = true, 8600

	// 场景 A：只有这两个号，中位数取二者之一（len=2 时取 vals[1]=8600）
	refA := latencyRefLocked([]*entry{fast, slow})
	fa := p.latencyFactor(fast, refA)

	// 场景 B：全员整体慢 3 倍（模拟上游排队）
	fast2 := newEntry("f2")
	slow2 := newEntry("s2")
	fast2.hasLatency, fast2.latencyEWMA = true, 1200*3
	slow2.hasLatency, slow2.latencyEWMA = true, 8600*3
	refB := latencyRefLocked([]*entry{fast2, slow2})
	fb := p.latencyFactor(fast2, refB)

	if diff := fa - fb; diff > 0.05 || diff < -0.05 {
		t.Fatalf("全员变慢后快号权重 %.3f → %.3f 变化过大，want 基本不变（相对基准应抵消全局波动）", fa, fb)
	}
}

// TestLatencyFreeAccountStillDownweighted ⭐ 免费号不豁免。
//
// 降权是「少分点流量」不是「不用它」：免费号照样参与分流、照样兜底，只是不该
// 因为慢而挤到快号前面。真正的风险是被压到完全选不到，那个由下限兜住。
func TestLatencyFreeAccountStillDownweighted(t *testing.T) {
	p := New("")
	p.modelRateOf = func(realm, model string) string { return "0" } // 免费档
	free := newEntry("free")
	free.hasLatency, free.latencyEWMA = true, 8600

	f := p.latencyFactor(free, 1500)
	if f >= 1.0 {
		t.Fatalf("免费号慢速因子 = %v，want <1（免费号不该豁免延迟降权）", f)
	}
	if f < latencyWeightFloor {
		t.Fatalf("免费号因子 %v 低于下限 %v（压到 0 会失去兜底作用）", f, latencyWeightFloor)
	}
}

// TestExpiringAccountExemptFromLatencyPenalty ⭐ 临期号的延迟因子恒为 1.0。
//
// 价值排序：积分过期 = 确定性损失（钱没了），响应慢 = 体验问题。
//
// 为什么测因子而不测最终权重（20261130 实测）：本来想测「临期慢号权重 > 普通慢号」，
// 但实测发现按当前参数（expiringCreditScale=0.2、u∈[1.5,20]）两种写法
// 数值完全一致 —— u 大时加权版远大于 normal（取加权版），u 小时本来就取 normal。
// 所以直接钉「因子必为 1.0」这个可观测的接口语义，不去钉一个被 math.Max 偶然掩盖的差异。
// 反面对照：普通慢号必须降权（TestLatencyAffectsWeight）。
func TestExpiringAccountExemptFromLatencyPenalty(t *testing.T) {
	p := New("")
	now := time.Now()

	mk := func(uid string) *entry {
		e := newEntry(uid)
		e.hasLatency, e.latencyEWMA = true, 8600 // 慢号
		return e
	}

	exp := mk("exp")
	exp.credits = 5000
	exp.creditsExpiring = 5000
	exp.creditsEarliestRemaining = 5000
	exp.creditsEarliestExpiry = now.Add(time.Hour) // 今天到期

	norm := mk("norm") // 无临期批次

	if f := p.latencyFactor(exp, 2000); f != 1.0 {
		t.Fatalf("临期慢号因子 = %v, want 1.0（过期损失 > 延迟损失，不应降权）", f)
	}
	if f := p.latencyFactor(norm, 2000); f >= 1.0 {
		t.Fatalf("普通慢号因子 = %v, want <1（反面对照：没临期就该降权）", f)
	}

	// 批次已过期（expiresAt 在过去）不算临期，应正常降权。
	stale := mk("stale")
	stale.credits = 5000
	stale.creditsExpiring = 5000
	stale.creditsEarliestRemaining = 5000
	stale.creditsEarliestExpiry = now.Add(-time.Hour) // 已过期
	if f := p.latencyFactor(stale, 2000); f >= 1.0 {
		t.Fatalf("过期批次因子 = %v, want <1（已过期就不是临期，不该豁免）", f)
	}
}
