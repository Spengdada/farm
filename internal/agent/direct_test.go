package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

func certFPOf(ts *httptest.Server) string {
	fp, _ := certSHA256(ts.Certificate().Raw)
	return fp
}

func runDirectSpec(t *testing.T, a *Agent, jobID string, spec protocol.JobSpec) protocol.JobResult {
	t.Helper()
	spec.JobID = jobID
	spec.Kind = protocol.KindDirect
	if spec.Attempt == 0 {
		spec.Attempt = 1
	}
	if spec.LeaseToken == "" {
		spec.LeaseToken = "lease-" + jobID
	}
	a.execJob(context.Background(), spec)
	return readPending(t, a, jobID)
}

// 空白名单、路径穿越、越界链接、目录目标都必须被 Agent 终审拒绝。
func TestValidateFileOperation(t *testing.T) {
	a := testAgent(t)
	root := t.TempDir()
	file := filepath.Join(root, "ok.txt")
	if err := os.WriteFile(file, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := protocol.JobSpec{AllowedDirs: []string{root}}

	// 空白名单：读写 stat 全部失败
	for _, op := range []fileOp{fileOpRead, fileOpWrite, fileOpStat} {
		if _, err := a.validateFileOperation(protocol.JobSpec{}, op, file); err == nil {
			t.Fatalf("空白名单 %s 应失败", op)
		}
	}
	// 白名单内普通文件读写成功
	if p, err := a.validateFileOperation(spec, fileOpRead, file); err != nil || p == "" {
		t.Fatalf("白名单内读应成功: %v", err)
	}
	if _, err := a.validateFileOperation(spec, fileOpWrite, filepath.Join(root, "new.txt")); err != nil {
		t.Fatalf("白名单内新建应成功: %v", err)
	}
	// ../ 穿越
	outside := t.TempDir()
	escape := filepath.Join(root, "..", filepath.Base(outside), "secret.txt")
	if _, err := a.validateFileOperation(spec, fileOpRead, escape); err == nil {
		t.Fatal("../ 穿越应失败")
	}
	// 绝对路径越界
	if _, err := a.validateFileOperation(spec, fileOpWrite, filepath.Join(outside, "x.txt")); err == nil {
		t.Fatal("白名单外绝对路径应失败")
	}
	// 目标是目录
	if _, err := a.validateFileOperation(spec, fileOpWrite, root); err == nil {
		t.Fatal("写目录目标应失败")
	}
	// symlink / junction 指向白名单外
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linkdir")
	if runtime.GOOS == "windows" {
		// Junction 不需要管理员权限
		if err := os.Symlink(outside, link); err != nil {
			// os.Symlink 在非管理员下可能失败，退回 mklink /J
			if out, cerr := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); cerr != nil {
				t.Logf("无法创建目录链接，跳过链接用例: %v %s", cerr, out)
			}
		}
	} else if err := os.Symlink(outside, link); err != nil {
		t.Logf("无法创建符号链接，跳过链接用例: %v", err)
	}
	if _, err := os.Lstat(link); err == nil {
		if _, err := a.validateFileOperation(spec, fileOpRead, filepath.Join(link, "secret.txt")); err == nil {
			t.Fatal("指向白名单外的目录链接应被拒绝")
		}
		if _, err := a.validateFileOperation(spec, fileOpWrite, filepath.Join(link, "new.txt")); err == nil {
			t.Fatal("经目录链接写到白名单外应被拒绝")
		}
	}
	// 大小写、盘符写法不能绕过（Windows 路径语义由 pathx 归一）
	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(root[:1]) + strings.ToLower(root[1:])
		if _, err := a.validateFileOperation(spec, fileOpRead, filepath.Join(upper, "ok.txt")); err != nil {
			t.Fatalf("大小写不同的白名单内路径应放行: %v", err)
		}
	}
}

func TestDirectFetchWritesFileAndVerifiesDigest(t *testing.T) {
	root := t.TempDir()
	payload := bytes.Repeat([]byte("hello-direct"), 100)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/d/tok/name.bin" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer ts.Close()

	a := testAgent(t)
	target := filepath.Join(root, "out.bin")
	sum := sha256.Sum256(payload)
	res := runDirectSpec(t, a, "j-fetch", protocol.JobSpec{
		RemotePath:  target,
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            ts.URL + "/d/tok/name.bin",
			TLSFingerprint: certFPOf(ts),
			SHA256:         hex.EncodeToString(sum[:]),
			Size:           int64(len(payload)),
		},
	})
	if res.Status != protocol.Done {
		t.Fatalf("fetch 应成功，实际 %s / %s", res.Status, res.Err)
	}
	if res.Summary != strconv.Itoa(len(payload)) {
		t.Fatalf("应回报字节数，实际 %q", res.Summary)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("落盘内容不对: %v", err)
	}
}

