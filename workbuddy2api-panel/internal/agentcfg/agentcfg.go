// Package agentcfg 把本网关渲染成常见 AI 客户端可直接使用的配置片段。
//
// 只做「文本生成」：不读、不写任何文件，也不访问网络。原因有两条——
//  1. 面板常部署在远端或容器里，用户浏览器所在的机器与网关主机不是同一台，
//     服务端没有能力（也不该有权限）改客户端机器上的 ~/.claude/settings.json；
//  2. 让一个 HTTP 请求按参数决定要写哪个文件，等于把面板变成任意文件写入入口。
//
// 因此这里输出「路径 + 内容 + 合并提示」，由用户自己粘贴/下载。上游
// wb_agents.py 的 probe/apply/backup/restore 依赖真正的本机写入，本仓不移植
// 那一半；配置形状（键名、端点、协议）对齐 wb_agents.py:CLIENTS。
package agentcfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
)

const (
	providerID     = "wb-proxy"
	providerName   = "WB Proxy"
	credentialRef  = "WB_PROXY_API_KEY"
	placeholderKey = "«redacted:sk-…»"
	// 一次响应里最多带这么多模型，防止把面板当成放大器。
	maxModels   = 200
	maxModelLen = 200
)

// ClientInfo 客户端元信息（前端下拉用）。
type ClientInfo struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Protocol string `json:"protocol"` // openai / anthropic
	Desc     string `json:"desc"`
}

// File 一个待粘贴的文件：Path 只是「客户端机器上的建议路径」，不会被本进程使用。
type File struct {
	Path    string `json:"path"`
	Format  string `json:"format"` // json / toml / yaml / dotenv
	Mode    string `json:"mode"`   // merge = 并入现有文件
	Content string `json:"content"`
}

// Request 生成入参。
type Request struct {
	Client  string
	BaseURL string // 网关地址，带不带 /v1 都接受
	APIKey  string // 空 = 网关未启用鉴权
	Model   string // 默认模型，空 = 不写，沿用客户端现有选择
	Models  []string
}

// Result 生成结果。
type Result struct {
	Client      string   `json:"client"`
	Label       string   `json:"label"`
	Protocol    string   `json:"protocol"`
	BaseURL     string   `json:"base_url"`
	RootURL     string   `json:"root_url"`
	V1URL       string   `json:"v1_url"`
	KeyIncluded bool     `json:"key_included"`
	Files       []File   `json:"files"`
	Notes       []string `json:"notes"`
}

var knownClients = []ClientInfo{
	{ID: "claude-code", Label: "Claude Code", Protocol: "anthropic", Desc: "Anthropic CLI；ANTHROPIC_BASE_URL 指向本网关。"},
	{ID: "codex", Label: "Codex CLI", Protocol: "openai", Desc: "OpenAI Codex CLI；新增一个 wb-proxy provider。"},
	{ID: "opencode", Label: "OpenCode", Protocol: "openai", Desc: "OpenCode；注册 openai-compatible provider。"},
	{ID: "dsh", Label: "DeepSeek Harness", Protocol: "openai", Desc: "DSH；写入 llm-pi-ai provider 与凭据引用。"},
	{ID: "crush", Label: "Crush", Protocol: "openai", Desc: "Charm Crush；新增 providers 条目。"},
	{ID: "zcode", Label: "ZCode", Protocol: "openai", Desc: "ZCode；新增 provider 规则（先退出 ZCode）。"},
	{ID: "hermes", Label: "Hermes Agent", Protocol: "openai", Desc: "Hermes；注册 custom provider 并设为默认。"},
}

// Clients 返回全部支持的客户端（副本，调用方改不到内部表）。
func Clients() []ClientInfo {
	return append([]ClientInfo(nil), knownClients...)
}

func clientByID(id string) (ClientInfo, bool) {
	for _, c := range knownClients {
		if c.ID == id {
			return c, true
		}
	}
	return ClientInfo{}, false
}

func clientIDs() string {
	ids := make([]string, 0, len(knownClients))
	for _, c := range knownClients {
		ids = append(ids, c.ID)
	}
	return strings.Join(ids, ", ")
}

