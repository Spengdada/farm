package agent

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
)

// collectNetworkSignature 把「当前有哪些网卡、各自有哪些非回环地址」压成一个字符串。
// 切 WiFi、插拔网线、EasyTier TUN 起落都会让它变化。
func collectNetworkSignature() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "err:" + err.Error()
	}
	parts := make([]string, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		ips := make([]string, 0, len(addrs))
		for _, a := range addrs {
			ip, _, err := net.ParseCIDR(a.String())
			if err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			ips = append(ips, ip.String())
		}
		sort.Strings(ips)
		parts = append(parts, fmt.Sprintf("%d:%s:%s:%s",
			iface.Index, iface.Name, iface.HardwareAddr.String(), strings.Join(ips, ",")))
	}
	sort.Strings(parts)
	return strings.Join(parts, "|")
}

// 这两个变量只为了测试能缩短等待；生产值就是 5 秒采样 / 2 秒稳定期。
var (
	netWatchInterval = 5 * time.Second
	netWatchSettle   = 2 * time.Second
	networkSignature = collectNetworkSignature
)

// watchNetwork 每 5 秒对比一次网卡集合。变化后等 2 秒让系统稳定，
// 再把当前 WSS 连接关掉，让 Run 循环立刻重连，而不是等 90 秒读超时。
func (a *Agent) watchNetwork(ctx context.Context, onChange func()) {
	base := networkSignature()
	t := time.NewTicker(netWatchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		sig := networkSignature()
		if sig == base {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(netWatchSettle):
		}
		latest := networkSignature()
		base = latest
		if latest == sig {
			a.log.Info("检测到网卡变化，主动断开 hub 连接", "before", shortSig(sig), "after", shortSig(latest))
			onChange()
		}
	}
}

// shortSig 只用于日志，避免把完整地址表刷进日志。
func shortSig(s string) string {
	if len(s) <= 160 {
		return s
	}
	return s[:160] + "..."
}
