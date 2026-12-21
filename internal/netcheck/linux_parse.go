package netcheck

import (
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// parseIfcfgLinux 读 /etc/sysconfig/network-scripts/ifcfg-* 的 BOOTPROTO。
func parseIfcfgLinux(data string) (Verdict, string) {
	bootproto := ""
	hasAddr := false
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToUpper(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "BOOTPROTO":
			bootproto = strings.ToLower(v)
		case "IPADDR":
			hasAddr = v != ""
		}
	}
	switch bootproto {
	case "dhcp", "bootp":
		return Dynamic, "ifcfg BOOTPROTO=" + bootproto
	case "static", "none":
		if hasAddr {
			return Static, "ifcfg BOOTPROTO=" + bootproto
		}
		if bootproto == "static" {
			return Static, "ifcfg BOOTPROTO=static"
		}
	}
	if bootproto == "" && hasAddr {
		return Static, "ifcfg IPADDR"
	}
	return Unknown, ""
}

// parseDebianInterfaces 读 /etc/network/interfaces 的 iface <name> inet <method>。
func parseDebianInterfaces(data, iface string) (Verdict, string) {
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != "iface" || f[1] != iface {
			continue
		}
		switch strings.ToLower(f[3]) {
		case "dhcp":
			return Dynamic, "interfaces iface inet dhcp"
		case "static":
			return Static, "interfaces iface inet static"
		}
	}
	return Unknown, ""
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func netplanMatches(m map[string]any, iface string) bool {
	if mm := asMap(m["match"]); mm != nil {
		if name, ok := mm["name"].(string); ok && name == iface {
			return true
		}
	}
	return false
}

// parseNetplan 从 netplan yaml 里找这个网卡的 dhcp4 / addresses。
func parseNetplan(data []byte, iface string) (Verdict, string) {
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		return Unknown, ""
	}
	nw := asMap(root["network"])
	if nw == nil {
		return Unknown, ""
	}
	for _, section := range []string{"ethernets", "bonds", "bridges", "vlans"} {
		for id, raw := range asMap(nw[section]) {
			m := asMap(raw)
			if m == nil || (id != iface && !netplanMatches(m, iface)) {
				continue
			}
			if d, ok := m["dhcp4"].(bool); ok {
				if d {
					return Dynamic, "netplan dhcp4: true"
				}
				return Static, "netplan dhcp4: false"
			}
			if _, ok := m["addresses"]; ok {
				return Static, "netplan addresses"
			}
		}
	}
	return Unknown, ""
}

// parseINISections 是给 systemd-networkd / NetworkManager keyfile 用的最小 INI 解析。
func parseINISections(data string) map[string]map[string]string {
	out := map[string]map[string]string{}
	cur := ""
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			cur = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			if out[cur] == nil {
				out[cur] = map[string]string{}
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || cur == "" {
			continue
		}
		out[cur][strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return out
}

func nameListMatches(list, iface string) bool {
	for _, want := range strings.Fields(list) {
		if want == iface {
			return true
		}
		if strings.ContainsAny(want, "*?[]") {
			if ok, _ := filepath.Match(want, iface); ok {
				return true
			}
		}
	}
	return false
}

// parseNetworkd 读 systemd-networkd 的 .network 文件。
func parseNetworkd(data, iface string) (Verdict, string) {
	s := parseINISections(data)
	if s["match"] == nil || !nameListMatches(s["match"]["name"], iface) {
		return Unknown, ""
	}
	dhcp := strings.ToLower(s["network"]["dhcp"])
	switch dhcp {
	case "yes", "ipv4", "both":
		return Dynamic, "networkd DHCP=" + dhcp
	case "no":
		if s["network"]["address"] != "" {
			return Static, "networkd DHCP=no"
		}
	}
	if s["network"]["address"] != "" && dhcp == "" {
		return Static, "networkd Address="
	}
	return Unknown, ""
}

// parseNetworkManager 读 NetworkManager keyfile。
func parseNetworkManager(data, iface string) (Verdict, string) {
	s := parseINISections(data)
	conn := s["connection"]
	if conn == nil || conn["interface-name"] != iface {
		return Unknown, ""
	}
	switch strings.ToLower(s["ipv4"]["method"]) {
	case "auto":
		return Dynamic, "NetworkManager ipv4.method=auto"
	case "manual":
		return Static, "NetworkManager ipv4.method=manual"
	}
	return Unknown, ""
}

func parseDefaultRoute(data []byte) string {
	lines := strings.Split(string(data), "\n")
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) >= 8 && f[1] == "00000000" && f[7] == "00000000" {
			return f[0]
		}
	}
	return ""
}

func parseIPRouteProto(out, iface string) (Verdict, string) {
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, " dev "+iface+" ") && !strings.HasSuffix(strings.TrimSpace(line), " dev "+iface) {
			continue
		}
		switch {
		case strings.Contains(line, " proto dhcp "):
			return Dynamic, "ip route proto dhcp"
		case strings.Contains(line, " proto static "):
			return Static, "ip route proto static"
		}
	}
	return Unknown, ""
}

func leaseIndexPath(index int) string {
	return "/run/systemd/netif/leases/" + strconv.Itoa(index)
}
