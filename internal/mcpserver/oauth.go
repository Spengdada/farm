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
	"sort"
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
<title>授权 {{.ClientName}} · Farm MCP</title>
<style>
:root{
  --bg:#f5f5f7;--card:#ffffff;--surface:#f7f8fa;--text:#1d1d1f;--sub:#5f6368;--muted:#86868b;
  --border:rgba(0,0,0,.08);--border-strong:rgba(0,0,0,.15);
  --accent:#0b57d0;--accent-hover:#0842a0;--accent-soft:rgba(11,87,208,.08);
  --warn:#b25000;--warn-bg:rgba(255,159,10,.12);
  --err:#c5221f;--err-bg:rgba(217,48,37,.08);
  --shadow:0 2px 8px rgba(0,0,0,.04),0 24px 56px -24px rgba(15,23,42,.18);
}
@media (prefers-color-scheme:dark){
  :root{
    --bg:#16171a;--card:#1f2125;--surface:#272a30;--text:#f5f5f7;--sub:#b4b8c2;--muted:#8b909c;
    --border:rgba(255,255,255,.09);--border-strong:rgba(255,255,255,.18);
    --accent:#4c8df6;--accent-hover:#6aa3ff;--accent-soft:rgba(76,141,246,.16);
    --warn:#ffb74d;--warn-bg:rgba(255,183,77,.14);
    --err:#ff7b72;--err-bg:rgba(255,123,114,.14);
    --shadow:0 2px 12px rgba(0,0,0,.36),0 30px 70px -28px rgba(0,0,0,.68);
  }
}
*{box-sizing:border-box}
body{
  margin:0;min-height:100vh;padding:24px 16px;
  display:flex;justify-content:center;align-items:center;
  font-family:-apple-system,BlinkMacSystemFont,"SF Pro Text","Google Sans","PingFang SC","Microsoft YaHei UI",system-ui,sans-serif;
  background:
    radial-gradient(640px 360px at 16% 12%,rgba(66,133,244,.08),transparent 65%),
    radial-gradient(560px 320px at 84% 88%,rgba(155,114,203,.07),transparent 65%),
    var(--bg);
  color:var(--text);-webkit-font-smoothing:antialiased;
}
.card{
  width:100%;max-width:540px;background:var(--card);
  border:1px solid var(--border);border-radius:24px;
  padding:26px 26px 22px;box-shadow:var(--shadow);
}
.brand{display:flex;align-items:center;gap:12px;margin-bottom:14px}
.mark{
  width:42px;height:42px;border-radius:14px;flex:0 0 auto;
  display:grid;place-items:center;
  background:linear-gradient(135deg,#4285f4 0%,#7b61ff 100%);
  color:#fff;box-shadow:0 8px 20px -10px rgba(66,133,244,.65);
}
.brand-text{min-width:0}
.kicker{font-size:11px;font-weight:600;letter-spacing:.04em;text-transform:uppercase;color:var(--muted)}
h1{font-size:20px;line-height:1.25;font-weight:650;margin:2px 0 0;letter-spacing:-.02em}
.desc{font-size:13px;line-height:1.55;color:var(--sub);margin:0 0 12px}
.client-pills{display:flex;flex-wrap:wrap;gap:6px;margin-bottom:14px}
.client-pill{
  display:inline-flex;align-items:center;gap:6px;
  padding:5px 10px;border-radius:999px;background:var(--surface);
  border:1px solid var(--border);font-size:12px;color:var(--sub);max-width:100%;
}
.client-pill code{font-family:ui-monospace,SFMono-Regular,Consolas,monospace;font-size:11.5px;color:var(--text);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.err{
  background:var(--err-bg);color:var(--err);border:1px solid rgba(217,48,37,.22);
  border-radius:12px;padding:10px 12px;font-size:13px;margin-bottom:14px;
}
.field-label{display:flex;align-items:center;justify-content:space-between;font-size:12.5px;font-weight:600;color:var(--text);margin:14px 0 7px}
.field-label span{font-weight:400;color:var(--muted);font-size:11.5px}
input[type=password],input[type=text]{
  width:100%;height:40px;padding:0 13px;border-radius:12px;
  border:1px solid var(--border-strong);background:var(--surface);
  color:var(--text);font-size:13.5px;outline:none;transition:border-color .16s,box-shadow .16s,background .16s;
}
input[type=password]:focus,input[type=text]:focus{
  border-color:var(--accent);background:var(--card);
  box-shadow:0 0 0 3px var(--accent-soft);
}
.nodes-box{
  display:flex;flex-wrap:wrap;gap:7px;padding:10px;border-radius:14px;
  background:var(--surface);border:1px solid var(--border);max-height:132px;overflow-y:auto;
}
.node-chip{
  position:relative;display:inline-flex;align-items:center;gap:6px;
  padding:5px 11px;border-radius:999px;background:var(--card);
  border:1px solid var(--border);font-size:12.5px;color:var(--sub);cursor:pointer;user-select:none;
  transition:border-color .14s,background .14s,color .14s;
}
.node-chip:hover{border-color:var(--border-strong)}
.node-chip input{position:absolute;opacity:0;width:0;height:0;pointer-events:none}
.node-chip:has(input:checked){background:var(--accent-soft);border-color:rgba(11,87,208,.42);color:var(--accent);font-weight:600}
.node-chip small{font-family:ui-monospace,SFMono-Regular,Consolas,monospace;font-size:11px;opacity:.72}
.dot{width:6px;height:6px;border-radius:50%;background:var(--muted);opacity:.5}
.dot.on{background:#22c55e;opacity:1}
.tiers{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:8px;margin-bottom:10px}
.tier{
  display:flex;flex-direction:column;gap:4px;padding:10px 11px;border-radius:13px;
  border:1.5px solid var(--border);background:var(--surface);text-align:left;cursor:pointer;
  transition:border-color .14s,background .14s;
}
.tier:hover{border-color:var(--border-strong)}
.tier[aria-pressed=true]{border-color:var(--accent);background:var(--accent-soft)}
.tier.risk[aria-pressed=true]{border-color:var(--warn);background:var(--warn-bg)}
.tier-top{display:flex;align-items:center;justify-content:space-between;gap:4px}
.tier-top b{font-size:12.5px;color:var(--text)}
.tier p{margin:0;font-size:11px;line-height:1.4;color:var(--muted)}
.badge-info{font-size:10px;font-weight:600;color:var(--accent);background:var(--accent-soft);padding:1px 6px;border-radius:999px}
.badge-warn{font-size:10px;font-weight:600;color:var(--warn);background:var(--warn-bg);padding:1px 6px;border-radius:999px}
details.adv{border:1px solid var(--border);border-radius:13px;background:var(--surface);padding:9px 12px}
details.adv summary{display:flex;align-items:center;justify-content:space-between;font-size:12px;font-weight:600;color:var(--sub);cursor:pointer;list-style:none}
details.adv summary::-webkit-details-marker{display:none}
.group-title{font-size:11px;font-weight:600;color:var(--muted);margin:10px 0 6px;display:flex;align-items:center;gap:6px}
.scopes{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:6px}
.scope{
  display:flex;align-items:center;gap:8px;padding:7px 9px;border-radius:10px;
  background:var(--card);border:1px solid var(--border);cursor:pointer;
  transition:border-color .14s,background .14s;
}
.scope:hover{border-color:var(--border-strong)}
.scope:has(input:checked){background:var(--accent-soft);border-color:rgba(11,87,208,.28)}
.scope input{width:15px;height:15px;accent-color:var(--accent);margin:0;flex:0 0 auto;cursor:pointer}
.scope-label{font-size:12px;font-weight:500;color:var(--text);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.actions{margin-top:18px;display:grid;grid-template-columns:1fr 1.6fr;gap:10px}
.btn-deny{
  height:44px;border-radius:999px;border:1px solid var(--border-strong);
  background:var(--surface);color:var(--sub);font-size:14px;font-weight:600;
  cursor:pointer;transition:background .15s,border-color .15s,transform .1s;
}
.btn-deny:hover{background:var(--border);color:var(--text)}
.btn-deny:active{transform:scale(.99)}
button[type=submit]{
  width:100%;height:44px;border:0;border-radius:999px;
  background:var(--accent);color:#fff;font-size:14.5px;font-weight:600;
  cursor:pointer;transition:background .15s,transform .1s;
}
button[type=submit]:hover{background:var(--accent-hover)}
button[type=submit]:active{transform:scale(.99)}
.foot{
  margin:14px 0 0;padding-top:12px;border-top:1px solid var(--border);
  font-size:11.5px;line-height:1.5;color:var(--muted);text-align:center;
}
@media (max-width:520px){.tiers,.scopes{grid-template-columns:1fr}}
</style></head><body><div class="card">
<div class="brand">
  <div class="mark" aria-hidden="true">
    <svg width="22" height="22" viewBox="0 0 24 24" fill="none">
      <path d="M12 2.5c.8 5.2 4.3 8.7 9.5 9.5-5.2.8-8.7 4.3-9.5 9.5-.8-5.2-4.3-8.7-9.5-9.5 5.2-.8 8.7-4.3 9.5-9.5Z" fill="currentColor"/>
    </svg>
  </div>
  <div class="brand-text">
    <div class="kicker">Farm MCP Gateway</div>
    <h1>连接 {{.ClientName}} 到 Farm</h1>
  </div>
</div>
<p class="desc">一步完成设备与权限授权，允许连接后即可直接使用；随时可在 Farm 控制台调整或撤销。</p>
<div class="client-pills">
  <div class="client-pill">客户端 ID <code>{{.ClientID}}</code></div>
  {{if .RedirectHost}}<div class="client-pill" title="{{.RedirectURI}}">回调目标 <code>{{.RedirectHost}}</code></div>{{end}}
</div>
{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
<form method="POST" action="/oauth/authorize">
<input type="hidden" name="client_id" value="{{.ClientID}}">
<input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
<input type="hidden" name="state" value="{{.State}}">
<input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
<input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
<label class="field-label" for="cred">Farm 管理令牌或运维密码<span>仅用于本次验证</span></label>
<input id="cred" type="password" name="credential" required autofocus autocomplete="current-password" placeholder="输入管理员令牌或运维密码">

<div class="field-label">开放设备<span>选「全部节点」自动互斥，不选则仅连接不放行</span></div>
<div class="nodes-box" id="nodes-box">
{{range .Nodes}}<label class="node-chip" title="{{.Name}} ({{.ID}})"><input type="checkbox" name="node_id" value="{{.ID}}" {{if .Checked}}checked{{end}}>{{if ne .ID "*"}}<i class="dot {{if .Online}}on{{end}}"></i>{{end}}<span>{{.Name}}</span>{{if and (ne .ID "*") (ne .Name .ID)}}<small>{{.ID}}</small>{{end}}</label>{{end}}
</div>

<div class="field-label">权限档位<span>默认仅只读，安全可用</span></div>
<div class="tiers" id="tier-bar">
  <button type="button" class="tier" data-tier="readonly" aria-pressed="true"><div class="tier-top"><b>仅只读</b><span class="badge-info">推荐</span></div><p>查看节点、读文件、搜索与 Git 只读</p></button>
  <button type="button" class="tier risk" data-tier="dev" aria-pressed="false"><div class="tier-top"><b>读写 + 检查</b><span class="badge-warn">含写入</span></div><p>含文件写入、Git 写入与构建检查</p></button>
  <button type="button" class="tier risk" data-tier="full" aria-pressed="false"><div class="tier-top"><b>全权限</b><span class="badge-warn">高风险</span></div><p>开放全部文件、检查与上传下载能力</p></button>
</div>

<details class="adv">
  <summary>高级选项：工作区范围与细粒度权限 <span id="scope-cnt"></span></summary>
  <label class="field-label" for="ws-id" style="margin-top:10px">工作区 ID<span>默认 * 表示全部已登记工作区</span></label>
  <input id="ws-id" type="text" name="workspace_id" value="{{.WorkspaceID}}" placeholder="* 表示全部工作区" autocomplete="off">
  <div class="group-title">只读权限</div>
  <div class="scopes">
  {{range .ReadScopes}}<label class="scope" title="{{.Name}}"><input type="checkbox" name="scope" value="{{.Name}}" {{if .Checked}}checked{{end}}><span class="scope-label">{{.Label}}</span></label>{{end}}
  </div>
  <div class="group-title">写入、任务与传输权限 <span class="badge-warn">高风险</span></div>
  <div class="scopes">
  {{range .WriteScopes}}<label class="scope" title="{{.Name}}"><input type="checkbox" name="scope" value="{{.Name}}" {{if .Checked}}checked{{end}}><span class="scope-label">{{.Label}}</span></label>{{end}}
  </div>
</details>

<div class="actions">
  <button type="submit" name="decision" value="deny" class="btn-deny" formnovalidate>拒绝</button>
  <button type="submit" name="decision" value="allow">允许连接并授权</button>
</div>
</form>
<p class="foot">OAuth 2.1 · PKCE S256 · 随时可在 Farm 控制台撤销</p>
<script>
(function(){
  var presets={
    readonly:['nodes:read','workspace:read','files:read','files:search','git:read','files:download'],
    dev:['nodes:read','workspace:read','files:read','files:search','git:read','files:write','git:write','tasks:run','files:download'],
    full:['nodes:read','workspace:read','files:read','files:search','git:read','files:write','git:write','tasks:run','files:upload','files:download']
  };
  var boxes=[].slice.call(document.querySelectorAll('input[name="scope"]'));
  var tiers=[].slice.call(document.querySelectorAll('[data-tier]'));
  var cntEl=document.getElementById('scope-cnt');
  function sync(){
    var sel=boxes.filter(function(b){return b.checked}).map(function(b){return b.value});
    if(cntEl) cntEl.textContent='已选 '+sel.length+' 项';
    tiers.forEach(function(btn){
      var p=presets[btn.dataset.tier]||[];
      var ok=p.length===sel.length && p.every(function(v){return sel.indexOf(v)!==-1});
      btn.setAttribute('aria-pressed',ok?'true':'false');
    });
  }
  tiers.forEach(function(btn){
    btn.addEventListener('click',function(){
      var p=presets[btn.dataset.tier]||[];
      boxes.forEach(function(b){b.checked=p.indexOf(b.value)!==-1});
      sync();
    });
  });
  boxes.forEach(function(b){b.addEventListener('change',sync)});
  var nodeBoxes=[].slice.call(document.querySelectorAll('input[name="node_id"]'));
  nodeBoxes.forEach(function(cb){
    cb.addEventListener('change',function(){
      if(cb.value==='*' && cb.checked){nodeBoxes.forEach(function(o){if(o.value!=='*')o.checked=false})}
      else if(cb.value!=='*' && cb.checked){nodeBoxes.forEach(function(o){if(o.value==='*')o.checked=false})}
    });
  });
  sync();
})();
</script>
</div></body></html>`))

type scopeOption struct {
	Name    string
	Label   string
	Checked bool
}

type nodeOption struct {
	ID      string
	Name    string
	Online  bool
	Checked bool
}

var scopeLabels = map[string]string{
	"nodes:read":     "查看授权节点状态",
	"workspace:read": "查看已登记工作区",
	"files:read":     "浏览与读取文件",
	"files:search":   "搜索工作区内容",
	"git:read":       "查看 Git 状态与差异",
	"files:write":    "写入与修补文件",
	"git:write":      "执行 Git 写操作",
	"tasks:run":      "运行预注册构建检查",
	"files:upload":   "创建文件上传链接",
	"files:download": "创建下载与预览链接",
}

func buildScopeGroups(selected []string) ([]scopeOption, []scopeOption) {
	readSet := make(map[string]bool, len(DefaultReadOnlyScopes)+1)
	for _, s := range DefaultReadOnlyScopes {
		readSet[s] = true
	}
	readSet["files:download"] = true

	checkedSet := readSet
	if len(selected) > 0 {
		checkedSet = make(map[string]bool, len(selected))
		for _, s := range selected {
			checkedSet[s] = true
		}
	}
	var readOpts, writeOpts []scopeOption
	for _, s := range AllScopes {
		opt := scopeOption{Name: s, Label: scopeLabels[s], Checked: checkedSet[s]}
		if opt.Label == "" {
			opt.Label = s
		}
		if readSet[s] {
			readOpts = append(readOpts, opt)
		} else {
			writeOpts = append(writeOpts, opt)
		}
	}
	return readOpts, writeOpts
}

func (g *Gateway) buildAuthorizeNodeOptions(ctx context.Context, selected []string) []nodeOption {
	selSet := make(map[string]bool)
	if selected == nil {
		selSet["*"] = true
	} else {
		for _, id := range selected {
			if v := strings.TrimSpace(id); v != "" {
				selSet[v] = true
			}
		}
	}
	out := []nodeOption{{
		ID:      "*",
		Name:    "全部节点",
		Online:  true,
		Checked: selSet["*"],
	}}
	nodes, err := g.backend.ListNodes(ctx)
	if err != nil {
		return out
	}
	sort.Slice(nodes, func(i, j int) bool {
		oi := nodes[i].ConnStatus == protocol.Online
		oj := nodes[j].ConnStatus == protocol.Online
		if oi != oj {
			return oi
		}
		ni := nodes[i].Alias
		if ni == "" {
			ni = nodes[i].NodeID
		}
		nj := nodes[j].Alias
		if nj == "" {
			nj = nodes[j].NodeID
		}
		return ni < nj
	})
	for _, n := range nodes {
		name := strings.TrimSpace(n.Alias)
		if name == "" {
			name = n.NodeID
		}
		out = append(out, nodeOption{
			ID:      n.NodeID,
			Name:    name,
			Online:  n.ConnStatus == protocol.Online,
			Checked: !selSet["*"] && selSet[n.NodeID],
		})
	}
	return out
}

func normalizeGrantNodes(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	var out []string
	for _, s := range raw {
		v := strings.TrimSpace(s)
		if v == "" || seen[v] {
			continue
		}
		if v == "*" {
			return []string{"*"}
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func redirectHostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host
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

	readOpts, writeOpts := buildScopeGroups(nil)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	_ = authorizeTmpl.Execute(w, map[string]any{
		"ClientName":          client.ClientName,
		"ClientID":            client.ClientID,
		"RedirectURI":         redirectURI,
		"RedirectHost":        redirectHostOf(redirectURI),
		"State":               state,
		"CodeChallenge":       challenge,
		"CodeChallengeMethod": method,
		"WorkspaceID":         "*",
		"Nodes":               g.buildAuthorizeNodeOptions(r.Context(), nil),
		"ReadScopes":          readOpts,
		"WriteScopes":         writeOpts,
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
	selectedNodes := r.Form["node_id"]
	workspaceID := strings.TrimSpace(r.FormValue("workspace_id"))
	if workspaceID == "" {
		workspaceID = "*"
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
	if method != "S256" || challenge == "" {
		http.Error(w, "PKCE S256 required", http.StatusBadRequest)
		return
	}

	if r.FormValue("decision") == "deny" {
		u, _ := url.Parse(redirectURI)
		q := u.Query()
		q.Set("error", "access_denied")
		if state != "" {
			q.Set("state", state)
		}
		u.RawQuery = q.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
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
		readOpts, writeOpts := buildScopeGroups(selected)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Frame-Options", "DENY")
		w.WriteHeader(http.StatusUnauthorized)
		_ = authorizeTmpl.Execute(w, map[string]any{
			"ClientName":          client.ClientName,
			"ClientID":            client.ClientID,
			"RedirectURI":         redirectURI,
			"RedirectHost":        redirectHostOf(redirectURI),
			"State":               state,
			"CodeChallenge":       challenge,
			"CodeChallengeMethod": method,
			"WorkspaceID":         workspaceID,
			"Nodes":               g.buildAuthorizeNodeOptions(r.Context(), selectedNodes),
			"ReadScopes":          readOpts,
			"WriteScopes":         writeOpts,
			"Error":               "认证失败：管理员令牌或运维密码无效，请重新输入。",
		})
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

	// 一步授权：仅当用户在同意页显式勾选了目标节点时，自动创建对应的 MCPGrant。
	// 未勾选任何节点（或 API 表单未传 node_id）时仍保持零节点默认权限。
	if grantNodes := normalizeGrantNodes(selectedNodes); len(grantNodes) > 0 {
		existing, _ := g.store.ListMCPGrantsForUser(r.Context(), clientID, userID)
		for _, nid := range grantNodes {
			dup := false
			for _, ex := range existing {
				if ex.NodeID == nid && ex.WorkspaceID == workspaceID && ex.Scope == scopeStr {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			_, _ = g.store.AddMCPGrant(r.Context(), storage.MCPGrant{
				ClientID:    clientID,
				UserID:      userID,
				NodeID:      nid,
				WorkspaceID: workspaceID,
				Scope:       scopeStr,
			})
		}
	}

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
	tokHash := storage.HashMCPToken(raw)
	accessRaw := "fma_" + newRandomToken(24)
	now := time.Now()

	// Persistent Linking：保持原 Refresh Token 不变，只签发新的 Access Token 并向后延长有效期。
	tok, err := g.store.RefreshMCPTokenPersistent(r.Context(), tokHash, storage.MCPToken{
		TokenHash: storage.HashMCPToken(accessRaw),
		TokenType: "access",
		ExpiresAt: now.Add(g.opt.AccessTokenTTL),
	}, now.Add(g.opt.RefreshTokenTTL))
	if err != nil {
		g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
			ToolName:  "oauth",
			Operation: "refresh",
			Result:    "denied",
			ErrorCode: "invalid_grant",
		})
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "refresh_token 无效、已撤销或已过期"})
		return
	}
	g.store.AddMCPAudit(r.Context(), storage.MCPAuditLog{
		UserID:    tok.UserID,
		ClientID:  tok.ClientID,
		ToolName:  "oauth",
		Operation: "refresh",
		Result:    "ok",
	})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessRaw,
		"token_type":    "Bearer",
		"expires_in":    int(g.opt.AccessTokenTTL.Seconds()),
		"refresh_token": raw,
		"scope":         tok.Scope,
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
	// L2 无域名静态 Bearer Token 鉴权（开启 token 模式或显式配置 StaticToken 时生效）。
	if g.opt.StaticToken != "" && constantTimeEqual(raw, g.opt.StaticToken) {
		return &authContext{
			ClientID: "static_token",
			UserID:   "admin",
			Scopes:   parseScopes(strings.Join(AllScopes, " ")),
			Grants: []storage.MCPGrant{{
				ClientID:    "static_token",
				UserID:      "admin",
				NodeID:      "*",
				WorkspaceID: "*",
				Scope:       "*",
			}},
		}, nil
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
