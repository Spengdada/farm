package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spengdada/farm/internal/acl"
	"github.com/spengdada/farm/internal/protocol"
)

// acl.Harden 在 Windows 上会把配置文件收成「SYSTEM + Administrators」，
// 普通用户跑完 Save 之后就再也读不回来 —— 这是设计，不是 bug。
// 所以凡是会落盘的端点用例，在这种环境下直接跳过。
func canReadBackHardenedFile(t *testing.T) bool {
	t.Helper()
	p := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		return false
	}
	if err := acl.Harden(p); err != nil {
		return true // 硬化失败说明这份环境锁不住，照样能跑
	}
	_, err := os.ReadFile(p)
	return err == nil
}

// 令牌绝不能跟着节点结构体一起序列化出去。
func TestNodeConfig_JSONOmitsToken(t *testing.T) {
	b, err := json.Marshal(NodeConfig{ID: "n1", Token: "secrettoken1234567890", MaxSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secrettoken1234567890") {
		t.Fatalf("NodeConfig 序列化泄露了令牌: %s", b)
	}
	if !strings.Contains(string(b), `"max_slots":2`) {
		t.Fatalf("其他字段应正常序列化: %s", b)
	}
}

func TestPublicURLUsesConfiguredAddress(t *testing.T) {
	cfg := &Config{Listen: "0.0.0.0:8710", PublicURL: "https://198.51.100.20:8710/", AdminToken: "test-admin-token"}
	if err := cfg.finalize(); err != nil {
		t.Fatal(err)
	}
	srv := &Server{}
	srv.cfg.Store(cfg)
	if got := srv.publicURL(); got != "https://198.51.100.20:8710" {
		t.Fatalf("publicURL = %q", got)
	}
}

func TestConfigSaveKeepsPublicURL(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过落盘用例")
	}
	dir := t.TempDir()
	cfg := &Config{
		Listen:     "0.0.0.0:8710",
		PublicURL:  "https://hub.example.com:8710/",
		AdminToken: "test-admin-token",
		StateDir:   dir,
		SourcePath: filepath.Join(dir, "nodes.yaml"),
		Nodes:      []NodeConfig{},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load(cfg.SourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if got.PublicURL != "https://hub.example.com:8710" {
		t.Fatalf("保存后 public_url 丢失或被改写: %q", got.PublicURL)
	}
}

// `node set` 会把整个节点结构体回给 CLI。改一次槽位不该顺带泄一次密。
func TestPatchNode_DoesNotLeakToken(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	srv, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "secrettoken1234567890", MaxSlots: 1})

	code, body := api(t, ts, http.MethodPatch, "/v1/nodes/n1", map[string]any{"max_slots": 3, "weight": 7})
	if code != http.StatusOK {
		t.Fatalf("改槽位应 200，实际 %d: %s", code, body)
	}
	if strings.Contains(string(body), "secrettoken1234567890") {
		t.Fatalf("响应体泄露了节点令牌: %s", body)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if _, ok := out["token"]; ok {
		t.Fatal("没轮换令牌时不该有 token 字段")
	}
	if srv.config().Nodes[0].MaxSlots != 3 {
		t.Fatalf("槽位应已改成 3，实际 %d", srv.config().Nodes[0].MaxSlots)
	}
	if srv.config().Nodes[0].Weight != 7 {
		t.Fatalf("权重应已改成 7，实际 %d", srv.config().Nodes[0].Weight)
	}
}

func TestPatchNode_DispatchStrength(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	srv, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "secrettoken1234567890", MaxSlots: 1})

	code, body := api(t, ts, http.MethodPatch, "/v1/nodes/n1", map[string]any{"dispatch_strength": "high"})
	if code != http.StatusOK {
		t.Fatalf("改派发强度应 200，实际 %d: %s", code, body)
	}
	if got := srv.config().Nodes[0].DispatchStrength; got != DispatchStrengthHigh {
		t.Fatalf("dispatch_strength 应已改成 high，实际 %q", got)
	}
	code, _ = api(t, ts, http.MethodPatch, "/v1/nodes/n1", map[string]any{"dispatch_strength": "turbo"})
	if code != http.StatusBadRequest {
		t.Fatalf("未知派发强度应 400，实际 %d", code)
	}
}

