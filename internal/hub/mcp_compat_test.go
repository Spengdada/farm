package hub

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/storage"
)

// TestMCPSetCompatPersistsAndAppliesLive 覆盖「Gemini 省确认模式」开关的完整链路：
// 管理端 POST /v1/mcp/compat → 立即热切正在运行的 Gateway → 写入 nodes.yaml 持久化 → status 可见。
func TestMCPSetCompatPersistsAndAppliesLive(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "nodes.yaml")
	cfg := &Config{
		Listen:     "127.0.0.1:8710",
		AdminToken: "admin-tok",
		StateDir:   dir,
		SourcePath: cfgPath,
		MCP: MCPConfig{
			Enabled:   true,
			Listen:    "127.0.0.1:18080",
			PublicURL: "https://mcp.example.com",
		},
		Nodes: []NodeConfig{},
	}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	st, err := storage.Open(filepath.Join(dir, "farm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, err := New(loaded, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	gw := srv.newMCPGateway()
	if gw == nil {
		t.Fatal("expected enabled MCP gateway")
	}
	if gw.RelaxedReadOnly() {
		t.Fatal("expected compat mode off by default")
	}
	srv.mcpGW.Store(gw)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	do := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer admin-tok")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 开启：立即生效 + 内存配置更新。
	resp := do(http.MethodPost, "/v1/mcp/compat", `{"enabled":true}`)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("enable compat: HTTP %d %s", resp.StatusCode, b)
	}
	_ = resp.Body.Close()
	if !gw.RelaxedReadOnly() {
		t.Fatal("live gateway was not switched on")
	}
	if !srv.config().MCP.GeminiCompatReadOnly {
		t.Fatal("in-memory config not updated")
	}

	// 落盘且能被 Load 回来。
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "gemini_compat_readonly: true") {
		t.Fatalf("expected gemini_compat_readonly in nodes.yaml, got:\n%s", raw)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.MCP.GeminiCompatReadOnly {
		t.Fatal("compat flag not persisted")
	}

	// status 报告开启状态。
	stResp := do(http.MethodGet, "/v1/mcp/status", "")
	var status map[string]any
	if err := json.NewDecoder(stResp.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	_ = stResp.Body.Close()
	if v, _ := status["gemini_compat_readonly"].(bool); !v {
		t.Fatalf("status missing compat flag: %+v", status)
	}

	// 关闭：热切换回默认注解并持久化 false。
	resp = do(http.MethodPost, "/v1/mcp/compat", `{"enabled":false}`)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("disable compat: HTTP %d %s", resp.StatusCode, b)
	}
	_ = resp.Body.Close()
	if gw.RelaxedReadOnly() {
		t.Fatal("live gateway was not switched off")
	}
	reloaded, err = Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.MCP.GeminiCompatReadOnly {
		t.Fatal("compat flag should be false after disable")
	}
}
