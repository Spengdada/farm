package mcpserver

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

// LocalHTTPOptions 控制单二进制 `farm mcp` 的 L2（无域名 Token）与 L3（有域名自动 TLS / 反代）模式。
type LocalHTTPOptions struct {
	Listen       string // 例如 127.0.0.1:8787 或 :8787
	Token        string // Bearer Token；为空时自动生成随机令牌
	Domain       string // L3 域名（如 mcp.example.com）；为空走 L2 无域名模式
	BehindProxy  bool   // true 时不启内置 TLS，由 Nginx / 宝塔 / Cloudflare Tunnel 终止 TLS
	CertCacheDir string // L3 自动证书缓存目录，默认 ~/.farm/autocert
}

// GenerateBearerToken 生成 32 字节安全随机十六进制 Bearer Token。
func GenerateBearerToken() string {
	return newRandomToken(32)
}

// IsLoopbackListen 判断监听地址是否仅绑定回环接口（127.0.0.1 / ::1 / localhost）。
func IsLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		host = strings.TrimSpace(addr)
	}
	host = strings.Trim(host, "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func extractBearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// LocalHTTPServer 实现单二进制轻量级 Streamable HTTP MCP 网关。
type LocalHTTPServer struct {
	token    string
	tier     string
	domain   string
	mu       sync.Mutex
	sessions map[string]time.Time
}

// NewLocalHTTPServer 构造 Streamable HTTP 处理器；强制要求非空 Token。
func NewLocalHTTPServer(token, tier, domain string) (*LocalHTTPServer, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("Streamable HTTP 模式必须提供 Bearer Token（防止无鉴权暴露）")
	}
	if tier == "" {
		tier = "token"
	}
	return &LocalHTTPServer{
		token:    token,
		tier:     tier,
		domain:   strings.TrimSpace(domain),
		sessions: make(map[string]time.Time),
	}, nil
}

// Handler 返回标准 http.Handler（/mcp 与 /healthz）。
func (s *LocalHTTPServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"service": LocalServerName,
			"version": LocalServerVersion,
			"tier":    s.tier,
			"domain":  s.domain,
		})
	})
	mux.HandleFunc("OPTIONS /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /mcp", s.handlePost)
	mux.HandleFunc("GET /mcp", s.handleGet)
	mux.HandleFunc("DELETE /mcp", s.handleDelete)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func (s *LocalHTTPServer) authorize(r *http.Request) bool {
	got := extractBearer(r)
	return constantTimeEqual(got, s.token)
}

func (s *LocalHTTPServer) handleGet(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="farm-mcp"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *LocalHTTPServer) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="farm-mcp"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" {
		s.mu.Lock()
		delete(s.sessions, sid)
		s.mu.Unlock()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *LocalHTTPServer) handlePost(w http.ResponseWriter, r *http.Request) {
	if !s.authorize(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="farm-mcp"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error":             "unauthorized",
			"error_description": "缺少或无效的 Bearer Token",
		})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, LocalRPCResponse{
			JSONRPC: "2.0",
			Error:   &LocalRPCError{Code: -32700, Message: "读取请求体失败"},
		})
		return
	}

	var peek struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(body, &peek)

	sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if peek.Method == "initialize" {
		sid = newRandomToken(16)
		s.mu.Lock()
		s.cleanupSessionsLocked(time.Now())
		s.sessions[sid] = time.Now().Add(4 * time.Hour)
		s.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", sid)
	} else if sid != "" {
		s.mu.Lock()
		exp, ok := s.sessions[sid]
		if !ok || time.Now().After(exp) {
			delete(s.sessions, sid)
			s.mu.Unlock()
			writeJSON(w, http.StatusNotFound, LocalRPCResponse{
				JSONRPC: "2.0",
				Error:   &LocalRPCError{Code: -32001, Message: "Mcp-Session-Id 无效或已过期，请重新 initialize"},
			})
			return
		}
		s.sessions[sid] = time.Now().Add(4 * time.Hour)
		s.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", sid)
	}

	resp, ok := HandleLocalRPC(body)
	if !ok || resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *LocalHTTPServer) cleanupSessionsLocked(now time.Time) {
	for k, exp := range s.sessions {
		if now.After(exp) {
			delete(s.sessions, k)
		}
	}
}

func defaultAutocertDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".farm", "autocert")
	}
	return filepath.Join(os.TempDir(), "farm-autocert")
}

// RunLocalHTTP 启动 L2（无域名 Bearer Token）或 L3（有域名自动 TLS / 反代）Streamable HTTP 服务。
func RunLocalHTTP(ctx context.Context, opt LocalHTTPOptions, logOut io.Writer) error {
	if logOut == nil {
		logOut = os.Stderr
	}
	domain := strings.TrimSpace(opt.Domain)
	token := strings.TrimSpace(opt.Token)
	generated := false
	if token == "" {
		token = GenerateBearerToken()
		generated = true
	}

	tier := "token"
	if domain != "" {
		tier = "domain"
	}
	srv, err := NewLocalHTTPServer(token, tier, domain)
	if err != nil {
		return err
	}

	// L3 自动证书模式：直接监听 :443（可由 --listen 覆盖）并在 :80 处理 HTTP-01。
	if domain != "" && !opt.BehindProxy {
		listenAddr := strings.TrimSpace(opt.Listen)
		if listenAddr == "" {
			listenAddr = ":443"
		}
		cacheDir := strings.TrimSpace(opt.CertCacheDir)
		if cacheDir == "" {
			cacheDir = defaultAutocertDir()
		}
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			return fmt.Errorf("创建证书缓存目录失败: %w", err)
		}
		mgr := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(domain),
			Cache:      autocert.DirCache(cacheDir),
		}
		httpSrv := &http.Server{
			Addr:              listenAddr,
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       60 * time.Second,
			WriteTimeout:      180 * time.Second,
			IdleTimeout:       120 * time.Second,
			TLSConfig: &tls.Config{
				MinVersion:     tls.VersionTLS12,
				GetCertificate: mgr.GetCertificate,
			},
		}
		var challengeSrv *http.Server
		if ln80, err80 := net.Listen("tcp", ":80"); err80 == nil {
			challengeSrv = &http.Server{
				Handler:           mgr.HTTPHandler(nil),
				ReadHeaderTimeout: 10 * time.Second,
			}
			go func() { _ = challengeSrv.Serve(ln80) }()
		} else {
			fmt.Fprintf(logOut, "[提示] :80 端口不可用（%v），将仅通过 TLS-ALPN-01（443）申请证书\n", err80)
		}

		fmt.Fprintf(logOut, "Farm MCP [L3 有域名 · 自动 HTTPS] 已启动\n")
		fmt.Fprintf(logOut, "  接入地址: %s://%s/mcp\n", "https", domain)
		fmt.Fprintf(logOut, "  监听端口: %s（证书缓存: %s）\n", listenAddr, cacheDir)
		if generated {
			fmt.Fprintf(logOut, "  Bearer Token（本次自动生成）: %s\n", token)
		}

		errCh := make(chan error, 1)
		go func() { errCh <- httpSrv.ListenAndServeTLS("", "") }()
		select {
		case <-ctx.Done():
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if challengeSrv != nil {
				_ = challengeSrv.Shutdown(shutCtx)
			}
			_ = httpSrv.Shutdown(shutCtx)
			return nil
		case err := <-errCh:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	}

	// L2 无域名模式 或 L3 反代模式（Plain HTTP）
	listenAddr := strings.TrimSpace(opt.Listen)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8787"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", listenAddr, err)
	}
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	if domain != "" && opt.BehindProxy {
		fmt.Fprintf(logOut, "Farm MCP [L3 有域名 · 反代模式] 已启动\n")
		fmt.Fprintf(logOut, "  反代上游: %s://%s/mcp  ←  %s://%s/mcp\n", "http", ln.Addr().String(), "https", domain)
	} else {
		fmt.Fprintf(logOut, "Farm MCP [L2 无域名 · Bearer Token] 已启动\n")
		fmt.Fprintf(logOut, "  监听地址: %s://%s/mcp\n", "http", ln.Addr().String())
		if !IsLoopbackListen(listenAddr) {
			fmt.Fprintf(logOut, "  [安全提示] 当前使用明文 HTTP 监听非回环地址，建议仅在局域网 / WireGuard / Tailscale 内使用；公网直连请改用 L3（--domain <你的域名>）\n")
		}
	}
	if generated {
		fmt.Fprintf(logOut, "  Bearer Token（本次自动生成）: %s\n", token)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
