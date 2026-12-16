package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 本机页面跨域（上游 c02ffb33 + 13884462）：只对 localhost / 127.0.0.1 / ::1 与
// null / file:// / app:// 回发 CORS 头，后者仅在配置了 API Key 时放行；面板与
// 管理面不回 CORS；预检直接 204。
func TestCORSLocalOriginsAndAuthGate(t *testing.T) {
	cases := []struct {
		name       string
		apiKey     string
		origin     string
		wantAllow  bool
		wantHeader bool
	}{
		{"localhost noauth", "", "http://localhost:3000", true, false},
		{"127 ipv6 noauth", "", "https://[::1]:8443", true, false},
		{"null noauth blocked", "", "null", false, false},
		{"file noauth blocked", "", "file://", false, false},
		{"app noauth blocked", "", "app://hermes", false, false},
		{"null withauth", "secret", "null", true, false},
		{"file withauth", "secret", "file:///C:/app/index.html", true, false},
		{"app withauth", "secret", "app://hermes", true, false},
		{"remote blocked", "secret", "https://evil.example", false, false},
		{"no origin", "secret", "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(Config{APIKey: tc.apiKey})
			req := httptest.NewRequest(http.MethodOptions, "/v1/models", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			got := rr.Header().Get("Access-Control-Allow-Origin")
			if tc.wantAllow {
				if got != tc.origin {
					t.Fatalf("ACAO=%q want %q", got, tc.origin)
				}
				if rr.Code != http.StatusNoContent {
					t.Fatalf("preflight code=%d want 204", rr.Code)
				}
				if tc.wantHeader {
					if !strings.Contains(rr.Header().Get("Access-Control-Allow-Headers"), "anthropic-dangerous-direct-browser-access") {
						t.Fatalf("Allow-Headers=%q", rr.Header().Get("Access-Control-Allow-Headers"))
					}
				}
				if !strings.Contains(rr.Header().Get("Access-Control-Allow-Headers"), "anthropic-dangerous-direct-browser-access") {
					t.Fatalf("Allow-Headers 缺 anthropic-dangerous-direct-browser-access: %q", rr.Header().Get("Access-Control-Allow-Headers"))
				}
				if !strings.Contains(rr.Header().Get("Vary"), "Origin") {
					t.Fatalf("Vary=%q want Origin", rr.Header().Get("Vary"))
				}
			} else if got != "" {
				t.Fatalf("不应回 CORS，ACAO=%q", got)
			}
		})
	}
}

// 面板 / 管理面即使来自 localhost 也不回 CORS（同源管理面，不能让任意本机页读配置）。
func TestCORSExcludedForPanelAndAdmin(t *testing.T) {
	h := NewHandler(Config{APIKey: "secret"})
	for _, path := range []string{"/panel/api/accounts", "/admin/tasks/run"} {
		req := httptest.NewRequest(http.MethodOptions, path, nil)
		req.Header.Set("Origin", "http://localhost:3000")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s 不应回 CORS", path)
		}
	}
}
