// taskhist 账号每日任务的结构化历史（一行一次真实尝试）。
//
// 为什么单独一个包：签到/每日活跃/猫猫旅行/成长任务/清扫的结果过去只留在滚动
// 日志里——重启即散，而且和 token 保活、余额刷新混在同一条流里，回答不了
// 「这个号昨天到底签成没有」。这里落一份独立的结构化历史。
//
// 三个设计约束（写错了会很难查）：
//
//  1. 写进去的是**运维元数据**，不是凭证：时间/uid/昵称/域/任务/触发来源/
//     结果/一句截断并脱敏的说明。token、cookie、原始请求体既不落盘也不出现在
//     读取结果里。
//  2. 记录失败**绝不能**拖垮签到主流程：写盘错误只置 Store.err，由面板读取
//     端点带出去。
//  3. 只记**真实尝试**。门控跳过（禁用/无 refresh token/企业号/活动未开）和
//     纯读轮询不入表——否则一天几十轮巡检会把历史冲成一堆噪音，真正要回答的
//     问题（昨天签成没有）反而看不出来。
package taskhist

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 任务名固定枚举。写、读、前端三处是同一套协议，改这里必须三处同改，
// 否则面板过滤会静默筛出空结果。
const (
	TaskCheckin  = "checkin"  // 签到（国内 daily-checkin / 国际 claimDailyCheckin）
	TaskActivity = "activity" // 每日活跃
	TaskTravel   = "travel"   // 猫猫旅行
	TaskTask     = "task"     // 成长任务（任务中心）
	TaskSweep    = "sweep"    // 任务清扫（领奖结算）
)

// 触发来源。认不出来的值归一成 TriggerUnknown —— 记历史不该因为一个标签
// 写错就丢掉一次真实尝试。
const (
	TriggerSchedule   = "schedule"
	TriggerManual     = "manual"
	TriggerStartup    = "startup"
	TriggerRetry      = "retry"
	TriggerAccountAdd = "account_add"
	TriggerUnknown    = "unknown"
)

// 结果状态。
const (
	StatusOK      = "ok"
	StatusAlready = "already" // 上游幂等：今天已经签过
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

const (
	filePrefix = "task-history-"
	fileSuffix = ".jsonl"

	DefaultDays     = 30
	DefaultMaxLines = 50000

	// 一行只该是一句人能读的原因。
	maxNote = 200

	dayLayout = "2006-01-02"
)

// Entry 一行历史。字段名是面板 API 的协议，勿随意改。
type Entry struct {
	Time     string `json:"ts"`
	UID      string `json:"uid"`
	Nickname string `json:"nickname,omitempty"`
	Realm    string `json:"realm,omitempty"`
	Task     string `json:"task"`
	Trigger  string `json:"trigger,omitempty"`
	OK       bool   `json:"ok"`
	Status   string `json:"status,omitempty"`
	Note     string `json:"note,omitempty"`
}

// Filter 读取过滤条件。零值 = 不限（Day 除外：空 = 今天）。
type Filter struct {
	UID   string
	Task  string
	Day   string // YYYY-MM-DD；空 = 今天
	Limit int
}

// Store 历史文件写入器。必须经 Open 构造；nil 接收者对所有方法安全，
// 这样调用点不必到处判空（配置关掉时就是 nil）。
type Store struct {
	mu   sync.Mutex
	dir  string
	days int
	max  int

	// curDay/curFile 当前打开的日文件（懒创建：一天只有几条记录时不必空建文件）。
	curDay  string
	curFile *os.File
	w       *bufio.Writer

	// seen 是 RecordOnce 的去重表（key = uid|task|day），只保留当天。
	seenDay string
	seen    map[string]bool

	// lastCompact 上次整理时刻。挂结构上而不是包级变量：同进程可能有多个
	// Store（测试里尤其常见），包级会互相污染。零值 = 从未整理。
	lastCompact time.Time
	// lastCompactDay 上次整理的日期（同一份文件不重复压）。
	lastCompactDay string

	err error
}

// Open 打开历史目录并清理超期文件。dir 为空时返回 nil（= 整体关闭记录）。
func Open(dir string, days, maxLines int) *Store {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	if days <= 0 {
		days = DefaultDays
	}
	if maxLines <= 0 {
		maxLines = DefaultMaxLines
	}
	s := &Store{dir: dir, days: days, max: maxLines, seen: map[string]bool{}}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.err = fmt.Errorf("taskhist: 建目录: %w", err)
		return s
	}
	s.pruneOldLocked(time.Now())
	return s
}

