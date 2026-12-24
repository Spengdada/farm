package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
	"gopkg.in/yaml.v3"

	"github.com/spengdada/farm/internal/acl"
	"github.com/spengdada/farm/internal/pathx"
	"github.com/spengdada/farm/internal/secure"
)

// Config 是 nodes.yaml 的内存形态。这是全系统唯一的权限真相来源，
// 只存放在 hub 的 state_dir 里，权限 0600，不进部署包。
type Config struct {
	Listen string `yaml:"listen"`
	// PublicURL 是下发给 agent 的 hub 地址；云主机 EIP / 端口映射 / 反向代理时显式填写。
	// 留空则按监听地址或本机网卡地址推断。
	PublicURL     string    `yaml:"public_url,omitempty"`
	TLS           TLSConfig `yaml:"tls"`
	AdminToken    string    `yaml:"admin_token,omitempty"`
	AdminTokenEnc string    `yaml:"admin_token_enc,omitempty"`
	// OperatorPasswordHash 是给「运维密码」用的加盐 SHA-256：salt:hash。
	// 它只替代管理令牌的「读 + 派活」用途，且只接受来自 mesh 10.144.0.0/24 的来源。
	OperatorPasswordHash string `yaml:"operator_password_hash,omitempty"`
	// DispatchState 是全局任务分摊开关：on / draining / off。
	// draining 表示不再接新的池任务，等存量池任务跑完自动转 off。
	DispatchState string       `yaml:"dispatch_state,omitempty"`
	StateDir      string       `yaml:"state_dir"`
	Defaults      NodeDefaults `yaml:"defaults"`
	Limits        Limits       `yaml:"limits"`
	Nodes         []NodeConfig `yaml:"nodes"`

	// Mesh 是生成安装包时要写进 EasyTier 配置的组网参数。
	// 不填也不影响已装好的节点，只是没法从 hub 出安装包。
	Mesh MeshConfig `yaml:"mesh,omitempty"`
	// KitAssets 指向安装包资产目录（各平台 farm 二进制 + easytier）。为空则 hub 不出包。
	KitAssets string `yaml:"kit_assets,omitempty"`
	// TokenKey 是节点令牌的加密密钥文件（32 字节）。不填则令牌仍以明文存。
	TokenKey string `yaml:"token_key,omitempty"`

	// MCP 是公网 MCP Gateway 配置。默认关闭（Enabled=false），不影响现有 Hub 行为。
	MCP MCPConfig `yaml:"mcp,omitempty"`

	// key 是 TokenKey 读出来的内容，只在内存里。
	key []byte `yaml:"-"`

	// SourcePath 是这份配置的落盘位置，节点热增删要靠它写回。
	SourcePath string `yaml:"-" json:"-"`
}

// MeshConfig 是 EasyTier 的组网参数，只在生成安装包时使用。
type MeshConfig struct {
	NetworkName    string   `yaml:"network_name" json:"network_name"`
	NetworkSecret  string   `yaml:"network_secret" json:"-"`
	Peers          []string `yaml:"peers" json:"peers"`
	MTU            int      `yaml:"mtu" json:"mtu"`
	RelayWhitelist string   `yaml:"relay_whitelist" json:"relay_whitelist"`
}

