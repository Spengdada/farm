package cli

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

// deadBase 返回一个「端口上没人听」的地址，用来模拟挂掉的 hub。
func deadBase(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "http://" + addr
}

func TestConfigEndpoints(t *testing.T) {
	c := Config{
		Hub:  "10.144.0.1:8710, https://10.144.0.2:8710/",
		Hubs: []string{"10.144.0.1:8710", "http://10.144.0.18:8710"},
	}
	want := []string{
		"https://10.144.0.1:8710",
		"https://10.144.0.2:8710",
		"http://10.144.0.18:8710",
	}
	if got := c.Endpoints(); !reflect.DeepEqual(got, want) {
		t.Fatalf("地址表不对\n got %v\nwant %v", got, want)
	}
}

// 主 hub 死了必须自动换到下一台，这是整个多 hub 的意义。
func TestClientFailsOverToLiveHub(t *testing.T) {
	var hit atomic.Int32
	live := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		_, _ = w.Write([]byte(`[{"node_id":"n2","hostname":"h2"}]`))
	}))
	defer live.Close()

	c, err := NewClient(Config{Hub: deadBase(t) + "," + live.URL, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := c.ListNodes(context.Background())
	if err != nil {
		t.Fatalf("应该切到第二个 hub，实际报错: %v", err)
	}
	if len(nodes) != 1 || nodes[0].NodeID != "n2" {
		t.Fatalf("拿到的不是第二个 hub 的数据: %+v", nodes)
	}
	if hit.Load() == 0 {
		t.Fatal("第二个 hub 一次都没收到请求")
	}
}

// 切过去之后要记住，下一条命令别再从头等主 hub 超时。
func TestClientSticksToWorkingHub(t *testing.T) {
	var first, second atomic.Int32
	a := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer a.Close()
	b := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second.Add(1)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer b.Close()

	c, err := NewClient(Config{Hub: a.URL, Hubs: []string{b.URL}, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := c.ListNodes(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if first.Load() != 3 {
		t.Fatalf("主 hub 活着就该一直走它，实际 %d 次", first.Load())
	}
	if second.Load() != 0 {
		t.Fatalf("备 hub 不该被碰，实际 %d 次", second.Load())
	}
}

// hub 回了话（401）说明路是通的，换机器只会把真错误盖成「连不上」。
func TestClientDoesNotFailOverOnHTTPError(t *testing.T) {
	denied := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"令牌不对"}`))
	}))
	defer denied.Close()
	var touched atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		touched.Add(1)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer other.Close()

	c, err := NewClient(Config{Hub: denied.URL, Hubs: []string{other.URL}, Token: "bad", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListNodes(context.Background())
	if err == nil {
		t.Fatal("401 必须报错")
	}
	if !strings.Contains(err.Error(), "令牌不对") {
		t.Fatalf("应把 hub 的原话带出来，实际: %v", err)
	}
	if touched.Load() != 0 {
		t.Fatalf("hub 已经回话就不该换机器，备 hub 被打了 %d 次", touched.Load())
	}
}

// 所有 hub 都不通时，错误里要点明试过几条地址，别只报最后一个。
func TestClientAllHubsDead(t *testing.T) {
	c, err := NewClient(Config{Hub: deadBase(t), Hubs: []string{deadBase(t)}, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.ListNodes(context.Background())
	if err == nil {
		t.Fatal("全都不通还成功了？")
	}
	if !strings.Contains(err.Error(), "2 条地址") {
		t.Fatalf("错误里应说明试过几条，实际: %v", err)
	}
}

// nodesHub 造一个只回节点表的假 hub。
func nodesHub(t *testing.T, status string) *httptest.Server {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/nodes" {
			_, _ = w.Write([]byte(`[{"node_id":"n1","conn_status":"` + status + `"}]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"没有"}`))
	}))
	t.Cleanup(ts.Close)
	return ts
}

// 节点漂到备 hub 之后，命令要自动找到「管着它的那台」，否则会排到超时。
func TestPinToFindsHubOwningTheNode(t *testing.T) {
	a := nodesHub(t, "OFFLINE")
	b := nodesHub(t, "ONLINE")

	c, err := NewClient(Config{Hub: a.URL, Hubs: []string{b.URL}, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	hub, ok, scanned := c.PinTo(context.Background(), "n1")
	if !ok || !scanned || hub != b.URL {
		t.Fatalf("应该钉到第二台，得到 ok=%v hub=%q", ok, hub)
	}
	if c.Active() != b.URL {
		t.Fatalf("钉完 active 还在 %q", c.Active())
	}
}

// 哪儿都没有这台在线，就安静地放弃，别把 active 弄乱——错误仍从主 hub 报。
func TestPinToGivesUpQuietly(t *testing.T) {
	a := nodesHub(t, "OFFLINE")
	b := nodesHub(t, "OFFLINE")
	c, err := NewClient(Config{Hub: a.URL, Hubs: []string{b.URL}, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	_, ok, scanned := c.PinTo(context.Background(), "n1")
	if ok {
		t.Fatal("没有在线节点却报告钉上了")
	}
	if !scanned {
		t.Fatal("两台 hub 都回了节点表，scanned 应该是 true")
	}
	if c.Active() != a.URL {
		t.Fatalf("active 不该动，现在 %q", c.Active())
	}
}

// 假在线（连着但心跳过期）不能算数：hub 派不下去，钉上去就是排队到超时。
func TestPinToSkipsStaleNode(t *testing.T) {
	mk := func(body string) *httptest.Server {
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/nodes" {
				_, _ = w.Write([]byte(body))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(ts.Close)
		return ts
	}
	stale := mk(`[{"node_id":"n1","conn_status":"ONLINE","stale":true}]`)
	live := mk(`[{"node_id":"n1","conn_status":"ONLINE","stale":false}]`)

	c, err := NewClient(Config{Hub: stale.URL, Hubs: []string{live.URL}, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	hub, ok, scanned := c.PinTo(context.Background(), "n1")
	if !ok || !scanned || hub != live.URL {
		t.Fatalf("应该跳过假在线钉到第二台，得到 ok=%v hub=%q", ok, hub)
	}
}

// ls 要合并所有 hub：节点漂在备 hub 上时，主 hub 那行是假的。
func TestListAllNodesMergesAndPrefersLive(t *testing.T) {
	mk := func(body string) *httptest.Server {
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(ts.Close)
		return ts
	}
	a := mk(`[{"node_id":"n1","conn_status":"ONLINE","stale":true},{"node_id":"n2","conn_status":"OFFLINE"}]`)
	b := mk(`[{"node_id":"n1","conn_status":"ONLINE","stale":false}]`)

	c, err := NewClient(Config{Hub: a.URL, Hubs: []string{b.URL}, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	ns, err := c.ListAllNodes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 2 {
		t.Fatalf("应该合并成 2 台，得到 %d: %+v", len(ns), ns)
	}
	for _, n := range ns {
		if n.NodeID == "n1" && n.Stale {
			t.Fatal("n1 在备 hub 上是真在线，合并后不该还是假在线")
		}
	}
}

// 任务记录只在提交它的那台 hub 上，所以要挨个找。
func TestGetJobAnywhere(t *testing.T) {
	miss := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"任务不存在"}`))
	}))
	defer miss.Close()
	hit := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"job_id":"j1","target_node":"n1","status":"done"}`))
	}))
	defer hit.Close()

	c, err := NewClient(Config{Hub: miss.URL, Hubs: []string{hit.URL}, Token: "tok", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	v, err := c.GetJobAnywhere(context.Background(), "j1")
	if err != nil {
		t.Fatalf("第二台有这条任务，应该找到: %v", err)
	}
	if v.JobID != "j1" {
		t.Fatalf("拿到的不是那条任务: %+v", v)
	}
	if c.Active() != hit.URL {
		t.Fatalf("找到后应该钉在那台，实际 %q", c.Active())
	}
}
