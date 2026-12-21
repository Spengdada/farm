package redact

import (
	"bytes"
	"strings"
	"testing"
)

func TestTextRedactsKnownPatterns(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"bearer", "Authorization: Bearer deadbeefcafebabe", "Authorization: Bearer ***"},
		{"flag token", `farm run --node x "--token abcdefgh12345678"`, `farm run --node x "--token ***"`},
		{"kv token", `token = "0123456789abcdef0123"`, `token = "***"`},
		{"password", "password=hunter2", "password=***"},
		{"passwd", "passwd: swordfish", "passwd: ***"},
		{"secret", "secret = topsecret", "secret = ***"},
		{"api key underscore", "api_key=abcdef123456", "api_key=***"},
		{"api key dash", "api-key: abcdef123456", "api-key: ***"},
		{"network secret", "network_secret: mesh-secret", "network_secret: ***"},
		{"bare 32 hex", "deadbeefdeadbeefdeadbeefdeadbeef\n", "***\n"},
		{"stderr bare 32 hex", "! deadbeefdeadbeefdeadbeefdeadbeef\n", "! ***\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Text(tc.in)
			if got != tc.want {
				t.Fatalf("Text(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if Contains(got) {
				t.Fatalf("脱敏后仍能识别出敏感内容: %q", got)
			}
		})
	}
}

func TestTextPreservesNormalText(t *testing.T) {
	in := "hello\nworld\n订单 123\n"
	if got := Text(in); got != in {
		t.Fatalf("普通文本被改动: %q -> %q", in, got)
	}
}

func TestTextRedactsPEMBlock(t *testing.T) {
	in := "before\n" +
		"-----BEGIN RSA PRIVATE KEY-----\n" +
		"MIIEowIBAAKCAQEA1234567890\n" +
		"abcdefghijklmnop\n" +
		"-----END RSA PRIVATE KEY-----\n" +
		"after\n"
	got := Text(in)
	if strings.Contains(got, "MIIEow") || strings.Contains(got, "abcdefghijklmnop") {
		t.Fatalf("私钥块未脱敏: %q", got)
	}
	if !strings.Contains(got, "[PRIVATE KEY REDACTED]") {
		t.Fatalf("缺少私钥占位符: %q", got)
	}
	if !strings.Contains(got, "before\n") || !strings.Contains(got, "after\n") {
		t.Fatalf("私钥块前后文本被误伤: %q", got)
	}
	if Contains(got) {
		t.Fatalf("脱敏后仍能识别出私钥块")
	}
}

func TestTextTruncatedPEMStillRedacts(t *testing.T) {
	in := "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAAB3NzaC1lZDI1NTE5\n"
	got := Text(in)
	if strings.Contains(got, "AAAAB3") {
		t.Fatalf("截断私钥块未脱敏: %q", got)
	}
}

func TestStreamSplitsTokenAcrossChunks(t *testing.T) {
	var st Stream
	if out := st.Write([]byte("Authorization: Bearer deadbeef")); len(out) != 0 {
		t.Fatalf("没有换行时不该提前落盘: %q", out)
	}
	out := st.Write([]byte("cafebabe\nnext\n"))
	got := string(out) + string(st.Flush())
	if strings.Contains(got, "deadbeefcafebabe") {
		t.Fatalf("跨分片令牌泄漏: %q", got)
	}
	if !strings.Contains(got, "Authorization: Bearer ***") {
		t.Fatalf("跨分片脱敏结果不对: %q", got)
	}
	if !strings.Contains(got, "next\n") {
		t.Fatalf("后续文本丢失: %q", got)
	}
}

func TestStreamSplitsPEMAcrossChunks(t *testing.T) {
	var st Stream
	var out bytes.Buffer
	out.Write(st.Write([]byte("before\n-----BEGIN EC PRIVATE KEY-----\n")))
	out.Write(st.Write([]byte("MIIBVAIBADANBgkq\n-----END EC PRIVATE KEY-----\nafter\n")))
	out.Write(st.Flush())
	got := out.String()
	if strings.Contains(got, "MIIBVA") {
		t.Fatalf("跨分片私钥泄漏: %q", got)
	}
	if !strings.Contains(got, "[PRIVATE KEY REDACTED]") || !strings.Contains(got, "after\n") {
		t.Fatalf("跨分片私钥处理不对: %q", got)
	}
}

func TestStreamFlushPending(t *testing.T) {
	var st Stream
	if out := st.Write([]byte("password=hunter2")); len(out) != 0 {
		t.Fatalf("没有换行时不该提前落盘: %q", out)
	}
	out := string(st.Flush())
	if strings.Contains(out, "hunter2") || !strings.Contains(out, "password=***") {
		t.Fatalf("Flush 未脱敏: %q", out)
	}
}

func TestCopy(t *testing.T) {
	in := "token=abcdef1234567890\nplain\n"
	var out bytes.Buffer
	if err := Copy(&out, strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "abcdef1234567890") {
		t.Fatalf("Copy 未脱敏: %q", out.String())
	}
	if !strings.Contains(out.String(), "plain\n") {
		t.Fatalf("Copy 丢了普通文本: %q", out.String())
	}
}

func TestContains(t *testing.T) {
	if !Contains("Authorization: Bearer abcdefgh") {
		t.Fatal("应识别 Bearer")
	}
	if !Contains("-----BEGIN RSA PRIVATE KEY-----\nxxx") {
		t.Fatal("应识别私钥块")
	}
	if Contains("hello world") {
		t.Fatal("普通文本不该命中")
	}
}
