package panel

// 账号搬运：ZIP 打包/解包与「逐个勾选」的索引用解析（上游 #362 的 ZIP 部分）。
//
// 为什么是 ZIP 而不是再压一层自定义格式：用户手里的账号文件本来就是「一堆 json」，
// 打包成 zip 可以直接用系统解压器核对内容；导入侧也只需要认 PK 头，不必要求扩展名
// （把 zip 改名成 .json 再上传是真实发生过的操作）。
//
// 安全边界都在这里：
//   - 成员名不允许绝对路径、`..`、反斜杠、控制字符（防 zip-slip 与终端注入）；
//   - 不收符号链接（archive/zip 会把链接目标当内容读出来，那不是账号 JSON）；
//   - 单成员 256KiB、解包后 16MiB、成员数 128 —— 都在**读取前**判，避免解压炸弹。

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/linguo2625469/workbuddy2api-panel/internal/cst"
)

const (
	// wbTransferEntriesMax ZIP 成员数上限（含非 JSON 成员：随包附件也算）。
	wbTransferEntriesMax = 128
	// wbTransferJSONBytes 单个 JSON 成员解压后上限。
	wbTransferJSONBytes = 256 << 10
	// wbTransferExpandedMax 全部 JSON 成员解压后合计上限（解压炸弹闸）。
	wbTransferExpandedMax = 16 << 20
)

// wbTransferLimitsView 供前端展示的上限（写到错误文案与面板提示里，避免两边各写一份）。
func wbTransferLimitsView() map[string]int64 {
	return map[string]int64{
		"entries":        wbTransferEntriesMax,
		"json_bytes":     wbTransferJSONBytes,
		"expanded_bytes": wbTransferExpandedMax,
	}
}

// transferEntry 一个传输成员（zip 内文件或直接上传的单个文件）。
type transferEntry struct {
	name string
	data []byte
}

// isZipBytes 判定 ZIP（不看扩展名）。
func isZipBytes(raw []byte) bool {
	return len(raw) >= 4 && bytes.Equal(raw[:4], []byte("PK\x03\x04"))
}

// validTransferName 成员名白名单：相对路径、无 `..`/空段、无控制字符、长度有界。
func validTransferName(name string) bool {
	if name == "" || len(name) > 240 || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// readTransferArchive 在内存里解 ZIP。只接受 .json 成员；目录项跳过；
// 符号链接直接拒绝；每个上限都在读取前判。
func readTransferArchive(raw []byte) ([]transferEntry, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("ZIP 格式不正确: %w", err)
	}
	if len(zr.File) == 0 {
		return nil, fmt.Errorf("ZIP 是空的")
	}
	if len(zr.File) > wbTransferEntriesMax {
		return nil, fmt.Errorf("ZIP 条目超过 %d 个", wbTransferEntriesMax)
	}
	seen := map[string]bool{}
	var out []transferEntry
	var expanded uint64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s: 不接受符号链接", f.Name)
		}
		if !validTransferName(f.Name) {
			return nil, fmt.Errorf("%s: ZIP 内路径不合法", f.Name)
		}
		key := strings.ToLower(f.Name)
		if seen[key] {
			return nil, fmt.Errorf("%s: ZIP 内有重名成员", f.Name)
		}
		seen[key] = true
		if !strings.HasSuffix(key, ".json") {
			continue // _manifest.tsv 等随包文件忽略
		}
		if f.UncompressedSize64 > wbTransferJSONBytes {
			return nil, fmt.Errorf("%s: 单个 JSON 超过 256 KiB", f.Name)
		}
		expanded += f.UncompressedSize64
		if expanded > wbTransferExpandedMax {
			return nil, fmt.Errorf("ZIP 解包后超过 16 MiB")
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("%s: 解压失败: %w", f.Name, err)
		}
		data, rerr := io.ReadAll(io.LimitReader(rc, wbTransferJSONBytes+1))
		_ = rc.Close()
		if rerr != nil {
			return nil, fmt.Errorf("%s: 解压失败（CRC 或数据损坏）: %w", f.Name, rerr)
		}
		if len(data) > wbTransferJSONBytes {
			return nil, fmt.Errorf("%s: 单个 JSON 超过 256 KiB", f.Name)
		}
		out = append(out, transferEntry{name: f.Name, data: data})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ZIP 内没有 JSON 文件")
	}
	return out, nil
}

// buildTransferZip 只在内存里拼包，供导出使用。
func buildTransferZip(entries []transferEntry) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		if !validTransferName(e.name) {
			return nil, fmt.Errorf("导出文件名不合法: %q", e.name)
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: cst.Now()})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(e.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// parseSelectedIndexes 解析「逐个勾选」的索引列表（"0,2,5"）。空 = 全选。
func parseSelectedIndexes(raw string, total int) ([]bool, error) {
	sel := make([]bool, total)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		for i := range sel {
			sel[i] = true
		}
		return sel, nil
	}
	raw = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]"))
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n >= total {
			return nil, fmt.Errorf("selectedIndexes 里的 %q 不是有效索引（0-%d）", part, total-1)
		}
		sel[n] = true
	}
	return sel, nil
}

// parseUIDList 解析「按号子集」的 uid 列表（可重复出现、可逗号分隔）。
func parseUIDList(values []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			uid := strings.TrimSpace(part)
			if uid == "" || seen[uid] {
				continue
			}
			seen[uid] = true
			out = append(out, uid)
		}
	}
	return out
}

// importFormValue / importFormValues 读 multipart 表单里的可选参数。
//
// 导入端点已经 ParseMultipartForm 过，这里不再解析；MultipartForm 为 nil 表示客户端
// 发的是非 multipart 请求（老前端）——按「没给参数」处理，行为与改动前一致。
func importFormValue(r *http.Request, key string) string {
	if r.MultipartForm == nil {
		return ""
	}
	if vs := r.MultipartForm.Value[key]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

func importFormValues(r *http.Request, key string) []string {
	if r.MultipartForm == nil {
		return nil
	}
	return r.MultipartForm.Value[key]
}
