package upstream

import (
	"os"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// loadProbeAuth 从 WB_PROBE_AUTHDIR 指向的目录加载账号（只读，不刷新 token）。
// uid 非空时按 UID 精确挑，否则取第一个可解析账号。
func loadProbeAuth(t *testing.T, dir, uid string) *auth.Auth {
	t.Helper()
	list, err := auth.LoadDir(dir)
	if err != nil {
		t.Fatalf("load auth dir: %v", err)
	}
	for _, a := range list {
		if uid == "" || a.UID == uid || strings.HasPrefix(a.UID, uid) {
			return a
		}
	}
	if len(list) == 0 {
		t.Fatalf("auth dir %s 里没有可用账号", dir)
	}
	if os.Getenv("WB_PROBE_UID") != "" {
		t.Fatalf("WB_PROBE_UID=%s 未命中（共 %d 个账号）", uid, len(list))
	}
	return list[0]
}
