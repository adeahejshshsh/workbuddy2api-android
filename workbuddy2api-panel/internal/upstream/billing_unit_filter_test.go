package upstream

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 国际版口径：#394 的资源点包（CapacityUnit=point）与积分包同列在 summary 与 paid/free 明细里。
// 总额与到期桶都必须只算积分包；只过滤 summary 还不够，明细按同码带回的 point 包也要挡。
func TestGlobalCreditUnitFilter(t *testing.T) {
	end := dayAt(20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ms := end.UnixMilli()
		switch {
		case strings.HasSuffix(r.URL.Path, "/get-user-resource-summary"):
			w.Write([]byte(`{"code":0,"data":{"Packages":[` +
				`{"PackageCode":"PKG-C","CycleTotalCapacity":"500","CycleRemainCapacity":"124","CapacityUnit":"credits"},` +
				`{"PackageCode":"PKG-P","CycleTotalCapacity":"15000","CycleRemainCapacity":"15000","CapacityUnit":"point"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/get-user-resource-free-packages"):
			w.Write([]byte(fmt.Sprintf(`{"code":0,"data":{"Accounts":[`+
				`{"PackageCode":"PKG-C","Status":0,"CycleCapacitySize":500,"CycleCapacityRemain":124,"CycleCapacityRemainPrecise":124,"DeductionEndTime":%d,"CapacityUnit":"credits"},`+
				`{"PackageCode":"PKG-P","Status":0,"CycleCapacitySize":15000,"CycleCapacityRemain":15000,"CycleCapacityRemainPrecise":15000,"DeductionEndTime":%d,"CapacityUnit":"point"}]}}`, ms, ms)))
		case strings.HasSuffix(r.URL.Path, "/get-user-resource-paid-packages"):
			w.Write([]byte(`{"code":0,"data":{"Accounts":[]}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), BillingBaseGlobal: srv.URL, GlobalEnabled: true}
	remain, total, _, _, _, buckets, err := c.globalUserResourceBuckets(globalAuth(), 0)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if remain != 124 || total != 500 {
		t.Fatalf("remain/total=%d/%d want 124/500（point 包不得计入）", remain, total)
	}
	if len(buckets) != 1 || buckets[0].Remain != 124 {
		t.Fatalf("buckets=%+v want 单个 124 的桶（明细里的 point 包也不得进到期桶）", buckets)
	}
}