// 证书指纹不符必须失败，且不能把数据写进目标文件。
func TestDirectFetchRejectsWrongTLSFingerprint(t *testing.T) {
	root := t.TempDir()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("should-not-be-written"))
	}))
	defer ts.Close()
	a := testAgent(t)
	target := filepath.Join(root, "out.bin")
	res := runDirectSpec(t, a, "j-badfp", protocol.JobSpec{
		RemotePath:  target,
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            ts.URL + "/x",
			TLSFingerprint: strings.Repeat("AB", 32),
			SHA256:         sha256Of([]byte("should-not-be-written")),
			Size:           int64(len("should-not-be-written")),
		},
	})
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "指纹") {
		t.Fatalf("错误指纹应失败，实际 %s / %s", res.Status, res.Err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("指纹校验失败不应留下目标文件")
	}
}

// 摘要不符同样拒绝落盘。
func TestDirectFetchRejectsDigestMismatch(t *testing.T) {
	root := t.TempDir()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("tampered"))
	}))
	defer ts.Close()
	a := testAgent(t)
	target := filepath.Join(root, "out.bin")
	res := runDirectSpec(t, a, "j-baddigest", protocol.JobSpec{
		RemotePath:  target,
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            ts.URL + "/x",
			TLSFingerprint: certFPOf(ts),
			SHA256:         strings.Repeat("00", 32),
		},
	})
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "SHA-256") {
		t.Fatalf("摘要不符应失败，实际 %s / %s", res.Status, res.Err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("摘要不符不应留下目标文件")
	}
}

func TestDirectSendPushesFile(t *testing.T) {
	root := t.TempDir()
	payload := bytes.Repeat([]byte("send-me"), 500)
	src := filepath.Join(root, "src.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	gotBody := make(chan []byte, 1)
	gotSHA := make(chan string, 1)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/u/tok/src.bin" {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotBody <- b
		gotSHA <- r.Header.Get("X-Farm-Sha256")
		w.Header().Set("X-Farm-Sha256", r.Header.Get("X-Farm-Sha256"))
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	a := testAgent(t)
	res := runDirectSpec(t, a, "j-send", protocol.JobSpec{
		RemotePath:  src,
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectSend,
			URL:            ts.URL + "/u/tok/src.bin",
			TLSFingerprint: certFPOf(ts),
			Size:           int64(len(payload)),
		},
	})
	if res.Status != protocol.Done {
		t.Fatalf("send 应成功，实际 %s / %s", res.Status, res.Err)
	}
	if res.Summary != strconv.Itoa(len(payload)) {
		t.Fatalf("应回报字节数，实际 %q", res.Summary)
	}
	if b := <-gotBody; !bytes.Equal(b, payload) {
		t.Fatalf("推上去的内容不对: %d vs %d", len(b), len(payload))
	}
	if h := <-gotSHA; h != sha256Of(payload) {
		t.Fatalf("发送端应带上源文件 SHA-256，实际 %q", h)
	}
}

func TestDirectStatReturnsSize(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "stat.bin")
	if err := os.WriteFile(file, bytes.Repeat([]byte("s"), 321), 0o600); err != nil {
		t.Fatal(err)
	}
	a := testAgent(t)
	res := runDirectSpec(t, a, "j-stat", protocol.JobSpec{
		RemotePath:  file,
		AllowedDirs: []string{root},
		Direct:      &protocol.DirectSpec{Op: protocol.DirectStat},
	})
	if res.Status != protocol.Done || res.Summary != "321" {
		t.Fatalf("stat 应返回 321，实际 %s / %q / %s", res.Status, res.Summary, res.Err)
	}
}

// 恶意文件名按字面处理：既不执行额外命令，也不在目录里产生意外文件。
func TestDirectFetchMaliciousNamesAreLiteral(t *testing.T) {
	payload := []byte("literal")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer ts.Close()
	fp := certFPOf(ts)
	names := []string{
		"file;whoami.txt",
		"file`test.txt",
		"$(calc).txt",
		"中文 文件.txt",
		"x; touch pwned.txt",
	}
	if runtime.GOOS != "windows" {
		names = append(names, `file"name.txt`, "line\nbreak.txt")
	}
	for i, name := range names {
		root := t.TempDir()
		a := testAgent(t)
		target := filepath.Join(root, name)
		res := runDirectSpec(t, a, "j-name-"+strconv.Itoa(i), protocol.JobSpec{
			RemotePath:  target,
			AllowedDirs: []string{root},
			Direct: &protocol.DirectSpec{
				Op:             protocol.DirectFetch,
				URL:            ts.URL + "/x",
				TLSFingerprint: fp,
				SHA256:         sha256Of(payload),
				Size:           int64(len(payload)),
			},
		})
		if res.Status != protocol.Done {
			t.Fatalf("文件名 %q 应按字面成功，实际 %s / %s", name, res.Status, res.Err)
		}
		ents, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(ents) != 1 || ents[0].Name() != name {
			t.Fatalf("目录里应只有字面目标文件 %q，实际 %v", name, ents)
		}
		if _, err := os.Stat(filepath.Join(root, "pwned.txt")); !os.IsNotExist(err) {
			t.Fatalf("恶意文件名 %q 触发了额外命令", name)
		}
	}
}

