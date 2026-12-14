package server

// models.routes 模型路由表（上游 #20，`650aa12b`）。
//
// 语义要点（每条都对应一个会导致「配了不生效」或「劫持了不该动的名字」的坑）：
//   - 有序首命中；match 只对**裸名**匹配，`*` / `?` 通配、大小写不敏感；
//   - target 可带 cn: / global: 锁域，不带则只换名；
//   - override_catalog=false（缺省）：目录里已有的名字不劫持（目录未知时也不动 ——
//     判断不了就不动，否则探测故障期间一条 `*` 会把整池打到规则目标上）；
//   - match 命中后 models.aliases 不再参与（两套映射同时生效时先后无法自解释）；
//   - /v1/models 只透出「精确 match + 确实命中 + 目标可见」的规则名（通配规则点不了名）。

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
)

func TestRouteModelTargetMatches(t *testing.T) {
	h := NewHandler(Config{
		Pool: testPoolWith(),
		ModelsRoutes: []livecfg.ModelRoute{
			// 精确 + 锁域：把裸名钉到 global 域的同名模型。
			{Match: "m-both", Target: "global:m-both", OverrideCatalog: true},
			// 通配 + 改名。
			{Match: "glm-*", Target: "glm-4.6", OverrideCatalog: true},
			// 只有 target 带前缀才锁域；不带 = 只换名（域按现状）。
			{Match: "legacy", Target: "cn:legacy-new", OverrideCatalog: true},
		},
	})

	cases := []struct {
		bare, want string
		ok         bool
	}{
		{"m-both", "global:m-both", true},
		{"GLM-4", "glm-4.6", true}, // 通配匹配大小写不敏感
		{"glm-4.6", "glm-4.6", true},
		{"legacy", "cn:legacy-new", true},
		{"other", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := h.routeModelTarget(c.bare)
		if got != c.want || ok != c.ok {
			t.Errorf("routeModelTarget(%q)=(%q,%v) want (%q,%v)", c.bare, got, ok, c.want, c.ok)
		}
	}
}

// TestRouteModelTargetCatalogGate override_catalog=false 时目录里已有的名字不劫持；
// 目录未知（Upstream 未装配）时也**不动** —— 判断不了就不改，宁可维持现状。
func TestRouteModelTargetCatalogGate(t *testing.T) {
	h := NewHandler(Config{
		Pool: testPoolWith(),
		ModelsRoutes: []livecfg.ModelRoute{
			{Match: "*", Target: "cn:cheap"},
		},
	})
	if got, ok := h.routeModelTarget("whatever"); ok {
		t.Fatalf("目录未知时不应改道（否则探测故障期间整池被打到规则目标上）: %q", got)
	}
}

// TestRoutedModelEntries 只透出「精确 match + 命中 + 目标可见」的规则名：
// 通配点不了名、hidden 的客户端名不许借路由复活、目标不在列表里时不列。
func TestRoutedModelEntries(t *testing.T) {
	h := NewHandler(Config{
		Pool:         testPoolWith(),
		ModelsHidden: []string{"hidden-route"},
		ModelsRoutes: []livecfg.ModelRoute{
			{Match: "m-both", Target: "global:m-both", OverrideCatalog: true},
			{Match: "hidden-route", Target: "global:m-both", OverrideCatalog: true},
			{Match: "glm-*", Target: "global:m-both", OverrideCatalog: true},
			{Match: "gone", Target: "global:not-listed", OverrideCatalog: true},
		},
	})
	listed := []map[string]any{
		{"id": "global:m-both", "owned_by": "workbuddy"},
	}
	out := h.routedModelEntries(listed)
	if len(out) != 2 {
		t.Fatalf("应只追加 1 条（精确且可见），got %d: %v", len(out), out)
	}
	added := out[1]
	if added["id"] != "m-both" || added["routed_to"] != "global:m-both" {
		t.Fatalf("追加条目形态不对: %v", added)
	}
	if added["owned_by"] != "workbuddy" {
		t.Fatalf("应克隆目标条目的其它字段: %v", added)
	}
	if out[0]["id"] != "global:m-both" {
		t.Fatalf("既有条目不能被改写: %v", out[0])
	}

	// 目标不在可见列表里：不列（否则给出一个点了必 400 的名字）。
	only := h.routedModelEntries([]map[string]any{{"id": "cn:other"}})
	if len(only) != 1 {
		t.Fatalf("目标不可见时不该追加，got %v", only)
	}
}
