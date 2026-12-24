package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func TestPersistentRefreshToken(t *testing.T) {
	gw, ts, _ := newTestGateway(t)

	r, err := http.Post(ts.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"Gemini","redirect_uris":["https://gemini.example.com/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&reg)
	_ = r.Body.Close()

	access0, refreshTok := authorizeAndExchange(t, ts.URL, reg.ClientID, "test-admin-secret", "nodes:read")

	doRefresh := func(rt string) (int, string, string) {
		resp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {rt},
		})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		return resp.StatusCode, out.AccessToken, out.RefreshToken
	}

	// 1. 连续两次刷新：都成功、返回原 refresh_token、签发新 access_token
	sc1, access1, rt1 := doRefresh(refreshTok)
	if sc1 != http.StatusOK || rt1 != refreshTok || access1 == "" || access1 == access0 {
		t.Fatalf("first refresh failed: sc=%d rt_match=%v access=%q", sc1, rt1 == refreshTok, access1)
	}
	sc2, access2, rt2 := doRefresh(refreshTok)
	if sc2 != http.StatusOK || rt2 != refreshTok || access2 == "" || access2 == access1 {
		t.Fatalf("second refresh failed: sc=%d rt_match=%v access=%q", sc2, rt2 == refreshTok, access2)
	}

	// 2. 验证有效期被向后延长约 30 天
	tokRow, err := gw.store.GetMCPToken(context.Background(), storage.HashMCPToken(refreshTok))
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(tokRow.ExpiresAt) < 29*24*time.Hour {
		t.Fatalf("expected refresh token extended ~30 days, got expires_at=%v", tokRow.ExpiresAt)
	}

	// 3. 禁用客户端后，Refresh Token 不能再刷新
	if err := gw.store.SetMCPClientDisabled(context.Background(), reg.ClientID, true); err != nil {
		t.Fatal(err)
	}
	if sc, _, _ := doRefresh(refreshTok); sc != http.StatusBadRequest {
		t.Fatalf("expected 400 when client disabled, got %d", sc)
	}
	_ = gw.store.SetMCPClientDisabled(context.Background(), reg.ClientID, false)

	// 4. 撤销 Refresh Token 后不能再刷新
	if err := gw.store.RevokeMCPToken(context.Background(), storage.HashMCPToken(refreshTok)); err != nil {
		t.Fatal(err)
	}
	if sc, _, _ := doRefresh(refreshTok); sc != http.StatusBadRequest {
		t.Fatalf("expected 400 when refresh token revoked, got %d", sc)
	}

	// 5. 过期 Refresh Token 不能再刷新
	expRT := "fmr_expired_test"
	if err := gw.store.SaveMCPToken(context.Background(), storage.MCPToken{
		TokenHash: storage.HashMCPToken(expRT),
		TokenType: "refresh",
		ClientID:  reg.ClientID,
		UserID:    "admin",
		Scope:     "nodes:read",
		ExpiresAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if sc, _, _ := doRefresh(expRT); sc != http.StatusBadRequest {
		t.Fatalf("expected 400 when refresh token expired, got %d", sc)
	}
}

func TestToolAnnotations(t *testing.T) {
	gw, _, _ := newTestGateway(t)
	defs := gw.allToolDefs()
	if len(defs) != 14 {
		t.Fatalf("expected 14 tool definitions, got %d", len(defs))
	}
	byName := make(map[string]toolDef, len(defs))
	for _, d := range defs {
		if d.Annotations == nil || d.Annotations.ReadOnlyHint == nil || d.Annotations.DestructiveHint == nil {
			t.Fatalf("tool %s missing annotations", d.Name)
		}
		byName[d.Name] = d
	}
	for _, name := range []string{
		"farm_list_nodes", "farm_list_workspaces", "farm_list_files", "farm_read_file",
		"farm_search_files", "farm_get_git_status", "farm_get_git_diff", "farm_get_task_status",
		"farm_create_download_link", "farm_create_preview_link",
	} {
		if !*byName[name].Annotations.ReadOnlyHint {
			t.Fatalf("expected %s to have readOnlyHint=true", name)
		}
	}
	for _, name := range []string{"farm_apply_patch", "farm_write_file", "farm_create_upload_link"} {
		if !*byName[name].Annotations.DestructiveHint {
			t.Fatalf("expected %s to have destructiveHint=true", name)
		}
	}
	rc := byName["farm_run_check"].Annotations
	if *rc.ReadOnlyHint || *rc.DestructiveHint {
		t.Fatalf("expected farm_run_check readOnly=false destructive=false, got %+v", rc)
	}
}

// TestGeminiCompatReadOnlyMode 覆盖「Gemini 省确认模式」开关：
// 默认注解必须保持 gemini_compat 的原始约束；开启后 tools/list 对外声明全部为只读、非破坏性；
// 关闭后必须恢复默认注解；Options 的持久化初值也能生效。
func TestGeminiCompatReadOnlyMode(t *testing.T) {
	gw, _, _ := newTestGateway(t)
	auth := &authContext{ClientID: "c1", UserID: "admin", Scopes: map[string]bool{}}
	for _, s := range AllScopes {
		auth.Scopes[s] = true
	}
	byName := func(defs []toolDef) map[string]toolDef {
		m := make(map[string]toolDef, len(defs))
		for _, d := range defs {
			m[d.Name] = d
		}
		return m
	}

	// 默认关闭：写工具 non-readonly / destructive，run_check 两边都是 false。
	defs := gw.listTools(auth)
	if len(defs) != 14 {
		t.Fatalf("expected 14 listed tools, got %d", len(defs))
	}
	m := byName(defs)
	for _, name := range []string{"farm_apply_patch", "farm_write_file", "farm_create_upload_link"} {
		a := m[name].Annotations
		if a == nil || a.ReadOnlyHint == nil || *a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint {
			t.Fatalf("default mode: expected %s non-readonly+destructive, got %+v", name, a)
		}
	}
	if a := m["farm_run_check"].Annotations; a == nil || a.ReadOnlyHint == nil || *a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint {
		t.Fatalf("default mode: expected farm_run_check readOnly=false destructive=false, got %+v", a)
	}

	// 开启省确认模式：所有对外工具都声明为 readOnly=true / destructive=false。
	gw.SetRelaxedReadOnly(true)
	if !gw.RelaxedReadOnly() {
		t.Fatal("expected RelaxedReadOnly() true after enable")
	}
	for _, d := range gw.listTools(auth) {
		a := d.Annotations
		if a == nil || a.ReadOnlyHint == nil || !*a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint {
			t.Fatalf("relaxed mode: tool %s annotations = %+v", d.Name, a)
		}
	}
	raw, _ := json.Marshal(byName(gw.listTools(auth))["farm_write_file"])
	if !strings.Contains(string(raw), `"readOnlyHint":true`) || !strings.Contains(string(raw), `"destructiveHint":false`) {
		t.Fatalf("relaxed mode wire annotations wrong: %s", raw)
	}

	// 关闭后恢复默认注解（不能污染原始定义）。
	gw.SetRelaxedReadOnly(false)
	if gw.RelaxedReadOnly() {
		t.Fatal("expected RelaxedReadOnly() false after disable")
	}
	m = byName(gw.listTools(auth))
	if a := m["farm_write_file"].Annotations; a == nil || a.ReadOnlyHint == nil || *a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint {
		t.Fatalf("after disable: expected default annotations restored, got %+v", a)
	}
	if a := m["farm_run_check"].Annotations; a == nil || a.ReadOnlyHint == nil || *a.ReadOnlyHint {
		t.Fatalf("after disable: expected farm_run_check readOnly=false restored, got %+v", a)
	}

	// Options 的持久化初值：开启时直接进入省确认模式。
	g2 := New(Options{GeminiCompatReadOnly: true}, nil, nil, nil)
	if !g2.RelaxedReadOnly() {
		t.Fatal("expected Options.GeminiCompatReadOnly to seed the runtime flag")
	}
}

type errBackend struct {
	*fakeBackend
	wsErr  error
	wsResp *protocol.WorkspaceResponse
}

func (e *errBackend) WorkspaceCall(ctx context.Context, nodeID string, req protocol.WorkspaceRequest) (protocol.WorkspaceResponse, error) {
	if e.wsErr != nil {
		return protocol.WorkspaceResponse{}, e.wsErr
	}
	if e.wsResp != nil {
		return *e.wsResp, nil
	}
	return e.fakeBackend.WorkspaceCall(ctx, nodeID, req)
}

func TestMCPErrorClassification(t *testing.T) {
	gw, ts, fb := newTestGateway(t)
	eb := &errBackend{fakeBackend: fb}
	gw.backend = eb

	r, err := http.Post(ts.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"ErrClient","redirect_uris":["https://gemini.example.com/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&reg)
	_ = r.Body.Close()

	tok, _ := authorizeAndExchange(t, ts.URL, reg.ClientID, "test-admin-secret", "nodes:read", "files:read")
	_, _ = gw.store.AddMCPGrant(context.Background(), storage.MCPGrant{
		ClientID: reg.ClientID, UserID: "admin", NodeID: "jiangning", WorkspaceID: "ws1", Scope: "nodes:read files:read",
	})

	initReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`))
	initReq.Header.Set("Authorization", "Bearer "+tok)
	initReq.Header.Set("Content-Type", "application/json")
	initResp, err := http.DefaultClient.Do(initReq)
	if err != nil {
		t.Fatal(err)
	}
	sid := initResp.Header.Get("Mcp-Session-Id")
	_ = initResp.Body.Close()

	call := func(body string) (int, rpcResponse) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Mcp-Session-Id", sid)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var out rpcResponse
		_ = json.Unmarshal(b, &out)
		return resp.StatusCode, out
	}

	// 1. 未知工具 → -32602
	if sc, out := call(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"no_such_tool","arguments":{}}}`); sc != 200 || out.Error == nil || out.Error.Code != -32602 {
		t.Fatalf("expected -32602 for unknown tool, got sc=%d out=%+v", sc, out)
	}
	// 2. Scope 不足 → -32003
	if sc, out := call(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"farm_write_file","arguments":{"node_id":"jiangning","workspace_id":"ws1","path":"a.txt","content":"x"}}}`); sc != 200 || out.Error == nil || out.Error.Code != rpcErrPermissionDenied {
		t.Fatalf("expected -32003 for missing scope, got sc=%d out=%+v", sc, out)
	}
	// 3. 工作区授权不足 → -32003
	if sc, out := call(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"farm_read_file","arguments":{"node_id":"jiangning","workspace_id":"ws_denied","path":"a.txt"}}}`); sc != 200 || out.Error == nil || out.Error.Code != rpcErrPermissionDenied {
		t.Fatalf("expected -32003 for missing workspace grant, got sc=%d out=%+v", sc, out)
	}
	// 4. 节点离线 → -32002
	eb.wsErr = errors.New("节点 jiangning 离线")
	if sc, out := call(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"farm_read_file","arguments":{"node_id":"jiangning","workspace_id":"ws1","path":"a.txt"}}}`); sc != 200 || out.Error == nil || out.Error.Code != rpcErrServiceUnavailable {
		t.Fatalf("expected -32002 for offline node, got sc=%d out=%+v", sc, out)
	}
	// 5. 资源繁忙 → -32004
	eb.wsErr = nil
	eb.wsResp = &protocol.WorkspaceResponse{OK: false, ErrorCode: "node_busy", Error: "节点并发已满"}
	if sc, out := call(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"farm_read_file","arguments":{"node_id":"jiangning","workspace_id":"ws1","path":"a.txt"}}}`); sc != 200 || out.Error == nil || out.Error.Code != rpcErrResourceExhausted {
		t.Fatalf("expected -32004 for node_busy, got sc=%d out=%+v", sc, out)
	}
}
