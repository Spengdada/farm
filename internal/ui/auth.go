package ui

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/secure"
)

const (
	sessionCookie = "farm_ui_session"
	sessionTTL    = 24 * time.Hour
	maxSessions   = 32
	// 登录失败限速：同一 IP 每分钟最多 5 次，超过就 429。
	maxFailsPerMin = 5
)

// auth 负责四件事：Host 白名单、来源校验、密码登录换 Cookie、一次性 token 换 Cookie。
type auth struct {
	master   string // API Bearer token
	password string // 登录密码
	port     int
	allowed  []string

	mu          sync.Mutex
	sessions    map[string]time.Time // key 是 Cookie token 的 SHA-256，不是原文
	sessionPath string               // 空表示只放内存（测试用）
	fails       map[string][]time.Time
	passwordMu  sync.RWMutex
}

func newAuth(master string, port int, allowedHosts ...string) *auth {
	return newAuthWithPassword(master, master, port, allowedHosts...)
}

func newAuthWithPassword(master, password string, port int, allowedHosts ...string) *auth {
	return &auth{
		master:   master,
		password: password,
		port:     port,
		allowed:  allowedHosts,
		sessions: make(map[string]time.Time),
		fails:    make(map[string][]time.Time),
	}
}

func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// randomPassword 生成人可抄写的登录密码，去掉 0/O、1/l/I 这类易混字符。
func randomPassword(n int) (string, error) {
	const alphabet = "abcdefghijkmnpqrstuvwxyz23456789"
	if n <= 0 {
		n = 12
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b), nil
}

// hostGuard 只放行 127.0.0.1:<port> 与 localhost:<port>。
// DNS rebinding 的关键就是 Host 不是这两个名字，必须最先挡掉。
func (a *auth) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.hostOK(r.Host) {
			writeErr(w, http.StatusForbidden, "Host 不在白名单")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// originGuard 拦跨站写请求。SameSite=Strict 已经挡掉大部分，这一层是双保险：
// 带 Origin 的请求必须和 Host 完全同源；不带 Origin 的（curl、CLI）放行。
func (a *auth) originGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(u.Host, r.Host) || (u.Scheme != "http" && u.Scheme != "https") {
				writeErr(w, http.StatusForbidden, "跨站请求被拒绝")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *auth) hostOK(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return false
	}
	if port != strconv.Itoa(a.port) {
		return false
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	for _, h := range a.allowed {
		if strings.EqualFold(host, strings.TrimSpace(h)) {
			return true
		}
	}
	return false
}

// requireAPI 校验 Cookie 会话或 Authorization: Bearer。
func (a *auth) requireAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.validSession(r) || secure.Equal(bearer(r), a.master) {
			next.ServeHTTP(w, r)
			return
		}
		writeErr(w, http.StatusUnauthorized, "未授权：请用启动时带 ?t= 的链接打开，或带 Bearer token")
	})
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > len(protocol.BearerPrefix) && strings.EqualFold(h[:len(protocol.BearerPrefix)], protocol.BearerPrefix) {
		return h[len(protocol.BearerPrefix):]
	}
	return ""
}

func (a *auth) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	key := hashSessionToken(c.Value)
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.sessions[key]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(a.sessions, key)
		a.persistSessionsLocked()
		return false
	}
	return true
}

// checkSecret 做限速和常量时间校验；成功返回 0。
func (a *auth) checkSecret(r *http.Request, got, want, badMsg string) (int, string) {
	ip := clientIP(r)
	if a.tooManyFails(ip) {
		return http.StatusTooManyRequests, "尝试太频繁，等一分钟再来"
	}
	if !secure.Equal(got, want) {
		a.noteFail(ip)
		return http.StatusForbidden, badMsg
	}
	a.clearFails(ip)
	return 0, ""
}

func (a *auth) currentPassword() string {
	a.passwordMu.RLock()
	defer a.passwordMu.RUnlock()
	return a.password
}

func (a *auth) setPassword(password string) {
	a.passwordMu.Lock()
	a.password = password
	a.passwordMu.Unlock()
}

