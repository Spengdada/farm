package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spengdada/farm/internal/hub"
)

// --admin-token-file 是面板自动装 hub 用的：令牌由面板生成，不经过命令行参数。
func TestRunHubInitAdminTokenFile(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "admin-token")
	const want = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(tokenFile, []byte(want+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if code := runHubInit([]string{"--dir", state, "--listen", "127.0.0.1:18710", "--admin-token-file", tokenFile, "--json"}); code != 0 {
		t.Fatalf("runHubInit exit=%d", code)
	}
	cfg, err := hub.Load(filepath.Join(state, "nodes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminToken != want {
		t.Fatalf("管理员令牌没有按文件写入（len=%d）", len(cfg.AdminToken))
	}
}

func TestHubLoginURLKeepsPort(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:18710": "https://127.0.0.1:18710",
		"0.0.0.0:8710":    "https://127.0.0.1:8710",
		"[::]:8710":       "https://127.0.0.1:8710",
		"localhost:8710":  "https://localhost:8710",
	}
	for listen, want := range cases {
		if got := hubLoginURL(listen); got != want {
			t.Errorf("hubLoginURL(%q) = %q, want %q", listen, got, want)
		}
	}
}
