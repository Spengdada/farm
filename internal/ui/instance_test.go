package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInstanceRecordRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := InstancePath(filepath.Join(dir, "cli.yaml"))
	rec := instanceRecord{
		PID: 4321, Addr: "127.0.0.1:8787", Token: "secret",
		Version: "0.2.16", Mode: "interactive", StartedAt: "2026-12-10T00:00:00+08:00",
	}
	if err := writeInstance(path, rec); err != nil {
		t.Fatalf("writeInstance: %v", err)
	}
	got, err := readInstance(path)
	if err != nil {
		t.Fatalf("readInstance: %v", err)
	}
	if got != rec {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, rec)
	}
	if b, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(b), "\n") {
		t.Fatalf("instance file should end with newline: %v %q", err, b)
	}
}

// RunningAddr 只认 app=farm-ui：端口上蹲着别的服务时不能把浏览器送错地方。
func TestRunningAddrDetectsPanel(t *testing.T) {
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != instancePingPath {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"app": "farm-ui", "version": "0.2.17"})
	}))
	defer panel.Close()
	pu, _ := url.Parse(panel.URL)

	path := InstancePath(filepath.Join(t.TempDir(), "cli.yaml"))
	if err := writeInstance(path, instanceRecord{PID: os.Getpid(), Addr: pu.Host, Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if got, ok := RunningAddr(path, ""); !ok || got != pu.Host {
		t.Fatalf("RunningAddr = %q,%v want %q,true", got, ok, pu.Host)
	}

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"app": "nginx"})
	}))
	defer other.Close()
	ou, _ := url.Parse(other.URL)
	if got, ok := RunningAddr(InstancePath(filepath.Join(t.TempDir(), "cli.yaml")), ou.Host); ok {
		t.Fatalf("别的服务被认成面板: %q", got)
	}
}

func TestHandleInstancePing(t *testing.T) {
	s := &server{addr: "127.0.0.1:8787"}
	req := httptest.NewRequest(http.MethodGet, instancePingPath, nil)
	rr := httptest.NewRecorder()
	s.handleInstancePing(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"farm-ui"`) {
		t.Fatalf("ping = %d %s", rr.Code, rr.Body.String())
	}
}

func TestStopInstanceMissing(t *testing.T) {
	path := InstancePath(filepath.Join(t.TempDir(), "cli.yaml"))
	if _, err := StopInstance(path); err != ErrNotRunning {
		t.Fatalf("want ErrNotRunning, got %v", err)
	}
}

func TestStopInstancePostsToken(t *testing.T) {
	gotToken := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != instanceStopPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotToken <- r.Header.Get("X-Farm-Instance")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	path := InstancePath(filepath.Join(t.TempDir(), "cli.yaml"))
	// 用一个不存在的 PID：StopInstance 不会为了等它退出而空转。
	if err := writeInstance(path, instanceRecord{PID: 999999, Addr: u.Host, Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	pid, err := StopInstance(path)
	if err != nil {
		t.Fatalf("StopInstance: %v", err)
	}
	if pid != 999999 {
		t.Fatalf("pid = %d, want 999999", pid)
	}
	select {
	case tok := <-gotToken:
		if tok != "tok" {
			t.Fatalf("token = %q", tok)
		}
	case <-time.After(time.Second):
		t.Fatal("stop request not received")
	}
}

func TestStopInstanceRejectsBadToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "实例令牌无效", http.StatusForbidden)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	path := InstancePath(filepath.Join(t.TempDir(), "cli.yaml"))
	if err := writeInstance(path, instanceRecord{PID: 999999, Addr: u.Host, Token: "bad"}); err != nil {
		t.Fatal(err)
	}
	if _, err := StopInstance(path); err == nil || !strings.Contains(err.Error(), "拒绝停止") {
		t.Fatalf("want rejection, got %v", err)
	}
}

func TestHandleInstanceStop(t *testing.T) {
	stopped := make(chan struct{}, 1)
	s := &server{instanceToken: "tok", stop: func() { stopped <- struct{}{} }}

	req := httptest.NewRequest(http.MethodPost, instanceStopPath, nil)
	req.Header.Set("X-Farm-Instance", "wrong")
	rr := httptest.NewRecorder()
	s.handleInstanceStop(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("bad token status = %d", rr.Code)
	}

	req = httptest.NewRequest(http.MethodPost, instanceStopPath, nil)
	req.Header.Set("X-Farm-Instance", "tok")
	rr = httptest.NewRecorder()
	s.handleInstanceStop(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("good token status = %d body=%s", rr.Code, rr.Body.String())
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stop callback not invoked")
	}
}
