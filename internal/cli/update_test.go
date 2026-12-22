package cli

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spengdada/farm/internal/protocol"
)

// Linux 的部署脚本靠 .gz 后缀判断要不要解压，所以 prepareUpdateBinary 必须
// 真的产出可解压的 gzip，而不是只改个名字。
func TestPrepareUpdateBinary_LinuxGzRoundTrip(t *testing.T) {
	payload := bytes.Repeat([]byte("farm-agent-payload-"), 4096)
	src := filepath.Join(t.TempDir(), "farm-linux-amd64")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	got, cleanup, err := prepareUpdateBinary("linux", src)
	if err != nil {
		t.Fatalf("prepareUpdateBinary: %v", err)
	}
	defer cleanup()

	if filepath.Ext(got) != ".gz" {
		t.Fatalf("Linux 应产出 .gz，实际 %s", got)
	}
	raw, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("产物不是合法 gzip: %v", err)
	}
	back, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back, payload) {
		t.Fatalf("解压结果与原文不一致：%d vs %d 字节", len(back), len(payload))
	}

	cleanup()
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("cleanup 后临时文件应被删掉: %v", err)
	}
}

// Windows 出 .zip：deploy-agent.ps1 会 Expand-Archive 取 farm.exe，所以包里必须有这个文件名。
func TestPrepareUpdateBinary_WindowsZip(t *testing.T) {
	payload := bytes.Repeat([]byte("mz-farm-exe-"), 2048)
	src := filepath.Join(t.TempDir(), "farm.exe")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	got, cleanup, err := prepareUpdateBinary("windows", src)
	if err != nil {
		t.Fatalf("prepareUpdateBinary: %v", err)
	}
	defer cleanup()
	if filepath.Ext(got) != ".zip" {
		t.Fatalf("Windows 应产出 .zip，实际 %s", got)
	}
	zr, err := zip.OpenReader(got)
	if err != nil {
		t.Fatalf("产物不是合法 zip: %v", err)
	}
	defer zr.Close()
	if len(zr.File) != 1 || zr.File[0].Name != "farm.exe" {
		t.Fatalf("zip 内容不对: %+v", zr.File)
	}
	rc, err := zr.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	back, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back, payload) {
		t.Fatalf("解压结果与原文不一致：%d vs %d 字节", len(back), len(payload))
	}
}

// 已经压过的输入不能再压一次：否则远端 gunzip 一次拿到的还是 gzip，systemd 203/EXEC。
func TestPrepareUpdateBinary_AlreadyGz(t *testing.T) {
	src := filepath.Join(t.TempDir(), "farm-linux-amd64.gz")
	if err := os.WriteFile(src, []byte("\x1f\x8b\x08\x00fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, cleanup, err := prepareUpdateBinary("linux", src)
	if err != nil {
		t.Fatalf("prepareUpdateBinary: %v", err)
	}
	defer cleanup()
	if got != src {
		t.Fatalf(".gz 输入应原样返回，got=%s want=%s", got, src)
	}
	if b, _ := os.ReadFile(got); string(b) != "\x1f\x8b\x08\x00fake" {
		t.Fatalf("输入内容被改动: %q", b)
	}
}

// 面板和 CLI 共用一份筛选：离线、禁用、已是目标版本都不动；顺序按 NodeID 升序。
func TestUpdateCandidatesFiltersAndOrders(t *testing.T) {
	nodes := []protocol.NodeView{
		{NodeID: "node-a", ConnStatus: protocol.Online, AgentVersion: "0.2.14"},
		{NodeID: "node-b", ConnStatus: protocol.Online, AgentVersion: "0.2.14"},
		{NodeID: "node-c", ConnStatus: protocol.Online, AgentVersion: "0.2.16"},
		{NodeID: "node-d", ConnStatus: protocol.Online, AgentVersion: "0.2.14", AdminState: protocol.AdminDisabled},
		{NodeID: "node-e", ConnStatus: protocol.Offline, AgentVersion: "0.2.14"},
	}
	got := updateCandidates(nodes, updateOpts{target: "0.2.16"})
	if len(got) != 2 {
		t.Fatalf("应只剩 node-a / node-b，实际 %+v", got)
	}
	if got[0].NodeID != "node-a" || got[1].NodeID != "node-b" {
		t.Fatalf("排序不对：%s, %s", got[0].NodeID, got[1].NodeID)
	}
	// 指定节点时只挑点名的
	got = updateCandidates(nodes, updateOpts{target: "0.2.16", nodes: "node-a"})
	if len(got) != 1 || got[0].NodeID != "node-a" {
		t.Fatalf("--node 过滤失效: %+v", got)
	}
}

func TestVersionNewer(t *testing.T) {
	cases := []struct {
		target, cur string
		want        bool
	}{
		{"0.2.13", "0.2.9", true},
		{"0.2.9", "0.2.13", false},
		{"0.2.9", "0.2.9", false},
		{"0.3.0", "0.2.99", true},
		{"dev", "0.2.9", true}, // 解析不出来就别拦
	}
	for _, c := range cases {
		if got := versionNewer(c.target, c.cur); got != c.want {
			t.Fatalf("versionNewer(%q,%q)=%v want %v", c.target, c.cur, got, c.want)
		}
	}
}

// 分片上限：13.9 MB 这种典型二进制必须落在单片，退化成 4 片也不该出现
// 「一片一个 job」的老行为。
func TestUpdateChunkSizing(t *testing.T) {
	if updateOneShotMax < 12<<20 {
		t.Fatalf("单发上限太小：%d", updateOneShotMax)
	}
	size := 13_930_000
	if size <= updateOneShotMax {
		return // 当前实现就是单发，符合预期
	}
	chunk := (size + updateChunkParts - 1) / updateChunkParts
	if chunk > updateChunkMax {
		chunk = updateChunkMax
	}
	if parts := (size + chunk - 1) / chunk; parts > updateChunkParts {
		t.Fatalf("分片数 %d 超过上限 %d", parts, updateChunkParts)
	}
}

// Windows 服务 ImagePath 可能带引号/参数，不同机器安装目录也不一样（如 pc1 在
// D:\software\farm\farm.exe），必须从服务配置里取真实路径而不是写死。
func TestParseServiceExe(t *testing.T) {
	cases := []struct{ in, want string }{
		{`D:\software\farm\farm.exe agent --hub https://10.144.0.1:8710 --node pc1`, `D:\software\farm\farm.exe`},
		{`"C:\Program Files\farm\farm.exe" agent --node pc2`, `C:\Program Files\farm\farm.exe`},
		{"  D:\\farm-work\\farm.exe\r\n", `D:\farm-work\farm.exe`},
		{`D:\farm-work\farm.exe`, `D:\farm-work\farm.exe`},
		{``, ``},
		{`not-a-path`, ``},
	}
	for _, c := range cases {
		if got := parseServiceExe(c.in); got != c.want {
			t.Errorf("parseServiceExe(%q)=%q, want %q", c.in, got, c.want)
		}
	}
}
