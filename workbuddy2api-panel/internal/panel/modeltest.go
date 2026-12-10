// modeltest.go 面板「用指定账号测一个模型」（issue #334）。
//
// 只做一件事：把一次最小对话钉在用户点名的那个号上，回报能不能通。选号、冷却、
// 权重、额度窗口一律不动——旁路观测，与 quotascan 同口径（一次失败不代表账号坏）。
package panel

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// modelTest POST /panel/api/models/test {uid, model}
//
// 刻意不套 pool.WindowProbeBlocked 那套闸门：用户点「测」就是问「现在这个号能不能
// 调这个模型」，被「冷却中/暂停」挡回去等于不回答。
func (p *Panel) modelTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UID   string `json:"uid"`
		Model string `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	req.UID, req.Model = strings.TrimSpace(req.UID), strings.TrimSpace(req.Model)
	if req.UID == "" || req.Model == "" {
		writeErr(w, http.StatusBadRequest, "uid 与 model 都必填")
		return
	}
	if p.cfg.Scheduler == nil {
		writeErr(w, http.StatusNotImplemented, "调度器未接入，无法发测试请求")
		return
	}
	st, ok := p.cfg.Pool.Status(req.UID)
	if !ok {
		writeErr(w, http.StatusNotFound, "account not found")
		return
	}
	// 前缀不参与出站（上游 body 里是裸名，落哪个域由账号决定），只用来提示
	// 「点了 global 的模型、选的号在 cn」——那注定 11102/11158，先说清楚。
	wantRealm, bare := upstream.SplitRealmPrefix(req.Model)
	acctRealm := st.Realm
	if acctRealm == "" {
		acctRealm = "cn"
	}
	res := p.cfg.Scheduler.ProbeModel(r.Context(), req.UID, bare)
	resp := map[string]any{
		"uid":           req.UID,
		"model":         req.Model,
		"bare":          bare,
		"account_realm": acctRealm,
		"ok":            res.OK,
		"limited":       res.Limited,
		"elapsed_ms":    res.Elapsed.Milliseconds(),
		"detail":        res.Detail,
	}
	if wantRealm != "" {
		resp["realm"] = wantRealm
		if wantRealm != acctRealm {
			resp["realm_mismatch"] = true
		}
	}
	if !res.ResetAt.IsZero() {
		resp["reset_at"] = res.ResetAt.Format(time.RFC3339)
	}
	log.Printf("panel: model test uid=%s model=%s ok=%v limited=%v %s",
		req.UID, req.Model, res.OK, res.Limited, res.Elapsed.Round(time.Millisecond))
	writeJSON(w, http.StatusOK, resp)
}
