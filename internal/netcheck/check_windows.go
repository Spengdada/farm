//go:build windows

package netcheck

import (
	"encoding/json"
	"os/exec"
	"strings"
	"syscall"
)

// windowsCheckScript 用 PowerShell 读一遍 IPv4 地址、DHCP 状态与默认路由，
// 输出 JSON 数组；没有 PowerShell 的老系统才需要另找路，这里不兼容 XP。
const windowsCheckScript = `$OutputEncoding=[Console]::OutputEncoding=[Text.Encoding]::UTF8;` +
	`$ProgressPreference='SilentlyContinue';$ErrorActionPreference='SilentlyContinue';` +
	`$dhcp=@{};$up=@{};$def=@{};` +
	`Get-NetIPInterface -AddressFamily IPv4 | ForEach-Object { $i=[int]$_.InterfaceIndex; $dhcp[$i]=($_.Dhcp -eq 'Enabled'); $up[$i]=($_.ConnectionState -eq 'Connected') };` +
	`Get-NetRoute -AddressFamily IPv4 -DestinationPrefix '0.0.0.0/0' | ForEach-Object { $def[[int]$_.InterfaceIndex]=$true };` +
	`Get-NetIPAddress -AddressFamily IPv4 | Where-Object { $_.IPAddress -notlike '127.*' } | ForEach-Object { $i=[int]$_.InterfaceIndex; [pscustomobject]@{ifIndex=$i;alias=[string]$_.InterfaceAlias;ip=[string]$_.IPAddress;prefixLength=[int]$_.PrefixLength;prefixOrigin=[string]$_.PrefixOrigin;dhcp=[bool]$dhcp[$i];connected=[bool]$up[$i];default=[bool]$def[$i]} } | ConvertTo-Json -Compress`

type windowsIPRow struct {
	IfIndex      int    `json:"ifIndex"`
	Alias        string `json:"alias"`
	IP           string `json:"ip"`
	PrefixLength int    `json:"prefixLength"`
	PrefixOrigin string `json:"prefixOrigin"`
	Dhcp         bool   `json:"dhcp"`
	Connected    bool   `json:"connected"`
	Default      bool   `json:"default"`
}

// CheckFixedIPv4 在 Windows 上走同样的语义：看默认出口网卡的 PrefixOrigin 是不是 Manual。
func CheckFixedIPv4() Report {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", windowsCheckScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.Output()
	if err != nil {
		return Failed("PowerShell 网络查询失败: " + err.Error())
	}
	rows, err := decodeWindowsRows(out)
	if err != nil {
		return Failed("解析 Windows 网络信息失败: " + err.Error())
	}
	var addrs []Address
	for _, r := range rows {
		if !r.Connected || r.IP == "" || strings.HasPrefix(r.IP, "169.254.") || strings.HasPrefix(r.IP, "127.") {
			continue
		}
		a := Address{Interface: r.Alias, IPv4: r.IP, Default: r.Default}
		switch strings.ToLower(r.PrefixOrigin) {
		case "manual":
			a.Verdict = Static
			a.Evidence = "PrefixOrigin=Manual"
		case "dhcp":
			a.Verdict = Dynamic
			a.Evidence = "PrefixOrigin=Dhcp"
		default:
			if r.Dhcp {
				a.Verdict = Dynamic
				a.Evidence = "Dhcp=Enabled"
			} else {
				a.Verdict = Unknown
			}
		}
		if r.Dhcp && a.Verdict == Static {
			a.Verdict = Dynamic
			a.Evidence = "Dhcp=Enabled"
		}
		addrs = append(addrs, a)
	}
	return summarize(addrs)
}

func decodeWindowsRows(out []byte) ([]windowsIPRow, error) {
	b := strings.TrimSpace(string(out))
	if b == "" {
		return nil, nil
	}
	if strings.HasPrefix(b, "[") {
		var rows []windowsIPRow
		err := json.Unmarshal([]byte(b), &rows)
		return rows, err
	}
	var row windowsIPRow
	if err := json.Unmarshal([]byte(b), &row); err != nil {
		return nil, err
	}
	return []windowsIPRow{row}, nil
}