// Generate 渲染配置。错误只有「客户端不存在 / 地址不合法 / 密钥含换行」三类。
func Generate(req Request) (Result, error) {
	info, ok := clientByID(strings.TrimSpace(req.Client))
	if !ok {
		return Result{}, fmt.Errorf("未知客户端 %q（可选：%s）", req.Client, clientIDs())
	}
	root, v1, err := normalizeBase(req.BaseURL)
	if err != nil {
		return Result{}, err
	}
	key := strings.TrimSpace(req.APIKey)
	keyIncluded := key != ""
	// .env 形态（hermes）没有转义换行的语法，含换行的值写进去就是两行，
	// 第二行可能被当成新的键。统一拒掉，而不是只在 hermes 分支特殊处理。
	if strings.ContainsAny(key, "\r\n") {
		return Result{}, errors.New("api_key 含换行，无法安全写入 .env 形态的配置")
	}
	var notes []string
	if !keyIncluded {
		key = placeholderKey
		notes = append(notes, "网关未启用鉴权（api_key 为空），任何 Bearer 值都会放行；片段里写的是占位符，可原样保留。")
	}
	model := strings.TrimSpace(req.Model)
	models := normalizeModels(req.Models)
	if model != "" && !hasModel(models, model) {
		models = append([]string{model}, models...)
	}

	res := Result{
		Client:      info.ID,
		Label:       info.Label,
		Protocol:    info.Protocol,
		BaseURL:     v1,
		RootURL:     root,
		V1URL:       v1,
		KeyIncluded: keyIncluded,
	}
	switch info.ID {
	case "claude-code":
		res.Files = claudeCodeFiles(root, key, model)
		res.Notes = []string{
			"Claude Code 自己会补 /v1，所以 ANTHROPIC_BASE_URL 填根地址（不带 /v1）。",
			"并入现有 settings.json 的 env 段，不要整文件覆盖；改完重启 Claude Code。",
		}
	case "codex":
		res.Files = codexFiles(v1, key, model)
		res.Notes = []string{
			"config.toml 是「顶层键 + 一张 provider 表」，并入现有文件；auth.json 只加 OPENAI_API_KEY 一个键。",
			"wire_api 用 responses，对应网关的 POST /v1/responses；路径若被 CODEX_HOME 改过，按实际目录替换 ~/.codex。",
		}
	case "opencode":
		res.Files = openCodeFiles(v1, key, model, models)
		res.Notes = []string{
			"provider.wb-proxy 整段替换；models 是本次生成的快照，目录变了要重新生成。",
			"模型名后面挂的 wb 是给选择器搜索用的短标签，不是模型 id 的一部分。",
		}
	case "dsh":
		res.Files = dshFiles(v1, key, model, models)
		res.Notes = []string{
			"新版 DSH 启动时把 ~/.dsh/settings.yaml 一次性导入 profile 的 cordis.patch.yml，之后只读 patch；若已导入过，请把同一段 llm-pi-ai 并入 ~/.dsh/profiles/<name>/cordis.patch.yml 再重启。",
			"密钥写在 ~/.dsh/.credentials.yaml 的 refs 下，provider 通过 apiKeyEnv 引用，不内联。",
		}
	case "crush":
		res.Files = crushFiles(v1, key, models)
		res.Notes = []string{
			"并入 crush.json 的 providers 段；已有 wb-proxy 条目时整条替换。",
		}
	case "zcode":
		res.Files = zcodeFiles(v1, key, models)
		res.Notes = []string{
			"ZCode 运行时会重写 ~/.zcode/v2/provider_config.json：先完全退出 ZCode 再合并。",
			"已有该文件时只取 providerConfigRules.providerRules 里 providerId=wb-proxy 的那条规则替换，providerOrder 追加 wb-proxy——不要用本片段整体覆盖（会丢掉别的 provider）。",
		}
	case "hermes":
		res.Files = hermesFiles(v1, key, model, models)
		res.Notes = []string{
			"config.yaml 并入 providers.wb-proxy（api / key_env / transport），并把 model.provider 设为 custom:wb-proxy；密钥写 ~/.hermes/.env 的 WB_PROXY_API_KEY。",
			"HERMES_HOME 改过时按实际目录替换 ~/.hermes。",
		}
	}
	res.Notes = append(notes, res.Notes...)
	return res, nil
}

