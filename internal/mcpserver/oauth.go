package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

type authContext struct {
	ClientID string
	UserID   string
	Scopes   map[string]bool
	Grants   []storage.MCPGrant
}

func (a *authContext) hasScope(scope string) bool {
	return a.Scopes[scope]
}

// hasGrant 检查该客户端+用户是否被显式授权访问指定节点/工作区及所需 scope。
// 必须同时校验 ClientID、UserID、NodeID、WorkspaceID 和 Scope。
func (a *authContext) hasGrant(nodeID, workspaceID, scope string) bool {
	if !a.hasScope(scope) {
		return false
	}
	if len(a.Grants) == 0 {
		return false
	}
	for _, g := range a.Grants {
		if g.ClientID != a.ClientID || g.UserID != a.UserID {
			continue
		}
		if g.NodeID != "*" && g.NodeID != nodeID {
			continue
		}
		if workspaceID != "" && g.WorkspaceID != "*" && g.WorkspaceID != workspaceID {
			continue
		}
		if g.Scope == "*" || containsSpaceToken(g.Scope, scope) {
			return true
		}
	}
	return false
}

func containsSpaceToken(list, want string) bool {
	for _, s := range strings.Fields(list) {
		if s == want || s == "*" {
			return true
		}
	}
	return false
}

func parseScopes(raw string) map[string]bool {
	m := make(map[string]bool)
	for _, s := range strings.Fields(raw) {
		m[s] = true
	}
	return m
}

// ---------------------------------------------------------------------------
// Metadata (RFC 9728 & RFC 8414)
// ---------------------------------------------------------------------------

func (g *Gateway) handleProtectedResourceMeta(w http.ResponseWriter, r *http.Request) {
	base := g.baseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    []string{base},
		"scopes_supported":         AllScopes,
		"bearer_methods_supported": []string{"header"},
	})
}

func (g *Gateway) handleAuthServerMeta(w http.ResponseWriter, r *http.Request) {
	base := g.baseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/oauth/authorize",
		"token_endpoint":                        base + "/oauth/token",
		"registration_endpoint":                 base + "/oauth/register",
		"revocation_endpoint":                   base + "/oauth/revoke",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      AllScopes,
	})
}

// ---------------------------------------------------------------------------
// Dynamic Client Registration (RFC 7591)
// ---------------------------------------------------------------------------

func (g *Gateway) handleOAuthRegister(w http.ResponseWriter, r *http.Request) {
	if !g.allowOAuthRate("reg:"+clientIP(r), g.opt.OAuthRegisterPerMin) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited", "error_description": "注册请求过于频繁"})
		return
	}
	if g.opt.MaxClients > 0 {
		if n, err := g.store.CountMCPClients(r.Context()); err == nil && n >= g.opt.MaxClients {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "client_limit_reached", "error_description": "已达最大 OAuth 客户端注册上限"})
			return
		}
	}
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri", "error_description": "redirect_uris 不能为空"})
		return
	}
	for _, u := range req.RedirectURIs {
		if !validRedirectURI(u) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri", "error_description": "非法 redirect_uri: " + u})
			return
		}
	}
	clientID := "mcp_" + newRandomToken(12)
	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "MCP Client"
	}
	if err := g.store.UpsertMCPClient(r.Context(), storage.MCPClient{
		ClientID:     clientID,
		ClientName:   name,
		RedirectURIs: req.RedirectURIs,
		Disabled:     false,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
		ClientID:  clientID,
		ToolName:  "oauth",
		Operation: "client_register",
		Result:    "ok",
	})
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  clientID,
		"client_name":                name,
		"redirect_uris":              req.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
}

func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		return host == "localhost" || host == "127.0.0.1" || host == "::1"
	}
	return false
}

// ---------------------------------------------------------------------------
// Authorize (GET renders consent page, POST validates credential & issues code)
// ---------------------------------------------------------------------------

