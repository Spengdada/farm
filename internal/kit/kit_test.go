package kit

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fakeAssets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, p := range []string{"win/easytier", "linux/easytier"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"win/farm.exe":                   "win-agent",
		"win/easytier/easytier-core.exe": "win-et",
		"win/easytier/wintun.dll":        "dll",
		"linux/farm-linux-amd64":         "linux-agent",
		"linux/easytier/easytier-core":   "linux-et",
		"linux/easytier/easytier-cli":    "cli",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func spec(osName string) Spec {
	return Spec{
		NodeID: "work9", Alias: "测试机", OS: osName, VIP: 23,
		HubURL: "https://10.144.0.1:8710", Fingerprint: "AA:BB", Token: "tok",
		MaxSlots: 2, AllowedDirs: []string{"/var/lib/farm/work"},
		Mesh: Mesh{
			NetworkName: "farm", NetworkSecret: "secret", MTU: 1200,
			Peers:          []string{"tcp://relay.example.com:11010", "udp://relay.example.com:11010"},
			RelayWhitelist: "__none__",
		},
	}
}

func TestBuildWindows(t *testing.T) {
	b := Builder{AssetsDir: fakeAssets(t)}
	res, err := b.Build(spec("windows"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(res.Name, ".zip") {
		t.Fatalf("windows 包应是 zip: %s", res.Name)
	}
	zr, err := zip.NewReader(bytes.NewReader(res.Data), int64(len(res.Data)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = b
	}
	for _, want := range []string{"farm.exe", "farm.toml", "node.txt", "token.txt", "hub.txt", "install.ps1", "安装.cmd", "easytier/easytier-core.exe"} {
		if _, ok := got[want]; !ok {
			t.Fatalf("包内缺 %s，实际 %v", want, keys(got))
		}
	}
	toml := string(got["farm.toml"])
	for _, want := range []string{`ipv4 = "10.144.0.23"`, `network_secret = "secret"`, `hostname = "work9"`} {
		if !strings.Contains(toml, want) {
			t.Fatalf("farm.toml 缺 %q:\n%s", want, toml)
		}
	}
	if string(got["hub.txt"]) != "https://10.144.0.1:8710|AA:BB\n" {
		t.Fatalf("hub.txt 内容不对: %q", got["hub.txt"])
	}
}

func TestBuildLinuxTar(t *testing.T) {
	b := Builder{AssetsDir: fakeAssets(t)}
	res, err := b.Build(spec("linux"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(res.Name, ".tar.gz") {
		t.Fatalf("linux 包应是 tar.gz: %s", res.Name)
	}
	gz, err := gzip.NewReader(bytes.NewReader(res.Data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		seen[h.Name] = true
	}
	for _, want := range []string{"farm-linux-amd64", "install.sh", "farm.toml", "easytier/easytier-core"} {
		if !seen[want] {
			t.Fatalf("tar 内缺 %s，实际 %v", want, seen)
		}
	}
}

func TestGuidePlaceholdersRendered(t *testing.T) {
	b := Builder{AssetsDir: fakeAssets(t)}
	for _, osName := range []string{"windows", "linux"} {
		p, err := b.Prepare(spec(osName))
		if err != nil {
			t.Fatal(err)
		}
		name := "guide-win.txt"
		if osName == "linux" {
			name = "guide-linux.txt"
		}
		guide := string(p.Files[name])
		if guide == "" {
			t.Fatalf("%s 缺少操作指引", osName)
		}
		for _, want := range []string{"测试机", "work9", "10.144.0.23"} {
			if !strings.Contains(guide, want) {
				t.Fatalf("%s 指引未渲染 %q:\n%s", osName, want, guide)
			}
		}
		if strings.Contains(guide, "{{") {
			t.Fatalf("%s 指引仍有未替换占位符:\n%s", osName, guide)
		}
	}
}

func TestValidate(t *testing.T) {
	b := Builder{AssetsDir: fakeAssets(t)}
	cases := []struct {
		name string
		mut  func(*Spec)
	}{
		{"bad id", func(s *Spec) { s.NodeID = "bad id" }},
		{"vip range", func(s *Spec) { s.VIP = 1 }},
		{"no secret", func(s *Spec) { s.Mesh.NetworkSecret = "" }},
		{"bad os", func(s *Spec) { s.OS = "plan9" }},
	}
	for _, c := range cases {
		s := spec("windows")
		c.mut(&s)
		if _, err := b.Build(s); err == nil {
			t.Fatalf("%s: 应报错", c.name)
		}
	}
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// readArchive 用标准库读回 zip / tar.gz 的包内文件，测试出包可被消费方打开。
func readArchive(t *testing.T, path string) map[string][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	if strings.HasSuffix(path, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			out[f.Name] = b
		}
		return out
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = b
	}
	return out
}

// readTree 读回 dir 形态，key 统一成包内相对路径。
func readTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameFiles(t *testing.T, label string, got, want map[string][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s 文件数 %d，期望 %d（got=%v）", label, len(got), len(want), keys(got))
	}
	for name, body := range want {
		g, ok := got[name]
		if !ok {
			t.Fatalf("%s 缺文件 %s", label, name)
		}
		if !bytes.Equal(g, body) {
			t.Fatalf("%s 的 %s 内容不一致：%d vs %d 字节", label, name, len(g), len(body))
		}
	}
}

// 三种落盘形态（目录 / zip / tar.gz）必须来自同一份 Payload，文件清单与内容一致。
func TestPrepareWriteToForms(t *testing.T) {
	for _, osName := range []string{"windows", "linux"} {
		t.Run(osName, func(t *testing.T) {
			p, err := (&Builder{AssetsDir: fakeAssets(t)}).Prepare(spec(osName))
			if err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()

			dirPath, err := p.WriteTo(out, "dir")
			if err != nil {
				t.Fatal(err)
			}
			sameFiles(t, "dir", readTree(t, dirPath), p.Files)

			arc, err := p.Archive()
			if err != nil {
				t.Fatal(err)
			}
			wantExt := ".zip"
			if osName == "linux" {
				wantExt = ".tar.gz"
			}
			if !strings.HasSuffix(arc.Name, wantExt) {
				t.Fatalf("%s 的 Archive 应是 %s：%s", osName, wantExt, arc.Name)
			}
			arcPath := filepath.Join(out, arc.Name)
			if err := os.WriteFile(arcPath, arc.Data, 0o644); err != nil {
				t.Fatal(err)
			}
			sameFiles(t, "archive", readArchive(t, arcPath), p.Files)

			for _, format := range []string{"zip", "tar.gz"} {
				path, err := p.WriteTo(out, format)
				if err != nil {
					t.Fatalf("%s: %v", format, err)
				}
				if !strings.HasSuffix(path, "."+format) {
					t.Fatalf("%s 形态路径不对: %s", format, path)
				}
				sameFiles(t, format, readArchive(t, path), p.Files)
			}
		})
	}
}

// 目录形态的权限位：.sh 与二进制 0755，文本 0644。
func TestWriteToDirPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 没有 POSIX 权限位，跳过断言")
	}
	p, err := (&Builder{AssetsDir: fakeAssets(t)}).Prepare(spec("linux"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := p.WriteTo(t.TempDir(), "dir")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]os.FileMode{
		"install.sh":             0o755,
		"farm-linux-amd64":       0o755,
		"easytier/easytier-core": 0o755,
		"farm.toml":              0o644,
		"token.txt":              0o644,
		"guide-linux.txt":        0o644,
	}
	for name, want := range cases {
		fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Fatalf("%s 权限 %o，期望 %o", name, got, want)
		}
	}
}

func TestWriteToRejectsUnknownFormat(t *testing.T) {
	p, err := (&Builder{AssetsDir: fakeAssets(t)}).Prepare(spec("windows"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteTo(t.TempDir(), "rar"); err == nil {
		t.Fatal("未知格式应报错")
	}
}

// 用真实资产跑一次本地目录出包。验收时用 FARM_KIT_BENCH_ASSETS=<farm>/bin/kit-assets
// 打开；平时跳过，避免单测依赖仓库里的几十兆二进制。
func TestRealAssetsLocalDir(t *testing.T) {
	assets := os.Getenv("FARM_KIT_BENCH_ASSETS")
	if assets == "" {
		t.Skip("设置 FARM_KIT_BENCH_ASSETS 才跑真实资产基准")
	}
	s := spec("linux")
	s.NodeID, s.Alias = "node-a", "node-a"
	p, err := (&Builder{AssetsDir: assets}).Prepare(s)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	start := time.Now()
	path, err := p.WriteTo(out, "dir")
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	files := readTree(t, path)
	var total int64
	for _, b := range files {
		total += int64(len(b))
	}
	t.Logf("本地拼包 %s：耗时 %.2fs、文件 %d 个、总字节 %d", filepath.Base(path), elapsed.Seconds(), len(files), total)
	if elapsed > 2*time.Second {
		t.Errorf("目录出包超过 2s：%s", elapsed)
	}
}

// 装机包必须带覆盖全部文件的 SHA256SUMS，安装脚本装前校验。
func TestPayloadSHA256SUMS(t *testing.T) {
	b := Builder{AssetsDir: fakeAssets(t)}
	for _, osName := range []string{"windows", "linux"} {
		p, err := b.Prepare(spec(osName))
		if err != nil {
			t.Fatal(err)
		}
		raw, ok := p.Files["SHA256SUMS"]
		if !ok {
			t.Fatalf("%s 包缺少 SHA256SUMS", osName)
		}
		seen := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			parts := strings.SplitN(line, "  ", 2)
			if len(parts) != 2 {
				t.Fatalf("SHA256SUMS 行格式非法: %q", line)
			}
			sum, name := parts[0], parts[1]
			body, ok := p.Files[name]
			if !ok {
				t.Fatalf("SHA256SUMS 引用了不存在的文件 %s", name)
			}
			got := sha256.Sum256(body)
			if hex.EncodeToString(got[:]) != sum {
				t.Fatalf("%s 的摘要不一致", name)
			}
			seen[name] = true
		}
		for name := range p.Files {
			if name == "SHA256SUMS" {
				continue
			}
			if !seen[name] {
				t.Fatalf("SHA256SUMS 漏了 %s", name)
			}
		}
		// 篡改二进制一个字节后，清单里的摘要必须不再匹配
		binName := "farm.exe"
		script := string(p.Files["install.ps1"])
		if osName == "linux" {
			binName = "farm-linux-amd64"
			script = string(p.Files["install.sh"])
			if !strings.Contains(script, "verify_sha256 farm-linux-amd64") {
				t.Fatal("Linux 安装脚本缺少对 farm-linux-amd64 的摘要校验")
			}
		} else if !strings.Contains(script, "SHA256SUMS") {
			t.Fatal("Windows 安装脚本缺少摘要校验")
		}
		tampered := append([]byte(nil), p.Files[binName]...)
		tampered[0] ^= 0xff
		got := sha256.Sum256(tampered)
		if strings.Contains(string(raw), hex.EncodeToString(got[:])) {
			t.Fatalf("篡改后的 %s 摘要不应出现在清单中", binName)
		}
	}
}
