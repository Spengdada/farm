package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/spengdada/farm/internal/workspace"
)

type localWorkspaceFile struct {
	Workspaces []workspace.Config `yaml:"workspaces"`
}

func parseWorkDirArg(cmdLine string) string {
	// Parse --workdir <path> or --workdir=<path> from a service ImagePath.
	for _, key := range []string{"--workdir=", "--workdir "} {
		idx := strings.Index(cmdLine, key)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(cmdLine[idx+len(key):])
		if rest == "" {
			continue
		}
		if rest[0] == '"' {
			if end := strings.Index(rest[1:], `"`); end >= 0 {
				return strings.TrimSpace(rest[1 : end+1])
			}
			return ""
		}
		if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
			return strings.TrimSpace(rest[:sp])
		}
		return rest
	}
	return ""
}

func windowsAgentWorkDir() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	out, err := exec.Command("reg", "query", `HKLM\SYSTEM\CurrentControlSet\Services\farm-agent`, "/v", "ImagePath").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "ImagePath") && strings.Contains(line, "--workdir") {
			if dir := parseWorkDirArg(line); dir != "" {
				return dir
			}
		}
	}
	return ""
}

func localWorkspacesPath(cfgPath string) string {
	if env := strings.TrimSpace(os.Getenv("FARM_WORK_DIR")); env != "" {
		return filepath.Join(env, "workspaces.yaml")
	}
	if runtime.GOOS == "windows" {
		if dir := windowsAgentWorkDir(); dir != "" {
			return filepath.Join(dir, "workspaces.yaml")
		}
		if fi, err := os.Stat(`D:\farm-work`); err == nil && fi.IsDir() {
			return filepath.Join(`D:\farm-work`, "workspaces.yaml")
		}
		if fi, err := os.Stat(`C:\farm-work`); err == nil && fi.IsDir() {
			return filepath.Join(`C:\farm-work`, "workspaces.yaml")
		}
	} else {
		if fi, err := os.Stat("/var/lib/farm/work"); err == nil && fi.IsDir() {
			return "/var/lib/farm/work/workspaces.yaml"
		}
	}
	if cfgPath != "" {
		return filepath.Join(filepath.Dir(cfgPath), "work", "workspaces.yaml")
	}
	return "workspaces.yaml"
}

func readLocalWorkspaces(path string) ([]workspace.Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []workspace.Config{}, nil
		}
		return nil, err
	}
	var fc localWorkspaceFile
	if err := yaml.Unmarshal(b, &fc); err != nil {
		return nil, err
	}
	if fc.Workspaces == nil {
		return []workspace.Config{}, nil
	}
	return fc.Workspaces, nil
}

