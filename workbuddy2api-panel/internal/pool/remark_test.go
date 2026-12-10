package pool

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestSetRemarkPersists 备注落盘、跨重启不丢，清空也落盘（与 SetGroup 同口径）。
//
// 为什么必须测往返：备注此前只存浏览器 localStorage，换台机器就没了；改成服务端
// 存储后，丢数据的唯一可见后果是「备注自己消失了」——不报错，也不会有人发现，
// 直到要用的时候。这里钉住 state.json 的读回路径。
func TestSetRemarkPersists(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "state.json")
	p := New(fp)
	p.Add(&auth.Auth{UID: "u1"})
	if !p.SetRemark("u1", " 备用号-移动 ") {
		t.Fatal("SetRemark 应返回 true")
	}
	if st, _ := p.Status("u1"); st.Remark != "备用号-移动" {
		t.Fatalf("备注应去掉首尾空白: %q", st.Remark)
	}
	p.Flush()

	p2 := New(fp)
	p2.Add(&auth.Auth{UID: "u1"})
	if st, _ := p2.Status("u1"); st.Remark != "备用号-移动" {
		t.Fatalf("重载后备注应保持: %q", st.Remark)
	}
	if !p2.SetRemark("u1", "") {
		t.Fatal("清空备注应返回 true")
	}
	p2.Flush()

	p3 := New(fp)
	p3.Add(&auth.Auth{UID: "u1"})
	if st, _ := p3.Status("u1"); st.Remark != "" {
		t.Fatalf("清空备注后重载应为空: %q", st.Remark)
	}
}

// TestSetRemarkUnknownAndTruncate 未知 uid 返回 false（面板回 404），超长按 rune 截断。
func TestSetRemarkUnknownAndTruncate(t *testing.T) {
	p := New("")
	if p.SetRemark("nope", "A") {
		t.Error("SetRemark 未知 uid 应返回 false")
	}
	p.Add(&auth.Auth{UID: "u1"})
	p.SetRemark("u1", strings.Repeat("备", remarkMaxRunes+5))
	st, _ := p.Status("u1")
	if n := len([]rune(st.Remark)); n != remarkMaxRunes {
		t.Fatalf("超长备注应按 rune 截到 %d，实际 %d", remarkMaxRunes, n)
	}
}
