package server

// 首帧否决窗口要开到「首个可见产出」（上游 #366 在本仓的落点）。
//
// 本仓的首帧否决在 writer 层（sseCommitWriter.vetoFirstFrame），不在 StreamHint：
// 判据是「第一个 SSE 事件」。上游实测形态是「先发 role-only 帧、再发额度错误帧」，
// 窗口若停在第一个 data 帧，status 已经被 role 帧提交，后面的额度错误只能以 200
// 透传 —— 客户端把这一轮当成成功，拿到空白回复。
//
// 变异判据：把 Write 里的 visible 扫描去掉（回到「首个事件非 error 就提交」）→
// 用例 1 红；把 sseEventHasClientOutput 恒返回 false → 用例 2 红（可见帧也提交不了）。

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func newVetoWriter() (*sseCommitWriter, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	w := &sseCommitWriter{ResponseWriter: rec}
	w.vetoFirstFrame = true
	return w, rec
}

const (
	roleOnlyFrame = "data: {\"object\":\"chat.completion.chunk\",\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n"
	contentFrame  = "data: {\"object\":\"chat.completion.chunk\",\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	quotaErrFrame = "data: {\"error\":{\"code\":6004,\"message\":\"使用量已超出频率限制\"}}\n\n"
)

// TestHeadVetoWindowSurvivesRoleFrame role-only 帧不提交；其后的额度错误帧仍能零字节否决。
func TestHeadVetoWindowSurvivesRoleFrame(t *testing.T) {
	w, rec := newVetoWriter()
	_, _ = w.Write([]byte(roleOnlyFrame))
	if rec.Body.Len() != 0 || w.Committed() {
		t.Fatalf("role-only 帧不该提交响应头：body=%q committed=%v", rec.Body.String(), w.Committed())
	}
	_, _ = w.Write([]byte(quotaErrFrame))
	if payload, ok := w.Vetoed(); !ok {
		t.Fatalf("窗口内的额度错误帧应被否决")
	} else if !strings.Contains(payload, "6004") {
		t.Fatalf("否决载荷应是 error 帧原文：%q", payload)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("否决必须零字节：%q", rec.Body.String())
	}
}

// TestHeadVetoClosesOnVisibleOutput 出现可见产出就提交，且把攒下的 role 帧按原顺序带上。
func TestHeadVetoClosesOnVisibleOutput(t *testing.T) {
	w, rec := newVetoWriter()
	_, _ = w.Write([]byte(roleOnlyFrame))
	_, _ = w.Write([]byte(contentFrame))
	if !w.Committed() {
		t.Fatal("可见产出应提交响应头")
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"role":"assistant"`) || !strings.Contains(body, `"content":"hi"`) {
		t.Fatalf("role 帧要按原顺序补发，body=%q", body)
	}
	// 提交后再来错误帧：照常透传（不能既提交又否决）。
	_, _ = w.Write([]byte(quotaErrFrame))
	if strings.Count(rec.Body.String(), "6004") != 1 {
		t.Fatalf("已提交后的错误帧应透传，body=%q", rec.Body.String())
	}
}

// TestHeadVetoOnlyPreambleThenDone 整条流只有 role 帧（协议完整、零正文）：
// 窗口内一直扣着，收尾的 Settle 必须**补发**而不是丢弃 —— 否则客户端拿到一条
// 没有 role、没有 finish_reason 的残流。
func TestHeadVetoOnlyPreambleThenDone(t *testing.T) {
	w, rec := newVetoWriter()
	_, _ = w.Write([]byte(roleOnlyFrame))
	if _, vetoed := w.Vetoed(); vetoed {
		t.Fatal("role-only 帧不该被否决")
	}
	if w.Committed() {
		t.Fatal("窗口内不该提交")
	}
	w.Settle()
	if !w.Committed() {
		t.Fatal("收尾应补发已攒下的完整事件")
	}
	if !strings.Contains(rec.Body.String(), `"role":"assistant"`) {
		t.Fatalf("role 帧应补发，body=%q", rec.Body.String())
	}
}
