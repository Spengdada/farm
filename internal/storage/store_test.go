package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "farm.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

func strptr(s string) *string { return &s }

// latestSchema 取迁移表里的最高版本，加新迁移时不用回来改测试。
func latestSchema() int { return migrations[len(migrations)-1].version }

func TestMigrate_FreshAndIdempotent(t *testing.T) {
	ctx := context.Background()
	st, path := openTest(t)
	v, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := latestSchema(); v != want {
		t.Fatalf("新库版本应为 %d，实际 %d", want, v)
	}
	_ = st.Close()

	// 二次打开不应重跑迁移
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("二次打开失败: %v", err)
	}
	defer st2.Close()
	if v2, _ := st2.SchemaVersion(ctx); v2 != latestSchema() {
		t.Fatalf("二次打开后版本变了: %d", v2)
	}
}

func TestMigrate_LegacyDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.db")

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range migrations[0].stmts {
		if _, err := raw.Exec(s); err != nil {
			t.Fatalf("建基线失败: %v", err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO nodes (node_id, conn_status) VALUES ('n1','DRAINING')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("老库升级失败: %v", err)
	}
	defer st.Close()

	n, err := st.GetNode(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if n.AdminState != protocol.AdminDraining {
		t.Fatalf("DRAINING 应搬进 admin_state，实际 %q", n.AdminState)
	}
	if n.ConnStatus == protocol.ConnStatus("DRAINING") {
		t.Fatalf("conn_status 不该再有 DRAINING")
	}
	var timeout int
	if err := st.DB().QueryRow(`SELECT timeout_sec FROM jobs LIMIT 1`).Scan(&timeout); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("新列缺失: %v", err)
	}
}

func mustCreateJob(t *testing.T, st *Store, id, node string, timeout int, requestID string) {
	t.Helper()
	if _, err := st.CreateJob(context.Background(), JobRecord{
		JobID: id, TargetNode: node, Kind: protocol.KindShell, Cmd: "echo hi",
		TimeoutSec: timeout, RequestID: requestID,
	}); err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
}

func TestCreateJob_RequestIDDedup(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	mustCreateJob(t, st, "j1", "n1", 300, "rid-1")

	dup, err := st.CreateJob(ctx, JobRecord{
		JobID: "j2", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi", RequestID: "rid-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if dup != "j1" {
		t.Fatalf("重复 request_id 应回原 job，实际 %q", dup)
	}
	if _, err := st.GetJob(ctx, "j2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不应真的插入第二条: %v", err)
	}

	// 空 request_id 不参与去重
	mustCreateJob(t, st, "j3", "n1", 300, "")
	mustCreateJob(t, st, "j4", "n1", 300, "")
}

func TestClaim_HighPriorityFirst(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	if _, err := st.CreateJob(ctx, JobRecord{
		JobID: "low", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "low", Priority: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateJob(ctx, JobRecord{
		JobID: "high", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "high", Priority: 5,
	}); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := st.ClaimNext(ctx, "n1", 1, "lease-priority")
	if err != nil || !ok {
		t.Fatalf("应领取成功: ok=%v err=%v", ok, err)
	}
	if rec.JobID != "high" {
		t.Fatalf("应先领高优先级任务，实际 %s（priority=%d）", rec.JobID, rec.Priority)
	}
	if rec.Priority != 5 {
		t.Fatalf("返回记录应带 priority=5，实际 %d", rec.Priority)
	}
}

func TestClaim_RespectsMaxSlots(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	for i, id := range []string{"j1", "j2", "j3"} {
		if _, err := st.CreateJob(ctx, JobRecord{
			JobID: id, TargetNode: "n1", Kind: protocol.KindShell, Cmd: "x",
			CreatedAt: time.Now().Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	first, ok, err := st.ClaimNext(ctx, "n1", 2, "lease-1")
	if err != nil || !ok {
		t.Fatalf("第一单应领取成功: %v %v", ok, err)
	}
	if first.Attempt != 1 {
		t.Fatalf("attempt 应为 1，实际 %d", first.Attempt)
	}
	if _, ok, err := st.ClaimNext(ctx, "n1", 2, "lease-2"); err != nil || !ok {
		t.Fatalf("第二单应领取成功: %v %v", ok, err)
	}
	if _, ok, err := st.ClaimNext(ctx, "n1", 2, "lease-3"); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("第三单应报 ErrNoSlot，实际 ok=%v err=%v", ok, err)
	}
}

func TestClaim_SurvivesRestart(t *testing.T) {
	ctx := context.Background()
	st, path := openTest(t)
	mustCreateJob(t, st, "j1", "n1", 300, "rid-x")
	if _, ok, err := st.ClaimNext(ctx, "n1", 1, "lease-1"); err != nil || !ok {
		t.Fatalf("领取失败: %v %v", ok, err)
	}
	_ = st.Close()

	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	// 重启后槽位应该仍被占用（真相在库里，不在内存）
	if _, ok, err := st2.ClaimNext(ctx, "n1", 1, "lease-2"); !errors.Is(err, ErrNoSlot) {
		t.Fatalf("重启后仍应无空槽，实际 ok=%v err=%v", ok, err)
	}
}

func TestFinish_UnknownToTerminalAndStaleLease(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	mustCreateJob(t, st, "j1", "n1", 300, "rid-y")
	rec, _, err := st.ClaimNext(ctx, "n1", 1, "lease-1")
	if err != nil {
		t.Fatal(err)
	}
	// 掉线 → unknown
	if _, err := st.MarkNodeJobsUnknown(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	// 重放真实结果：允许 unknown → done
	if err := st.FinishJob(ctx, "j1", rec.Attempt, rec.LeaseToken, protocol.Done, 0,
		protocol.TermNone, "ok", "/tmp/log"); err != nil {
		t.Fatalf("unknown 应可修正为终态: %v", err)
	}
	j, _ := st.GetJob(ctx, "j1")
	if j.Status != protocol.Done {
		t.Fatalf("状态应为 done，实际 %s", j.Status)
	}
	// 旧 lease 再报一次：拒收
	if err := st.FinishJob(ctx, "j1", rec.Attempt, "lease-old", protocol.Failed, 1,
		protocol.TermExitNonzero, "x", ""); !errors.Is(err, ErrLeaseRejected) {
		t.Fatalf("旧 lease 应拒收，实际 %v", err)
	}
}

func TestFinishJob_RedactsSummary(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	mustCreateJob(t, st, "j1", "n1", 300, "rid-redact")
	rec, _, err := st.ClaimNext(ctx, "n1", 1, "lease-redact")
	if err != nil {
		t.Fatal(err)
	}
	summary := "Authorization: Bearer deadbeefcafebabe\npassword=hunter2\n-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----"
	if err := st.FinishJob(ctx, "j1", rec.Attempt, rec.LeaseToken, protocol.Done, 0,
		protocol.TermNone, summary, "/tmp/log"); err != nil {
		t.Fatal(err)
	}
	j, err := st.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"deadbeefcafebabe", "hunter2", "MIIEow"} {
		if strings.Contains(j.Summary, secret) {
			t.Fatalf("output_summary 泄漏 %q: %s", secret, j.Summary)
		}
	}

	st.Audit(ctx, "cli", "n1", "submit", "token=abcdef1234567890", "ok")
	var target string
	if err := st.DB().QueryRow(`SELECT command_or_path FROM audit_logs WHERE action='submit' ORDER BY id DESC LIMIT 1`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(target, "abcdef1234567890") {
		t.Fatalf("audit_logs 泄漏 token: %s", target)
	}
}

func TestSweepStaleRunning(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	mustCreateJob(t, st, "j1", "n1", 1, "rid-z")
	if _, _, err := st.ClaimNext(ctx, "n1", 1, "lease-1"); err != nil {
		t.Fatal(err)
	}
	// 把 updated_at 拨到过去，模拟执行超时后仍挂 running
	if _, err := st.DB().Exec(`UPDATE jobs SET updated_at=? WHERE job_id='j1'`,
		time.Now().Add(-10*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	ids, err := st.SweepStaleRunning(ctx, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "j1" {
		t.Fatalf("应清扫 j1，实际 %v", ids)
	}
	j, _ := st.GetJob(ctx, "j1")
	if j.Status != protocol.Unknown || j.TermReason != protocol.TermAgentLost {
		t.Fatalf("应为 unknown/agent_lost，实际 %s/%s", j.Status, j.TermReason)
	}
}

// 人工处置 unknown 不能改写耗时：finished_at 在第一次进终态时就冻结。
func TestResolve_KeepsFinishedAt(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	mustCreateJob(t, st, "j1", "n1", 300, "")
	rec, ok, err := st.ClaimNext(ctx, "n1", 1, "lease-1")
	if err != nil || !ok {
		t.Fatalf("领取失败: ok=%v err=%v", ok, err)
	}
	ids, err := st.MarkNodeJobsUnknown(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "j1" {
		t.Fatalf("受影响的应只有 j1，实际 %v", ids)
	}
	before, err := st.GetJob(ctx, rec.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if before.FinishedAt.IsZero() {
		t.Fatal("标 unknown 时必须冻结 finished_at")
	}

	time.Sleep(20 * time.Millisecond)
	if err := st.ResolveJob(ctx, "j1", protocol.Done, "人工确认已生效"); err != nil {
		t.Fatalf("处置失败: %v", err)
	}
	after, err := st.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != protocol.Done || after.TermReason != protocol.TermManual {
		t.Fatalf("应为 done/manual，实际 %s/%s", after.Status, after.TermReason)
	}
	if !after.FinishedAt.Equal(before.FinishedAt) {
		t.Fatalf("处置改写了结束时刻: %v → %v", before.FinishedAt, after.FinishedAt)
	}

	// retry 重新入队要清掉结束时刻，否则第二条命一出生就带着上一次的耗时。
	mustCreateJob(t, st, "j2", "n1", 300, "")
	if _, ok, err := st.ClaimNext(ctx, "n1", 1, "lease-2"); err != nil || !ok {
		t.Fatalf("领取 j2 失败: ok=%v err=%v", ok, err)
	}
	if _, err := st.MarkNodeJobsUnknown(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	if err := st.RequeueUnknown(ctx, "j2", "重试一次"); err != nil {
		t.Fatalf("重试失败: %v", err)
	}
	j2, err := st.GetJob(ctx, "j2")
	if err != nil {
		t.Fatal(err)
	}
	if j2.Status != protocol.Queued || !j2.FinishedAt.IsZero() {
		t.Fatalf("重试后应为 queued 且无结束时刻，实际 %s %v", j2.Status, j2.FinishedAt)
	}
}

func TestAdminState_IndependentOfHeartbeat(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	if err := st.UpsertNode(ctx, NodeView{NodeID: "n1", Hostname: "h"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAdminState(ctx, "n1", protocol.AdminDraining); err != nil {
		t.Fatal(err)
	}
	// 心跳只写指标
	if err := st.UpdateMetrics(ctx, "n1", Metrics{CPUPct: 5, RAMAvailM: 100}, false); err != nil {
		t.Fatal(err)
	}
	n, err := st.GetNode(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if n.AdminState != protocol.AdminDraining {
		t.Fatalf("心跳不得覆盖 admin_state，实际 %q", n.AdminState)
	}
	if n.ConnStatus != protocol.Online {
		t.Fatalf("连接状态应为 ONLINE，实际 %q", n.ConnStatus)
	}
}

func TestSweepQueued_ExpiresOldKeepsFreshAndRunning(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	mustCreateJob(t, st, "running", "n1", 300, "")
	if _, ok, err := st.ClaimNext(ctx, "n1", 1, "lease-run"); err != nil || !ok {
		t.Fatalf("领取 running 失败: ok=%v err=%v", ok, err)
	}
	mustCreateJob(t, st, "old", "n1", 300, "")
	mustCreateJob(t, st, "fresh", "n1", 300, "")

	oldTS := time.Now().Add(-31 * time.Minute).UnixMilli()
	if _, err := st.DB().Exec(`UPDATE jobs SET updated_at=? WHERE job_id IN ('old','running')`, oldTS); err != nil {
		t.Fatal(err)
	}

	ids, err := st.SweepQueued(ctx, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "old" {
		t.Fatalf("只应收割 old，实际 %v", ids)
	}
	old, err := st.GetJob(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != protocol.Failed || old.TermReason != protocol.TermQueueTimeout || old.FinishedAt.IsZero() {
		t.Fatalf("old 应为 failed/queue_timeout 且有结束时刻，实际 %s/%s/%v", old.Status, old.TermReason, old.FinishedAt)
	}
	fresh, err := st.GetJob(ctx, "fresh")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Status != protocol.Queued {
		t.Fatalf("fresh 不应被收割，实际 %s", fresh.Status)
	}
	running, err := st.GetJob(ctx, "running")
	if err != nil {
		t.Fatal(err)
	}
	if running.Status != protocol.Running {
		t.Fatalf("running 不应被收割，实际 %s", running.Status)
	}
}

func TestSweepQueued_RequeuedUsesUpdatedAt(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	mustCreateJob(t, st, "j1", "n1", 300, "")
	if _, ok, err := st.ClaimNext(ctx, "n1", 1, "lease-1"); err != nil || !ok {
		t.Fatalf("领取失败: ok=%v err=%v", ok, err)
	}
	if _, err := st.MarkNodeJobsUnknown(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	if err := st.RequeueUnknown(ctx, "j1", "重试"); err != nil {
		t.Fatal(err)
	}

	// 刚重试的任务不能因为 created_at 旧就被立刻收割。
	if ids, err := st.SweepQueued(ctx, 30*time.Minute); err != nil || len(ids) != 0 {
		t.Fatalf("刚重试不应被收割: ids=%v err=%v", ids, err)
	}
	if _, err := st.DB().Exec(`UPDATE jobs SET updated_at=? WHERE job_id='j1'`,
		time.Now().Add(-31*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if ids, err := st.SweepQueued(ctx, 30*time.Minute); err != nil || len(ids) != 1 || ids[0] != "j1" {
		t.Fatalf("超时重试任务应被收割: ids=%v err=%v", ids, err)
	}
}

func TestListAuditFilterAndPrune(t *testing.T) {
	st, _ := openTest(t)
	ctx := context.Background()
	st.Audit(ctx, "cli", "n1", "submit", "cmd-a", "ok")
	st.Audit(ctx, "cli", "n2", "submit", "cmd-b", "ok")
	st.Audit(ctx, "admin", "", "job_gc", "older=168h", "ok")

	rows, err := st.ListAudit(ctx, AuditFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("想要 3 条，得到 %d", len(rows))
	}
	if rows[0].Action != "job_gc" {
		t.Fatalf("应按 id 倒序，首条是 %q", rows[0].Action)
	}

	rows, err = st.ListAudit(ctx, AuditFilter{NodeID: "n1", Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].Target != "cmd-a" {
		t.Fatalf("按节点过滤失败: %v %+v", err, rows)
	}

	if _, err := st.DB().ExecContext(ctx, `UPDATE audit_logs SET created_at=? WHERE action='job_gc'`,
		time.Now().Add(-48*time.Hour).UnixMilli()); err != nil {
		t.Fatalf("改时间失败: %v", err)
	}
	n, err := st.PruneAudit(ctx, time.Now().Add(-24*time.Hour), 100)
	if err != nil || n != 1 {
		t.Fatalf("PruneAudit 想删 1 条，得到 %d, err=%v", n, err)
	}
	left, err := st.CountAudit(ctx)
	if err != nil || left != 2 {
		t.Fatalf("清理后应剩 2 条，得到 %d, err=%v", left, err)
	}

	// 游标翻页：before 取上一页最后一条 id。
	page, err := st.ListAudit(ctx, AuditFilter{Limit: 1})
	if err != nil || len(page) != 1 {
		t.Fatalf("第一页: %v %+v", err, page)
	}
	next, err := st.ListAudit(ctx, AuditFilter{Limit: 10, BeforeID: page[0].ID})
	if err != nil || len(next) != 1 {
		t.Fatalf("第二页: %v %+v", err, next)
	}
}

func TestMarkAllNodesOfflineOnHubStart(t *testing.T) {
	ctx := context.Background()
	st, _ := openTest(t)
	for _, id := range []string{"n1", "n2"} {
		if err := st.UpsertNode(ctx, protocol.NodeView{NodeID: id, Hostname: id, OS: "linux"}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.MarkAllNodesOffline(ctx)
	if err != nil || n != 2 {
		t.Fatalf("应把 2 台在线节点标离线，实际 n=%d err=%v", n, err)
	}
	nodes, err := st.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range nodes {
		if v.ConnStatus != protocol.Offline {
			t.Fatalf("节点 %s 应为 OFFLINE，实际 %s", v.NodeID, v.ConnStatus)
		}
	}
	if n, _ := st.MarkAllNodesOffline(ctx); n != 0 {
		t.Fatalf("幂等重复调用不应再改行，实际 %d", n)
	}
}
