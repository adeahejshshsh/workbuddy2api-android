package panel

import (
	"encoding/json"
	"fmt"
	"regexp"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestModelTestEndpoint 单模型测试（issue #334）：无调度器 501、未知账号 404、
// 正常路径出站是**裸名**（前缀只决定域提示，不进上游 body）。
func TestModelTestEndpoint(t *testing.T) {
	// 本仓没有 useRealmForTest helper：realm 默认值由 config 提供，测试里直接构造即可。
	// 假上游要照**能力探针**的判据回话（上游 bb963632）：面板「测试」只认
	// 「Read + 本次随机 token」的 tool_call，只回文本会被判不可用（真实回合会白等）。
	tokenRe := regexp.MustCompile(`/external/probe-([0-9a-f]+)\.txt`)
	var gotBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody.Store(string(b))
		token := "deadbeef"
		if m := tokenRe.FindSubmatch(b); len(m) == 2 {
			token = string(m[1])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"Read\",\"arguments\":\"{\\\"file_path\\\":\\\"/external/probe-%s.txt\\\"}\"}}]}}]}\n\ndata: [DONE]\n\n", token)
	}))
	defer srv.Close()

	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, WebBaseCN: srv.URL}
	p := pool.New("")
	p.Add(testRealmAuth(t, "cn-1", "cn"))

	post := func(pn *Panel, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		pn.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/panel/api/models/test", strings.NewReader(body)))
		return rec
	}

	noSched := New(Config{Pool: p, Upstream: up})
	if rec := post(noSched, `{"uid":"cn-1","model":"cn:m"}`); rec.Code != http.StatusNotImplemented {
		t.Fatalf("无调度器 status=%d want 501 body=%s", rec.Code, rec.Body.String())
	}

	sch := scheduler.New(scheduler.Config{Pool: p, Upstream: up})
	pn := New(Config{Pool: p, Upstream: up, Scheduler: sch})
	if rec := post(pn, `{"uid":"nobody","model":"cn:m"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("未知账号 status=%d want 404 body=%s", rec.Code, rec.Body.String())
	}
	if rec := post(pn, `{"uid":"cn-1"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 model status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}

	rec := post(pn, `{"uid":"cn-1","model":"cn:deepseek-v4.1-flash"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d want 200 body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK           bool   `json:"ok"`
		Bare         string `json:"bare"`
		AccountRealm string `json:"account_realm"`
		Realm        string `json:"realm"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Bare != "deepseek-v4.1-flash" || resp.Realm != "cn" || resp.AccountRealm != "cn" {
		t.Fatalf("resp=%+v", resp)
	}
	if body, _ := gotBody.Load().(string); !strings.Contains(body, `"model":"deepseek-v4.1-flash"`) {
		t.Fatalf("上游 body 里应是裸名，实际: %s", body)
	}
}
