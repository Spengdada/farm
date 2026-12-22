package cli

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// formatCertFP 把证书 DER 的 SHA-256 格式化成 hub 端一致的冒号分隔大写十六进制。
func formatCertFP(sum []byte) string {
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}

// ProbeFingerprint 对一台 hub 做一次「匿名」TLS 握手，只读取对端证书并计算
// SHA-256 指纹。它不发送任何 HTTP 请求，更不会携带 Authorization / Cookie /
// 令牌，因此可以在证书身份被确认之前安全调用。
//
// 握手使用 InsecureSkipVerify 只是为了拿到自签证书本身做指纹比对；这不是
// 信任它，身份是否可信由调用方拿指纹和用户提供的可信指纹比对后决定。
func ProbeFingerprint(ctx context.Context, endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("hub 地址不合法: %w", err)
	}
	if u.Scheme != "https" {
		return "", fmt.Errorf("探测证书指纹只支持 https:// 地址，收到 %q", endpoint)
	}
	host := u.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		port := u.Port()
		if port == "" {
			port = "443"
		}
		host = net.JoinHostPort(u.Hostname(), port)
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return "", err
	}
	defer raw.Close()

	deadline := time.Now().Add(10 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = raw.SetDeadline(deadline)

	tc := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // 只取证书做指纹，不把它当信任依据
		ServerName:         u.Hostname(),
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		return "", fmt.Errorf("TLS 握手失败: %w", err)
	}
	cs := tc.ConnectionState()
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("服务端没有提供证书")
	}
	sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
	return formatCertFP(sum[:]), nil
}
