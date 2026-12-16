package server

import (
	"net/http"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 11-128 / 11128「请求被拦截，请重新发送」的同请求重发预算：
// 最多 2 次，按 400ms/800ms 退避（与上游 2.3.1 的 RESEND_ATTEMPTS/RESEND_DELAY_MS 同口径）。
// 包级 var 只为测试把等待压到毫秒级；线上不要改。
var (
	advisoryResendMax  = 2
	advisoryResendBase = 400 * time.Millisecond
)

// isAdvisoryResponse 只有 400 + advisory body 才算「建议重发」——
// 500/429/其它 4xx 一律不重试（上游同口径）。
func isAdvisoryResponse(status int, body []byte) bool {
	return status == http.StatusBadRequest && upstream.IsAdvisoryBlock(string(body))
}