// MCPConfig 是 Hub 内置 MCP Gateway 的配置，统一支持 L2（无域名 Bearer Token）与 L3（有域名自动 HTTPS / 反代）。
type MCPConfig struct {
	Enabled           bool     `yaml:"enabled" json:"enabled"`
	Mode              string   `yaml:"mode,omitempty" json:"mode,omitempty"` // oauth（默认）| token（L2 无域名）
	Token             string   `yaml:"token,omitempty" json:"-"`             // L2 静态 Bearer Token
	Listen            string   `yaml:"listen,omitempty" json:"listen,omitempty"`
	Domain            string   `yaml:"domain,omitempty" json:"domain,omitempty"`                 // L3 域名（例如 mcp.example.com）
	AutoTLS           bool     `yaml:"auto_tls,omitempty" json:"auto_tls,omitempty"`             // L3 免 Nginx 自动签发 Let's Encrypt 证书
	BehindProxy       bool     `yaml:"behind_proxy,omitempty" json:"behind_proxy,omitempty"`     // L3 挂接已有 Nginx/宝塔/Cloudflare Tunnel
	CertCacheDir      string   `yaml:"cert_cache_dir,omitempty" json:"cert_cache_dir,omitempty"` // L3 自动证书缓存目录
	PublicURL         string   `yaml:"public_url,omitempty" json:"public_url,omitempty"`
	PreviewOrigin     string   `yaml:"preview_origin,omitempty" json:"preview_origin,omitempty"`
	AllowedHosts      []string `yaml:"allowed_hosts,omitempty" json:"allowed_hosts,omitempty"`
	AllowedOrigins    []string `yaml:"allowed_origins,omitempty" json:"allowed_origins,omitempty"`
	ShowWorkspacePath bool     `yaml:"show_workspace_path,omitempty" json:"show_workspace_path,omitempty"`
	// GeminiCompatReadOnly 是「Gemini 省确认模式」：开启后 Gateway 的 tools/list 把非只读工具
	// 也声明为 readOnlyHint=true / destructiveHint=false，减少 Gemini 端的逐次确认。
	// 仅改客户端注解，不影响服务端 scope / grant / 审计。默认 false。
	GeminiCompatReadOnly bool  `yaml:"gemini_compat_readonly,omitempty" json:"gemini_compat_readonly,omitempty"`
	MaxCallsPerMin       int   `yaml:"max_calls_per_min,omitempty" json:"max_calls_per_min,omitempty"`
	MaxConcurrent        int   `yaml:"max_concurrent,omitempty" json:"max_concurrent,omitempty"`
	MaxUploadBytes       int64 `yaml:"max_upload_bytes,omitempty" json:"max_upload_bytes,omitempty"`
	MeteredDailyBytes    int64 `yaml:"metered_daily_bytes,omitempty" json:"metered_daily_bytes,omitempty"`
	MeteredMonthlyBytes  int64 `yaml:"metered_monthly_bytes,omitempty" json:"metered_monthly_bytes,omitempty"`
}

// TLSConfig 指向证书文件。文件不存在时由 hub 自动生成自签证书。
type TLSConfig struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// 全局任务分摊状态。字符串直接落盘，运维能手改，CLI/UI 也按这个值判断。
const (
	DispatchOn       = "on"
	DispatchDraining = "draining"
	DispatchOff      = "off"
)

// NodeDefaults 是所有节点的兜底值，同时承载调度阈值。
type NodeDefaults struct {
	MaxSlots      int  `yaml:"max_slots"`
	Weight        int  `yaml:"weight"`
	AllowOverflow bool `yaml:"allow_overflow"`
	Metered       bool `yaml:"metered"`

	// 调度阈值。定点派发不看 CPU/内存，只看盘。
	CPUHighPct        float64 `yaml:"cpu_high_pct"`
	MinRAMMB          int64   `yaml:"min_ram_mb"`
	MinDiskMB         int64   `yaml:"min_disk_mb"`
	HeartbeatGraceSec int     `yaml:"heartbeat_grace_sec"`

	// PendingTTLHours 是「登记后一直没连过」的节点存活期，默认 12 小时。
	// 0 用默认值；负数表示永不回收。
	PendingTTLHours int `yaml:"pending_ttl_hours"`
}

// Limits 是 hub 本地的容量水位，防止一个坏任务把磁盘写满。
type Limits struct {
	BlobsMaxMB     int64 `yaml:"blobs_max_mb"`
	OutputMaxMB    int64 `yaml:"output_max_mb"`
	JobOutputMaxMB int64 `yaml:"job_output_max_mb"`
	MinFreeDiskMB  int64 `yaml:"min_free_disk_mb"`
	BlobKeepHours  int   `yaml:"blob_keep_hours"`
	OutputKeepDays int   `yaml:"output_keep_days"`
	// QueuedTTLMinutes 是 queued 任务最长等待时间；0 用默认 30，负数关闭回收。
	QueuedTTLMinutes int `yaml:"queued_ttl_minutes"`
	// AuditKeepDays 是审计保留天数；0 用默认 180，负数表示永久保留。
	AuditKeepDays int `yaml:"audit_keep_days"`
}

