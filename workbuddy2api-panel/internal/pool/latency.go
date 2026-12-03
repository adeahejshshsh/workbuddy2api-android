package pool

import "time"

// 延迟感知路由的参数。集中在这里，便于按实测调参。
const (
	// latencyAlpha EWMA 平滑系数：新样本占 30%。约 10 个样本后旧值影响 <3%，
	// 账号恢复快时权重能在一两分钟内爬回来。
	latencyAlpha = 0.3
	// latencyRefMinMs 参考基线的下限：候选里中位 EWMA 低于此值时按此值算，
	// 防止「全员都很快」时中位数趋近 0 导致乘数失真（除零/极端放大）。
	latencyRefMinMs = 1500.0
	// latencyWeightFloor 延迟乘数下限：慢号最多被压到原权重的 15%。
	// 必须 >0：① 全员慢时仍有兜底；② 慢号保持少量流量才有机会刷新 EWMA 证明自己快。
	latencyWeightFloor = 0.15
)

// NoteLatency 记录一次请求的首字节耗时（毫秒），更新账号级 EWMA。
//
// 只在**流式**请求成功后调用：非流式的 TTFB 实为全部生成耗时，量纲不同，
// 混入会污染信号（见 entry.latencyEWMA 注释）。
//
// 非正值忽略：那通常意味着没有观测到首字节（非流式、上游直接返回错误），
// 拿 0 喂进去会把快号误判成"极快"，反而放大它的权重。
//
// shortcut: EWMA 按**账号**聚合、不分模型。长思考模型（首个 token 前长时间静默）会
// 连带压低这个号在其它模型上的权重；需要按 (账号, 模型) 分档时再改存储键。
func (p *Pool) NoteLatency(uid string, ms int64) {
	if ms <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.byUID[uid]
	if e == nil {
		return
	}
	if e.hasLatency {
		e.latencyEWMA = (1-latencyAlpha)*e.latencyEWMA + latencyAlpha*float64(ms)
	} else {
		e.latencyEWMA = float64(ms)
		e.hasLatency = true
	}
}

// latencyFactor 延迟对选号权重的乘数（1.0 = 不降权）。
//
// 形状：1 / (1 + ewma/ref)，ref 取**本批候选里中位 EWMA** —— 相对基准而非固定值。
//
// 为什么必须相对（20261127 实测教训）：首版用固定 2000ms 作基准，上线一小时整体
// 平均 TTFB 反而涨了 27%，慢号份额几乎没动。原因是那段时间上游整体在排队，
// 全员一起变慢 —— 固定基准把「上游波动」误判成「账号慢」，罚错了对象。
// 用同批中位数做分母后：
//   - 全员一起慢 → 中位数同比例升高 → 比值不变 → 不降权
//   - 只有某号慢   → 比值拉开          → 降权
//
// 免费号**不豁免**（20261127 修正）：降权是「少分点流量」，不是「不用它」——
// 免费号照样参与分流、照样兜底，只是不该因为慢而挤到快号前面。真正的风险是被
// 压到完全选不到而失去兜底作用，那个由 latencyWeightFloor 兜住；用豁免来绕等于
// 让慢的免费号白拿和快号一样的份额，矫枉过正。
//
// 临期号**豁免**（20261130）：积分过期是确定性损失（钱直接没了），响应慢只是
// 体验问题 —— 价值排序上过期损失 > 延迟损失。
//
// 为什么在入口判断而不是在 routingWeightOf 里传 ref=0：那条路要依赖
// math.Max(normal, 加权版) 的兜底，语义隐晦，且我们实测发现按当前参数
// （expiringCreditScale=0.2、u∈[1.5,20]）两种写法**数值完全一致** —— 因为
// 加权版要么远大于 normal（u 大时），要么本来就取 normal（u 小时），延迟乘数
// 加在哪边都改不了结果。入口判断则与参数无关、永远成立，也不依赖 math.Max 的
// 巧合。注释里如实记下：当前参数下无实测差异，此豁免是语义正确与未来防回归。
//
// 无样本账号返回 1.0（不奖不罚）：新号/从未有流式成功，无从判断快慢。
// 调用方须持锁。
func (p *Pool) latencyFactor(e *entry, refMs float64) float64 {
	if e == nil || !e.hasLatency || e.latencyEWMA <= 0 {
		return 1.0
	}
	// expiringNow 是 routingWeightOf 用的同一个判据（有生效的临期批次且未过期），
	// 两处口径必须一致，否则「临期豁免」与「临期加权」会各自为政。
	if expiringNow(e, time.Now()) {
		return 1.0
	}
	if refMs < latencyRefMinMs {
		refMs = latencyRefMinMs
	}
	f := 1.0 / (1.0 + e.latencyEWMA/refMs)
	if f < latencyWeightFloor {
		f = latencyWeightFloor
	}
	if f > 1.0 {
		f = 1.0
	}
	return f
}

// latencyRefLocked 本批候选的延迟参考基线 = 有样本账号 EWMA 的中位数。
//
// 无任何样本时返回 0，latencyFactor 会退回下限常量（此时全员无样本，
// 乘数本来就是 1.0，取值无实际影响）。调用方须持锁。
func latencyRefLocked(cands []*entry) float64 {
	if len(cands) == 0 {
		return 0
	}
	vals := make([]float64, 0, len(cands))
	for _, e := range cands {
		if e.hasLatency && e.latencyEWMA > 0 {
			vals = append(vals, e.latencyEWMA)
		}
	}
	if len(vals) == 0 {
		return 0
	}
	// 候选数通常 <50，插入排序足够且无额外依赖。
	for i := 1; i < len(vals); i++ {
		v := vals[i]
		j := i - 1
		for j >= 0 && vals[j] > v {
			vals[j+1] = vals[j]
			j--
		}
		vals[j+1] = v
	}
	return vals[len(vals)/2]
}

// latencySnapshot 对外暴露的 EWMA（毫秒）。0 = 尚无样本。
// 调用方须持锁。
func latencySnapshot(e *entry) int64 {
	if e == nil || !e.hasLatency {
		return 0
	}
	return int64(e.latencyEWMA)
}
