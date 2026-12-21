package hub

import (
	"os"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

// 单任务输出必须有硬上限：一个刷屏的任务不能把 hub 的盘写满，
// 超限后要落一行截断标记，并且继续来的分片直接丢弃。
func TestAppendOutput_TruncatesAtCap(t *testing.T) {
	srv, _, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	cfg := srv.config().clone()
	cfg.Limits.JobOutputMaxMB = 1
	srv.cfg.Store(cfg)

	chunk := protocol.OutputChunk{JobID: "j1", Stream: "stdout", Data: strings.Repeat("x", 256<<10)}
	for i := 0; i < 6; i++ {
		if err := srv.appendOutput("n1", chunk); err != nil {
			t.Fatalf("第 %d 片不该失败: %v", i, err)
		}
	}

	fi, err := os.Stat(srv.OutputPath("j1"))
	if err != nil {
		t.Fatalf("输出文件应存在: %v", err)
	}
	body, err := os.ReadFile(srv.OutputPath("j1"))
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(body)) < 1<<20 {
		t.Fatalf("截断前的数据应写满 1 MiB，实际 %d", len(body))
	}
	if !strings.Contains(string(body), "已截断") {
		t.Fatal("超限后应写入截断标记")
	}
	// 再写一片：文件不再增长
	before := fi.Size()
	if err := srv.appendOutput("n1", chunk); err != nil {
		t.Fatalf("超限后继续写不该报错（agent 不该被打断）: %v", err)
	}
	after, err := os.Stat(srv.OutputPath("j1"))
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before {
		t.Fatalf("超限后文件不该再增长: %d → %d", before, after.Size())
	}
}

// stderr 分片要带前缀，方便一眼看出哪行是错误输出。
func TestAppendOutput_StderrPrefixed(t *testing.T) {
	srv, _, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	if err := srv.appendOutput("n1", protocol.OutputChunk{
		JobID: "j2", Stream: "stderr", Data: "boom\n",
	}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(srv.OutputPath("j2"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "! boom\n" {
		t.Fatalf("stderr 应带前缀，实际 %q", string(body))
	}
}

// job_id 里出现路径分隔符直接拒，别给拼接留缝。
func TestAppendOutput_RejectsBadJobID(t *testing.T) {
	srv, _, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	err := srv.appendOutput("n1", protocol.OutputChunk{JobID: "../evil", Data: "x"})
	if err == nil {
		t.Fatal("带 ../ 的 job_id 必须被拒绝")
	}
}

// 输出落盘前必须脱敏：Bearer / token= / password / 私钥块都不能留原文。
func TestAppendOutput_Redacts(t *testing.T) {
	srv, _, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	in := "Authorization: Bearer deadbeefcafebabe\n" +
		"password = hunter2\n" +
		"token=0123456789abcdef0123\n" +
		"-----BEGIN RSA PRIVATE KEY-----\n" +
		"MIIEowIBAAKCAQEA\n" +
		"-----END RSA PRIVATE KEY-----\n"
	if err := srv.appendOutput("n1", protocol.OutputChunk{JobID: "j-redact", Stream: "stdout", Data: in}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(srv.OutputPath("j-redact"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"deadbeefcafebabe", "hunter2", "0123456789abcdef0123", "MIIEow"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("输出文件泄漏 %q: %s", secret, body)
		}
	}
	if !strings.Contains(string(body), "Bearer ***") || !strings.Contains(string(body), "[PRIVATE KEY REDACTED]") {
		t.Fatalf("脱敏占位符缺失: %s", body)
	}
}

// token 被两个 OutputChunk 切开时也不能漏。
func TestAppendOutput_RedactsSplitChunk(t *testing.T) {
	srv, _, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	if err := srv.appendOutput("n1", protocol.OutputChunk{JobID: "j-split", Data: "Authorization: Bearer deadbeef"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.appendOutput("n1", protocol.OutputChunk{JobID: "j-split", Data: "cafebabe\n"}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(srv.OutputPath("j-split"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "deadbeefcafebabe") {
		t.Fatalf("跨分片输出泄漏: %s", body)
	}
}

// 没有换行的最后一行要在 flushOutput 时脱敏写出。
func TestFlushOutput_RedactsPending(t *testing.T) {
	srv, _, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	if err := srv.appendOutput("n1", protocol.OutputChunk{JobID: "j-flush", Data: "password=hunter2"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.flushOutput("j-flush"); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(srv.OutputPath("j-flush"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "hunter2") {
		t.Fatalf("flush 后仍泄漏: %s", body)
	}
}
