package upstream

import (
	"io"
	"net/http"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// 2026-12-16 指纹跟版（CN 5.13.1 / GL 5.12.5）：字面量钉死版本段、
// /v3/config 三段 RPC UA 与签到族浏览器 UA。
func TestFingerprint20261216(t *testing.T) {
	cn := &auth.Auth{UID: "u-cn", AccessToken: "at"}
	gl := &auth.Auth{UID: "u-gl", AccessToken: "at", Domain: "www.workbuddy.ai"}
	c := &Client{}
	if got, want := c.v3ProbeUA(cn), "WorkBuddy/5.13.1 WorkBuddy/5.13.1 CLI/2.185.0"; got != want {
		t.Errorf("CN v3ProbeUA=%q want %q", got, want)
	}
	if got, want := c.v3ProbeUA(gl), "workbuddy-ai/5.12.5 workbuddy-ai/5.12.5 CLI/2.181.0"; got != want {
		t.Errorf("GL v3ProbeUA=%q want %q", got, want)
	}
	if got, want := c.defaultWorkBuddyUAFor(cn), "WorkBuddy/5.13.1 WorkBuddy/5.13.1 CLI/2.185.0"; got != want {
		t.Errorf("CN desktop UA=%q want %q", got, want)
	}
	if got, want := c.defaultWorkBuddyUAFor(gl), "WorkBuddy/5.12.5 workbuddy-ai/5.12.5 CLI/2.181.0"; got != want {
		t.Errorf("GL desktop UA=%q want %q", got, want)
	}
	const suffix = " Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36"
	const head = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) "
	if got, want := c.checkinUA(cn), head+"WorkBuddy/5.13.1"+suffix; got != want {
		t.Errorf("CN checkinUA=%q want %q", got, want)
	}
	if got, want := c.checkinUA(gl), head+"WorkBuddyAI/5.12.5 workbuddy-ai/5.12.5"+suffix; got != want {
		t.Errorf("GL checkinUA=%q want %q", got, want)
	}
	// BillingHeaders：签到路径用浏览器 UA，普通 billing 路径仍用 billingUA。
	req, _ := http.NewRequest(http.MethodPost, "https://billing.example/v2/billing/meter/daily-checkin", io.NopCloser(nil))
	c.BillingHeaders(req, cn)
	if req.Header.Get("User-Agent") != c.checkinUA(cn) {
		t.Errorf("签到路径 UA=%q want checkinUA", req.Header.Get("User-Agent"))
	}
	other, _ := http.NewRequest(http.MethodPost, "https://billing.example/v2/billing/meter/get-user-resource", nil)
	c.BillingHeaders(other, cn)
	if other.Header.Get("User-Agent") != "WorkBuddy/5.13.1" {
		t.Errorf("普通 billing UA=%q want WorkBuddy/5.13.1", other.Header.Get("User-Agent"))
	}
}
