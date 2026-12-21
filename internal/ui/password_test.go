package ui

import (
	"path/filepath"
	"testing"
)

func TestPasswordFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui-password")
	if _, ok, err := ReadPassword(path); err != nil || ok {
		t.Fatalf("不存在的密码文件应返回 ok=false，实际 ok=%v err=%v", ok, err)
	}
	pw, err := GeneratePassword()
	if err != nil {
		t.Fatal(err)
	}
	if len(pw) != 12 {
		t.Fatalf("默认密码应为 12 位，实际 %q", pw)
	}
	if err := WritePassword(path, pw); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadPassword(path)
	if err != nil || !ok || got != pw {
		t.Fatalf("读取密码失败：got=%q ok=%v err=%v", got, ok, err)
	}
}