var authorizeTmpl = template.Must(template.New("auth").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Farm MCP 授权</title>
<style>
body{font-family:system-ui,-apple-system,sans-serif;background:#0f172a;color:#e2e8f0;display:flex;justify-content:center;align-items:center;min-height:100vh;margin:0;padding:16px}
.card{background:#1e293b;border:1px solid #334155;border-radius:12px;padding:24px;max-width:440px;width:100%}
h1{font-size:20px;margin:0 0 8px}p{font-size:14px;color:#94a3b8;margin:4px 0 16px}
label{display:block;font-size:13px;margin:10px 0 4px;color:#cbd5e1}
input[type=password]{width:100%;padding:10px;border-radius:8px;border:1px solid #475569;background:#0f172a;color:#f8fafc;box-sizing:border-box}
.scopes{display:flex;flex-direction:column;gap:6px;margin:8px 0 16px}
.scope{display:flex;align-items:center;gap:8px;font-size:13px}
.err{color:#fca5a5;font-size:13px;margin-bottom:10px}
button{width:100%;padding:10px;border:0;border-radius:8px;background:#3b82f6;color:#fff;font-size:15px;font-weight:600;cursor:pointer}
</style></head><body><div class="card">
<h1>授权 {{.ClientName}} 访问 Farm</h1>
<p>客户端 ID：{{.ClientID}}。默认仅授予只读权限，写操作与构建检查需手动勾选。</p>
{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
<form method="POST" action="/oauth/authorize">
<input type="hidden" name="client_id" value="{{.ClientID}}">
<input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
<input type="hidden" name="state" value="{{.State}}">
<input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
<input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
<label>Farm 管理令牌或运维密码</label>
<input type="password" name="credential" required autofocus placeholder="输入管理员令牌或运维密码">
<label>授权权限（Scopes）</label>
<div class="scopes">
{{range .Scopes}}<label class="scope"><input type="checkbox" name="scope" value="{{.Name}}" {{if .Checked}}checked{{end}}> {{.Name}}</label>{{end}}
</div>
<button type="submit">确认授权</button>
</form></div></body></html>`))

type scopeOption struct {
	Name    string
	Checked bool
}

func (g *Gateway) handleOAuthAuthorizeGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	challenge := q.Get("code_challenge")
	method := q.Get("code_challenge_method")
	state := q.Get("state")

	if q.Get("response_type") != "code" {
		http.Error(w, "unsupported response_type", http.StatusBadRequest)
		return
	}
	if method != "S256" || challenge == "" {
		http.Error(w, "PKCE S256 required", http.StatusBadRequest)
		return
	}
	client, err := g.store.GetMCPClient(r.Context(), clientID)
	if err != nil || client.Disabled {
		http.Error(w, "unknown or disabled client", http.StatusBadRequest)
		return
	}
	if !uriInList(redirectURI, client.RedirectURIs) {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}

	def := make(map[string]bool)
	for _, s := range DefaultReadOnlyScopes {
		def[s] = true
	}
	opts := make([]scopeOption, 0, len(AllScopes))
	for _, s := range AllScopes {
		opts = append(opts, scopeOption{Name: s, Checked: def[s]})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	_ = authorizeTmpl.Execute(w, map[string]any{
		"ClientName":          client.ClientName,
		"ClientID":            client.ClientID,
		"RedirectURI":         redirectURI,
		"State":               state,
		"CodeChallenge":       challenge,
		"CodeChallengeMethod": method,
		"Scopes":              opts,
	})
}

func (g *Gateway) handleOAuthAuthorizePost(w http.ResponseWriter, r *http.Request) {
	if !g.allowOAuthRate("auth:"+clientIP(r), g.opt.OAuthAuthorizePerMin) {
		http.Error(w, "授权请求过于频繁，请稍后再试", http.StatusTooManyRequests)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	clientID := r.FormValue("client_id")
	redirectURI := r.FormValue("redirect_uri")
	state := r.FormValue("state")
	challenge := r.FormValue("code_challenge")
	method := r.FormValue("code_challenge_method")
	cred := r.FormValue("credential")
	selected := r.Form["scope"]

	client, err := g.store.GetMCPClient(r.Context(), clientID)
	if err != nil || client.Disabled {
		http.Error(w, "unknown or disabled client", http.StatusBadRequest)
		return
	}
	if !uriInList(redirectURI, client.RedirectURIs) {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	if method != "S256" || challenge == "" {
		http.Error(w, "PKCE S256 required", http.StatusBadRequest)
		return
	}

	userID, ok := g.backend.AuthenticateUser(cred)
	if !ok {
		g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
			ClientID:  clientID,
			ToolName:  "oauth",
			Operation: "authorize",
			Result:    "denied",
			ErrorCode: "bad_credential",
		})
		http.Error(w, "认证失败：令牌或密码无效", http.StatusUnauthorized)
		return
	}

	scopeStr := filterValidScopes(selected)
	if scopeStr == "" {
		scopeStr = strings.Join(DefaultReadOnlyScopes, " ")
	}

	rawCode := "fc_" + newRandomToken(24)
	if err := g.store.SaveMCPAuthCode(r.Context(), storage.MCPAuthCode{
		CodeHash:            storage.HashMCPToken(rawCode),
		ClientID:            clientID,
		UserID:              userID,
		RedirectURI:         redirectURI,
		CodeChallenge:       challenge,
		CodeChallengeMethod: method,
		Scope:               scopeStr,
		ExpiresAt:           time.Now().Add(g.opt.AuthCodeTTL),
	}); err != nil {
		http.Error(w, "server_error", http.StatusInternalServerError)
		return
	}

	// 安全默认：首次 OAuth 授权不再默认创建 NodeID="*" / WorkspaceID="*" 通配授权！
	// 新客户端默认零工作区权限，需由管理员在 Farm 管理界面明确授权指定节点与工作区。
	g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
		UserID:    userID,
		ClientID:  clientID,
		ToolName:  "oauth",
		Operation: "authorize",
		Result:    "ok",
	})

	u, _ := url.Parse(redirectURI)
	q := u.Query()
	q.Set("code", rawCode)
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func uriInList(target string, list []string) bool {
	for _, u := range list {
		if u == target {
			return true
		}
	}
	return false
}

func filterValidScopes(in []string) string {
	allowed := make(map[string]bool, len(AllScopes))
	for _, s := range AllScopes {
		allowed[s] = true
	}
	seen := make(map[string]bool)
	var out []string
	for _, s := range in {
		if allowed[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// ---------------------------------------------------------------------------
// Token Endpoint (authorization_code + refresh_token rotation)
// ---------------------------------------------------------------------------

func (g *Gateway) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	if !g.allowOAuthRate("tok:"+clientIP(r), g.opt.OAuthTokenPerMin) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	if cid := r.FormValue("client_id"); cid != "" {
		if !g.allowOAuthRate("tokc:"+cid, g.opt.OAuthTokenPerMin) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
			return
		}
	}
	grantType := r.FormValue("grant_type")
	switch grantType {
	case "authorization_code":
		g.handleAuthCodeGrant(w, r)
	case "refresh_token":
		g.handleRefreshTokenGrant(w, r)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
	}
}

func (g *Gateway) handleAuthCodeGrant(w http.ResponseWriter, r *http.Request) {
	code := r.FormValue("code")
	verifier := r.FormValue("code_verifier")
	redirectURI := r.FormValue("redirect_uri")
	clientID := r.FormValue("client_id")
	if code == "" || verifier == "" || redirectURI == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	ac, err := g.store.ConsumeMCPAuthCode(r.Context(), storage.HashMCPToken(code))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "授权码无效、过期或已使用"})
		return
	}
	if clientID != "" && ac.ClientID != clientID {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "client_id 不匹配"})
		return
	}
	if ac.RedirectURI != redirectURI {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "redirect_uri 不匹配"})
		return
	}
	if !verifyPKCES256(verifier, ac.CodeChallenge) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "PKCE 校验失败"})
		return
	}
	g.issueTokenPair(w, r.Context(), ac.ClientID, ac.UserID, ac.Scope, "")
}

func (g *Gateway) handleRefreshTokenGrant(w http.ResponseWriter, r *http.Request) {
	raw := r.FormValue("refresh_token")
	if raw == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	oldHash := storage.HashMCPToken(raw)
	accessRaw := "fma_" + newRandomToken(24)
	refreshRaw := "fmr_" + newRandomToken(24)
	now := time.Now()

	oldTok, err := g.store.RotateMCPRefreshToken(r.Context(), oldHash, storage.MCPToken{
		TokenHash: storage.HashMCPToken(accessRaw),
		TokenType: "access",
		ExpiresAt: now.Add(g.opt.AccessTokenTTL),
	}, storage.MCPToken{
		TokenHash: storage.HashMCPToken(refreshRaw),
		TokenType: "refresh",
		ExpiresAt: now.Add(g.opt.RefreshTokenTTL),
	})
	if errors.Is(err, storage.ErrTokenReused) {
		cid := ""
		uid := ""
		if oldTok != nil {
			cid = oldTok.ClientID
			uid = oldTok.UserID
		}
		g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
			UserID:    uid,
			ClientID:  cid,
			ToolName:  "oauth",
			Operation: "refresh_reuse",
			Result:    "denied",
			ErrorCode: "token_reused",
		})
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "检测到旧令牌重放，已撤销会话"})
		return
	}
	if err != nil {
		g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
			ToolName:  "oauth",
			Operation: "refresh",
			Result:    "denied",
			ErrorCode: "invalid_grant",
		})
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "refresh_token 无效或已过期"})
		return
	}
	g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
		UserID:    oldTok.UserID,
		ClientID:  oldTok.ClientID,
		ToolName:  "oauth",
		Operation: "refresh",
		Result:    "ok",
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessRaw,
		"token_type":    "Bearer",
		"expires_in":    int(g.opt.AccessTokenTTL.Seconds()),
		"refresh_token": refreshRaw,
		"scope":         oldTok.Scope,
	})
}

func (g *Gateway) issueTokenPair(w http.ResponseWriter, ctx context.Context, clientID, userID, scope, rotatedFrom string) {
	accessRaw := "fma_" + newRandomToken(24)
	refreshRaw := "fmr_" + newRandomToken(24)
	now := time.Now()

	if err := g.store.SaveMCPToken(ctx, storage.MCPToken{
		TokenHash:   storage.HashMCPToken(accessRaw),
		TokenType:   "access",
		ClientID:    clientID,
		UserID:      userID,
		Scope:       scope,
		ExpiresAt:   now.Add(g.opt.AccessTokenTTL),
		RotatedFrom: rotatedFrom,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	if err := g.store.SaveMCPToken(ctx, storage.MCPToken{
		TokenHash:   storage.HashMCPToken(refreshRaw),
		TokenType:   "refresh",
		ClientID:    clientID,
		UserID:      userID,
		Scope:       scope,
		ExpiresAt:   now.Add(g.opt.RefreshTokenTTL),
		RotatedFrom: rotatedFrom,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessRaw,
		"token_type":    "Bearer",
		"expires_in":    int(g.opt.AccessTokenTTL.Seconds()),
		"refresh_token": refreshRaw,
		"scope":         scope,
	})
}

func verifyPKCES256(verifier, challenge string) bool {
	if verifier == "" || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return got == challenge
}

func (g *Gateway) handleOAuthRevoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err == nil {
		if tok := r.FormValue("token"); tok != "" {
			_ = g.store.RevokeMCPToken(r.Context(), storage.HashMCPToken(tok))
		}
	}
	w.WriteHeader(http.StatusOK)
}

func (g *Gateway) authenticateBearer(r *http.Request) (*authContext, error) {
	raw := protocol.BearerToken(r)
	if raw == "" {
		return nil, errors.New("缺少 Bearer Token")
	}
	tok, err := g.store.GetMCPToken(r.Context(), storage.HashMCPToken(raw))
	if err != nil {
		return nil, errors.New("无效令牌")
	}
	if tok.TokenType != "access" {
		return nil, errors.New("令牌类型错误")
	}
	if !tok.RevokedAt.IsZero() {
		return nil, errors.New("令牌已撤销")
	}
	if time.Now().After(tok.ExpiresAt) {
		return nil, errors.New("令牌已过期")
	}
	client, err := g.store.GetMCPClient(r.Context(), tok.ClientID)
	if err != nil || client.Disabled {
		return nil, errors.New("客户端已禁用")
	}
	grants, _ := g.store.ListMCPGrantsForUser(r.Context(), tok.ClientID, tok.UserID)
	return &authContext{
		ClientID: tok.ClientID,
		UserID:   tok.UserID,
		Scopes:   parseScopes(tok.Scope),
		Grants:   grants,
	}, nil
}
