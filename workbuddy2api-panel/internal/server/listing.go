package server

import (
	"net/http"
	"sort"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// reasoningOffEffort 是「关闭思考」在档位表里的声明值。上游 supportedEfforts 不含
// 它（它是开关不是档位），但网关与面板都允许 off，客户端要把它当合法选项就必须在
// 列表里看到——否则「支持哪些档位」与「能不能关」两份声明会互相矛盾。
const reasoningOffEffort = "off"

// declareReasoning 修正 /v1/models 里两份「客户端会直接读」的思考档位声明：
//
//  1. reasoning_default_effort —— 客户端据此预填默认档。上游给的值是「上游自己的
//     默认档」（典型 high），而网关实际会在缺档时补 thinking.default_effort
//     （默认 max，或按模型覆盖）。沿用上游值会让客户端预填 high，把网关的补档
//     抵消掉，所以策略开启时改写为网关解析后的**实际生效档**；策略关闭时保持
//     上游原值（网关不再干预）。
//  2. reasoning_supported_efforts 追加 off —— 仅 can_disable_thinking 的模型：
//     网关允许 off 关闭思考，档位表里也要能选到。
//
// 不新增网关专有字段：下游只看到列表里既有的通用字段（id/context_length/
// max_output_tokens/能力旗标/reasoning_*），标准客户端忽略未知键、认得的客户端
// 直接拿到正确值。
//
// supported 为空（模型没有档位表）时不声明任何字段：不编造档位。
func (h *Handler) declareReasoning(entry map[string]any, realm, bare string, supported []string) {
	if len(supported) == 0 {
		return
	}
	if policy := h.effortPolicy(); policy != nil && policy.Enabled {
		target := upstream.ResolveGatewayEffort(policy.DefaultEffortFor(realm, bare), supported)
		if target == reasoningOffEffort {
			// 网关默认关思考：别把 off 写进「默认档」（它不是一个可发送的档位），
			// 客户端不填档位即可，网关会关掉；填了档位则按客户端优先生效。
			delete(entry, "reasoning_default_effort")
		} else if target != "" {
			entry["reasoning_default_effort"] = target
		}
	}
	if disable, _ := entry["can_disable_thinking"].(bool); disable && !hasEffort(supported, reasoningOffEffort) {
		entry["reasoning_supported_efforts"] = append(append([]string(nil), supported...), reasoningOffEffort)
	}
}

// effortPolicy 取当前网关思考档位策略（热更后的快照）；未接入上游客户端时 nil。
func (h *Handler) effortPolicy() *upstream.EffortPolicy {
	if h.cfg.Upstream == nil {
		return nil
	}
	return h.cfg.Upstream.EffortPolicy()
}

// hasEffort 精确匹配档位（大小写不敏感，与 payload 侧归一化同口径）。
func hasEffort(efforts []string, want string) bool {
	for _, e := range efforts {
		if strings.EqualFold(strings.TrimSpace(e), want) {
			return true
		}
	}
	return false
}

// anthropicModelCreatedAt 固定时间戳：上游目录没有 created 字段，Anthropic 只要求
// 是 RFC3339 串；不按请求时间生成 —— 同一份目录每次列的 created_at 必须稳定。
const anthropicModelCreatedAt = "2025-01-01T00:00:00Z"

// wantsAnthropicModelShape 报告这次 /v1/models 是否按 Anthropic 形状回。
//
// 两种识别方式都认：官方 SDK 一定带 anthropic-version 头；手写客户端图省事会用
// ?beta 查询串（上游同款开关）。
func wantsAnthropicModelShape(r *http.Request) bool {
	if r.Header.Get("anthropic-version") != "" {
		return true
	}
	return r.URL.Query().Has("beta")
}

// anthropicModelList 把 modelList 的条目与 models.aliases 映射成 Anthropic
// ListModelsResponse 形状。
//
// id 保留 cn: / global: 前缀：那是网关的路由信息（resolveModel），剥掉后 global:
// 模型会被裸名送到 cn（11102）。这些 id 原样回传 /v1/messages 可用。
//
// 别名键已由 livecfg.NormalizeModelAliases 归一化成 `realm:小写名`：
//   - cn:x 出裸名 x（裸名默认走 cn，能命中）；
//   - 裸名配置会同时展开出 cn:x / global:x 两个同目标键，只出一条裸名；
//   - 只在 global 域配置的别名出 global:x（裸名在 cn 解不到它）；
//   - 通配键（claude-*）是模式不是模型 id，跳过。
//
// limit / after_id 不实现分页：上游同样忽略，has_more 恒 false，客户端一次拿全量。
func anthropicModelList(entries []map[string]any, aliases map[string]string) map[string]any {
	data := make([]map[string]any, 0, len(entries)+len(aliases))
	seen := make(map[string]struct{}, len(entries)+len(aliases))
	add := func(id, name string) {
		if id == "" {
			return
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		if name == "" {
			name = id
		}
		data = append(data, map[string]any{
			"type":         "model",
			"id":           id,
			"display_name": name,
			"created_at":   anthropicModelCreatedAt,
		})
	}

	// 真实模型：沿用 modelList 的 id/name（已含域前缀与黑/白名单过滤）。
	for _, e := range entries {
		id, _ := e["id"].(string)
		name, _ := e["name"].(string)
		add(id, name)
	}

	keys := make([]string, 0, len(aliases))
	for key := range aliases {
		keys = append(keys, key)
	}
	sort.Strings(keys) // map 无序；固定顺序让客户端与测试拿到稳定列表
	for _, key := range keys {
		if strings.ContainsAny(key, "*?") {
			continue
		}
		if bare, ok := strings.CutPrefix(key, "cn:"); ok {
			add(bare, bare)
			continue
		}
		if bare, ok := strings.CutPrefix(key, "global:"); ok {
			// 裸名配置自动展开成 cn:/global: 两个同目标键：裸名已在上一支出过。
			// 显式配了两域不同目标（cn:opus=a、global:opus=b）时目标不同，照常各出一条。
			if t, hasCN := aliases["cn:"+bare]; hasCN && t == aliases[key] {
				continue
			}
			add(key, key)
			continue
		}
		add(key, key) // 理论到不了：NormalizeModelAliases 会补域前缀
	}

	out := map[string]any{
		"data":     data,
		"has_more": false,
	}
	// first_id / last_id：空目录时为 null（Anthropic 契约要求这两个键存在）。
	if n := len(data); n > 0 {
		out["first_id"] = data[0]["id"]
		out["last_id"] = data[n-1]["id"]
	} else {
		out["first_id"] = nil
		out["last_id"] = nil
	}
	return out
}
