// Package ui 是一个本机小控制台：把 farm 的 CLI 能力包成浏览器界面。
//
// 它自己不碰数据库、不碰 hub 协议，全部通过 internal/cli 的 REST 客户端走，
// 所以 UI 里看到的和 `farm ls` / `farm run` 看到的是同一份真相。
// 默认只监听 127.0.0.1 —— 这是个能远程执行命令的东西，不该随手开到公网上。
package ui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spengdada/farm/internal/cli"
	"github.com/spengdada/farm/internal/kit"
	"github.com/spengdada/farm/internal/nodeos"
	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
	"github.com/spengdada/farm/internal/secure"
	"github.com/spengdada/farm/internal/svcctl"
)

//go:embed assets
var assets embed.FS

// Version 由 cmd/farm 注入，界面上显示。
var Version = "dev"

// Options 是 farm ui 的启动参数。
type Options struct {
	Addr string
	Open bool
	// Token 是 API Bearer token；为空则自动生成。
	Token string
	// Password 是登录密码；为空时读取密码文件，没有就生成一个短密码并保存。
	Password string
	// ConfigPath 是 cli.yaml 路径；空则用 ~/.farm/cli.yaml。
	ConfigPath string
	// AllowedHosts 是额外允许的 Host（非回环部署时用）。为空则只认 localhost。
	AllowedHosts []string
	// Stop 关闭时触发优雅退出；服务模式下由 SCM / systemd 关闭。
	Stop <-chan struct{}
	// ServiceMode 表示当前进程由 SCM / systemd 拉起，停止要走服务控制。
	ServiceMode bool
}

type server struct {
	cfgPath      string
	passwordPath string
	client       atomic.Pointer[cli.Client]
	files        http.Handler
	loginHTML    []byte
	auth         *auth

	// 前台实例的停止通道与一次性令牌；服务模式下停止仍走 svcctl。
	instanceToken string
	serviceMode   bool
	stop          func()

	// 舰队滚动升级的后台状态（GET /api/fleet/update 轮询）。
	fleet *fleetUpdate

	// 当前版本 / GitHub 最新版本检查缓存。零值可用。
	versionMu    sync.Mutex
	versionAt    time.Time
	versionValue versionCheckInfo

	// 实际监听地址与是否回环，设置页安全说明动态渲染用。
	addr     string
	loopback bool
}

// cli 返回当前生效的客户端。
func (s *server) cli() *cli.Client { return s.client.Load() }