func sha256Of(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// 白名单外路径即使节点直接收到伪造请求也必须拒绝。
func TestDirectRejectsForgedRequestOutsideWhitelist(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	a := testAgent(t)
	res := runDirectSpec(t, a, "j-forged", protocol.JobSpec{
		RemotePath:  filepath.Join(outside, "evil.txt"),
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            "https://127.0.0.1:1/x",
			TLSFingerprint: strings.Repeat("AB", 32),
		},
	})
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "路径") {
		t.Fatalf("伪造越界请求应被拒，实际 %s / %s", res.Status, res.Err)
	}
}

// 接收端必须按实际读到的字节数限流：服务端不声明 Content-Length（chunked）
// 也不能无限读，超限立即停、删临时文件、不落目标文件。
func TestDirectFetchRejectsOversizeChunked(t *testing.T) {
	root := t.TempDir()
	payload := bytes.Repeat([]byte("Z"), 4096)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			_, _ = w.Write(payload[:100])
			f.Flush()
			_, _ = w.Write(payload[100:])
			f.Flush()
		}
	}))
	defer ts.Close()
	a := testAgent(t)
	target := filepath.Join(root, "out.bin")
	res := runDirectSpec(t, a, "j-oversize", protocol.JobSpec{
		RemotePath:  target,
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            ts.URL + "/d/tok/name.bin",
			TLSFingerprint: certFPOf(ts),
			SHA256:         sha256Of(payload),
			Size:           1000,
		},
	})
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "超过大小上限") {
		t.Fatalf("超限应失败并说明原因，实际 %s / %s", res.Status, res.Err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("超限不应留下目标文件")
	}
	ents, _ := os.ReadDir(root)
	if len(ents) != 0 {
		t.Fatalf("超限后临时文件应清理干净，目录还剩 %v", ents)
	}
}

func TestDirectFetchRejectsMissingDigest(t *testing.T) {
	root := t.TempDir()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("x"))
	}))
	defer ts.Close()
	a := testAgent(t)
	res := runDirectSpec(t, a, "j-nodigest", protocol.JobSpec{
		RemotePath:  filepath.Join(root, "out.bin"),
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            ts.URL + "/x",
			TLSFingerprint: certFPOf(ts),
			Size:           1,
		},
	})
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "SHA-256") {
		t.Fatalf("缺摘要应拒绝，实际 %s / %s", res.Status, res.Err)
	}
}

func TestDirectFetchRejectsSizeMismatch(t *testing.T) {
	root := t.TempDir()
	payload := []byte("12345")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer ts.Close()
	a := testAgent(t)
	target := filepath.Join(root, "out.bin")
	res := runDirectSpec(t, a, "j-size", protocol.JobSpec{
		RemotePath:  target,
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            ts.URL + "/x",
			TLSFingerprint: certFPOf(ts),
			SHA256:         sha256Of(payload),
			Size:           10,
		},
	})
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "字节数不符") {
		t.Fatalf("大小不符应失败，实际 %s / %s", res.Status, res.Err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("大小不符不应留下目标文件")
	}
}

// 用户取消（context 取消）时必须中断传输并删掉未完成的临时文件。
func TestDirectFetchCancelCleansTemp(t *testing.T) {
	root := t.TempDir()
	started := make(chan struct{})
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			_, _ = w.Write([]byte("partial"))
			f.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	defer ts.Close()
	a := testAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	spec := protocol.JobSpec{
		JobID:       "j-cancel",
		Kind:        protocol.KindDirect,
		RemotePath:  filepath.Join(root, "out.bin"),
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectFetch,
			URL:            ts.URL + "/x",
			TLSFingerprint: certFPOf(ts),
			SHA256:         sha256Of([]byte("partial")),
			Size:           1000,
		},
	}
	done := make(chan protocol.JobResult, 1)
	go func() { done <- a.runDirect(ctx, spec, protocol.JobResult{}) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("服务端没开始发送")
	}
	cancel()
	select {
	case res := <-done:
		if res.Status != protocol.Failed {
			t.Fatalf("取消应失败，实际 %s", res.Status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("取消后 directFetch 没返回")
	}
	ents, _ := os.ReadDir(root)
	if len(ents) != 0 {
		t.Fatalf("取消后临时文件应清理干净，目录还剩 %v", ents)
	}
}

// 接收端拒绝时要把 HTTP 响应里的具体原因带回任务结果，而不是只说 422。
func TestDirectSendSurfacesHTTPFailure(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src.bin")
	if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "SHA-256 校验失败：期望 aa，实际 bb", http.StatusUnprocessableEntity)
	}))
	defer ts.Close()
	a := testAgent(t)
	res := runDirectSpec(t, a, "j-send-422", protocol.JobSpec{
		RemotePath:  src,
		AllowedDirs: []string{root},
		Direct: &protocol.DirectSpec{
			Op:             protocol.DirectSend,
			URL:            ts.URL + "/u/tok/src.bin",
			TLSFingerprint: certFPOf(ts),
			Size:           int64(len("payload")),
		},
	})
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "SHA-256") || !strings.Contains(res.Err, "422") {
		t.Fatalf("422 的响应正文应带回来，实际 %s / %s", res.Status, res.Err)
	}
}
