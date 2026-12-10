package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestSaveConfigBareRealm 裸名域偏好（issue #320）面板保存热生效：合法档写入快照，
// 非法档保存时就拒绝并点名字段（写错的值静默跳过 = 「配了不生效」，运维以为在均衡，
// 实际一条没走）。
func TestSaveConfigBareRealm(t *testing.T) {
	cfg := Default()
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cfg)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	live := livecfg.New(livecfg.Snapshot{})
	p := pool.New("")
	defer p.Close()
	up := upstream.New()
	sch := scheduler.New(scheduler.Config{Pool: p, Upstream: up})

	for _, tc := range []struct {
		body string
		want string // 保存成功后的快照值
	}{
		{`{"models":{"bare_realm":"global"}}`, "global"},
		{`{"models":{"bare_realm":""}}`, ""},
		{`{"models":{"bare_realm":"AUTO"}}`, "auto"}, // 与启动同口径：normalize 归一小写
	} {
		if _, err := saveConfig([]byte(tc.body), path, live, p, up, sch); err != nil {
			t.Fatalf("save %s: %v", tc.body, err)
		}
		if got := live.Load().BareRealm; got != tc.want {
			t.Errorf("save %s: bare_realm = %q, want %q", tc.body, got, tc.want)
		}
	}
	if _, err := saveConfig([]byte(`{"models":{"bare_realm":"loadbalance"}}`), path, live, p, up, sch); err == nil {
		t.Fatal("非法档位应保存失败")
	} else if !strings.Contains(err.Error(), "models.bare_realm") {
		t.Fatalf("错误应点名 models.bare_realm，得到 %v", err)
	}
}
