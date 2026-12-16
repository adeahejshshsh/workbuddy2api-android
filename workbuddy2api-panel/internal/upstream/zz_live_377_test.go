package upstream

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestZZLiveProbe377 核 issue #377「Buddy 加油站不领取了」：用活动账号把 billing 族端点
// 按 UA 做 A/B。**会真领当天的签到积分**（每号每天一次，第二次起 10001 幂等拒绝）。
//
//	WB_PROBE_AUTHDIR=/path/to/auths go test ./internal/upstream -run TestZZLiveProbe377 -v
//
// auth 文件可直接用桌面端那份（$wbEncrypted 信封由 internal/auth 就地解；复制成
// workbuddy-<uid>.json 即可）。这里不刷新 token：过期就换号，别拿真机 refresh token 轮换。
//
// 2026-12-12 实测（CN 个人号，客户端 5.12.3）：加油站就是 daily-checkin，我们的
// 全套头族（BillingHeaders）能正常领到 100 积分，UA 不是门槛（第三方的 10085 是在
// 只有 4 个头的裸请求上测到的）。
func TestZZLiveProbe377(t *testing.T) {
	dir := os.Getenv("WB_PROBE_AUTHDIR")
	if dir == "" {
		t.Skip("未设 WB_PROBE_AUTHDIR，跳过真机探针")
	}
	a := loadProbeAuth(t, dir, os.Getenv("WB_PROBE_UID"))
	c := New()
	t.Logf("账号 uid=%s realm=%s domain=%s", a.UID, a.Realm(), a.DomainValue())

	st, err := c.GetCheckinActivityStatus(a)
	if err != nil {
		t.Fatalf("活动状态查询失败（token 失效就先换号，不要在这里刷 token）: %v", err)
	}
	t.Logf("活动: active=%v today_checked_in=%v streak=%d daily=%d today=%d end=%s",
		st.Active, st.TodayCheckedIn, st.StreakDays, st.DailyCredit, st.TodayCredit, st.EndTime)

	base := c.billingBase(a)
	probe := func(t *testing.T, label, path, ua, body string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		c.BillingHeaders(req, a)
		if ua != "" {
			req.Header.Set("User-Agent", ua) // "" = 保留 BillingHeaders 自己选的值
		}
		resp, err := c.do(req)
		if err != nil {
			t.Logf("[%s] 失败: %v", label, err)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 800))
		resp.Body.Close()
		t.Logf("[%s] UA=%q → HTTP %d %s", label, req.Header.Get("User-Agent"),
			resp.StatusCode, strings.TrimSpace(truncateBody(string(raw), 300)))
	}

	probe(t, "状态", "/v2/billing/meter/checkin-activity-status", "", "{}")
	for _, ua := range []string{"axios/1.16.1", "WorkBuddy/" + c.clientVersionFor(a)} {
		probe(t, "余额", "/v2/billing/meter/get-user-resource", ua, "{}")
	}
	for _, ua := range []string{"axios/1.16.1", "WorkBuddy/" + c.clientVersionFor(a)} {
		probe(t, "签到", "/v2/billing/meter/daily-checkin", ua, "{}")
	}
}
