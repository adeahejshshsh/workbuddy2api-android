package taskhist

import (
	"os"
	"testing"
	"time"
)

// TestCompactTargetsPreviousDay 跨天整理必须压**刚离开的那一天**，不是刚建的新文件。
//
// 这是 codex 复审 P0-2 的回归：旧实现先打开新一天的文件再整理，
// compact 里用 now 取路径 → 压的永远是空的新文件，超限旧文件永不收敛。
func TestCompactTargetsPreviousDay(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, 30, 3)
	if s == nil {
		t.Fatal("Open nil")
	}
	defer s.Close()

	// 手工造一份「昨天」的 10 行文件，并把 Store 的游标指到昨天。
	yesterday := "2026-12-03"
	for i := 0; i < 10; i++ {
		_ = s.Record(Entry{
			Time: "2026-12-03T10:00:00+08:00", UID: "u", Task: TaskCheckin,
			Status: StatusOK, OK: true,
		})
	}
	// 直接把当前文件改名为昨天那份（模拟跨天前的状态）。
	s.mu.Lock()
	s.closeFileLocked()
	_ = os.Rename(s.pathFor(time.Now().Format(dayLayout)), s.pathFor(yesterday))
	s.curDay = yesterday
	s.mu.Unlock()

	// 跨天：写一行今天的，触发 rotateLocked → compactDay(yesterday)。
	_ = s.Record(Entry{UID: "u", Task: TaskCheckin, Status: StatusOK, OK: true})

	old, err := readLines(s.pathFor(yesterday), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 3 {
		t.Fatalf("昨天的文件应被压到 3 行, got %d", len(old))
	}
	today, err := readLines(s.pathFor(time.Now().Format(dayLayout)), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(today) != 1 {
		t.Fatalf("今天的文件应保留刚写的 1 行, got %d", len(today))
	}
	// 压完必须还能继续写（重命名后旧句柄失效，得重开）。
	if err := s.Record(Entry{UID: "u", Task: TaskCheckin, Status: StatusOK, OK: true}); err != nil {
		t.Fatalf("整理后应还能写入: %v", err)
	}
	if got, _ := s.Read(Filter{Limit: 10}); len(got) == 0 {
		t.Fatal("整理后应能读回记录")
	}
}
