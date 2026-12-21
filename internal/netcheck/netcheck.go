// Package netcheck 检查 hub 本机的固定公网地址条件。
//
// CheckFixedPublicIPv4 是 hub 门槛：确认机器有固定公网 IPv4（网卡静态全局地址或
// 云厂商实例元数据）。CheckFixedIPv4 只看默认出口网卡的静态配置，不能当作
// 「有公网 IP」的依据（云主机 VPC 网卡常是 DHCP，代理 TUN 又会假装静态）。
package netcheck

import (
	"fmt"
	"net"
	"strings"
)

// Verdict 是一次地址自检的结论。
type Verdict string

const (
	Static  Verdict = "static"
	Dynamic Verdict = "dynamic"
	Unknown Verdict = "unknown"
)

// Address 是一块网卡上的一个 IPv4 地址及其配置方式。
type Address struct {
	Interface string  `json:"interface"`
	IPv4      string  `json:"ipv4"`
	Default   bool    `json:"default,omitempty"`
	Verdict   Verdict `json:"verdict"`
	Evidence  string  `json:"evidence,omitempty"`
}

// Report 是整机自检结果。默认出口网卡上的地址优先。
type Report struct {
	Verdict   Verdict   `json:"verdict"`
	Addresses []Address `json:"addresses,omitempty"`
	Summary   string    `json:"summary"`
}

// OK 只有明确确认是静态地址时才为真。
func (r Report) OK() bool { return r.Verdict == Static }

// summarize 把逐地址结果收敛成整机结论：默认出口网卡优先，没有默认路由时
// 退到第一个地址。多网卡只看主出口，避免 docker0 这类桥接地址干扰。
func summarize(addrs []Address) Report {
	rep := Report{Verdict: Unknown, Addresses: addrs}
	if len(addrs) == 0 {
		rep.Summary = "固定 IP 自检未通过：没有找到可用的 IPv4 地址"
		return rep
	}
	pick := addrs[0]
	for _, a := range addrs {
		if a.Default {
			pick = a
			break
		}
	}
	rep.Verdict = pick.Verdict
	switch pick.Verdict {
	case Static:
		rep.Summary = fmt.Sprintf("固定 IP 自检通过：%s %s 是静态地址（%s）", pick.Interface, pick.IPv4, pick.Evidence)
	case Dynamic:
		rep.Summary = fmt.Sprintf("固定 IP 自检未通过：%s %s 是 DHCP 动态地址（%s）", pick.Interface, pick.IPv4, pick.Evidence)
	default:
		rep.Verdict = Unknown
		rep.Summary = fmt.Sprintf("固定 IP 自检无法确认：%s %s 没有找到静态地址配置", pick.Interface, pick.IPv4)
	}
	return rep
}

// Failed 是没有查到任何网络信息时的固定格式。
func Failed(detail string) Report {
	s := "固定 IP 自检无法确认："
	if detail != "" {
		s += detail
	} else {
		s += "没有拿到网络信息"
	}
	return Report{Verdict: Unknown, Summary: s}
}

// IsLoopbackHost 判断 hub init 的 --listen 是否只绑回环地址：本机试跑不需要固定 IP。
func IsLoopbackHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