// Run 起 UI 并阻塞。addr 形如 127.0.0.1:8787。
func Run(opt Options) error {
	host, _, err := net.SplitHostPort(opt.Addr)
	if err != nil {
		return fmt.Errorf("--addr 不合法: %w", err)
	}
	token := strings.TrimSpace(opt.Token)
	password := strings.TrimSpace(opt.Password)
	if !loopbackHost(host) {
		if token == "" {
			return errors.New("--addr 不是回环地址时必须显式传 --token，否则拒绝启动")
		}
		if len(opt.AllowedHosts) == 0 {
			return errors.New("--addr 不是回环地址时必须同时给 --allow-host " + host + "，否则所有请求都会被 Host 白名单挡掉")
		}
	}
	if token == "" {
		token, err = randomToken()
		if err != nil {
			return fmt.Errorf("生成 UI token 失败: %w", err)
		}
	}
	if len(token) < 16 {
		return errors.New("--token 至少 16 个字符")
	}

	cfgPath := strings.TrimSpace(opt.ConfigPath)
	if cfgPath == "" {
		cfgPath = cli.DefaultConfigPath()
	}
	passwordPath := PasswordPath(cfgPath)
	if password != "" {
		if len(password) < MinPasswordLen {
			return fmt.Errorf("--password 至少 %d 个字符", MinPasswordLen)
		}
		if err := WritePassword(passwordPath, password); err != nil {
			return fmt.Errorf("保存登录密码: %w", err)
		}
	} else {
		stored, ok, err := ReadPassword(passwordPath)
		if err != nil {
			return fmt.Errorf("读取登录密码: %w", err)
		}
		if ok {
			password = stored
		} else {
			password, err = GeneratePassword()
			if err != nil {
				return fmt.Errorf("生成登录密码失败: %w", err)
			}
			if err := WritePassword(passwordPath, password); err != nil {
				return fmt.Errorf("保存默认登录密码: %w", err)
			}
		}
	}
	if len(password) < MinPasswordLen {
		return fmt.Errorf("密码文件里的密码太短，至少 %d 个字符", MinPasswordLen)
	}

	cfg, err := cli.LoadConfig(cfgPath)
	if err != nil && !errors.Is(err, cli.ErrNoHubEndpoint) && !errors.Is(err, cli.ErrNoAdminToken) {
		return err
	}
	var c *cli.Client
	if len(cfg.Endpoints()) > 0 && cfg.Token != "" {
		c, err = cli.NewClient(cfg)
		if err != nil {
			return err
		}
	}

	ln, err := net.Listen("tcp", opt.Addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", opt.Addr, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	a := newAuthWithPassword(token, password, port, opt.AllowedHosts...)
	sessionPath := filepath.Join(filepath.Dir(passwordPath), "ui-sessions.json")
	if err := a.loadSessions(sessionPath); err != nil {
		log.Printf("读取登录会话失败（本次启动需要重新登录）：%v", err)
	}

	display := net.JoinHostPort(displayHost(host), strconv.Itoa(port))
	url := "http://" + display

	// 写实例记录：前台模式下这是 `farm ui stop` 唯一的入口；服务模式也写，
	// 用于面板显示 PID，但停止仍交给 SCM / systemd。
	instToken, err := randomToken()
	if err != nil {
		return fmt.Errorf("生成实例令牌失败: %w", err)
	}
	instancePath := InstancePath(cfgPath)
	mode := "interactive"
	if opt.ServiceMode {
		mode = "service"
	}
	rec := instanceRecord{
		PID: os.Getpid(), Addr: display, Token: instToken,
		Version: Version, Mode: mode, StartedAt: time.Now().Format(time.RFC3339),
	}
	if err := writeInstance(instancePath, rec); err != nil {
		log.Printf("写实例记录失败（farm ui stop 将不可用）：%v", err)
	} else {
		defer removeInstance(instancePath, os.Getpid())
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(stopCh) }) }

	s := &server{
		cfgPath: cfgPath, passwordPath: passwordPath,
		auth: a, instanceToken: instToken,
		serviceMode: opt.ServiceMode, stop: stop,
		fleet: newFleetUpdate(),
		addr:  net.JoinHostPort(host, strconv.Itoa(port)), loopback: loopbackHost(host),
	}
	s.client.Store(c)
	sub, _ := fs.Sub(assets, "assets")
	s.files = http.FileServer(http.FS(sub))
	if b, err := fs.ReadFile(sub, "login.html"); err == nil {
		s.loginHTML = b
	}

	log.Printf("farm ui 已在 %s 启动（Ctrl+C 结束，或 farm ui stop）", url)
	log.Printf("登录密码：%s（查看：farm ui password）", password)
	log.Printf("登录页：%s/login（密码文件：%s）", url, passwordPath)
	if opt.Open {
		go openBrowser(url + "/login")
	}
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-stopCh
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	if opt.Stop != nil {
		go func() {
			<-opt.Stop
			stop()
		}()
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// loopbackHost 判断 --addr 的 host 部分是不是回环。
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// displayHost 把通配地址换成本机地址，方便打印浏览器链接。
func displayHost(host string) string {
	if host == "" || host == "0.0.0.0" || host == "::" {
		return "127.0.0.1"
	}
	return host
}

func openBrowser(url string) {
	time.Sleep(300 * time.Millisecond)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/logout", s.handleLogout)
	assets := http.StripPrefix("/assets/", s.files)
	mux.Handle("GET /assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 面板升级后同路径资源的字节会变，禁用缓存避免浏览器继续用旧 CSS/JS。
		w.Header().Set("Cache-Control", "no-store")
		assets.ServeHTTP(w, r)
	}))

	api := func(h http.HandlerFunc) http.Handler { return s.auth.requireAPI(h) }
	apiLive := func(h http.HandlerFunc) http.Handler {
		return api(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.cli() == nil {
				writeErr(w, http.StatusConflict, "尚未接入 hub：请先在本机终端运行 farm login")
				return
			}
			h(w, r)
		}))
	}

	mux.Handle("GET /api/session", api(s.handleSession))
	mux.Handle("GET /api/version/check", api(s.handleVersionCheck))
	mux.Handle("POST /api/password", api(s.handlePasswordChange))
	mux.Handle("GET /api/overview", apiLive(s.handleOverview))
	mux.Handle("GET /api/metrics", apiLive(s.handleMetrics))
	mux.Handle("GET /api/audit", apiLive(s.handleAudit))
	mux.Handle("GET /api/jobs", apiLive(s.handleJobs))
	mux.Handle("POST /api/jobs/gc", apiLive(s.handleJobsGC))
	mux.Handle("GET /api/job", apiLive(s.handleJob))
	mux.Handle("POST /api/job/resolve", apiLive(s.handleJobResolve))
	mux.Handle("GET /api/watch", apiLive(s.handleWatch))
	mux.Handle("POST /api/run", apiLive(s.handleRun))
	mux.Handle("POST /api/dispatch", apiLive(s.handleDispatch))
	mux.Handle("POST /api/cancel", apiLive(s.handleCancel))
	mux.Handle("POST /api/node/{id}", apiLive(s.handleNodePatch))
	mux.Handle("DELETE /api/node/{id}", apiLive(s.handleNodeDelete))
	mux.Handle("POST /api/node/{id}/{action}", apiLive(s.handleNodeAction))
	mux.Handle("POST /api/nodes", apiLive(s.handleAddNode))
	mux.Handle("GET /api/node/{id}/kit", apiLive(s.handleNodeKit))
	mux.Handle("POST /api/node/{id}/kit/dir", apiLive(s.handleNodeKitDir))
	mux.Handle("POST /api/reload", apiLive(s.handleReload))
	mux.Handle("GET /api/mcp/status", apiLive(s.handleMCPStatus))
	mux.Handle("GET /api/mcp/clients", apiLive(s.handleMCPClients))
	mux.Handle("POST /api/mcp/clients/{id}/toggle", apiLive(s.handleMCPClientToggle))
	mux.Handle("POST /api/mcp/clients/{id}/revoke", apiLive(s.handleMCPClientRevoke))
	mux.Handle("GET /api/mcp/grants", apiLive(s.handleMCPGrants))
	mux.Handle("POST /api/mcp/grants", apiLive(s.handleMCPGrantAdd))
	mux.Handle("DELETE /api/mcp/grants/{id}", apiLive(s.handleMCPGrantDelete))
	mux.Handle("GET /api/mcp/workspaces", apiLive(s.handleMCPWorkspaces))
	mux.Handle("GET /api/mcp/local-workspaces", apiLive(s.handleMCPLocalWorkspaces))
	mux.Handle("POST /api/mcp/local-workspaces", apiLive(s.handleMCPLocalWorkspaceSave))
	mux.Handle("DELETE /api/mcp/local-workspaces/{id}", apiLive(s.handleMCPLocalWorkspaceDelete))
	mux.Handle("GET /api/mcp/audit", apiLive(s.handleMCPAudit))
	mux.Handle("POST /api/mcp/compat", apiLive(s.handleMCPCompatToggle))
	mux.Handle("GET /api/service", apiLive(s.handleService))
	mux.Handle("POST /api/service", apiLive(s.handleServiceAction))
	mux.Handle("GET /api/fleet/update", apiLive(s.handleFleetUpdateGet))
	mux.Handle("POST /api/fleet/update", apiLive(s.handleFleetUpdateStart))
	mux.HandleFunc("POST /api/instance/stop", s.handleInstanceStop)
	mux.HandleFunc("GET /api/instance/ping", s.handleInstancePing)
	return s.auth.hostGuard(s.auth.originGuard(securityHeaders(logRequests(mux))))
}

