package server

// 上游把工具调用分片发完就结束、末帧 usage 始终没到：客户端拿着半截 JSON 参数只能拒跑
// （Hermes 侧那句「action arrived cut off partway through」）。网关此前把这种流记成
// success，面板的成功率里看不见它——发生率也就无从算起。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/reqlog"
)

// sseToolCallNoUsage 与 sseToolCall 同形，但末帧不带 usage（流在 usage 前就结束了）。
const sseToolCallNoUsage = `data: {"id":"c1","object":"chat.completion.chunk","model":"glm-5.2","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":"}}]}}]}` + "\n\n" +
	`data: {"id":"c1","object":"chat.completion.chunk","model":"glm-5.2","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n" +
	"data: [DONE]\n\n"

// sseOKNoUsage 同 sseOK 但没有末帧 usage。
const sseOKNoUsage = "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1753600000,\"model\":\"glm-5.2\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"你好\"}}]}\n\n" +
	"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1753600000,\"model\":\"glm-5.2\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: [DONE]\n\n"

func TestToolCallStreamWithoutUsageIsInterrupted(t *testing.T) {
	cases := []struct {
		name        string
		reqBody     string
		upstream    string
		wantOutcome string
	}{
		{
			name:        "工具调用流在 usage 前结束 → interrupted",
			reqBody:     `{"model":"glm-5.2","stream":true,"messages":[],` + declaredToolsBody + `}`,
			upstream:    sseToolCallNoUsage,
			wantOutcome: reqlog.OutcomeInterrupted,
		},
		{
			name:        "带 usage 的正常工具调用 → success",
			reqBody:     `{"model":"glm-5.2","stream":true,"messages":[],` + declaredToolsBody + `}`,
			upstream:    sseToolCall,
			wantOutcome: reqlog.OutcomeSuccess,
		},
		{
			// 客户端显式关掉 usage 时本来就不该有末帧：缺 usage 是它自己要的，不是断流。
			name:        "客户端显式 include_usage=false → success",
			reqBody:     `{"model":"glm-5.2","stream":true,"messages":[],"stream_options":{"include_usage":false},` + declaredToolsBody + `}`,
			upstream:    sseToolCallNoUsage,
			wantOutcome: reqlog.OutcomeSuccess,
		},
		{
			// 只认工具调用形态：纯正文流缺 usage 另有成因，别顺手扩到全量（会误伤）。
			name:        "无工具调用的流缺 usage 不动口径",
			reqBody:     `{"model":"glm-5.2","stream":true,"messages":[]}`,
			upstream:    sseOKNoUsage,
			wantOutcome: reqlog.OutcomeSuccess,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reqLog := reqlog.New(reqlog.Config{})
			h := NewHandler(Config{
				Pool:       testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", ExpiresAt: 9999999999}),
				Upstream:   newFakeUpstream(t, func(string) (int, string, bool) { return 200, c.upstream, true }),
				RequestLog: reqLog,
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(c.reqBody)))
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
			}
			if s := reqLog.Snapshot(); len(s.Recent) != 1 || s.Recent[0].Outcome != c.wantOutcome {
				t.Fatalf("recent = %+v, want outcome=%s", s.Recent, c.wantOutcome)
			}
		})
	}
}