// Err 返回首次写盘错误（供面板展示；一旦出错不再覆盖，保留最早的原因）。
func (s *Store) Err() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Store) fail(err error) {
	if s.err == nil && err != nil {
		s.err = err
	}
}

// Record 追加一行。返回的错误只用于测试/日志，调用方忽略也不影响主流程。
func (s *Store) Record(e Entry) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recordLocked(e, time.Now())
}

// RecordOnce 同一 (uid, task, 当天) 只写一行，用于「一天一次」的事实
// （例如国际版活动未开启）：每轮巡检都写会把历史冲成噪音。
func (s *Store) RecordOnce(e Entry) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	day := now.Format(dayLayout)
	if s.seenDay != day {
		s.seenDay = day
		s.seen = map[string]bool{}
	}
	key := e.UID + "|" + e.Task + "|" + day
	if s.seen[key] {
		return nil
	}
	s.seen[key] = true
	return s.recordLocked(e, now)
}

func (s *Store) recordLocked(e Entry, now time.Time) error {
	day := now.Format(dayLayout)
	if e.UID == "" || e.Task == "" {
		return nil // 缺主键的行对排查无用，不写
	}
	if e.Time == "" {
		e.Time = now.Format(time.RFC3339)
	}
	e.Note = SanitizeNote(e.Note)
	if err := s.rotateLocked(day); err != nil {
		s.fail(err)
		return err
	}
	b, err := json.Marshal(e)
	if err != nil {
		s.fail(err)
		return err
	}
	if _, err := s.w.Write(append(b, '\n')); err != nil {
		s.fail(err)
		return err
	}
	if err := s.w.Flush(); err != nil {
		s.fail(err)
		return err
	}
	return nil
}

// rotateLocked 确保当前打开的是 day 对应的文件。跨天时关旧开新并触发一次整理。
func (s *Store) rotateLocked(day string) error {
	if s.curDay == day && s.curFile != nil {
		return nil
	}
	// ★顺序很重要：先记下要离开的那一天，整理**它**，再开新文件。
	// 反过来（先开新再整理）压的一定是刚建的空文件，真正超限的那份永远削不到。
	prev := s.curDay
	s.closeFileLocked()
	if prev != "" && prev != day {
		s.compactDay(prev)
	}
	f, err := os.OpenFile(s.pathFor(day), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("taskhist: 打开日文件: %w", err)
	}
	s.curDay = day
	s.curFile = f
	s.w = bufio.NewWriter(f)
	return nil
}

func (s *Store) pathFor(day string) string {
	return filepath.Join(s.dir, filePrefix+day+fileSuffix)
}

func (s *Store) closeFileLocked() {
	if s.w != nil {
		_ = s.w.Flush()
	}
	if s.curFile != nil {
		_ = s.curFile.Close()
	}
	s.curFile, s.w, s.curDay = nil, nil, ""
}

// Close 关闭当前文件（进程退出前调用；不调用也能靠 OS 回收，flush 会丢最后几行）。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeFileLocked()
	return s.err
}

// pruneOldLocked 删掉超过保留天数的日文件。
func (s *Store) pruneOldLocked(now time.Time) {
	cutoff := now.AddDate(0, 0, -s.days).Format(dayLayout)
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		s.fail(fmt.Errorf("taskhist: 读目录: %w", err))
		return
	}
	for _, de := range ents {
		name := de.Name()
		if de.IsDir() || !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, fileSuffix) {
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(name, filePrefix), fileSuffix)
		if day < cutoff { // YYYY-MM-DD 字典序即时间序
			_ = os.Remove(filepath.Join(s.dir, name))
		}
	}
}

