package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

type fakeBackend struct {
	mu               sync.Mutex
	metered          map[string]bool
	files            map[string]string
	lastRunCheckArgs string
}

func (f *fakeBackend) ListNodes(ctx context.Context) ([]protocol.NodeView, error) {
	return []protocol.NodeView{
		{NodeID: "jiangning", Alias: "江宁", OS: "windows", ConnStatus: protocol.Online, LastSeenAt: time.Now()},
		{NodeID: "lte1", Alias: "4G节点", OS: "linux", ConnStatus: protocol.Online, Metered: true, LastSeenAt: time.Now()},
	}, nil
}

func (f *fakeBackend) IsMeteredNode(nodeID string) bool { return f.metered[nodeID] }

func (f *fakeBackend) AuthenticateUser(cred string) (string, bool) {
	switch cred {
	case "test-admin-secret":
		return "admin", true
	case "user-b-secret":
		return "user-b", true
	}
	return "", false
}

func (f *fakeBackend) GetWorkspaceSummaries(nodeID string) []protocol.WorkspaceSummary {
	return []protocol.WorkspaceSummary{
		{WorkspaceID: "totry_front", Name: "前端项目", NodeID: nodeID, Enabled: true, ReadEnabled: true, WriteEnabled: true},
	}
}

func (f *fakeBackend) GetJob(ctx context.Context, jobID string) (*protocol.JobView, error) {
	return &protocol.JobView{JobID: jobID, TargetNode: "jiangning", Status: protocol.Done, ExitCode: 0, UpdatedAt: time.Now()}, nil
}

func (f *fakeBackend) WorkspaceCall(ctx context.Context, nodeID string, req protocol.WorkspaceRequest) (protocol.WorkspaceResponse, error) {
	switch req.Operation {
	case protocol.WsListWorkspaces:
		b, _ := json.Marshal(map[string]any{"workspaces": f.GetWorkspaceSummaries(nodeID)})
		return protocol.WorkspaceResponse{RequestID: req.RequestID, OK: true, Data: b}, nil
	case protocol.WsReadFile:
		body, ok := f.files[req.RelativePath]
		if !ok {
			return protocol.WorkspaceResponse{RequestID: req.RequestID, OK: false, ErrorCode: "not_found", Error: "missing"}, nil
		}
		b, _ := json.Marshal(map[string]any{"content": body, "sha256": storage.HashMCPToken(body)})
		return protocol.WorkspaceResponse{RequestID: req.RequestID, OK: true, Data: b}, nil
	case protocol.WsWriteFile:
		var args struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(req.Args, &args)
		f.files[req.RelativePath] = args.Content
		b, _ := json.Marshal(map[string]any{"bytes_written": len(args.Content)})
		return protocol.WorkspaceResponse{RequestID: req.RequestID, OK: true, Data: b}, nil
	case protocol.WsRunCheck:
		f.mu.Lock()
		f.lastRunCheckArgs = string(req.Args)
		f.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"status": "done", "exit_code": 0, "output": "async-ok"})
		return protocol.WorkspaceResponse{RequestID: req.RequestID, OK: true, Data: b}, nil
	default:
		return protocol.WorkspaceResponse{RequestID: req.RequestID, OK: false, ErrorCode: "unsupported_op"}, nil
	}
}

func newTestGateway(t *testing.T) (*Gateway, *httptest.Server, *fakeBackend) {
	t.Helper()
	st, err := storage.Open(filepath.Join(t.TempDir(), "farm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fb := &fakeBackend{
		metered: map[string]bool{"lte1": true},
		files:   map[string]string{"index.html": "<h1>Hello Preview</h1>"},
	}
	gw := New(Options{
		PublicURL:           "https://mcp.example.com",
		MeteredDailyBytes:   12,
		MeteredMonthlyBytes: 100,
		OAuthRegisterPerMin: 5,
		FileLinkTTL:         5 * time.Minute,
	}, st, fb, nil)
	ts := httptest.NewServer(gw.Handler())
	t.Cleanup(ts.Close)
	return gw, ts, fb
}

func authorizeAndExchange(t *testing.T, tsURL, clientID, cred string, scopes ...string) (string, string) {
	t.Helper()
	verifier := "super-secret-pkce-verifier-string-123456"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	form := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {"https://gemini.example.com/cb"},
		"state":                 {"xyz"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"credential":            {cred},
		"scope":                 scopes,
	}
	authResp, err := client.PostForm(tsURL+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = authResp.Body.Close()
	if authResp.StatusCode != http.StatusFound {
		t.Fatalf("authorize expected 302, got %d", authResp.StatusCode)
	}
	loc, _ := url.Parse(authResp.Header.Get("Location"))
	code := loc.Query().Get("code")

	tokResp, err := http.PostForm(tsURL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {"https://gemini.example.com/cb"},
		"client_id":     {clientID},
	})
	if err != nil {
		t.Fatal(err)
	}
	var toks struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&toks)
	_ = tokResp.Body.Close()
	if toks.AccessToken == "" || toks.RefreshToken == "" {
		t.Fatalf("token exchange failed: %+v", toks)
	}
	return toks.AccessToken, toks.RefreshToken
}

