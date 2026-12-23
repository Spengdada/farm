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
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

type fakeBackend struct {
	metered map[string]bool
	files   map[string]string
}

func (f *fakeBackend) ListNodes(ctx context.Context) ([]protocol.NodeView, error) {
	return []protocol.NodeView{
		{NodeID: "jiangning", Alias: "江宁", OS: "windows", ConnStatus: protocol.Online, LastSeenAt: time.Now()},
		{NodeID: "lte1", Alias: "4G节点", OS: "linux", ConnStatus: protocol.Online, Metered: true, LastSeenAt: time.Now()},
	}, nil
}

func (f *fakeBackend) IsMeteredNode(nodeID string) bool { return f.metered[nodeID] }

func (f *fakeBackend) AuthenticateUser(cred string) (string, bool) {
	if cred == "test-admin-secret" {
		return "admin", true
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
		PublicURL:         "https://mcp.example.com",
		MeteredDailyBytes: 10, // 10 bytes for quick quota test
		FileLinkTTL:       5 * time.Minute,
	}, st, fb, nil)
	ts := httptest.NewServer(gw.Handler())
	t.Cleanup(ts.Close)
	return gw, ts, fb
}

func TestOAuthFlowAndRotationAndToolsAndTransfer(t *testing.T) {
	gw, ts, fb := newTestGateway(t)

	// 1. 未授权访问 /mcp 返回 401 并携带 resource_metadata
	resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "oauth-protected-resource") {
		t.Fatalf("missing WWW-Authenticate resource_metadata: %s", resp.Header.Get("WWW-Authenticate"))
	}

	// 2. 动态客户端注册 (DCR)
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
		t.Fatalf("DCR failed: %d %+v", regResp.StatusCode, reg)
	}

	// 3. PKCE S256 授权
	verifier := "super-secret-pkce-verifier-string-123456"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	form := url.Values{
		"client_id":             {reg.ClientID},
		"redirect_uri":          {"https://gemini.example.com/cb"},
		"state":                 {"xyz"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"credential":            {"test-admin-secret"},
		"scope":                 {"nodes:read", "workspace:read", "files:read", "files:download", "files:upload"},
	}
	authResp, err := client.PostForm(ts.URL+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = authResp.Body.Close()
	if authResp.StatusCode != http.StatusFound {
		t.Fatalf("authorize expected 302, got %d", authResp.StatusCode)
	}
	loc, _ := url.Parse(authResp.Header.Get("Location"))
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "xyz" {
		t.Fatalf("bad redirect location: %s", authResp.Header.Get("Location"))
	}

	// 4. 换取 Token（并验证授权码一次性）
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {"https://gemini.example.com/cb"},
		"client_id":     {reg.ClientID},
	}
	tokResp, err := http.PostForm(ts.URL+"/oauth/token", tokForm)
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
	// 重放授权码必须失败
	replayResp, _ := http.PostForm(ts.URL+"/oauth/token", tokForm)
	_ = replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("auth code replay should fail with 400, got %d", replayResp.StatusCode)
	}

	// 5. Refresh Token 轮换
	rotResp, _ := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {toks.RefreshToken},
	})
	var rotToks struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(rotResp.Body).Decode(&rotToks)
	_ = rotResp.Body.Close()
	if rotToks.AccessToken == "" || rotToks.RefreshToken == toks.RefreshToken {
		t.Fatalf("refresh rotation failed")
	}

	callMCP := func(token, body string) string {
		req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return string(b)
	}

	// 6. 调用 farm_list_nodes & farm_create_download_link
	nodesOut := callMCP(rotToks.AccessToken, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"farm_list_nodes","arguments":{}}}`)
	if !strings.Contains(nodesOut, "江宁") {
		t.Fatalf("farm_list_nodes missing expected node: %s", nodesOut)
	}

	// Download link + Range
	dlOut := callMCP(rotToks.AccessToken, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"farm_create_download_link","arguments":{"node_id":"jiangning","workspace_id":"totry_front","path":"index.html"}}}`)
	var dlRPC struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(dlOut), &dlRPC)
	var dlInfo struct {
		DownloadURL string `json:"download_url"`
	}
	_ = json.Unmarshal([]byte(dlRPC.Result.Content[0].Text), &dlInfo)
	dlTok := dlInfo.DownloadURL[strings.LastIndex(dlInfo.DownloadURL, "/")+1:]

	dlReq, _ := http.NewRequest("GET", ts.URL+"/dl/"+dlTok, nil)
	dlReq.Header.Set("Range", "bytes=0-3")
	dlR, _ := http.DefaultClient.Do(dlReq)
	part, _ := io.ReadAll(dlR.Body)
	_ = dlR.Body.Close()
	if dlR.StatusCode != http.StatusPartialContent || string(part) != "<h1>" {
		t.Fatalf("range download failed: %d %q", dlR.StatusCode, string(part))
	}

	// Upload link
	ulOut := callMCP(rotToks.AccessToken, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"farm_create_upload_link","arguments":{"node_id":"jiangning","workspace_id":"totry_front","path":"note.txt"}}}`)
	var ulRPC struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(ulOut), &ulRPC)
	var ulInfo struct {
		UploadURL string `json:"upload_url"`
	}
	_ = json.Unmarshal([]byte(ulRPC.Result.Content[0].Text), &ulInfo)
	ulTok := ulInfo.UploadURL[strings.LastIndex(ulInfo.UploadURL, "/")+1:]
	ulReq, _ := http.NewRequest("PUT", ts.URL+"/ul/"+ulTok, bytes.NewReader([]byte("uploaded-ok")))
	ulR, _ := http.DefaultClient.Do(ulReq)
	_ = ulR.Body.Close()
	if ulR.StatusCode != http.StatusOK || fb.files["note.txt"] != "uploaded-ok" {
		t.Fatalf("upload failed: %d file=%q", ulR.StatusCode, fb.files["note.txt"])
	}

	// Preview link with sandbox CSP
	pvOut := callMCP(rotToks.AccessToken, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"farm_create_preview_link","arguments":{"node_id":"jiangning","workspace_id":"totry_front","path":"index.html"}}}`)
	var pvRPC struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(pvOut), &pvRPC)
	var pvInfo struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal([]byte(pvRPC.Result.Content[0].Text), &pvInfo)
	pvTok := pvInfo.PreviewURL[strings.LastIndex(pvInfo.PreviewURL, "/")+1:]
	pvR, _ := http.Get(ts.URL + "/pv/" + pvTok)
	_ = pvR.Body.Close()
	if !strings.Contains(pvR.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("preview missing sandbox CSP header: %q", pvR.Header.Get("Content-Security-Policy"))
	}

	// 4G metered node quota check
	if ok, _ := gw.checkMeteredQuota(context.Background(), "lte1", 20); ok {
		t.Fatalf("expected metered node over daily quota to be blocked")
	}

	// 7. Refresh Token 重放检测 → 撤销客户端全部会话
	reuseResp, _ := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {toks.RefreshToken},
	})
	_ = reuseResp.Body.Close()
	if reuseResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected reuse detection 400, got %d", reuseResp.StatusCode)
	}
}
