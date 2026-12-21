package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func issueTestSession(t *testing.T, a *auth, remember bool) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/login", nil)
	if !a.issueSession(rec, req, remember) {
		t.Fatal("签发会话失败")
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("应发一个 Cookie，实际 %d", len(cookies))
	}
	return cookies[0]
}

func sessionRequest(c *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/session", nil)
	req.AddCookie(c)
	return req
}

func TestSessionPersistsAcrossAuthRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-sessions.json")
	a1 := newAuth("0123456789abcdef", 8787)
	a1.sessionPath = path
	c := issueTestSession(t, a1, true)
	c2 := issueTestSession(t, a1, true)

	// 模拟 farm ui 进程重启：新的 auth 从同一个文件恢复。
	a2 := newAuth("0123456789abcdef", 8787)
	if err := a2.loadSessions(path); err != nil {
		t.Fatal(err)
	}
	if !a2.validSession(sessionRequest(c)) || !a2.validSession(sessionRequest(c2)) {
		t.Fatal("重启后 24 小时内的会话应继续有效")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), c.Value) {
		t.Fatal("会话文件不应保存 Cookie 原文")
	}
}

func TestSessionCookieHasExpires(t *testing.T) {
	a := newAuth("0123456789abcdef", 8787)
	c := issueTestSession(t, a, true)
	if c.MaxAge != int(sessionTTL.Seconds()) {
		t.Fatalf("MaxAge 应为 %d，实际 %d", int(sessionTTL.Seconds()), c.MaxAge)
	}
	if c.Expires.IsZero() || time.Until(c.Expires) < 23*time.Hour {
		t.Fatalf("Expires 应至少还有 23 小时，实际 %v", c.Expires)
	}

	c = issueTestSession(t, a, false)
	if c.MaxAge != 0 || !c.Expires.IsZero() {
		t.Fatalf("不记住登录时不应写持久 Cookie，实际 MaxAge=%d Expires=%v", c.MaxAge, c.Expires)
	}
}

func TestExpiredSessionDroppedOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-sessions.json")
	f := sessionFile{
		Version:     1,
		PasswordTag: passwordTag("0123456789abcdef"),
		Sessions: []sessionEntry{{
			ID:        hashSessionToken("expired-token"),
			ExpiresAt: time.Now().Add(-time.Minute),
		}},
	}
	b, _ := json.Marshal(f)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}

	a := newAuth("0123456789abcdef", 8787)
	if err := a.loadSessions(path); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/session", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "expired-token"})
	if a.validSession(req) {
		t.Fatal("过期会话不应被恢复")
	}
}

func TestPasswordChangeDropsPersistedSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-sessions.json")
	a1 := newAuth("0123456789abcdef", 8787)
	a1.sessionPath = path
	c := issueTestSession(t, a1, true)
	a1.setPassword("new-password-123")

	a2 := newAuthWithPassword("0123456789abcdef", "new-password-123", 8787)
	if err := a2.loadSessions(path); err != nil {
		t.Fatal(err)
	}
	if a2.validSession(sessionRequest(c)) {
		t.Fatal("改密码后旧会话不应复活")
	}
}

func TestLogoutRemovesPersistedSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-sessions.json")
	a1 := newAuth("0123456789abcdef", 8787)
	a1.sessionPath = path
	c := issueTestSession(t, a1, true)
	a1.revokeSession(c.Value)

	a2 := newAuth("0123456789abcdef", 8787)
	if err := a2.loadSessions(path); err != nil {
		t.Fatal(err)
	}
	if a2.validSession(sessionRequest(c)) {
		t.Fatal("退出登录后重启也不该恢复旧会话")
	}
}