// handleIndex 负责 ?t= 换 Cookie；没登录就送到登录页。
func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if t := r.URL.Query().Get("t"); t != "" {
		s.auth.exchange(w, r, t)
		return
	}
	if !s.auth.validSession(r) {
		target := "/login"
		if th := r.URL.Query().Get("theme"); th == "dark" || th == "light" {
			target += "?theme=" + th
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.files.ServeHTTP(w, r)
}

// handleLoginPage 只发登录页；已登录则直接回控制台。
func (s *server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.auth.validSession(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if len(s.loginHTML) == 0 {
		writeErr(w, http.StatusInternalServerError, "登录页未打包")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(s.loginHTML)
}

type loginReq struct {
	Password string `json:"password"`
	Remember bool   `json:"remember"`
}

// handleLogin 把登录页提交的密码换成 HttpOnly 会话 Cookie。
func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	if req.Password == "" || len(req.Password) > 512 {
		writeErr(w, http.StatusBadRequest, "请输入登录密码")
		return
	}
	if code, msg := s.auth.checkPassword(r, req.Password); code != 0 {
		writeErr(w, code, msg)
		return
	}
	if !s.auth.issueSession(w, r, req.Remember) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleLogout 撤销服务端会话并清 Cookie；没登录也返回成功，避免前端卡住。
func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.auth.revokeSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleSession 给前端确认会话是否还有效，不碰 hub。
func (s *server) handleSession(w http.ResponseWriter, r *http.Request) {
	pwLen, weak := 0, true
	if s.auth != nil {
		pwLen, weak = s.auth.passwordStrength()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"user":          "管理员",
		"configured":    s.cli() != nil,
		"read_only":     false,
		"version":       Version,
		"addr":          s.addr,
		"loopback":      s.loopback,
		"password_len":  pwLen,
		"password_weak": weak,
	})
}

type passwordChangeReq struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// handlePasswordChange 校验当前密码后落盘新密码，并撤销所有旧会话。
func (s *server) handlePasswordChange(w http.ResponseWriter, r *http.Request) {
	var req passwordChangeReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	if req.OldPassword == "" || req.NewPassword == "" {
		writeErr(w, http.StatusBadRequest, "当前密码和新密码都要填")
		return
	}
	if len(req.NewPassword) < MinPasswordLen {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("新密码至少 %d 个字符", MinPasswordLen))
		return
	}
	if req.NewPassword == req.OldPassword {
		writeErr(w, http.StatusBadRequest, "新密码不能和当前密码一样")
		return
	}
	if code, msg := s.auth.checkPassword(r, req.OldPassword); code != 0 {
		writeErr(w, code, msg)
		return
	}
	if s.passwordPath == "" {
		writeErr(w, http.StatusInternalServerError, "没有配置密码文件")
		return
	}
	if err := WritePassword(s.passwordPath, req.NewPassword); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存新密码失败："+err.Error())
		return
	}
	s.auth.setPassword(req.NewPassword)
	s.auth.revokeAllSessions()
	if !s.auth.issueSession(w, r, true) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self'; "+
				"script-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// logRequests 只记 API 和错误，静态资源不刷屏。
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t0 := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/overview" {
			log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(t0).Round(time.Millisecond))
		}
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

// ---------------------------------------------------------------------------
// 总览
// ---------------------------------------------------------------------------

type overview struct {
	Hubs      []cli.HubProbe      `json:"hubs"`
	Nodes     []protocol.NodeView `json:"nodes"`
	Dispatch  cli.DispatchStatus  `json:"dispatch"`
	Active    string              `json:"active"`
	Version   string              `json:"version"`
	ReadOnly  bool                `json:"read_only"`
	AllowExec bool                `json:"allow_exec"`
	At        time.Time           `json:"at"`
}

func (s *server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	eps := s.cli().Endpoints()
	hubs := make([]cli.HubProbe, len(eps))
	done := make(chan struct{}, len(eps))
	for i, ep := range eps {
		go func(i int, ep string) {
			hubs[i] = s.cli().Probe(ctx, ep)
			done <- struct{}{}
		}(i, ep)
	}
	for range eps {
		<-done
	}
	nodes, err := s.cli().ListAllNodes(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到节点表："+err.Error())
		return
	}
	dispatch, derr := s.cli().DispatchStatus(ctx)
	if derr != nil {
		dispatch = cli.DispatchStatus{State: "unknown"}
	}
	writeJSON(w, http.StatusOK, overview{
		Hubs: hubs, Nodes: nodes, Dispatch: dispatch, Active: s.cli().Active(), Version: Version,
		ReadOnly: false, AllowExec: true, At: time.Now(),
	})
}

// ---------------------------------------------------------------------------
// 指标 / 审计
// ---------------------------------------------------------------------------

