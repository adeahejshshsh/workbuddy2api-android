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

// routeModelTarget 返回裸模型名命中的第一条路由目标（可带 cn:/global: 前缀）。
// ok=false 表示不路由。catalog 门（override_catalog=false）见 routeCandidate。
//
// 与 models.aliases 的分工：aliases 是「客户端名 → 真实名」的改名，命中后响应
// model 回显客户端原名；routes 是运维改道：有序首命中、显式 cn:/global: 点名永远
// 优先、默认不劫持目录里已有的模型，响应 model 按上游实际值返回。两者同时配置时
// routes 优先（命中即跳过 aliases），见 handler.chatCompletions。
func (h *Handler) routeModelTarget(bare string) (string, bool) {
	routes := h.loadLive().ModelRoutes
	if routes == nil {
		// Live 为 nil 的裸用/测试路径：回落到构造期静态字段（与 modelAlias 同口径）。
		routes = h.cfg.ModelsRoutes
	}
	if bare == "" || len(routes) == 0 {
		return "", false
	}
	for _, rt := range routes {
		if rt.Match == "" || rt.Target == "" {
			continue // 配置校验已拦；裸用/测试路径兜底
		}
		if !wildcardMatch(rt.Match, bare) {
			continue
		}
		if !rt.OverrideCatalog && !h.routeCandidate(bare) {
			continue
		}
		return rt.Target, true
	}
	return "", false
}

// routeCandidate 报告裸名是否属于「目录里没有」的可兜底名字。override_catalog=false
// 的规则只改这类名字：目录里已有的模型是调用方明确点到的，不该被一条 `*` 规则劫持。
//
// 目录未知时不改（返回 false)：判断不了就不动，宁可维持现状 —— 否则上游目录探测
// 故障期间，一条 "*" 兜底规则会把整池请求打到规则目标上。两域目录都未知才算
// 「判断不了」；只缺一个域时，缺的那域按「没有」处理（且 global 目录只在已启用
// global 时才需要）。
func (h *Handler) routeCandidate(bare string) bool {
	if h.cfg.Upstream == nil {
		return false
	}
	cn := h.fetchDynamicModels()
	if len(cn) == 0 && !h.cfg.GlobalEnabled {
		return false
	}
	for _, mi := range cn {
		if mi.ID == bare {
			return false
		}
	}
	if h.cfg.GlobalEnabled {
		names := h.cfg.Upstream.GlobalModelsSnapshot()
		if len(names) == 0 {
			names, _ = h.fetchGlobalModels()
		}
		if len(names) == 0 && len(cn) == 0 {
			return false
		}
		for _, name := range names {
			if name == bare {
				return false
			}
		}
	}
	return true
}

// routedModelEntries 把「精确 match（不含通配）+ 规则确实命中 + 目标条目在本次可见
// 列表里」的路由名追加到 /v1/models：克隆目标条目、id 换成 match、附 routed_to。
// 不改既有条目；match 重复只列一次（首条规则优先级由 routeModelTarget 保证）。
func (h *Handler) routedModelEntries(listed []map[string]any) []map[string]any {
	routes := h.loadLive().ModelRoutes
	if routes == nil {
		routes = h.cfg.ModelsRoutes
	}
	if len(listed) == 0 || len(routes) == 0 {
		return listed
	}
	byID := make(map[string]map[string]any, len(listed))
	for _, e := range listed {
		if id, _ := e["id"].(string); id != "" {
			byID[id] = e
		}
	}
	seen := make(map[string]bool, len(routes))
	for _, rt := range routes {
		match := strings.TrimSpace(rt.Match)
		if match == "" || strings.ContainsAny(match, "*?") || strings.Contains(match, ":") {
			continue
		}
		key := strings.ToLower(match)
		if seen[key] {
			continue
		}
		seen[key] = true
		target, ok := h.routeModelTarget(match)
		if !ok {
			continue
		}
		realm, bare := resolveModel(target)
		// 客户端名字本身被 hidden 时不再透出（目标可见 ≠ 允许用这个别名点名）。
		if h.modelHidden(realm, match) {
			continue
		}
		src := byID[realm+":"+bare]
		if src == nil {
			continue
		}
		entry := make(map[string]any, len(src)+1)
		for k, v := range src {
			entry[k] = v
		}
		entry["id"] = match
		entry["routed_to"] = target
		listed = append(listed, entry)
	}
	return listed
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
