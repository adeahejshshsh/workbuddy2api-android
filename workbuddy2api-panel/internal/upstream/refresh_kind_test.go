package upstream

import "testing"

// #296：revoked（平台批量清 session）与 gateway401（边缘拦截，RT 可能还活着）
// 决策相反，而两者都走同一个 12153 信封，只能靠原文分开。
func TestRefreshDeadKind(t *testing.T) {
	cases := []struct {
		msg  string
		want string
	}{
		{`code=12153 msg=12153:refresh token failed:idsvc token: invalid_grant: refresh token revoked`, "revoked"},
		{`code=12153 msg=refresh token expired`, "expired"},
		{`code=12153 msg=invalid_grant`, "invalid_grant"},
		{`code=12153 msg=Session doesn't have required client`, "12153"},
		{"<html><head><title>401 Authorization Required</title></head>", "gateway401"},
		{"", "unknown"},
	}
	for _, c := range cases {
		if got := RefreshDeadKind(&Error{Msg: c.msg}); got != c.want {
			t.Errorf("RefreshDeadKind(%q) = %q; want %q", c.msg, got, c.want)
		}
	}
	if got := RefreshDeadKind(nil); got != "unknown" {
		t.Errorf("RefreshDeadKind(nil) = %q; want unknown", got)
	}
}