// handleMetrics 代理 hub 的 /v1/metrics，前端只读展示。
func (s *server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	m, err := s.cli().Metrics(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到运行指标："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// handleAudit 代理 hub 的 /v1/audit。游标是 id（倒序），前端「加载更多」带
// 上一页最后一条的 id 即可，不用 offset——翻页时新审计不会造成重复或漏行。
func (s *server) handleAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	node := strings.TrimSpace(q.Get("node"))
	action := strings.TrimSpace(q.Get("action"))
	caller := strings.TrimSpace(q.Get("caller"))
	limit := queryInt(r, "limit", 100, 1, 500)
	var before int64
	if v := q.Get("before"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			before = n
		}
	}
	var since, until time.Time
	for _, kv := range []struct {
		key string
		dst *time.Time
	}{{"since", &since}, {"until", &until}} {
		if v := strings.TrimSpace(q.Get(kv.key)); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeErr(w, http.StatusBadRequest, kv.key+" 必须是 RFC3339 时间")
				return
			}
			*kv.dst = t
		}
	}
	if !since.IsZero() && !until.IsZero() && since.After(until) {
		writeErr(w, http.StatusBadRequest, "起始时间不能晚于结束时间")
		return
	}
	rows, next, err := s.cli().AuditFiltered(r.Context(), node, action, caller, since, until, limit, before)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到审计："+err.Error())
		return
	}
	// 写侧已经脱敏；读侧再兜一道，老库里存过的原样也能挡住。
	for i := range rows {
		rows[i].Target = redact.Text(rows[i].Target)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": rows, "next_before": next, "loaded": len(rows),
	})
}

// ---------------------------------------------------------------------------
// 任务
// ---------------------------------------------------------------------------

func (s *server) handleJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	node := q.Get("node")
	status := strings.TrimSpace(q.Get("status"))
	keyword := strings.TrimSpace(q.Get("q"))
	limit := queryInt(r, "limit", 50, 1, 200)
	page := queryInt(r, "page", 1, 1, 10000)

	var since, until time.Time
	for _, kv := range []struct {
		key string
		dst *time.Time
	}{{"since", &since}, {"until", &until}} {
		if v := strings.TrimSpace(q.Get(kv.key)); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeErr(w, http.StatusBadRequest, kv.key+" 必须是 RFC3339 时间")
				return
			}
			*kv.dst = t
		}
	}
	if !since.IsZero() && !until.IsZero() && since.After(until) {
		writeErr(w, http.StatusBadRequest, "起始时间不能晚于结束时间")
		return
	}

	js, total, hasMore, truncated, err := s.listJobsFiltered(r.Context(), node, status, keyword, since, until, limit, page)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到任务表："+err.Error())
		return
	}
	if js == nil {
		js = []protocol.JobView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": js, "page": page, "limit": limit, "total": total,
		"has_more": hasMore, "truncated": truncated,
	})
}

// jobFilterScanCap 是关键词/时间筛选时最多回看的任务数。超过后只返回
// 最近这一段的结果，并在响应里标 truncated，前端负责提示，避免把 hub 拖死。
const (
	jobFilterScanCap  = 2000
	jobFilterPageSize = 500
)

// listJobsFiltered 在 UI 侧完成关键词与时间过滤，兼容还不支持这些参数的旧 hub。
// 没有关键词/时间条件时仍走单次分页请求，保持原来的开销。
func (s *server) listJobsFiltered(ctx context.Context, node, status, keyword string, since, until time.Time, limit, page int) ([]protocol.JobView, int, bool, bool, error) {
	if keyword == "" && since.IsZero() && until.IsZero() {
		js, total, hasMore, err := s.cli().ListJobsPageStatus(ctx, node, status, limit, page)
		return js, total, hasMore, false, err
	}
	first, rawTotal, err := s.cli().ListJobsPageOffset(ctx, node, status, jobFilterPageSize, 0)
	if err != nil {
		return nil, 0, false, false, err
	}
	pages := (rawTotal + jobFilterPageSize - 1) / jobFilterPageSize
	maxPages := jobFilterScanCap / jobFilterPageSize
	truncated := pages > maxPages
	if pages > maxPages {
		pages = maxPages
	}
	chunks := make([][]protocol.JobView, pages)
	if pages > 0 {
		chunks[0] = first
	}
	// 逐页扫描旧 hub 不支持关键词，只能拉回最近 N 条自己过滤；
	// 用 4 路并发把 5 秒的串行等待压到一个 RTT 量级。
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	var mu sync.Mutex
	var firstErr error
	for i := 1; i < pages; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			chunk, _, err := s.cli().ListJobsPageOffset(ctx, node, status, jobFilterPageSize, i*jobFilterPageSize)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			chunks[i] = chunk
		}(i)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, 0, false, false, firstErr
	}
	var all []protocol.JobView
	for _, chunk := range chunks {
		all = append(all, chunk...)
	}
	needle := strings.ToLower(keyword)
	filtered := make([]protocol.JobView, 0, len(all))
	for _, j := range all {
		if !since.IsZero() && j.CreatedAt.Before(since) {
			continue
		}
		if !until.IsZero() && !j.CreatedAt.Before(until) {
			continue
		}
		if needle != "" {
			hay := strings.ToLower(j.JobID + "\n" + j.TargetNode + "\n" + j.Cmd + "\n" + j.Summary)
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		filtered = append(filtered, j)
	}
	total := len(filtered)
	start := (page - 1) * limit
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	return filtered[start:end], total, end < total, truncated, nil
}

