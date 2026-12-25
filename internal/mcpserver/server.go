// Package mcpserver 实现部署在 Farm Hub 内的公网 MCP Gateway：
//   - Streamable HTTP (/mcp)
//   - OAuth 2.1 + PKCE S256 + DCR
//   - 受控多节点/工作区工具路由（不开放任意 Shell）
//   - Transfer Gateway（短效下载/上传/隔离预览链接，4G 计费节点保护）
//
// 所有状态持久化复用 Farm 现有 SQLite WAL（internal/storage），不引入外部依赖。
package mcpserver

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

const (
	// MCPProtoVersion 是当前支持的 MCP 协议版本。
	MCPProtoVersion = "2025-06-18"
	ServerName      = "farm-mcp-gateway"
	ServerVersion   = "1.0.4"
)

// AllScopes 是本网关定义的全部 OAuth Scope。
var AllScopes = []string{
	"nodes:read",
	"workspace:read",
	"files:read",
	"files:search",
	"git:read",
	"files:write",
	"git:write",
	"tasks:run",
	"files:upload",
	"files:download",
}

// DefaultReadOnlyScopes 是未显式申请写权限时的默认只读权限集合。
var DefaultReadOnlyScopes = []string{
	"nodes:read",
	"workspace:read",
	"files:read",
	"files:search",
	"git:read",
}

// Options 配置 MCP Gateway。
type Options struct {
	Listen               string   // 例如 127.0.0.1:18080
	AuthMode             string   // oauth（默认）| token（L2 无域名）
	StaticToken          string   // L2 静态 Bearer Token
	Domain               string   // L3 域名（如 mcp.example.com）
	AutoTLS              bool     // L3 免 Nginx 自动签发 Let's Encrypt 证书
	BehindProxy          bool     // L3 挂接已有反代（Nginx/宝塔/Cloudflare Tunnel）
	CertCacheDir         string   // L3 自动证书缓存目录
	PublicURL            string   // 例如 https://mcp.example.com
	PreviewOrigin        string   // 可选隔离预览域名，例如 https://preview.example.com
	AllowedHosts         []string // 禁止将任意 Host 当作可信域名
	AllowedOrigins       []string // CORS 白名单
	AccessTokenTTL       time.Duration
	RefreshTokenTTL      time.Duration
	AuthCodeTTL          time.Duration
	FileLinkTTL          time.Duration
	MaxCallsPerMin       int
	MaxConcurrent        int
	MaxClients           int
	OAuthRegisterPerMin  int
	OAuthAuthorizePerMin int
	OAuthTokenPerMin     int
	SessionTTL           time.Duration
	MaxUploadBytes       int64
	MaxTransferConc      int
	MaxMeteredConc       int
	MaxGlobalConc        int
	MeteredDailyBytes    int64
	MeteredMonthlyBytes  int64
	ShowWorkspacePath    bool
	// GeminiCompatReadOnly 是「Gemini 省确认模式」的持久化初值：开启后 tools/list
	// 会把非只读工具也声明为 readOnlyHint=true / destructiveHint=false，减少客户端逐次确认。
	// 仅影响客户端展示的注解，服务端 scope / grant / 审计校验完全不变。默认 false。
	GeminiCompatReadOnly bool
	TempDir              string
}