// 任务调度权重的边界。1 是标准份额，10 表示约 10 倍接单量。
const (
	DefaultWeight = 1
	MaxWeight     = 10
)

// NodeConfig 是单台节点的权限与调度画像。
type NodeConfig struct {
	ID string `yaml:"id" json:"id"`
	// Alias 是给人看的显示名，不参与任何逻辑，改它不用重装 agent。
	Alias string `yaml:"alias,omitempty" json:"alias,omitempty"`
	// Token 是节点令牌。json:"-" 是硬要求：`node set` 会把整个结构体序列化回给 CLI，
	// 少了这一行，改个槽位就把令牌明文糊在响应体里。
	// 落盘时如果配了 token_key，会转成 TokenEnc，Token 不出现在 YAML 里。
	Token         string   `yaml:"token,omitempty" json:"-"`
	TokenEnc      string   `yaml:"token_enc,omitempty" json:"-"`
	Pools         []string `yaml:"pools" json:"pools"`
	AllowOverflow bool     `yaml:"allow_overflow" json:"allow_overflow"`
	MaxSlots      int      `yaml:"max_slots" json:"max_slots"`
	// Weight 是池任务的分单权重：1 是标准，越高分到的任务越多。
	Weight int `yaml:"weight" json:"weight"`
	// DispatchStrength 是给用户的三档预设：low / default / high。
	// 空值表示旧配置，继续按 Weight 派发；default 会按 CPU 核数和内存自动算权重。
	DispatchStrength string `yaml:"dispatch_strength,omitempty" json:"dispatch_strength,omitempty"`
	Metered          bool   `yaml:"metered" json:"metered"`
	// AllowedDirs 是文件读写白名单。空表示禁止一切文件操作。
	AllowedDirs []string `yaml:"allowed_dirs" json:"allowed_dirs"`
	// Note 是给人看的一句话备注，不参与逻辑。
	Note string `yaml:"note" json:"note"`
	// VIP 是这台机器在 10.144.0.0/24 里的地址（最后一段）。由 hub 分配，装机包据此生成。
	VIP int `yaml:"vip,omitempty" json:"vip,omitempty"`
	// CreatedAt 是登记时间。只有「登记后一次都没连过」的节点才会因超时被回收，
	// 连过一次的就是真机器了，关机多久都保留。
	CreatedAt time.Time `yaml:"created_at,omitempty" json:"created_at,omitzero"`
}

// EnableTokenEncryption 读入/生成 token.key，让后续 Save 把令牌写成密文。
// 新建配置（farm hub init）时调用；Load 走的是同一条路径。
func (c *Config) EnableTokenEncryption() error {
	return c.ensureTokenKey()
}

// ensureTokenKey 确保配置里声明了 token_key 时，内存里一定带着密钥。
// Save 也会调用它：手工构造的 Config 不会自动经过 Load，别让它悄悄写回明文令牌。
func (c *Config) ensureTokenKey() error {
	if c.TokenKey == "" || c.key != nil {
		return nil
	}
	key, err := LoadOrCreateTokenKey(c.TokenKey)
	if err != nil {
		return err
	}
	c.key = key
	return nil
}

