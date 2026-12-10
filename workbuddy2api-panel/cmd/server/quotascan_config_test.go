package main

import (
	"encoding/json"
	"slices"
	"testing"
)

// TestQuotaScanConfigNormalize 面板配置页可改的四个扫描参数：非法值必须被钳到
// 合法区间，而不是原样落盘。
//
// 为什么需要：周期 0 在 quotascan.Recorder.SetParams 里会被当成「用默认 6 小时」，
// 但在 main 里 0 又表示「关闭」——两处语义冲突。配置层先把 0/负数钳成默认值，
// 「关闭」就只由 quota_scan_enabled 一个字段决定，不会出现「关了却还在扫」。
func TestQuotaScanConfigNormalize(t *testing.T) {
	cases := []struct {
		name                                 string
		interval, batch, maxFails            int
		wantInterval, wantBatch, wantMaxFail int
	}{
		{"零值回落默认", 0, 0, 0, 360, 4, 3},
		{"负数回落默认", -1, -5, -2, 360, 4, 3},
		{"周期下限钳 30", 10, 4, 3, 30, 4, 3},
		{"周期上限钳 10080", 20000, 4, 3, 10080, 4, 3},
		{"合法值原样保留", 720, 8, 5, 720, 8, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := ParseConfig([]byte(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			c.Pool.QuotaScanIntervalMinutes = tc.interval
			c.Pool.QuotaScanBatch = tc.batch
			c.Pool.QuotaScanMaxFails = tc.maxFails
			if err := c.normalize(); err != nil {
				t.Fatal(err)
			}
			if c.Pool.QuotaScanIntervalMinutes != tc.wantInterval {
				t.Errorf("周期应为 %d，实际 %d", tc.wantInterval, c.Pool.QuotaScanIntervalMinutes)
			}
			if c.Pool.QuotaScanBatch != tc.wantBatch {
				t.Errorf("每轮条数应为 %d，实际 %d", tc.wantBatch, c.Pool.QuotaScanBatch)
			}
			if c.Pool.QuotaScanMaxFails != tc.wantMaxFail {
				t.Errorf("连续失败阈值应为 %d，实际 %d", tc.wantMaxFail, c.Pool.QuotaScanMaxFails)
			}
		})
	}
}

// TestRestartRequiredIncludesQuotaScanEnabled 扫描开关改了必须报「需重启」。
//
// 为什么需要：这个开关只在启动装配期读（建/销毁状态机与扫描循环）。不列进
// restartRequiredFields 的表现是——面板提示「已保存并立即生效」，实际扫描没起，
// 也没有任何提示，运维只能靠发现「怎么一直没扫」才回头查。
func TestRestartRequiredIncludesQuotaScanEnabled(t *testing.T) {
	current, err := ParseConfig([]byte(`{"pool":{"quota_scan_enabled":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	next, err := ParseConfig([]byte(`{"pool":{"quota_scan_enabled":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(restartRequiredFields(cfgAsMap(t, current), cfgAsMap(t, next)), "pool.quota_scan_enabled") {
		t.Fatal("打开扫描开关必须被报告为需重启项")
	}
}

// TestQuotaScanParamsNotRestartRequired 周期/条数/阈值是热生效的，不该混进重启清单——
// 否则每改一次周期都要重启，把「热改」这个能力做废。
func TestQuotaScanParamsNotRestartRequired(t *testing.T) {
	current, err := ParseConfig([]byte(`{"pool":{"quota_scan_interval_minutes":360,"quota_scan_batch":4,"quota_scan_max_fails":3}}`))
	if err != nil {
		t.Fatal(err)
	}
	next, err := ParseConfig([]byte(`{"pool":{"quota_scan_interval_minutes":720,"quota_scan_batch":8,"quota_scan_max_fails":5}}`))
	if err != nil {
		t.Fatal(err)
	}
	fields := restartRequiredFields(cfgAsMap(t, current), cfgAsMap(t, next))
	for _, name := range []string{"pool.quota_scan_interval_minutes", "pool.quota_scan_batch", "pool.quota_scan_max_fails"} {
		if slices.Contains(fields, name) {
			t.Errorf("%s 是热生效字段，不该出现在重启清单里：%v", name, fields)
		}
	}
}

// cfgAsMap 把 *Config 转成 restartRequiredFields 需要的 map 形态。
// 本仓的 restartRequiredFields 按 JSON 快照做差异（prev/next 都是 map[string]any），
// 上游版本改成直接吃 *Config —— 适配层放测试侧，不改生产签名。
func cfgAsMap(t *testing.T, c *Config) map[string]any {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	return m
}