// 轮换令牌时才把新令牌单独放进顶层字段，旧令牌立即失效。
func TestPatchNode_RotateToken(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	srv, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "oldtoken000000000000", MaxSlots: 1})

	code, body := api(t, ts, http.MethodPatch, "/v1/nodes/n1", map[string]any{"rotate_token": true})
	if code != http.StatusOK {
		t.Fatalf("轮换应 200，实际 %d: %s", code, body)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Token == "" || out.Token == "oldtoken000000000000" {
		t.Fatalf("应返回新令牌，实际 %q", out.Token)
	}
	if _, ok := srv.config().NodeByToken("oldtoken000000000000"); ok {
		t.Fatal("旧令牌必须立即失效")
	}
	if _, ok := srv.config().NodeByToken(out.Token); !ok {
		t.Fatal("新令牌应可用")
	}
}

// 安装命令里只放占位符；真令牌单独给，免得被贴进对话记录。
func TestAddNode_InstallCommandUsesPlaceholder(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	_, ts, _ := testHub(t, NodeConfig{ID: "seed", Token: "seedtoken000000000000", MaxSlots: 1})

	code, body := api(t, ts, http.MethodPost, "/v1/nodes", map[string]any{
		"id": "n9", "max_slots": 2, "allowed_dirs": []string{"/var/lib/farm/work"},
	})
	if code != http.StatusOK {
		t.Fatalf("加节点应 200，实际 %d: %s", code, body)
	}
	var out struct {
		Token          string `json:"token"`
		InstallWindows string `json:"install_windows"`
		InstallLinux   string `json:"install_linux"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Token == "" {
		t.Fatal("应生成节点令牌")
	}
	if !strings.Contains(out.InstallWindows, "--token <TOKEN>") {
		t.Fatalf("安装命令应使用占位符: %s", out.InstallWindows)
	}
	if strings.Contains(out.InstallWindows, out.Token) || strings.Contains(out.InstallLinux, out.Token) {
		t.Fatal("安装命令里不该出现真令牌")
	}
	if !strings.Contains(out.InstallLinux, "--node n9") {
		t.Fatalf("安装命令应带上节点 id: %s", out.InstallLinux)
	}

	// 重名必须 409
	code, _ = api(t, ts, http.MethodPost, "/v1/nodes", map[string]any{"id": "n9"})
	if code != http.StatusConflict {
		t.Fatalf("重复加节点应 409，实际 %d", code)
	}
}

// 登记了但一次都没连过的节点也必须出现在列表里。nodes 表那行是 agent 第一次
// Hello 时才写的，只按表列的话，刚跑完 make-kit 的人在 farm ls 里什么都看不到。
func TestListNodes_ShowsRegisteredButNeverConnected(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	_, ts, _ := testHub(t, NodeConfig{
		ID: "seed", Token: "seedtoken000000000000", MaxSlots: 1, Alias: "种子",
	})

	code, body := apiWithToken(t, ts, http.MethodGet, "/v1/nodes", nil, "admin-test")
	if code != http.StatusOK {
		t.Fatalf("列表应 200，实际 %d: %s", code, body)
	}
	var nodes []struct {
		NodeID     string `json:"node_id"`
		Alias      string `json:"alias"`
		ConnStatus string `json:"conn_status"`
		AdminState string `json:"admin_state"`
	}
	if err := json.Unmarshal(body, &nodes); err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].NodeID != "seed" {
		t.Fatalf("应列出已登记未接入的节点 seed，实际 %+v", nodes)
	}
	if nodes[0].ConnStatus != string(protocol.Offline) {
		t.Fatalf("未接入应为 OFFLINE，实际 %q", nodes[0].ConnStatus)
	}
	if nodes[0].Alias != "种子" {
		t.Fatalf("别名应来自 nodes.yaml，实际 %q", nodes[0].Alias)
	}
}

// 已接入过的节点走 DB 分支，vip 也必须从 nodes.yaml 回填；
// 只补「登记未接入」那一支的话，真机器在面板上永远显示 VIP 为空。
func TestListNodes_ConnectedNodeCarriesVIP(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	srv, ts, _ := testHub(t, NodeConfig{ID: "n2", Token: "tok-n2-000000000000", VIP: 7, MaxSlots: 1})
	if err := srv.store.UpsertNode(context.Background(), protocol.NodeView{
		NodeID: "n2", Hostname: "h", ConnStatus: protocol.Online,
	}); err != nil {
		t.Fatal(err)
	}

	code, body := apiWithToken(t, ts, http.MethodGet, "/v1/nodes", nil, "admin-test")
	if code != http.StatusOK {
		t.Fatalf("列表应 200，实际 %d: %s", code, body)
	}
	var nodes []struct {
		NodeID string `json:"node_id"`
		VIP    int    `json:"vip"`
	}
	if err := json.Unmarshal(body, &nodes); err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].NodeID != "n2" || nodes[0].VIP != 7 {
		t.Fatalf("已接入节点应带 vip=7，实际 %+v", nodes)
	}
}

// node rm 之后 DB 里的旧行不能再出现在列表里。
func TestListNodes_HidesRemovedNodeRow(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	srv, ts, _ := testHub(t, NodeConfig{ID: "seed", Token: "seedtoken000000000000", MaxSlots: 1})
	if err := srv.store.UpsertNode(context.Background(), protocol.NodeView{
		NodeID: "ghost", Hostname: "g", ConnStatus: protocol.Offline,
	}); err != nil {
		t.Fatal(err)
	}

	code, body := apiWithToken(t, ts, http.MethodGet, "/v1/nodes", nil, "admin-test")
	if code != http.StatusOK {
		t.Fatalf("列表应 200，实际 %d: %s", code, body)
	}
	var nodes []struct {
		NodeID string `json:"node_id"`
	}
	if err := json.Unmarshal(body, &nodes); err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].NodeID != "seed" {
		t.Fatalf("配置里没有的节点不该出现，实际 %+v", nodes)
	}
}

// 管理令牌轮换：响应给新令牌，旧令牌马上不认。
func TestRotateAdmin_OldTokenRejected(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	_, ts, _ := testHub(t, NodeConfig{ID: "n1", Token: "t1", MaxSlots: 1})

	code, body := api(t, ts, http.MethodPost, "/v1/admin/rotate", nil)
	if code != http.StatusOK {
		t.Fatalf("轮换应 200，实际 %d: %s", code, body)
	}
	var out struct {
		AdminToken string `json:"admin_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.AdminToken == "" || out.AdminToken == "admin-test" {
		t.Fatalf("应返回新的管理令牌，实际 %q", out.AdminToken)
	}

	if code, _ := api(t, ts, http.MethodGet, "/v1/nodes", nil); code != http.StatusUnauthorized {
		t.Fatalf("旧令牌应 401，实际 %d", code)
	}
	if code, _ := apiWithToken(t, ts, http.MethodGet, "/v1/nodes", nil, out.AdminToken); code != http.StatusOK {
		t.Fatalf("新令牌应 200，实际 %d", code)
	}
}