// passwordStrength 给设置页的安全横幅用：返回密码长度与是否低于最低要求。
// 只暴露长度和布尔量，绝不把密码原文送进浏览器。
func (a *auth) passwordStrength() (int, bool) {
	a.passwordMu.RLock()
	pw := strings.TrimSpace(a.password)
	a.passwordMu.RUnlock()
	n := len([]rune(pw))
	if n == 0 {
		return 0, true
	}
	if n < MinPasswordLen {
		return n, true
	}
	switch strings.ToLower(pw) {
	case "password", "password123", "1234567890", "123456789", "111111111",
		"admin12345", "qwerty1234", "farm123456", "0000000000":
		return n, true
	}
	return n, false
}

func (a *auth) checkPassword(r *http.Request, password string) (int, string) {
	return a.checkSecret(r, password, a.currentPassword(), "密码不对，再试一次")
}

func (a *auth) checkToken(r *http.Request, token string) (int, string) {
	return a.checkSecret(r, token, a.master, "token 无效")
}

// issueSession 生成会话 Cookie。remember=false 时只发浏览器会话 Cookie，
// 服务端仍然按 24 小时过期。
func (a *auth) issueSession(w http.ResponseWriter, r *http.Request, remember bool) bool {
	id, err := randomToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "生成会话失败")
		return false
	}
	now := time.Now()
	expires := now.Add(sessionTTL)
	key := hashSessionToken(id)
	a.mu.Lock()
	for k, exp := range a.sessions {
		if now.After(exp) {
			delete(a.sessions, k)
		}
	}
	// 会话数封顶：只保留最近到期的 32 个，防止长期运行攒出无界 map。
	if len(a.sessions) >= maxSessions {
		oldest, oldestExp := "", time.Time{}
		for k, exp := range a.sessions {
			if oldest == "" || exp.Before(oldestExp) {
				oldest, oldestExp = k, exp
			}
		}
		delete(a.sessions, oldest)
	}
	a.sessions[key] = expires
	a.persistSessionsLocked()
	a.mu.Unlock()

	c := &http.Cookie{
		Name:     sessionCookie,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	}
	if remember {
		c.MaxAge = int(sessionTTL.Seconds())
		c.Expires = expires
	}
	http.SetCookie(w, c)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	return true
}

// exchange 校验 ?t=，成功后发会话 Cookie 并跳回无 token 的首页。
func (a *auth) exchange(w http.ResponseWriter, r *http.Request, t string) bool {
	if code, msg := a.checkToken(r, t); code != 0 {
		writeErr(w, code, msg)
		return false
	}
	if !a.issueSession(w, r, true) {
		return false
	}
	// 带上 theme 再跳：从带 token 的链接进来时，?theme=dark 不该在换 Cookie 时丢掉。
	target := "/"
	if th := r.URL.Query().Get("theme"); th == "dark" || th == "light" {
		target = "/?theme=" + th
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
	return true
}

func (a *auth) revokeSession(v string) {
	if v == "" {
		return
	}
	key := hashSessionToken(v)
	a.mu.Lock()
	if _, ok := a.sessions[key]; ok {
		delete(a.sessions, key)
		a.persistSessionsLocked()
	}
	a.mu.Unlock()
}

func (a *auth) revokeAllSessions() {
	a.mu.Lock()
	a.sessions = make(map[string]time.Time)
	a.persistSessionsLocked()
	a.mu.Unlock()
}

// ---------------------------------------------------------------------------
// 登录失败限速
// ---------------------------------------------------------------------------

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *auth) pruneFails(ip string, now time.Time) []time.Time {
	cut := now.Add(-time.Minute)
	kept := a.fails[ip][:0]
	for _, t := range a.fails[ip] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(a.fails, ip)
		return nil
	}
	a.fails[ip] = kept
	return kept
}

func (a *auth) tooManyFails(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pruneFails(ip, time.Now())) >= maxFailsPerMin
}

func (a *auth) noteFail(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.fails[ip] = append(a.pruneFails(ip, now), now)
}

func (a *auth) clearFails(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.fails, ip)
}
