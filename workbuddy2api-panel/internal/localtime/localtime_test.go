package localtime

import (
	"os"
	"strings"
	"testing"
	"time"
)

// TestApplySetsLocalFromTZ TZ 指向合法时区时必须真的改掉 time.Local。
//
// 这条钉的是「日志时间差 8 小时」这个具体症状：改完之后 time.Now().Format("15")
// 必须等于该时区的当前小时，而不是 UTC 的小时。
func TestApplySetsLocalFromTZ(t *testing.T) {
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	t.Setenv("TZ", "Asia/Shanghai")

	got := Apply()
	if !strings.Contains(got, "Asia/Shanghai") {
		t.Fatalf("结论应含时区名，得到 %q", got)
	}
	if time.Local.String() != "Asia/Shanghai" {
		t.Fatalf("time.Local=%q want Asia/Shanghai", time.Local)
	}
	// 上海恒为 UTC+8：用 Offset 断言时区真的生效了（不看具体时刻，避免跨日）。
	_, off := time.Now().Zone()
	if off != 8*3600 {
		t.Fatalf("UTC 偏移=%d want 28800", off)
	}
}

// TestApplyFallsBackToUTCWithoutZone 取不到时区时必须明说 UTC，不静默装成功。
func TestApplyFallsBackToUTCWithoutZone(t *testing.T) {
	if _, err := os.Stat("/system/bin/getprop"); err == nil {
		t.Skip("本机有 getprop，无法模拟「取不到时区」")
	}
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	t.Setenv("TZ", "")

	got := Apply()
	if !strings.HasPrefix(got, "UTC") {
		t.Fatalf("无时区时应明确报 UTC，得到 %q", got)
	}
}

// TestApplyRejectsBogusTZ 非法时区名不许把 time.Local 改成 nil / 乱走。
func TestApplyRejectsBogusTZ(t *testing.T) {
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	t.Setenv("TZ", "Nowhere/Nothing")

	got := Apply()
	if !strings.HasPrefix(got, "UTC") {
		t.Fatalf("非法时区应回落 UTC，得到 %q", got)
	}
	if time.Local == nil {
		t.Fatal("time.Local 不能被置空")
	}
}
