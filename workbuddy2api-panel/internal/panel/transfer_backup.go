package panel

// 账号搬运的批次备份与整批回滚（上游 #362 的备份部分）。
//
// 动机：导入是**不可逆**的批量覆盖。导错一份旧文件、或勾错了号，此前只能逐个重新登录。
// 现在每次导入前先把要动的凭据原件留一份快照，导错了能整批还原。
//
// 三条设计约束：
//   - **先备份再写盘**：备份失败就整批中止（宁可不导，也不留「写了一半又没有原件」）；
//   - 备份目录与 auth_dir 同级（`account-transfer-backups/`），LoadDir 只扫顶层 *.json，
//     不会把子目录当账号；auth_dir 是相对路径或挂在根上时退回 auth_dir 内的隐藏目录；
//   - 清单只记 basename 与运行态标签，绝不把 token 写进清单本身（token 在 .bin 里，
//     权限 0600）。

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/cst"
	"github.com/linguo2625469/workbuddy2api-panel/internal/safefile"
)

// transferBackupListMax 列表最多回多少条（面板只展示最近几批）。
const transferBackupListMax = 50

// transferBackupIDRe 批次 id 格式：<20060102-150405>-<8 hex>。拼路径前必判，
// 防目录穿越（正则只是第一道，拼接前仍按 basename 判定）。
var transferBackupIDRe = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

type transferBackupManifest struct {
	SchemaVersion int                   `json:"schema_version"`
	ID            string                `json:"id"`
	CreatedAt     string                `json:"created_at"`
	Operation     string                `json:"operation"`
	RolledBack    bool                  `json:"rolled_back,omitempty"`
	RolledBackAt  string                `json:"rolled_back_at,omitempty"`
	Entries       []transferBackupEntry `json:"entries"`
}

type transferBackupEntry struct {
	UID     string `json:"uid"`
	File    string `json:"file"` // 只有 basename，回滚时与 AuthDir 拼接
	Existed bool   `json:"existed"`
	Backup  string `json:"backup,omitempty"` // 备份目录内的 .bin 名
	// 运行态快照：回滚时按这份还原（空 = 当时就是空，要写回）。
	HadState       bool   `json:"had_state,omitempty"`
	Paused         bool   `json:"paused,omitempty"`
	Disabled       bool   `json:"disabled,omitempty"`
	DisabledReason string `json:"disabled_reason,omitempty"`
	Group          string `json:"group,omitempty"`
	Remark         string `json:"remark,omitempty"`
}

// transferBackupItem 拍快照时的入参（写盘前的账号状态）。
type transferBackupItem struct {
	UID            string
	File           string
	HadState       bool
	Paused         bool
	Disabled       bool
	DisabledReason string
	Group          string
	Remark         string
}

// transferBackupRoot 备份根目录：默认与 auth_dir 同级；auth_dir 是相对路径（parent="."）
// 或直接挂在根上（parent="/"）时，同级目录会落到工作目录 / 根目录，退回 auth_dir 内的
// 隐藏目录。LoadDir 只扫顶层 *.json，不会把子目录当账号。
func (p *Panel) transferBackupRoot() string {
	dir := filepath.Clean(p.cfg.AuthDir)
	parent := filepath.Dir(dir)
	if dir == "" || dir == "." || dir == string(filepath.Separator) || parent == "." || parent == dir || parent == string(filepath.Separator) {
		return filepath.Join(dir, ".transfer-backups")
	}
	return filepath.Join(parent, "account-transfer-backups")
}

// transferBackupItemFor 拍一份写盘前的账号快照：文件只管 basename，运行态从池里取
// （池里没有 = 这是本次新建的号，回滚时删除）。
func (p *Panel) transferBackupItemFor(ia importAcct) transferBackupItem {
	it := transferBackupItem{UID: ia.uid, File: filepath.Base(ia.a.FilePath)}
	if p.cfg.Pool != nil {
		if st, ok := p.cfg.Pool.Status(ia.uid); ok {
			it.HadState = true
			it.Paused = st.Paused
			it.Disabled = st.Disabled
			it.DisabledReason = st.DisabledReason
			it.Group = st.Group
			it.Remark = st.Remark
		}
	}
	return it
}

