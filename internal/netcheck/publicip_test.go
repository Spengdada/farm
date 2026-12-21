package netcheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsPublicIPv4(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"1.2.3.4", true},
		{"8.8.8.8", true},
		{"10.0.0.5", false},
		{"192.168.1.5", false},
		{"172.17.0.1", false},
		{"100.64.1.1", false},
		{"198.18.0.1", false},
		{"127.0.0.1", false},
		{"169.254.169.254", false},
		{"not-an-ip", false},
	} {
		if got := IsPublicIPv4(tc.in); got != tc.want {
			t.Errorf("IsPublicIPv4(%q)=%v，期望 %v", tc.in, got, tc.want)
		}
	}
}

func TestProbeCloudMetadata(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			t.Errorf("缺少元数据请求头")
		}
		_, _ = w.Write([]byte("8.8.4.4\n"))
	}))
	defer good.Close()

	ip, source := probeCloudMetadata(context.Background(), good.Client(), []cloudMetadataProbe{
		{name: "test-cloud", url: good.URL, headerName: "Metadata-Flavor", headerValue: "Google"},
	})
	if ip != "8.8.4.4" || source != "test-cloud" {
		t.Fatalf("probeCloudMetadata = %q / %q", ip, source)
	}

	priv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("10.0.0.5\n"))
	}))
	defer priv.Close()
	if ip, _ := probeCloudMetadata(context.Background(), priv.Client(), []cloudMetadataProbe{{name: "private", url: priv.URL}}); ip != "" {
		t.Fatalf("私有地址不该被认作公网 IP：%q", ip)
	}
}
