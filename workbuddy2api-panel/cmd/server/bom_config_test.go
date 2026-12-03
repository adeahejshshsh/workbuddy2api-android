package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// hub#62 类比回归：Windows 记事本「UTF-8 带 BOM」存出来的 config.json，
// Load 与面板保存都必须正常工作，不得当成「文件坏了」拒启动/拒保存。
func TestBOMConfigLoadsAndSaves(t *testing.T) {
	bom := []byte{0xEF, 0xBB, 0xBF}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	// 1) Load：BOM + 无 .bak
	if err := os.WriteFile(path, append(bom, []byte(`{"api_key":"sk-bom","listen":"127.0.0.1:7999"}`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("BOM 配置应能加载: %v", err)
	}
	if cfg.APIKey != "sk-bom" {
		t.Fatalf("api_key = %q", cfg.APIKey)
	}

	// 2) 面板保存路径：旧文件带 BOM 时 saveConfig 不得报 parse current config
	//    （hub#62 的死法是「保存时以 {} 为基线覆盖」，这里等价验证保存能走通且保留旧键）
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	live := livecfg.New(livecfg.Snapshot{})
	up := upstream.New()
	pl := pool.New("")
	defer pl.Close()
	sch := scheduler.New(scheduler.Config{Pool: pl, Upstream: up})
	// 本仓 saveConfig 是 6 参（上游分支多了 gw/pn/running 三个：
	// 面板热生效与「运行中配置」基线比较，本仓走的是 reloadConfig 那条路径）。
	if _, err := saveConfig([]byte(`{"listen":"127.0.0.1:8001"}`), path, live, pl, up, sch); err != nil {
		t.Fatalf("BOM 旧文件上保存失败: %v", err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "\ufeff") {
		t.Error("保存后的文件仍带 BOM")
	}
	if !strings.Contains(s, "sk-bom") {
		t.Errorf("保存后丢了旧 api_key:\n%s", s)
	}
	if !strings.Contains(s, "8001") {
		t.Errorf("保存后没有新 listen:\n%s", s)
	}
}
