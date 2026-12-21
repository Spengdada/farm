package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 面板不再提供 hub 切换：这些接口已删除，防止以后又被加回来。
func TestHubManagementRoutesRemoved(t *testing.T) {
	s := &server{auth: newAuth("0123456789abcdef", 8787)}
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/hub/probe"},
		{http.MethodPost, "/api/hub/save"},
		{http.MethodGet, "/api/hub/candidates"},
		{http.MethodPost, "/api/hub/publicipcheck"},
		{http.MethodPost, "/api/hub/install"},
		{http.MethodPost, "/api/hub/primary"},
		{http.MethodPost, "/api/hub/remove"},
	} {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:8787"+tc.path, nil)
		req.Host = "127.0.0.1:8787"
		req.Header.Set("Authorization", "Bearer 0123456789abcdef")
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusSeeOther {
			t.Fatalf("%s %s 应已删除（404/405/303），实际 %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestHubPageRestoredWithoutSwitchUI(t *testing.T) {
	page, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(page)
	for _, needle := range []string{`data-view="hubs"`, `id="view-hubs"`, `id="hub-change"`, `id="hub-change-dialog"`, `更换 Hub`} {
		if !strings.Contains(html, needle) {
			t.Fatalf("Hub 只读页缺少：%s", needle)
		}
	}
	for _, needle := range []string{`id="hub-dialog"`, `切换 hub`, `安装 hub 并切换`} {
		if strings.Contains(html, needle) {
			t.Fatalf("Hub 在线切换界面残留：%s", needle)
		}
	}
	js, err := assets.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "/api/hub/") {
		t.Fatal("前端不应再调用 /api/hub/ 管理接口")
	}
	if !strings.Contains(string(js), "openHubChange") {
		t.Fatal("Hub 页缺少更换提示入口")
	}
}
