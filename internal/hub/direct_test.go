package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func seedNodeWithCaps(t *testing.T, st *storage.Store, id string, caps []string) {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertNode(ctx, protocol.NodeView{
		NodeID: id, Hostname: id, OS: "linux", Arch: "amd64",
		Caps: caps, AgentVersion: "1.0.1", ProtoVersion: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateMetrics(ctx, id, protocol.Metrics{CPUPct: 1, RAMAvailM: 8192, DiskAvailM: 50000}, true); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitDirectStructuredValidation(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1, AllowedDirs: []string{"/work"}},
		NodeConfig{ID: "old", Token: "t2", MaxSlots: 1, AllowedDirs: []string{"/work"}},
	)
	caps := append(protocol.BaselineCaps(), protocol.CapDirect)
	seedNodeWithCaps(t, st, "n1", caps)
	seedNodeWithCaps(t, st, "old", protocol.BaselineCaps())

	fp := strings.Repeat("AA", 32)
	url := "https://10.144.0.10:4443/d/supersecrettoken123/x.bin"
	validDirect := map[string]any{
		"op": "fetch", "url": url, "tls_fingerprint": fp, "sha256": strings.Repeat("bb", 32), "size": 3,
	}
	post := func(body map[string]any) (int, []byte) {
		return api(t, ts, http.MethodPost, "/v1/jobs", body)
	}

	// 合法 direct 任务：200 且结构化参数完整落库
	code, raw := post(map[string]any{
		"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin", "direct": validDirect,
	})
	if code != http.StatusOK {
		t.Fatalf("合法 direct 任务应 200，实际 %d: %s", code, raw)
	}
	var resp protocol.SubmitResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	job, err := st.GetJob(context.Background(), resp.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Direct == nil || job.Direct.Op != protocol.DirectFetch || job.Direct.URL != url ||
		job.Direct.TLSFingerprint != fp || job.Direct.Size != 3 {
		t.Fatalf("direct 参数没有完整落库: %+v", job.Direct)
	}
	if job.Cmd != "" {
		t.Fatalf("direct 任务不应把任何内容塞进 cmd: %q", job.Cmd)
	}

	// 审计不得记录含一次性令牌的 URL
	rows, err := st.ListAudit(context.Background(), storage.AuditFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.Contains(r.Target, "supersecrettoken123") {
			t.Fatalf("审计泄露了 direct URL 令牌: %+v", r)
		}
	}

	// stat 操作合法（不需要 URL / 指纹）
	if code, raw := post(map[string]any{
		"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin",
		"direct": map[string]any{"op": "stat"},
	}); code != http.StatusOK {
		t.Fatalf("direct stat 应 200，实际 %d: %s", code, raw)
	}

	bad := []struct {
		name string
		body map[string]any
		want int
	}{
		{"缺 direct 参数", map[string]any{"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin"}, http.StatusBadRequest},
		{"未知 op", map[string]any{"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin", "direct": map[string]any{"op": "delete"}}, http.StatusBadRequest},
		{"明文 http", map[string]any{"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin", "direct": map[string]any{"op": "fetch", "url": "http://10.144.0.10/x", "tls_fingerprint": fp}}, http.StatusBadRequest},
		{"缺 TLS 指纹", map[string]any{"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin", "direct": map[string]any{"op": "fetch", "url": url}}, http.StatusBadRequest},
		{"非法指纹", map[string]any{"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin", "direct": map[string]any{"op": "fetch", "url": url, "tls_fingerprint": "AA:BB"}}, http.StatusBadRequest},
		{"白名单外路径", map[string]any{"target_node": "n1", "kind": "direct", "remote_path": "/etc/passwd", "direct": validDirect}, http.StatusForbidden},
		{"stat 带 url", map[string]any{"target_node": "n1", "kind": "direct", "remote_path": "/work/out.bin", "direct": map[string]any{"op": "stat", "url": url}}, http.StatusBadRequest},
		{"非 direct 带 direct 参数", map[string]any{"target_node": "n1", "kind": "shell", "cmd": "echo hi", "direct": validDirect}, http.StatusBadRequest},
		{"老 agent 不支持 direct", map[string]any{"target_node": "old", "kind": "direct", "remote_path": "/work/out.bin", "direct": validDirect}, http.StatusConflict},
	}
	for _, c := range bad {
		if code, raw := post(c.body); code != c.want {
			t.Fatalf("%s: 应 %d，实际 %d: %s", c.name, c.want, code, raw)
		}
	}
}