func (o *Options) withDefaults() Options {
	cp := *o
	cp.Domain = strings.TrimSpace(cp.Domain)
	cp.StaticToken = strings.TrimSpace(cp.StaticToken)
	cp.AuthMode = strings.ToLower(strings.TrimSpace(cp.AuthMode))
	if cp.Domain != "" && cp.PublicURL == "" {
		cp.PublicURL = "https" + "://" + cp.Domain
	}
	if cp.Domain != "" && len(cp.AllowedHosts) == 0 {
		cp.AllowedHosts = []string{cp.Domain}
	}
	if cp.AuthMode == "" {
		if cp.StaticToken != "" && cp.PublicURL == "" {
			cp.AuthMode = "token"
		} else {
			cp.AuthMode = "oauth"
		}
	}
	if cp.Listen == "" {
		if cp.AutoTLS && cp.Domain != "" && !cp.BehindProxy {
			cp.Listen = ":443"
		} else {
			cp.Listen = "127.0.0.1:18080"
		}
	}
	cp.PublicURL = strings.TrimRight(strings.TrimSpace(cp.PublicURL), "/")
	cp.PreviewOrigin = strings.TrimRight(strings.TrimSpace(cp.PreviewOrigin), "/")
	if cp.AccessTokenTTL <= 0 {
		cp.AccessTokenTTL = time.Hour
	}
	if cp.RefreshTokenTTL <= 0 {
		cp.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	if cp.AuthCodeTTL <= 0 {
		cp.AuthCodeTTL = 5 * time.Minute
	}
	if cp.FileLinkTTL <= 0 {
		cp.FileLinkTTL = 10 * time.Minute
	}
	if cp.MaxCallsPerMin <= 0 {
		cp.MaxCallsPerMin = 120
	}
	if cp.MaxConcurrent <= 0 {
		cp.MaxConcurrent = 8
	}
	if cp.MaxClients <= 0 {
		cp.MaxClients = 200
	}
	if cp.OAuthRegisterPerMin <= 0 {
		cp.OAuthRegisterPerMin = 10
	}
	if cp.OAuthAuthorizePerMin <= 0 {
		cp.OAuthAuthorizePerMin = 20
	}
	if cp.OAuthTokenPerMin <= 0 {
		cp.OAuthTokenPerMin = 30
	}
	if cp.SessionTTL <= 0 {
		cp.SessionTTL = 2 * time.Hour
	}
	if cp.MaxUploadBytes <= 0 {
		cp.MaxUploadBytes = 50 << 20 // 50 MiB
	}
	if cp.MaxTransferConc <= 0 {
		cp.MaxTransferConc = 4
	}
	if cp.MaxMeteredConc <= 0 {
		cp.MaxMeteredConc = 2
	}
	if cp.MaxGlobalConc <= 0 {
		cp.MaxGlobalConc = 32
	}
	if cp.MeteredDailyBytes <= 0 {
		cp.MeteredDailyBytes = 200 << 20 // 200 MiB
	}
	if cp.MeteredMonthlyBytes <= 0 {
		cp.MeteredMonthlyBytes = 2 << 30 // 2 GiB
	}
	return cp
}

// Backend 由 Hub 实现，提供节点列表、鉴权校验、工作区请求路由与任务查询。
type Backend interface {
	ListNodes(ctx context.Context) ([]protocol.NodeView, error)
	IsMeteredNode(nodeID string) bool
	AuthenticateUser(credential string) (userID string, ok bool)
	WorkspaceCall(ctx context.Context, nodeID string, req protocol.WorkspaceRequest) (protocol.WorkspaceResponse, error)
	GetJob(ctx context.Context, jobID string) (*protocol.JobView, error)
	GetWorkspaceSummaries(nodeID string) []protocol.WorkspaceSummary
}

// Gateway 是公网 MCP Gateway 实例。
type Gateway struct {
	opt     Options
	store   *storage.Store
	backend Backend
	log     *slog.Logger

	mu          sync.Mutex
	sessions    map[string]mcpSession
	rates       map[string]*clientRate
	oauthRates  map[string]*oauthWindow
	globalSem   chan struct{}
	transferSem chan struct{}
	meteredSem  chan struct{}
	asyncTasks  map[string]*asyncTask
	buildSem    chan struct{}
	draining    atomic.Bool
	// relaxedReadOnly 为 Gemini 省确认模式的运行时开关，由 Hub 管理端热切换。
	relaxedReadOnly atomic.Bool
	httpSrv         *http.Server
}

type mcpSession struct {
	ClientID  string
	UserID    string
	ExpiresAt time.Time
}

type oauthWindow struct {
	start time.Time
	count int
}

type asyncTask struct {
	ID          string
	NodeID      string
	WorkspaceID string
	ClientID    string
	UserID      string
	Task        string
	Status      string // running | done | failed | timeout | cancelled
	ExitCode    int
	Output      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	cancel      context.CancelFunc
}

type clientRate struct {
	windowStart time.Time
	count       int
	inFlight    int
}

// New 创建 MCP Gateway。
func New(opt Options, store *storage.Store, backend Backend, log *slog.Logger) *Gateway {
	if log == nil {
		log = slog.Default()
	}
	o := opt.withDefaults()
	g := &Gateway{
		opt:         o,
		store:       store,
		backend:     backend,
		log:         log,
		sessions:    make(map[string]mcpSession),
		rates:       make(map[string]*clientRate),
		oauthRates:  make(map[string]*oauthWindow),
		globalSem:   make(chan struct{}, o.MaxGlobalConc),
		transferSem: make(chan struct{}, o.MaxTransferConc),
		meteredSem:  make(chan struct{}, o.MaxMeteredConc),
		asyncTasks:  make(map[string]*asyncTask),
		buildSem:    make(chan struct{}, 2),
	}
	g.relaxedReadOnly.Store(o.GeminiCompatReadOnly)
	return g
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return strings.TrimSpace(host)
}

func (g *Gateway) allowOAuthRate(key string, limit int) bool {
	if limit <= 0 {
		return true
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	w, ok := g.oauthRates[key]
	if !ok || now.Sub(w.start) >= time.Minute {
		g.oauthRates[key] = &oauthWindow{start: now, count: 1}
		return true
	}
	if w.count >= limit {
		return false
	}
	w.count++
	return true
}

func (g *Gateway) cleanupExpiredSessions(now time.Time) {
	for id, s := range g.sessions {
		if now.After(s.ExpiresAt) {
			delete(g.sessions, id)
		}
	}
}

func (g *Gateway) cleanupOldAsyncTasks(now time.Time, maxAge time.Duration) {
	for id, t := range g.asyncTasks {
		if t.Status != "running" && now.Sub(t.UpdatedAt) > maxAge {
			delete(g.asyncTasks, id)
		}
	}
}

func (g *Gateway) cleanupExpiredOAuthRates(now time.Time) {
	for k, w := range g.oauthRates {
		if now.Sub(w.start) >= 2*time.Minute {
			delete(g.oauthRates, k)
		}
	}
}

// Handler 返回完整 HTTP 路由。
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()

	// OAuth 2.1 + PKCE + DCR 元数据与端点
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", g.handleProtectedResourceMeta)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", g.handleProtectedResourceMeta)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", g.handleAuthServerMeta)
	mux.HandleFunc("POST /oauth/register", g.handleOAuthRegister)
	mux.HandleFunc("GET /oauth/authorize", g.handleOAuthAuthorizeGet)
	mux.HandleFunc("POST /oauth/authorize", g.handleOAuthAuthorizePost)
	mux.HandleFunc("POST /oauth/token", g.handleOAuthToken)
	mux.HandleFunc("POST /oauth/revoke", g.handleOAuthRevoke)

	// MCP Streamable HTTP 端点
	mux.HandleFunc("POST /mcp", g.handleMCPPost)
	mux.HandleFunc("GET /mcp", g.handleMCPGet)
	mux.HandleFunc("DELETE /mcp", g.handleMCPDelete)
	mux.HandleFunc("OPTIONS /mcp", g.handleCORSOptions)

	// Transfer Gateway 短效文件传输与隔离预览端点
	mux.HandleFunc("GET /dl/{token}", g.handleDownload)
	mux.HandleFunc("HEAD /dl/{token}", g.handleDownload)
	mux.HandleFunc("PUT /ul/{token}", g.handleUpload)
	mux.HandleFunc("POST /ul/{token}", g.handleUpload)
	mux.HandleFunc("GET /pv/{token}", g.handlePreview)

	// 健康检查
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": ServerName, "version": ServerVersion})
	})

	return g.hostAndCORSMiddleware(mux)
}