// handleJobsGC 清理终态历史。先 dry-run 看命中数，再由调用方 confirm=true 真删。
func (s *server) handleJobsGC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun        *bool    `json:"dry_run"`
		Confirm       bool     `json:"confirm"`
		OlderThanDays int      `json:"older_than_days"`
		All           bool     `json:"all"`
		Statuses      []string `json:"statuses"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	if !dryRun && !req.Confirm {
		writeErr(w, http.StatusBadRequest, "实际清理必须显式传 confirm=true")
		return
	}
	if !req.All {
		if req.OlderThanDays <= 0 {
			req.OlderThanDays = 7
		}
		if req.OlderThanDays > 3650 {
			writeErr(w, http.StatusBadRequest, "保留天数过大")
			return
		}
	}
	if len(req.Statuses) == 0 {
		req.Statuses = []string{"done", "failed"}
	}
	for _, st := range req.Statuses {
		if st != "done" && st != "failed" {
			writeErr(w, http.StatusBadRequest, "只能清理 done / failed；unknown 必须人工处置")
			return
		}
	}
	minutes := req.OlderThanDays * 24 * 60
	if req.All {
		minutes = 0
	}
	out, err := s.cli().GCJobs(r.Context(), protocol.JobGCRequest{
		OlderThanMinutes: minutes,
		All:              req.All,
		Statuses:         req.Statuses,
		DryRun:           dryRun,
		Confirm:          req.Confirm,
	})
	if err != nil && req.All && strings.Contains(err.Error(), "unknown field") {
		// 过渡期兼容旧 hub：它不认识 all 字段，只能按 1 分钟窗尽量覆盖全部。
		out, err = s.cli().GCJobs(r.Context(), protocol.JobGCRequest{
			OlderThanMinutes: 1,
			Statuses:         req.Statuses,
			DryRun:           dryRun,
			Confirm:          req.Confirm,
		})
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "清理失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"candidates": out.Candidates, "deleted": out.Deleted, "dry_run": out.DryRun,
	})
}

// handleJobResolve 人工处置 unknown：done / failed / retry。
func (s *server) handleJobResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     string `json:"id"`
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	switch req.Action {
	case "done", "failed", "retry":
	default:
		writeErr(w, http.StatusBadRequest, "action 只能是 done / failed / retry")
		return
	}
	if req.ID == "" {
		writeErr(w, http.StatusBadRequest, "缺任务 ID")
		return
	}
	if len(req.Note) > 500 {
		writeErr(w, http.StatusBadRequest, "处置说明不能超过 500 字")
		return
	}
	if _, err := s.cli().GetJobAnywhere(r.Context(), req.ID); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	out, err := s.cli().ResolveJob(r.Context(), req.ID, req.Action, req.Note)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": out})
}

func queryInt(r *http.Request, name string, def, min, max int) int {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min {
		return def
	}
	if n > max {
		return max
	}
	return n
}

func (s *server) handleJob(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺 id")
		return
	}
	ctx := r.Context()
	j, err := s.cli().GetJobAnywhere(ctx, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	j.Cmd = redact.Text(j.Cmd)
	j.Summary = redact.Text(j.Summary)
	lg, _ := s.cli().FetchLog(ctx, id)
	writeJSON(w, http.StatusOK, map[string]any{"job": j, "output": redact.Text(lg)})
}

// handleWatch 用 SSE 把一条任务从「跑到完」的日志增量推给浏览器。
// 轮询在服务端做，浏览器只收事件——省得前端自己算 diff。
func (s *server) handleWatch(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺 id")
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "连接不支持流式输出")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// SSE 的断线续传：浏览器重连会带 Last-Event-ID，手工重连可以写 ?since=。
	// id 就是脱敏后日志的字节偏移，重连时从断点继续，不重发已经看过的内容。
	since := 0
	if v := r.URL.Query().Get("since"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			since = n
		}
	}
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			since = n
		}
	}
	fmt.Fprint(w, "retry: 2000\n\n")

	send := func(ev string, id int, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", id, ev, b)
		fl.Flush()
	}

	ctx := r.Context()
	deadline := time.Now().Add(30 * time.Minute)
	lastLen := since
	lastStatus := protocol.JobStatus("")
	lastPing := time.Now()

	for {
		j, err := s.cli().GetJobAnywhere(ctx, id)
		if err != nil {
			send("fail", lastLen, map[string]string{"error": err.Error()})
			return
		}
		if j.Status != lastStatus {
			lastStatus = j.Status
			j.Cmd = redact.Text(j.Cmd)
			j.Summary = redact.Text(j.Summary)
			send("job", lastLen, j)
		}
		if lg, err := s.cli().FetchLog(ctx, id); err == nil {
			clean := redact.Text(lg)
			if lastLen > len(clean) {
				// 日志被轮转/清空过，游标失效，从头再发一遍。
				lastLen = 0
			}
			if len(clean) > lastLen {
				send("out", len(clean), map[string]string{"chunk": clean[lastLen:]})
				lastLen = len(clean)
			}
		}
		switch j.Status {
		case protocol.Done, protocol.Failed, protocol.Unknown:
			send("end", lastLen, j)
			return
		}
		if time.Now().After(deadline) {
			send("fail", lastLen, map[string]string{"error": "看太久了，先停一下"})
			return
		}
		if time.Since(lastPing) > 15*time.Second {
			// 注释帧当心跳，避免反向代理把长时间没输出的连接掐掉。
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
			lastPing = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

type runReq struct {
	Node     string `json:"node"`
	Cmd      string `json:"cmd"`
	Cwd      string `json:"cwd"`
	Timeout  int    `json:"timeout"`
	Priority int    `json:"priority"`
	Yes      bool   `json:"yes"`
	Async    bool   `json:"async"`
}

func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	var req runReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	req.Cmd = strings.TrimSpace(req.Cmd)
	if req.Node == "" || req.Cmd == "" {
		writeErr(w, http.StatusBadRequest, "节点和命令都得填")
		return
	}
	ctx := r.Context()

	// auto:* 是「自动派发」：不在本机 PinTo，交给 hub 从所有池里挑一台
	// 同系统、在线、有槽位的空闲设备。pool="*" 是 hub 侧的通配约定。
	autoOS := ""
	if strings.HasPrefix(req.Node, "auto:") {
		autoOS = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(req.Node, "auto:")))
		if autoOS != "windows" && autoOS != "linux" {
			writeErr(w, http.StatusBadRequest, "自动派发只支持 Windows / Linux")
			return
		}
	} else if _, found, scanned := s.cli().PinTo(ctx, req.Node); !found && scanned {
		// 先看这台机器在不在线：不在线就让 hub 白排 300 秒，界面上只会显示「提交中」。
		writeErr(w, http.StatusConflict, "节点 "+req.Node+" 在所有 hub 上都不在线")
		return
	}

	priority := req.Priority
	if priority == 3 {
		// 普通优先级不显式发送，兼容还没升级的 0.2.1 hub。
		priority = 0
	}
	submit := protocol.SubmitRequest{
		Kind:          protocol.KindShell,
		Cmd:           req.Cmd,
		Cwd:           req.Cwd,
		TimeoutSec:    req.Timeout,
		Priority:      priority,
		ConfirmDanger: req.Yes,
	}
	if autoOS != "" {
		submit.Pool = "*"
		submit.ClientOS = autoOS
	} else {
		submit.TargetNode = req.Node
	}
	resp, err := s.cli().Submit(ctx, submit)
	if err != nil {
		// 高危门禁的拒绝是 403 + 「确认执行请加 --yes」，把它单独标出来让前端弹确认。
		if strings.Contains(err.Error(), "--yes") {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "needs_confirm": true})
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	node := resp.NodeID
	if node == "" {
		node = req.Node
	}
	writeJSON(w, http.StatusOK, map[string]any{"job_id": resp.JobID, "node": node, "deduped": resp.Deduped})
}

// handleDispatch 开关全局任务分摊。off 只进入 draining，hub 会等存量池任务跑完。
func (s *server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	switch body.Action {
	case "on", "off":
	default:
		writeErr(w, http.StatusBadRequest, "action 只能是 on / off")
		return
	}
	st, err := s.cli().SetDispatch(r.Context(), body.Action)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleCancel 撤掉一条还没跑完的任务。任务可能在任何一台 hub 上，
// 先用 GetJobAnywhere 把客户端钉到「管这条任务」的那台，再发 cancel。
func (s *server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺 id")
		return
	}
	ctx := r.Context()
	if _, err := s.cli().GetJobAnywhere(ctx, id); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.cli().Cancel(ctx, id); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job_id": id})
}

// ---------------------------------------------------------------------------
// 节点管理 / 配置
// ---------------------------------------------------------------------------

// addNodeReq 是「添加设备」向导的输入。没有设备类型了：只需要系统，
// 任务位、任务池和任务派发强度都可以在这张设置页上直接改。
// id 留空就按系统自动取下一个空闲编号（Windows → pcN，Linux → workN）。
type addNodeReq struct {
	ID               string   `json:"id"`
	Alias            string   `json:"alias"`
	OS               string   `json:"os"`    // windows | linux
	Class            string   `json:"class"` // 旧面板兼容字段，不入新流程
	VIP              int      `json:"vip"`
	MaxSlots         int      `json:"max_slots"`
	Pools            []string `json:"pools"`
	Dirs             []string `json:"dirs"`
	Note             string   `json:"note"`
	DispatchStrength string   `json:"dispatch_strength"` // low | default | high
}

// handleAddNode 把「填设置 → 拿安装包」压成一次请求。
func (s *server) handleAddNode(w http.ResponseWriter, r *http.Request) {
	var req addNodeReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	req.Alias = strings.TrimSpace(req.Alias)
	osName := strings.ToLower(strings.TrimSpace(req.OS))
	if osName == "" && req.Class != "" {
		// 旧面板还发 class；映射到系统，避免升级瞬间的浏览器缓存 400。
		if req.Class == "windows" {
			osName = "windows"
		} else {
			osName = "linux"
		}
	}
	spec, ok := nodeos.Lookup(osName)
	if !ok {
		writeErr(w, http.StatusBadRequest, "os 只能是 windows 或 linux")
		return
	}
	osName = spec.OS
	slots, pools := spec.Slots, []string{}
	if req.MaxSlots > 0 {
		slots = req.MaxSlots
	}
	if len(req.Pools) > 0 {
		pools = req.Pools
	}
	dirs := req.Dirs
	if len(dirs) == 0 {
		dirs = []string{spec.Dir}
	}
	strength := strings.ToLower(strings.TrimSpace(req.DispatchStrength))
	if strength == "" {
		strength = "default"
	}
	switch strength {
	case "low", "default", "high":
	default:
		writeErr(w, http.StatusBadRequest, "dispatch_strength 只能是 low / default / high")
		return
	}

	ctx := r.Context()
	id := strings.TrimSpace(req.ID)
	if id == "" {
		nodes, err := s.cli().ListAllNodes(ctx)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "拿不到节点表："+err.Error())
			return
		}
		ids := make([]string, 0, len(nodes))
		for _, n := range nodes {
			ids = append(ids, n.NodeID)
		}
		id = nodeos.NextID(spec, ids)
	}
	if req.Alias == "" {
		req.Alias = nodeos.DefaultAlias(spec, id)
	}

	body := map[string]any{
		"id": id, "alias": req.Alias, "pools": pools, "max_slots": slots,
		"allowed_dirs": dirs, "note": req.Note, "dispatch_strength": strength,
	}
	if req.VIP > 0 {
		body["vip"] = req.VIP
	}
	res, err := s.cli().AddNode(ctx, body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	// 令牌不回浏览器：安装包里已经带了，前端不需要也不该看到第二份明文。
	delete(res, "token")
	res["os"] = osName
	writeJSON(w, http.StatusOK, res)
}

// handleNodeKit 现场生成安装包并转发给浏览器。
//
// 本机有 kit-assets 时优先本地拼包：只向 hub 取一份 kit.Spec，20MB 的
// agent / EasyTier 二进制不再经 hub 中转。资产找不到时才回落到旧行为
// （hub 生成、流式转发）。
func (s *server) handleNodeKit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	osName := kitOS(r.URL.Query().Get("os"))
	ctx := r.Context()
	if assets := findKitAssets(); assets != "" {
		if f, cleanup, err := s.buildLocalKit(ctx, id, osName, assets); err == nil {
			defer cleanup()
			defer f.Close()
			ext := ".zip"
			ct := "application/zip"
			if osName == "linux" {
				ext, ct = ".tar.gz", "application/gzip"
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Content-Disposition", `attachment; filename="farm-kit-`+id+ext+`"`)
			w.Header().Set("Cache-Control", "no-store")
			if st, err := f.Stat(); err == nil {
				w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, f)
			return
		} else {
			log.Printf("本地产包失败，回退 hub 生成：%v", err)
		}
	}
	rc, err := s.cli().OpenKit(ctx, id, osName)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	defer rc.Close()
	ext := ".zip"
	if osName == "linux" {
		ext = ".tar.gz"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="farm-kit-`+id+ext+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

