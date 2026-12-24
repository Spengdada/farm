package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGatewayOptionsTierDefaultsAndStaticToken(t *testing.T) {
	// L3 自动证书模式：自动补齐 :443、PublicURL 与 AllowedHosts
	o3 := (&Options{Domain: "mcp.example.com", AutoTLS: true}).withDefaults()
	if o3.Listen != ":443" {
		t.Fatalf("L3 AutoTLS listen want :443, got %q", o3.Listen)
	}
	wantURL := "https" + "://mcp.example.com"
	if o3.PublicURL != wantURL {
		t.Fatalf("L3 PublicURL want %q, got %q", wantURL, o3.PublicURL)
	}
	if len(o3.AllowedHosts) != 1 || o3.AllowedHosts[0] != "mcp.example.com" {
		t.Fatalf("L3 AllowedHosts want [mcp.example.com], got %v", o3.AllowedHosts)
	}

	// L3 反代模式：保持本地默认监听端口 127.0.0.1:18080
	oProxy := (&Options{Domain: "mcp.example.com", AutoTLS: true, BehindProxy: true}).withDefaults()
	if oProxy.Listen != "127.0.0.1:18080" {
		t.Fatalf("L3 BehindProxy listen want 127.0.0.1:18080, got %q", oProxy.Listen)
	}

	// L2 无域名静态 Token 模式
	o2 := (&Options{StaticToken: "tok_l2_demo"}).withDefaults()
	if o2.AuthMode != "token" {
		t.Fatalf("L2 AuthMode want token, got %q", o2.AuthMode)
	}
	gw := New(o2, nil, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer tok_l2_demo")
	if auth, err := gw.authenticateBearer(req); err != nil || auth.ClientID != "static_token" {
		t.Fatalf("L2 static token auth failed: %+v %v", auth, err)
	}
}
