package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/kit"
)

// kitFakeHub 只实现 /v1/nodes/n1/kit?bare=1，返回一份够用的安装身份。
func kitFakeHub(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/nodes/n1/kit", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("bare") != "1" {
			http.Error(w, "expected bare=1", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(kit.Spec{
			NodeID: "n1", Alias: "测试机", OS: "windows", VIP: 10,
			HubURL: "http://127.0.0.1:8710", Fingerprint: "fp", Token: "tok",
			Mesh: kit.Mesh{NetworkName: "farm", NetworkSecret: "secret"},
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// fakeKitAssets 造一个最小的 Windows 资产目录，内容不重要，能通过 Prepare 即可。
func fakeKitAssets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	et := filepath.Join(dir, "win", "easytier")
	if err := os.MkdirAll(et, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(dir, "win", "farm.exe"),
		filepath.Join(et, "easytier-core.exe"),
	} {
		if err := os.WriteFile(p, []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func kitRequest(t *testing.T, s *server, method, target string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
	req.SetPathValue("id", "n1")
	rec := httptest.NewRecorder()
	if method == http.MethodPost {
		s.handleNodeKitDir(rec, req)
	} else {
		s.handleNodeKit(rec, req)
	}
	return rec.Code, rec.Body.Bytes()
}

func TestHandleNodeKitDirWritesDesktopWithSuffix(t *testing.T) {
	t.Setenv("FARM_KIT_ASSETS", fakeKitAssets(t))
	home := t.TempDir()
	t.Setenv("USERPROFILE", home) // Windows
	t.Setenv("HOME", home)        // Linux

	s := newTestServer(newFakeClient(t, kitFakeHub(t)))

	var first struct {
		Path string `json:"path"`
	}
	code, body := kitRequest(t, s, http.MethodPost, "/api/node/n1/kit/dir?os=windows")
	if code != http.StatusOK {
		t.Fatalf("生成文件夹应成功，实际 %d: %s", code, body)
	}
	if err := json.Unmarshal(body, &first); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "Desktop", "装机包-测试机")
	if filepath.Clean(first.Path) != want {
		t.Fatalf("路径应为 %s，实际 %s", want, first.Path)
	}
	tok, err := os.ReadFile(filepath.Join(first.Path, "token.txt"))
	if err != nil || strings.TrimSpace(string(tok)) != "tok" {
		t.Fatalf("目录里应带 token.txt: err=%v content=%q", err, tok)
	}

	// 再点一次：不能覆盖已有目录，应自动加 -2。
	code, body = kitRequest(t, s, http.MethodPost, "/api/node/n1/kit/dir?os=windows")
	if code != http.StatusOK {
		t.Fatalf("重复生成应成功，实际 %d: %s", code, body)
	}
	var second struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(body, &second); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(second.Path) != "装机包-测试机-2" {
		t.Fatalf("重名应加 -2，实际 %s", second.Path)
	}
}

func TestHandleNodeKitDirWithoutAssets(t *testing.T) {
	t.Setenv("FARM_KIT_ASSETS", "")
	// 避免当前目录碰巧有 kit-assets 干扰判定。
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	s := newTestServer(newFakeClient(t, kitFakeHub(t)))
	code, body := kitRequest(t, s, http.MethodPost, "/api/node/n1/kit/dir?os=windows")
	if code != http.StatusConflict || !strings.Contains(string(body), "本机没有 kit-assets") {
		t.Fatalf("没有资产应 409 并提示用压缩包，实际 %d: %s", code, body)
	}
}

func TestHandleNodeKitLocalZip(t *testing.T) {
	t.Setenv("FARM_KIT_ASSETS", fakeKitAssets(t))
	s := newTestServer(newFakeClient(t, kitFakeHub(t)))
	code, body := kitRequest(t, s, http.MethodGet, "/api/node/n1/kit?os=windows")
	if code != http.StatusOK {
		t.Fatalf("本地产包应成功，实际 %d: %s", code, body)
	}
	if !bytes.HasPrefix(body, []byte("PK")) {
		t.Fatalf("响应应是 zip，实际开头 %q", body[:min(8, len(body))])
	}
}