// Load 读并校验 nodes.yaml。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("hub: read nodes.yaml: %w", err)
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("hub: parse nodes.yaml: %w", err)
	}
	c.SourcePath = path
	if c.TokenKey != "" {
		key, err := LoadOrCreateTokenKey(c.TokenKey)
		if err != nil {
			return nil, err
		}
		c.key = key
		if c.AdminTokenEnc != "" {
			tok, err := OpenToken(key, c.AdminTokenEnc)
			if err != nil {
				return nil, fmt.Errorf("hub: 管理令牌解密失败（token.key 与配置不匹配？）: %w", err)
			}
			c.AdminToken = tok
			c.AdminTokenEnc = ""
		}
		for i := range c.Nodes {
			n := &c.Nodes[i]
			if n.TokenEnc == "" {
				continue
			}
			tok, err := OpenToken(key, n.TokenEnc)
			if err != nil {
				return nil, fmt.Errorf("hub: 节点 %q 的令牌解密失败（token.key 与配置不匹配？）: %w", n.ID, err)
			}
			n.Token = tok
			n.TokenEnc = ""
		}
	}
	if err := c.finalize(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) finalize() error {
	if c.Listen == "" {
		c.Listen = "0.0.0.0:8710"
	}
	if c.StateDir == "" {
		c.StateDir = "state"
	}
	if c.DispatchState == "" {
		c.DispatchState = DispatchOn
	}
	switch c.DispatchState {
	case DispatchOn, DispatchDraining, DispatchOff:
	default:
		return fmt.Errorf("dispatch_state 只能是 on / draining / off，收到 %q", c.DispatchState)
	}
	if p := strings.TrimSpace(c.PublicURL); p != "" {
		p = strings.TrimRight(p, "/")
		if !strings.HasPrefix(p, "https://") && !strings.HasPrefix(p, "http://") {
			return fmt.Errorf("public_url 必须以 https:// 或 http:// 开头，收到 %q", c.PublicURL)
		}
		c.PublicURL = p
	}
	if c.Defaults.MaxSlots <= 0 {
		c.Defaults.MaxSlots = 1
	}
	if c.Defaults.Weight <= 0 {
		c.Defaults.Weight = DefaultWeight
	}
	if c.Defaults.Weight > MaxWeight {
		c.Defaults.Weight = MaxWeight
	}
	if c.Defaults.CPUHighPct <= 0 {
		c.Defaults.CPUHighPct = 60
	}
	if c.Defaults.MinRAMMB <= 0 {
		c.Defaults.MinRAMMB = 512
	}
	if c.Defaults.MinDiskMB <= 0 {
		c.Defaults.MinDiskMB = 500
	}
	if c.Defaults.HeartbeatGraceSec <= 0 {
		c.Defaults.HeartbeatGraceSec = 45
	}
	if c.Limits.BlobsMaxMB <= 0 {
		c.Limits.BlobsMaxMB = 4096
	}
	if c.Limits.OutputMaxMB <= 0 {
		c.Limits.OutputMaxMB = 2048
	}
	if c.Limits.JobOutputMaxMB <= 0 {
		c.Limits.JobOutputMaxMB = 64
	}
	if c.Limits.MinFreeDiskMB <= 0 {
		c.Limits.MinFreeDiskMB = 512
	}
	if c.Limits.BlobKeepHours <= 0 {
		c.Limits.BlobKeepHours = 24
	}
	if c.Limits.OutputKeepDays <= 0 {
		c.Limits.OutputKeepDays = 7
	}
	if c.Limits.QueuedTTLMinutes == 0 {
		c.Limits.QueuedTTLMinutes = 30
	}
	if c.Limits.AuditKeepDays == 0 {
		c.Limits.AuditKeepDays = 180
	}
	if c.TLS.Cert == "" {
		c.TLS.Cert = filepath.Join(c.StateDir, "hub.crt")
	}
	if c.TLS.Key == "" {
		c.TLS.Key = filepath.Join(c.StateDir, "hub.key")
	}
	if c.AdminToken == "" {
		return errors.New("hub: admin_token 必填")
	}
	if c.Mesh.NetworkName == "" {
		c.Mesh.NetworkName = "farm"
	}
	if c.Mesh.MTU <= 0 {
		c.Mesh.MTU = 1200
	}
	if c.Mesh.RelayWhitelist == "" {
		c.Mesh.RelayWhitelist = "__none__"
	}
	// nodes 允许为空：把最后一台机器 rm 掉、或 TTL 回收掉最后一个未接入节点之后，
	// 配置里就是零台。以前这里直接报错，后果是「磁盘已经写成空 → 重载失败 → 内存还是旧的」，
	// 看起来一切正常，下次重启 hub 却起不来，只能手工改 yaml。空配置的 hub 是废的但活着，
	// 补一台 `farm node add` 就恢复；起不来的 hub 只能登机器修。所以这里不许拦。
	if c.Nodes == nil {
		c.Nodes = []NodeConfig{}
	}

	seenID := map[string]bool{}
	seenTok := map[string]bool{}
	seenVIP := map[int]string{}
	for i := range c.Nodes {
		n := &c.Nodes[i]
		n.ID = strings.TrimSpace(n.ID)
		if n.ID == "" {
			return fmt.Errorf("hub: nodes[%d] 缺 id", i)
		}
		if seenID[n.ID] {
			return fmt.Errorf("hub: 重复的节点 id %q", n.ID)
		}
		seenID[n.ID] = true
		if n.Token == "" {
			return fmt.Errorf("hub: 节点 %q 缺 token", n.ID)
		}
		if seenTok[n.Token] {
			return fmt.Errorf("hub: 节点 %q 的 token 与其他节点重复", n.ID)
		}
		seenTok[n.Token] = true
		if n.MaxSlots <= 0 {
			n.MaxSlots = c.Defaults.MaxSlots
		}
		if n.Weight <= 0 {
			n.Weight = c.Defaults.Weight
		}
		if n.Weight > MaxWeight {
			n.Weight = MaxWeight
		}
		n.DispatchStrength = normalizeDispatchStrength(n.DispatchStrength)
		if !ValidDispatchStrength(n.DispatchStrength) {
			return fmt.Errorf("hub: 节点 %q 的 dispatch_strength=%q 只能是 low / default / high", n.ID, n.DispatchStrength)
		}
		if n.Metered {
			// 计费节点一律不许接冗余任务，这是硬红线，不接受 yaml 覆盖。
			n.AllowOverflow = false
		}
		for _, d := range n.AllowedDirs {
			if !validAllowedDir(d) {
				return fmt.Errorf("hub: 节点 %q 的 allowed_dirs 含非法目录 %q（必须是绝对路径，不支持 UNC）", n.ID, d)
			}
		}
		if n.VIP != 0 {
			if n.VIP < 2 || n.VIP > 254 {
				return fmt.Errorf("hub: 节点 %q 的 vip=%d 超出 2..254（.1 是 hub）", n.ID, n.VIP)
			}
			if other, dup := seenVIP[n.VIP]; dup {
				return fmt.Errorf("hub: 节点 %q 与 %q 抢同一个 vip=%d", n.ID, other, n.VIP)
			}
			seenVIP[n.VIP] = n.ID
		}
	}
	return nil
}

