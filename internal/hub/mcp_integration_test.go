package hub

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func TestCallWorkspaceLegacyAgentRejectedImmediately(t *testing.T) {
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
		Nodes:      []NodeConfig{{ID: "old-node", Token: "t1"}},
	}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	// 模拟不支持 workspace.v1 的旧版 Agent
	srv.setAgent(&agentConn{
		nodeID:          "old-node",
		send:            make(chan *protocol.Envelope, 4),
		closed:          make(chan struct{}),
		hasWorkspaceCap: false,
	})
	start := time.Now()
	resp, err := srv.CallWorkspace(context.Background(), "old-node", protocol.WorkspaceRequest{
		RequestID:   "req1",
		Operation:   protocol.WsReadFile,
		WorkspaceID: "ws1",
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if resp.OK || resp.ErrorCode != "unsupported_agent" {
		t.Fatalf("expected unsupported_agent, got %+v", resp)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("legacy agent rejection took too long: %v", time.Since(start))
	}
}

func TestCallWorkspaceRoundTrip(t *testing.T) {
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
		Nodes:      []NodeConfig{{ID: "new-node", Token: "t2"}},
	}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	sendCh := make(chan *protocol.Envelope, 4)
	srv.setAgent(&agentConn{
		nodeID:          "new-node",
		send:            sendCh,
		closed:          make(chan struct{}),
		hasWorkspaceCap: true,
	})
	go func() {
		env := <-sendCh
		var req protocol.WorkspaceRequest
		_ = env.Decode(&req)
		b, _ := json.Marshal(map[string]any{"content": "hello-from-worker"})
		srv.onWorkspaceResp(protocol.WorkspaceResponse{RequestID: req.RequestID, OK: true, Data: b})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resp, err := srv.CallWorkspace(ctx, "new-node", protocol.WorkspaceRequest{
		RequestID:    "req2",
		Operation:    protocol.WsReadFile,
		WorkspaceID:  "totry_front",
		RelativePath: "README.md",
	})
	if err != nil || !resp.OK {
		t.Fatalf("workspace round-trip failed: err=%v resp=%+v", err, resp)
	}
}
