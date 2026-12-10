// 配置页「主动额度扫描」块的端到端验证：起真二进制 → 读 config 接口 → 提交改动 →
// 看落盘与重启清单。不依赖浏览器，验证的正是「面板保存后到底生不生效」。
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/panel"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestQuotaScanPanelSaveRoundTrip 面板提交 quota_scan_* 后：值落进 config.json，
// 周期/条数/阈值立即生效（不进重启清单），开关进重启清单。
//
// 为什么需要：这五个键此前完全没有表单控件，用户只能手改 config.json 再重启容器；
// 「加了控件」和「加了控件且真的写进配置、并按热生效/需重启分别提示」是两件事。
func TestQuotaScanPanelSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// 起点用样例结构里最简的一份：开关关、周期默认。
	seed := `{"api_key":"k","state_file":"` + strings.ReplaceAll(filepath.Join(dir, "state.json"), `\`, `\\`) + `",` +
		`"pool":{"quota_scan_enabled":false,"quota_scan_interval_minutes":360,"quota_scan_batch":4,"quota_scan_max_fails":3}}`
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	pl := pool.New("")
	defer pl.Close()
	pl.Add(&auth.Auth{UID: "u1"})
	up := upstream.New()
	sch := scheduler.New(scheduler.Config{Pool: pl, Upstream: up})
	lc := livecfg.New(livecfg.Snapshot{APIKey: cfg.APIKey})

	p := panel.New(panel.Config{Version: "test", APIKey: "k", AdminAPIKey: "k", Pool: pl, ConfigPath: path,
		LoadConfig: func() (any, error) {
			c, err := Load(path)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		SaveConfig: func(body []byte) ([]string, error) {
			return saveConfig(body, path, lc, pl, up, sch)
		}})

	do := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer k") // AdminAPIKey 同为 k：本仓配置接口走独立管理门禁
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		return rec
	}

	// 1) 读：五个键都要能被接口读出来（表单回填靠它）。
	rec := do("GET", "/panel/api/config", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("读配置应 200, got %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	poolCfg, _ := got.Config["pool"].(map[string]any)
	for _, key := range []string{"quota_scan_enabled", "quota_scan_interval_minutes", "quota_scan_batch", "quota_scan_max_fails", "quota_scan_models"} {
		if _, ok := poolCfg[key]; !ok {
			t.Errorf("配置接口没下发 pool.%s（表单无法回填）", key)
		}
	}

	// 2) 写：周期/条数/阈值改成新值、开关打开。
	body := `{"pool":{"quota_scan_enabled":true,"quota_scan_interval_minutes":720,"quota_scan_batch":8,"quota_scan_max_fails":5,"quota_scan_models":["deepseek-v4.1-flash"]}}`
	rec = do("POST", "/panel/api/config", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("保存应 200, got %d %s", rec.Code, rec.Body.String())
	}
	var saved struct {
		RestartRequired []string `json:"restart_required"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	// 开关必须提示重启，否则面板会谎报「立即生效」。
	found := false
	for _, f := range saved.RestartRequired {
		found = found || f == "pool.quota_scan_enabled"
	}
	if !found {
		t.Errorf("打开扫描开关必须出现在 restart_required 里，实际 %v", saved.RestartRequired)
	}
	// 模型白名单只在装配期注入 scheduler（无热改入口），同样要提示重启。
	found = false
	for _, f := range saved.RestartRequired {
		found = found || f == "pool.quota_scan_models"
	}
	if !found {
		t.Errorf("改模型白名单必须出现在 restart_required 里，实际 %v", saved.RestartRequired)
	}
	// 周期/条数/阈值是热生效，不该混进来。
	for _, bad := range []string{"pool.quota_scan_interval_minutes", "pool.quota_scan_batch", "pool.quota_scan_max_fails"} {
		for _, f := range saved.RestartRequired {
			if f == bad {
				t.Errorf("%s 是热生效字段，不该进重启清单：%v", bad, saved.RestartRequired)
			}
		}
	}

	// 3) 落盘：磁盘上的值就是提交的值，且 JSON 合法。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var disk struct {
		Pool struct {
			Enabled  bool     `json:"quota_scan_enabled"`
			Interval int      `json:"quota_scan_interval_minutes"`
			Batch    int      `json:"quota_scan_batch"`
			MaxFails int      `json:"quota_scan_max_fails"`
			Models   []string `json:"quota_scan_models"`
		} `json:"pool"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("落盘 JSON 不合法：%v", err)
	}
	if !disk.Pool.Enabled || disk.Pool.Interval != 720 || disk.Pool.Batch != 8 || disk.Pool.MaxFails != 5 {
		t.Errorf("落盘值与提交值不一致：%+v", disk.Pool)
	}
	if len(disk.Pool.Models) != 1 || disk.Pool.Models[0] != "deepseek-v4.1-flash" {
		t.Errorf("模型白名单没落盘：%v", disk.Pool.Models)
	}
}
