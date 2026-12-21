package hub

import (
	"strings"

	"github.com/spengdada/farm/internal/protocol"
)

// 任务派发强度是给用户看的三个预设。它只决定池任务的权重：
//
//	低    固定 1（少派）
//	默认  按设备上报的 CPU 核数和内存自动算 1–4，设备上线后自动生效
//	高    固定 MaxWeight（这台机器性能好，多派）
//
// DispatchStrength 为空的老配置继续使用 Weight，升级不会悄悄改变老设备的派发。
const (
	DispatchStrengthLow     = "low"
	DispatchStrengthDefault = "default"
	DispatchStrengthHigh    = "high"
)

// normalizeDispatchStrength 统一大小写和首尾空白；未知值原样返回，交给校验报错。
func normalizeDispatchStrength(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// ValidDispatchStrength 判断配置/API 传来的强度值是否合法。空表示沿用旧 Weight。
func ValidDispatchStrength(raw string) bool {
	switch normalizeDispatchStrength(raw) {
	case "", DispatchStrengthLow, DispatchStrengthDefault, DispatchStrengthHigh:
		return true
	}
	return false
}

// EffectiveWeight 返回池任务调度真正使用的权重。
//
// 强度优先于 Weight；空强度是升级前的旧配置，继续用 Weight 不变。
func EffectiveWeight(nc *NodeConfig, view protocol.NodeView) int {
	if nc == nil {
		return DefaultWeight
	}
	switch normalizeDispatchStrength(nc.DispatchStrength) {
	case DispatchStrengthLow:
		return 1
	case DispatchStrengthHigh:
		return MaxWeight
	case DispatchStrengthDefault:
		return AutoDispatchWeight(view)
	}
	if nc.Weight < 1 {
		return DefaultWeight
	}
	if nc.Weight > MaxWeight {
		return MaxWeight
	}
	return nc.Weight
}

// AutoDispatchWeight 用设备上报的硬件规格粗估一个 1–4 的权重。
//
// 没有规格（还没连上、老 agent）时给 1，不影响排队；连上后下一次派发自动用新值。
// 不做 benchmark，因此 CPU 核数按逻辑核算、内存折半计入，够用且稳定。
func AutoDispatchWeight(view protocol.NodeView) int {
	if view.CPUCores <= 0 || view.RAMTotalM <= 0 {
		return DefaultWeight
	}
	ramGB := int(view.RAMTotalM / 1024)
	score := view.CPUCores*2 + ramGB/2
	switch {
	case score >= 64:
		return 4
	case score >= 24:
		return 3
	case score >= 10:
		return 2
	default:
		return 1
	}
}
