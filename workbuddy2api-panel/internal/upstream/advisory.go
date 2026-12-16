// advisory.go 上游「请求被拦截，请重新发送」的建议重发判定。
//
// 上游会间歇性地对本来合法的请求回 400 code 11-128（数字形态 11128），
// displayMsg 写「请求被拦截，请重新发送」。这是渠道级反滥用暂停，不是对
// 报文本身的判决：同一 body 隔几百毫秒重发通常就能过（上游 2.3.1 实测）。
//
// 判定必须窄：11-128 这个 code 也被上游**内容审核**复用（本仓既有用例里是
// `{"code":11-128,"msg":"blocked by security policy"}`），那类拦截换 body 才有
// 用、重发同一份只会再被拦一次。因此字符串形态 11-128 必须配上「建议重发」的
// 文案才算；11101/11115 等请求级 400 不带这两个 code，不会命中，仍然「一次就
// 失败」。
package upstream

import "strings"

// IsAdvisoryBlock 报告响应体是否为「建议重发」的渠道校验拦截。
// 调用方还需确认 HTTP 状态是 400（frame 错误没有状态，不在此列）。
func IsAdvisoryBlock(body string) bool {
	lower := strings.ToLower(body)
	// 建议重发文案（上游中英文 displayMsg 原文）：任何形态下都算。
	if strings.Contains(lower, "send it again") ||
		strings.Contains(body, "重新发送") || strings.Contains(body, "重新傳送") {
		return true
	}
	// 两个 code 是必要条件而非充分条件：11-128 / 11128 同样被上游内容审核复用
	// （本仓既有用例是 `{"code":11128,"msg":"blocked by security policy"}`），
	// 那类拦截换 body 才有用、重发同一份只会再被拦一次，必须靠文案区分。
	if !HasCodeMarker(body, "11-128") && !HasCodeMarker(body, "11128") {
		return false
	}
	return strings.Contains(lower, "request illegal") ||
		strings.Contains(lower, "unapproved channel")
}
