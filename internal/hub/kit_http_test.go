package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/kit"
	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

// testKitHub 与 testHub 同构，多给一个 kit_assets 的注入点。
// testHub 固定不配资产目录，而 /kit 的两种形态都跟它有关。
func testKitHub(t *testing.T, kitAssets string, nodes ...NodeConfig) (*Server, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{
		Listen:     "127.0.0.1:0",
		AdminToken: "admin-test",
		StateDir:   dir,
		Nodes:      nodes,
		KitAssets:  kitAssets,
		SourcePath: filepath.Join(dir, "nodes.yaml"),
		Mesh: MeshConfig{
			NetworkName: "farm", NetworkSecret: "mesh-secret-test",
			Peers: []string{"tcp://relay.example.com:11010"}, MTU: 1200,
			RelayWhitelist: "__none__",
		},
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
	return srv, ts
}

// apiKit 带响应头取 /kit，Content-Type 是契约的一部分。
func apiKit(t *testing.T, ts *httptest.Server, path string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", protocol.BearerPrefix+"admin-test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

// bare=1 只回身份 JSON，不要求 kit_assets，也不生成安装包。
func TestNodeKit_BareIdentity(t *testing.T) {
	srv, ts := testKitHub(t, "", NodeConfig{
		ID: "node-a", Alias: "node-a", Token: "kit-token-not-for-output",
		VIP: 12, MaxSlots: 2, AllowedDirs: []string{"/var/lib/farm/work"},
	})

	code, hdr, body := apiKit(t, ts, "/v1/nodes/node-a/kit?os=linux&bare=1")
	if code != http.StatusOK {
		t.Fatalf("bare 应 200，实际 %d", code)
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type 应是 application/json，实际 %q", ct)
	}
	if cd := hdr.Get("Content-Disposition"); cd != "" {
		t.Fatalf("bare 不该走附件下载: %q", cd)
	}

	// 字段名是 CLI 的反序列化契约，先按 snake_case 逐个查 key。
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("身份 JSON 解析失败: %v", err)
	}
	for _, key := range []string{
		"node_id", "alias", "os", "vip", "hub_url", "fingerprint", "token",
		"max_slots", "allowed_dirs", "work_dir", "version", "mesh",
	} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("身份 JSON 缺字段 %q", key)
		}
	}
	var mesh map[string]json.RawMessage
	if err := json.Unmarshal(raw["mesh"], &mesh); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"network_name", "network_secret", "peers", "mtu", "relay_whitelist"} {
		if _, ok := mesh[key]; !ok {
			t.Fatalf("mesh 缺字段 %q", key)
		}
	}

	// 反向验一遍：CLI 用 kit.Spec 能读懂。
	var got kit.Spec
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("kit.Spec 反序列化失败: %v", err)
	}
	if got.NodeID != "node-a" || got.Alias != "node-a" || got.OS != "linux" || got.VIP != 12 {
		t.Fatalf("身份字段不对: node=%q alias=%q os=%q vip=%d", got.NodeID, got.Alias, got.OS, got.VIP)
	}
	if got.HubURL == "" || got.Fingerprint == "" {
		t.Fatal("身份里缺 hub 地址或指纹")
	}
	if got.Token != "kit-token-not-for-output" {
		t.Fatal("身份里的节点令牌不对")
	}
	if got.MaxSlots != 2 || len(got.AllowedDirs) != 1 || got.WorkDir != "/var/lib/farm/work" {
		t.Fatalf("槽位/白名单/work_dir 不对: max_slots=%d dirs=%d work_dir=%q",
			got.MaxSlots, len(got.AllowedDirs), got.WorkDir)
	}
	if got.Mesh.NetworkName != "farm" || got.Mesh.NetworkSecret != "mesh-secret-test" || got.Mesh.MTU != 1200 {
		t.Fatal("mesh 参数没带全")
	}

	// 审计必须留一条 node_kit，detail 写 bare。
	rows, err := srv.store.ListAudit(context.Background(), storage.AuditFilter{NodeID: "node-a", Action: "node_kit", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Target != "bare" || rows[0].Status != "ok" {
		t.Fatalf("审计应有一条 node_kit/bare，实际 %+v", rows)
	}
}

// 节点不存在 404、os 非法 400、vip=0 409：bare 与全量包共用同一套校验。
func TestNodeKit_BareValidation(t *testing.T) {
	_, ts := testKitHub(t, "", NodeConfig{
		ID: "novip", Token: "tok-novip", MaxSlots: 1,
	})
	cases := []struct {
		path string
		want int
	}{
		{"/v1/nodes/ghost/kit?os=linux&bare=1", http.StatusNotFound},
		{"/v1/nodes/novip/kit?os=plan9&bare=1", http.StatusBadRequest},
		{"/v1/nodes/novip/kit?os=linux&bare=1", http.StatusConflict},
	}
	for _, c := range cases {
		code, _, body := apiKit(t, ts, c.path)
		if code != c.want {
			t.Fatalf("%s 应 %d，实际 %d: %s", c.path, c.want, code, body)
		}
	}
}

// 原 /kit 全量包路径行为不变：有资产就出 tar.gz，没资产照样 409。
func TestNodeKit_FullPackageUnchanged(t *testing.T) {
	assets := t.TempDir()
	if err := os.MkdirAll(filepath.Join(assets, "linux", "easytier"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"linux/farm-linux-amd64":       "agent",
		"linux/easytier/easytier-core": "et",
	} {
		if err := os.WriteFile(filepath.Join(assets, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	node := NodeConfig{ID: "node-a", Token: "tok", VIP: 12, MaxSlots: 1}

	_, ts := testKitHub(t, assets, node)
	code, hdr, body := apiKit(t, ts, "/v1/nodes/node-a/kit?os=linux")
	if code != http.StatusOK {
		t.Fatalf("全量包应 200，实际 %d", code)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("Linux 全量包应是 application/gzip，实际 %q", ct)
	}
	if len(body) < 2 || body[0] != 0x1f || body[1] != 0x8b {
		t.Fatal("Linux 全量包不是 gzip")
	}
	if cd := hdr.Get("Content-Disposition"); cd == "" {
		t.Fatal("全量包应带 Content-Disposition")
	}

	_, ts2 := testKitHub(t, "", node)
	if code, _, _ := apiKit(t, ts2, "/v1/nodes/node-a/kit?os=linux"); code != http.StatusConflict {
		t.Fatalf("没配 kit_assets 的全量包应 409，实际 %d", code)
	}
	if code, _, _ := apiKit(t, ts2, "/v1/nodes/node-a/kit?os=linux&bare=1"); code != http.StatusOK {
		t.Fatalf("没配 kit_assets 的 bare 应仍 200，实际 %d", code)
	}
}
