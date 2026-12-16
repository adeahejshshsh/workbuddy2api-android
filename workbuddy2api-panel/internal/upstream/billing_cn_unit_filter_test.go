package upstream

import (
	"net/http"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// CN 口径：Accounts 里同列资源点包（CapacityUnit=point），CreditPackages 与
// UserResourceDetailedWithExpiry 都只统计积分包。
func TestCNResourcePointPacksAreNotCredits(t *testing.T) {
	body := `{"code":0,"data":{"Response":{"Data":{"Accounts":[` +
		`{"PackageName":"trial","CapacityUnit":"credits","CycleCapacitySize":500,"CycleCapacityRemain":124,"CycleCapacityUsed":376},` +
		`{"PackageName":"points","CapacityUnit":"point","CycleCapacitySize":15000,"CycleCapacityRemain":15000,"CycleCapacityUsed":0}` +
		`]}}}}`
	c := testClient(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/billing/meter/get-user-resource") {
			return nil, &netErr{"wrong path: " + r.URL.Path}
		}
		return jsonResp(200, body), nil
	})
	a := &auth.Auth{AccessToken: "at", UID: "u1"}
	packs, remain, size, err := c.CreditPackages(a)
	if err != nil {
		t.Fatalf("packages: %v", err)
	}
	if remain != 124 || size != 500 || len(packs) != 1 {
		t.Fatalf("packages remain/size/n=%d/%d/%d want 124/500/1", remain, size, len(packs))
	}
	remain, total, _, _, _, err := c.UserResourceDetailedWithExpiry(a, 0)
	if err != nil {
		t.Fatalf("detailed: %v", err)
	}
	if remain != 124 || total != 500 {
		t.Fatalf("detailed remain/total=%d/%d want 124/500", remain, total)
	}
}

type netErr struct{ s string }

func (e *netErr) Error() string { return e.s }
