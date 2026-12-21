package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

// 一次性服务只认带正确令牌的路径：令牌错、路径错、方法错都必须 404，
// 否则等于在本机开了一个谁都能读的匿名文件服务。
func TestOneShotFileHandler_TokenGate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload.bin")
	body := bytes.Repeat([]byte("abc"), 1000)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{}, 1)
	h := oneShotFileHandler(path, "tok-1234", done)

	cases := []struct {
		method, target string
		want           int
	}{
		{"GET", "/d/tok-1234/payload.bin", http.StatusOK},
		{"GET", "/d/wrong/payload.bin", http.StatusNotFound},
		{"GET", "/payload.bin", http.StatusNotFound},
		{"POST", "/d/tok-1234/payload.bin", http.StatusNotFound},
		{"HEAD", "/d/tok-1234/payload.bin", http.StatusOK},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.target, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Fatalf("%s %s => %d, want %d", c.method, c.target, w.Code, c.want)
		}
		if c.want == http.StatusOK && c.method == "GET" && !bytes.Equal(w.Body.Bytes(), body) {
			t.Fatalf("内容不一致: %d vs %d 字节", w.Body.Len(), len(body))
		}
	}
	select {
	case <-done:
	default:
		t.Fatalf("服务成功后应通知调用方收摊")
	}
}

func TestRemotePullCommand(t *testing.T) {
	win := remotePullCommand("windows", `D:\farm-work\x.bin`, "http://10.144.0.10:1234/d/t/x.bin", 600)
	for _, want := range []string{"curl.exe", "Move-Item", `D:\farm-work\x.bin`, "Get-Item"} {
		if !strings.Contains(win, want) {
			t.Fatalf("Windows 命令缺 %q: %s", want, win)
		}
	}
	lin := remotePullCommand("linux", "/var/lib/farm/work/x.bin", "http://10.144.0.10:1234/d/t/x.bin", 600)
	for _, want := range []string{"curl -fsS", "mv -f", "stat -c %s", "/var/lib/farm/work/x.bin"} {
		if !strings.Contains(lin, want) {
			t.Fatalf("Linux 命令缺 %q: %s", want, lin)
		}
	}
}

func TestLastIntLine(t *testing.T) {
	if got := lastIntLine("已发出 3 片\n1048576\n"); got != "1048576" {
		t.Fatalf("got %q", got)
	}
	if got := lastIntLine("no digits here"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestFinalizeDirectDownload(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "got.txt.farm.tmp.tok")
	dst := filepath.Join(dir, "got.txt")
	if err := os.WriteFile(tmp, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := finalizeDirectDownload(tmp, dst, 5, 5); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "hello" {
		t.Fatalf("最终文件不对: %v %q", err, b)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("临时文件应已移走: %v", err)
	}
	if err := finalizeDirectDownload(tmp, dst, 4, 5); err == nil {
		t.Fatal("字节数不等应报错")
	}
}

func TestDirectFailureExplainsNAT(t *testing.T) {
	j := protocol.JobView{Summary: "curl: (7) Failed to connect\n", LogPath: "/var/lib/farm/jobs/1.log"}
	err := directGateFailure("推文件", "node-a", "10.144.0.10:41234", &j)
	msg := err.Error()
	for _, want := range []string{"无法打洞", "NAT", "10.144.0.10:41234", "curl: (7)", "/var/lib/farm/jobs/1.log"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("缺少 %q：%s", want, msg)
		}
	}
}

func TestDirectJobFailureCarriesRemoteOutput(t *testing.T) {
	j := protocol.JobView{
		JobID: "job-1", Status: protocol.Failed, ExitCode: 7,
		TermReason: protocol.TermExitNonzero, Summary: "disk full\n", LogPath: "/tmp/job.log",
	}
	msg := directJobFailure("取文件", "node-a", j).Error()
	for _, want := range []string{"job-1", "exit=7", "disk full", "/tmp/job.log"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("缺少 %q：%s", want, msg)
		}
	}
}