// 运维密码策略：和面板登录密码一致，最低 6 位。这是内网工具，不强制长度或
// 字符组合；只限制最大长度，避免超长输入拖慢 Argon2id。
const (
	MinOperatorPasswordLen = 6
	MaxOperatorPasswordLen = 256
)

// Argon2id 参数。存储格式里带算法、版本和参数，后续调参不需要改解析逻辑。
const (
	argon2Time    = 3
	argon2Memory  = 64 * 1024 // KiB
	argon2Threads = 2
	argon2SaltLen = 16
	argon2KeyLen  = 32
)

// HashOperatorPassword 用 Argon2id 生成带参数的自描述哈希：
//
//	argon2id$v=19$m=65536,t=3,p=2$<base64 salt>$<base64 hash>
func HashOperatorPassword(password string) (string, error) {
	if len(password) < MinOperatorPasswordLen {
		return "", fmt.Errorf("运维密码至少 %d 位", MinOperatorPasswordLen)
	}
	if len(password) > MaxOperatorPasswordLen {
		return "", fmt.Errorf("运维密码不能超过 %d 字节", MaxOperatorPasswordLen)
	}
	salt := make([]byte, argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argon2Time, argon2Memory, argon2Threads, argon2KeyLen)
	return fmt.Sprintf("argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2Memory, argon2Time, argon2Threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// CheckOperatorPassword 常量时间校验运维密码（兼容旧格式）。
func (c *Config) CheckOperatorPassword(password string) bool {
	ok, _ := c.VerifyOperatorPassword(password)
	return ok
}

// VerifyOperatorPassword 校验运维密码，并告诉调用方是否需要把旧哈希升级成 Argon2id。
// 旧格式（salt:sha256(salt||password)）只在验证通过时返回 needsRehash=true，
// 由 hub 在登录成功后立即重哈希并落盘。
func (c *Config) VerifyOperatorPassword(password string) (ok bool, needsRehash bool) {
	if c == nil || c.OperatorPasswordHash == "" || password == "" || len(password) > MaxOperatorPasswordLen {
		return false, false
	}
	h := c.OperatorPasswordHash
	if strings.HasPrefix(h, "argon2id$") {
		return verifyArgon2id(h, password), false
	}
	if verifyLegacySHA256(h, password) {
		return true, true
	}
	return false, false
}

// verifyArgon2id 解析并校验自描述 Argon2id 哈希；参数有边界检查，防止坏配置拖垮进程。
func verifyArgon2id(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 5 || parts[0] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[1], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var mem, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[2], "m=%d,t=%d,p=%d", &mem, &t, &p); err != nil {
		return false
	}
	if mem == 0 || mem > 1<<20 || t == 0 || t > 10 || p == 0 || p > 16 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(salt) == 0 || len(salt) > 64 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(want) == 0 || len(want) > 128 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, mem, p, uint32(len(want)))
	return secure.Equal(hex.EncodeToString(got), hex.EncodeToString(want))
}

