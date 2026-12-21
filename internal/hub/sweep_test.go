package hub

import (
	"context"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

// 判定逻辑本身是纯函数，先在所有平台上钉死。
func TestPendingExpired(t *testing.T) {
	now := time.Now()
	ttl := 72 * time.Hour
	connected := map[string]struct{}{"real": {}}

	cases := []struct {
		name string
		nc   *NodeConfig
		want bool
	}{
		{"刚登记", &NodeConfig{ID: "new", CreatedAt: now.Add(-1 * time.Hour)}, false},
		{"超过 TTL 未连过", &NodeConfig{ID: "ghost", CreatedAt: now.Add(-100 * time.Hour)}, true},
		{"超过 TTL 但连过", &NodeConfig{ID: "real", CreatedAt: now.Add(-100 * time.Hour)}, false},
		{"升级前的老节点没有登记时间", &NodeConfig{ID: "old"}, false},
		{"指针为空", nil, false},
	}
	for _, c := range cases {
		if got := pendingExpired(c.nc, connected, now, ttl); got != c.want {
			t.Errorf("%s: pendingExpired=%v，期望 %v", c.name, got, c.want)
		}
	}
	if pendingExpired(&NodeConfig{ID: "ghost", CreatedAt: now.Add(-100 * time.Hour)}, connected, now, 0) {
		t.Error("ttl<=0 表示关闭回收，不该判过期")
	}
}

// 端到端：真的从配置里删掉。需要能读回被 acl 收紧过的 nodes.yaml。
func TestSweepPending_RemovesNeverConnectedAfterTTL(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过需要写回配置的用例")
	}
	srv, _, _ := testHub(t, NodeConfig{
		ID: "ghost", Token: "ghosttoken000000000000", MaxSlots: 1,
		CreatedAt: time.Now().Add(-100 * time.Hour),
	})
	if _, ok := srv.config().Node("ghost"); !ok {
		t.Fatal("前置条件不成立：节点应当在配置里")
	}

	srv.sweepPending(context.Background())

	if _, ok := srv.config().Node("ghost"); ok {
		t.Fatal("超过 TTL 且从未连接过的节点应被回收")
	}
}

// 连过一次的就是真机器了，关机三个月也不回收。
func TestSweepPending_KeepsConnectedNode(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{
		ID: "real", Token: "realtoken000000000000", MaxSlots: 1,
		CreatedAt: time.Now().Add(-100 * time.Hour),
	})
	if err := st.UpsertNode(context.Background(), protocol.NodeView{NodeID: "real", Hostname: "h"}); err != nil {
		t.Fatal(err)
	}

	srv.sweepPending(context.Background())

	if _, ok := srv.config().Node("real"); !ok {
		t.Fatal("连接过的节点不该被回收")
	}
}

// 升级前就登记的老节点没有 created_at，不能因为零值就被当成过期。
func TestSweepPending_ZeroCreatedAtNeverExpires(t *testing.T) {
	srv, _, _ := testHub(t, NodeConfig{ID: "old", Token: "oldtoken000000000000", MaxSlots: 1})

	srv.sweepPending(context.Background())

	if _, ok := srv.config().Node("old"); !ok {
		t.Fatal("没有登记时间的节点应永久保留")
	}
}