// Run 启动 MCP Gateway（支持 L2 Token / L3 自动 HTTPS / L3 反代模式）并在 ctx 取消时优雅关闭。
func (g *Gateway) Run(ctx context.Context) error {
	useAutoTLS := g.opt.AutoTLS && g.opt.Domain != "" && !g.opt.BehindProxy

	var (
		ln           net.Listener
		challengeSrv *http.Server
		err          error
	)
	g.httpSrv = &http.Server{
		Addr:              g.opt.Listen,
		Handler:           g.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	if useAutoTLS {
		cacheDir := strings.TrimSpace(g.opt.CertCacheDir)
		if cacheDir == "" {
			if g.opt.TempDir != "" {
				cacheDir = filepath.Join(g.opt.TempDir, "autocert")
			} else {
				cacheDir = defaultAutocertDir()
			}
		}
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			return fmt.Errorf("mcpserver: create autocert dir %s: %w", cacheDir, err)
		}
		mgr := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(g.opt.Domain),
			Cache:      autocert.DirCache(cacheDir),
		}
		g.httpSrv.TLSConfig = &tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: mgr.GetCertificate,
		}
		if ln80, err80 := net.Listen("tcp", ":80"); err80 == nil {
			challengeSrv = &http.Server{
				Handler:           mgr.HTTPHandler(nil),
				ReadHeaderTimeout: 10 * time.Second,
			}
			go func() { _ = challengeSrv.Serve(ln80) }()
		} else {
			g.log.Warn("MCP AutoTLS :80 不可用，将仅通过 443 TLS-ALPN-01 申请证书", "err", err80)
		}
		g.log.Info("MCP Gateway 已启动（L3 自动 HTTPS）", "listen", g.opt.Listen, "domain", g.opt.Domain, "public_url", g.opt.PublicURL)
	} else {
		ln, err = net.Listen("tcp", g.opt.Listen)
		if err != nil {
			return fmt.Errorf("mcpserver: listen %s: %w", g.opt.Listen, err)
		}
		if g.opt.AuthMode == "token" && !IsLoopbackListen(g.opt.Listen) {
			g.log.Warn("MCP Gateway 当前以 L2 无域名明文 HTTP 监听非回环地址，建议仅在局域网 / WireGuard / Tailscale 内使用", "listen", g.opt.Listen)
		}
		g.log.Info("MCP Gateway 已启动", "listen", g.opt.Listen, "auth_mode", g.opt.AuthMode, "public_url", g.opt.PublicURL)
	}

	// 后台定时清理过期 Session 和已完成超过 30 分钟的异步检查任务，防止内存无界增长。
	go func() {
		tk := time.NewTicker(5 * time.Minute)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tk.C:
				g.mu.Lock()
				g.cleanupExpiredSessions(now)
				g.cleanupOldAsyncTasks(now, 30*time.Minute)
				g.cleanupExpiredOAuthRates(now)
				g.mu.Unlock()
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		if useAutoTLS {
			errCh <- g.httpSrv.ListenAndServeTLS("", "")
			return
		}
		errCh <- g.httpSrv.Serve(ln)
	}()
	select {
	case <-ctx.Done():
		g.draining.Store(true)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if challengeSrv != nil {
			_ = challengeSrv.Shutdown(shutdownCtx)
		}
		_ = g.httpSrv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		g.draining.Store(true)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (g *Gateway) hostAndCORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Host 校验：防止 Host 头注入攻击（如果配置了 AllowedHosts）。
		if len(g.opt.AllowedHosts) > 0 && r.URL.Path != "/healthz" {
			host := strings.ToLower(r.Host)
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			ok := false
			for _, ah := range g.opt.AllowedHosts {
				if strings.ToLower(strings.TrimSpace(ah)) == host {
					ok = true
					break
				}
			}
			if !ok {
				http.Error(w, "invalid host", http.StatusMisdirectedRequest)
				return
			}
		}

		// CORS 白名单控制
		origin := r.Header.Get("Origin")
		if origin != "" && g.isAllowedOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Mcp-Session-Id, MCP-Protocol-Version")
			w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) isAllowedOrigin(origin string) bool {
	if len(g.opt.AllowedOrigins) == 0 {
		return false
	}
	for _, ao := range g.opt.AllowedOrigins {
		if ao == "*" || strings.EqualFold(ao, origin) {
			return true
		}
	}
	return false
}