func writeLocalWorkspaces(path string, list []workspace.Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := yaml.Marshal(localWorkspaceFile{Workspaces: list})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *server) handleMCPStatus(w http.ResponseWriter, r *http.Request) {
	out, err := s.cli().MCPStatus(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到 MCP 状态："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPClients(w http.ResponseWriter, r *http.Request) {
	out, err := s.cli().MCPClients(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到 MCP 客户端列表："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPClientToggle(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少 client_id")
		return
	}
	var body struct {
		Disabled bool `json:"disabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "参数解析失败")
		return
	}
	out, err := s.cli().MCPSetClientDisabled(r.Context(), id, body.Disabled)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "更新客户端状态失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPClientRevoke(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少 client_id")
		return
	}
	out, err := s.cli().MCPRevokeClient(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "撤销令牌失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleMCPCompatToggle 切换「Gemini 省确认模式」：把写/执行工具在 tools/list 里
// 声明为 readOnlyHint=true，减少 Gemini 每次调用的确认，但属于有风险的降级。
func (s *server) handleMCPCompatToggle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "参数解析失败")
		return
	}
	out, err := s.cli().MCPCompatSet(r.Context(), body.Enabled)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "切换省确认模式失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPGrants(w http.ResponseWriter, r *http.Request) {
	out, err := s.cli().MCPGrants(r.Context(), strings.TrimSpace(r.URL.Query().Get("client_id")))
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到授权列表："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPGrantAdd(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "参数解析失败")
		return
	}
	out, err := s.cli().MCPAddGrant(r.Context(), body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "新增授权失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *server) handleMCPGrantDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "非法授权 ID")
		return
	}
	if err := s.cli().MCPDeleteGrant(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadGateway, "撤销授权失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *server) handleMCPWorkspaces(w http.ResponseWriter, r *http.Request) {
	var (
		out map[string]any
		err error
	)
	if r.URL.Query().Get("refresh") == "1" {
		out, err = s.cli().MCPWorkspacesRefresh(r.Context())
	} else {
		out, err = s.cli().MCPWorkspaces(r.Context())
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到工作区列表："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleMCPLocalWorkspaces(w http.ResponseWriter, r *http.Request) {
	path := localWorkspacesPath(s.cfgPath)
	list, err := readLocalWorkspaces(path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取本机工作区配置失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":       path,
		"os":         runtime.GOOS,
		"workspaces": list,
	})
}

func (s *server) handleMCPLocalWorkspaceSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		WorkspaceID     string `json:"workspace_id"`
		Name            string `json:"name"`
		RootPath        string `json:"root_path"`
		Enabled         *bool  `json:"enabled"`
		ReadEnabled     *bool  `json:"read_enabled"`
		WriteEnabled    bool   `json:"write_enabled"`
		GitEnabled      bool   `json:"git_enabled"`
		TasksEnabled    bool   `json:"tasks_enabled"`
		AllowAnyCommand bool   `json:"allow_any_command"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "参数解析失败")
		return
	}
	id := strings.TrimSpace(in.WorkspaceID)
	root := strings.TrimSpace(in.RootPath)
	if id == "" || root == "" {
		writeErr(w, http.StatusBadRequest, "工作区 ID 和目录路径不能为空")
		return
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效目录路径："+err.Error())
		return
	}
	abs = filepath.Clean(abs)
	fi, err := os.Stat(abs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "目录不存在或无法访问："+abs)
		return
	}
	if !fi.IsDir() {
		writeErr(w, http.StatusBadRequest, "目标路径不是目录："+abs)
		return
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	readEnabled := true
	if in.ReadEnabled != nil {
		readEnabled = *in.ReadEnabled
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = id
	}
	cfg := workspace.Config{
		WorkspaceID:     id,
		Name:            name,
		RootPath:        abs,
		Enabled:         enabled,
		ReadEnabled:     readEnabled,
		WriteEnabled:    in.WriteEnabled,
		GitEnabled:      in.GitEnabled,
		TasksEnabled:    in.TasksEnabled,
		AllowAnyCommand: in.AllowAnyCommand,
	}
	path := localWorkspacesPath(s.cfgPath)
	list, err := readLocalWorkspaces(path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取现有工作区失败："+err.Error())
		return
	}
	replaced := false
	for i := range list {
		if list[i].WorkspaceID == id {
			cfg.Tasks = list[i].Tasks
			cfg.MaxFileSize = list[i].MaxFileSize
			cfg.AllowedExtensions = list[i].AllowedExtensions
			cfg.DeniedPaths = list[i].DeniedPaths
			cfg.NodeID = list[i].NodeID
			list[i] = cfg
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, cfg)
	}
	if err := writeLocalWorkspaces(path, list); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存 workspaces.yaml 失败："+err.Error())
		return
	}
	hubWS, synced := s.syncWorkspacesToHub(r.Context())
	resp := map[string]any{
		"ok":         true,
		"path":       path,
		"workspaces": list,
		"synced":     synced,
	}
	if synced {
		resp["hub_workspaces"] = hubWS
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) syncWorkspacesToHub(parent context.Context) (any, bool) {
	syncCtx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	out, err := s.cli().MCPWorkspacesRefresh(syncCtx)
	if err != nil || out == nil {
		return nil, false
	}
	return out["workspaces"], true
}

func (s *server) handleMCPLocalWorkspaceDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少工作区 ID")
		return
	}
	path := localWorkspacesPath(s.cfgPath)
	list, err := readLocalWorkspaces(path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取现有工作区失败："+err.Error())
		return
	}
	kept := make([]workspace.Config, 0, len(list))
	removed := false
	for _, ws := range list {
		if ws.WorkspaceID == id {
			removed = true
			continue
		}
		kept = append(kept, ws)
	}
	if !removed {
		writeErr(w, http.StatusNotFound, "工作区不存在")
		return
	}
	if err := writeLocalWorkspaces(path, kept); err != nil {
		writeErr(w, http.StatusInternalServerError, "更新 workspaces.yaml 失败："+err.Error())
		return
	}
	hubWS, synced := s.syncWorkspacesToHub(r.Context())
	resp := map[string]any{
		"ok":         true,
		"path":       path,
		"workspaces": kept,
		"synced":     synced,
	}
	if synced {
		resp["hub_workspaces"] = hubWS
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleMCPAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := queryInt(r, "limit", 50, 1, 200)
	out, err := s.cli().MCPAudit(r.Context(), strings.TrimSpace(q.Get("client_id")), strings.TrimSpace(q.Get("node_id")), limit)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拿不到 MCP 审计日志："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}
