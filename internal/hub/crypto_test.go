package hub

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealOpenToken(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过落盘用例")
	}
	dir := t.TempDir()
	key, err := LoadOrCreateTokenKey(filepath.Join(dir, "token.key"))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := SealToken(key, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(enc, "0123456789abcdef") {
		t.Fatal("密文里不应出现明文")
	}
	got, err := OpenToken(key, enc)
	if err != nil {
		t.Fatal(err)
	}
	if got != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("解密结果不对: %q", got)
	}
}

// 配置落盘后不能出现明文令牌，重新 Load 后仍能用原令牌握手。
func TestSaveEncryptsNodeTokens(t *testing.T) {
	if !canReadBackHardenedFile(t) {
		t.Skip("当前环境下 acl.Harden 会收走读权限（Windows 非管理员），跳过落盘用例")
	}
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "token.key")
	cfgPath := filepath.Join(dir, "nodes.yaml")
	tok := "feedfacefeedfacefeedfacefeedface"

	cfg := &Config{
		Listen: "127.0.0.1:8711", StateDir: dir,
		TLS:        TLSConfig{Cert: filepath.Join(dir, "hub.crt"), Key: filepath.Join(dir, "hub.key")},
		AdminToken: "admintoken000000000000000000000",
		TokenKey:   keyPath, SourcePath: cfgPath,
		Nodes: []NodeConfig{{ID: "n1", Token: tok, MaxSlots: 1}},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), tok) {
		t.Fatalf("nodes.yaml 里还是明文令牌:\n%s", raw)
	}
	if strings.Contains(string(raw), "admintoken000000000000000000000") {
		t.Fatalf("nodes.yaml 里还是明文管理令牌:\n%s", raw)
	}
	if !strings.Contains(string(raw), "token_enc:") {
		t.Fatalf("应写出 token_enc 字段:\n%s", raw)
	}
	if !strings.Contains(string(raw), "admin_token_enc:") {
		t.Fatalf("应写出 admin_token_enc 字段:\n%s", raw)
	}

	back, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := back.NodeByToken(tok); !ok {
		t.Fatal("重新加载后原令牌应仍能匹配节点")
	}
}
