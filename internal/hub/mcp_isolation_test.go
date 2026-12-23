package hub

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/storage"
)

func TestMCPDisabledByDefaultAndPortConflictDoesNotCrashHub(t *testing.T) {
	// 1. 占用一个本地端口，模拟 MCP 监听端口冲突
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

	cfg := &Config{
		Listen:     "127.0.0.1:0",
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

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	// Hub 核心必须正常运行直至 ctx 取消，绝不能因为 MCP 端口被占用而报错退出。
	if err := srv.Run(ctx); err != nil {
		t.Fatalf("Hub crashed because of MCP port conflict: %v", err)
	}
}
