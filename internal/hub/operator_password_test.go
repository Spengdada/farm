package hub

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestOperatorPasswordHash(t *testing.T) {
	hash, err := HashOperatorPassword("test-pass-9f3a")
	if err != nil {
		t.Fatalf("HashOperatorPassword: %v", err)
	}
	if strings.Contains(hash, "test-pass-9f3a") {
		t.Fatalf("哈希里不应出现明文: %s", hash)
	}
	cfg := &Config{OperatorPasswordHash: hash}
	if !cfg.CheckOperatorPassword("test-pass-9f3a") {
		t.Fatal("正确密码应通过")
	}
	if cfg.CheckOperatorPassword("111112") {
		t.Fatal("错误密码不应通过")
	}
	if cfg.CheckOperatorPassword("") {
		t.Fatal("空密码不应通过")
	}
	if (&Config{}).CheckOperatorPassword("test-pass-9f3a") {
		t.Fatal("没配置哈希时不应通过")
	}
}

func TestOperatorPasswordTooShort(t *testing.T) {
	if _, err := HashOperatorPassword("12345"); err == nil {
		t.Fatal("5 位密码应被拒绝")
	}
	if _, err := HashOperatorPassword("123456"); err != nil {
		t.Fatalf("6 位密码应通过: %v", err)
	}
}

// 回归：Save 用的是自定义 wire 结构，漏字段会让密码「设置成功但一重载就没了」。
func TestOperatorPasswordSurvivesSaveLoad(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限，跳过落盘用例")
	}
	dir := t.TempDir()
	hash, err := HashOperatorPassword("test-pass-9f3a")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		Listen: "127.0.0.1:0", StateDir: dir, AdminToken: "admin-token-123456",
		OperatorPasswordHash: hash,
		SourcePath:           filepath.Join(dir, "nodes.yaml"),
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(cfg.SourcePath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.OperatorPasswordHash != hash {
		t.Fatal("Save/Load 之后运维密码哈希丢了")
	}
	if !got.CheckOperatorPassword("test-pass-9f3a") {
		t.Fatal("重载后正确密码不应失效")
	}
}

func TestIsMeshSource(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"10.144.0.11:5000", true},
		{"10.144.0.10:5000", true},
		{"127.0.0.1:5000", true},
		{"[::1]:5000", true},
		{"8.8.8.8:5000", false},
		{"10.144.1.1:5000", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/v1/nodes", nil)
		r.RemoteAddr = c.addr
		if got := isMeshSource(r); got != c.want {
			t.Errorf("isMeshSource(%q)=%v, want %v", c.addr, got, c.want)
		}
	}
}
