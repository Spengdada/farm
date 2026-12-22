// Package kit 生成「一台新机器的安装包」。
//
// 一个包装完三件事：进 EasyTier 网、装 farm agent 服务、带上这台机器的身份（node id + 令牌）。
// 目标是让接新机器只剩「下载 → 解压 → 双击/一条命令」，不再依赖 PowerShell 脚本生成。
//
// 资产目录（hub 的 kit_assets，或 CLI 的 --assets）布局：
//
//	<assets>/win/farm.exe
//	<assets>/win/easytier/…        easytier-core.exe / easytier-cli.exe / wintun.dll / Packet.dll / WinDivert64.sys
//	<assets>/linux/farm-linux-amd64
//	<assets>/linux/easytier/…      easytier-core / easytier-cli
//
// 安装脚本与指引是内嵌的（templates/），不要求资产目录里有。
package kit

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

//go:embed templates/*
var templates embed.FS

// Mesh 是 EasyTier 的组网参数，由 hub 的 nodes.yaml 提供。
type Mesh struct {
	NetworkName    string   `json:"network_name"`
	NetworkSecret  string   `json:"network_secret"`
	Peers          []string `json:"peers"`
	MTU            int      `json:"mtu"`
	RelayWhitelist string   `json:"relay_whitelist"`
}

// Spec 是一台机器的完整安装参数。
//
// json tag 是给 /kit?bare=1 用的：CLI 拿到它之后在本机用 kit-assets 拼包，
// 不必让 hub 把几十兆的二进制传过来。
type Spec struct {
	NodeID      string   `json:"node_id"`
	Alias       string   `json:"alias"`
	OS          string   `json:"os"`  // windows | linux
	VIP         int      `json:"vip"` // 10.144.0.VIP
	HubURL      string   `json:"hub_url"`
	Fingerprint string   `json:"fingerprint"`
	Token       string   `json:"token"`
	MaxSlots    int      `json:"max_slots"`
	AllowedDirs []string `json:"allowed_dirs"`
	WorkDir     string   `json:"work_dir"`
	Mesh        Mesh     `json:"mesh"`
	Version     string   `json:"version"`
}

// Result 是生成好的安装包。
type Result struct {
	Name string
	Data []byte
}

// Payload 是「已经从资产目录拼好、还没封装」的安装包内容。
//
// Name 是包头（装机包-<显示名>），不带扩展名；Files 的 key 是包内相对路径。
// 拆成 Prepare / Archive 两段，是为了让 CLI 可以只在本机拿 Payload 直接写目录，
// 不用先生成整包再解压。
type Payload struct {
	Name  string
	OS    string
	Files map[string][]byte
}

// Builder 从资产目录取二进制，生成安装包。
type Builder struct {
	AssetsDir string
}

// Build 生成一个安装包。返回的文件名带显示名，Linux 是 .tar.gz，Windows 是 .zip。
//
// 保留旧入口给 hub 的 /kit 全量包路径用；它现在只是 Prepare + Archive。
func (b *Builder) Build(s Spec) (*Result, error) {
	p, err := b.Prepare(s)
	if err != nil {
		return nil, err
	}
	return p.Archive()
}

