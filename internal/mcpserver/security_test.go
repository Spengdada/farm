package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/storage"
)

func TestStrictSessionEnforcement(t *testing.T) {
	gw, ts, _ := newTestGateway(t)

	reg := func(name string) string {
		r, err := http.Post(ts.URL+"/oauth/register", "application/json",
			strings.NewReader(`{"client_name":"`+name+`","redirect_uris":["https://gemini.example.com/cb"]}`))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			ClientID string `json:"client_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&out)
		_ = r.Body.Close()
		return out.ClientID
	}

	c1 := reg("C1")
	c2 := reg("C2")
	t1, _ := authorizeAndExchange(t, ts.URL, c1, "test-admin-secret", "nodes:read")
	t1OtherClient, _ := authorizeAndExchange(t, ts.URL, c2, "test-admin-secret", "nodes:read")
	t2SameClient, _ := authorizeAndExchange(t, ts.URL, c1, "user-b-secret", "nodes:read")
	t2, _ := authorizeAndExchange(t, ts.URL, c2, "user-b-secret", "nodes:read")

	doMCP := func(tok, method, sid, body string) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		if sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		return r.StatusCode, r.Header.Get("Mcp-Session-Id")
	}

	notifBody := `{"jsonrpc":"2.0","method":"notifications/initialized"}`

	// 1. 无 Session 调用受保护方法或通知请求 → 400
	if sc, _ := doMCP(t1, http.MethodPost, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); sc != http.StatusBadRequest {
		t.Fatalf("expected 400 without session, got %d", sc)
	}
	if sc, _ := doMCP(t1, http.MethodPost, "", notifBody); sc != http.StatusBadRequest {
		t.Fatalf("expected 400 for notification without session, got %d", sc)
	}

	// 2. initialize 签发 Session
	sc, sid1 := doMCP(t1, http.MethodPost, "", `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`)
	if sc != http.StatusOK || sid1 == "" {
		t.Fatalf("initialize failed: %d %q", sc, sid1)
	}

	// 2b. 携带有效 Session 发送通知 → 202，并验证 Session 被续期
	gw.mu.Lock()
	s0 := gw.sessions[sid1]
	s0.ExpiresAt = time.Now().Add(time.Minute)
	gw.sessions[sid1] = s0
	beforeExp := s0.ExpiresAt
	gw.mu.Unlock()
	if sc, _ := doMCP(t1, http.MethodPost, sid1, notifBody); sc != http.StatusAccepted {
		t.Fatalf("expected 202 for notification with valid session, got %d", sc)
	}
	gw.mu.Lock()
	afterExp := gw.sessions[sid1].ExpiresAt
	gw.mu.Unlock()
	if !afterExp.After(beforeExp) {
		t.Fatalf("expected session expiry to be renewed: before=%v after=%v", beforeExp, afterExp)
	}

	// 3. 错误 Session → 404（普通 RPC 与通知）
	if sc, _ := doMCP(t1, http.MethodPost, "bad-sid", `{"jsonrpc":"2.0","id":2,"method":"ping"}`); sc != http.StatusNotFound {
		t.Fatalf("expected 404 for bad session, got %d", sc)
	}
	if sc, _ := doMCP(t1, http.MethodPost, "bad-sid", notifBody); sc != http.StatusNotFound {
		t.Fatalf("expected 404 for notification with bad session, got %d", sc)
	}

	// 4. 跨 Client / 跨 User 隔离 → 404（普通 RPC、通知、DELETE）
	for _, tc := range []struct {
		name string
		tok  string
	}{
		{"other-client-other-user", t2},
		{"other-client-same-user", t1OtherClient},
		{"same-client-other-user", t2SameClient},
	} {
		if sc, _ := doMCP(tc.tok, http.MethodPost, sid1, `{"jsonrpc":"2.0","id":3,"method":"ping"}`); sc != http.StatusNotFound {
			t.Fatalf("%s: expected 404 when stealing session for ping, got %d", tc.name, sc)
		}
		if sc, _ := doMCP(tc.tok, http.MethodPost, sid1, notifBody); sc != http.StatusNotFound {
			t.Fatalf("%s: expected 404 when stealing session for notification, got %d", tc.name, sc)
		}
		if sc, _ := doMCP(tc.tok, http.MethodDelete, sid1, ""); sc != http.StatusNotFound {
			t.Fatalf("%s: expected 404 when deleting another session, got %d", tc.name, sc)
		}
	}

	// 5. 过期 Session → 404（普通 RPC 与通知）
	gw.mu.Lock()
	s := gw.sessions[sid1]
	s.ExpiresAt = time.Now().Add(-time.Second)
	gw.sessions[sid1] = s
	gw.mu.Unlock()
	if sc, _ := doMCP(t1, http.MethodPost, sid1, `{"jsonrpc":"2.0","id":4,"method":"ping"}`); sc != http.StatusNotFound {
		t.Fatalf("expected 404 for expired session, got %d", sc)
	}
	if sc, _ := doMCP(t1, http.MethodPost, sid1, notifBody); sc != http.StatusNotFound {
		t.Fatalf("expected 404 for notification with expired session, got %d", sc)
	}

	// 6. 所属 Client+User 可正常 DELETE，删除后不可再使用
	sc, sidDel := doMCP(t1, http.MethodPost, "", `{"jsonrpc":"2.0","id":5,"method":"initialize","params":{}}`)
	if sc != http.StatusOK || sidDel == "" {
		t.Fatalf("initialize for delete test failed: %d %q", sc, sidDel)
	}
	if sc, _ := doMCP(t1, http.MethodDelete, sidDel, ""); sc != http.StatusNoContent {
		t.Fatalf("expected 204 deleting own session, got %d", sc)
	}
	if sc, _ := doMCP(t1, http.MethodPost, sidDel, `{"jsonrpc":"2.0","id":6,"method":"ping"}`); sc != http.StatusNotFound {
		t.Fatalf("expected 404 after session deleted, got %d", sc)
	}
}

func TestGlobalConcurrencyLimitReturnsBusyAndReleases(t *testing.T) {
	gw, ts, _ := newTestGateway(t)

	r, err := http.Post(ts.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"BusyClient","redirect_uris":["https://gemini.example.com/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&reg)
	_ = r.Body.Close()

	tok, _ := authorizeAndExchange(t, ts.URL, reg.ClientID, "test-admin-secret", "nodes:read")

	// 占满全局并发信号量
	for i := 0; i < cap(gw.globalSem); i++ {
		gw.globalSem <- struct{}{}
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "gateway_busy") {
		t.Fatalf("expected 429 gateway_busy, got %d %s", resp.StatusCode, string(body))
	}

	// 释放后应恢复正常
	for i := 0; i < cap(gw.globalSem); i++ {
		<-gw.globalSem
	}
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`))
	req2.Header.Set("Authorization", "Bearer "+tok)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after globalSem released, got %d", resp2.StatusCode)
	}
	if got := len(gw.globalSem); got != 0 {
		t.Fatalf("expected globalSem empty after request, got %d", got)
	}
}

