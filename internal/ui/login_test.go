package ui

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func newLoginTestServer(t *testing.T) *server {
	t.Helper()
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		t.Fatal(err)
	}
	loginHTML, err := fs.ReadFile(sub, "login.html")
	if err != nil {
		t.Fatal(err)
	}
	passwordPath := filepath.Join(t.TempDir(), "ui-password")
	if err := WritePassword(passwordPath, "password123"); err != nil {
		t.Fatal(err)
	}
	return &server{
		auth:         newAuthWithPassword("master-token-123456", "password123", 8787),
		files:        http.FileServer(http.FS(sub)),
		loginHTML:    loginHTML,
		passwordPath: passwordPath,
	}
}

func loginRequest(t *testing.T, s *server, password string, remember bool) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"password": password, "remember": remember})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/login", strings.NewReader(string(body)))
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	return rec
}

func TestLoginSessionAndLogout(t *testing.T) {
	s := newLoginTestServer(t)

	rec := loginRequest(t, s, "wrong-password", true)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("错误密码应 403，实际 %d", rec.Code)
	}

	rec = loginRequest(t, s, "password123", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("正确密码应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookie || cookies[0].MaxAge <= 0 {
		t.Fatalf("登录 Cookie 不对: %+v", cookies)
	}
	session := cookies[0]

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/session", nil)
	req.Host = "127.0.0.1:8787"
	req.AddCookie(session)
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("登录后 /api/session 应 200，实际 %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/logout", nil)
	req.Host = "127.0.0.1:8787"
	req.AddCookie(session)
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("退出登录应 200，实际 %d", rec.Code)
	}
	cleared := rec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Fatalf("退出登录应清 Cookie，实际 %+v", cleared)
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/session", nil)
	req.Host = "127.0.0.1:8787"
	req.AddCookie(session)
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("退出后旧会话应 401，实际 %d", rec.Code)
	}
}

func TestLoginRememberCookie(t *testing.T) {
	s := newLoginTestServer(t)
	rec := loginRequest(t, s, "password123", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("登录应 200，实际 %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应发一个 Cookie，实际 %d", len(cookies))
	}
	if cookies[0].MaxAge != 0 {
		t.Fatalf("不记住登录时不应写 MaxAge，实际 %d", cookies[0].MaxAge)
	}
}

func TestLoginRateLimit(t *testing.T) {
	s := newLoginTestServer(t)
	for i := 0; i < maxFailsPerMin; i++ {
		rec := loginRequest(t, s, "wrong-password", true)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("第 %d 次错误密码应 403，实际 %d", i+1, rec.Code)
		}
	}
	rec := loginRequest(t, s, "password123", true)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("超过阈值应 429，实际 %d", rec.Code)
	}
}

func TestLoginPageAndRootGate(t *testing.T) {
	s := newLoginTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/", nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("未登录访问首页应跳 /login，实际 %d %q", rec.Code, rec.Header().Get("Location"))
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/login", nil)
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "登录控制台") {
		t.Fatalf("登录页应正常返回，实际 %d", rec.Code)
	}
}

func passwordChangeRequest(t *testing.T, s *server, cookie *http.Cookie, oldPw, newPw string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"old_password": oldPw, "new_password": newPw})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/password", strings.NewReader(string(body)))
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	return rec
}

func TestChangePassword(t *testing.T) {
	s := newLoginTestServer(t)

	rec := loginRequest(t, s, "password123", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("登录应 200，实际 %d", rec.Code)
	}
	oldSession := rec.Result().Cookies()[0]

	rec = passwordChangeRequest(t, s, oldSession, "wrong-password", "newpassword123")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("当前密码错误应 403，实际 %d", rec.Code)
	}

	rec = passwordChangeRequest(t, s, oldSession, "password123", "newpassword123")
	if rec.Code != http.StatusOK {
		t.Fatalf("修改密码应 200，实际 %d：%s", rec.Code, rec.Body.String())
	}
	newCookies := rec.Result().Cookies()
	if len(newCookies) != 1 || newCookies[0].Name != sessionCookie {
		t.Fatalf("修改密码后应发新会话 Cookie，实际 %+v", newCookies)
	}

	// 旧会话必须失效，新会话仍可用。
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/session", nil)
	req.Host = "127.0.0.1:8787"
	req.AddCookie(oldSession)
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("旧会话应失效，实际 %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/session", nil)
	req.Host = "127.0.0.1:8787"
	req.AddCookie(newCookies[0])
	rec = httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("新会话应有效，实际 %d", rec.Code)
	}

	pw, ok, err := ReadPassword(s.passwordPath)
	if err != nil || !ok || pw != "newpassword123" {
		t.Fatalf("密码文件未更新：pw=%q ok=%v err=%v", pw, ok, err)
	}

	if rec := loginRequest(t, s, "password123", true); rec.Code != http.StatusForbidden {
		t.Fatalf("旧密码应不能再登录，实际 %d", rec.Code)
	}
	if rec := loginRequest(t, s, "newpassword123", true); rec.Code != http.StatusOK {
		t.Fatalf("新密码应能登录，实际 %d", rec.Code)
	}
}

func TestTokenLinkStillWorks(t *testing.T) {
	s := newLoginTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/?t=master-token-123456", nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("?t= 应 303，实际 %d", rec.Code)
	}
	if len(rec.Result().Cookies()) != 1 {
		t.Fatal("?t= 应发会话 Cookie")
	}
}
