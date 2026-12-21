package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/spengdada/farm/internal/protocol"
)

// TestE2E_FakeAgentRun 把「agent 连接 → 提交 → 派发 → 输出 → 结果」串成一条
// 真实 WS 链路。它不依赖 ssh、真实节点或 /var/lib/farm。
func TestE2E_FakeAgentRun(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/agent/ws"
	hdr := http.Header{"Authorization": []string{protocol.BearerPrefix + "t1"}}
	raw, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("连接 agent WS: %v", err)
	}
	ws := protocol.NewWSConn(raw)
	defer ws.Close()

	hello, _ := protocol.NewEnvelope(protocol.TypeHello, protocol.Hello{
		NodeID: "n1", Version: "0.1.7", ProtocolVersion: 2,
		Specs: protocol.Specs{Hostname: "fake"},
	})
	if err := ws.Write(hello); err != nil {
		t.Fatalf("写 hello: %v", err)
	}
	env, err := ws.Read(5 * time.Second)
	if err != nil || env.Type != protocol.TypeWelcome {
		t.Fatalf("读 welcome: type=%v err=%v", env.Type, err)
	}

	code, rawResp := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"target_node": "n1", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusOK {
		t.Fatalf("提交失败 %d: %s", code, rawResp)
	}
	var sub protocol.SubmitResponse
	if err := json.Unmarshal(rawResp, &sub); err != nil {
		t.Fatal(err)
	}

	env, err = ws.Read(5 * time.Second)
	if err != nil || env.Type != protocol.TypeJob {
		t.Fatalf("读 job: type=%v err=%v", env.Type, err)
	}
	var spec protocol.JobSpec
	if err := env.Decode(&spec); err != nil {
		t.Fatal(err)
	}
	if spec.JobID != sub.JobID {
		t.Fatalf("job_id 不一致: %s vs %s", spec.JobID, sub.JobID)
	}

	out, _ := protocol.NewEnvelope(protocol.TypeOutput, protocol.OutputChunk{
		JobID: spec.JobID, Seq: 1, Stream: "stdout", Data: "hello\n",
	})
	if err := ws.Write(out); err != nil {
		t.Fatalf("写输出: %v", err)
	}
	res, _ := protocol.NewEnvelope(protocol.TypeResult, protocol.JobResult{
		JobID: spec.JobID, Attempt: spec.Attempt, LeaseToken: spec.LeaseToken,
		Status: protocol.Done, ExitCode: 0, Summary: "hello",
	})
	if err := ws.Write(res); err != nil {
		t.Fatalf("写结果: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		j, err := st.GetJob(context.Background(), spec.JobID)
		if err == nil && j.Status == protocol.Done {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("任务未在期限内完成: %s", spec.JobID)
}
