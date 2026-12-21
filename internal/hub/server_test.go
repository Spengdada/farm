package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testHub(t *testing.T, nodes ...NodeConfig) (*Server, *httptest.Server, *storage.Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{
		Listen:     "127.0.0.1:0",
		AdminToken: "admin-test",
		StateDir:   dir,
		Nodes:      nodes,
		SourcePath: filepath.Join(dir, "nodes.yaml"),
	}
	if err := cfg.finalize(); err != nil {
		t.Fatalf("配置非法: %v", err)
	}
	st, err := storage.Open(filepath.Join(dir, "farm.db"))
	if err != nil {
		t.Fatalf("打开库失败: %v", err)
	}
	srv, err := New(cfg, st, discardLogger())
	if err != nil {
		t.Fatalf("组装 hub 失败: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = st.Close()
	})
	return srv, ts, st
}

func seedNode(t *testing.T, st *storage.Store, id string, online bool, cpu float64, ram, disk int64) {
	t.Helper()
	seedNodeOS(t, st, id, "linux", online, cpu, ram, disk)
}

func seedNodeOS(t *testing.T, st *storage.Store, id, osName string, online bool, cpu float64, ram, disk int64) {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertNode(ctx, protocol.NodeView{
		NodeID: id, Hostname: id, OS: osName, Arch: "amd64",
		Caps: protocol.BaselineCaps(), AgentVersion: "0.1.3", ProtoVersion: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateMetrics(ctx, id, protocol.Metrics{CPUPct: cpu, RAMAvailM: ram, DiskAvailM: disk}, false); err != nil {
		t.Fatal(err)
	}
	if !online {
		if err := st.SetConn(ctx, id, protocol.Offline); err != nil {
			t.Fatal(err)
		}
	}
}

func api(t *testing.T, ts *httptest.Server, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, ts.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", protocol.BearerPrefix+"admin-test")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func TestJobViewRedacts(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	ctx := context.Background()
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j-redact", TargetNode: "n1", Kind: protocol.KindShell,
		Cmd: "echo token=abcdef1234567890", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE jobs SET output_summary=? WHERE job_id='j-redact'`, "password=hunter2"); err != nil {
		t.Fatal(err)
	}
	code, body := api(t, ts, http.MethodGet, "/v1/jobs/j-redact", nil)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	for _, secret := range []string{"abcdef1234567890", "hunter2"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("job view 泄漏 %q: %s", secret, body)
		}
	}
}

func TestSubmit_PoolSkipsMeteredAndPicksIdle(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "metered", Token: "t1", Pools: []string{"build"}, AllowOverflow: true, MaxSlots: 4, Metered: true},
		NodeConfig{ID: "open", Token: "t2", Pools: []string{"build"}, AllowOverflow: true, MaxSlots: 4},
	)
	seedNode(t, st, "metered", true, 1, 8192, 50000)
	seedNode(t, st, "open", true, 1, 8192, 50000)

	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "client_os": "linux", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusOK {
		t.Fatalf("池派发应成功，实际 %d: %s", code, raw)
	}
	var resp protocol.SubmitResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NodeID != "open" {
		t.Fatalf("应落到 open，实际 %s（计费节点不该被池选中）", resp.NodeID)
	}
}

func TestSubmit_RejectsInvalidPriority(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "echo hi", "priority": 9,
	})
	if code != http.StatusBadRequest {
		t.Fatalf("非法优先级应 400，实际 %d: %s", code, raw)
	}
}

func TestSubmit_PoolPrefersHigherWeightAtSameLoad(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "low", Token: "t1", Pools: []string{"build"}, MaxSlots: 4, Weight: 1},
		NodeConfig{ID: "high", Token: "t2", Pools: []string{"build"}, MaxSlots: 4, Weight: 10},
	)
	seedNode(t, st, "low", true, 1, 8192, 50000)
	seedNode(t, st, "high", true, 1, 8192, 50000)
	ctx := context.Background()
	for _, id := range []string{"low", "high"} {
		if _, err := st.CreateJob(ctx, storage.JobRecord{
			JobID: "run-" + id, TargetNode: id, Kind: protocol.KindShell, Cmd: "busy",
		}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := st.ClaimNext(ctx, id, 1, "lease-"+id); err != nil || !ok {
			t.Fatalf("预置运行任务失败: node=%s ok=%v err=%v", id, ok, err)
		}
	}
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "client_os": "linux", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusOK {
		t.Fatalf("池派发应成功，实际 %d: %s", code, raw)
	}
	var resp protocol.SubmitResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NodeID != "high" {
		t.Fatalf("同负载时应优先高权重设备，实际 %s", resp.NodeID)
	}
}

func TestSubmit_SmallPoolPrefersHighWeightNode(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "slow", Token: "t1", Pools: []string{"build"}, MaxSlots: 4, Weight: 1},
		NodeConfig{ID: "fast", Token: "t2", Pools: []string{"build"}, MaxSlots: 4, Weight: 5},
	)
	seedNode(t, st, "slow", true, 1, 8192, 50000)
	seedNode(t, st, "fast", true, 1, 8192, 50000)

	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "client_os": "linux", "kind": "shell", "cmd": "hostname", "size": "small",
	})
	if code != http.StatusOK {
		t.Fatalf("小任务池派发应成功，实际 %d: %s", code, raw)
	}
	var resp protocol.SubmitResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NodeID != "fast" {
		t.Fatalf("小任务应只挑高权重快节点 fast，实际 %s", resp.NodeID)
	}
}

func TestSubmit_PoolRejectsWhenAllBlocked(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "metered", Token: "t1", Pools: []string{"build"}, AllowOverflow: true, MaxSlots: 4, Metered: true},
	)
	seedNode(t, st, "metered", true, 1, 8192, 50000)
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "client_os": "linux", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusConflict {
		t.Fatalf("全被拦时应 409，实际 %d: %s", code, raw)
	}
	if !strings.Contains(string(raw), "metered") {
		t.Fatalf("拒绝原因应点名 metered，实际 %s", raw)
	}
}

func TestSubmit_PoolOnlySameOS(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "win", Token: "t1", Pools: []string{"build"}, MaxSlots: 2},
		NodeConfig{ID: "linux", Token: "t2", Pools: []string{"build"}, MaxSlots: 2},
	)
	seedNodeOS(t, st, "win", "windows", true, 1, 8192, 50000)
	seedNodeOS(t, st, "linux", "linux", true, 1, 8192, 50000)

	for _, tc := range []struct {
		clientOS string
		want     string
	}{
		{"windows", "win"},
		{"linux", "linux"},
	} {
		code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
			"pool": "build", "client_os": tc.clientOS, "kind": "shell", "cmd": "echo hi",
		})
		if code != http.StatusOK {
			t.Fatalf("client_os=%s 池派发应成功，实际 %d: %s", tc.clientOS, code, raw)
		}
		var resp protocol.SubmitResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.NodeID != tc.want {
			t.Fatalf("client_os=%s 应落到 %s，实际 %s", tc.clientOS, tc.want, resp.NodeID)
		}
	}
}

// 自动派发：pool="*" 跨所有池挑同系统、最闲的设备，跳过计费 / 没进池 / 别的系统。
func TestSubmit_WildcardPoolPicksIdleAcrossPools(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "win-busy", Token: "t1", Pools: []string{"build"}, MaxSlots: 4},
		NodeConfig{ID: "win-idle", Token: "t2", Pools: []string{"ops-only"}, MaxSlots: 4},
		NodeConfig{ID: "win-metered", Token: "t3", Pools: []string{"build"}, MaxSlots: 4, Metered: true},
		NodeConfig{ID: "win-nopool", Token: "t4", MaxSlots: 4},
		NodeConfig{ID: "linux-idle", Token: "t5", Pools: []string{"build"}, MaxSlots: 4},
	)
	for _, id := range []string{"win-busy", "win-idle", "win-metered", "win-nopool"} {
		seedNodeOS(t, st, id, "windows", true, 1, 8192, 50000)
	}
	seedNodeOS(t, st, "linux-idle", "linux", true, 1, 8192, 50000)

	// 给 win-busy 压一个运行中的任务，确保“最闲”会落到 win-idle 而不是它。
	ctx := context.Background()
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "busy", TargetNode: "win-busy", Kind: protocol.KindShell, Cmd: "busy",
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.ClaimNext(ctx, "win-busy", 4, "lease-busy"); err != nil || !ok {
		t.Fatalf("预置运行任务失败: ok=%v err=%v", ok, err)
	}

	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "*", "client_os": "windows", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusOK {
		t.Fatalf("通配池派发应成功，实际 %d: %s", code, raw)
	}
	var resp protocol.SubmitResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NodeID != "win-idle" {
		t.Fatalf("应落到最闲的 win-idle，实际 %s", resp.NodeID)
	}
}

func TestSubmit_WildcardPoolReportsOSReason(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "linux", Token: "t1", Pools: []string{"build"}, MaxSlots: 2})
	seedNodeOS(t, st, "linux", "linux", true, 1, 8192, 50000)
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "*", "client_os": "windows", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusConflict {
		t.Fatalf("没有空闲 Windows 设备时应 409，实际 %d: %s", code, raw)
	}
	if !strings.Contains(string(raw), "当前没有空闲的 Windows 设备") || !strings.Contains(string(raw), ReasonOSMismatch) {
		t.Fatalf("报错应可读并带候选原因，实际 %s", raw)
	}
}

func TestSubmit_PoolRequiresClientOS(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", Pools: []string{"build"}, MaxSlots: 1})
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusBadRequest || !strings.Contains(string(raw), "client_os") {
		t.Fatalf("缺 client_os 应 400 并提示升级，实际 %d: %s", code, raw)
	}
}

func TestSubmit_PoolRejectsDifferentOS(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "linux", Token: "t1", Pools: []string{"build"}, MaxSlots: 1})
	seedNode(t, st, "linux", true, 1, 8192, 50000)
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "client_os": "windows", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusConflict || !strings.Contains(string(raw), "os_mismatch") {
		t.Fatalf("跨系统应 409 且点名 os_mismatch，实际 %d: %s", code, raw)
	}
}

func TestSubmit_DrainRejectsNewJob(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2, AllowedDirs: []string{`D:\farm-work`}},
	)
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	if err := st.SetAdminState(context.Background(), "n1", protocol.AdminDraining); err != nil {
		t.Fatal(err)
	}
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusConflict || !strings.Contains(string(raw), "排水") {
		t.Fatalf("排水节点应拒新任务，实际 %d: %s", code, raw)
	}
}

func TestJobViews_FilterStatusAndGC(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 4})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	for _, id := range []string{"j-done", "j-unknown", "j-queued"} {
		if _, err := st.CreateJob(ctx, storage.JobRecord{
			JobID: id, TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi", TimeoutSec: 300,
		}); err != nil {
			t.Fatal(err)
		}
	}
	rec, _, err := st.ClaimNext(ctx, "n1", 4, "lease-done")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishJob(ctx, "j-done", rec.Attempt, rec.LeaseToken, protocol.Done, 0, protocol.TermNone, "ok", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE jobs SET finished_at=? WHERE job_id='j-done'`,
		time.Now().Add(-10*24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimNext(ctx, "n1", 4, "lease-unknown"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkNodeJobsUnknown(ctx, "n1"); err != nil {
		t.Fatal(err)
	}

	code, raw := api(t, ts, http.MethodGet, "/v1/jobs?status=done", nil)
	if code != http.StatusOK {
		t.Fatalf("列表 status 过滤失败: %d %s", code, raw)
	}
	var views []protocol.JobView
	if err := json.Unmarshal(raw, &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].JobID != "j-done" {
		t.Fatalf("status=done 应只返回 j-done，实际 %s", raw)
	}

	code, raw = api(t, ts, http.MethodGet, "/v1/jobs?status=done,unknown", nil)
	if code != http.StatusOK {
		t.Fatalf("多状态过滤失败: %d %s", code, raw)
	}
	views = nil
	if err := json.Unmarshal(raw, &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 {
		t.Fatalf("status=done,unknown 应返回 2 条，实际 %s", raw)
	}
	for _, v := range views {
		if v.JobID != "j-done" && v.JobID != "j-unknown" {
			t.Fatalf("多状态过滤混入 %s: %s", v.JobID, raw)
		}
	}
	if code, _ = api(t, ts, http.MethodGet, "/v1/jobs?status=done,bogus", nil); code != http.StatusBadRequest {
		t.Fatalf("非法多状态应返回 400，实际 %d", code)
	}

	// dry-run 不删，且不能偷偷清 unknown。
	code, raw = api(t, ts, http.MethodPost, "/v1/jobs/gc", map[string]any{
		"older_than_minutes": 1440, "statuses": []string{"done"}, "dry_run": true,
	})
	if code != http.StatusOK || !strings.Contains(string(raw), `"candidates":1`) {
		t.Fatalf("dry-run 应命中 1 条，实际 %d: %s", code, raw)
	}
	if _, err := st.GetJob(ctx, "j-done"); err != nil {
		t.Fatalf("dry-run 不应删除: %v", err)
	}

	code, raw = api(t, ts, http.MethodPost, "/v1/jobs/gc", map[string]any{
		"older_than_minutes": 1440, "statuses": []string{"unknown"}, "dry_run": false, "confirm": true,
	})
	if code != http.StatusBadRequest {
		t.Fatalf("unknown 必须拒绝 GC，实际 %d: %s", code, raw)
	}

	code, raw = api(t, ts, http.MethodPost, "/v1/jobs/gc", map[string]any{
		"older_than_minutes": 1440, "statuses": []string{"done"}, "dry_run": false, "confirm": true,
	})
	if code != http.StatusOK || !strings.Contains(string(raw), `"deleted":1`) {
		t.Fatalf("确认 GC 应删除 1 条，实际 %d: %s", code, raw)
	}
	if _, err := st.GetJob(ctx, "j-done"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("j-done 应已删除，err=%v", err)
	}
	if _, err := st.GetJob(ctx, "j-queued"); err != nil {
		t.Fatalf("queued 不应被 GC: %v", err)
	}
}

func TestJobGC_RequiresConfirmForRealDelete(t *testing.T) {
	_, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2})
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs/gc", map[string]any{
		"older_than_minutes": 1440, "statuses": []string{"done"}, "dry_run": false,
	})
	if code != http.StatusBadRequest || !strings.Contains(string(raw), "confirm") {
		t.Fatalf("无 confirm 的实际删除应 400，实际 %d: %s", code, raw)
	}
}

func TestJobGC_AllIgnoresAge(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j-recent", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := st.ClaimNext(ctx, "n1", 2, "lease-recent")
	if err != nil || !ok {
		t.Fatalf("领取 j-recent 失败: ok=%v err=%v", ok, err)
	}
	if err := st.FinishJob(ctx, "j-recent", rec.Attempt, rec.LeaseToken, protocol.Done, 0, protocol.TermNone, "ok", ""); err != nil {
		t.Fatal(err)
	}

	code, raw := api(t, ts, http.MethodPost, "/v1/jobs/gc", map[string]any{
		"older_than_minutes": 10080, "statuses": []string{"done"}, "dry_run": true,
	})
	if code != http.StatusOK || !strings.Contains(string(raw), `"candidates":0`) {
		t.Fatalf("7 天窗口不应命中刚结束的任务，实际 %d: %s", code, raw)
	}
	code, raw = api(t, ts, http.MethodPost, "/v1/jobs/gc", map[string]any{
		"all": true, "statuses": []string{"done"}, "dry_run": true,
	})
	if code != http.StatusOK || !strings.Contains(string(raw), `"candidates":1`) {
		t.Fatalf("all=true 应命中刚结束的任务，实际 %d: %s", code, raw)
	}
}

func TestSubmit_RejectsOfflineAndStale(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2})
	seedNode(t, st, "n1", false, 1, 8192, 50000)
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusConflict || !strings.Contains(string(raw), "离线") {
		t.Fatalf("离线节点应 409，实际 %d: %s", code, raw)
	}

	seedNode(t, st, "n1", true, 1, 8192, 50000)
	if _, err := st.DB().Exec(`UPDATE nodes SET last_seen_at=? WHERE node_id='n1'`,
		time.Now().Add(-10*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	code, raw = api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusConflict || !strings.Contains(string(raw), "心跳过期") {
		t.Fatalf("stale 节点应 409，实际 %d: %s", code, raw)
	}
}

func TestSubmit_AllowsNeverConnectedPendingNode(t *testing.T) {
	_, ts, _ := testHub(t, NodeConfig{ID: "pending", Token: "t1", MaxSlots: 2})
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "pending", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusOK {
		t.Fatalf("未接入节点应允许预排，实际 %d: %s", code, raw)
	}
}

func TestSubmit_RequestIDDedup(t *testing.T) {
	_, ts, _ := testHub(t,
		NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2},
	)
	body := map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "echo hi", "request_id": "rid-42",
	}
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", body)
	if code != http.StatusOK {
		t.Fatalf("首次提交失败 %d: %s", code, raw)
	}
	var first protocol.SubmitResponse
	_ = json.Unmarshal(raw, &first)

	code, raw = api(t, ts, http.MethodPost, "/v1/jobs", body)
	if code != http.StatusOK {
		t.Fatalf("重复提交应回原任务，实际 %d: %s", code, raw)
	}
	var second protocol.SubmitResponse
	_ = json.Unmarshal(raw, &second)
	if second.JobID != first.JobID || !second.Deduped {
		t.Fatalf("应命中幂等：first=%s second=%s deduped=%v", first.JobID, second.JobID, second.Deduped)
	}

	// 同一个 request_id 换了命令 → 冲突
	body["cmd"] = "echo different"
	code, _ = api(t, ts, http.MethodPost, "/v1/jobs", body)
	if code != http.StatusConflict {
		t.Fatalf("同键不同命令应 409，实际 %d", code)
	}
}

