package loginsite

import "testing"

// TestVersionConstantsPinShippedDistro 用**字面量**钉住当前分发包的版本段，
// 不引用常量自身（TestEndpointHeaders 的 wantUA 是从常量拼的，常量写错它也跟着错，
// 抓不出漂移）。
//
// 国际侧 2026-12-12 按本机 5.12.4 分发包重采（D:/software/WorkBuddyAI）：
//   - resources/install-manifest.json  appVersion = 5.12.4
//   - resources/app.asar.unpacked/cli/product.json genieVersion = 5.12.4
//     （commit 59e2205b…、date 2026-12-08T10:48:00.106Z）
//   - resources/app.asar.unpacked/cli/package.json @genie/agent-cli = 2.181.0
//   - WorkBuddyAI-app.exe 的 FileVersion/ProductVersion 同为 5.12.4
// 2026-12-02 那次 5.11.7 真机抓包只用来定 UA 形态
// （`workbuddy-ai/<ver> workbuddy-ai/<ver> CLI/<cli>`），版本段按当前包走。
//
// 国内侧 2026-12-12 按 5.12.3 分发包重采：5.12.3 / CLI 2.181.0。
func TestVersionConstantsPinShippedDistro(t *testing.T) {
	cases := []struct{ name, got, want string }{
		{"ClientVersionWorkBuddyCN", ClientVersionWorkBuddyCN, "5.12.3"},
		{"ClientVersionWorkBuddyGL", ClientVersionWorkBuddyGL, "5.12.4"},
		{"ClientVersionBuiltinCLICN", ClientVersionBuiltinCLICN, "2.181.0"},
		{"ClientVersionBuiltinCLIGL", ClientVersionBuiltinCLIGL, "2.181.0"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %q want %q（按当前分发包重新取证后再改）", c.name, c.got, c.want)
		}
	}
}

// TestSiteUserAgentLiteral 三条端点 UA 的最终串，同样用字面量钉住。
func TestSiteUserAgentLiteral(t *testing.T) {
	const (
		cnUA = "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"
		glUA = "workbuddy-ai/5.12.4 workbuddy-ai/5.12.4 CLI/2.181.0"
	)
	for _, c := range []struct {
		site Site
		want string
	}{
		{For(SiteCN), cnUA},
		{For(SiteIntl), glUA},
		{For(SiteWorkBuddy), glUA},
	} {
		if got := c.site.userAgent(); got != c.want {
			t.Errorf("%s UA=%q want %q", c.site.ID, got, c.want)
		}
	}
}

// TestAuthURLVersionLiteral 授权链接的 version 参数取包版本（真机同源）。
func TestAuthURLVersionLiteral(t *testing.T) {
	const base = "https://example.com/login?platform=CLI&state=abc"
	for _, c := range []struct {
		site Site
		want string
	}{
		{For(SiteCN), "5.12.3"},
		{For(SiteIntl), "5.12.4"},
		{For(SiteWorkBuddy), "5.12.4"},
	} {
		got := DecorateAuthURL(base, c.site, "", "")
		if !containsParam(t, got, "version", c.want) {
			t.Errorf("%s 授权链接 version 不是 %q: %s", c.site.ID, c.want, got)
		}
	}
}