// normalizeBase 把用户输入的地址归一成 root（无尾斜杠、无 /v1）与 v1。
func normalizeBase(raw string) (root, v1 string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("base_url 不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("base_url 无法解析：%v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "", fmt.Errorf("base_url 只支持 http/https，收到 %q", u.Scheme)
	}
	if u.Host == "" {
		return "", "", errors.New("base_url 缺少主机名")
	}
	if u.User != nil {
		return "", "", errors.New("base_url 不能带用户名/密码")
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	path = strings.TrimSuffix(path, "/v1")
	root = u.Scheme + "://" + u.Host + path
	return root, root + "/v1", nil
}

// normalizeModels 去空、去重、限长。按 repo 约定用 logfmt.Truncate 截断，
// 不裸切字节（模型 id 理论上可以是任意 UTF-8）。
func normalizeModels(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		id := logfmt.Truncate(raw, maxModelLen)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if len(out) == maxModels {
			break
		}
	}
	return out
}

func hasModel(list []string, id string) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}

// quote 把一个字符串渲染成 JSON 字符串字面量。JSON 字符串同时是合法的
// TOML basic string 与 YAML double-quoted scalar（本文件写出的值只有
// URL / 模型 id / 密钥这类 ASCII），因此 json / toml / yaml 三处共用一条转义规则。
func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		// 入参只含 string/map/slice，编码不会失败；真失败也不能回半截 JSON。
		return "{}\n"
	}
	return string(b) + "\n"
}

func inlineJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func claudeCodeFiles(root, key, model string) []File {
	env := map[string]string{
		"ANTHROPIC_BASE_URL":   root,
		"ANTHROPIC_AUTH_TOKEN": key,
	}
	if model != "" {
		for _, name := range []string{
			"ANTHROPIC_MODEL",
			"ANTHROPIC_DEFAULT_SONNET_MODEL",
			"ANTHROPIC_DEFAULT_OPUS_MODEL",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		} {
			env[name] = model
		}
	}
	return []File{{
		Path:    "~/.claude/settings.json",
		Format:  "json",
		Mode:    "merge",
		Content: mustJSON(map[string]any{"env": env}),
	}}
}

func codexFiles(v1, key, model string) []File {
	var b strings.Builder
	b.WriteString("model_provider = " + quote(providerID) + "\n")
	if model != "" {
		b.WriteString("model = " + quote(model) + "\n")
	}
	b.WriteString("\n[model_providers." + providerID + "]\n")
	b.WriteString("name = " + quote(providerName) + "\n")
	b.WriteString("base_url = " + quote(v1) + "\n")
	b.WriteString("wire_api = \"responses\"\n")
	b.WriteString("env_key = \"OPENAI_API_KEY\"\n")
	return []File{
		{Path: "~/.codex/config.toml", Format: "toml", Mode: "merge", Content: b.String()},
		{Path: "~/.codex/auth.json", Format: "json", Mode: "merge",
			Content: mustJSON(map[string]string{"OPENAI_API_KEY": key})},
	}
}

func openCodeFiles(v1, key, model string, models []string) []File {
	table := make(map[string]any, len(models))
	for _, id := range models {
		name := id
		if !strings.HasSuffix(strings.ToLower(name), " wb") {
			name += " wb"
		}
		table[id] = map[string]string{"name": name}
	}
	provider := map[string]any{
		"npm":     "@ai-sdk/openai-compatible",
		"name":    providerName,
		"options": map[string]any{"baseURL": v1, "apiKey": key},
	}
	if len(table) > 0 {
		provider["models"] = table
	}
	doc := map[string]any{
		"$schema":  "https://opencode.ai/config.json",
		"provider": map[string]any{providerID: provider},
	}
	if model != "" {
		doc["model"] = providerID + "/" + model
	}
	return []File{{
		Path:    "~/.config/opencode/opencode.json",
		Format:  "json",
		Mode:    "merge",
		Content: mustJSON(doc),
	}}
}