// handleNodeKitDir 把安装包展开成文件夹，写到本机桌面。
// 这是写盘操作，路由上已经套了登录鉴权。
func (s *server) handleNodeKitDir(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	osName := kitOS(r.URL.Query().Get("os"))
	assets := findKitAssets()
	if assets == "" {
		writeErr(w, http.StatusConflict, "本机没有 kit-assets，无法生成文件夹，请用压缩包下载")
		return
	}
	ctx := r.Context()
	spec, err := s.cli().KitSpec(ctx, id, osName)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到安装参数："+err.Error())
		return
	}
	payload, err := (&kit.Builder{AssetsDir: assets}).Prepare(*spec)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "生成安装包失败："+err.Error())
		return
	}
	dest, err := defaultDesktopDir()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	base := strings.TrimSpace(payload.Name)
	if base == "" {
		base = "装机包-" + id
	}
	// 文件夹名沿用包名；重名时由这里先挑一个带 -2/-3 后缀的新名字。
	payload.Name = uniqueKitDirName(dest, base)
	path, err := payload.WriteTo(dest, "dir")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "写入桌面失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": path})
}

// buildLocalKit 用本机 kit-assets 现拼安装包，落到临时目录后返回文件句柄。
// cleanup 负责删临时目录；调用方要等响应写完再执行。
func (s *server) buildLocalKit(ctx context.Context, id, osName, assets string) (*os.File, func(), error) {
	spec, err := s.cli().KitSpec(ctx, id, osName)
	if err != nil {
		return nil, nil, err
	}
	payload, err := (&kit.Builder{AssetsDir: assets}).Prepare(*spec)
	if err != nil {
		return nil, nil, err
	}
	tmp, err := os.MkdirTemp("", "farm-kit-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	format := "zip"
	if osName == "linux" {
		format = "tar.gz"
	}
	path, err := payload.WriteTo(tmp, format)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return f, cleanup, nil
}

// kitOS 把查询参数收敛成 windows / linux，缺省按 windows。
func kitOS(raw string) string {
	if strings.ToLower(strings.TrimSpace(raw)) == "linux" {
		return "linux"
	}
	return "windows"
}

// findKitAssets 按约定顺序找本机资产目录：
// FARM_KIT_ASSETS → 可执行文件同目录 kit-assets → 当前目录 kit-assets。
func findKitAssets() string {
	var candidates []string
	if v := strings.TrimSpace(os.Getenv("FARM_KIT_ASSETS")); v != "" {
		candidates = append(candidates, v)
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "kit-assets"))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "kit-assets"))
	}
	for _, c := range candidates {
		if abs, err := filepath.Abs(c); err == nil {
			c = abs
		}
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	return ""
}

