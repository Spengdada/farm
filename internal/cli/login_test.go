package cli

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoadConfigReportsIncompleteConfig(t *testing.T) {
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "missing.yaml")); !errors.Is(err, ErrNoHubEndpoint) {
		t.Fatalf("空配置应返回 ErrNoHubEndpoint，实际 %v", err)
	}
	path := filepath.Join(t.TempDir(), "cli.yaml")
	if err := os.WriteFile(path, []byte("hub: https://example.test:8710\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); !errors.Is(err, ErrNoAdminToken) {
		t.Fatalf("缺 token 应返回 ErrNoAdminToken，实际 %v", err)
	}
}

func TestCmdLoginSavesVerifiedConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("acl.Harden 在非管理员 Windows 下会收走配置读权限")
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"fp":"AA:BB:CC"}`))
		case "/v1/nodes":
			if r.Header.Get("Authorization") != "Bearer test-admin-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.yaml")
	if err := cmdLogin([]string{ts.URL, "--token", "test-admin-token", "--config", cfgPath}); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hub != ts.URL || cfg.Token != "test-admin-token" || cfg.Fingerprint != "AA:BB:CC" {
		t.Fatalf("登录配置不对: %+v", cfg)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatal(err)
	}
}

func TestCmdLoginRejectsBadToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("acl.Harden 在非管理员 Windows 下会收走配置读权限")
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"fp":"AA:BB:CC"}`))
		case "/v1/nodes":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.yaml")
	if err := cmdLogin([]string{ts.URL, "--token", "wrong", "--config", cfgPath}); err == nil {
		t.Fatal("错误令牌不应登录成功")
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("登录失败不应写配置: %v", err)
	}
}