func dshFiles(v1, key, model string, models []string) []File {
	var b strings.Builder
	b.WriteString("llm-pi-ai:\n  providers:\n    " + providerID + ":\n")
	b.WriteString("      displayName: " + quote(providerName) + "\n")
	b.WriteString("      apiKeyEnv: " + quote(credentialRef) + "\n")
	b.WriteString("      api: \"openai-completions\"\n")
	b.WriteString("      baseURL: " + quote(v1) + "\n")
	if len(models) > 0 {
		b.WriteString("      models:\n")
		for _, id := range models {
			b.WriteString("        - id: " + quote(id) + "\n")
		}
	}
	if model != "" {
		// 默认模型是独立条目，不是 provider 里的字段（对齐 wb_agents.py:agent-default-model）。
		b.WriteString("agent-default-model: " + inlineJSON(map[string]string{
			"provider": providerID,
			"model":    model,
		}) + "\n")
	}
	var c strings.Builder
	c.WriteString("refs:\n  " + credentialRef + ": " + quote(key) + "\n")
	return []File{
		{Path: "~/.dsh/settings.yaml", Format: "yaml", Mode: "merge", Content: b.String()},
		{Path: "~/.dsh/.credentials.yaml", Format: "yaml", Mode: "merge", Content: c.String()},
	}
}

func crushFiles(v1, key string, models []string) []File {
	list := make([]map[string]string, 0, len(models))
	for _, id := range models {
		list = append(list, map[string]string{"id": id, "name": id})
	}
	entry := map[string]any{
		"name":     providerName,
		"type":     "openai",
		"base_url": v1,
		"api_key":  key,
		"models":   list,
	}
	doc := map[string]any{"providers": map[string]any{providerID: entry}}
	return []File{{
		Path:    "~/.config/crush/crush.json",
		Format:  "json",
		Mode:    "merge",
		Content: mustJSON(doc),
	}}
}

func zcodeFiles(v1, key string, models []string) []File {
	cfg := map[string]any{
		"group":  "standard-personal",
		"access": map[string]any{"type": "api-key", "apiKey": key},
		"api":    map[string]any{"type": "openai-chat-completions", "baseUrl": v1},
	}
	if len(models) > 0 {
		cfg["personalModelIds"] = models
		cfg["modelOrder"] = models
	}
	rule := map[string]any{
		"providerId":   providerID,
		"providerName": providerName,
		"config":       cfg,
	}
	doc := map[string]any{
		"schemaVersion": 1,
		"config": map[string]any{
			"providerOrder": []string{providerID},
			"providerConfigRules": map[string]any{
				"providerRules": []any{rule},
			},
		},
	}
	return []File{{
		Path:    "~/.zcode/v2/provider_config.json",
		Format:  "json",
		Mode:    "merge",
		Content: mustJSON(doc),
	}}
}

func hermesFiles(v1, key, model string, models []string) []File {
	modelName := model
	if modelName == "" && len(models) > 0 {
		modelName = models[0]
	}
	var b strings.Builder
	b.WriteString("providers:\n  " + providerID + ":\n")
	b.WriteString("    api: " + quote(v1) + "\n")
	b.WriteString("    key_env: " + quote(credentialRef) + "\n")
	b.WriteString("    transport: \"chat_completions\"\n")
	if modelName != "" {
		b.WriteString("    default_model: " + quote(modelName) + "\n")
	}
	if len(models) > 0 {
		b.WriteString("    models:\n")
		for _, id := range models {
			b.WriteString("      " + quote(id) + ": {}\n")
		}
	}
	b.WriteString("model:\n  provider: " + quote("custom:"+providerID) + "\n")
	if modelName != "" {
		b.WriteString("  default: " + quote(modelName) + "\n")
	}
	env := credentialRef + "=" + quote(key) + "\n"
	return []File{
		{Path: "~/.hermes/config.yaml", Format: "yaml", Mode: "merge", Content: b.String()},
		{Path: "~/.hermes/.env", Format: "dotenv", Mode: "merge", Content: env},
	}
}
