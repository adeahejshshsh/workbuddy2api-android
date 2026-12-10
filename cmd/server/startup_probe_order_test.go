package main

import (
	"os"
	"strings"
	"testing"
)

// 启动顺序：代理首轮探测必须先于周期探测（issue #330）。反了的话 Run 的第一轮会把
// 所有 attemptedAt 为零的节点立刻置 checking，而 Probe 撞上 checking 是直接返回 nil
// （「已在探测」当成成功），CheckAll 因此瞬间返回——预热又在探测完成前跑，重启时
// 那条 "no healthy proxy available" 的假 WARN 照样出现（#317 白修）。
// 用结构断言而不是起进程：这条顺序只存在于启动段，真验要一套代理。
func TestStartupProbingRunsBeforePeriodicRun(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	all := string(src)
	if n := strings.Count(all, "proxies.CheckAll(probeCtx)"); n != 1 {
		t.Fatalf("CheckAll 调用 %d 处，want 1", n)
	}
	if n := strings.Count(all, "proxies.Run(proxyCtx)"); n != 1 {
		t.Fatalf("Run 调用 %d 处，want 1（周期探测只在一个 goroutine 里起）", n)
	}
	if strings.Index(all, "proxies.Run(proxyCtx)") < strings.Index(all, "proxies.CheckAll(probeCtx)") {
		t.Fatal("proxies.Run 出现在 CheckAll 之前：周期探测先把节点置 checking，CheckAll 秒返回，预热又跑在探测前")
	}
}