// createTransferBackup 在建任何备份文件前不写账号；中途失败删掉半成品目录并返回错误，
// 调用方据此中止整次导入。
func (p *Panel) createTransferBackup(op string, items []transferBackupItem) (*transferBackupManifest, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("没有需要备份的账号")
	}
	root := p.transferBackupRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	id := cst.Now().Format("20060102-150405") + "-" + hex.EncodeToString(rnd[:])
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	m := &transferBackupManifest{
		SchemaVersion: 1, ID: id, CreatedAt: cst.Now().Format(time.RFC3339), Operation: op,
	}
	for i, it := range items {
		if !validTransferName(it.File) || strings.Contains(it.File, "/") {
			cleanup()
			return nil, fmt.Errorf("uid=%s: 备份文件名不合法: %q", it.UID, it.File)
		}
		be := transferBackupEntry{
			UID: it.UID, File: it.File,
			HadState: it.HadState, Paused: it.Paused, Disabled: it.Disabled,
			DisabledReason: it.DisabledReason, Group: it.Group, Remark: it.Remark,
		}
		src := filepath.Join(p.cfg.AuthDir, it.File)
		raw, err := os.ReadFile(src)
		switch {
		case err == nil:
			be.Existed = true
			be.Backup = fmt.Sprintf("%03d.bin", i)
			if err := safefile.Write(filepath.Join(dir, be.Backup), raw, 0o600); err != nil {
				cleanup()
				return nil, fmt.Errorf("uid=%s: 备份凭据失败: %w", it.UID, err)
			}
		case os.IsNotExist(err):
			// 新号：没有原件可留
		default:
			// 同路径被目录占着（杂项 / 损坏的部署）时没有凭据可备份，按「不存在」处理；
			// 其它读错误（权限等）仍然中止整批。
			if fi, statErr := os.Stat(src); statErr == nil && fi.IsDir() {
				break
			}
			cleanup()
			return nil, fmt.Errorf("uid=%s: 读取原凭据失败: %w", it.UID, err)
		}
		m.Entries = append(m.Entries, be)
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		cleanup()
		return nil, err
	}
	if err := safefile.Write(filepath.Join(dir, "manifest.json"), body, 0o600); err != nil {
		cleanup()
		return nil, err
	}
	return m, nil
}

// loadTransferBackup 读一个批次的 manifest。id 已经过格式校验，这里再挡一次目录穿越。
func (p *Panel) loadTransferBackup(id string) (*transferBackupManifest, string, error) {
	if !transferBackupIDRe.MatchString(id) {
		return nil, "", fmt.Errorf("invalid backup_id")
	}
	dir := filepath.Join(p.transferBackupRoot(), id)
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, "", err
	}
	var m transferBackupManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", fmt.Errorf("备份清单损坏: %w", err)
	}
	if m.ID != id {
		return nil, "", fmt.Errorf("备份清单与目录不一致")
	}
	return &m, dir, nil
}