func TestOAuthCrossMatrixAndRevocationAndTwoLeg4G(t *testing.T) {
	gw, ts, _ := newTestGateway(t)

	reg := func(name string) string {
		r, _ := http.Post(ts.URL+"/oauth/register", "application/json",
			strings.NewReader(`{"client_name":"`+name+`","redirect_uris":["https://gemini.example.com/cb"]}`))
		var out struct {
			ClientID string `json:"client_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&out)
		_ = r.Body.Close()
		return out.ClientID
	}

	cA := reg("ClientA")
	cB := reg("ClientB")
	tokA, _ := authorizeAndExchange(t, ts.URL, cA, "test-admin-secret", "nodes:read", "workspace:read", "files:read", "files:download")
	tokB, _ := authorizeAndExchange(t, ts.URL, cB, "user-b-secret", "nodes:read", "workspace:read", "files:read")

	// 精确授权：userA/cA 仅能读 jiangning/ws1 与 lte1/ws1
	gidA, err := gw.store.AddMCPGrant(context.Background(), storage.MCPGrant{
		ClientID: cA, UserID: "admin", NodeID: "jiangning", WorkspaceID: "ws1", Scope: "nodes:read workspace:read files:read",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = gw.store.AddMCPGrant(context.Background(), storage.MCPGrant{
		ClientID: cA, UserID: "admin", NodeID: "lte1", WorkspaceID: "totry_front", Scope: "files:download",
	})
	// userB/cB 仅能读 lte1/ws2
	_, _ = gw.store.AddMCPGrant(context.Background(), storage.MCPGrant{
		ClientID: cB, UserID: "user-b", NodeID: "lte1", WorkspaceID: "ws2", Scope: "nodes:read workspace:read files:read",
	})

	initSess := func(tok string) string {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		r, _ := http.DefaultClient.Do(req)
		_ = r.Body.Close()
		return r.Header.Get("Mcp-Session-Id")
	}
	call := func(tok, sid, body string) string {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Mcp-Session-Id", sid)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return string(b)
	}

	sidA := initSess(tokA)
	sidB := initSess(tokB)

	// 越权组合：cA 读 ws2 必须拒绝；cB 读 jiangning/ws1 必须拒绝
	if out := call(tokA, sidA, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"farm_read_file","arguments":{"node_id":"jiangning","workspace_id":"ws2","path":"a.txt"}}}`); !strings.Contains(out, "无权访问") {
		t.Fatalf("expected cA denied on ws2, got: %s", out)
	}
	if out := call(tokB, sidB, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"farm_read_file","arguments":{"node_id":"jiangning","workspace_id":"ws1","path":"a.txt"}}}`); !strings.Contains(out, "无权访问") {
		t.Fatalf("expected cB denied on jiangning/ws1, got: %s", out)
	}

	// 撤销 grant 后旧 Token 立即失效
	if err := gw.store.RevokeMCPGrant(context.Background(), gidA); err != nil {
		t.Fatal(err)
	}
	if out := call(tokA, sidA, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"farm_read_file","arguments":{"node_id":"jiangning","workspace_id":"ws1","path":"a.txt"}}}`); !strings.Contains(out, "无权访问") {
		t.Fatalf("revoked grant still allowed access! got: %s", out)
	}

	// 验证 4G 两段流量口径：Range 请求 4 字节，文件 22 字节 → w2h=22, h2c=4
	// 保守预占按 max_size=32 检查，因此把测试日配额设为 32
	gw.opt.MeteredDailyBytes = 32
	dlOut := call(tokA, sidA, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"farm_create_download_link","arguments":{"node_id":"lte1","workspace_id":"totry_front","path":"index.html","max_size":32}}}`)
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

	rr, _ := http.NewRequest(http.MethodGet, ts.URL+"/dl/"+dlTok, nil)
	rr.Header.Set("Range", "bytes=0-3")
	resp, _ := http.DefaultClient.Do(rr)
	_ = resp.Body.Close()

	dayKey := time.Now().UTC().Format("2006-01-02")
	w2h, _ := gw.store.GetTransferBytes(context.Background(), "lte1", dayKey+":w2h")
	h2c, _ := gw.store.GetTransferBytes(context.Background(), "lte1", dayKey+":h2c")
	if w2h != 22 || h2c != 4 {
		t.Fatalf("expected two-leg 4G accounting w2h=22 h2c=4, got w2h=%d h2c=%d", w2h, h2c)
	}
}
