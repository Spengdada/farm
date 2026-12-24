package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocalStdioInitializeAndToolsList(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := RunLocalStdio(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("RunLocalStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses (notification skipped), got %d: %s", len(lines), out.String())
	}

	var initResp LocalRPCResponse
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatalf("unmarshal init resp: %v", err)
	}
	resMap, ok := initResp.Result.(map[string]any)
	if !ok || resMap["protocolVersion"] != "2025-06-18" {
		t.Fatalf("unexpected init result: %#v", initResp.Result)
	}

	var listResp LocalRPCResponse
	if err := json.Unmarshal([]byte(lines[2]), &listResp); err != nil {
		t.Fatalf("unmarshal tools/list resp: %v", err)
	}
	listMap := listResp.Result.(map[string]any)
	toolsAny := listMap["tools"].([]any)
	if len(toolsAny) < 16 {
		t.Fatalf("expected >= 16 tools, got %d", len(toolsAny))
	}
}

func TestLocalHTTPBearerTokenAuthAndSession(t *testing.T) {
	if _, err := NewLocalHTTPServer("", "token", ""); err == nil {
		t.Fatal("empty token must be rejected")
	}

	srv, err := NewLocalHTTPServer("secret-token-123456", "token", "")
	if err != nil {
		t.Fatalf("NewLocalHTTPServer failed: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1) /healthz 无需 Token
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz want 200, got %d", resp.StatusCode)
	}

	// 2) 无 Token 拒绝
	resp, err = http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatalf("POST /mcp without token: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401 without token, got %d", resp.StatusCode)
	}

	// 3) 错误 Token 拒绝
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp wrong token: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401 with wrong token, got %d", resp.StatusCode)
	}

	// 4) 正确 Token initialize 并获得 Session
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`))
	req.Header.Set("Authorization", "Bearer secret-token-123456")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp initialize: %v", err)
	}
	sid := resp.Header.Get("Mcp-Session-Id")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || sid == "" {
		t.Fatalf("want 200 + Mcp-Session-Id, got %d / %q", resp.StatusCode, sid)
	}

	// 5) 携带有效 Session 调用 tools/list
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer secret-token-123456")
	req.Header.Set("Mcp-Session-Id", sid)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp tools/list: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list want 200, got %d", resp.StatusCode)
	}
}

func TestIsLoopbackListen(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:8787": true,
		"localhost:8787": true,
		"[::1]:8787":     true,
		":8787":          false,
		"0.0.0.0:8787":   false,
		"192.0.2.1:8787": false,
	}
	for addr, want := range cases {
		if got := IsLoopbackListen(addr); got != want {
			t.Errorf("IsLoopbackListen(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestPrintConfigAllThreeTiers(t *testing.T) {
	for _, mode := range []string{"local", "token", "domain"} {
		var buf bytes.Buffer
		if err := PrintConfig(context.Background(), ConfigOptions{
			Mode:   mode,
			Client: "claude",
			Addr:   "127.0.0.1:8787",
			Token:  "tok_demo",
			Domain: "mcp.example.com",
		}, &buf); err != nil {
			t.Fatalf("PrintConfig(%s) failed: %v", mode, err)
		}
		out := buf.String()
		if mode == "local" && !strings.Contains(out, `"--stdio"`) {
			t.Fatalf("local config missing --stdio: %s", out)
		}
		if mode == "token" && !strings.Contains(out, "Bearer tok_demo") {
			t.Fatalf("token config missing bearer token: %s", out)
		}
		if mode == "domain" && !strings.Contains(out, "auto_tls: true") {
			t.Fatalf("domain config missing auto_tls snippet: %s", out)
		}
	}
}
