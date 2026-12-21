package hub

import (
	"testing"
	"time"

	"github.com/spengdada/farm/internal/protocol"
)

func testNode(mut func(*NodeConfig)) *NodeConfig {
	nc := &NodeConfig{
		ID:            "n1",
		Token:         "tok",
		Pools:         []string{"build"},
		AllowOverflow: true,
		MaxSlots:      2,
		AllowedDirs:   []string{`D:\farm-work`},
	}
	if mut != nil {
		mut(nc)
	}
	return nc
}

func testView(mut func(*protocol.NodeView)) protocol.NodeView {
	v := protocol.NodeView{
		NodeID:     "n1",
		ConnStatus: protocol.Online,
		AdminState: protocol.AdminEnabled,
		CPUPct:     10,
		RAMAvailM:  4096,
		DiskAvailM: 50000,
		LastSeenAt: time.Now(),
	}
	if mut != nil {
		mut(&v)
	}
	return v
}

func TestCanDispatchPool_HappyPath(t *testing.T) {
	ok, reason := CanDispatchPool(testNode(nil), testView(nil), "build", 0, time.Now(), DefaultThresholds())
	if !ok {
		t.Fatalf("应当可派发，实际被拒: %s", reason)
	}
}

func TestCanDispatchPoolForClient_RequiresSameOS(t *testing.T) {
	th := DefaultThresholds()
	v := testView(func(v *protocol.NodeView) { v.OS = "windows" })
	if ok, reason := CanDispatchPoolForClient(testNode(nil), v, "build", 0, time.Now(), th, "windows"); !ok {
		t.Fatalf("同系统应放行: %s", reason)
	}
	if ok, reason := CanDispatchPoolForClient(testNode(nil), v, "build", 0, time.Now(), th, "linux"); ok || reason != ReasonOSMismatch {
		t.Fatalf("跨系统应拒，实际 ok=%v reason=%s", ok, reason)
	}
	v.OS = ""
	if ok, reason := CanDispatchPoolForClient(testNode(nil), v, "build", 0, time.Now(), th, "windows"); ok || reason != ReasonOSUnknown {
		t.Fatalf("节点 OS 未知应拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCanDispatchPool_RejectsMetered(t *testing.T) {
	ok, reason := CanDispatchPool(testNode(func(n *NodeConfig) { n.Metered = true }), testView(nil), "build", 0, time.Now(), DefaultThresholds())
	if ok || reason != ReasonMetered {
		t.Fatalf("计费节点必须被拒，实际 ok=%v reason=%s", ok, reason)
	}
}

// 通配池 "*" 是「自动派发」用的：节点只要在任意池里就算成员，
// 但仍然受计费、在线、同系统、CPU/内存这些既有规则约束。
func TestCanDispatchPoolForClient_WildcardAnyPool(t *testing.T) {
	th := DefaultThresholds()
	win := testView(func(v *protocol.NodeView) { v.OS = "windows" })

	if ok, reason := CanDispatchPoolForClient(testNode(nil), win, "*", 0, time.Now(), th, "windows"); !ok {
		t.Fatalf("任意池成员应被通配池接受，实际被拒: %s", reason)
	}

	noPool := testNode(func(n *NodeConfig) { n.Pools = nil })
	if ok, reason := CanDispatchPoolForClient(noPool, win, "*", 0, time.Now(), th, "windows"); ok || reason != ReasonNotInPool {
		t.Fatalf("没进任何池的节点应被拒，实际 ok=%v reason=%s", ok, reason)
	}

	metered := testNode(func(n *NodeConfig) { n.Metered = true })
	if ok, reason := CanDispatchPoolForClient(metered, win, "*", 0, time.Now(), th, "windows"); ok || reason != ReasonMetered {
		t.Fatalf("通配池也必须跳过计费节点，实际 ok=%v reason=%s", ok, reason)
	}

	linux := testView(func(v *protocol.NodeView) { v.OS = "linux" })
	if ok, reason := CanDispatchPoolForClient(testNode(nil), linux, "*", 0, time.Now(), th, "windows"); ok || reason != ReasonOSMismatch {
		t.Fatalf("通配池也必须同系统，实际 ok=%v reason=%s", ok, reason)
	}

	full := testNode(func(n *NodeConfig) { n.MaxSlots = 2; n.AllowOverflow = false })
	if ok, reason := CanDispatchPoolForClient(full, win, "*", 2, time.Now(), th, "windows"); ok || reason != ReasonSlotsFull {
		t.Fatalf("通配池也不能超槽位，实际 ok=%v reason=%s", ok, reason)
	}
}

// allow_overflow 不再影响「能不能进池」——它只管槽位上限。这条锁住那次语义拆分：
// 以前 allow_overflow=false 的节点连池都进不去，才会出现「配了池却永远不派活」。
func TestCanDispatchPool_IgnoresOverflowFlag(t *testing.T) {
	ok, reason := CanDispatchPool(testNode(func(n *NodeConfig) { n.AllowOverflow = false }), testView(nil), "build", 0, time.Now(), DefaultThresholds())
	if !ok {
		t.Fatalf("不接溢出的节点也应该能进池，实际被拒: %s", reason)
	}
}

func TestSlotLimit_OverflowAddsOneSlot(t *testing.T) {
	th := DefaultThresholds()
	plain := testNode(func(n *NodeConfig) { n.AllowOverflow = false; n.MaxSlots = 2 })
	if ok, reason := CanDispatchDirect(plain, testView(nil), 2, time.Now(), th); ok || reason != ReasonSlotsFull {
		t.Fatalf("max_slots=2 跑满 2 个应被拒，实际 ok=%v reason=%s", ok, reason)
	}
	if ok, reason := CanDispatchDirect(plain, testView(nil), 1, time.Now(), th); !ok {
		t.Fatalf("max_slots=2 跑 1 个应放行: %s", reason)
	}
	over := testNode(func(n *NodeConfig) { n.AllowOverflow = true; n.MaxSlots = 2 })
	if ok, reason := CanDispatchDirect(over, testView(nil), 2, time.Now(), th); !ok {
		t.Fatalf("接溢出的节点跑 2 个应放行: %s", reason)
	}
	if ok, reason := CanDispatchDirect(over, testView(nil), 3, time.Now(), th); ok || reason != ReasonSlotsFull {
		t.Fatalf("溢出也只多一个槽，跑 3 个应被拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCanDispatchPool_RejectsNotInPool(t *testing.T) {
	ok, reason := CanDispatchPool(testNode(nil), testView(nil), "other", 0, time.Now(), DefaultThresholds())
	if ok || reason != ReasonNotInPool {
		t.Fatalf("不在目标池的节点必须被拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCanDispatchPool_RejectsOffline(t *testing.T) {
	ok, reason := CanDispatchPool(testNode(nil), testView(func(v *protocol.NodeView) { v.ConnStatus = protocol.Offline }), "build", 0, time.Now(), DefaultThresholds())
	if ok || reason != ReasonOffline {
		t.Fatalf("离线节点必须被拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCanDispatchPool_RejectsStaleHeartbeat(t *testing.T) {
	v := testView(func(v *protocol.NodeView) { v.LastSeenAt = time.Now().Add(-3 * time.Minute) })
	ok, reason := CanDispatchPool(testNode(nil), v, "build", 0, time.Now(), DefaultThresholds())
	if ok || reason != ReasonStale {
		t.Fatalf("心跳过期必须被拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCanDispatch_RejectsDrainingAndDisabled(t *testing.T) {
	th := DefaultThresholds()
	v := testView(func(v *protocol.NodeView) { v.AdminState = protocol.AdminDraining })
	if ok, reason := CanDispatchDirect(testNode(nil), v, 0, time.Now(), th); ok || reason != ReasonDraining {
		t.Fatalf("排水中应拒，实际 ok=%v reason=%s", ok, reason)
	}
	v.AdminState = protocol.AdminDisabled
	if ok, reason := CanDispatchDirect(testNode(nil), v, 0, time.Now(), th); ok || reason != ReasonDisabled {
		t.Fatalf("已停用应拒，实际 ok=%v reason=%s", ok, reason)
	}
	// 空值按 ENABLED 处理，兼容老行
	v.AdminState = ""
	if ok, reason := CanDispatchDirect(testNode(nil), v, 0, time.Now(), th); !ok {
		t.Fatalf("空管理状态应按 ENABLED，实际被拒: %s", reason)
	}
}

func TestCanDispatchDirect_AllowsMetered(t *testing.T) {
	// 计费节点不参与池，但定点运维必须可用，否则 4G 机器变砖。
	ok, reason := CanDispatchDirect(testNode(func(n *NodeConfig) { n.Metered = true }), testView(nil), 0, time.Now(), DefaultThresholds())
	if !ok {
		t.Fatalf("定点派发不应因计费被拒，实际: %s", reason)
	}
}

func TestCanDispatch_RejectsSlotsFull(t *testing.T) {
	// 不接溢出的节点：跑满 max_slots 就拒
	plain := testNode(func(n *NodeConfig) { n.MaxSlots = 2; n.AllowOverflow = false })
	if ok, reason := CanDispatchDirect(plain, testView(nil), 2, time.Now(), DefaultThresholds()); ok || reason != ReasonSlotsFull {
		t.Fatalf("槽位满应拒，实际 ok=%v reason=%s", ok, reason)
	}
	// 接溢出的节点：max_slots+1 才是上限
	over := testNode(func(n *NodeConfig) { n.MaxSlots = 2; n.AllowOverflow = true })
	if ok, reason := CanDispatchDirect(over, testView(nil), 3, time.Now(), DefaultThresholds()); ok || reason != ReasonSlotsFull {
		t.Fatalf("溢出槽也用满应拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCanDispatch_RejectsLowDisk(t *testing.T) {
	v := testView(func(v *protocol.NodeView) { v.DiskAvailM = 10 })
	if ok, reason := CanDispatchDirect(testNode(nil), v, 0, time.Now(), DefaultThresholds()); ok || reason != ReasonDiskLow {
		t.Fatalf("磁盘不足应拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCanDispatchPool_RejectsHighCPUAndLowRAM(t *testing.T) {
	th := DefaultThresholds()
	v := testView(func(v *protocol.NodeView) { v.CPUPct = 95 })
	if ok, reason := CanDispatchPool(testNode(nil), v, "build", 0, time.Now(), th); ok || reason != ReasonCPUHigh {
		t.Fatalf("CPU 高应拒，实际 ok=%v reason=%s", ok, reason)
	}
	v = testView(func(v *protocol.NodeView) { v.RAMAvailM = 64 })
	if ok, reason := CanDispatchPool(testNode(nil), v, "build", 0, time.Now(), th); ok || reason != ReasonRAMLow {
		t.Fatalf("内存低应拒，实际 ok=%v reason=%s", ok, reason)
	}
}

func TestCheckDangerous(t *testing.T) {
	bad := []string{
		"rm -rf /",
		"Remove-Item -Recurse -Force C:\\",
		"Remove-Item -Path C:\\ -Recurse -Force",
		"Stop-Computer",
		"Restart-Computer -Force",
		"format d:",
		"Format-Volume -DriveLetter D",
		"Clear-Disk -Number 1",
		"mkfs.ext4 /dev/sdb1",
		"wipefs -a /dev/sdb",
		"dd if=/dev/zero of=/dev/sda",
		"dd if=x.img of=/dev/nvme0n1",
		"DROP DATABASE farm",
		"drop table users",
		"truncate table jobs",
		"reboot",
		"sudo reboot",
		"cd /tmp; reboot",
		"halt -f",
		"poweroff",
		"systemctl reboot",
		"systemctl poweroff",
		"shutdown -h now",
		"shutdown -r +5",
		"shutdown now",
		"shutdown /s /t 0",
		"iptables -F",
		"iptables --flush",
		"nft flush ruleset",
		"ufw disable",
		"bcdedit /set {default} recoveryenabled No",
		"vssadmin delete shadows /all",
		"diskpart",
	}
	for _, c := range bad {
		if CheckDangerous(c) == "" {
			t.Errorf("应命中高危规则: %s", c)
		}
	}
	good := []string{
		"Get-ChildItem D:\\farm-work",
		"go build ./...",
		"farm run --node master \"Get-Process\"",
		"rm -rf ./bin",
		"Remove-Item D:\\farm-work\\x.log -Force",
		"Remove-Item D:\\farm-work\\tmp -Recurse",
		// 丢弃输出不该被当成写盘
		"dd if=/dev/zero of=/dev/null bs=1M count=10",
		// 日志里带 reboot 字样不该被拦
		"grep -c reboot /var/log/messages",
		"cat reboot.log",
		"systemctl status reboot.target",
		"systemctl restart farm-agent",
		// 命令文本里出现 SQL 关键字会误伤，这是已知取舍（见 docs 坑 6），不算 bug
		"psql -c \"select count(*) from jobs\"",
		"journalctl -u farm-agent -n 50",
	}
	for _, c := range good {
		if label := CheckDangerous(c); label != "" {
			t.Errorf("不该命中 %q，命中规则 %s", c, label)
		}
	}
}

func TestRedact(t *testing.T) {
	cases := []string{
		`farm run --node x "--token abcdefgh12345678"`,
		`Authorization: Bearer deadbeefcafebabe`,
		`token = "0123456789abcdef0123"`,
		`password=hunter2`,
		`api_key: abcdef123456`,
		`-----BEGIN RSA PRIVATE KEY-----`,
		`deadbeefdeadbeefdeadbeefdeadbeef`,
	}
	for _, c := range cases {
		got := Redact(c)
		if got == c {
			t.Errorf("未脱敏: %s", c)
		}
	}
}
