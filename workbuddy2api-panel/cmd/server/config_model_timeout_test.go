package main

import (
	"testing"
	"time"
)

// TestModelHeaderTimeoutNormalize 校验新配置项的归一与校验。
//
// 键会被 normalize 成小写并去掉首尾空格（查表时按裸名/域前缀匹配）；
// 0、负数、>3600、空键名一律拒绝——宁可启动失败，也不要让运维以为配上了而实际没生效。
func TestModelHeaderTimeoutNormalize(t *testing.T) {
	c, err := ParseConfig([]byte(`{
		"upstream": {
			"model_header_timeout_seconds": {
				"  GLM-5.3  ": 300,
				"cn:DeepSeek-V4.1-Flash": 600
			}
		}
	}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := c.Upstream.ModelHeaderTimeoutSeconds["glm-5.3"]; got != 300 {
		t.Errorf("键未归一: %v", c.Upstream.ModelHeaderTimeoutSeconds)
	}
	if got := c.Upstream.ModelHeaderTimeoutSeconds["cn:deepseek-v4.1-flash"]; got != 600 {
		t.Errorf("带域前缀的键未归一: %v", c.Upstream.ModelHeaderTimeoutSeconds)
	}

	d := c.ModelHeaderTimeoutDurations()
	if d["glm-5.3"] != 300*time.Second {
		t.Errorf("durations 转换错误: %v", d)
	}
}

// TestModelHeaderTimeoutRejects 非法值必须报错，而不是静默忽略。
func TestModelHeaderTimeoutRejects(t *testing.T) {
	bad := []string{
		`{"upstream":{"model_header_timeout_seconds":{"glm-5.3":0}}}`,
		`{"upstream":{"model_header_timeout_seconds":{"glm-5.3":-1}}}`,
		`{"upstream":{"model_header_timeout_seconds":{"glm-5.3":3601}}}`,
		`{"upstream":{"model_header_timeout_seconds":{"   ":300}}}`,
	}
	for _, raw := range bad {
		if _, err := ParseConfig([]byte(raw)); err == nil {
			t.Errorf("应拒绝: %s", raw)
		}
	}
}

// TestModelHeaderTimeoutAbsentIsNoop 不配这个键时行为必须与改动前完全一致。
func TestModelHeaderTimeoutAbsentIsNoop(t *testing.T) {
	c, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(c.Upstream.ModelHeaderTimeoutSeconds) != 0 {
		t.Errorf("缺省应为空表: %v", c.Upstream.ModelHeaderTimeoutSeconds)
	}
	if d := c.ModelHeaderTimeoutDurations(); d != nil {
		t.Errorf("缺省应返回 nil（全部回落 header_timeout_seconds），got %v", d)
	}
}
