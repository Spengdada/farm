package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

func newTestAgent(t *testing.T) *Agent {
	t.Helper()
	dir := t.TempDir()
	a, err := New(Options{NodeID: "n1", Token: "tok", Hub: "https://127.0.0.1:1", Fingerprint: testFP1, WorkDir: dir},
		testLog())
	if err != nil {
		t.Fatalf("建 agent 失败: %v", err)
	}
	return a
}

// 断网时结果必须落盘，且是可解析的、原子替换的（不留 .tmp 残骸）。
func TestSpoolResult_WritesAtomically(t *testing.T) {
	a := newTestAgent(t)
	res := protocol.JobResult{JobID: "j1", Attempt: 1, Status: protocol.Done, ExitCode: 0, Summary: "ok"}
	a.spoolResult(res)

	path := a.pendingPath("j1")
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("不该留下 .tmp")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("结果应落盘: %v", err)
	}
	var pf pendingFile
	if err := json.Unmarshal(b, &pf); err != nil {
		t.Fatalf("落盘内容应可解析: %v", err)
	}
	if pf.Result.JobID != "j1" || pf.Result.Status != protocol.Done {
		t.Fatalf("落盘内容不对: %+v", pf.Result)
	}
	if a.pendingCount() != 1 {
		t.Fatalf("pending 计数应为 1，实际 %d", a.pendingCount())
	}

	// 同名结果重写：应覆盖而不是追加
	a.spoolResult(protocol.JobResult{JobID: "j1", Status: protocol.Failed, ExitCode: 1})
	if a.pendingCount() != 1 {
		t.Fatalf("重写不该产生第二条，实际 %d", a.pendingCount())
	}
	b, _ = os.ReadFile(path)
	_ = json.Unmarshal(b, &pf)
	if pf.Result.Status != protocol.Failed {
		t.Fatalf("应被新结果覆盖，实际 %s", pf.Result.Status)
	}
}

// ack 回来后删 pending；重复删不报错。
func TestDropPending_Idempotent(t *testing.T) {
	a := newTestAgent(t)
	a.spoolResult(protocol.JobResult{JobID: "j1", Status: protocol.Done})
	a.dropPending("j1", 1)
	if a.pendingCount() != 0 {
		t.Fatalf("删完应为 0，实际 %d", a.pendingCount())
	}
	a.dropPending("j1", 1) // 再删一次不许炸
}

// 断网时连接为空，flushPending 不该 panic，也不该把文件删掉。
func TestFlushPending_NoConnKeepsFiles(t *testing.T) {
	a := newTestAgent(t)
	a.spoolResult(protocol.JobResult{JobID: "j1", Status: protocol.Done})
	a.flushPending(context.Background())
	if a.pendingCount() != 1 {
		t.Fatalf("没连上时不该丢结果，实际 %d", a.pendingCount())
	}
}

// 坏掉的 pending 文件要挪走，不许无限重试。
func TestFlushPending_QuarantinesBadFile(t *testing.T) {
	a := newTestAgent(t)
	bad := filepath.Join(a.opt.WorkDir, "pending", "j9.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o640); err != nil {
		t.Fatal(err)
	}
	a.flushPending(context.Background())
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatal("坏文件应被移走")
	}
	if _, err := os.Stat(bad + ".bad"); err != nil {
		t.Fatalf("坏文件应改名保留: %v", err)
	}
}