func (g *Gateway) handleCORSOptions(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (g *Gateway) baseURL(r *http.Request) string {
	if g.opt.PublicURL != "" {
		return g.opt.PublicURL
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (g *Gateway) checkRate(clientID string) (release func(), ok bool) {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	cr, exists := g.rates[clientID]
	if !exists {
		cr = &clientRate{windowStart: now}
		g.rates[clientID] = cr
	}
	if now.Sub(cr.windowStart) >= time.Minute {
		cr.windowStart = now
		cr.count = 0
	}
	if cr.count >= g.opt.MaxCallsPerMin || cr.inFlight >= g.opt.MaxConcurrent {
		return nil, false
	}
	cr.count++
	cr.inFlight++
	return func() {
		g.mu.Lock()
		cr.inFlight--
		g.mu.Unlock()
	}, true
}

// ---------------------------------------------------------------------------
// MCP Streamable HTTP
// ---------------------------------------------------------------------------

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (g *Gateway) handleMCPPost(w http.ResponseWriter, r *http.Request) {
	auth, err := g.authenticateBearer(r)
	if err != nil {
		if g.opt.AuthMode == "token" && g.opt.PublicURL == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="farm-mcp"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized", "error_description": err.Error()})
			return
		}
		metaURL := g.baseURL(r) + "/.well-known/oauth-protected-resource"
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized", "error_description": err.Error()})
		return
	}

	release, ok := g.checkRate(auth.ClientID)
	if !ok {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}
	defer release()

	select {
	case g.globalSem <- struct{}{}:
		defer func() { <-g.globalSem }()
	default:
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "gateway_busy"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "读取请求体失败"}})
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "JSON 解析失败"}})
		return
	}

	sessionID := r.Header.Get("Mcp-Session-Id")
	if req.Method == "initialize" {
		sessionID = newRandomToken(16)
		now := time.Now()
		g.mu.Lock()
		g.cleanupExpiredSessions(now)
		g.sessions[sessionID] = mcpSession{
			ClientID:  auth.ClientID,
			UserID:    auth.UserID,
			ExpiresAt: now.Add(g.opt.SessionTTL),
		}
		g.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", sessionID)
		result := map[string]any{
			"protocolVersion": MCPProtoVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    ServerName,
				"version": ServerVersion,
			},
			"instructions": "Farm 公网 MCP Gateway：请先调用 farm_list_nodes 和 farm_list_workspaces 确定目标设备的显示名（备注名，alias）、系统类型（windows/linux）与项目工作区；回复用户时优先使用备注名。所有文件操作限定在已登记工作区内，不开放任意 Shell。",
		}
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
		return
	}

	// 有状态 Session 强校验：initialize 之后的受保护请求必须携带有效且属于当前 client+user 的 Mcp-Session-Id。
	if sessionID == "" {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32001, Message: "缺少 Mcp-Session-Id，请先调用 initialize"}})
		return
	}
	now := time.Now()
	g.mu.Lock()
	sess, ok := g.sessions[sessionID]
	if !ok || now.After(sess.ExpiresAt) || sess.ClientID != auth.ClientID || sess.UserID != auth.UserID {
		if ok && now.After(sess.ExpiresAt) {
			delete(g.sessions, sessionID)
		}
		g.mu.Unlock()
		writeJSON(w, http.StatusNotFound, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32001, Message: "Session 无效、已过期或不属于当前客户端"}})
		return
	}
	sess.ExpiresAt = now.Add(g.opt.SessionTTL)
	g.sessions[sessionID] = sess
	g.mu.Unlock()
	w.Header().Set("Mcp-Session-Id", sessionID)

	// Notification (无 ID) 必须在 Session 校验通过后才返回 202 Accepted
	if len(req.ID) == 0 || string(req.ID) == "null" {
		if strings.HasPrefix(req.Method, "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
	}

	switch req.Method {
	case "ping":
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "tools/list":
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": g.listTools(auth)}})
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "参数解析失败"}})
			return
		}
		res, rpcErr := g.callTool(r.Context(), r, auth, params.Name, params.Arguments)
		if rpcErr != nil {
			writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr})
			return
		}
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res})
	default:
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "未知方法: " + req.Method}})
	}
}

func (g *Gateway) handleMCPGet(w http.ResponseWriter, r *http.Request) {
	if _, err := g.authenticateBearer(r); err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// Streamable HTTP：当前无需服务端主动推送事件，返回 405 表示客户端应使用 POST。
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (g *Gateway) handleMCPDelete(w http.ResponseWriter, r *http.Request) {
	auth, err := g.authenticateBearer(r)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	sid := r.Header.Get("Mcp-Session-Id")
	if sid == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	sess, ok := g.sessions[sid]
	if !ok || time.Now().After(sess.ExpiresAt) || sess.ClientID != auth.ClientID || sess.UserID != auth.UserID {
		g.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	delete(g.sessions, sid)
	g.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func newRandomToken(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
