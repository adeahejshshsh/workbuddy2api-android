package main

import (
	"testing"
	"time"
)

func TestModelIdleTimeoutConfig(t *testing.T) {
	c := Default()
	c.Upstream.ModelIdleTimeoutSeconds = map[string]int{"bad": 0}
	if err := c.normalize(); err == nil {
		t.Fatal("0 秒应校验失败")
	}
	c2 := Default()
	c2.Upstream.ModelIdleTimeoutSeconds = map[string]int{" DeepSeek-V4.1-Flash|HIGH ": 600}
	if err := c2.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if got := c2.ModelIdleTimeoutDurations()["deepseek-v4.1-flash|high"]; got != 600*time.Second {
		t.Fatalf("duration=%v want 600s", got)
	}
}