// defaultDesktopDir 返回当前用户的桌面目录，不存在就创建。
func defaultDesktopDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("找不到当前用户的主目录，无法定位桌面")
	}
	dir := filepath.Join(home, "Desktop")
	if od := strings.TrimSpace(os.Getenv("OneDrive")); od != "" {
		if c := filepath.Join(od, "Desktop"); isExistingDir(c) {
			dir = c
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("创建桌面目录 %s 失败: %w", dir, err)
	}
	return dir, nil
}

func isExistingDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// uniqueKitDirName 在 destDir 下找一个不冲突的文件夹名：原名、-2、-3……
func uniqueKitDirName(destDir, base string) string {
	name := base
	for i := 2; ; i++ {
		_, err := os.Stat(filepath.Join(destDir, name))
		if err != nil {
			// 不存在就用它；权限之类的其他错误交给 WriteTo 报出来。
			return name
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

func (s *server) handleNodeAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	action := r.PathValue("action")
	switch action {
	case "drain", "undrain", "disable", "enable":
	default:
		writeErr(w, http.StatusBadRequest, "未知动作 "+action)
		return
	}
	if err := s.cli().SetAdminState(r.Context(), id, action); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node": id, "action": action})
}

func (s *server) handleNodeDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.cli().DeleteNode(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadGateway, "删除失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": id})
}

