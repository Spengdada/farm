package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptNodeOnboard(t *testing.T) {
	var out strings.Builder
	osName, alias, vip, err := promptNodeOnboard(strings.NewReader("1\n我的电脑\n20\n"), &out, true, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if osName != "windows" {
		t.Fatalf("系统不对：%q", osName)
	}
	if alias != "我的电脑" || vip != 20 {
		t.Fatalf("alias=%q vip=%d", alias, vip)
	}
	if !strings.Contains(out.String(), "Windows") || strings.Contains(out.String(), "server") {
		t.Fatalf("应只显示系统选项，输出：%s", out.String())
	}
}

func TestDefaultKitOutputDirIsDesktop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("OneDrive", "")
	got := defaultKitOutputDir()
	if want := filepath.Join(home, "Desktop"); got != want {
		t.Fatalf("默认出包目录 = %q, want %q", got, want)
	}
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("默认目录只返回路径，不应顺带创建：%v", err)
	}
}