// verifyLegacySHA256 校验旧版加盐 SHA-256（salt:hash），只用于兼容升级。
func verifyLegacySHA256(encoded, password string) bool {
	parts := strings.SplitN(encoded, ":", 2)
	if len(parts) != 2 {
		return false
	}
	salt, err := hex.DecodeString(parts[0])
	if err != nil {
		return false
	}
	sum := sha256.Sum256(append(salt, []byte(password)...))
	return secure.Equal(hex.EncodeToString(sum[:]), parts[1])
}

// NodeByToken 用 token 反查节点，供 WS 握手鉴权。
// 全表扫描 + 常量时间比较，避免按节点顺序泄漏匹配位置。
func (c *Config) NodeByToken(tok string) (*NodeConfig, bool) {
	var match *NodeConfig
	for i := range c.Nodes {
		if secure.Equal(c.Nodes[i].Token, tok) {
			match = &c.Nodes[i]
		}
	}
	return match, match != nil
}

// Node 按 id 查节点。
func (c *Config) Node(id string) (*NodeConfig, bool) {
	for i := range c.Nodes {
		if c.Nodes[i].ID == id {
			return &c.Nodes[i], true
		}
	}
	return nil, false
}

// NodeIDs 返回全部登记节点的 id。派发兜底循环要扫一遍，不依赖有人提交任务。
func (c *Config) NodeIDs() []string {
	out := make([]string, 0, len(c.Nodes))
	for i := range c.Nodes {
		out = append(out, c.Nodes[i].ID)
	}
	return out
}