func (s *server) handleNodePatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var p cli.NodePatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	res, err := s.cli().PatchNode(r.Context(), id, p)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	out := map[string]any{"ok": true, "node": id}
	// 只有轮换令牌时 hub 才回明文；普通编辑不会带 token 字段。
	if tok, ok := res["token"].(string); ok && tok != "" {
		out["token"] = tok
		out["warning"] = "令牌已更换，这台机器必须重装 agent 才能重新上线"
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleReload(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	res, err := s.cli().Reload(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	res["hub"] = s.cli().Active()
	writeJSON(w, http.StatusOK, res)
}

// ---------------------------------------------------------------------------
// 控制台服务
// ---------------------------------------------------------------------------

type serviceState struct {
	svcctl.Status
	Manageable  bool   `json:"manageable"`
	Interactive bool   `json:"interactive"`
	PID         int    `json:"pid,omitempty"`
	URL         string `json:"url"`
	Hint        string `json:"hint,omitempty"`
}

// installUIService 用当前可执行文件注册 farm-ui 服务。
// 以命令行方式运行时「开机自启」要先把控制台注册成系统服务；Windows 需要管理员。
func (s *server) installUIService() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("找不到当前可执行文件：%w", err)
	}
	logPath := filepath.Join(filepath.Dir(s.passwordPath), "ui-service.log")
	cmd := exec.Command(exe, "ui", "--service", "install",
		"--addr", s.addr, "--config", s.cfgPath, "--log-file", logPath, "--open=false")
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text != "" {
			text = "：" + text
		}
		if strings.Contains(strings.ToLower(text), "access is denied") || strings.Contains(strings.ToLower(text), "permission denied") {
			text += "（需要管理员权限：请在管理员终端运行 farm ui --service install）"
		}
		return "", fmt.Errorf("安装控制台服务失败：%v%s", err, text)
	}
	return text, nil
}

func (s *server) handleService(w http.ResponseWriter, r *http.Request) {
	st := svcctl.Query(svcctl.Name)
	out := serviceState{
		Status: st, Manageable: st.Installed || !s.serviceMode,
		Interactive: !s.serviceMode, PID: os.Getpid(),
	}
	if st.Installed {
		out.Hint = "停止或重启会让这个页面短暂断开，几秒后自动恢复。"
	} else if !s.serviceMode {
		out.Hint = "当前面板以命令行方式运行；停止后会立即断开，可随时重新运行 farm ui。"
	} else {
		out.Hint = "当前面板以系统服务方式运行，但服务未注册；停止会结束当前进程。"
	}
	writeJSON(w, http.StatusOK, out)
}

// handleInstanceStop 是本机 CLI 的专用停止入口：不走登录会话，
// 凭实例记录里的一次性令牌（文件 0600）停止面板，仍受 Host 白名单约束。
func (s *server) handleInstanceStop(w http.ResponseWriter, r *http.Request) {
	if s.instanceToken == "" || !secure.Equal(r.Header.Get("X-Farm-Instance"), s.instanceToken) {
		writeErr(w, http.StatusForbidden, "实例令牌无效")
		return
	}
	if s.stop == nil {
		writeErr(w, http.StatusConflict, "当前实例不支持自停")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pid": os.Getpid()})
	go func() {
		time.Sleep(200 * time.Millisecond)
		s.stop()
	}()
}

// handleInstancePing 给 `farm ui` 判断「是不是已经有一个在跑」。
// 不需要登录：只回应用名、版本和 PID，用来在第二次启动时直接开浏览器。
func (s *server) handleInstancePing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"app": "farm-ui", "version": Version, "pid": os.Getpid(), "addr": s.addr,
	})
}

func (s *server) handleServiceAction(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action  string `json:"action"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	switch body.Action {
	case "autostart":
		if err := svcctl.SetAuto(svcctl.Name, body.Enabled); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if st := svcctl.Query(svcctl.Name); st.Installed {
			want := "manual"
			if body.Enabled {
				want = "auto"
			}
			if st.StartType != want && st.StartType != "unknown" {
				writeErr(w, http.StatusBadGateway, "启动类型没有改成 "+want+"（当前 "+st.StartType+"）")
				return
			}
		}
		mode := "手动"
		if body.Enabled {
			mode = "自动"
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action, "start_type": mode})
	case "install":
		if st := svcctl.Query(svcctl.Name); st.Installed {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action, "installed": true, "start_type": st.StartType})
			return
		}
		out, err := s.installUIService()
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if err := svcctl.SetAuto(svcctl.Name, true); err != nil {
			writeErr(w, http.StatusBadGateway, "服务已安装，但设置开机自启失败："+err.Error())
			return
		}
		st := svcctl.Query(svcctl.Name)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "action": body.Action, "installed": st.Installed,
			"start_type": st.StartType, "output": out,
		})
	case "start":
		if err := svcctl.Start(svcctl.Name); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action})
	case "stop":
		st := svcctl.Query(svcctl.Name)
		if s.serviceMode && st.Installed {
			// 先回包再动手：面板自己就在这个服务里，同步停会吃掉响应。
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action, "detached": true})
			go func() {
				time.Sleep(500 * time.Millisecond)
				_ = svcctl.Stop(svcctl.Name)
			}()
			return
		}
		if s.stop == nil {
			writeErr(w, http.StatusBadRequest, "当前实例不支持停止")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action, "interactive": true})
		go func() {
			time.Sleep(300 * time.Millisecond)
			s.stop()
		}()
	case "restart":
		st := svcctl.Query(svcctl.Name)
		if !st.Installed {
			writeErr(w, http.StatusBadRequest, "命令行模式不支持重启；先停止，再重新运行 farm ui")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": body.Action, "detached": true})
		go func() {
			time.Sleep(500 * time.Millisecond)
			_ = svcctl.Restart(svcctl.Name)
		}()
	default:
		writeErr(w, http.StatusBadRequest, "未知动作 "+body.Action)
	}
}