// compactDay 把指定日文件压到 max 行以内（保留最新的 max 行）。
//
// 为什么按「日期」而不是「当前时间」：整理发生在跨天那一刻，要削的是**刚离开
// 的那一天**，此时 s.curDay 已经（或即将）是新的一天。用 now 去取路径必然压错文件。
//
// 错误只记不抛：整理失败不该影响写入。
func (s *Store) compactDay(day string) {
	if s.max <= 0 || day == "" {
		return
	}
	// 同一份文件每小时最多整理一次：跨天只有一个入口，但显式限流让「频繁换日」
	// （时钟回拨、测试快进）不会变成反复全量读。
	if s.lastCompactDay == day && !s.lastCompact.IsZero() && time.Since(s.lastCompact) < time.Hour {
		return
	}
	s.lastCompactDay = day
	s.lastCompact = time.Now()

	path := s.pathFor(day)
	lines, err := readLines(path, s.max)
	if err != nil {
		s.fail(err)
		return
	}
	if len(lines) < s.max {
		return
	}
	wasOpen := s.curDay == day && s.curFile != nil
	if wasOpen {
		s.closeFileLocked()
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		s.fail(err)
		return
	}
	bw := bufio.NewWriter(f)
	for _, ln := range lines {
		if _, err := bw.WriteString(ln + "\n"); err != nil {
			_ = f.Close()
			s.fail(err)
			return
		}
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		s.fail(err)
		return
	}
	if err := f.Close(); err != nil {
		s.fail(err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		s.fail(fmt.Errorf("taskhist: 整理重命名: %w", err))
		return
	}
	if wasOpen {
		// ★重命名后旧句柄指向已消失的 inode：必须重新打开，否则后续写入落进
		// 孤儿文件——Close 时 flush 还会失败，等于悄悄丢数据。
		nf, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			s.fail(fmt.Errorf("taskhist: 整理后重开: %w", err))
			return
		}
		s.curFile, s.w = nf, bufio.NewWriter(nf)
	}
}

// readLines 读取文件最后 max 行（max<=0 表示全读）。
func readLines(path string, max int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		out = append(out, sc.Text())
		if max > 0 && len(out) > max*2 {
			out = out[len(out)-max:]
		}
	}
	if err := sc.Err(); err != nil && err != io.EOF {
		return out, err
	}
	if max > 0 && len(out) > max {
		out = out[len(out)-max:]
	}
	return out, nil
}

// Read 读取历史，按时间倒序返回。Day 为空取今天；Limit<=0 用 200（上限 1000）。
func (s *Store) Read(f Filter) ([]Entry, error) {
	if s == nil {
		return nil, nil
	}
	day := strings.TrimSpace(f.Day)
	if day == "" {
		day = time.Now().Format(dayLayout)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	lines, err := readLines(s.pathFor(day), 0)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var e Entry
		// 坏行跳过：文件可能被手工编辑或由旧版本写入，一行坏不该让整个读取失败。
		if err := json.Unmarshal([]byte(ln), &e); err != nil {
			continue
		}
		if f.UID != "" && e.UID != f.UID {
			continue
		}
		if f.Task != "" && e.Task != f.Task {
			continue
		}
		out = append(out, e)
	}
	// 文件是追加序（旧→新），面板要新的在上。
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time > out[j].Time })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// 上游错误正文是自由文本，401/403 里回显 Authorization 是常见现象。这是
// 「截断 + 已知形态打码」，不是通用清洗——能落盘的只该是一句人能读的原因。
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`),
	regexp.MustCompile(`(?i)\b(?:access[_-]?token|refresh[_-]?token|api[_-]?key|apikey|authorization|cookie|set-cookie|password|secret|token)\b\s*[:=]\s*\S+`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}\b`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`),
	regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`),
	regexp.MustCompile(`\b[A-Za-z0-9+/]{40,}={0,2}\b`),
}

const redacted = "[redacted]"

// SanitizeNote 把上游原文压成一行安全的短说明。
//
// 三条都要做，缺一条就会漏：
//   - 压空白：note 是一行，换行会把 JSONL 读侧的行切分搞乱；
//   - 打码：401 正文带 Authorization 很常见；
//   - 按 rune 截断：按 byte 截会切出半个 UTF-8 序列，前端显示成乱码方块。
func SanitizeNote(text string) string {
	line := strings.Join(strings.Fields(text), " ")
	for _, re := range secretPatterns {
		line = re.ReplaceAllString(line, redacted)
	}
	if utf8.RuneCountInString(line) <= maxNote {
		return line
	}
	r := []rune(line)
	return string(r[:maxNote]) + "…"
}
