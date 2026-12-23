package workspace

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

func setupTestWorkspace(t *testing.T) (*Executor, string) {
	t.Helper()
	root := t.TempDir()
	mustWrite := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("src/main.ts", "import { createRouter } from './router'\nexport const app = createRouter()\n")
	mustWrite("package.json", `{"name":"totry_front","version":"1.0.0"}`)
	mustWrite("node_modules/pkg/index.js", "ignored")
	mustWrite(".env", "SECRET=supersecretvalue123")
	mustWrite("keys/server.pem", "-----BEGIN PRIVATE KEY-----\nABC\n-----END PRIVATE KEY-----")
	mustWrite("bin/data.bin", "abc\x00def")

	taskCmd := "echo"
	taskArgs := []string{"ok-build"}
	if runtime.GOOS == "windows" {
		taskCmd = "cmd"
		taskArgs = []string{"/c", "echo ok-build"}
	}

	reg, err := NewRegistryFromConfigs([]Config{
		{
			WorkspaceID:  "totry_front",
			Name:         "前端项目",
			RootPath:     root,
			Enabled:      true,
			ReadEnabled:  true,
			WriteEnabled: true,
			GitEnabled:   true,
			TasksEnabled: true,
			MaxFileSize:  1 << 20,
			Tasks: map[string]TaskDef{
				"build": {Command: taskCmd, Args: taskArgs, TimeoutSec: 15},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Executor{Registry: reg, NodeID: "jiangning"}, root
}

func TestPathSecurity(t *testing.T) {
	exec, _ := setupTestWorkspace(t)
	badPaths := []string{
		"../secret.txt",
		"src/../../secret.txt",
		"/etc/passwd",
		`\\server\share\file.txt`,
		`//server/share/file.txt`,
		`C:\Windows\System32\cmd.exe`,
		".env",
		".env.local",
		"keys/server.pem",
	}
	for _, bp := range badPaths {
		resp := exec.Execute(context.Background(), protocol.WorkspaceRequest{
			RequestID:    "r1",
			Operation:    protocol.WsReadFile,
			WorkspaceID:  "totry_front",
			RelativePath: bp,
		})
		if resp.OK {
			t.Errorf("expected path %q to be rejected, but succeeded", bp)
		}
	}
}

func TestListReadSearchFiles(t *testing.T) {
	exec, _ := setupTestWorkspace(t)

	// LIST_FILES 应排除 node_modules 与 .env
	lr := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:   "list1",
		Operation:   protocol.WsListFiles,
		WorkspaceID: "totry_front",
		Args:        json.RawMessage(`{"recursive":true}`),
	})
	if !lr.OK {
		t.Fatalf("list failed: %s", lr.Error)
	}
	ls := string(lr.Data)
	if strings.Contains(ls, "node_modules") || strings.Contains(ls, ".env") {
		t.Fatalf("list leaked excluded/sensitive entry: %s", ls)
	}
	if !strings.Contains(ls, "src/main.ts") {
		t.Fatalf("list missing src/main.ts: %s", ls)
	}

	// READ_FILE 正常文本与二进制拒绝
	rr := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:    "read1",
		Operation:    protocol.WsReadFile,
		WorkspaceID:  "totry_front",
		RelativePath: "src/main.ts",
	})
	if !rr.OK || !strings.Contains(string(rr.Data), "createRouter") {
		t.Fatalf("read failed: %+v", rr)
	}
	br := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:    "read-bin",
		Operation:    protocol.WsReadFile,
		WorkspaceID:  "totry_front",
		RelativePath: "bin/data.bin",
	})
	if br.OK || br.ErrorCode != "binary_file" {
		t.Fatalf("expected binary_file error, got %+v", br)
	}

	// SEARCH_FILES
	sr := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:   "search1",
		Operation:   protocol.WsSearchFiles,
		WorkspaceID: "totry_front",
		Args:        json.RawMessage(`{"query":"createRouter"}`),
	})
	if !sr.OK || !strings.Contains(string(sr.Data), "src/main.ts") {
		t.Fatalf("search failed: %+v", sr)
	}
	if strings.Contains(string(sr.Data), "supersecretvalue") {
		t.Fatalf("search leaked .env content")
	}
}

