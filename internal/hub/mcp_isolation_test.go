package hub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func pickFreeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func insecureHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
}

func waitForHubHealthz(t *testing.T, addr string) {
	t.Helper()
	cli := insecureHTTPClient()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := cli.Get("https://" + addr + "/v1/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("Hub /v1/healthz at %s did not become ready in time", addr)
}

func TestMCPDisabledByDefault(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "farm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hubAddr := pickFreeAddr(t)
	mcpAddr := pickFreeAddr(t)
	cfg := &Config{
		Listen:     hubAddr,
		AdminToken: "admin-tok",
		StateDir:   dir,
		MCP: MCPConfig{
			// 不手动设置 Enabled，验证默认关闭
			Listen: mcpAddr,
		},
	}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	if cfg.MCP.Enabled {
		t.Fatal("MCP.Enabled should default to false")
	}
	srv, err := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if srv.newMCPGateway() != nil {
		t.Fatal("expected nil MCP gateway when disabled by default")
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Run(ctx) }()

	waitForHubHealthz(t, hubAddr)

	// 确认 MCP 端口未被监听
	if conn, err := net.DialTimeout("tcp", mcpAddr, 200*time.Millisecond); err == nil {
		_ = conn.Close()
		cancel()
		<-errCh
		t.Fatalf("expected MCP port %s not to be listening when disabled", mcpAddr)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Hub exited with error: %v", err)
	}
}

func TestMCPPortConflictDoesNotCrashHub(t *testing.T) {
	// 预先占用一个本地端口，模拟 MCP 监听端口冲突
	occ, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occ.Close()

	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "farm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	hubAddr := pickFreeAddr(t)
	cfg := &Config{
		Listen:     hubAddr,
		AdminToken: "admin-tok",
		StateDir:   dir,
		MCP: MCPConfig{
			Enabled:   true,
			Listen:    occ.Addr().String(), // 故意冲突
			PublicURL: "https://mcp.example.com",
		},
	}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Run(ctx) }()

	// Hub 核心 HTTP 服务必须正常响应
	waitForHubHealthz(t, hubAddr)
	cli := insecureHTTPClient()
	req, _ := http.NewRequest(http.MethodGet, "https://"+hubAddr+"/v1/nodes", nil)
	req.Header.Set("Authorization", "Bearer admin-tok")
	resp, err := cli.Do(req)
	if err != nil {
		cancel()
		<-errCh
		t.Fatalf("core /v1/nodes failed under MCP port conflict: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		<-errCh
		t.Fatalf("expected 200 from /v1/nodes, got %d", resp.StatusCode)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Hub crashed because of MCP port conflict: %v", err)
	}
}

func TestCallWorkspaceTimeoutReleasesNodeSem(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.Open(filepath.Join(dir, "farm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &Config{
		Listen:     "127.0.0.1:0",
		AdminToken: "admin-tok",
		StateDir:   dir,
		Nodes:      []NodeConfig{{ID: "slow-node", Token: "tok"}},
	}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	sendCh := make(chan *protocol.Envelope, 8)
	srv.setAgent(&agentConn{
		nodeID:          "slow-node",
		send:            sendCh,
		closed:          make(chan struct{}),
		hasWorkspaceCap: true,
	})

	// 连续发出超出单节点信号量上限（4）的超时请求，验证每次超时都会释放名额
	for i := 0; i < 6; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		_, err := srv.CallWorkspace(ctx, "slow-node", protocol.WorkspaceRequest{
			Operation:   protocol.WsReadFile,
			WorkspaceID: "ws1",
		})
		cancel()
		if err == nil {
			t.Fatalf("iteration %d: expected timeout error", i)
		}
		// 排空 sendCh，避免满缓冲阻断
		select {
		case <-sendCh:
		default:
		}
	}

	// 验证最终仍可正常完成一次工作区请求（信号量未泄漏）
	go func() {
		env := <-sendCh
		var req protocol.WorkspaceRequest
		_ = env.Decode(&req)
		b, _ := json.Marshal(map[string]any{"content": "ok-after-timeout"})
		srv.onWorkspaceResp(protocol.WorkspaceResponse{RequestID: req.RequestID, OK: true, Data: b})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	resp, err := srv.CallWorkspace(ctx, "slow-node", protocol.WorkspaceRequest{
		Operation:   protocol.WsReadFile,
		WorkspaceID: "ws1",
	})
	if err != nil || !resp.OK {
		t.Fatalf("expected workspace call to succeed after timeouts, err=%v resp=%+v", err, resp)
	}

	srv.wsMu.Lock()
	inUse := len(srv.wsNodeSem["slow-node"])
	pending := len(srv.wsPending)
	srv.wsMu.Unlock()
	if inUse != 0 || pending != 0 {
		t.Fatalf("expected semaphore and pending released, inUse=%d pending=%d", inUse, pending)
	}
}
