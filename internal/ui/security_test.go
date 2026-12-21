package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 同一个 IP 连续试错 5 次后必须 429，正确令牌也先被限速挡住。
func TestExchangeRateLimit(t *testing.T) {
	a := newAuth("good-token", 8787)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.exchange(w, r, r.URL.Query().Get("t"))
	})
	for i := 0; i < maxFailsPerMin; i++ {
		req := httptest.NewRequest(http.MethodGet, "/?t=wrong", nil)
		req.RemoteAddr = "192.0.2.9:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("第 %d 次错误令牌应 403，实际 %d", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/?t=good-token", nil)
	req.RemoteAddr = "192.0.2.9:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("超过阈值应 429，实际 %d", rec.Code)
	}

	// 换一个 IP 不受影响。
	req = httptest.NewRequest(http.MethodGet, "/?t=good-token", nil)
	req.RemoteAddr = "192.0.2.10:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("正常登录应 303，实际 %d", rec.Code)
	}
}

func TestOriginGuard(t *testing.T) {
	a := newAuth("tok", 8787)
	h := a.originGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	post := func(origin string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/run", nil)
		req.Host = "127.0.0.1:8787"
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post("http://evil.example"); code != http.StatusForbidden {
		t.Fatalf("跨站 Origin 应 403，实际 %d", code)
	}
	if code := post("http://127.0.0.1:8787"); code != http.StatusNoContent {
		t.Fatalf("同源 Origin 应放行，实际 %d", code)
	}
	if code := post(""); code != http.StatusNoContent {
		t.Fatalf("无 Origin（curl）应放行，实际 %d", code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP 缺 %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP 不应再放行内联脚本/样式: %s", csp)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatal("缺 X-Frame-Options")
	}
}
