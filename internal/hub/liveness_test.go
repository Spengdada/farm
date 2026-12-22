package hub

import (
	"context"
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

func TestNoteHeartbeatSkipsUnchangedDBWrites(t *testing.T) {
	srv, _, st := testHub(t, NodeConfig{ID: "n1", Token: "t1"})
	ctx := context.Background()
	if err := st.UpsertNode(ctx, protocol.NodeView{NodeID: "n1", Hostname: "n1", OS: "linux"}); err != nil {
		t.Fatal(err)
	}
	srv.forgetLive("n1")

	m := protocol.Metrics{CPUPct: 10, RAMAvailM: 1024, DiskAvailM: 4096}
	if err := srv.noteHeartbeat(ctx, "n1", m, true); err != nil {
		t.Fatal(err)
	}
	v1, _ := st.GetNode(ctx, "n1")
	if v1.CPUPct != 10 || !v1.Eligible {
		t.Fatalf("第一次心跳应落库，实际 cpu=%v elig=%v", v1.CPUPct, v1.Eligible)
	}

	time.Sleep(20 * time.Millisecond)
	m2 := protocol.Metrics{CPUPct: 12, RAMAvailM: 1030, DiskAvailM: 4100}
	if err := srv.noteHeartbeat(ctx, "n1", m2, true); err != nil {
		t.Fatal(err)
	}
	v2, _ := st.GetNode(ctx, "n1")
	if !v2.LastSeenAt.Equal(v1.LastSeenAt) || v2.CPUPct != v1.CPUPct {
		t.Fatal("小幅心跳变化应只存内存，不应写库")
	}
	// 调度/列表读路径要能看见内存里的新值。
	srv.applyLive(&v2)
	if v2.CPUPct != 12 || !v2.LastSeenAt.After(v1.LastSeenAt) {
		t.Fatalf("applyLive 应补上内存心跳，实际 cpu=%v last=%v", v2.CPUPct, v2.LastSeenAt)
	}

	m3 := m2
	m3.CPUPct = 60
	if err := srv.noteHeartbeat(ctx, "n1", m3, true); err != nil {
		t.Fatal(err)
	}
	v3, _ := st.GetNode(ctx, "n1")
	if v3.CPUPct != 60 {
		t.Fatalf("明显变化应立即落库，实际 cpu=%v", v3.CPUPct)
	}
}

func TestMetricsSignificantChange(t *testing.T) {
	a := protocol.Metrics{CPUPct: 10, RAMAvailM: 1000, DiskAvailM: 10000}
	if metricsSignificantChange(a, protocol.Metrics{CPUPct: 15, RAMAvailM: 1020, DiskAvailM: 10010}) {
		t.Fatal("小幅变化不应算显著")
	}
	if !metricsSignificantChange(a, protocol.Metrics{CPUPct: 21, RAMAvailM: 1000, DiskAvailM: 10000}) {
		t.Fatal("CPU 变化 11 应算显著")
	}
}
