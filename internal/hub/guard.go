package hub

import (
	"regexp"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
)

// Thresholds 是调度判定的全部外部输入，来自 nodes.yaml 的 defaults。
type Thresholds struct {
	HeartbeatGrace time.Duration
	CPUHighPct     float64
	MinRAMMB       int64
	MinDiskMB      int64
}

// DefaultThresholds 与 config.finalize 的兜底保持一致，供测试直接构造。
func DefaultThresholds() Thresholds {
	return Thresholds{
		HeartbeatGrace: 45 * time.Second,
		CPUHighPct:     60,
		MinRAMMB:       512,
		MinDiskMB:      500,
	}
}

// 拒绝原因。给日志、给 CLI 报错、给测试断言，都用同一套词。
const (
	ReasonOffline      = "offline"
	ReasonStale        = "heartbeat_stale"
	ReasonDraining     = "draining"
	ReasonDisabled     = "disabled"
	ReasonMetered      = "metered"
	ReasonNoOverflow   = "no_overflow"
	ReasonNotInPool    = "not_in_pool"
	ReasonOSMismatch   = "os_mismatch"
	ReasonOSUnknown    = "os_unknown"
	ReasonSlotsFull    = "slots_full"
	ReasonCPUHigh      = "cpu_high"
	ReasonRAMLow       = "ram_low"
	ReasonDiskLow      = "disk_low"
	ReasonAdminUnknown = "admin_state_unknown"
)

// CanDispatchDirect 判定「定点派发」（farm run --node X）能不能落到这台机器。
// 只看活着、没停用、有空槽、有磁盘——计费节点照样可以定点运维。
func CanDispatchDirect(nc *NodeConfig, v protocol.NodeView, running int, now time.Time, th Thresholds) (bool, string) {
	if v.ConnStatus != protocol.Online {
		return false, ReasonOffline
	}
	if stale(v, now, th) {
		return false, ReasonStale
	}
	switch v.AdminState.OrDefault() {
	case protocol.AdminEnabled:
	case protocol.AdminDraining:
		return false, ReasonDraining
	case protocol.AdminDisabled:
		return false, ReasonDisabled
	default:
		return false, ReasonAdminUnknown
	}
	if running >= slotLimit(nc) {
		return false, ReasonSlotsFull
	}
	if v.DiskAvailM > 0 && v.DiskAvailM < th.MinDiskMB {
		return false, ReasonDiskLow
	}
	return true, ""
}

// CanDispatchPool 判定「池派发 / 自动抢单」。在定点规则之上再加计费、池成员、
// CPU/内存三道。
//
// 这里**不再要求 allow_overflow**：那个字段以前同时承担「能不能进池」和「能不能
// 超槽位」两件事，结果是任何 allow_overflow=false 的节点永远抢不到活，连池都进不去。
// 现在职责分开：进池只看 pools 非空 + 不是计费节点；allow_overflow 只管槽位上限（见 slotLimit）。
func CanDispatchPool(nc *NodeConfig, v protocol.NodeView, pool string, running int, now time.Time, th Thresholds) (bool, string) {
	return CanDispatchPoolForClient(nc, v, pool, running, now, th, "")
}

// CanDispatchPoolForClient 在池派发规则上再要求提交端与节点同系统。
// clientOS 为空表示调用方没提供系统信息（仅供旧 API/单测兼容）；
// 正常 CLI 提交 pool 任务时一定会带 runtime.GOOS，hub 会拒绝缺省值。
func CanDispatchPoolForClient(nc *NodeConfig, v protocol.NodeView, pool string, running int, now time.Time, th Thresholds, clientOS string) (bool, string) {
	if ok, reason := CanDispatchDirect(nc, v, running, now, th); !ok {
		return false, reason
	}
	if nc.Metered {
		return false, ReasonMetered
	}
	// pool="*" 是自动派发的通配池：只要节点进了任意一个池就算成员。
	// 空池名沿用旧语义（也要求节点在某个池里）。
	if pool == "" || pool == "*" {
		if len(nc.Pools) == 0 {
			return false, ReasonNotInPool
		}
	} else {
		in := false
		for _, p := range nc.Pools {
			if p == pool {
				in = true
				break
			}
		}
		if !in {
			return false, ReasonNotInPool
		}
	}
	if clientOS != "" {
		nodeOS := strings.ToLower(strings.TrimSpace(v.OS))
		if nodeOS == "" {
			return false, ReasonOSUnknown
		}
		if nodeOS != strings.ToLower(strings.TrimSpace(clientOS)) {
			return false, ReasonOSMismatch
		}
	}
	if v.CPUPct >= th.CPUHighPct {
		return false, ReasonCPUHigh
	}
	if v.RAMAvailM > 0 && v.RAMAvailM < th.MinRAMMB {
		return false, ReasonRAMLow
	}
	return true, ""
}

func stale(v protocol.NodeView, now time.Time, th Thresholds) bool {
	if v.LastSeenAt.IsZero() {
		return true
	}
	return now.Sub(v.LastSeenAt) > th.HeartbeatGrace
}