// Prepare 从资产目录读出二进制、模板与身份文件，拼成待封装的 Payload。
func (b *Builder) Prepare(s Spec) (*Payload, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	agentName, etDir, scriptName, guideName := "farm.exe", "win", "install.ps1", "guide-win.txt"
	if s.OS == "linux" {
		agentName, etDir, scriptName, guideName = "farm-linux-amd64", "linux", "install.sh", "guide-linux.txt"
	}

	files := map[string][]byte{}
	agentPath := filepath.Join(b.AssetsDir, etDir, agentName)
	agent, err := os.ReadFile(agentPath)
	if err != nil {
		return nil, fmt.Errorf("资产目录缺少 %s: %w", filepath.Join(etDir, agentName), err)
	}
	files[agentName] = agent

	etFiles, err := readDir(filepath.Join(b.AssetsDir, etDir, "easytier"))
	if err != nil {
		return nil, fmt.Errorf("资产目录缺少 %s/easytier: %w", etDir, err)
	}
	for name, data := range etFiles {
		files[path.Join("easytier", name)] = data
	}

	files["farm.toml"] = []byte(s.renderToml())
	files["node.txt"] = []byte(s.NodeID + "\n")
	files["token.txt"] = []byte(s.Token + "\n")
	files["hub.txt"] = []byte(s.HubURL + "|" + s.Fingerprint + "\n")

	script, err := templates.ReadFile("templates/" + scriptName)
	if err != nil {
		return nil, fmt.Errorf("内嵌模板缺失 %s: %w", scriptName, err)
	}
	files[scriptName] = script
	guide, err := templates.ReadFile("templates/" + guideName)
	if err != nil {
		return nil, fmt.Errorf("内嵌模板缺失 %s: %w", guideName, err)
	}
	files[guideName] = []byte(s.renderGuide(string(guide)))
	if s.OS == "windows" {
		cmd, err := templates.ReadFile("templates/安装.cmd")
		if err != nil {
			return nil, err
		}
		files["安装.cmd"] = cmd
	}

	// 安装包内所有文件生成 SHA256SUMS，安装脚本在装任何东西前先校验，
	// 传输途中被替换或截断的包会直接失败而不是装上坏二进制。
	var sums strings.Builder
	for _, name := range sortedKeys(files) {
		sum := sha256.Sum256(files[name])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	files["SHA256SUMS"] = []byte(sums.String())

	return &Payload{Name: s.fileBase(), OS: s.OS, Files: files}, nil
}

// Archive 按系统封装成旧格式：Windows .zip，Linux .tar.gz。
// 内容与拆封前的 Build 完全一致（压缩时间戳除外）。
func (p *Payload) Archive() (*Result, error) {
	if len(p.Files) == 0 {
		return nil, fmt.Errorf("安装包内容为空")
	}
	switch p.OS {
	case "windows":
		return &Result{Name: p.Name + ".zip", Data: zipBytes(p.Files)}, nil
	case "linux":
		return &Result{Name: p.Name + ".tar.gz", Data: tarGz(p.Files)}, nil
	default:
		return nil, fmt.Errorf("不支持的系统 %q（只支持 windows / linux）", p.OS)
	}
}

// WriteTo 把 Payload 落到 destDir，返回最终路径（绝对路径）。
//
// format:
//   - "dir"     destDir/<Name>/ 目录，逐文件写盘；.sh 与二进制 0755，其余 0644
//   - "zip"     destDir/<Name>.zip
//   - "tar.gz"  destDir/<Name>.tar.gz
//
// CLI 在 Linux 目标上用 "zip" 的代称时自己换成 "tar.gz"；这里不做系统猜测，
// 方便测试一次产出两种归档。
func (p *Payload) WriteTo(destDir, format string) (string, error) {
	if len(p.Files) == 0 {
		return "", fmt.Errorf("安装包内容为空")
	}
	// Name 会拼进路径，且 dir 形态会先 RemoveAll 目标目录。空名会让目标变成
	// destDir 本身，带分隔符则会写出 destDir 之外，必须挡住。
	if p.Name == "" || strings.ContainsAny(p.Name, `/\`) {
		return "", fmt.Errorf("安装包名称 %q 不合法", p.Name)
	}
	if destDir == "" {
		destDir = "."
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	switch format {
	case "dir":
		target := filepath.Join(destDir, p.Name)
		// 整目录重建，避免上一次出包的残留文件混进新包。
		if err := os.RemoveAll(target); err != nil {
			return "", err
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return "", err
		}
		for _, name := range sortedKeys(p.Files) {
			dst := filepath.Join(target, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			mode := fs.FileMode(0o644)
			if executableFile(name) {
				mode = 0o755
			}
			if err := os.WriteFile(dst, p.Files[name], mode); err != nil {
				return "", err
			}
			// WriteFile 的 mode 会受 umask 影响，补一次 Chmod 保证权限位确定。
			if err := os.Chmod(dst, mode); err != nil {
				return "", err
			}
		}
		return filepath.Abs(target)
	case "zip", "tar.gz":
		name, data := p.Name+".zip", zipBytes(p.Files)
		if format == "tar.gz" {
			name, data = p.Name+".tar.gz", tarGz(p.Files)
		}
		dst := filepath.Join(destDir, name)
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return "", err
		}
		return filepath.Abs(dst)
	default:
		return "", fmt.Errorf("未知的出包格式 %q（只支持 dir / zip / tar.gz）", format)
	}
}

// executableFile 判断目录形态里哪些文件要带执行位。
// 文本类保持 0644；".sh" 与没有文本后缀的二进制（含 easytier 组件）给 0755。
func executableFile(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".txt", ".toml", ".ps1", ".cmd", ".md", ".json", ".yaml", ".yml":
		return false
	}
	return true
}

func (s Spec) validate() error {
	if !validID(s.NodeID) {
		return fmt.Errorf("节点 id %q 不合法（A-Z a-z 0-9 _ -，1..32 位）", s.NodeID)
	}
	if s.OS != "windows" && s.OS != "linux" {
		return fmt.Errorf("不支持的系统 %q（只支持 windows / linux）", s.OS)
	}
	if s.VIP < 2 || s.VIP > 254 {
		return fmt.Errorf("VIP %d 超出范围（2..254，.1 留给 hub）", s.VIP)
	}
	if s.HubURL == "" || s.Fingerprint == "" {
		return fmt.Errorf("缺少 hub 地址或证书指纹")
	}
	if s.Token == "" {
		return fmt.Errorf("缺少节点令牌")
	}
	if s.Mesh.NetworkSecret == "" {
		return fmt.Errorf("hub 配置缺少 mesh.network_secret，无法生成 EasyTier 配置")
	}
	return nil
}

func validID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// renderToml 生成这台机器的 EasyTier 配置。
func (s Spec) renderToml() string {
	mtu := s.Mesh.MTU
	if mtu <= 0 {
		mtu = 1200
	}
	whitelist := s.Mesh.RelayWhitelist
	if whitelist == "" {
		whitelist = "__none__"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# farm kit 生成：%s（%s）\n", s.NodeID, s.Alias)
	fmt.Fprintf(&b, "hostname = %q\n", s.NodeID)
	b.WriteString("instance_name = \"farm\"\n")
	fmt.Fprintf(&b, "ipv4 = \"10.144.0.%d\"\n", s.VIP)
	b.WriteString("listeners = [\n    \"tcp://0.0.0.0:11010\",\n    \"udp://0.0.0.0:11010\",\n    \"ws://0.0.0.0:11011\",\n]\n")
	b.WriteString("rpc_portal = \"127.0.0.1:15888\"\n\n")
	b.WriteString("[network_identity]\n")
	fmt.Fprintf(&b, "network_name = %q\n", s.Mesh.NetworkName)
	fmt.Fprintf(&b, "network_secret = %q\n\n", s.Mesh.NetworkSecret)
	b.WriteString("[flags]\n")
	b.WriteString("dev_name = \"farm\"\n")
	fmt.Fprintf(&b, "mtu = %d\nprivate_mode = true\n", mtu)
	fmt.Fprintf(&b, "relay_network_whitelist = %q\n", whitelist)
	for _, p := range s.Mesh.Peers {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		b.WriteString("\n[[peer]]\n")
		fmt.Fprintf(&b, "uri = %q\n", p)
	}
	return b.String()
}

// renderGuide 把操作指引里的身份和生成时间填好，避免把 {{...}} 原样塞给用户。
func (s Spec) renderGuide(tpl string) string {
	display := s.Alias
	if display == "" {
		display = s.NodeID
	}
	return strings.NewReplacer(
		"{{NODE}}", s.NodeID,
		"{{DISPLAY}}", display,
		"{{VIP}}", fmt.Sprintf("%d", s.VIP),
		"{{DATE}}", time.Now().Format("2006-01-02 15:04"),
	).Replace(tpl)
}

func (s Spec) fileBase() string {
	name := s.Alias
	if name == "" {
		name = s.NodeID
	}
	name = strings.Map(func(r rune) rune {
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|', ' ':
			return -1
		}
		return r
	}, name)
	if name == "" {
		name = s.NodeID
	}
	return "装机包-" + name
}

func readDir(dir string) (map[string][]byte, error) {
	out := map[string][]byte{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		out[e.Name()] = data
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("目录为空")
	}
	return out, nil
}

func zipBytes(files map[string][]byte) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := sortedKeys(files)
	for _, name := range names {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.Modified = time.Now()
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			continue
		}
		_, _ = w.Write(files[name])
	}
	_ = zw.Close()
	return buf.Bytes()
}

func tarGz(files map[string][]byte) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range sortedKeys(files) {
		data := files[name]
		h := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), ModTime: time.Now()}
		if strings.HasSuffix(name, ".txt") || strings.HasSuffix(name, ".toml") {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			continue
		}
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func sortedKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ReadFile 是给测试与模板检查用的小工具。
func ReadFile(name string) ([]byte, error) { return fs.ReadFile(templates, "templates/"+name) }