func TestWriteAndPatchAtomic(t *testing.T) {
	exec, root := setupTestWorkspace(t)

	// 读取获得 sha256
	rr := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:    "r",
		Operation:    protocol.WsReadFile,
		WorkspaceID:  "totry_front",
		RelativePath: "src/main.ts",
	})
	var readData struct {
		SHA256 string `json:"sha256"`
	}
	_ = json.Unmarshal(rr.Data, &readData)

	// 错误 sha256 拒绝覆盖
	wrBad := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:    "w-bad",
		Operation:    protocol.WsWriteFile,
		WorkspaceID:  "totry_front",
		RelativePath: "src/main.ts",
		Args:         json.RawMessage(`{"content":"oops","expected_sha256":"deadbeef"}`),
	})
	if wrBad.OK || wrBad.ErrorCode != "conflict" {
		t.Fatalf("expected conflict error, got %+v", wrBad)
	}

	// Patch dry_run 默认 true，不落盘
	patch := "--- a/src/main.ts\n+++ b/src/main.ts\n@@ -1,2 +1,2 @@\n import { createRouter } from './router'\n-export const app = createRouter()\n+export const app = createRouter({ history: true })\n"
	prDryArgs, _ := json.Marshal(map[string]any{"patch": patch, "expected_sha256": readData.SHA256})
	prDry := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:    "p-dry",
		Operation:    protocol.WsApplyPatch,
		WorkspaceID:  "totry_front",
		RelativePath: "src/main.ts",
		Args:         prDryArgs,
	})
	if !prDry.OK {
		t.Fatalf("dry patch failed: %s", prDry.Error)
	}
	rawAfterDry, _ := os.ReadFile(filepath.Join(root, "src/main.ts"))
	if strings.Contains(string(rawAfterDry), "history: true") {
		t.Fatalf("dry_run modified disk file!")
	}

	// 实际应用 patch
	prApplyArgs, _ := json.Marshal(map[string]any{"patch": patch, "dry_run": false, "expected_sha256": readData.SHA256})
	prApply := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:    "p-apply",
		Operation:    protocol.WsApplyPatch,
		WorkspaceID:  "totry_front",
		RelativePath: "src/main.ts",
		Args:         prApplyArgs,
	})
	if !prApply.OK {
		t.Fatalf("apply patch failed: %s", prApply.Error)
	}
	rawAfterApply, _ := os.ReadFile(filepath.Join(root, "src/main.ts"))
	if !strings.Contains(string(rawAfterApply), "history: true") {
		t.Fatalf("apply patch did not update file")
	}
}

func TestRunCheckAllowlistAndUnknownOp(t *testing.T) {
	exec, _ := setupTestWorkspace(t)

	// 预注册任务成功
	cr := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:   "c1",
		Operation:   protocol.WsRunCheck,
		WorkspaceID: "totry_front",
		Args:        json.RawMessage(`{"task":"build"}`),
	})
	if !cr.OK || !strings.Contains(string(cr.Data), "ok-build") {
		t.Fatalf("build check failed: %+v", cr)
	}

	// 未注册任务拒绝
	cu := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:   "c2",
		Operation:   protocol.WsRunCheck,
		WorkspaceID: "totry_front",
		Args:        json.RawMessage(`{"task":"rm -rf /"}`),
	})
	if cu.OK || cu.ErrorCode != "unknown_task" {
		t.Fatalf("expected unknown_task, got %+v", cu)
	}

	// 未知操作拒绝
	uo := exec.Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:   "u1",
		Operation:   protocol.WorkspaceOp("SHELL"),
		WorkspaceID: "totry_front",
	})
	if uo.OK || uo.ErrorCode != "unsupported_op" {
		t.Fatalf("expected unsupported_op, got %+v", uo)
	}
}

func TestRunCheckAllowAnyCommand(t *testing.T) {
	dir := t.TempDir()
	// 默认关闭时拒绝任意命令
	regDenied, err := NewRegistryFromConfigs([]Config{{
		WorkspaceID:     "ws_off",
		RootPath:        dir,
		Enabled:         true,
		TasksEnabled:    true,
		AllowAnyCommand: false,
	}})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	resDenied := (&Executor{Registry: regDenied, NodeID: "test"}).Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:   "ac1",
		Operation:   protocol.WsRunCheck,
		WorkspaceID: "ws_off",
		Args:        json.RawMessage(`{"command":"echo hi"}`),
	})
	if resDenied.OK || resDenied.ErrorCode != "arbitrary_command_denied" {
		t.Fatalf("expected arbitrary_command_denied, got %+v", resDenied)
	}

	// 开启后允许执行任意命令
	regAllowed, err := NewRegistryFromConfigs([]Config{{
		WorkspaceID:     "ws_on",
		RootPath:        dir,
		Enabled:         true,
		TasksEnabled:    true,
		AllowAnyCommand: true,
	}})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	resAllowed := (&Executor{Registry: regAllowed, NodeID: "test"}).Execute(context.Background(), protocol.WorkspaceRequest{
		RequestID:   "ac2",
		Operation:   protocol.WsRunCheck,
		WorkspaceID: "ws_on",
		Args:        json.RawMessage(`{"command":"echo hello-any-cmd"}`),
	})
	if !resAllowed.OK || !strings.Contains(string(resAllowed.Data), "hello-any-cmd") {
		t.Fatalf("expected arbitrary command output, got %+v", resAllowed)
	}
}
