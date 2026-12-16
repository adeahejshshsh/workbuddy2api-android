package upstream

import (
	"strings"
	"testing"
)

// TestIsAdvisoryBlock 建议重发暂定的判定必须窄：只认「重新发送」文案或
// (code + request illegal/unapproved channel)，内容审核复用同码时不命中。
func TestIsAdvisoryBlock(t *testing.T) {
	cases := []struct {
		body string
		want bool
	}{
		{`{"code":11128,"msg":"request illegal","displayMsg":{"zh":"请求被拦截，请重新发送"}}`, true},
		{`{"code":11128,"msg":"Illegal API invocation from an unapproved channel"}`, true},
		{`{"error":{"message":"Request blocked. Please send it again."}}`, true},
		{`{"code":11001,"msg":"请求参数错误"}`, false},
		{`{"code":11128,"msg":"blocked by security policy"}`, false},
		{`{"code":11140,"msg":"request illegal"}`, false},
		{``, false},
	}
	for _, c := range cases {
		if got := IsAdvisoryBlock(c.body); got != c.want {
			t.Errorf("IsAdvisoryBlock(%q)=%v want %v", c.body, got, c.want)
		}
	}
	if got := GatewayHint(ErrAccountFault, cases[0].body, HintContext{}); !strings.Contains(got, "switching accounts will not help") {
		t.Errorf("advisory hint = %q", got)
	}
}
