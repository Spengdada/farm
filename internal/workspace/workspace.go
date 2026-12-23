// Package workspace 实现 Worker 本地受控项目工作区引擎。
//
// 安全原则：
//   - AI 只能访问管理员在 workspaces.yaml 中显式登记的工作区。
//   - 只接受工作区内的相对路径；拒绝 ../、绝对路径、盘符切换、UNC 与逃逸软链接/Junction。
//   - 默认排除 node_modules、.git、dist 等构建目录，并默认禁止读取 .env、私钥、凭证文件。
//   - 写入采用临时文件 + 原子替换，支持 SHA-256 乐观并发校验。
//   - 构建检查仅允许调用管理员预注册的任务名，绝不接受任意 shell 字符串。
package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/spengdada/farm/internal/protocol"
)

const (
	// DefaultMaxFileSize 单文件默认最大读取/写入字节数（1 MiB）。
	DefaultMaxFileSize int64 = 1 << 20
	// DefaultMaxSearchBytes 搜索默认最大扫描字节数（32 MiB）。
	DefaultMaxSearchBytes int64 = 32 << 20
	// DefaultMaxSearchFiles 搜索默认最大扫描文件数。
	DefaultMaxSearchFiles = 2000
	// DefaultMaxDiffBytes Git diff 默认最大返回字节数（512 KiB）。
	DefaultMaxDiffBytes = 512 << 10
)