func TestOAuthIsolationAndDefaultZeroGrantAndConcurrentRefresh(t *testing.T) {
	gw, ts, fb := newTestGateway(t)

	// 1. 未授权返回 401 + resource_metadata
	resp, _ := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "oauth-protected-resource") {
		t.Fatalf("expected 401 with resource_metadata, got %d", resp.StatusCode)
	}

	// 2. DCR 注册客户端
	regResp, err := http.Post(ts.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"Gemini Test","redirect_uris":["https://gemini.example.com/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(regResp.Body).Decode(&reg)
	_ = regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated || reg.ClientID == "" {
		t.Fatalf("DCR failed: %d", regResp.StatusCode)
	}

	// 3. 授权但未给 Grant → 默认零节点/工作区权限！
	accessTok, refreshTok := authorizeAndExchange(t, ts.URL, reg.ClientID, "test-admin-secret",
		"nodes:read", "workspace:read", "files:read", "files:download", "files:upload", "tasks:run")

	callMCP := func(token, sessionID, body string) (int, string, string) {
		req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, r.Header.Get("Mcp-Session-Id"), string(b)
	}

	// Session 初始化与校验
	sc, sid, _ := callMCP(accessTok, "", `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`)
	if sc != 200 || sid == "" {
		t.Fatalf("initialize failed: %d sid=%q", sc, sid)
	}
	badSC, _, _ := callMCP(accessTok, "bogus-session-id", `{"jsonrpc":"2.0","id":0,"method":"ping"}`)
	if badSC != http.StatusNotFound {
		t.Fatalf("expected 404 for bogus session, got %d", badSC)
	}

	// 无 Grant 时 farm_list_nodes 应返回空列表
	_, _, emptyNodes := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"farm_list_nodes","arguments":{}}}`)
	if strings.Contains(emptyNodes, "江宁") {
		t.Fatalf("new client should have zero workspace/node grants by default! got: %s", emptyNodes)
	}

	// 给 user-b 加 Grant → admin 的 Token 仍不能访问（严格 UserID 隔离）
	_, _ = gw.store.AddMCPGrant(context.Background(), storage.MCPGrant{
		ClientID:    reg.ClientID,
		UserID:      "user-b",
		NodeID:      "jiangning",
		WorkspaceID: "totry_front",
		Scope:       "nodes:read workspace:read files:read files:download files:upload tasks:run",
	})
	_, _, stillEmpty := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"farm_list_nodes","arguments":{}}}`)
	if strings.Contains(stillEmpty, "江宁") {
		t.Fatalf("UserID isolation broken! admin accessed user-b grant: %s", stillEmpty)
	}

	// 给 admin 显式授权 jiangning/totry_front 及 lte1/totry_front
	_, _ = gw.store.AddMCPGrant(context.Background(), storage.MCPGrant{
		ClientID:    reg.ClientID,
		UserID:      "admin",
		NodeID:      "jiangning",
		WorkspaceID: "totry_front",
		Scope:       "nodes:read workspace:read files:read files:download files:upload tasks:run",
	})
	_, _ = gw.store.AddMCPGrant(context.Background(), storage.MCPGrant{
		ClientID:    reg.ClientID,
		UserID:      "admin",
		NodeID:      "lte1",
		WorkspaceID: "totry_front",
		Scope:       "files:download",
	})

	_, _, nodesOut := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"farm_list_nodes","arguments":{}}}`)
	if !strings.Contains(nodesOut, "江宁") {
		t.Fatalf("expected authorized node jiangning, got: %s", nodesOut)
	}

	// 4. 多段 Range 下载会话 + HEAD 不扣流量
	// 注意：WorkspaceCall(WsReadFile) 每次读取完整文件，因此 4G 节点按 max_size 保守预占、
	// 并按实际 Agent→Hub（w2h=22B）结算。此处调大测试配额至 48B、max_size=24B 以覆盖预占与拦截。
	gw.opt.MeteredDailyBytes = 48
	_, _, dlOut := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"farm_create_download_link","arguments":{"node_id":"lte1","workspace_id":"totry_front","path":"index.html","max_size":24}}}`)
	var dlRPC struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(dlOut), &dlRPC)
	var dlInfo struct {
		DownloadURL string `json:"download_url"`
	}
	_ = json.Unmarshal([]byte(dlRPC.Result.Content[0].Text), &dlInfo)
	dlTok := dlInfo.DownloadURL[strings.LastIndex(dlInfo.DownloadURL, "/")+1:]

	// HEAD 不耗配额
	headReq, _ := http.NewRequest(http.MethodHead, ts.URL+"/dl/"+dlTok, nil)
	headResp, _ := http.DefaultClient.Do(headReq)
	_ = headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD failed: %d", headResp.StatusCode)
	}
	dayKey := time.Now().UTC().Format("2006-01-02")
	if used, _ := gw.store.GetTransferBytes(context.Background(), "lte1", dayKey); used != 0 {
		t.Fatalf("HEAD should consume 0 bytes, got %d", used)
	}

	// 两次 Range 请求（各向客户端发送 4 字节，但 Agent→Hub 各传 22 字节），总计 4G 用量 44 ≤ 48
	for _, rng := range []string{"bytes=0-3", "bytes=4-7"} {
		r, _ := http.NewRequest(http.MethodGet, ts.URL+"/dl/"+dlTok, nil)
		r.Header.Set("Range", rng)
		rr, _ := http.DefaultClient.Do(r)
		body, _ := io.ReadAll(rr.Body)
		_ = rr.Body.Close()
		if rr.StatusCode != http.StatusPartialContent || len(body) != 4 {
			t.Fatalf("range %s failed: %d len=%d", rng, rr.StatusCode, len(body))
		}
	}
	if used, _ := gw.store.GetTransferBytes(context.Background(), "lte1", dayKey); used != 44 {
		t.Fatalf("expected accurate metered w2h usage 44 bytes, got %d", used)
	}

	// 第三次 Range 请求（预占 max_size=24，44+24=68 > 48）应被 4G 配额在读取前直接拦截
	r3, _ := http.NewRequest(http.MethodGet, ts.URL+"/dl/"+dlTok, nil)
	r3.Header.Set("Range", "bytes=0-5")
	rr3, _ := http.DefaultClient.Do(r3)
	_ = rr3.Body.Close()
	if rr3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when exceeding metered daily quota, got %d", rr3.StatusCode)
	}

	// 5. 异步 farm_run_check 返回 task_id，随后查询得到结果
	_, _, chkOut := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"farm_run_check","arguments":{"node_id":"jiangning","workspace_id":"totry_front","task":"build"}}}`)
	var chkRPC struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(chkOut), &chkRPC)
	var chkInfo struct {
		TaskID string `json:"task_id"`
	}
	_ = json.Unmarshal([]byte(chkRPC.Result.Content[0].Text), &chkInfo)
	if !strings.HasPrefix(chkInfo.TaskID, "chk_") {
		t.Fatalf("expected async task_id, got %s", chkOut)
	}
	time.Sleep(50 * time.Millisecond)
	_, _, stOut := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"farm_get_task_status","arguments":{"task_id":"`+chkInfo.TaskID+`"}}}`)
	if !strings.Contains(stOut, "async-ok") {
		t.Fatalf("expected async-ok in task status, got %s", stOut)
	}

	// 5b. farm_run_check 支持传 command + work_subdir 透传给 Worker，两者都空则报错
	_, _, badChk := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":51,"method":"tools/call","params":{"name":"farm_run_check","arguments":{"node_id":"jiangning","workspace_id":"totry_front"}}}`)
	if !strings.Contains(badChk, "缺少 task 或 command") {
		t.Fatalf("expected missing task/command error, got %s", badChk)
	}
	_, _, cmdOut := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":52,"method":"tools/call","params":{"name":"farm_run_check","arguments":{"node_id":"jiangning","workspace_id":"totry_front","command":"npm test","work_subdir":"apps/web"}}}`)
	var cmdRPC struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(cmdOut), &cmdRPC)
	var cmdInfo struct {
		TaskID string `json:"task_id"`
		Task   string `json:"task"`
	}
	_ = json.Unmarshal([]byte(cmdRPC.Result.Content[0].Text), &cmdInfo)
	if !strings.HasPrefix(cmdInfo.TaskID, "chk_") || cmdInfo.Task != "command" {
		t.Fatalf("expected command task_id and label, got %s", cmdOut)
	}
	time.Sleep(50 * time.Millisecond)
	fb.mu.Lock()
	gotArgs := fb.lastRunCheckArgs
	fb.mu.Unlock()
	if !strings.Contains(gotArgs, `"command":"npm test"`) || !strings.Contains(gotArgs, `"work_subdir":"apps/web"`) {
		t.Fatalf("expected command and work_subdir forwarded, got %s", gotArgs)
	}

	// 6. Upload + Preview CSP
	_, _, ulOut := callMCP(accessTok, sid, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"farm_create_upload_link","arguments":{"node_id":"jiangning","workspace_id":"totry_front","path":"up.txt"}}}`)
	var ulRPC struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(ulOut), &ulRPC)
	var ulInfo struct {
		UploadURL string `json:"upload_url"`
	}
	_ = json.Unmarshal([]byte(ulRPC.Result.Content[0].Text), &ulInfo)
	ulTok := ulInfo.UploadURL[strings.LastIndex(ulInfo.UploadURL, "/")+1:]
	ulReq, _ := http.NewRequest("PUT", ts.URL+"/ul/"+ulTok, bytes.NewReader([]byte("ok-upload")))
	ulR, _ := http.DefaultClient.Do(ulReq)
	_ = ulR.Body.Close()
	if ulR.StatusCode != http.StatusOK || fb.files["up.txt"] != "ok-upload" {
		t.Fatalf("upload failed: %d", ulR.StatusCode)
	}

	// 7. Refresh Token 持久化刷新（Google Persistent Linking）：并发刷新均成功且保持原 refresh_token
	var okCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
				"grant_type":    {"refresh_token"},
				"refresh_token": {refreshTok},
			})
			if err != nil {
				return
			}
			var out struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
			}
			_ = json.NewDecoder(r.Body).Decode(&out)
			_ = r.Body.Close()
			if r.StatusCode == http.StatusOK && out.AccessToken != "" && out.RefreshToken == refreshTok {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 10 {
		t.Fatalf("expected all 10 persistent refreshes to succeed with same refresh_token, got %d", okCount.Load())
	}

	// 8. OAuth 注册接口限流返回 429
	got429 := false
	for i := 0; i < 10; i++ {
		rr, err := http.Post(ts.URL+"/oauth/register", "application/json",
			strings.NewReader(`{"client_name":"Spam","redirect_uris":["https://gemini.example.com/cb"]}`))
		if err != nil {
			continue
		}
		_ = rr.Body.Close()
		if rr.StatusCode == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatalf("expected /oauth/register rate limit 429")
	}
}

func TestOAuthConsentOneStepGrant(t *testing.T) {
	_, ts, _ := newTestGateway(t)

	regResp, err := http.Post(ts.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"OneStep","redirect_uris":["https://gemini.example.com/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(regResp.Body).Decode(&reg)
	_ = regResp.Body.Close()

	verifier := "one-step-pkce-verifier-string-1234567890"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	authResp, err := client.PostForm(ts.URL+"/oauth/authorize", url.Values{
		"client_id":             {reg.ClientID},
		"redirect_uri":          {"https://gemini.example.com/cb"},
		"state":                 {"s1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"credential":            {"test-admin-secret"},
		"node_id":               {"jiangning"},
		"workspace_id":          {"*"},
		"scope":                 {"nodes:read", "workspace:read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = authResp.Body.Close()
	if authResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302, got %d", authResp.StatusCode)
	}
	loc, _ := url.Parse(authResp.Header.Get("Location"))
	code := loc.Query().Get("code")

	tokResp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {"https://gemini.example.com/cb"},
		"client_id":     {reg.ClientID},
	})
	if err != nil {
		t.Fatal(err)
	}
	var toks struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&toks)
	_ = tokResp.Body.Close()
	if toks.AccessToken == "" {
		t.Fatal("expected non-empty access token")
	}

	resp := mcpCall(t, ts.URL, toks.AccessToken, "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": MCPProtoVersion, "clientInfo": map[string]any{"name": "OneStep", "version": "1"}},
	})
	sid := resp.Header.Get("Mcp-Session-Id")
	_ = resp.Body.Close()

	resp = mcpCall(t, ts.URL, toks.AccessToken, sid, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "farm_list_nodes", "arguments": map[string]any{}},
	})
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	_ = resp.Body.Close()
	if len(out.Result.Content) == 0 || !strings.Contains(out.Result.Content[0].Text, "jiangning") {
		t.Fatalf("expected one-step OAuth consent to immediately authorize jiangning, got: %+v", out.Result.Content)
	}
}

// mcpCall 向 Streamable HTTP /mcp 发送一条 JSON-RPC 请求，供测试复用。
func mcpCall(t *testing.T, baseURL, token, sid string, body map[string]any) *http.Response {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/mcp", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}
