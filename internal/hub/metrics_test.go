package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

func adminGet(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("造请求失败: %v", err)
	}
	req.Header.Set("Authorization", protocol.BearerPrefix+"admin-test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	return resp
}

func TestMetricsEndpoint(t *testing.T) {
	_, ts, st := testHub(t, NodeConfig{ID: "n1", MaxSlots: 1, Token: "t1"})
	seedNode(t, st, "n1", true, 1, 1024, 1024)

	resp := adminGet(t, ts.URL+"/v1/metrics")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 %d", resp.StatusCode)
	}
	var m metricsResponse
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("解 JSON: %v", err)
	}
	if m.NodesTotal != 1 || m.NodesOnline != 1 {
		t.Fatalf("节点计数不对: %+v", m)
	}
	if m.Jobs == nil || m.DBSizeBytes <= 0 {
		t.Fatalf("任务分布/库大小缺失: %+v", m)
	}

	// 没有管理令牌必须 401，指标不能裸奔。
	unauth, err := http.Get(ts.URL + "/v1/metrics")
	if err != nil {
		t.Fatalf("匿名请求失败: %v", err)
	}
	defer unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("匿名应 401，得到 %d", unauth.StatusCode)
	}
}

func TestAuditEndpointPagination(t *testing.T) {
	_, ts, st := testHub(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		st.Audit(ctx, "cli", "n1", "submit", fmt.Sprintf("cmd-%d", i), "ok")
	}

	resp := adminGet(t, ts.URL+"/v1/audit?limit=2")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态码 %d", resp.StatusCode)
	}
	var page auditResponse
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("解 JSON: %v", err)
	}
	if len(page.Rows) != 2 || page.NextBefore == 0 {
		t.Fatalf("第一页不对: %+v", page)
	}
	if page.Rows[0].Target != "cmd-2" {
		t.Fatalf("应按时间倒序，首条 %q", page.Rows[0].Target)
	}

	resp2 := adminGet(t, fmt.Sprintf("%s/v1/audit?limit=2&before=%d", ts.URL, page.NextBefore))
	defer resp2.Body.Close()
	var page2 auditResponse
	if err := json.NewDecoder(resp2.Body).Decode(&page2); err != nil {
		t.Fatalf("解第二页: %v", err)
	}
	if len(page2.Rows) != 1 || page2.Rows[0].Target != "cmd-0" {
		t.Fatalf("第二页不对: %+v", page2)
	}

	bad := adminGet(t, ts.URL+"/v1/audit?since=昨天")
	defer bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("坏时间应 400，得到 %d", bad.StatusCode)
	}
}
