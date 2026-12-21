package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func TestDispatchOffDrainsThenCloses(t *testing.T) {
	srv, ts, st := testHub(t,
		NodeConfig{ID: "n1", Token: "t1", Pools: []string{"build"}, MaxSlots: 2, Weight: 1},
	)
	seedNode(t, st, "n1", true, 1, 4096, 4096)
	ctx := context.Background()

	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "pool-1", TargetNode: "n1", Pool: "build", Kind: protocol.KindShell,
		Cmd: "echo hi", TimeoutSec: 300, Status: protocol.Queued,
	}); err != nil {
		t.Fatal(err)
	}

	code, body := api(t, ts, http.MethodPost, "/v1/dispatch", map[string]string{"action": "off"})
	if code != http.StatusOK {
		t.Fatalf("off: %d %s", code, body)
	}
	var got DispatchStatus
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != DispatchDraining || got.Queued != 1 {
		t.Fatalf("off 应先 draining，实际 %+v", got)
	}

	// draining 期间新的池任务必须被拒；定点任务不走这条判断。
	code, _ = api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "client_os": "linux", "kind": "shell", "cmd": "echo new",
	})
	if code != http.StatusConflict {
		t.Fatalf("draining 应拒绝新池任务，实际 %d", code)
	}

	// 模拟存量任务结束，再跑一次收尾判断，应自动转 off。
	if _, err := st.DB().Exec(`UPDATE jobs SET status='done' WHERE job_id='pool-1'`); err != nil {
		t.Fatal(err)
	}
	srv.maybeFinishDrain(ctx)
	if srv.config().DispatchState != DispatchOff {
		t.Fatalf("存量归零后应 off，实际 %s", srv.config().DispatchState)
	}
	code, body = api(t, ts, http.MethodGet, "/v1/dispatch", nil)
	if code != http.StatusOK {
		t.Fatalf("get: %d %s", code, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != DispatchOff || got.Queued != 0 || got.Running != 0 {
		t.Fatalf("最终状态不对: %+v", got)
	}

	// 再开必须立即 on。
	code, body = api(t, ts, http.MethodPost, "/v1/dispatch", map[string]string{"action": "on"})
	if code != http.StatusOK {
		t.Fatalf("on: %d %s", code, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.State != DispatchOn {
		t.Fatalf("on 后应 on，实际 %+v", got)
	}
}
