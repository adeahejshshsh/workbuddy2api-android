package quotascan

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 第④项的核心契约：
//   1. 重启不清进度（next_due 原样保留）
//   2. 到期的才返回，按 next_due 排序，受 batch 限制
//   3. 被阻塞的线要推进 next_due，不能每轮都被取出来判一次
//   4. 只有额度满才缩短到「重置 + 1 分钟」；transient 走退避，绝不写冷却

func newRec(t *testing.T) (*Recorder, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "quota_scan.json")
	r := Open(path)
	if r == nil {
		t.Fatal("Open 返回 nil")
	}
	t.Cleanup(func() { r.Close() })
	return r, path
}

// fixedClock 让所有测试的时间可控。
func fixedClock(r *Recorder, ts time.Time) {
	r.mu.Lock()
	r.clock = func() time.Time { return ts }
	r.mu.Unlock()
}

func TestOpenEmptyPathIsNil(t *testing.T) {
	if Open("") != nil {
		t.Fatal("空路径应返回 nil（功能关闭）")
	}
	// nil 接收者必须安全：所有方法都不能 panic。
	var r *Recorder
	r.SetParams(time.Hour, 4, 3)
	r.Close()
	if got := r.Due(nil); got != nil {
		t.Fatal("nil Recorder 的 Due 应返回 nil")
	}
	r.Record("u", "m", ResultOK, "", time.Time{})
}

func TestSeedAddsOnlyNewAndSpreads(t *testing.T) {
	r, _ := newRec(t)
	now := time.Now()
	fixedClock(r, now)

	targets := []Row{
		{UID: "u1", Model: "m1"},
		{UID: "u1", Model: "m2"},
		{UID: "u2", Model: "m1"},
	}
	if n := r.Seed(targets); n != 3 {
		t.Fatalf("首次 Seed 应加 3 条, got %d", n)
	}
	// 重复 Seed 不新增。
	if n := r.Seed(targets); n != 0 {
		t.Fatalf("重复 Seed 不应新增, got %d", n)
	}
	// 新目标的首次 due 必须落在 spreadWindow 内且不在「现在」——
	// 否则启动瞬间会把所有线一次性打向上游。
	for _, row := range r.Snapshot() {
		d := row.NextDue.Sub(now)
		if d < 0 || d > spreadWindow {
			t.Fatalf("%s/%s 首次 due 越界: %v", row.UID, row.Model, d)
		}
	}
}

func TestRestartKeepsProgress(t *testing.T) {
	r, path := newRec(t)
	now := time.Now()
	fixedClock(r, now)
	r.Seed([]Row{{UID: "u1", Model: "m1"}})
	r.mu.Lock()
	r.rows[key("u1", "m1")].NextDue = now.Add(time.Hour)
	r.rows[key("u1", "m1")].Fails = 2
	r.dirty = true
	r.mu.Unlock()
	r.flush()
	r.Close()

	r2 := Open(path)
	defer r2.Close()
	rows := r2.Snapshot()
	if len(rows) != 1 {
		t.Fatalf("重启后应有 1 条, got %d", len(rows))
	}
	if !rows[0].NextDue.Equal(now.Add(time.Hour).Truncate(time.Second)) &&
		rows[0].NextDue.Sub(now.Add(time.Hour)) > time.Second {
		t.Fatalf("next_due 未保留: %v", rows[0].NextDue)
	}
	if rows[0].Fails != 2 {
		t.Fatalf("fails 未保留: %d", rows[0].Fails)
	}
}

func TestDueFiltersAndLimits(t *testing.T) {
	r, _ := newRec(t)
	now := time.Now()
	fixedClock(r, now)
	r.SetParams(6*time.Hour, 2, 3)
	r.Seed([]Row{{UID: "u1", Model: "m1"}, {UID: "u1", Model: "m2"}, {UID: "u2", Model: "m1"}})
	// 全部置为已到期。
	r.mu.Lock()
	for _, row := range r.rows {
		row.NextDue = now.Add(-time.Minute)
	}
	r.mu.Unlock()

	got := r.Due(nil)
	if len(got) != 2 {
		t.Fatalf("batch=2 应只返 2 条, got %d", len(got))
	}
}

