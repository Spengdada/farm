package hub

import (
	"path/filepath"
	"testing"
	"time"
)

// 零节点是合法状态。
//
// 曾经不是：`farm node rm` 掉最后一台、或者 TTL 回收掉最后一个未接入的节点之后，
// 配置里就是零台，finalize 直接报 "nodes 为空"。链路是「Save 先落盘 → reload 报错」，
// 于是磁盘已经空、内存还是旧配置：进程活着看不出问题，下次重启 hub 直接起不来。
// 空配置的 hub 是废的但能救（补一台 farm node add 就恢复），起不来的只能登机器手改。
func TestFinalize_ZeroNodesIsLegal(t *testing.T) {
	c := &Config{AdminToken: "admin-test", SourcePath: filepath.Join(t.TempDir(), "nodes.yaml")}
	if err := c.finalize(); err != nil {
		t.Fatalf("零节点不该判非法: %v", err)
	}
	if c.Nodes == nil {
		t.Fatal("零节点应当归一成空切片而不是 nil，写 yaml 时才不会变成 nodes: null")
	}
}

// 没有 admin_token 仍然必须报错：那才是真的进不去。
func TestFinalize_RequiresAdminToken(t *testing.T) {
	c := &Config{SourcePath: filepath.Join(t.TempDir(), "nodes.yaml")}
	if err := c.finalize(); err == nil {
		t.Fatal("缺 admin_token 必须报错")
	}
}

// Save 落盘的东西必须能被 Load 读回来。写盘成功、重载失败是最坏的一种状态。
func TestSave_ValidatesBeforeWriting(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("acl.Harden 收走了读权限（Windows 非管理员），跳过需要写回配置的用例")
	}
	dir := t.TempDir()
	c := &Config{
		AdminToken: "admin-test",
		StateDir:   dir,
		SourcePath: filepath.Join(dir, "nodes.yaml"),
		Nodes:      []NodeConfig{{ID: "n1", Token: "tok0000000000000000000", MaxSlots: 1}},
	}
	if err := c.Save(); err != nil {
		t.Fatalf("合法配置应当写成功: %v", err)
	}
	got, err := Load(c.SourcePath)
	if err != nil {
		t.Fatalf("自己写的配置读不回来: %v", err)
	}
	if _, ok := got.Node("n1"); !ok {
		t.Fatal("节点丢了")
	}
}

// 「登记后 12 小时没接入」是默认回收期限；显式配的 0 也走这个默认。
func TestPendingTTLDefaultIs12h(t *testing.T) {
	c := &Config{}
	if got := c.PendingTTL(); got != 12*time.Hour {
		t.Fatalf("默认 PendingTTL = %v，期望 12h", got)
	}
	c.Defaults.PendingTTLHours = -1
	if got := c.PendingTTL(); got != 0 {
		t.Fatalf("负数应关闭回收，实际 %v", got)
	}
}