func maxSlots(nc *NodeConfig) int {
	if nc == nil || nc.MaxSlots <= 0 {
		return 1
	}
	return nc.MaxSlots
}

// slotLimit 是真正生效的并发上限：allow_overflow 只在这里起作用，
// 语义收窄成「允许再多跑 1 个」，不是无限。以前这个字段被拿去当「能不能进池」的
// 门票，两件事混在一个开关里，才会出现「配了池却永远不派活」。
func slotLimit(nc *NodeConfig) int {
	n := maxSlots(nc)
	if nc != nil && nc.AllowOverflow {
		n++
	}
	return n
}

// ---------------------------------------------------------------------------
// 脱敏
// ---------------------------------------------------------------------------

// Redact 是历史入口，实际规则在 internal/redact。保留这个包装，
// 让 hub 内已有的审计/危险命令门禁调用点不用全部改签名。
func Redact(s string) string {
	return redact.Text(s)
}

// ---------------------------------------------------------------------------
// 高危命令
// ---------------------------------------------------------------------------

type dangerRule struct {
	label string
	re    *regexp.Regexp
}

// r 统一加 (?i)，规则文本本身不用重复写标志。
func r(p string) *regexp.Regexp { return regexp.MustCompile("(?i)" + p) }

// 定位：防手滑的标签，不是安全边界。命中只要求 --yes 确认 + 留审计，
// 绕过方式很多（变量拼接、编码、别名），别指望它挡住有意的操作。
// 取舍原则：宁可漏一点，也不要大面积误伤——误伤会让人养成「反正加 --yes」的习惯。
var dangerRules = []dangerRule{
	{"递归删除根", r(`\brm\s+(-[a-z]*[rf][a-z]*\s+)+(/|/\*|~)(\s|$)`)},
	{"格式化文件系统", r(`\bmkfs(\.\w+)?\s`)},
	{"擦除设备签名", r(`\bwipefs\b`)},
	// 只认真正的块设备。of=/dev/null 是丢弃输出的常用写法，不该拦。
	{"裸写块设备", r(`\bdd\b[^\n]*\bof=/dev/(sd[a-z]|hd[a-z]|vd[a-z]|xvd|nvme\d|mmcblk\d|disk\d|rdisk\d|mapper/|loop\d)`)},
	{"格式化磁盘", r(`\bformat\s+[a-z]:`)},
	{"格式化卷", r(`\bformat-volume\b`)},
	{"清空磁盘", r(`\b(clear-disk|initialize-disk)\b`)},
	{"分区操作", r(`\bdiskpart\b`)},
	// 两种参数顺序都要拦：-Recurse 在前、盘根在后，或者反过来。
	{"删除盘根", r(`Remove-Item[^\n]*-Recurse[^\n]*\b[a-z]:\\(\s|$|")`)},
	{"删除盘根", r(`Remove-Item[^\n]*\b[a-z]:\\(\s|$|")[^\n]*-Recurse`)},
	{"关停主机", r(`\b(stop-computer|restart-computer)\b`)},
	{"关停主机", r(`\bshutdown\s+(-[a-z]+\s+)*/(s|r|p)\b`)},
	// Linux 侧：reboot / halt / poweroff / init 0|6 只认命令位（行首、; & | 之后、sudo 之后），
	// 免得 grep reboot.log 这种也算。
	{"关停主机", r(`(^|[;&|])\s*(sudo\s+)?(reboot|halt|poweroff|init\s+[06])\b`)},
	{"关停主机", r(`\bsystemctl\s+(reboot|poweroff|halt|kexec)\b`)},
	// shutdown -h now / -r / -P / now / +5：补上旧规则只认 /s /r /p 的漏。
	{"关停主机", r(`\bshutdown\s+(-[a-z]+\s+)*(-[a-z]*[hrRP]|now|\+?\d+)\b`)},
	{"清空防火墙", r(`\biptables\s+(-F|--flush)\b`)},
	{"清空防火墙", r(`\bnft\s+flush\s+ruleset\b`)},
	{"关闭防火墙", r(`\bufw\s+disable\b`)},
	{"删库", r(`\b(DROP|TRUNCATE)\s+(DATABASE|TABLE|SCHEMA)\b`)},
	{"fork 炸弹", r(`:\(\)\s*\{.*\};\s*:`)},
	{"覆写引导", r(`\bbcdedit\b`)},
	{"清空卷影副本", r(`\bvssadmin\s+delete\b`)},
}

// CheckDangerous 返回命中的规则名。空串表示没命中。
func CheckDangerous(cmd string) string {
	for _, r := range dangerRules {
		if r.re.MatchString(cmd) {
			return r.label
		}
	}
	return ""
}

// TrimForAudit 把命令裁到固定长度并脱敏。
func TrimForAudit(cmd string, n int) string {
	cmd = Redact(strings.TrimSpace(cmd))
	if len(cmd) <= n {
		return cmd
	}
	return cmd[:n] + "…"
}
