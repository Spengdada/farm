package cli

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/kit"
)

func fakeCLIAssets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "linux", "easytier"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"linux/farm-linux-amd64":       "agent",
		"linux/easytier/easytier-core": "et",
		"linux/easytier/easytier-cli":  "cli",
	} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func testKitSpec() kit.Spec {
	return kit.Spec{
		NodeID: "node-a", Alias: "node-a", OS: "linux", VIP: 12,
		HubURL: "https://10.144.0.1:8710", Fingerprint: "AA:BB", Token: "tok-test",
		MaxSlots: 2, AllowedDirs: []string{"/var/lib/farm/work"}, WorkDir: "/var/lib/farm/work",
		Mesh: kit.Mesh{
			NetworkName: "farm", NetworkSecret: "secret", MTU: 1200,
			Peers: []string{"tcp://relay.example.com:11010"}, RelayWhitelist: "__none__",
		},
	}
}

// KitSpec 必须打 bare=1 并带上 os，且能反序列化成 kit.Spec。
func TestClientKitSpec(t *testing.T) {
	var gotBare, gotOS string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBare = r.URL.Query().Get("bare")
		gotOS = r.URL.Query().Get("os")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(testKitSpec())
	}))
	defer ts.Close()

	c, err := NewClient(Config{Hub: ts.URL, Token: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.KitSpec(context.Background(), "node-a", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if gotBare != "1" || gotOS != "linux" {
		t.Fatalf("查询参数不对：bare=%q os=%q", gotBare, gotOS)
	}
	if s.NodeID != "node-a" || s.VIP != 12 || s.Mesh.NetworkName != "farm" {
		t.Fatalf("反序列化结果不对：node_id=%q vip=%d network=%q", s.NodeID, s.VIP, s.Mesh.NetworkName)
	}
}

// 有资产时 makeKit 走本地拼包，dir 形态直接给文件夹。
func TestMakeKit_LocalDir(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("bare") != "1" {
			t.Errorf("本地拼包应请求 bare=1，实际 %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(testKitSpec())
	}))
	defer ts.Close()

	c, err := NewClient(Config{Hub: ts.URL, Token: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	assets := fakeCLIAssets(t)
	path, _, err := makeKit(context.Background(), c, "node-a", "linux", out, "dir", assets)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		t.Fatalf("dir 形态应输出目录：%v, %v", path, err)
	}
	count := 0
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			count++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 10 {
		t.Fatalf("Linux 装机包应 10 个文件（含 SHA256SUMS），实际 %d", count)
	}
	sums, err := os.ReadFile(filepath.Join(path, "SHA256SUMS"))
	if err != nil || !strings.Contains(string(sums), "  farm-linux-amd64\n") {
		t.Fatalf("装机包应带 SHA256SUMS 且包含 farm-linux-amd64: %v %q", err, sums)
	}
	if b, err := os.ReadFile(filepath.Join(path, "token.txt")); err != nil || strings.TrimSpace(string(b)) != "tok-test" {
		t.Fatalf("token.txt 没带上身份：%v", err)
	}

	// zip 对 Linux 目标是 tar.gz。
	zipPath, _, err := makeKit(context.Background(), c, "node-a", "linux", out, "zip", assets)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(zipPath, ".tar.gz") {
		t.Fatalf("Linux 的 --format zip 应出 tar.gz：%s", zipPath)
	}
}

// 本机没有资产时回落旧的 hub 全量包下载。
func TestMakeKit_FallbackDownload(t *testing.T) {
	t.Setenv("FARM_KIT_ASSETS", "")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK-fake-archive"))
	}))
	defer ts.Close()

	c, err := NewClient(Config{Hub: ts.URL, Token: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	path, _, err := makeKit(context.Background(), c, "node-a", "windows", t.TempDir(), "zip", "")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "farm-kit-node-a.zip" {
		t.Fatalf("回落下载路径不对：%s", path)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "PK-fake-archive" {
		t.Fatalf("回落下载内容不对：%v %q", err, b)
	}
}

func TestResolveKitAssets(t *testing.T) {
	explicit := fakeCLIAssets(t)
	env := fakeCLIAssets(t)
	t.Setenv("FARM_KIT_ASSETS", env)

	got, err := resolveKitAssets(explicit)
	if err != nil || got != explicit {
		t.Fatalf("--assets 应优先：%q %v", got, err)
	}
	got, err = resolveKitAssets("")
	if err != nil || got != env {
		t.Fatalf("FARM_KIT_ASSETS 应其次：%q %v", got, err)
	}
	if _, err := resolveKitAssets(filepath.Join(explicit, "no-such-dir")); err == nil {
		t.Fatal("显式给了不存在的目录应报错")
	}
}

func TestKitWriteFormat(t *testing.T) {
	cases := []struct{ format, osName, want string }{
		{"", "linux", "dir"},
		{"dir", "windows", "dir"},
		{"zip", "windows", "zip"},
		{"zip", "linux", "tar.gz"},
	}
	for _, c := range cases {
		got, err := kitWriteFormat(c.format, c.osName)
		if err != nil || got != c.want {
			t.Fatalf("%s/%s 应 %s，实际 %q %v", c.format, c.osName, c.want, got, err)
		}
	}
	if _, err := kitWriteFormat("rar", "linux"); err == nil {
		t.Fatal("未知格式应报错")
	}
}
