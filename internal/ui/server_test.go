package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/cli"
	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
)

func newTestServer(c *cli.Client) *server {
	s := &server{}
	s.client.Store(c)
	return s
}

// fakeHub 把最近一次审计查询和节点 PATCH 请求记下来，供断言转发参数用。
var (
	fakeAuditQuery atomic.Value // url.Values
	fakeNodePatch  atomic.Value // map[string]any
	fakeGCBody     atomic.Value // map[string]any
)

func fakeHub(t *testing.T, jobs []protocol.JobView) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		filtered := jobs
		if stq := r.URL.Query().Get("status"); stq != "" {
			allowed := map[string]bool{}
			for _, s := range strings.Split(stq, ",") {
				allowed[strings.TrimSpace(s)] = true
			}
			filtered = nil
			for _, j := range jobs {
				if allowed[string(j.Status)] {
					filtered = append(filtered, j)
				}
			}
		}
		limit := len(filtered)
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n < limit {
				limit = n
			}
		}
		offset := 0
		if v := r.URL.Query().Get("offset"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				offset = n
			}
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(len(filtered)))
		end := offset + limit
		if offset > len(filtered) {
			offset = len(filtered)
		}
		if end > len(filtered) {
			end = len(filtered)
		}
		_ = json.NewEncoder(w).Encode(filtered[offset:end])
	})
	mux.HandleFunc("/v1/jobs/gc", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		fakeGCBody.Store(body)
		dry, _ := body["dry_run"].(bool)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": 7, "deleted": map[bool]int{true: 0, false: 7}[dry], "dry_run": dry,
		})
	})
	mux.HandleFunc("/v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hub": "10.144.0.1:8710", "uptime_sec": 11500, "goroutines": 42,
			"nodes_total": 12, "nodes_online": 10,
			"jobs":       map[string]int{"done": 12, "failed": 2, "unknown": 1},
			"audit_rows": 99, "db_size_bytes": 1048576, "disk_free_mb": 20480,
		})
	})
	mux.HandleFunc("/v1/audit", func(w http.ResponseWriter, r *http.Request) {
		fakeAuditQuery.Store(r.URL.Query())
		_ = json.NewEncoder(w).Encode(map[string]any{
			"rows": []map[string]any{{
				"id": 7, "caller": "cli", "node_id": "n1", "action": "submit",
				"target": "Authorization: Bearer deadbeefcafebabe", "status": "ok",
				"at": time.Now(),
			}},
			"next_before": 7,
		})
	})
	mux.HandleFunc("/v1/nodes/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		fakeNodePatch.Store(body)
		_ = json.NewEncoder(w).Encode(map[string]any{"node": map[string]any{"id": "n1"}})
	})
	mux.HandleFunc("/v1/jobs/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			_, _ = w.Write([]byte("Authorization: Bearer deadbeefcafebabe\npassword=hunter2\n"))
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.JobView{
			JobID: "j1", TargetNode: "n1", Kind: protocol.KindShell,
			Cmd: "echo token=abcdef1234567890", Summary: "password=hunter2",
			Status: protocol.Done, CreatedAt: time.Now(),
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func newFakeClient(t *testing.T, ts *httptest.Server) *cli.Client {
	t.Helper()
	c, err := cli.NewClient(cli.Config{Hub: ts.URL, Token: "admin-test", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestHandleJobsPagination(t *testing.T) {
	jobs := make([]protocol.JobView, 120)
	now := time.Now()
	for i := range jobs {
		jobs[i] = protocol.JobView{
			JobID: "j" + strconv.Itoa(i), TargetNode: "n1", Kind: protocol.KindShell,
			Status: protocol.Done, CreatedAt: now.Add(-time.Duration(i) * time.Minute),
		}
	}
	ts := fakeHub(t, jobs)
	s := newTestServer(newFakeClient(t, ts))

	get := func(page int) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/jobs?limit=50&page="+strconv.Itoa(page), nil)
		rec := httptest.NewRecorder()
		s.handleJobs(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d -> %d: %s", page, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	first := get(1)
	if n := len(first["items"].([]any)); n != 50 {
		t.Fatalf("第 1 页应为 50 条，实际 %d", n)
	}
	if first["has_more"] != true {
		t.Fatal("第 1 页应还有下一页")
	}

	last := get(3)
	if n := len(last["items"].([]any)); n != 20 {
		t.Fatalf("第 3 页应为 20 条，实际 %d", n)
	}
	if last["has_more"] != false {
		t.Fatal("第 3 页不应还有下一页")
	}
}

func TestHandleJobsKeywordAndTimeFilter(t *testing.T) {
	now := time.Now()
	jobs := []protocol.JobView{
		{JobID: "j-alpha", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo alpha", Status: protocol.Done, CreatedAt: now.Add(-time.Hour)},
		{JobID: "j-beta", TargetNode: "n1", Kind: protocol.KindShell, Cmd: "echo beta", Status: protocol.Done, CreatedAt: now.Add(-10 * 24 * time.Hour)},
		{JobID: "j-gamma", TargetNode: "n2", Kind: protocol.KindShell, Cmd: "systemctl restart nginx", Status: protocol.Failed, CreatedAt: now.Add(-2 * time.Minute)},
	}
	ts := fakeHub(t, jobs)
	s := newTestServer(newFakeClient(t, ts))

	get := func(query string) (int, int, string) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/jobs?"+query, nil)
		rec := httptest.NewRecorder()
		s.handleJobs(rec, req)
		var out struct {
			Items []protocol.JobView `json:"items"`
			Total int                `json:"total"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Total, rec.Body.String()
	}

	code, total, body := get("q=alpha&limit=50&page=1")
	if code != http.StatusOK || total != 1 {
		t.Fatalf("关键词过滤应命中 1 条，实际 %d/%d: %s", code, total, body)
	}
	code, total, body = get("q=NGINX&limit=50&page=1")
	if code != http.StatusOK || total != 1 {
		t.Fatalf("关键词应大小写不敏感，实际 %d/%d: %s", code, total, body)
	}
	since := url.QueryEscape(now.Add(-24 * time.Hour).Format(time.RFC3339))
	code, total, body = get("since=" + since + "&limit=50&page=1")
	if code != http.StatusOK || total != 2 {
		t.Fatalf("时间过滤应命中 2 条，实际 %d/%d: %s", code, total, body)
	}
	code, _, body = get("since=not-a-time")
	if code != http.StatusBadRequest {
		t.Fatalf("非法时间应 400，实际 %d: %s", code, body)
	}
}

func TestHandleJobResolve(t *testing.T) {
	ts := fakeHub(t, nil)
	s := newTestServer(newFakeClient(t, ts))

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/job/resolve",
		strings.NewReader(`{"id":"j1","action":"failed","note":"现场确认进程已死"}`))
	rec := httptest.NewRecorder()
	s.handleJobResolve(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/job/resolve",
		strings.NewReader(`{"id":"j1","action":"bogus"}`))
	rec = httptest.NewRecorder()
	s.handleJobResolve(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法动作应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleJobsGC(t *testing.T) {
	ts := fakeHub(t, nil)
	s := newTestServer(newFakeClient(t, ts))

	post := func(body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/jobs/gc", strings.NewReader(body))
		rec := httptest.NewRecorder()
		s.handleJobsGC(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, body := post(`{"dry_run":true,"older_than_days":7}`)
	if code != http.StatusOK || !strings.Contains(body, `"candidates":7`) {
		t.Fatalf("dry-run %d: %s", code, body)
	}
	code, body = post(`{"dry_run":false,"older_than_days":7}`)
	if code != http.StatusBadRequest {
		t.Fatalf("未 confirm 的真删应 400: %d %s", code, body)
	}
	code, body = post(`{"dry_run":false,"confirm":true,"older_than_days":7}`)
	if code != http.StatusOK || !strings.Contains(body, `"deleted":7`) {
		t.Fatalf("确认清理 %d: %s", code, body)
	}
	code, body = post(`{"statuses":["unknown"]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown 不应允许清理: %d %s", code, body)
	}
	code, body = post(`{"dry_run":true,"all":true}`)
	if code != http.StatusOK {
		t.Fatalf("all 清理 %d: %s", code, body)
	}
	bodyMap, _ := fakeGCBody.Load().(map[string]any)
	if all, _ := bodyMap["all"].(bool); !all {
		t.Fatalf("清理全部应把 all=true 转发给 hub: %#v", bodyMap)
	}
	if minutes, _ := bodyMap["older_than_minutes"].(float64); minutes != 0 {
		t.Fatalf("清理全部应带上 all=true 且不带时间窗，实际 older_than_minutes=%v", bodyMap["older_than_minutes"])
	}
}

func TestHandleJobsGCFallsBackForOldHub(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/jobs/gc" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["all"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"bad json: json: unknown field \"all\""}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"candidates": 3, "deleted": 0, "dry_run": true})
	}))
	t.Cleanup(ts.Close)
	s := newTestServer(newFakeClient(t, ts))
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/jobs/gc",
		strings.NewReader(`{"dry_run":true,"all":true}`))
	rec := httptest.NewRecorder()
	s.handleJobsGC(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"candidates":3`) {
		t.Fatalf("旧 hub 回退清理失败 %d: %s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("应先用 all 请求、再回退一次，实际调用 %d 次", calls.Load())
	}
}

func TestHandleSessionPasswordStrength(t *testing.T) {
	s := newTestServer(nil)
	s.auth = newAuthWithPassword("token-1234567890", "12345", 8787)
	s.addr = "127.0.0.1:8787"
	s.loopback = true
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/session", nil)
	rec := httptest.NewRecorder()
	s.handleSession(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, `"password_weak":true`) || !strings.Contains(body, `"password_len":5`) {
		t.Fatalf("少于 6 位的密码应被标记: %s", body)
	}
	if !strings.Contains(body, `"loopback":true`) || !strings.Contains(body, `"addr":"127.0.0.1:8787"`) {
		t.Fatalf("会话应返回监听地址: %s", body)
	}

	s.auth = newAuthWithPassword("token-1234567890", "test-pass-9f3a", 8787)
	rec = httptest.NewRecorder()
	s.handleSession(rec, req)
	if !strings.Contains(rec.Body.String(), `"password_weak":false`) {
		t.Fatalf("6 位密码不应再被标记: %s", rec.Body.String())
	}
}

func TestHandleJobsStatusFilter(t *testing.T) {
	jobs := []protocol.JobView{
		{JobID: "j-done", TargetNode: "n1", Kind: protocol.KindShell, Status: protocol.Done, CreatedAt: time.Now()},
		{JobID: "j-failed", TargetNode: "n1", Kind: protocol.KindShell, Status: protocol.Failed, CreatedAt: time.Now()},
		{JobID: "j-unknown", TargetNode: "n1", Kind: protocol.KindShell, Status: protocol.Unknown, CreatedAt: time.Now()},
	}
	ts := fakeHub(t, jobs)
	s := newTestServer(newFakeClient(t, ts))

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/jobs?status=failed&limit=50&page=1", nil)
	rec := httptest.NewRecorder()
	s.handleJobs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Items []protocol.JobView `json:"items"`
		Total int                `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Total != 1 || out.Items[0].JobID != "j-failed" {
		t.Fatalf("failed 应只命中 1 条，实际 %d/%d: %s", len(out.Items), out.Total, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/jobs?status=failed,unknown&limit=50&page=1", nil)
	rec = httptest.NewRecorder()
	s.handleJobs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("multi-status %d: %s", rec.Code, rec.Body.String())
	}
	out = struct {
		Items []protocol.JobView `json:"items"`
		Total int                `json:"total"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || out.Total != 2 {
		t.Fatalf("failed,unknown 应命中 2 条，实际 %d/%d: %s", len(out.Items), out.Total, rec.Body.String())
	}
}

func TestHandleMetricsAndAudit(t *testing.T) {
	ts := fakeHub(t, nil)
	s := newTestServer(newFakeClient(t, ts))

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/metrics", nil)
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"nodes_online":10`) {
		t.Fatalf("metrics %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/audit?node=n1&limit=100", nil)
	rec = httptest.NewRecorder()
	s.handleAudit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("audit %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"next_before":7`) || strings.Contains(body, "deadbeefcafebabe") {
		t.Fatalf("审计响应应带游标且脱敏: %s", body)
	}
}

func TestHandleAuditTimeRange(t *testing.T) {
	ts := fakeHub(t, nil)
	s := newTestServer(newFakeClient(t, ts))

	req := httptest.NewRequest(http.MethodGet,
		"http://127.0.0.1:8787/api/audit?node=n1&since=2026-11-01T00:00:00Z&until=2026-11-29T23:59:59Z", nil)
	rec := httptest.NewRecorder()
	s.handleAudit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("audit %d: %s", rec.Code, rec.Body.String())
	}
	got, ok := fakeAuditQuery.Load().(url.Values)
	if !ok {
		t.Fatal("fake hub 没记录审计查询")
	}
	if got.Get("since") != "2026-11-01T00:00:00Z" || got.Get("until") != "2026-11-29T23:59:59Z" {
		t.Fatalf("时间范围没有透传: %v", got)
	}

	for _, qs := range []string{
		"since=not-a-time",
		"since=2026-11-29T00:00:00Z&until=2026-11-01T00:00:00Z",
	} {
		req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/audit?"+qs, nil)
		rec = httptest.NewRecorder()
		s.handleAudit(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 应返回 400，实际 %d: %s", qs, rec.Code, rec.Body.String())
		}
	}
}

func TestHandleNodePatch(t *testing.T) {
	ts := fakeHub(t, nil)
	s := newTestServer(newFakeClient(t, ts))

	body := `{"alias":"新名字","pools":["batch","gpu"],"max_slots":3,"allow_overflow":true}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/node/n1", strings.NewReader(body))
	req.SetPathValue("id", "n1")
	rec := httptest.NewRecorder()
	s.handleNodePatch(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "token") {
		t.Fatalf("节点编辑响应不应回令牌: %s", rec.Body.String())
	}
	got, ok := fakeNodePatch.Load().(map[string]any)
	if !ok {
		t.Fatal("fake hub 没记录节点 PATCH")
	}
	if got["alias"] != "新名字" || got["max_slots"] != float64(3) || got["allow_overflow"] != true {
		t.Fatalf("节点 PATCH 参数不对: %v", got)
	}
}

func TestHandleAddNode_OSAndDispatchStrength(t *testing.T) {
	var got map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/nodes", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("[]"))
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "node-a", "token": "secret-node-token", "vip": 7,
			"install_windows": "x", "install_linux": "y",
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	s := newTestServer(newFakeClient(t, ts))

	body := `{"id":"node-a","os":"linux","alias":"运维机","max_slots":4,"pools":["build"],"dispatch_strength":"default"}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/nodes", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.handleAddNode(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("add node %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-node-token") {
		t.Fatalf("响应不应带节点令牌: %s", rec.Body.String())
	}
	if got["id"] != "node-a" || got["dispatch_strength"] != "default" || got["max_slots"] != float64(4) {
		t.Fatalf("登记参数不对: %v", got)
	}
	if got["pools"].([]any)[0] != "build" {
		t.Fatalf("pools 没有透传: %v", got)
	}
}

func TestHandleJobRedacts(t *testing.T) {
	ts := fakeHub(t, nil)
	s := newTestServer(newFakeClient(t, ts))

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/job?id=j1", nil)
	rec := httptest.NewRecorder()
	s.handleJob(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"deadbeefcafebabe", "hunter2", "abcdef1234567890"} {
		if strings.Contains(body, secret) {
			t.Fatalf("/api/job 泄漏 %q: %s", secret, body)
		}
	}
}

func TestWatchResumesFromLastEventID(t *testing.T) {
	ts := fakeHub(t, nil)
	s := newTestServer(newFakeClient(t, ts))

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/watch?id=j1", nil)
	req.Header.Set("Last-Event-ID", "12")
	rec := httptest.NewRecorder()
	s.handleWatch(rec, req)

	body := rec.Body.String()
	if !strings.HasPrefix(body, "retry: 2000") {
		t.Fatalf("缺少 retry 指令: %q", body[:min(40, len(body))])
	}
	if !strings.Contains(body, "event: end") || !strings.Contains(body, "id: ") {
		t.Fatalf("缺少 end 事件或 id: %s", body)
	}
	clean := redact.Text("Authorization: Bearer deadbeefcafebabe\npassword=hunter2\n")
	if strings.Contains(body, clean[:12]) {
		t.Fatalf("重连后不应重发前 12 字节: %q", clean[:12])
	}
	if !strings.Contains(body, `"chunk":"`) {
		t.Fatalf("没有 out 事件: %s", body)
	}
}
