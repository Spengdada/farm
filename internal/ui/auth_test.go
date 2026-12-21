package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/cli"
)

func TestHostGuard(t *testing.T) {
	a := newAuth("0123456789abcdef", 8787)
	h := a.hostGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	cases := []struct {
		name string
		host string
		want int
	}{
		{"loopback ip", "127.0.0.1:8787", http.StatusNoContent},
		{"localhost", "localhost:8787", http.StatusNoContent},
		{"ipv6 loopback", "[::1]:8787", http.StatusNoContent},
		{"evil domain", "evil.com:8787", http.StatusForbidden},
		{"rebinding suffix", "127.0.0.1.evil.com:8787", http.StatusForbidden},
		{"wrong port", "127.0.0.1:9999", http.StatusForbidden},
		{"missing port", "127.0.0.1", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/overview", nil)
			req.Host = tc.host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("Host %q -> %d, want %d", tc.host, rec.Code, tc.want)
			}
		})
	}
}

func TestRequireAPI(t *testing.T) {
	a := newAuth("0123456789abcdef", 8787)
	h := a.requireAPI(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/overview", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("无 token 应为 401，实际 %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/overview", nil)
	req.Header.Set("Authorization", "Bearer 0123456789abcdef")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("Bearer 正确应为 204，实际 %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/overview", nil)
	req.Header.Set("Authorization", "Bearer wrong-token-0000")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("Bearer 错误应为 401，实际 %d", rec.Code)
	}
}

func TestExchangeCookie(t *testing.T) {
	a := newAuth("0123456789abcdef", 8787)

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/?t=0123456789abcdef", nil)
	rec := httptest.NewRecorder()
	if !a.exchange(rec, req, "0123456789abcdef") {
		t.Fatal("正确 token 应交换成功")
	}
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("应 303 跳转，实际 %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应发一个 Cookie，实际 %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != sessionCookie || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.MaxAge != int(sessionTTL.Seconds()) {
		t.Fatalf("Cookie 属性不对: %+v", c)
	}
	if strings.Contains(c.Value, "0123456789abcdef") {
		t.Fatal("会话 Cookie 不应复用 master token")
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/overview", nil)
	req.AddCookie(c)
	if !a.validSession(req) {
		t.Fatal("刚发的会话应有效")
	}

	rec = httptest.NewRecorder()
	if a.exchange(rec, req, "wrong-token-000000") {
		t.Fatal("错误 token 不该交换成功")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("错误 token 应为 403，实际 %d", rec.Code)
	}
}

func TestRunRejectsNonLoopbackWithoutToken(t *testing.T) {
	if err := Run(Options{Addr: "0.0.0.0:0", Open: false}); err == nil {
		t.Fatal("非回环地址且无 token 应拒绝启动")
	}
	if err := Run(Options{Addr: "127.0.0.1:0", Open: false, Token: "short"}); err == nil {
		t.Fatal("过短 token 应拒绝启动")
	}
}

func TestWritesAllowedByDefault(t *testing.T) {
	s := &server{auth: newAuth("0123456789abcdef", 8787)}
	c, err := cli.NewClient(cli.Config{Hub: "https://127.0.0.1:8787", Token: "admin-test"})
	if err != nil {
		t.Fatal(err)
	}
	s.client.Store(c)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/run", nil)
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Authorization", "Bearer 0123456789abcdef")
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("默认应进入执行 handler 并因空 body 返回 400，实际 %d", rec.Code)
	}
}
