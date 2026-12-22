package cli

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serverFP(ts *httptest.Server) string {
	sum := sha256.Sum256(ts.Certificate().Raw)
	return formatCertFP(sum[:])
}

func TestLoadConfigReportsIncompleteConfig(t *testing.T) {
	if _, err := LoadConfig(filepath.Join(t.TempDir(), "missing.yaml")); !errors.Is(err, ErrNoHubEndpoint) {
		t.Fatalf("空配置应返回 ErrNoHubEndpoint，实际 %v", err)
	}
	path := filepath.Join(t.TempDir(), "cli.yaml")
	if err := os.WriteFile(path, []byte("hub: https://example.test:8710\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); !errors.Is(err, ErrNoAdminToken) {
		t.Fatalf("缺 token 应返回 ErrNoAdminToken，实际 %v", err)
	}
}

func TestCmdLoginSavesVerifiedConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("acl.Harden 在非管理员 Windows 下会收走配置读权限")
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"fp":"AA:BB:CC"}`))
		case "/v1/nodes":
			if r.Header.Get("Authorization") != "Bearer test-admin-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.yaml")
	wantFP := serverFP(ts)
	if err := cmdLogin([]string{ts.URL, "--token", "test-admin-token", "--fp", wantFP, "--config", cfgPath}); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hub != ts.URL || cfg.Token != "test-admin-token" || normalizeFP(cfg.Fingerprint) != normalizeFP(wantFP) {
		t.Fatalf("登录配置不对: %+v", cfg)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatal(err)
	}
}

// 指纹不对时必须直接失败，而且服务端一个请求都不该收到——尤其不能收到带令牌的请求。
func TestCmdLoginWrongFingerprintSendsNoRequest(t *testing.T) {
	var hits atomic.Int32
	var sawAuth atomic.Bool
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.yaml")
	bad := "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF"
	err := cmdLogin([]string{ts.URL, "--token", "secret-token", "--fp", bad, "--config", cfgPath})
	if err == nil {
		t.Fatal("错误指纹不应登录成功")
	}
	if hits.Load() != 0 || sawAuth.Load() {
		t.Fatalf("指纹校验前服务端收到 %d 个请求（含认证头=%v）", hits.Load(), sawAuth.Load())
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("登录失败不应写配置: %v", err)
	}
}

// 非交互环境不给 --fp 必须拒绝，不能静默信任探测到的证书。
func TestCmdLoginMissingFingerprintFailsNonInteractive(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.yaml")
	err := cmdLogin([]string{ts.URL, "--token", "secret-token", "--config", cfgPath})
	if err == nil {
		t.Fatal("缺少指纹且非交互时应拒绝登录")
	}
	if !strings.Contains(err.Error(), "--fp") {
		t.Fatalf("错误信息应提示用 --fp 提供指纹，实际: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("确认指纹前不应发送任何请求，实际收到 %d 个", hits.Load())
	}
}

func TestCmdLoginRejectsBadToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("acl.Harden 在非管理员 Windows 下会收走配置读权限")
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"fp":"AA:BB:CC"}`))
		case "/v1/nodes":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "cli.yaml")
	if err := cmdLogin([]string{ts.URL, "--token", "wrong", "--fp", serverFP(ts), "--config", cfgPath}); err == nil {
		t.Fatal("错误令牌不应登录成功")
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("登录失败不应写配置: %v", err)
	}
}

// ProbeFingerprint 只做 TLS 握手取证书，不能发出任何 HTTP 请求。
func TestProbeFingerprintSendsNoHTTPRequest(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer ts.Close()

	got, err := ProbeFingerprint(t.Context(), ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if normalizeFP(got) != normalizeFP(serverFP(ts)) {
		t.Fatalf("指纹不对: got %s want %s", got, serverFP(ts))
	}
	if hits.Load() != 0 {
		t.Fatalf("匿名探测不应发 HTTP 请求，实际 %d 个", hits.Load())
	}
}

// 保存指纹后，服务端换成另一张证书必须失败，且不得把令牌发过去。
func TestSavedFingerprintRejectsChangedCert(t *testing.T) {
	first := newSelfSignedTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer first.Close()
	oldFP := serverFP(first)

	var hits atomic.Int32
	second := newSelfSignedTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer second.Close()
	if normalizeFP(oldFP) == normalizeFP(serverFP(second)) {
		t.Fatal("测试前提错误：两台服务端应是不同证书")
	}

	c, err := NewClient(Config{Hub: second.URL, Token: "secret-token", Fingerprint: oldFP})
	if err != nil {
		t.Fatal(err)
	}
	p := c.Probe(t.Context(), second.URL)
	if p.OK || p.Error == "" {
		t.Fatalf("证书变化后应失败，实际 %+v", p)
	}
	if !strings.Contains(p.Error, "指纹不匹配") {
		t.Fatalf("错误信息应说明指纹不匹配，实际: %s", p.Error)
	}
	if hits.Load() != 0 {
		t.Fatalf("证书变化后不应发送认证请求，实际 %d 个", hits.Load())
	}
}

// 域名、IPv4、IPv6 与不同端口都走同一条匿名探测路径。
func TestProbeFingerprintHostForms(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	want := normalizeFP(serverFP(ts))

	urls := []string{ts.URL}
	// 同一个监听端口换主机名写法。
	if _, port, err := splitHostPortLoose(ts.URL); err == nil {
		urls = append(urls, fmt.Sprintf("https://localhost:%s", port))
	}
	for _, u := range urls {
		got, err := ProbeFingerprint(t.Context(), u)
		if err != nil {
			t.Fatalf("ProbeFingerprint(%s): %v", u, err)
		}
		if normalizeFP(got) != want {
			t.Fatalf("ProbeFingerprint(%s) 指纹不对: %s", u, got)
		}
	}
}

func splitHostPortLoose(raw string) (string, string, error) {
	s := strings.TrimPrefix(raw, "https://")
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return "", "", fmt.Errorf("no port in %s", raw)
	}
	return s[:i], s[i+1:], nil
}

// newSelfSignedTLSServer 每次生成一张独立的自签证书，用来模拟「服务端换了证书」。
func newSelfSignedTLSServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	cert, _ := makeSelfSignedCert(t)
	ts := httptest.NewUnstartedServer(h)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	ts.StartTLS()
	return ts
}

func makeSelfSignedCert(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "farm-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, formatCertFP(sum[:])
}

// IPv6 与不同端口的地址走同一条匿名探测路径。
func TestProbeFingerprintIPv6(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 回环不可用: %v", err)
	}
	cert, want := makeSelfSignedCert(t)
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})}
	go func() { _ = srv.Serve(tlsLn) }()
	defer srv.Close()

	u := "https://" + ln.Addr().String()
	got, err := ProbeFingerprint(t.Context(), u)
	if err != nil {
		t.Fatalf("ProbeFingerprint(%s): %v", u, err)
	}
	if normalizeFP(got) != normalizeFP(want) {
		t.Fatalf("IPv6 探测指纹不对: got %s want %s", got, want)
	}
}
