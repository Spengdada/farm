package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/storage"
)

func TestEffectiveWeightPresets(t *testing.T) {
	view := protocol.NodeView{CPUCores: 32, RAMTotalM: 64 * 1024} // score 64 + 32 = 96 -> auto 4
	tests := []struct {
		name     string
		strength string
		weight   int
		want     int
	}{
		{"legacy weight preserved", "", 7, 7},
		{"low", DispatchStrengthLow, 7, 1},
		{"high", DispatchStrengthHigh, 1, MaxWeight},
		{"default auto", DispatchStrengthDefault, 1, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nc := &NodeConfig{Weight: tt.weight, DispatchStrength: tt.strength}
			if got := EffectiveWeight(nc, view); got != tt.want {
				t.Fatalf("EffectiveWeight = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestAutoDispatchWeightStepsWithHardware(t *testing.T) {
	slow := protocol.NodeView{CPUCores: 2, RAMTotalM: 4 * 1024}   // score 4+2=6 -> 1
	mid := protocol.NodeView{CPUCores: 8, RAMTotalM: 16 * 1024}   // 16+8=24 -> 3
	fast := protocol.NodeView{CPUCores: 16, RAMTotalM: 64 * 1024} // 32+32=64 -> 4
	if got := AutoDispatchWeight(slow); got != 1 {
		t.Fatalf("slow auto weight = %d, want 1", got)
	}
	if got := AutoDispatchWeight(mid); got != 3 {
		t.Fatalf("mid auto weight = %d, want 3", got)
	}
	if got := AutoDispatchWeight(fast); got != 4 {
		t.Fatalf("fast auto weight = %d, want 4", got)
	}
	if got := AutoDispatchWeight(protocol.NodeView{}); got != 1 {
		t.Fatalf("missing specs auto weight = %d, want 1", got)
	}
}

func TestValidDispatchStrength(t *testing.T) {
	for _, ok := range []string{"", "low", "default", "high", " HIGH "} {
		if !ValidDispatchStrength(ok) {
			t.Fatalf("ValidDispatchStrength(%q) = false", ok)
		}
	}
	if ValidDispatchStrength("turbo") {
		t.Fatal("未知强度应判非法")
	}
}

func seedNodeHardware(t *testing.T, st *storage.Store, id string, cores int, ramMB int64) {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertNode(ctx, protocol.NodeView{
		NodeID: id, Hostname: id, OS: "linux", Arch: "amd64",
		CPUCores: cores, RAMTotalM: ramMB,
		Caps: protocol.BaselineCaps(), AgentVersion: "0.1.3", ProtoVersion: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateMetrics(ctx, id, protocol.Metrics{CPUPct: 1, RAMAvailM: ramMB / 2, DiskAvailM: 50000}, false); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchUsesHardwareForDefaultStrength(t *testing.T) {
	_, ts, st := testHub(t,
		NodeConfig{ID: "slow", Token: "t1", Pools: []string{"build"}, MaxSlots: 4, DispatchStrength: DispatchStrengthDefault},
		NodeConfig{ID: "fast", Token: "t2", Pools: []string{"build"}, MaxSlots: 4, DispatchStrength: DispatchStrengthDefault},
	)
	seedNodeHardware(t, st, "slow", 2, 4*1024)
	seedNodeHardware(t, st, "fast", 16, 64*1024)

	ctx := context.Background()
	for _, id := range []string{"slow", "fast"} {
		if _, err := st.CreateJob(ctx, storage.JobRecord{
			JobID: "run-" + id, TargetNode: id, Kind: protocol.KindShell, Cmd: "busy",
		}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := st.ClaimNext(ctx, id, 1, "lease-"+id); err != nil || !ok {
			t.Fatalf("预置运行任务失败: node=%s ok=%v err=%v", id, ok, err)
		}
	}

	code, raw := api(t, ts, http.MethodPost, "/v1/jobs", map[string]any{
		"pool": "build", "client_os": "linux", "kind": "shell", "cmd": "echo hi",
	})
	if code != http.StatusOK {
		t.Fatalf("池派发应成功，实际 %d: %s", code, raw)
	}
	var resp protocol.SubmitResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NodeID != "fast" {
		t.Fatalf("默认强度应选硬件更好的 fast，实际 %s", resp.NodeID)
	}
}
