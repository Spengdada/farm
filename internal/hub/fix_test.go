package hub

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

// 路径参数是外部输入，%2F 会被反解码成 /。blob 端点必须自己挡，别指望调用方规矩。
func TestBlobEndpoints_RejectTraversalJobID(t *testing.T) {
	_, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})

	for _, path := range []string{
		"/v1/blob/..%2F..%2Fetc%2Fpasswd",
		"/v1/blob/a%2Fb",
	} {
		code, body := api(t, ts, http.MethodPost, path, strings.NewReader("x"))
		if code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d: %s", path, code, body)
		}
		code, body = api(t, ts, http.MethodGet, path, nil)
		if code != http.StatusBadRequest {
			t.Fatalf("%s GET 应 400，实际 %d: %s", path, code, body)
		}
	}
	// 任务日志是只读端点，GET 必须同样挡住
	if code, body := api(t, ts, http.MethodGet, "/v1/jobs/..%2F..%2Fetc%2Fpasswd/log", nil); code != http.StatusBadRequest {
		t.Fatalf("日志端点应 400，实际 %d: %s", code, body)
	}
}

// 撤销一条还没派发的任务，现在必须真的能撤销（旧实现走 FinishJob，永远 409）。
func TestCancel_QueuedJobIsCancelled(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	ctx := context.Background()
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "j1", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}

	code, body := api(t, ts, http.MethodPost, "/v1/jobs/j1/cancel", nil)
	if code != http.StatusOK {
		t.Fatalf("撤销排队任务应 200，实际 %d: %s", code, body)
	}
	j, err := st.GetJob(ctx, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != protocol.Failed || j.TermReason != protocol.TermCancelled {
		t.Fatalf("应为 failed/cancelled，实际 %s/%s", j.Status, j.TermReason)
	}
	if j.FinishedAt.IsZero() {
		t.Fatal("撤销也要冻结 finished_at")
	}

	// 再撤一次：已是终态，409
	if code, _ := api(t, ts, http.MethodPost, "/v1/jobs/j1/cancel", nil); code != http.StatusConflict {
		t.Fatalf("重复撤销应 409，实际 %d", code)
	}
}

// 没有源文件的 put 任务不许占着队头饿死同节点其他任务。
func TestDispatch_PutWithoutBlobDoesNotStarveQueue(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	a := fakeAgent("n1")
	srv.setAgent(a)
	t.Cleanup(func() { srv.dropAgent("n1", a) })

	// 先来一条 put（源文件永远不来），再来一条普通 shell
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "put1", TargetNode: "n1", Kind: protocol.KindPut,
		RemotePath: "/work/a.txt", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "sh1", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo hi", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}

	srv.dispatch("n1") // 这一趟把无源 put 退到队尾
	srv.dispatch("n1") // 下一趟才轮到后面的任务
	// put1 被退回队尾，sh1 应该先被派出去
	env := nextAck(t, a, time.Second)
	if env == nil || env.Type != protocol.TypeJob {
		t.Fatal("后一条任务应被派发，否则队列被无源任务堵死")
	}
	var spec protocol.JobSpec
	if err := env.Decode(&spec); err != nil {
		t.Fatal(err)
	}
	if spec.JobID != "sh1" {
		t.Fatalf("应派 sh1，实际 %s", spec.JobID)
	}
	if j, _ := st.GetJob(ctx, "put1"); j.Status != protocol.Queued {
		t.Fatalf("put1 应回到队列，实际 %s", j.Status)
	}
}

// 等太久就是上传方已经放弃：判失败，给出明确原因，别永远等。
func TestDispatch_PutWithoutBlobFailsAfterLimit(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	ctx := context.Background()
	seedNode(t, st, "n1", true, 1, 8192, 50000)
	a := fakeAgent("n1")
	srv.setAgent(a)
	t.Cleanup(func() { srv.dropAgent("n1", a) })

	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "put2", TargetNode: "n1", Kind: protocol.KindPut,
		RemotePath: "/work/b.txt", TimeoutSec: 300,
	}); err != nil {
		t.Fatal(err)
	}
	// 把创建时间拨到两小时前
	if _, err := st.DB().Exec(`UPDATE jobs SET created_at=? WHERE job_id='put2'`,
		time.Now().Add(-2*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}

	srv.dispatch("n1")
	j, err := st.GetJob(ctx, "put2")
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != protocol.Failed || j.TermReason != protocol.TermNoData {
		t.Fatalf("应为 failed/no_data，实际 %s/%s", j.Status, j.TermReason)
	}
}

// Save 必须把 limits 写回：漏了它，每次 node set 都会把容量水位重置成默认值。
func TestConfigSave_KeepsLimits(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过落盘用例")
	}
	dir := t.TempDir()
	path := dir + "/nodes.yaml"
	cfg := &Config{
		Listen:     "127.0.0.1:0",
		AdminToken: "a",
		StateDir:   dir,
		SourcePath: path,
		Nodes:      []NodeConfig{{ID: "n1", Token: "t1", MaxSlots: 1}},
		Limits: Limits{
			BlobsMaxMB: 1234, OutputMaxMB: 4321, JobOutputMaxMB: 7, MinFreeDiskMB: 99,
			BlobKeepHours: 5, OutputKeepDays: 6,
		},
	}
	if err := cfg.finalize(); err != nil {
		t.Fatalf("配置非法: %v", err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("写回失败: %v", err)
	}
	back, err := Load(path)
	if err != nil {
		t.Fatalf("重读失败: %v", err)
	}
	if back.Limits.BlobsMaxMB != 1234 || back.Limits.JobOutputMaxMB != 7 || back.Limits.MinFreeDiskMB != 99 {
		t.Fatalf("limits 没保住: %+v", back.Limits)
	}
}
