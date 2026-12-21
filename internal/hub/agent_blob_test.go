package hub

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func putAgentBlob(t *testing.T, url, node, token string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("造请求失败: %v", err)
	}
	req.Header.Set("Authorization", protocol.BearerPrefix+token)
	req.Header.Set("X-Farm-Node", node)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	return resp
}

func TestAgentBlobPutAuthAndWrite(t *testing.T) {
	srv, ts, st := testHub(t, NodeConfig{ID: "n1", Token: "tok1", MaxSlots: 1, AllowedDirs: []string{"/tmp"}})
	ctx := context.Background()
	jobID := "20261129-150000-0123456789abcdef"
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: jobID, TargetNode: "n1", Kind: protocol.KindGet, RemotePath: "/tmp/x",
		Status: protocol.Queued, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	url := ts.URL + "/v1/agent/blob/" + jobID

	// 令牌错 → 401
	resp := putAgentBlob(t, url, "n1", "wrong", []byte("x"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("坏令牌应 401，得到 %d", resp.StatusCode)
	}

	// 令牌对但节点不在线 → 409
	resp = putAgentBlob(t, url, "n1", "tok1", []byte("x"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("离线节点应 409，得到 %d", resp.StatusCode)
	}

	// 上线后写入成功，字节落盘
	srv.mu.Lock()
	srv.agents["n1"] = &agentConn{}
	srv.mu.Unlock()
	payload := bytes.Repeat([]byte("hello-http-blob\n"), 1024)
	resp = putAgentBlob(t, url, "n1", "tok1", payload)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("上传应 200，得到 %d", resp.StatusCode)
	}
	f, err := os.Open(srv.blob.Path(jobID))
	if err != nil {
		t.Fatalf("打开落盘文件失败: %v", err)
	}
	defer f.Close()
	got, _ := io.ReadAll(f)
	if !bytes.Equal(got, payload) {
		t.Fatalf("落盘内容不一致：%d vs %d", len(got), len(payload))
	}

	// 普通 shell 任务不能借这个端点写 blob
	if _, err := st.CreateJob(ctx, storage.JobRecord{
		JobID: "20261129-150001-0123456789abcdef", TargetNode: "n1", Kind: protocol.KindShell,
		Status: protocol.Queued, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	resp = putAgentBlob(t, ts.URL+"/v1/agent/blob/20261129-150001-0123456789abcdef", "n1", "tok1", []byte("x"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("shell 任务应 404，得到 %d", resp.StatusCode)
	}
}
