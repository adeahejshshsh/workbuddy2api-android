package server

// 只读预检工具（上游 #352）：get_credit_balance / get_model_remaining。
//
// 为什么值得钉：
//   - 这两个工具承诺「零上游请求、不扣积分」，所以失败时**不能**回空表 —— 空表会被
//     模型读成「额度全用光」而放弃生成；必须 isError + 说明原因。
//   - realm 参数写错属于参数错误（-32602），不是业务失败，不能被吞成空结果。
//   - get_credit_balance 的口径必须与 /status.credits 同源（creditsSummary），
//     两处各求和一次迟早漂移。

import (
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
)

func preflightPool(t *testing.T) *pool.Pool {
	t.Helper()
	p := pool.New("")
	p.Add(&auth.Auth{UID: "cn-1", AccessToken: "at", ExpiresAt: 9999999999, Domain: "www.codebuddy.cn"})
	p.Add(&auth.Auth{UID: "gl-1", AccessToken: "at", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"})
	p.SetCredits("cn-1", 100, 500)
	p.SetCredits("gl-1", 50, 200)
	return p
}

// TestMCPReadOnlyToolsListed 两个预检工具必须在 tools/list 里（否则客户端发现不了）。
func TestMCPReadOnlyToolsListed(t *testing.T) {
	h := NewHandler(Config{Pool: preflightPool(t)})
	_, out := mcpCall(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	result, _ := out["result"].(map[string]any)
	names := mcpToolNames(t, result)
	for _, want := range []string{"get_credit_balance", "get_model_remaining"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("缺少只读预检工具 %s：%v", want, names)
		}
	}
}

// TestMCPCreditBalanceFiltersRealm realm=cn 只回 cn 号；汇总与 /status 同源（creditsSummary）。
func TestMCPCreditBalanceFiltersRealm(t *testing.T) {
	p := preflightPool(t)
	h := NewHandler(Config{Pool: p})
	_, out := mcpCall(t, h, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":`+
		`{"name":"get_credit_balance","arguments":{"realm":"cn"}}}`)
	result, _ := out["result"].(map[string]any)
	if result["isError"] != false {
		t.Fatalf("只读工具不该报错：%v", result)
	}
	sc, _ := result["structuredContent"].(map[string]any)
	if sc["realm"] != "cn" {
		t.Fatalf("realm 应回显 cn：%v", sc)
	}
	accts, _ := sc["accounts"].([]any)
	if len(accts) != 1 || accts[0].(map[string]any)["uid"] != "cn-1" {
		t.Fatalf("realm=cn 只该回 cn 号：%v", accts)
	}
	// 汇总口径与 creditsSummary 同源：过滤后比 realm=cn，未过滤比全量。
	availCN, _, _, _ := h.creditsSummary("cn")
	if sc["available"] != float64(availCN) {
		t.Fatalf("realm=cn 的 available=%v want %d（应与 creditsSummary(\"cn\") 一致）", sc["available"], availCN)
	}
	availAll, _, _, byRealm := h.creditsSummary("")
	if availAll != 150 {
		t.Fatalf("全量 available=%d want 150", availAll)
	}
	if byRealm["cn"]["available"] != 100 || byRealm["global"]["available"] != 50 {
		t.Fatalf("按域分桶不对：%v", byRealm)
	}
}

// TestMCPCreditBalanceRejectsBadRealm 参数错是 -32602，不是空结果。
func TestMCPCreditBalanceRejectsBadRealm(t *testing.T) {
	h := NewHandler(Config{Pool: preflightPool(t)})
	_, out := mcpCall(t, h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":`+
		`{"name":"get_credit_balance","arguments":{"realm":"us"}}}`)
	errObj, _ := out["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("非法 realm 应回 JSON-RPC error：%v", out)
	}
	if code, _ := errObj["code"].(float64); code != -32602 {
		t.Fatalf("code=%v want -32602", errObj["code"])
	}
}

// TestMCPModelRemainingWithoutTracker 未注入模型限流映射时必须 isError + 说明原因
// （空表会被模型读成「额度全用光」而放弃生成）。
func TestMCPModelRemainingWithoutTracker(t *testing.T) {
	h := NewHandler(Config{Pool: preflightPool(t)})
	_, out := mcpCall(t, h, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":`+
		`{"name":"get_model_remaining","arguments":{}}}`)
	result, _ := out["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("没有快照时应 isError=true：%v", result)
	}
	content, _ := result["content"].([]any)
	txt, _ := content[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt, "不代表模型不可用") {
		t.Fatalf("说明必须避免被读成「模型不可用」，got %q", txt)
	}
}