// TaskDef 是管理员预注册的构建/测试/检查任务。
// Command 是固定可执行程序，Args 是固定参数列表；绝不拼接 AI 提供的任何字符串。
type TaskDef struct {
	Command    string   `yaml:"command" json:"command"`
	Args       []string `yaml:"args,omitempty" json:"args,omitempty"`
	TimeoutSec int      `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
	WorkSubDir string   `yaml:"work_subdir,omitempty" json:"work_subdir,omitempty"`
}

// Config 是单个登记的工作区。
type Config struct {
	WorkspaceID       string             `yaml:"workspace_id" json:"workspace_id"`
	Name              string             `yaml:"name" json:"name"`
	NodeID            string             `yaml:"node_id,omitempty" json:"node_id,omitempty"`
	RootPath          string             `yaml:"root_path" json:"root_path"`
	Enabled           bool               `yaml:"enabled" json:"enabled"`
	ReadEnabled       bool               `yaml:"read_enabled" json:"read_enabled"`
	WriteEnabled      bool               `yaml:"write_enabled" json:"write_enabled"`
	GitEnabled        bool               `yaml:"git_enabled" json:"git_enabled"`
	TasksEnabled      bool               `yaml:"tasks_enabled" json:"tasks_enabled"`
	AllowAnyCommand   bool               `yaml:"allow_any_command,omitempty" json:"allow_any_command,omitempty"`
	MaxFileSize       int64              `yaml:"max_file_size,omitempty" json:"max_file_size,omitempty"`
	AllowedExtensions []string           `yaml:"allowed_extensions,omitempty" json:"allowed_extensions,omitempty"`
	DeniedPaths       []string           `yaml:"denied_paths,omitempty" json:"denied_paths,omitempty"`
	Tasks             map[string]TaskDef `yaml:"tasks,omitempty" json:"tasks,omitempty"`
	UpdatedAt         string             `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`

	normRoot string `yaml:"-" json:"-"`
	realRoot string `yaml:"-" json:"-"`
}

type fileConfig struct {
	Workspaces []Config `yaml:"workspaces"`
}

// Registry 管理本机登记的所有工作区（从 <WorkDir>/workspaces.yaml 加载）。
type Registry struct {
	path string

	mu     sync.RWMutex
	byID   map[string]*Config
	loaded time.Time
	modAt  time.Time
}

// NewRegistry 创建工作区注册表。path 不存在时视为「暂无工作区」，不报错。
func NewRegistry(path string) *Registry {
	r := &Registry{
		path: path,
		byID: make(map[string]*Config),
	}
	_ = r.Reload()
	return r
}

// NewRegistryFromConfigs 用于测试或内存构造。
func NewRegistryFromConfigs(configs []Config) (*Registry, error) {
	r := &Registry{
		byID: make(map[string]*Config, len(configs)),
	}
	for i := range configs {
		c := configs[i]
		if err := normalizeConfig(&c); err != nil {
			return nil, err
		}
		r.byID[c.WorkspaceID] = &c
	}
	return r, nil
}

// Reload 从磁盘重新加载 workspaces.yaml（文件变更时热更新）。
func (r *Registry) Reload() error {
	if r.path == "" {
		return nil
	}
	fi, err := os.Stat(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			r.mu.Lock()
			r.byID = make(map[string]*Config)
			r.modAt = time.Time{}
			r.loaded = time.Now()
			r.mu.Unlock()
			return nil
		}
		return err
	}
	r.mu.RLock()
	unchanged := !r.modAt.IsZero() && fi.ModTime().Equal(r.modAt)
	r.mu.RUnlock()
	if unchanged {
		return nil
	}
	b, err := os.ReadFile(r.path)
	if err != nil {
		return err
	}
	var fc fileConfig
	if err := yaml.Unmarshal(b, &fc); err != nil {
		return fmt.Errorf("workspace: 解析 %s 失败: %w", r.path, err)
	}
	m := make(map[string]*Config, len(fc.Workspaces))
	for i := range fc.Workspaces {
		c := fc.Workspaces[i]
		if err := normalizeConfig(&c); err != nil {
			return fmt.Errorf("workspace %q: %w", c.WorkspaceID, err)
		}
		m[c.WorkspaceID] = &c
	}
	r.mu.Lock()
	r.byID = m
	r.modAt = fi.ModTime()
	r.loaded = time.Now()
	r.mu.Unlock()
	return nil
}

func normalizeConfig(c *Config) error {
	c.WorkspaceID = strings.TrimSpace(c.WorkspaceID)
	if c.WorkspaceID == "" {
		return fmt.Errorf("workspace_id 不能为空")
	}
	if strings.TrimSpace(c.RootPath) == "" {
		return fmt.Errorf("root_path 不能为空")
	}
	abs, err := filepath.Abs(c.RootPath)
	if err != nil {
		return fmt.Errorf("规范化 root_path 失败: %w", err)
	}
	abs = filepath.Clean(abs)
	c.RootPath = abs
	c.normRoot = normalizeForCompare(abs)
	real := abs
	if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		real = filepath.Clean(resolved)
	}
	c.realRoot = normalizeForCompare(real)
	if c.Name == "" {
		c.Name = c.WorkspaceID
	}
	if c.MaxFileSize <= 0 {
		c.MaxFileSize = DefaultMaxFileSize
	}
	for i, ext := range c.AllowedExtensions {
		e := strings.ToLower(strings.TrimSpace(ext))
		if e != "" && !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		c.AllowedExtensions[i] = e
	}
	return nil
}

// Get 返回指定 workspace 的副本（热检测文件 mtime）。
func (r *Registry) Get(id string) (*Config, bool) {
	_ = r.Reload()
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.byID[id]
	if !ok {
		return nil, false
	}
	cp := *c
	return &cp, true
}

// Summaries 返回所有已登记工作区的摘要（不含任务具体命令行，只含任务名）。
func (r *Registry) Summaries(nodeID string) []protocol.WorkspaceSummary {
	_ = r.Reload()
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]protocol.WorkspaceSummary, 0, len(r.byID))
	for _, c := range r.byID {
		var taskNames []string
		for k := range c.Tasks {
			taskNames = append(taskNames, k)
		}
		sort.Strings(taskNames)
		nid := c.NodeID
		if nid == "" {
			nid = nodeID
		}
		out = append(out, protocol.WorkspaceSummary{
			WorkspaceID:       c.WorkspaceID,
			Name:              c.Name,
			NodeID:            nid,
			RootPath:          c.RootPath,
			Enabled:           c.Enabled,
			ReadEnabled:       c.ReadEnabled,
			WriteEnabled:      c.WriteEnabled,
			GitEnabled:        c.GitEnabled,
			TasksEnabled:      c.TasksEnabled,
			AllowAnyCommand:   c.AllowAnyCommand,
			Tasks:             taskNames,
			MaxFileSize:       c.MaxFileSize,
			AllowedExtensions: append([]string(nil), c.AllowedExtensions...),
			UpdatedAt:         c.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WorkspaceID < out[j].WorkspaceID })
	return out
}
