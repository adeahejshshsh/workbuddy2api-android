// agentconfig.go 「客户端接入」页的后端：把本网关渲染成各客户端可粘贴的片段。
//
// 只生成文本，不写盘：面板可能在容器/远端，服务端碰不到用户机器的
// ~/.claude、~/.codex；让请求参数决定写哪个路径则等于开放任意文件写入。
// 详见 internal/agentcfg 的包注释。
package panel

import (
	"net/http"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/agentcfg"
)

// agentConfig GET /panel/api/agent_config
//
// 无 client 参数时只回客户端清单（前端下拉用）；带了 client 就生成片段。
// base_url 留空时按本次请求推导（反代后需要正确传 X-Forwarded-Proto/Host）。
func (p *Panel) agentConfig(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	client := strings.TrimSpace(q.Get("client"))
	if client == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"clients": agentcfg.Clients(),
		})
		return
	}
	base := strings.TrimSpace(q.Get("base_url"))
	if base == "" {
		base = requestBaseURL(r)
	}
	// 本仓 apiKey() 返回 (key, dedicated) 两值（快照优先的既有口径）；片段里只用 key。
	key, _ := p.apiKey()
	req := agentcfg.Request{
		Client:  client,
		BaseURL: base,
		APIKey:  key,
		Model:   q.Get("model"),
	}
	if raw := q.Get("models"); raw != "" {
		req.Models = strings.Split(raw, ",")
	}
	res, err := agentcfg.Generate(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// 片段里可能带真实 api_key：禁止任何中间层缓存这份响应。
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

// requestBaseURL 用本次请求推导对外地址。
//
// 只信任 Host 与反代显式设置的头；这两个值只影响「展示给用户粘贴的地址」，
// 不参与鉴权与路由判定，所以被伪造的后果仅限于用户自己粘错地址。
func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if v := firstHeaderValue(r.Header.Get("X-Forwarded-Proto")); v != "" {
		v = strings.ToLower(v)
		if v == "http" || v == "https" {
			scheme = v
		}
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = firstHeaderValue(r.Header.Get("X-Forwarded-Host"))
	}
	return scheme + "://" + host
}

// firstHeaderValue 取逗号分隔头的第一段（多级反代会追加而不是覆盖）。
func firstHeaderValue(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}