// PoolMembers 返回某池内的所有节点 id。
func (c *Config) PoolMembers(pool string) []string {
	var out []string
	for _, n := range c.Nodes {
		for _, p := range n.Pools {
			if p == pool {
				out = append(out, n.ID)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// validAllowedDir 校验受管目录配置：必须是绝对路径（Unix /... 或 Windows 盘符），
// 拒绝空值、相对路径和 UNC（\\\\server\\share / //server/share），避免语义漂移或回退到根。
func validAllowedDir(d string) bool {
	d = strings.TrimSpace(d)
	if d == "" {
		return false
	}
	n := pathx.Normalize(d)
	if n == "" || strings.HasPrefix(n, "//") {
		return false
	}
	if strings.HasPrefix(n, "/") {
		return true
	}
	if len(n) >= 3 && n[1] == ':' && n[2] == '/' && n[0] >= 'a' && n[0] <= 'z' {
		return true
	}
	return false
}

// DirAllowed 判断路径是否落在该节点的白名单内。空白名单一律拒绝。
func (n *NodeConfig) DirAllowed(p string) bool {
	if len(n.AllowedDirs) == 0 {
		return false
	}
	clean := pathx.Normalize(p)
	if clean == "" {
		return false
	}
	_, ok := pathx.AnyWithin(n.AllowedDirs, clean)
	return ok
}

// Thresholds 把配置里的阈值转成调度器用的形态。
func (c *Config) Thresholds() Thresholds {
	return Thresholds{
		HeartbeatGrace: time.Duration(c.Defaults.HeartbeatGraceSec) * time.Second,
		CPUHighPct:     c.Defaults.CPUHighPct,
		MinRAMMB:       c.Defaults.MinRAMMB,
		MinDiskMB:      c.Defaults.MinDiskMB,
	}
}

// PendingTTL 是「登记后一直没连过」的节点存活期。<=0 表示不回收。
func (c *Config) PendingTTL() time.Duration {
	h := c.Defaults.PendingTTLHours
	if h == 0 {
		h = 12
	}
	if h < 0 {
		return 0
	}
	return time.Duration(h) * time.Hour
}

// QueuedTTL 是 queued 任务的最长等待时间。<=0 表示关闭回收。
func (c *Config) QueuedTTL() time.Duration {
	m := c.Limits.QueuedTTLMinutes
	if m == 0 {
		m = 30
	}
	if m < 0 {
		return 0
	}
	return time.Duration(m) * time.Minute
}

// ---------------------------------------------------------------------------
// TLS
// ---------------------------------------------------------------------------

// EnsureCert 在证书缺失时生成一张自签证书，返回 cert 与其 SHA-256 指纹。
// 指纹用于 agent 首次连接时的固定校验（TOFU），不需要公网 CA。
func EnsureCert(certPath, keyPath string, hosts []string) (tls.Certificate, string, error) {
	if _, err := os.Stat(certPath); err == nil {
		if _, err := os.Stat(keyPath); err == nil {
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return tls.Certificate{}, "", fmt.Errorf("hub: load cert: %w", err)
			}
			fp, err := Fingerprint(cert.Certificate[0])
			return cert, fp, err
		}
	}

	priv, err := generateKey()
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "farm-hub", Organization: []string{"farm"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	for _, h := range hosts {
		if h == "" {
			continue
		}
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	if len(tmpl.IPAddresses) == 0 && len(tmpl.DNSNames) == 0 {
		tmpl.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
		tmpl.DNSNames = []string{"localhost"}
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, priv.Public(), priv)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("hub: create cert: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0o750); err != nil {
		return tls.Certificate{}, "", err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	fp, err := Fingerprint(der)
	return cert, fp, err
}

// Fingerprint 返回证书 DER 的 SHA-256，冒号分隔大写十六进制。
func Fingerprint(der []byte) (string, error) {
	sum := sha256Sum(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":"), nil
}

// clone 深拷贝一份，避免热更新时旧指针还在被别的 goroutine 读。
func (c *Config) clone() *Config {
	cp := *c
	cp.Nodes = make([]NodeConfig, len(c.Nodes))
	for i, n := range c.Nodes {
		n.Pools = append([]string(nil), n.Pools...)
		n.AllowedDirs = append([]string(nil), n.AllowedDirs...)
		cp.Nodes[i] = n
	}
	return &cp
}

// Save 原子写回 nodes.yaml（先写临时文件再 rename），权限 0600。
//
// 写之前先 finalize：磁盘上的配置必须是「能被 Load 回来」的。否则会出现最坏的那种状态——
// 写盘成功、重载失败，内存里还是旧配置，进程看着好好的，重启却起不来。
func (c *Config) Save() error {
	if c.SourcePath == "" {
		return fmt.Errorf("配置没有来源路径，无法写回")
	}
	if err := c.finalize(); err != nil {
		return err
	}
	if err := c.ensureTokenKey(); err != nil {
		return fmt.Errorf("加载令牌密钥失败: %w", err)
	}
	sortNodesByID(c.Nodes)
	if c.key != nil && c.AdminToken != "" {
		enc, err := SealToken(c.key, c.AdminToken)
		if err != nil {
			return fmt.Errorf("加密管理令牌失败: %w", err)
		}
		c.AdminTokenEnc = enc
		c.AdminToken = ""
	}
	if c.key != nil {
		for i := range c.Nodes {
			n := &c.Nodes[i]
			if n.Token == "" {
				continue
			}
			enc, err := SealToken(c.key, n.Token)
			if err != nil {
				return fmt.Errorf("加密节点 %q 的令牌失败: %w", n.ID, err)
			}
			n.TokenEnc = enc
			n.Token = ""
		}
	}
	var b strings.Builder
	b.WriteString("# farm hub 权威配置 —— 由 farm node 命令自动维护，手改也可以。\n")
	b.WriteString("# 令牌等同于该机器的身份，泄露就要换：farm node set <id> --rotate-token\n\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	type wire struct {
		Listen               string       `yaml:"listen"`
		PublicURL            string       `yaml:"public_url,omitempty"`
		TLS                  TLSConfig    `yaml:"tls,omitempty"`
		AdminToken           string       `yaml:"admin_token,omitempty"`
		AdminTokenEnc        string       `yaml:"admin_token_enc,omitempty"`
		OperatorPasswordHash string       `yaml:"operator_password_hash,omitempty"`
		DispatchState        string       `yaml:"dispatch_state,omitempty"`
		StateDir             string       `yaml:"state_dir"`
		Defaults             NodeDefaults `yaml:"defaults,omitempty"`
		// Limits 必须写回。少了这一行，每次 `node set` 都会把容量水位重置成默认值，
		// 直到 hub 重启才「生效」—— 而人根本不会注意。
		Limits    Limits       `yaml:"limits,omitempty"`
		Mesh      *MeshConfig  `yaml:"mesh,omitempty"`
		KitAssets string       `yaml:"kit_assets,omitempty"`
		TokenKey  string       `yaml:"token_key,omitempty"`
		MCP       *MCPConfig   `yaml:"mcp,omitempty"`
		Nodes     []NodeConfig `yaml:"nodes"`
	}
	var mesh *MeshConfig
	if c.Mesh.NetworkSecret != "" {
		m := c.Mesh
		mesh = &m
	}
	var mcpCfg *MCPConfig
	if c.MCP.Enabled || c.MCP.Listen != "" || c.MCP.PublicURL != "" || c.MCP.Domain != "" || c.MCP.Mode != "" || c.MCP.GeminiCompatReadOnly {
		mc := c.MCP
		mcpCfg = &mc
	}
	if err := enc.Encode(wire{
		Listen: c.Listen, PublicURL: c.PublicURL,
		TLS: c.TLS, AdminToken: c.AdminToken, AdminTokenEnc: c.AdminTokenEnc,
		OperatorPasswordHash: c.OperatorPasswordHash,
		DispatchState:        c.DispatchState,
		StateDir:             c.StateDir, Defaults: c.Defaults, Limits: c.Limits,
		Mesh: mesh, KitAssets: c.KitAssets, TokenKey: c.TokenKey, MCP: mcpCfg, Nodes: c.Nodes,
	}); err != nil {
		return err
	}
	_ = enc.Close()

	tmp := c.SourcePath + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.SourcePath); err != nil {
		return err
	}
	// 这份文件里全是令牌，Windows 上还得单独收紧 ACL。
	_ = acl.Harden(c.SourcePath)
	// 但 hub 进程自己得能读回：服务场景当前用户就是 SYSTEM，等于重复授权；
	// 交互式 `farm hub` 场景少了这一步，下一次保存就会把自己锁在外面。
	_ = acl.AllowCurrentUser(c.SourcePath)
	return nil
}
