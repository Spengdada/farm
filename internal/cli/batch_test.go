package cli

import (
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

func TestPoolFreeSlots(t *testing.T) {
	nodes := []protocol.NodeView{
		{NodeID: "a", OS: "linux", ConnStatus: protocol.Online, Pools: []string{"build"}, MaxSlots: 3, ActiveJobs: 1},
		{NodeID: "b", OS: "linux", ConnStatus: protocol.Online, Pools: []string{"build"}, MaxSlots: 2, ActiveJobs: 0},
		{NodeID: "c", OS: "windows", ConnStatus: protocol.Online, Pools: []string{"build"}, MaxSlots: 9},
		{NodeID: "d", OS: "linux", ConnStatus: protocol.Online, Pools: nil, MaxSlots: 9},
		{NodeID: "e", OS: "linux", ConnStatus: protocol.Online, Pools: []string{"build"}, MaxSlots: 2, Metered: true},
	}
	if got := poolFreeSlots(nodes, "build", "linux"); got != 4 {
		t.Fatalf("linux build 空闲槽位应为 4，实际 %d", got)
	}
	if got := poolFreeSlots(nodes, "*", "windows"); got != 9 {
		t.Fatalf("windows 通配池应为 9，实际 %d", got)
	}
}

func TestUpdatePathHelpers(t *testing.T) {
	if got := remoteJoin("windows", `D:\farm-work`, "farm.exe"); got != `D:\farm-work\farm.exe` {
		t.Fatalf("windows join: %s", got)
	}
	if got := remoteJoin("linux", "/var/lib/farm/work", "farm"); got != "/var/lib/farm/work/farm" {
		t.Fatalf("linux join: %s", got)
	}
	n := protocol.NodeView{OS: "linux", AllowedDirs: []string{"/tmp", "/var/lib/farm/work"}}
	if got := pickUpdateDir(n); got != "/var/lib/farm/work/.farm-update" {
		t.Fatalf("应优先 work 目录，实际 %s", got)
	}
}
