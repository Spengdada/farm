package safepath

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// linkDir 造一个目录链接：Windows 用 Junction（不需要管理员），其他平台用 symlink。
func linkDir(t *testing.T, target, link string) bool {
	t.Helper()
	if runtime.GOOS == "windows" {
		out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
		if err != nil {
			t.Logf("mklink /J 不可用，跳过：%v %s", err, out)
			return false
		}
		return true
	}
	if err := os.Symlink(target, link); err != nil {
		t.Logf("symlink 不可用，跳过：%v", err)
		return false
	}
	return true
}

func TestResolveInside(t *testing.T) {
	root := t.TempDir()
	got, err := Resolve([]string{root}, filepath.Join(root, "a", "b.txt"))
	if err != nil {
		t.Fatalf("应放行，实际报错: %v", err)
	}
	if !strings.Contains(got, "b.txt") {
		t.Fatalf("返回路径异常: %s", got)
	}
}

func TestResolveRootItself(t *testing.T) {
	root := t.TempDir()
	if _, err := Resolve([]string{root}, root); err != nil {
		t.Fatalf("根目录本身应放行: %v", err)
	}
}

func TestResolveDotDotEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	// 字面穿过 ..
	p := filepath.Join(root, "..", filepath.Base(outside), "secret.txt")
	if _, err := Resolve([]string{root}, p); !errors.Is(err, ErrOutside) {
		t.Fatalf(".. 越界应判 ErrOutside，实际 %v", err)
	}
}

func TestResolveOutsideAbs(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if _, err := Resolve([]string{root}, filepath.Join(outside, "x")); !errors.Is(err, ErrOutside) {
		t.Fatalf("绝对路径越界应判 ErrOutside，实际 %v", err)
	}
}

func TestResolveSiblingPrefix(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "work")
	sibling := filepath.Join(base, "work-other")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	// 前缀相同但不是子目录，不能被当成内部
	if _, err := Resolve([]string{root}, filepath.Join(sibling, "a.txt")); !errors.Is(err, ErrOutside) {
		t.Fatalf("同前缀兄弟目录应判 ErrOutside，实际 %v", err)
	}
}

func TestResolveLinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if !linkDir(t, outside, link) {
		t.Skip("本机无法创建目录链接")
	}
	_, err := Resolve([]string{root}, filepath.Join(link, "secret.txt"))
	if !errors.Is(err, ErrLink) && !errors.Is(err, ErrOutside) {
		t.Fatalf("链接越界应被拒，实际 %v", err)
	}
}

func TestResolveNonexistentInside(t *testing.T) {
	root := t.TempDir()
	// put 的目标文件还不存在，必须放行
	if _, err := Resolve([]string{root}, filepath.Join(root, "new", "dir", "f.bin")); err != nil {
		t.Fatalf("不存在的合法目标应放行: %v", err)
	}
}

func TestResolveDevicePath(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{`\\?\C:\Windows\System32\drivers\etc\hosts`, `\\server\share\x`, `//server/share/x`} {
		if _, err := Resolve([]string{root}, p); err == nil {
			t.Fatalf("设备/UNC 路径应拒绝: %s", p)
		}
	}
}

func TestResolveEmptyRoots(t *testing.T) {
	root := t.TempDir()
	if _, err := Resolve(nil, filepath.Join(root, "a")); !errors.Is(err, ErrOutside) {
		t.Fatalf("没有受管目录时应一律拒绝，实际 %v", err)
	}
}
