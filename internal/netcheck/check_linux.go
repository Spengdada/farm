//go:build linux

package netcheck

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// CheckFixedIPv4 返回本机默认出口网卡的 IPv4 配置方式。
func CheckFixedIPv4() Report { return summarize(collectLinux()) }

func collectLinux() []Address {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	def := ""
	if b, err := os.ReadFile("/proc/net/route"); err == nil {
		def = parseDefaultRoute(b)
	}
	var out []Address
	for _, in := range ifs {
		if in.Flags&net.FlagUp == 0 || in.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := in.Addrs()
		if err != nil {
			continue
		}
		ip := firstIPv4(addrs)
		if ip == "" {
			continue
		}
		v, ev := classifyLinux(in.Name, in.Index)
		out = append(out, Address{
			Interface: in.Name, IPv4: ip, Default: in.Name == def, Verdict: v, Evidence: ev,
		})
	}
	return out
}

func firstIPv4(addrs []net.Addr) string {
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipn.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		return ip.String()
	}
	return ""
}

func classifyLinux(name string, index int) (Verdict, string) {
	var staticVerdict Verdict
	var staticEvidence string
	noteStatic := func(v Verdict, ev string) bool {
		if v == Dynamic {
			return true
		}
		if v == Static && staticVerdict == "" {
			staticVerdict, staticEvidence = v, ev
		}
		return false
	}

	for _, p := range []string{
		filepath.Join("/etc/sysconfig/network-scripts", "ifcfg-"+name),
		filepath.Join("/etc/network", "ifcfg-"+name),
	} {
		if b, err := os.ReadFile(p); err == nil {
			v, ev := parseIfcfgLinux(string(b))
			if noteStatic(v, ev) {
				return Dynamic, ev
			}
		}
	}
	if b, err := os.ReadFile("/etc/network/interfaces"); err == nil {
		v, ev := parseDebianInterfaces(string(b), name)
		if noteStatic(v, ev) {
			return Dynamic, ev
		}
	}
	if files, _ := filepath.Glob("/etc/netplan/*.yaml"); len(files) > 0 {
		for _, p := range files {
			if b, err := os.ReadFile(p); err == nil {
				v, ev := parseNetplan(b, name)
				if noteStatic(v, ev) {
					return Dynamic, ev
				}
			}
		}
	}
	if files, _ := filepath.Glob("/etc/systemd/network/*.network"); len(files) > 0 {
		for _, p := range files {
			if b, err := os.ReadFile(p); err == nil {
				v, ev := parseNetworkd(string(b), name)
				if noteStatic(v, ev) {
					return Dynamic, ev
				}
			}
		}
	}
	if files, _ := filepath.Glob("/etc/NetworkManager/system-connections/*.nmconnection"); len(files) > 0 {
		for _, p := range files {
			if b, err := os.ReadFile(p); err == nil {
				v, ev := parseNetworkManager(string(b), name)
				if noteStatic(v, ev) {
					return Dynamic, ev
				}
			}
		}
	}

	// 租约/租约进程存在，基本可以认定该网卡走 DHCP。
	for _, p := range []string{
		leaseIndexPath(index),
		"/var/lib/dhcp/dhclient." + name + ".leases",
		"/var/lib/dhclient/dhclient-" + name + ".leases",
		"/run/dhclient." + name + ".pid",
		"/var/run/dhclient." + name + ".pid",
		"/var/run/udhcpc." + name + ".pid",
	} {
		if _, err := os.Stat(p); err == nil {
			return Dynamic, "lease " + p
		}
	}

	if v, ev := linuxRouteProto(name); v != Unknown {
		return v, ev
	}
	if staticVerdict == Static {
		return Static, staticEvidence
	}
	return Unknown, ""
}

func linuxRouteProto(name string) (Verdict, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", "-4", "route", "show", "default").Output()
	if err != nil {
		return Unknown, ""
	}
	return parseIPRouteProto(string(out), name)
}
