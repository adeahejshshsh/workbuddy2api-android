// realmroute.go 裸名域偏好（issue #320）：客户端发不带前缀的模型名时，按
// models.bare_realm 决定实际出站域。默认（空 / cn）零变化；显式 cn: / global:
// 前缀与别名目标永远不被改写。
//
// 为什么目录是硬前提：选号链路的 realm 过滤（PickExcludingForRealm）只保证
// 「挑到的号在这个域且健康」，不保证该域真的有这个模型——两域目录并不同
// （cn: hunyuan-image-alpha 这类媒体模型 global 就没有）。裸名若取全池，一旦
// 落到没有该模型的域，上游回的是请求级 4xx（11102/11158），按既有口径不换号、
// 直接失败——比「固定走 cn」糟糕得多。所以每个域都要先过「目录里有这个模型」
// 这一关，目录未知（未探测/探测失败）的域不参与选择，宁可退回 cn 现状。
package server

import (
	"slices"
	"strings"
)

// bareRealmChoice 裸名域偏好的纯判定（可测）。cnIDs / glNames 传 nil 表示该域
// 目录未知（不参与选择）；capCN / capGL 是该域对 bare 的可接号数
// （Pool.CapacityForModel 的口径：健康 + 规则放行 + 未触积分线，不含在途占用）。
//
// 返回值只会是 "cn" 或 "global"：
//   - pref "global"：global 目录已知、确有该模型且有健康号 → global，否则 cn；
//   - pref "auto"：两域目录都已知时，可接号数多者胜、平手回 cn；
//   - 其余（"" / "cn" / 未知值）：cn（现状）。
func bareRealmChoice(pref, bare string, cnIDs, glNames []string, capCN, capGL int) string {
	cn, gl := capCN, capGL
	if len(cnIDs) == 0 || !slices.Contains(cnIDs, bare) {
		cn = 0 // 目录未知或明确没有：这个域不能接裸名
	}
	if len(glNames) == 0 || !slices.Contains(glNames, bare) {
		gl = 0
	}
	// cn 号还在但 CN 目录拉不到（未探测/失败）：auto 档的比较失去意义，退回 cn 现状
	// 比赌另一域有没有这个模型安全（纯 global 部署没有 cn 号，不受影响）。
	// 这条闸只对 auto 成立：global 档压根不查 CN 目录（cnIDs 恒为 nil），套上去会让
	// 「有 cn 号 + 选了 global」的部署永远落 cn（#320 真号实测踩到）。
	if pref == "auto" && len(cnIDs) == 0 && capCN > 0 {
		gl = 0
	}
	switch pref {
	case "global":
		if gl > 0 {
			return "global"
		}
	case "auto":
		if gl > cn {
			return "global"
		}
	}
	return "cn"
}

// bareRealmRoute 裸名请求的实际出站域。从 livecfg 快照读偏好档；关掉 global
// 逃生门（features.global_enabled）时偏好无从谈起，直接回 cn。
func (h *Handler) bareRealmRoute(bare string) string {
	pref := strings.ToLower(strings.TrimSpace(h.loadLive().BareRealm))
	if pref != "global" && pref != "auto" {
		return "cn"
	}
	if !h.cfg.GlobalEnabled {
		return "cn"
	}
	capCN, _ := h.cfg.Pool.CapacityForModel(bare, "cn")
	capGL, _ := h.cfg.Pool.CapacityForModel(bare, "global")
	var cnIDs []string
	if pref == "auto" {
		// CN 目录 10min TTL；冷缓存时这次调用会打一次上游（FetchModels）。
		// 只在 auto 档需要（global 档以 global 目录为准、cn 是兜底）。
		for _, mi := range h.fetchDynamicModels() {
			cnIDs = append(cnIDs, mi.ID)
		}
	}
	// global 目录优先读只读快照（零成本）；缓存为空才补一次探测——探测走
	// fetchGlobalModels，内部会 Pick 一次 global 号（有 lastUsed 副作用），
	// 每小时最多发生一次，不能每个裸名请求都走。
	glNames := h.cfg.Upstream.GlobalModelsSnapshot()
	if len(glNames) == 0 {
		glNames, _ = h.fetchGlobalModels()
	}
	return bareRealmChoice(pref, bare, cnIDs, glNames, capCN, capGL)
}
