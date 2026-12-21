package netcheck

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// PublicIPReport 是「这台机器是否有固定公网 IPv4」的自检结果。
//
// 只看网卡上的地址不够：云主机的公网 EIP 通常是 NAT 绑定，网卡上只有
// 10.x 的 VPC 内网地址；反过来，开了 Mihomo 之类代理的机器默认出口是
// 198.18.x.x 的 TUN 地址，看起来像公网，实际不是这台机器的地址。
// 这里只认两种证据：网卡上静态配置的全局 IPv4，或云厂商实例元数据里的公网 IP。
type PublicIPReport struct {
	OK      bool   `json:"ok"`
	IPv4    string `json:"ipv4,omitempty"`
	Source  string `json:"source,omitempty"`
	Summary string `json:"summary"`
}

// reservedIPv4 是 netip.IsGlobalUnicast 仍为 true、但不该当公网地址用的网段。
var reservedIPv4 = []netip.Prefix{
	mustPrefix("100.64.0.0/10"), // CGNAT
	mustPrefix("192.0.0.0/24"),
	mustPrefix("192.0.2.0/24"),
	mustPrefix("198.18.0.0/15"), // benchmark / 代理 TUN 常用
	mustPrefix("198.51.100.0/24"),
	mustPrefix("203.0.113.0/24"),
	mustPrefix("240.0.0.0/4"),
}

func mustPrefix(s string) netip.Prefix {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		panic(err)
	}
	return p
}

// IsPublicIPv4 判断 s 是否是可在互联网上直接路由的 IPv4 地址。
func IsPublicIPv4(s string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !addr.Is4() {
		return false
	}
	if addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	for _, p := range reservedIPv4 {
		if p.Contains(addr) {
			return false
		}
	}
	return addr.IsGlobalUnicast()
}

type cloudMetadataProbe struct {
	name        string
	url         string
	headerName  string
	headerValue string
}

// cloudMetadataProbes 只内置「公网 IP 由实例元数据直接给出」的入口。
// 外网回显（ifconfig.me 等）不能作为证据：它返回的是 NAT 出口 / 代理出口，
// 不是这台机器自己持有的公网 IP（本机走代理或 TUN 出口就是反例）。
var cloudMetadataProbes = []cloudMetadataProbe{
	{name: "腾讯云", url: "http://metadata.tencentyun.com/latest/meta-data/public-ipv4"},
	{name: "阿里云 EIP", url: "http://100.100.100.200/latest/meta-data/eipv4"},
	{name: "阿里云", url: "http://100.100.100.200/latest/meta-data/public-ipv4"},
	{name: "AWS", url: "http://169.254.169.254/latest/meta-data/public-ipv4"},
	{name: "GCP", url: "http://metadata.google.internal/computeMetadata/v1/instance/network-interfaces/0/access-configs/0/external-ip", headerName: "Metadata-Flavor", headerValue: "Google"},
}

func newMetadataClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			// 元数据地址必须直连；走用户代理只会拿到代理的出口信息。
			Proxy:             nil,
			DisableKeepAlives: true,
		},
	}
}

// probeCloudMetadata 并发试探，第一个返回合法公网 IPv4 的来源获胜。
func probeCloudMetadata(ctx context.Context, client *http.Client, probes []cloudMetadataProbe) (string, string) {
	type answer struct {
		ip     string
		source string
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	ch := make(chan answer, len(probes))
	for _, p := range probes {
		go func(p cloudMetadataProbe) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
			if err != nil {
				ch <- answer{}
				return
			}
			if p.headerName != "" {
				req.Header.Set(p.headerName, p.headerValue)
			}
			resp, err := client.Do(req)
			if err != nil {
				ch <- answer{}
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				ch <- answer{}
				return
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
			ip := strings.TrimSpace(string(body))
			if i := strings.IndexAny(ip, "\r\n\t "); i >= 0 {
				ip = ip[:i]
			}
			if !IsPublicIPv4(ip) {
				ch <- answer{}
				return
			}
			ch <- answer{ip: ip, source: p.name}
		}(p)
	}
	for range probes {
		select {
		case a := <-ch:
			if a.ip != "" {
				return a.ip, a.source
			}
		case <-ctx.Done():
			return "", ""
		}
	}
	return "", ""
}

// CheckFixedPublicIPv4 判断本机有没有固定公网 IPv4，并返回证据。
// 证据优先级：网卡上静态配置的全局 IPv4 → 云厂商实例元数据。
func CheckFixedPublicIPv4() PublicIPReport {
	for _, a := range CheckFixedIPv4().Addresses {
		if a.Verdict == Static && IsPublicIPv4(a.IPv4) {
			return PublicIPReport{
				OK: true, IPv4: a.IPv4, Source: "interface:" + a.Interface,
				Summary: fmt.Sprintf("固定公网 IP 自检通过：网卡 %s 静态配置公网地址 %s", a.Interface, a.IPv4),
			}
		}
	}
	if ip, source := probeCloudMetadata(context.Background(), newMetadataClient(), cloudMetadataProbes); ip != "" {
		return PublicIPReport{
			OK: true, IPv4: ip, Source: source,
			Summary: fmt.Sprintf("固定公网 IP 自检通过：%s元数据确认公网 IP %s", source, ip),
		}
	}
	return PublicIPReport{
		Summary: "固定公网 IP 自检未通过：网卡没有静态公网地址，云厂商元数据也没有返回公网 IP（NAT / 代理出口不算）",
	}
}