// apiWithToken 用指定令牌发请求，测轮换时用得上。
func apiWithToken(t *testing.T, ts *httptest.Server, method, path string, body any, token string) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, ts.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", protocol.BearerPrefix+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

// VIP 由 hub 统一分配：新节点拿最小空闲值，撞号必须 409。
func TestAddNode_AllocatesUniqueVIP(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过端点用例")
	}
	_, ts, _ := testHub(t, NodeConfig{ID: "seed", Token: "seedtoken000000000000", VIP: 5, MaxSlots: 1})

	post := func(body map[string]any) (int, map[string]any) {
		code, raw := api(t, ts, http.MethodPost, "/v1/nodes", body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return code, out
	}

	code, out := post(map[string]any{"id": "a1", "token": "tok-a1-0000000000000000"})
	if code != http.StatusOK {
		t.Fatalf("加节点应 200，实际 %d: %v", code, out)
	}
	if got := int(out["vip"].(float64)); got != 2 {
		t.Fatalf("第一个新节点应拿 vip=2，实际 %d", got)
	}

	code, out = post(map[string]any{"id": "a2", "token": "tok-a2-0000000000000000"})
	if code != http.StatusOK || int(out["vip"].(float64)) != 3 {
		t.Fatalf("第二个新节点应拿 vip=3，实际 code=%d vip=%v", code, out["vip"])
	}

	code, out = post(map[string]any{"id": "a3", "token": "tok-a3-0000000000000000", "vip": 5})
	if code != http.StatusConflict {
		t.Fatalf("抢已占用的 vip 应 409，实际 %d: %v", code, out)
	}

	code, out = post(map[string]any{"id": "a4", "token": "tok-a4-0000000000000000", "vip": 7})
	if code != http.StatusOK || int(out["vip"].(float64)) != 7 {
		t.Fatalf("指定空闲 vip 应 200/7，实际 code=%d vip=%v", code, out["vip"])
	}
}
