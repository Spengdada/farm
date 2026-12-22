package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// chunked（没有 Content-Length）时也不能无限读：超过上限立刻停、删临时文件、回 413。
func TestOneShotUploadHandler_RejectsOversizeChunked(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "up.tmp")
	done := make(chan struct{}, 1)
	out := &directUploadState{}
	h := oneShotUploadHandler(tmp, "tok", done, out, 8, nil, 0)

	cr := &countingReader{r: bytes.NewReader(bytes.Repeat([]byte("x"), 100))}
	r := httptest.NewRequest("PUT", "/u/tok/name.bin", io.NopCloser(cr))
	r.ContentLength = -1 // 模拟 chunked / 不可信的长度
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatalf("超限应 413，得到 %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "大小上限") {
		t.Fatalf("超限说明不清楚: %q", w.Body.String())
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("超限后临时文件应删除")
	}
	if out.bytes.Load() != 0 {
		t.Fatalf("超限不应记录成功字节数: %d", out.bytes.Load())
	}
	// LimitReader(max+1) 最多多读 1 字节；这里确认没有把 100 字节全读完。
	if n := cr.n.Load(); n > 16 {
		t.Fatalf("应在超限后立即停止读取，实际读了 %d 字节", n)
	}
	select {
	case <-done:
	default:
		t.Fatal("失败也必须通知等待方收摊")
	}
}

// 声明了一个很小的 Content-Length 但实际超限：先快速拒绝，不创建临时文件。
func TestOneShotUploadHandler_RejectsOversizeContentLength(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "up.tmp")
	out := &directUploadState{}
	h := oneShotUploadHandler(tmp, "tok", make(chan struct{}, 1), out, 8, nil, 0)

	cr := &countingReader{r: bytes.NewReader(bytes.Repeat([]byte("x"), 100))}
	r := httptest.NewRequest("PUT", "/u/tok/name.bin", io.NopCloser(cr))
	r.ContentLength = 100
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatalf("超限应 413，得到 %d", w.Code)
	}
	if cr.n.Load() != 0 {
		t.Fatalf("Content-Length 已超限时不应再读请求体，实际读了 %d", cr.n.Load())
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("超限不应创建临时文件")
	}
}

// 写入过程中算的 SHA-256 与发送端声明不符：422 + 删临时文件。
func TestOneShotUploadHandler_DigestMismatchCleans(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "up.tmp")
	out := &directUploadState{}
	h := oneShotUploadHandler(tmp, "tok", make(chan struct{}, 1), out, 0, nil, 0)
	payload := []byte("abc")
	r := httptest.NewRequest("PUT", "/u/tok/name.bin", bytes.NewReader(payload))
	r.Header.Set("X-Farm-Sha256", strings.Repeat("00", 32))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 422 {
		t.Fatalf("摘要不符应 422，得到 %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("摘要不符后临时文件应删除")
	}
	if out.bytes.Load() != 0 {
		t.Fatal("摘要不符不应算成功")
	}
}

func TestOneShotUploadHandler_AcceptsCorrectDigest(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "up.tmp")
	out := &directUploadState{}
	h := oneShotUploadHandler(tmp, "tok", make(chan struct{}, 1), out, 0, nil, 0)
	payload := []byte("hello-digest")
	sum := sha256.Sum256(payload)
	r := httptest.NewRequest("PUT", "/u/tok/name.bin", bytes.NewReader(payload))
	r.Header.Set("X-Farm-Sha256", hex.EncodeToString(sum[:]))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("正确摘要应 200，得到 %d: %s", w.Code, w.Body.String())
	}
	if out.expected() != hex.EncodeToString(sum[:]) || out.hash() != hex.EncodeToString(sum[:]) {
		t.Fatalf("摘要记录不对: want=%q got=%q", out.expected(), out.hash())
	}
}

func TestCleanupStaleDirectTempsKeepsFresh(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "a.bin.farm.tmp.dead")
	fresh := filepath.Join(dir, "b.bin.farm.tmp.live")
	other := filepath.Join(dir, "note.txt")
	for _, p := range []string{old, fresh, other} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(old, before, before)
	_ = os.Chtimes(other, before, before)
	cleanupStaleDirectTemps(dir)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("过期临时文件应删除")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("新临时文件不能误删（可能是正在传输的文件）")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("无关文件不能误删")
	}
}
