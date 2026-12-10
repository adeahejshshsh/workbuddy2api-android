package taskhist

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
	"time"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s := Open(dir, 30, 1000)
	if s == nil {
		t.Fatal("Open 应返回非 nil")
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func TestRecordWritesOneLine(t *testing.T) {
	s, dir := openTemp(t)
	err := s.Record(Entry{UID: "u1", Task: TaskCheckin, Trigger: TriggerManual, OK: true, Status: StatusOK})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	day := time.Now().Format(dayLayout)
	b, err := os.ReadFile(filepath.Join(dir, filePrefix+day+fileSuffix))
	if err != nil {
		t.Fatalf("读日文件: %v", err)
	}
	if n := strings.Count(string(b), "\n"); n != 1 {
		t.Fatalf("应写一行, got %d 行", n)
	}
	if !strings.Contains(string(b), `"uid":"u1"`) {
		t.Fatalf("缺 uid 字段: %s", b)
	}
}

// TestRecordSkipsMissingKeys 缺主键的行对排查无用，不该落盘。
func TestRecordSkipsMissingKeys(t *testing.T) {
	s, dir := openTemp(t)
	_ = s.Record(Entry{Task: TaskCheckin}) // 无 uid
	_ = s.Record(Entry{UID: "u1"})         // 无 task
	day := time.Now().Format(dayLayout)
	if _, err := os.Stat(filepath.Join(dir, filePrefix+day+fileSuffix)); !os.IsNotExist(err) {
		t.Fatalf("不该建文件")
	}
}

// TestRecordOnceSameDay 同一天只一行（防「每轮巡检都写」把历史冲成噪音）。
func TestRecordOnceSameDay(t *testing.T) {
	s, _ := openTemp(t)
	e := Entry{UID: "u1", Task: TaskActivity, Status: StatusSkipped}
	for i := 0; i < 5; i++ {
		_ = s.RecordOnce(e)
	}
	got, err := s.Read(Filter{UID: "u1"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("RecordOnce 同一天应只一行, got %d", len(got))
	}
}

// TestReadFilterByTask 按任务过滤。
func TestReadFilterByTask(t *testing.T) {
	s, _ := openTemp(t)
	_ = s.Record(Entry{UID: "u1", Task: TaskCheckin})
	_ = s.Record(Entry{UID: "u1", Task: TaskTravel})
	_ = s.Record(Entry{UID: "u2", Task: TaskCheckin})

	got, _ := s.Read(Filter{UID: "u1", Task: TaskCheckin})
	if len(got) != 1 || got[0].Task != TaskCheckin || got[0].UID != "u1" {
		t.Fatalf("uid+task 过滤失败: %+v", got)
	}
	all, _ := s.Read(Filter{})
	if len(all) != 3 {
		t.Fatalf("不限应返 3 行, got %d", len(all))
	}
}

// TestReadNewestFirst 面板要新的在上。
func TestReadNewestFirst(t *testing.T) {
	s, _ := openTemp(t)
	_ = s.Record(Entry{UID: "u1", Task: TaskCheckin, Time: "2026-12-04T10:00:00+08:00"})
	_ = s.Record(Entry{UID: "u1", Task: TaskCheckin, Time: "2026-12-04T18:00:00+08:00"})
	got, _ := s.Read(Filter{UID: "u1"})
	if len(got) != 2 || got[0].Time < got[1].Time {
		t.Fatalf("应按时间倒序: %+v", got)
	}
}

// TestReadSkipBadLines 坏行（手工编辑/旧版本写的）不该让整个读取失败。
func TestReadSkipBadLines(t *testing.T) {
	s, dir := openTemp(t)
	_ = s.Record(Entry{UID: "u1", Task: TaskCheckin})
	day := time.Now().Format(dayLayout)
	f, _ := os.OpenFile(filepath.Join(dir, filePrefix+day+fileSuffix), os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString("{not json}\n")
	_ = f.Close()

	got, err := s.Read(Filter{UID: "u1"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("坏行应跳过, got %d 行", len(got))
	}
}

// TestPruneOldFiles 超期日文件在启动时删除。
func TestPruneOldFiles(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().AddDate(0, 0, -40).Format(dayLayout)
	oldPath := filepath.Join(dir, filePrefix+old+fileSuffix)
	if err := os.WriteFile(oldPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := Open(dir, 30, 1000)
	if s == nil {
		t.Fatal("Open nil")
	}
	defer s.Close()
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("40 天前的文件应被删")
	}
}

// TestCompactKeepsNewest 行数超限时只保留最新的 max 行。
func TestCompactKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, 30, 5)
	if s == nil {
		t.Fatal("Open nil")
	}
	defer s.Close()
	for i := 0; i < 20; i++ {
		_ = s.Record(Entry{UID: "u", Task: TaskCheckin, Note: string(rune('a' + i))})
	}
	s.mu.Lock()
	s.compactDay(time.Now().Format(dayLayout))
	s.mu.Unlock()

	lines, err := readLines(s.pathFor(time.Now().Format(dayLayout)), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 5 {
		t.Fatalf("应压到 5 行, got %d", len(lines))
	}
}

// TestConcurrentRecord 并发写不丢行。
func TestConcurrentRecord(t *testing.T) {
	s, _ := openTemp(t)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = s.Record(Entry{UID: "u", Task: TaskCheckin, Note: "n"})
		}(i)
	}
	wg.Wait()
	got, _ := s.Read(Filter{UID: "u", Limit: 1000})
	if len(got) != 50 {
		t.Fatalf("并发写应 50 行, got %d", len(got))
	}
}

// TestNilStoreIsSafe 配置关掉时 Store 为 nil，所有方法必须安全。
func TestNilStoreIsSafe(t *testing.T) {
	var s *Store
	if err := s.Record(Entry{UID: "u", Task: TaskCheckin}); err != nil {
		t.Fatalf("nil Record 应返 nil, got %v", err)
	}
	if err := s.RecordOnce(Entry{UID: "u", Task: TaskCheckin}); err != nil {
		t.Fatalf("nil RecordOnce 应返 nil, got %v", err)
	}
	if err := s.Err(); err != nil {
		t.Fatalf("nil Err 应返 nil, got %v", err)
	}
	if got, err := s.Read(Filter{}); got != nil || err != nil {
		t.Fatalf("nil Read 应返 nil,nil: %v %v", got, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("nil Close 应返 nil, got %v", err)
	}
}

func TestSanitizeNote(t *testing.T) {
	cases := []struct{ in, wantSub, wantNot string }{
		{"Authorization: Bearer abcdefghijklmnop", redacted, "abcdefghijklmnop"},
		{"token=sk-123456789012345", redacted, "sk-123456789012345"},
		{"access_token: xyz", redacted, "xyz"},
		{"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abcd", redacted, "eyJhbGciOiJIUzI1NiJ9"},
		{"普通错误：上游 503", "上游 503", ""},
	}
	for _, c := range cases {
		got := SanitizeNote(c.in)
		if c.wantSub != "" && !strings.Contains(got, c.wantSub) {
			t.Errorf("SanitizeNote(%q)=%q 应含 %q", c.in, got, c.wantSub)
		}
		if c.wantNot != "" && strings.Contains(got, c.wantNot) {
			t.Errorf("SanitizeNote(%q)=%q 不该含 %q", c.in, got, c.wantNot)
		}
	}
}

// TestSanitizeNoteCutsOnRune 按 rune 截断：按 byte 截会切出半个 UTF-8。
func TestSanitizeNoteCutsOnRune(t *testing.T) {
	got := SanitizeNote(strings.Repeat("中", 500))
	if !utf8.ValidString(got) {
		t.Fatal("截断后必须是合法 UTF-8")
	}
	if n := len([]rune(got)); n > maxNote+1 {
		t.Fatalf("应截到 %d rune 内, got %d", maxNote+1, n)
	}
}

// TestSanitizeNoteCollapsesNewlines JSONL 一行一条，换行必须压掉。
func TestSanitizeNoteCollapsesNewlines(t *testing.T) {
	got := SanitizeNote("a\nb\r\nc")
	if strings.ContainsAny(got, "\r\n") {
		t.Fatalf("不该保留换行: %q", got)
	}
}
