package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

// 一次性服务只认带正确令牌的那一条路径：令牌错、路径错、方法错都必须 404，
// 且不能消耗掉唯一一次机会；正确请求成功后第二次访问必须失败。
func TestOneShotFileHandler_TokenGateAndSingleUse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload.bin")
	body := bytes.Repeat([]byte("abc"), 1000)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{}, 1)
	h := oneShotFileHandler(path, "tok-1234", done, nil, 0)

	bad := []struct {
		method, target string
	}{
		{"GET", "/d/wrong/payload.bin"},
		{"GET", "/payload.bin"},
		{"POST", "/d/tok-1234/payload.bin"},
		{"PUT", "/d/tok-1234/payload.bin"},
	}
	for _, c := range bad {
		r := httptest.NewRequest(c.method, c.target, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s %s => %d, want 404", c.method, c.target, w.Code)
		}
	}
	// 上面那些探测都不该消耗唯一一次机会
	r := httptest.NewRequest("GET", "/d/tok-1234/payload.bin", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("正确请求应 200，得到 %d", w.Code)
	}
	if !bytes.Equal(w.Body.Bytes(), body) {
		t.Fatalf("内容不一致: %d vs %d 字节", w.Body.Len(), len(body))
	}
	select {
	case <-done:
	default:
		t.Fatalf("服务成功后应通知调用方收摊")
	}

	// 第二次访问必须失败
	r2 := httptest.NewRequest("GET", "/d/tok-1234/payload.bin", nil)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusGone {
		t.Fatalf("重复访问应 410，得到 %d", w2.Code)
	}
}

// 并发请求只能有一个进入，其余必须失败。
func TestOneShotFileHandler_ConcurrentOnlyOneWins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload.bin")
	body := bytes.Repeat([]byte("z"), 4096)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 1)
	h := oneShotFileHandler(path, "tok", done, nil, 0)

	var ok, gone atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest("GET", "/d/tok/payload.bin", nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			switch w.Code {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusGone:
				gone.Add(1)
			default:
				t.Errorf("意外状态码 %d", w.Code)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || gone.Load() != 7 {
		t.Fatalf("并发访问应恰好 1 成功 7 失败，实际 ok=%d gone=%d", ok.Load(), gone.Load())
	}
}

// 上传端点同样是一次性：第一次 PUT 收完，重复 PUT 必须失败，字节数记录正确。
func TestOneShotUploadHandler_SingleUse(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "up.tmp")
	done := make(chan struct{}, 1)
	out := &directUploadState{}
	h := oneShotUploadHandler(tmp, "tok-u", done, out, 0, nil, 0)

	payload := bytes.Repeat([]byte("u"), 2048)
	sum := sha256.Sum256(payload)
	r := httptest.NewRequest("PUT", "/u/tok-u/name.bin", bytes.NewReader(payload))
	r.Header.Set("X-Farm-Sha256", hex.EncodeToString(sum[:]))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("首次 PUT 应 200，得到 %d", w.Code)
	}
	if out.bytes.Load() != int64(len(payload)) {
		t.Fatalf("字节数不对: %d", out.bytes.Load())
	}
	if b, err := os.ReadFile(tmp); err != nil || !bytes.Equal(b, payload) {
		t.Fatalf("落盘内容不对: %v", err)
	}
	if out.hash() != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA-256 记录不对: %q", out.hash())
	}
	select {
	case <-done:
	default:
		t.Fatal("完成后应通知调用方")
	}

	r2 := httptest.NewRequest("PUT", "/u/tok-u/name.bin", bytes.NewReader(payload))
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusGone {
		t.Fatalf("重复 PUT 应 410，得到 %d", w2.Code)
	}
	// 错误路径不能消耗机会（在另一个 handler 上验证）
	done2 := make(chan struct{}, 1)
	out2 := &directUploadState{}
	h2 := oneShotUploadHandler(filepath.Join(dir, "up2.tmp"), "tok-2", done2, out2, 0, nil, 0)
	r3 := httptest.NewRequest("PUT", "/u/wrong/name.bin", bytes.NewReader(payload))
	w3 := httptest.NewRecorder()
	h2.ServeHTTP(w3, r3)
	if w3.Code != http.StatusNotFound {
		t.Fatalf("错误令牌应 404，得到 %d", w3.Code)
	}
	r4 := httptest.NewRequest("PUT", "/u/tok-2/name.bin", bytes.NewReader(payload))
	w4 := httptest.NewRecorder()
	h2.ServeHTTP(w4, r4)
	if w4.Code != http.StatusOK {
		t.Fatalf("错误令牌探测后正确请求仍应 200，得到 %d", w4.Code)
	}
}

// 临时证书指纹必须与证书 DER 的 SHA-256 一致，且每次传输都是新证书。
func TestEphemeralCertFingerprint(t *testing.T) {
	c1, fp1, err := newEphemeralCert()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(c1.Certificate[0])
	if normalizeFP(fp1) != normalizeFP(formatCertFP(sum[:])) {
		t.Fatalf("指纹不一致: %s", fp1)
	}
	_, fp2, err := newEphemeralCert()
	if err != nil {
		t.Fatal(err)
	}
	if fp1 == fp2 {
		t.Fatal("每次传输都应生成新的临时证书")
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

// 完成信号必须广播给所有等待方（收摊 goroutine + 校验主协程）。
// 单值发送会被其中一个读走，另一个永远等不到 —— fs get --direct 因此必然超时。
func TestOneShotGateFinishBroadcasts(t *testing.T) {
	done := make(chan struct{})
	g := &oneShotGate{done: done}
	g.finish()
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		default:
			t.Fatalf("第 %d 次等待应立刻收到完成信号（通道应已关闭）", i+1)
		}
	}
}
