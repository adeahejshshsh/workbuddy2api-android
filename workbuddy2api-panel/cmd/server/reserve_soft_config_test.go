// 保留积分软线（pool.reserve_credits_soft）：默认 0（关闭，零回归）/ 文件覆盖 /
// 负值钳 0。语义与接线由 internal/pool/reserve_soft_test.go 钉住，这里只管配置面。
package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReserveCreditsSoftDefault 键缺席 → 默认 0：新老会话都按硬线判，旧行为不变。
func TestReserveCreditsSoftDefault(t *testing.T) {
	c := Default()
	if err := c.normalize(); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if c.Pool.ReserveCreditsSoft != 0 {
		t.Errorf("reserve_credits_soft=%d want 0 (default off)", c.Pool.ReserveCreditsSoft)
	}
}

// TestReserveCreditsSoftParsedFromFile 显式配置覆盖默认。
func TestReserveCreditsSoftParsedFromFile(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "c.json")
	os.WriteFile(fp, []byte(`{"pool":{"reserve_credits_soft":200}}`), 0o600)
	c, err := Load(fp)
	if err != nil {
		t.Fatal(err)
	}
	if c.Pool.ReserveCreditsSoft != 200 {
		t.Errorf("reserve_credits_soft=%d want 200", c.Pool.ReserveCreditsSoft)
	}
}

// TestReserveCreditsSoftNegativeClamped 负值钳 0（= 关闭），不炸启动：软线配错只是
// 退回旧行为，比拒绝启动好。
func TestReserveCreditsSoftNegativeClamped(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "c.json")
	os.WriteFile(fp, []byte(`{"pool":{"reserve_credits_soft":-5}}`), 0o600)
	c, err := Load(fp)
	if err != nil {
		t.Fatal(err)
	}
	if c.Pool.ReserveCreditsSoft != 0 {
		t.Errorf("reserve_credits_soft=%d want 0 (negative clamped)", c.Pool.ReserveCreditsSoft)
	}
}