// transferBackups 列出批次备份的元数据（永不返回备份内容）。
//
//	GET /panel/api/accounts/transfer/backups
func (p *Panel) transferBackups(w http.ResponseWriter, r *http.Request) {
	type row struct {
		BackupID   string `json:"backup_id"`
		Operation  string `json:"operation"`
		CreatedAt  string `json:"created_at"`
		Accounts   int    `json:"accounts"`
		RolledBack bool   `json:"rolled_back"`
	}
	rows := make([]row, 0, transferBackupListMax)
	ents, err := os.ReadDir(p.transferBackupRoot())
	if err != nil && !os.IsNotExist(err) {
		writeErr(w, http.StatusInternalServerError, "读取备份目录失败："+err.Error())
		return
	}
	for _, ent := range ents {
		if !ent.IsDir() || !transferBackupIDRe.MatchString(ent.Name()) {
			continue
		}
		m, _, err := p.loadTransferBackup(ent.Name())
		if err != nil {
			continue
		}
		rows = append(rows, row{
			BackupID: m.ID, Operation: m.Operation, CreatedAt: m.CreatedAt,
			Accounts: len(m.Entries), RolledBack: m.RolledBack,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].BackupID > rows[j].BackupID })
	if len(rows) > transferBackupListMax {
		rows = rows[:transferBackupListMax]
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": rows})
}

// transferRollback 按 backup_id 把一批导入还原：凭据文件、池成员与分组/备注。
//
//	POST /panel/api/accounts/transfer/rollback  {"backup_id":"20261209-153012-1a2b3c4d"}
//
// 已知边界：暂停/禁用/分组/备注还原，冷却剩余时间与熔断计数不还原（那些是时间衰减量，
// 按「回滚那一刻」重新起算不会比原来更差）；同一批次重复回滚返回 409。
func (p *Panel) transferRollback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BackupID string `json:"backup_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	id := strings.TrimSpace(req.BackupID)
	if !transferBackupIDRe.MatchString(id) {
		writeErr(w, http.StatusBadRequest, "backup_id 格式不正确")
		return
	}
	m, dir, err := p.loadTransferBackup(id)
	if err != nil {
		if os.IsNotExist(err) {
			writeErr(w, http.StatusNotFound, "备份不存在："+id)
			return
		}
		writeErr(w, http.StatusInternalServerError, "读取备份失败："+err.Error())
		return
	}
	if m.RolledBack {
		writeErr(w, http.StatusConflict, "该批次已回滚过："+id)
		return
	}

	restored, removed := 0, 0
	var errs []string
	for _, e := range m.Entries {
		if !validImportUID(e.UID) || e.File != filepath.Base(e.File) || !validTransferName(e.File) {
			errs = append(errs, fmt.Sprintf("%s: 备份条目字段不合法", e.UID))
			continue
		}
		target := filepath.Join(p.cfg.AuthDir, e.File)
		if !e.Existed {
			// 本次新建的号：回滚 = 出池 + 删文件
			if a := p.cfg.Pool.Remove(e.UID); a != nil && a.FilePath != "" {
				target = a.FilePath
			}
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Sprintf("%s: 删除凭据失败: %v", e.UID, err))
				continue
			}
			removed++
			continue
		}
		if e.Backup == "" || e.Backup != filepath.Base(e.Backup) || !validTransferName(e.Backup) {
			errs = append(errs, fmt.Sprintf("%s: 备份文件名不合法", e.UID))
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Backup))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: 读取备份失败: %v", e.UID, err))
			continue
		}
		if err := safefile.Write(target, raw, 0o600); err != nil {
			errs = append(errs, fmt.Sprintf("%s: 还原凭据失败: %v", e.UID, err))
			continue
		}
		a, err := auth.Parse(raw)
		if err != nil {
			// 文件已经还原成功，只是这次没法立刻回到内存池；下次 reload 会捡回来。
			errs = append(errs, fmt.Sprintf("%s: 凭据文件已还原，但入库失败（下次 reload 会重试）: %v", e.UID, err))
			restored++
			continue
		}
		a.FilePath = target
		// 走 AdoptVerified 而不是 Add：Add 的新旧判据是「ExpiresAt 更大才算新」
		// （W4-12），而回滚的凭据是**更早**那份 —— 用 Add 会被静默丢弃，池里继续用
		// 导入进来的新凭据，回滚看着成功、实际没退回去。回滚的语义是「文件即权威」，
		// 保留 disabled/冷却/战绩/规则引用，只换凭证指针（本仓差异）。
		p.cfg.Pool.AdoptVerified(a)
		// 运行态按备份快照还原：标签无论空不空都写回（备份里是空就说明原来是空）。
		p.cfg.Pool.SetGroup(e.UID, e.Group)
		p.cfg.Pool.SetRemark(e.UID, e.Remark)
		if e.Paused {
			p.cfg.Pool.Pause(e.UID)
		} else {
			p.cfg.Pool.Resume(e.UID)
		}
		if e.Disabled {
			p.cfg.Pool.Disable(e.UID, e.DisabledReason)
		} else {
			p.cfg.Pool.ReviveDisabled(e.UID)
		}
		restored++
	}

	if len(errs) > 0 {
		// 有失败就先不标记已回滚：修好（比如补文件权限）可以再打一次。
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "backup_id": id, "restored": restored, "removed": removed, "errors": errs,
		})
		return
	}
	m.RolledBack = true
	m.RolledBackAt = cst.Now().Format(time.RFC3339)
	if body, err := json.MarshalIndent(m, "", "  "); err == nil {
		if err := safefile.Write(filepath.Join(dir, "manifest.json"), body, 0o600); err != nil {
			log.Printf("WARN: panel: 回滚批次 %s 已执行，但标记落盘失败: %v", id, err)
		}
	}
	log.Printf("panel: transfer rollback backup=%s restored=%d removed=%d", id, restored, removed)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "backup_id": id, "restored": restored, "removed": removed,
	})
}

// transferBackupItems 把「待落盘」的两组账号拍成备份条目（保持原顺序，便于对照日志）。
func transferBackupItems(p *Panel, groups ...[]importAcct) []transferBackupItem {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	items := make([]transferBackupItem, 0, total)
	for _, g := range groups {
		for _, ia := range g {
			items = append(items, p.transferBackupItemFor(ia))
		}
	}
	return items
}
