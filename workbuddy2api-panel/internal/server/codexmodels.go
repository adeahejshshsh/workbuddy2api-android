package server

import (
	"net/http"
	"strconv"
	"strings"
)

// codexModels GET /codex/models：Codex 原生模型目录（ModelsResponse，issue #406）。
//
// Codex 的 model_catalog_url 期望的是 Codex 自己的 ModelsResponse（{"models":[ModelInfo...]}），
// 不是 OpenAI /v1/models 的 {"object":"list","data":[...]}；字段取自同一份 modelList()，
// 隐藏/白名单/整体不可用已在那层过滤，cn:/global: 前缀原样保留（slug）。
//
// 字段口径按 codex-rs/protocol/src/openai_models.rs（rust-v0.140.0 ~ rust-v0.162.1 + main）：
//   - 所有版本都必填（无 serde default）：slug / display_name / supported_reasoning_levels /
//     shell_type / visibility / supported_in_api / priority / support_verbosity /
//     truncation_policy / experimental_supported_tools；
//   - 旧版（<0.150）还必填 base_instructions、supports_reasoning_summaries、
//     supports_parallel_tool_calls —— 新版忽略未知字段，故一并带上；
//   - 0.138.0 起未知 effort 值可作为 Custom 通过，更早的整份目录会被拒：
//     按 client_version 过滤到通用档位集合；
//   - 不编造：context_window 只在 /v1/models 有 context_length 时写；图片输入只看
//     supports_images；服务端工具（web_search / freeform apply_patch）一律不声明。
const codexBaseInstructions = "Help the user with their coding tasks."

const codexTruncationLimit = 10000

// codexUniversalEfforts 是 Codex 各版本都认识的档位（0.138.0 之前的白名单）。
var codexUniversalEfforts = map[string]bool{
	"none": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true,
}

func (h *Handler) codexModels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"models": codexCatalog(h.modelList(), r.URL.Query().Get("client_version")),
	})
}

// codexCatalog 把 /v1/models 条目投影成 Codex 的 ModelInfo 列表。
// 只列对话模型：出图/视频条目（image_generation / video_generation）Codex 驱动不了。
func codexCatalog(entries []map[string]any, clientVersion string) []map[string]any {
	allowCustom := codexVersionAtLeast(clientVersion, 0, 138, 0)
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		if e["image_generation"] == true || e["video_generation"] == true {
			continue
		}
		slug, _ := e["id"].(string)
		if slug == "" {
			continue
		}
		display, _ := e["name"].(string)
		if display == "" {
			display = slug
		}
		levels, def := codexReasoning(e, allowCustom)
		m := map[string]any{
			"slug":                         slug,
			"display_name":                 display,
			"supported_reasoning_levels":   levels,
			"shell_type":                   "shell_command",
			"visibility":                   "list",
			"supported_in_api":             true,
			"priority":                     len(out),
			"support_verbosity":            false,
			"truncation_policy":            map[string]any{"mode": "tokens", "limit": codexTruncationLimit},
			"experimental_supported_tools": []string{},
			"input_modalities":             codexInputModalities(e),
			"base_instructions":            codexBaseInstructions,
			"supports_reasoning_summaries": false,
			"supports_parallel_tool_calls": false,
		}
		if d, _ := e["description"].(string); d != "" {
			m["description"] = d
		}
		if cw, ok := e["context_length"]; ok {
			m["context_window"] = cw
		}
		if def != "" {
			m["default_reasoning_level"] = def
		}
		out = append(out, m)
	}
	return out
}

func codexInputModalities(e map[string]any) []string {
	if v, _ := e["supports_images"].(bool); v {
		return []string{"text", "image"}
	}
	return []string{"text"}
}

// codexReasoning 把条目的思考档位转成 Codex 的 supported_reasoning_levels + 默认档。
// "off"/"disabled" 折成 Codex 的 "none"；默认档只取实际列出的档（否则省略，Codex 读作 none）。
func codexReasoning(e map[string]any, allowCustom bool) ([]map[string]any, string) {
	raw := anyStringList(e["reasoning_supported_efforts"])
	if len(raw) == 0 {
		// 兼容只带 models.dev 形状（supported_reasoning_levels）的条目。
		switch list := e["supported_reasoning_levels"].(type) {
		case []map[string]string:
			for _, it := range list {
				raw = append(raw, it["effort"])
			}
		case []map[string]any:
			for _, it := range list {
				raw = append(raw, anyString(it["effort"]))
			}
		}
	}
	levels := make([]map[string]any, 0, len(raw))
	seen := map[string]bool{}
	for _, v := range raw {
		eff := codexEffort(v)
		if eff == "" || seen[eff] {
			continue
		}
		if !allowCustom && !codexUniversalEfforts[eff] {
			continue
		}
		seen[eff] = true
		levels = append(levels, map[string]any{
			"effort":      eff,
			"description": "Sends reasoning_effort=" + eff + " upstream",
		})
	}
	def := codexEffort(anyString(e["reasoning_default_effort"]))
	if def != "" && seen[def] {
		return levels, def
	}
	switch {
	case len(levels) == 0:
		return levels, ""
	case seen["none"]:
		return levels, "none"
	case seen["medium"]:
		return levels, "medium"
	default:
		return levels, levels[0]["effort"].(string)
	}
}

func codexEffort(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "off", "none", "disabled":
		return "none"
	}
	return s
}

func anyString(v any) string {
	s, _ := v.(string)
	return s
}

// anyStringList 读 []string 或 []any（JSON 反序列化后的形态）。
func anyStringList(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// codexVersionAtLeast 判定 client_version（Codex 发 major.minor.patch，预发布后缀已剥掉）是否 >= 目标。
// 解析不了（缺省/脏值）按最老版本处理：只能声明各版本通用的字段与档位。
func codexVersionAtLeast(v string, major, minor, patch int) bool {
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) < 2 {
		return false
	}
	nums := make([]int, 3)
	for i := 0; i < 3 && i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return false
		}
		nums[i] = n
	}
	cur, want := [3]int{nums[0], nums[1], nums[2]}, [3]int{major, minor, patch}
	for i := 0; i < 3; i++ {
		if cur[i] != want[i] {
			return cur[i] > want[i]
		}
	}
	return true
}