func TestDueAdvancesBlocked(t *testing.T) {
	r, _ := newRec(t)
	now := time.Now()
	fixedClock(r, now)
	r.Seed([]Row{{UID: "u1", Model: "m1"}})
	r.mu.Lock()
	r.rows[key("u1", "m1")].NextDue = now.Add(-time.Minute)
	r.mu.Unlock()

	if got := r.Due(func(uid, model string) bool { return true }); len(got) != 0 {
		t.Fatalf("被阻塞的线不应返回, got %d", len(got))
	}
	// 推进后的 next_due 必须离开「现在」，否则下一轮又会被取出来。
	r.mu.Lock()
	due := r.rows[key("u1", "m1")].NextDue
	r.mu.Unlock()
	if !due.After(now) {
		t.Fatalf("阻塞后应推进 next_due, got %v", due)
	}
}

func TestRecordQuotaUsesResetAt(t *testing.T) {
	r, _ := newRec(t)
	now := time.Now()
	fixedClock(r, now)
	r.Seed([]Row{{UID: "u1", Model: "m1"}})
	reset := now.Add(3 * time.Hour)
	r.Record("u1", "m1", ResultQuota, "6004", reset)

	row := r.Snapshot()[0]
	// 额度满：等到重置后 1 分钟，而不是一个完整周期（否则会白等 6 小时）。
	want := reset.Add(time.Minute)
	if row.NextDue.Sub(want).Abs() > time.Second {
		t.Fatalf("额度满后 due 应为 reset+1m, got %v (want %v)", row.NextDue, want)
	}
	if !row.LastResetAt.Equal(reset) {
		t.Fatalf("LastResetAt 未记录: %v", row.LastResetAt)
	}
}

func TestRecordTransientBacksOffWithoutQuota(t *testing.T) {
	r, _ := newRec(t)
	now := time.Now()
	fixedClock(r, now)
	r.Seed([]Row{{UID: "u1", Model: "m1"}})
	r.Record("u1", "m1", ResultTransient, "network", time.Time{})

	row := r.Snapshot()[0]
	if !row.LastResetAt.IsZero() {
		t.Fatal("transient 不该写 LastResetAt")
	}
	if row.Fails != 1 {
		t.Fatalf("fails 应为 1, got %d", row.Fails)
	}
	if d := row.NextDue.Sub(now); d <= 0 || d > 10*time.Minute {
		t.Fatalf("首次 transient 退避应在 10 分钟内, got %v", d)
	}

	// 连续失败到 maxFails 后推到一整个周期。
	for i := 0; i < 3; i++ {
		r.Record("u1", "m1", ResultTransient, "network", time.Time{})
	}
	row = r.Snapshot()[0]
	if d := row.NextDue.Sub(now); d < 5*time.Hour {
		t.Fatalf("连续失败后应推到一整个周期, got %v", d)
	}
}

func TestRecordOKResetsFails(t *testing.T) {
	r, _ := newRec(t)
	now := time.Now()
	fixedClock(r, now)
	r.Seed([]Row{{UID: "u1", Model: "m1"}})
	r.Record("u1", "m1", ResultTransient, "network", time.Time{})
	r.Record("u1", "m1", ResultOK, "", time.Time{})
	row := r.Snapshot()[0]
	if row.Fails != 0 {
		t.Fatalf("成功后 fails 应归零, got %d", row.Fails)
	}
	if !row.LastOK.Equal(now) {
		t.Fatalf("LastOK 未记录")
	}
}

func TestDropAndDropUID(t *testing.T) {
	r, _ := newRec(t)
	r.Seed([]Row{{UID: "u1", Model: "m1"}, {UID: "u1", Model: "m2"}, {UID: "u2", Model: "m1"}})
	r.Drop("u1", "m1")
	if n := len(r.Snapshot()); n != 2 {
		t.Fatalf("Drop 后应剩 2 条, got %d", n)
	}
	r.DropUID("u1")
	rows := r.Snapshot()
	if len(rows) != 1 || rows[0].UID != "u2" {
		t.Fatalf("DropUID 后应只剩 u2, got %+v", rows)
	}
}

func TestSetParamsClamps(t *testing.T) {
	r, _ := newRec(t)
	r.SetParams(time.Second, 0, 0) // 全非法
	if r.Interval() != defaultInterval {
		t.Fatalf("非法周期应回落默认, got %v", r.Interval())
	}
	r.SetParams(3*time.Hour, 5, 2)
	if r.Interval() != 3*time.Hour {
		t.Fatalf("合法周期应生效, got %v", r.Interval())
	}
}

func TestBrokenFileStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "quota_scan.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := Open(path) // 不应 panic、不应返回 nil
	defer r.Close()
	if n := len(r.Snapshot()); n != 0 {
		t.Fatalf("坏文件应从空开始, got %d", n)
	}
}
