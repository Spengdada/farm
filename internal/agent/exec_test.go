package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func testAgent(t *testing.T) *Agent {
	t.Helper()
	a, err := New(Options{
		Hub:         "wss://127.0.0.1:1",
		NodeID:      "test-node",
		Token:       "test-token",
		Fingerprint: testFP1,
		WorkDir:     t.TempDir(),
		Version:     "test",
	}, testLog())
	if err != nil {
		t.Fatalf("初始化 agent 失败: %v", err)
	}
	return a
}

func readPending(t *testing.T, a *Agent, jobID string) protocol.JobResult {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.opt.WorkDir, "pending", jobID+".json"))
	if err != nil {
		t.Fatalf("没有 pending 结果: %v", err)
	}
	var pf pendingFile
	if err := json.Unmarshal(b, &pf); err != nil {
		t.Fatal(err)
	}
	return pf.Result
}

func TestExec_UnknownKindDoesNotRunShell(t *testing.T) {
	a := testAgent(t)
	marker := filepath.Join(a.opt.WorkDir, "must-not-exist.txt")
	spec := protocol.JobSpec{
		JobID: "j-unknown", Kind: protocol.JobKind("sync"),
		Cmd:     "echo x > " + marker,
		Attempt: 1, LeaseToken: "lease-1",
	}
	a.execJob(context.Background(), spec)

	res := readPending(t, a, "j-unknown")
	if res.Status != protocol.Failed || res.TermReason != protocol.TermUnsupportedKind {
		t.Fatalf("未知 kind 应 failed/unsupported_kind，实际 %s/%s", res.Status, res.TermReason)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("未知 kind 竟然执行了命令，标记文件存在: %s", marker)
	}
}

func TestExec_MissingCwdFailsFast(t *testing.T) {
	a := testAgent(t)
	spec := protocol.JobSpec{
		JobID: "j-cwd", Kind: protocol.KindShell, Cmd: "echo hi",
		Cwd:         filepath.Join(a.opt.WorkDir, "no-such-dir"),
		AllowedDirs: []string{a.opt.WorkDir},
		Attempt:     1, LeaseToken: "l",
	}
	a.execJob(context.Background(), spec)
	res := readPending(t, a, "j-cwd")
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "工作目录不存在") {
		t.Fatalf("缺目录应立刻失败，实际 %s / %s", res.Status, res.Err)
	}
}

// 空白名单明确表示禁止路径操作，不再因为「老 hub 没下发目录」而放行。
func TestExec_EmptyWhitelistDeniesCwd(t *testing.T) {
	a := testAgent(t)
	spec := protocol.JobSpec{
		JobID: "j-cwd-empty", Kind: protocol.KindShell, Cmd: "echo hi",
		Cwd: a.opt.WorkDir, Attempt: 1, LeaseToken: "l",
	}
	a.execJob(context.Background(), spec)
	res := readPending(t, a, "j-cwd-empty")
	if res.Status != protocol.Failed || !strings.Contains(res.Err, "受管目录") {
		t.Fatalf("空白名单应拒绝，实际 %s / %s", res.Status, res.Err)
	}
}

func TestExec_TimeoutKillsProcessTree(t *testing.T) {
	a := testAgent(t)
	marker := filepath.Join(a.opt.WorkDir, "child-wrote-marker.txt")
	script := filepath.Join(a.opt.WorkDir, "child")
	var cmdline string
	if runtime.GOOS == "windows" {
		script += ".ps1"
		// 10 s leaves room for a loaded CI box to deliver the 1 s timeout kill
		// before the child gets a chance to write the marker.
		content := "Start-Sleep -Seconds 10; Set-Content -Path '" + marker + "' -Value x"
		if err := os.WriteFile(script, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cmdline = `powershell -NoProfile -ExecutionPolicy Bypass -File "` + script + `"; Start-Sleep -Seconds 30`
	} else {
		script += ".sh"
		content := "#!/bin/sh\nsleep 10\necho x > '" + marker + "'\n"
		if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		cmdline = `sh "` + script + `" ; sleep 30`
	}

	start := time.Now()
	a.execJob(context.Background(), protocol.JobSpec{
		JobID: "j-timeout", Kind: protocol.KindShell, Cmd: cmdline,
		TimeoutSec: 3, Attempt: 1, LeaseToken: "l",
	})
	elapsed := time.Since(start)

	res := readPending(t, a, "j-timeout")
	if res.TermReason != protocol.TermTimeout {
		t.Fatalf("终止原因应为 timeout，实际 %s（err=%s）", res.TermReason, res.Err)
	}
	if elapsed > 12*time.Second {
		t.Fatalf("超时没有生效，执行耗时 %v", elapsed)
	}

	// 子进程若没被一起收掉，它会在第 10 秒写出标记文件。
	time.Sleep(12 * time.Second)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("进程树没杀干净，子进程仍在运行并写了 %s", marker)
	}
}

func TestInstallFileKeepsBackupAndTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, ".farm-put-x")
	if err := os.WriteFile(tmp, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	bak, err := installFile(tmp, target)
	if err != nil {
		t.Fatalf("安装失败: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "new" {
		t.Fatalf("目标未被替换: %s", got)
	}
	old, err := os.ReadFile(bak)
	if err != nil || string(old) != "old" {
		t.Fatalf("备份不对: %v %s", err, old)
	}
}

func TestRecoverDirRestoresMissingTarget(t *testing.T) {
	dir := t.TempDir()
	a := testAgent(t)
	// 造出「崩溃现场」：目标丢了，备份还在，临时文件也在
	if err := os.WriteFile(filepath.Join(dir, "app.conf.bak"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".farm-put-abc"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	recoverDir(a, dir)
	got, err := os.ReadFile(filepath.Join(dir, "app.conf"))
	if err != nil || string(got) != "old" {
		t.Fatalf("应从备份还原，实际 %v %q", err, got)
	}
}

func TestDialerRejectsWrongFingerprint(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()

	a := &Agent{opt: Options{
		Hub:         ts.URL,
		Fingerprint: "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF",
	}, log: testLog()}
	d, err := a.dialer(a.opt.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	wsURL := "wss" + strings.TrimPrefix(ts.URL, "https") + "/v1/agent/ws"
	_, _, derr := d.DialContext(context.Background(), wsURL, nil)
	if derr == nil {
		t.Fatal("指纹不符却连上了")
	}
	if !strings.Contains(derr.Error(), "指纹") {
		t.Fatalf("错误信息应说明指纹不符，实际: %v", derr)
	}
}