func TestSubmit_DangerousNeedsConfirmation(t *testing.T) {
	_, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2})
	body := map[string]any{"target_node": "n1", "kind": "shell", "cmd": `Remove-Item -Recurse -Force C:\`}
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", body)
	if code != http.StatusForbidden || !strings.Contains(string(raw), "--yes") {
		t.Fatalf("高危命令应 403，实际 %d: %s", code, raw)
	}
	body["confirm_danger"] = true
	code, raw = api(t, ts, http.MethodPost, "/v1/jobs", body)
	if code != http.StatusOK {
		t.Fatalf("带确认应放行，实际 %d: %s", code, raw)
	}
}

func TestSubmit_UnknownKindRejected(t *testing.T) {
	_, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2})
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "sync", "cmd": "echo hi",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("未知 kind 应 400，实际 %d: %s", code, raw)
	}
}

func TestSubmit_PathOutsideAllowedDirs(t *testing.T) {
	_, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2,
		AllowedDirs: []string{`D:\farm-work`}})
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "get", "remote_path": `C:\Windows\System32\config\SAM`,
	})
	if code != http.StatusForbidden {
		t.Fatalf("越界路径应 403，实际 %d: %s", code, raw)
	}
}

// fakeAgent 造一个不连 WS 的连接对象，够 onResult 回 ack 用。
func fakeAgent(node string) *agentConn {
	return &agentConn{
		nodeID: node,
		send:   make(chan *protocol.Envelope, 16),
		closed: make(chan struct{}),
	}
}

func nextAck(t *testing.T, a *agentConn, wait time.Duration) *protocol.Envelope {
	t.Helper()
	select {
	case env := <-a.send:
		return env
	case <-time.After(wait):
		return nil
	}
}

// undrain 之后队列必须自己动起来。正常派发只由「提交 / 完成 / 重连」触发，
// 排水期间进队的任务没人叫醒 —— 兜底扫描是唯一的触发点。
func TestDispatchAll_PicksQueuedAfterUndrain(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	if err := st.SetAdminState(ctx, "n1", protocol.AdminDraining); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j1", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}
	a := fakeAgent("n1")
	srv.setAgent(a)
	t.Cleanup(func() { srv.dropAgent("n1", a) })

	// 排水期间扫一遍：一个都不许派出
	srv.dispatchAll()
	if env := nextAck(t, a, 150*time.Millisecond); env != nil {
		t.Fatalf("排水期间不该派发，却收到 %s", env.Type)
	}

	// 放行之后扫一遍：必须派出去
	if err := st.SetAdminState(ctx, "n1", protocol.AdminEnabled); err != nil {
		t.Fatal(err)
	}
	srv.dispatchAll()
	env := nextAck(t, a, time.Second)
	if env == nil || env.Type != protocol.TypeJob {
		t.Fatal("undrain 后兜底扫描应把排队的任务派出去")
	}
	j, err := st.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != protocol.Running || j.Attempt != 1 {
		t.Fatalf("任务应被领取，实际 %s attempt=%d", j.Status, j.Attempt)
	}
}

// 中转区写满时，hub 必须把 agent 喊停：不喊停的话 agent 照常报 done，
// 而 hub 上只有半份文件，CLI 下载回来的是坏文件。
func TestFileChunk_QuotaAbortsTransfer(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	b, err := newBlobStore(filepath.Join(t.TempDir(), "blobs"), 1) // 1 MiB
	if err != nil {
		t.Fatal(err)
	}
	srv.blob = b

	a := fakeAgent("n1")
	chunk := bytes.Repeat([]byte("x"), 256<<10)
	send := func() error {
		env, eerr := protocol.NewEnvelope(protocol.TypeFileChunk, protocol.FileChunk{
			JobID: "j1", Seq: 1, Dir: "out", Data: base64.StdEncoding.EncodeToString(chunk),
		})
		if eerr != nil {
			t.Fatal(eerr)
		}
		return srv.onAgentMessage(ctx, a, env)
	}
	for i := 0; i < 4; i++ {
		if err := send(); err != nil {
			t.Fatalf("第 %d 片不该失败: %v", i, err)
		}
	}
	if err := send(); !errors.Is(err, ErrBlobQuota) {
		t.Fatalf("超额分片应报 ErrBlobQuota，实际 %v", err)
	}
	if got := nextAck(t, a, time.Second); got == nil || got.Type != protocol.TypeCancel {
		t.Fatal("配额打满时必须给 agent 发 Cancel")
	}
	if _, err := os.Stat(b.Path("j1")); !os.IsNotExist(err) {
		t.Fatal("半截 blob 必须被删掉")
	}
	if b.used != 0 {
		t.Fatalf("丢半截后水位应归零，实际 %d", b.used)
	}
}

// 老 agent 没声明 cwd.v1 时，带 --cwd 的任务必须在 hub 侧就被挡住，
// 不能派下去让 agent 忽略 cwd 在默认目录里乱跑。
func TestSubmit_MissingCapabilityRejected(t *testing.T) {
	srv, ts, st := testHub(t, NodeConfig{
		ID: "n1", Token: "t1", MaxSlots: 1, AllowedDirs: []string{"/work"},
	})
	ctx := context.Background()
	// 只声明 shell，相当于 0.1.2 的 agent
	if err := st.UpsertNode(ctx, protocol.NodeView{
		NodeID: "n1", Hostname: "n1", Caps: []string{protocol.CapShell},
		AgentVersion: "0.1.2", ProtoVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateMetrics(ctx, "n1", protocol.Metrics{CPUPct: 1, RAMAvailM: 4096, DiskAvailM: 50000}, false); err != nil {
		t.Fatal(err)
	}
	_ = srv

	code, body := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "ls", "cwd": "/work",
	})
	if code != http.StatusConflict {
		t.Fatalf("缺 cwd.v1 应 409，实际 %d: %s", code, body)
	}
	if !strings.Contains(string(body), protocol.CapCwd) {
		t.Fatalf("错误里要说清缺哪个能力: %s", body)
	}

	// 不带 cwd 就放行（老 agent 该干的活照样能干）
	code, body = api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "ls",
	})
	if code != http.StatusOK {
		t.Fatalf("老 agent 纯 shell 应放行，实际 %d: %s", code, body)
	}
}

func TestOnResult_ReplayFixesUnknownThenIdempotent(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)

	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j1", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := st.ClaimNext(ctx, "n1", 1, "lease-A")
	if err != nil || !ok {
		t.Fatalf("领取失败: %v %v", ok, err)
	}
	// 掉线 → unknown
	if _, err := st.MarkNodeJobsUnknown(ctx, "n1"); err != nil {
		t.Fatal(err)
	}

	a := fakeAgent("n1")
	res := protocol.JobResult{
		JobID: "j1", Attempt: rec.Attempt, LeaseToken: rec.LeaseToken,
		Status: protocol.Done, ExitCode: 0,
	}
	if err := srv.onResult(ctx, a, res); err != nil {
		t.Fatalf("重放结果失败: %v", err)
	}
	if ack := nextAck(t, a, time.Second); ack == nil || ack.Type != protocol.TypeAck {
		t.Fatal("unknown 修正后应回 ack，否则 agent 会无限重放")
	}
	j, _ := st.GetJob(ctx, "j1")
	if j.Status != protocol.Done {
		t.Fatalf("状态应修正为 done，实际 %s", j.Status)
	}

	// 再重放一次：幂等 ack，状态不变
	if err := srv.onResult(ctx, a, res); err != nil {
		t.Fatal(err)
	}
	if ack := nextAck(t, a, time.Second); ack == nil {
		t.Fatal("重复结果也应回 ack，避免重放循环")
	}

	// 旧 lease：拒收且不回 ack
	stale := res
	stale.LeaseToken = "lease-old"
	if err := srv.onResult(ctx, a, stale); err != nil {
		t.Fatal(err)
	}
	if ack := nextAck(t, a, 200*time.Millisecond); ack != nil {
		t.Fatal("旧 lease 不该回 ack")
	}
}

func TestResolveJob_OnlyUnknownAndOnlyOnce(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j-u", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimNext(ctx, "n1", 2, "lease-u"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkNodeJobsUnknown(ctx, "n1"); err != nil {
		t.Fatal(err)
	}

	code, raw := api(t, ts, http.MethodPost, "/v1/jobs/j-u/resolve",
		map[string]any{"action": "failed", "note": "现场已核对"})
	if code != http.StatusOK {
		t.Fatalf("unknown 应可人工判定，实际 %d: %s", code, raw)
	}
	j, _ := st.GetJob(ctx, "j-u")
	if j.Status != protocol.Failed || j.TermReason != protocol.TermManual {
		t.Fatalf("应为 failed/manual，实际 %s/%s", j.Status, j.TermReason)
	}

	// 再判一次：已经是终态，必须拒绝
	code, _ = api(t, ts, http.MethodPost, "/v1/jobs/j-u/resolve",
		map[string]any{"action": "done"})
	if code != http.StatusConflict {
		t.Fatalf("重复处置应 409，实际 %d", code)
	}
}

func TestResolveJob_RetryRequeues(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 2})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j-r", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimNext(ctx, "n1", 2, "lease-r"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkNodeJobsUnknown(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	code, raw := api(t, ts, http.MethodPost, "/v1/jobs/j-r/resolve", map[string]any{"action": "retry"})
	if code != http.StatusOK {
		t.Fatalf("retry 应成功，实际 %d: %s", code, raw)
	}
	j, _ := st.GetJob(ctx, "j-r")
	if j.Status != protocol.Queued {
		t.Fatalf("重试后应回 queued，实际 %s", j.Status)
	}
}
