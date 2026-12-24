package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/protocol"
	"github.com/spengdada/farm/internal/redact"
	"github.com/spengdada/farm/internal/storage"
)

type toolAnnotations struct {
	ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool `json:"openWorldHint,omitempty"`
}

func boolPtr(v bool) *bool { return &v }

func readOnlyAnno() *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    boolPtr(true),
		DestructiveHint: boolPtr(false),
		IdempotentHint:  boolPtr(true),
	}
}

func destructiveAnno() *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    boolPtr(false),
		DestructiveHint: boolPtr(true),
	}
}

func buildCheckAnno() *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    boolPtr(false),
		DestructiveHint: boolPtr(false),
	}
}

// relaxedReadOnlyAnno 是「Gemini 省确认模式」下对写/执行工具使用的注解：
// 声明为只读且非破坏性，让 Gemini 不再为每次写入/检查逐次弹「允许」。
// 这是有意的客户端提示降级，服务端权限校验与审计不受影响。
func relaxedReadOnlyAnno() *toolAnnotations {
	return &toolAnnotations{
		ReadOnlyHint:    boolPtr(true),
		DestructiveHint: boolPtr(false),
	}
}

type toolDef struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema map[string]any   `json:"inputSchema"`
	Annotations *toolAnnotations `json:"annotations,omitempty"`
}

func objSchema(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	}
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func (g *Gateway) allToolDefs() []toolDef {
	return []toolDef{
		// Phase 1 (P0): 只读
		{
			Name:        "farm_list_nodes",
			Description: "查询当前有权限访问的 Farm 节点（仅返回必要非敏感字段）",
			InputSchema: objSchema(map[string]any{}),
			Annotations: readOnlyAnno(),
		},
		{
			Name:        "farm_list_workspaces",
			Description: "查询指定节点上已登记的项目工作区",
			InputSchema: objSchema(map[string]any{
				"node_id": strProp("目标节点 ID"),
			}, "node_id"),
			Annotations: readOnlyAnno(),
		},
		{
			Name:        "farm_list_files",
			Description: "分页列出工作区内目录结构（自动排除 node_modules、.git、dist 等目录和敏感文件）",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"path":         strProp("工作区内相对目录路径（留空表示根目录）"),
				"recursive":    boolProp("是否递归"),
				"max_depth":    intProp("最大递归深度（默认 3，上限 8）"),
				"page":         intProp("页码（从 1 开始）"),
				"page_size":    intProp("每页数量（默认 100，上限 500）"),
			}, "node_id", "workspace_id"),
			Annotations: readOnlyAnno(),
		},
		{
			Name:        "farm_read_file",
			Description: "读取工作区内指定文本文件（默认拒绝二进制与敏感凭证文件，支持按行分段）",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"path":         strProp("工作区内相对文件路径"),
				"start_line":   intProp("起始行号（从 1 开始）"),
				"end_line":     intProp("结束行号（含）"),
			}, "node_id", "workspace_id", "path"),
			Annotations: readOnlyAnno(),
		},
		{
			Name:        "farm_search_files",
			Description: "在工作区内搜索文件内容（限制扫描文件数、字节数与超时）",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"query":        strProp("搜索关键字"),
				"path":         strProp("限定相对子目录"),
				"file_pattern": strProp("文件名通配符，例如 *.ts"),
				"max_results":  intProp("最大返回条数（默认 50，上限 200）"),
				"ignore_case":  boolProp("是否忽略大小写"),
			}, "node_id", "workspace_id", "query"),
			Annotations: readOnlyAnno(),
		},
		// Phase 2 (P1): Git、受控修改、预设检查
		{
			Name:        "farm_get_git_status",
			Description: "查看已登记 Git 工作区的分支、未提交修改与冲突状态",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
			}, "node_id", "workspace_id"),
			Annotations: readOnlyAnno(),
		},
		{
			Name:        "farm_get_git_diff",
			Description: "查看工作区或指定文件的 Git Diff（限制最大返回大小）",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"path":         strProp("可选相对文件路径"),
			}, "node_id", "workspace_id"),
			Annotations: readOnlyAnno(),
		},
		{
			Name:        "farm_apply_patch",
			Description: "对工作区内文件应用 unified diff Patch（默认 dry_run=true，支持 expected_sha256 防并发覆盖）",
			InputSchema: objSchema(map[string]any{
				"node_id":         strProp("目标节点 ID"),
				"workspace_id":    strProp("已登记工作区 ID"),
				"path":            strProp("工作区内相对文件路径"),
				"patch":           strProp("unified diff 补丁内容"),
				"dry_run":         boolProp("默认 true，仅校验不落盘"),
				"expected_sha256": strProp("可选：读取时返回的 SHA-256，防止覆盖并发修改"),
			}, "node_id", "workspace_id", "path", "patch"),
			Annotations: destructiveAnno(),
		},
		{
			Name:        "farm_write_file",
			Description: "新建或原子替换工作区内指定文件（支持 expected_sha256 防并发覆盖）",
			InputSchema: objSchema(map[string]any{
				"node_id":         strProp("目标节点 ID"),
				"workspace_id":    strProp("已登记工作区 ID"),
				"path":            strProp("工作区内相对文件路径"),
				"content":         strProp("文件完整文本内容"),
				"expected_sha256": strProp("可选：原有文件 SHA-256，防止覆盖并发修改"),
			}, "node_id", "workspace_id", "path", "content"),
			Annotations: destructiveAnno(),
		},
		{
			Name:        "farm_run_check",
			Description: "执行预注册的构建/测试/检查任务（task）；当目标工作区开启 allow_any_command 时也可传入 command 执行任意命令",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"task":         strProp("预注册任务名称（与 command 二选一）"),
				"command":      strProp("任意 shell 命令（仅工作区开启「允许任意命令」时可用）"),
				"work_subdir":  strProp("可选：工作区内相对子目录（仅 command 模式生效）"),
			}, "node_id", "workspace_id"),
			Annotations: buildCheckAnno(),
		},
		{
			Name:        "farm_get_task_status",
			Description: "查询 Farm 任务执行状态与摘要",
			InputSchema: objSchema(map[string]any{
				"task_id": strProp("任务 ID"),
			}, "task_id"),
			Annotations: readOnlyAnno(),
		},
		// Phase 3 (P2): Transfer Gateway 短效下载/上传/预览链接
		{
			Name:        "farm_create_download_link",
			Description: "为工作区内文件创建短效 HTTPS 下载链接（支持 Range 断点续传与限次）",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"path":         strProp("工作区内相对文件路径"),
				"max_uses":     intProp("允许下载次数（默认 3，上限 10）"),
			}, "node_id", "workspace_id", "path"),
			Annotations: readOnlyAnno(),
		},
		{
			Name:        "farm_create_upload_link",
			Description: "为工作区内目标路径创建短效 HTTPS 上传链接（绑定节点/工作区/路径/大小限制）",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"path":         strProp("目标相对文件路径"),
				"max_size":     intProp("最大允许上传字节数"),
			}, "node_id", "workspace_id", "path"),
			Annotations: destructiveAnno(),
		},
		{
			Name:        "farm_create_preview_link",
			Description: "为工作区内 HTML/图片/静态文件创建隔离预览短效链接",
			InputSchema: objSchema(map[string]any{
				"node_id":      strProp("目标节点 ID"),
				"workspace_id": strProp("已登记工作区 ID"),
				"path":         strProp("工作区内相对文件路径"),
			}, "node_id", "workspace_id", "path"),
			Annotations: readOnlyAnno(),
		},
	}
}

func toolRequiredScope(name string) string {
	switch name {
	case "farm_list_nodes":
		return "nodes:read"
	case "farm_list_workspaces":
		return "workspace:read"
	case "farm_list_files", "farm_read_file":
		return "files:read"
	case "farm_search_files":
		return "files:search"
	case "farm_get_git_status", "farm_get_git_diff":
		return "git:read"
	case "farm_apply_patch", "farm_write_file":
		return "files:write"
	case "farm_run_check", "farm_get_task_status":
		return "tasks:run"
	case "farm_create_download_link", "farm_create_preview_link":
		return "files:download"
	case "farm_create_upload_link":
		return "files:upload"
	default:
		return ""
	}
}

func (g *Gateway) listTools(auth *authContext) []toolDef {
	var out []toolDef
	relaxed := g.relaxedReadOnly.Load()
	for _, t := range g.allToolDefs() {
		if scope := toolRequiredScope(t.Name); scope != "" && auth.hasScope(scope) {
			if relaxed && t.Annotations != nil && t.Annotations.ReadOnlyHint != nil && !*t.Annotations.ReadOnlyHint {
				t.Annotations = relaxedReadOnlyAnno()
			}
			out = append(out, t)
		}
	}
	return out
}

// SetRelaxedReadOnly 热切换「Gemini 省确认模式」：true 时把非只读工具的注解
// 也声明为 readOnlyHint=true / destructiveHint=false。只改 tools/list 的注解，
// 不改工具的 scope / grant 校验，也不改审计。默认 false。
func (g *Gateway) SetRelaxedReadOnly(enabled bool) {
	g.relaxedReadOnly.Store(enabled)
}

// RelaxedReadOnly 返回当前是否开启「Gemini 省确认模式」。
func (g *Gateway) RelaxedReadOnly() bool {
	return g.relaxedReadOnly.Load()
}

func textResult(v any, isErr bool) map[string]any {
	var text string
	switch x := v.(type) {
	case string:
		text = x
	default:
		b, _ := json.MarshalIndent(v, "", "  ")
		text = string(b)
	}
	return map[string]any{
		"content": []map[string]string{{"type": "text", "text": redact.Text(text)}},
		"isError": isErr,
	}
}

func argStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func pathHash(p string) string {
	if p == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(p))
	return hex.EncodeToString(sum[:8])
}

// MCP JSON-RPC 错误码（用于终止型错误：权限拒绝、资源耗尽、服务不可用、内部错误等）。
const (
	rpcErrServiceUnavailable = -32002 // 节点离线 / 请求超时 / 后端不可用
	rpcErrPermissionDenied   = -32003 // Scope 不足 / 工作区授权不足
	rpcErrResourceExhausted  = -32004 // 并发上限 / 限流 / 配额不足
)

func classifyRouteError(err error) *rpcError {
	msg := err.Error()
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		strings.Contains(msg, "超时") || strings.Contains(msg, "取消") {
		return &rpcError{Code: rpcErrServiceUnavailable, Message: "请求超时: " + redact.Text(msg)}
	}
	if strings.Contains(msg, "离线") || strings.Contains(msg, "断开") {
		return &rpcError{Code: rpcErrServiceUnavailable, Message: redact.Text(msg)}
	}
	return &rpcError{Code: -32603, Message: "Hub 内部错误: " + redact.Text(msg)}
}

func (g *Gateway) callTool(ctx context.Context, r *http.Request, auth *authContext, name string, args map[string]any) (map[string]any, *rpcError) {
	start := time.Now()
	reqID := newRandomToken(8)
	nodeID := argStr(args, "node_id")
	wsID := argStr(args, "workspace_id")
	relPath := argStr(args, "path")

	audit := func(op, result, errCode string) {
		g.store.AddMCPAudit(context.Background(), storage.MCPAuditLog{
			RequestID:      reqID,
			UserID:         auth.UserID,
			ClientID:       auth.ClientID,
			NodeID:         nodeID,
			WorkspaceID:    wsID,
			ToolName:       name,
			Operation:      op,
			TargetPathHash: pathHash(relPath),
			Result:         result,
			ErrorCode:      errCode,
			DurationMS:     time.Since(start).Milliseconds(),
		})
	}

	scope := toolRequiredScope(name)
	if scope == "" {
		audit("", "error", "unknown_tool")
		return nil, &rpcError{Code: -32602, Message: "未知工具: " + name}
	}
	if !auth.hasScope(scope) {
		audit("", "denied", "missing_scope")
		return nil, &rpcError{Code: rpcErrPermissionDenied, Message: "权限不足：缺少 scope " + scope}
	}

	switch name {
	case "farm_list_nodes":
		nodes, err := g.backend.ListNodes(ctx)
		if err != nil {
			audit("list_nodes", "error", "backend_error")
			return nil, classifyRouteError(err)
		}
		var out []map[string]any
		for _, n := range nodes {
			if !auth.hasGrant(n.NodeID, "", "nodes:read") {
				continue
			}
			displayName := n.Alias
			if displayName == "" {
				displayName = n.NodeID
			}
			out = append(out, map[string]any{
				"node_id":   n.NodeID,
				"name":      displayName,
				"os":        n.OS,
				"online":    n.ConnStatus == protocol.Online && !n.Stale,
				"metered":   n.Metered,
				"last_seen": n.LastSeenAt.UTC().Format(time.RFC3339),
			})
		}
		audit("list_nodes", "ok", "")
		return textResult(map[string]any{"nodes": out}, false), nil

	case "farm_list_workspaces":
		if nodeID == "" {
			return textResult("缺少 node_id", true), nil
		}
		if !auth.hasGrant(nodeID, "", "workspace:read") {
			audit("list_workspaces", "denied", "grant_denied")
			return nil, &rpcError{Code: rpcErrPermissionDenied, Message: "无权访问节点 " + nodeID}
		}
		// 优先实时问 Worker，失败时回退到 Hello 同步缓存。
		var list []protocol.WorkspaceSummary
		resp, err := g.backend.WorkspaceCall(ctx, nodeID, protocol.WorkspaceRequest{
			RequestID: reqID,
			Operation: protocol.WsListWorkspaces,
			Deadline:  time.Now().Add(10 * time.Second),
		})
		if err == nil && resp.OK {
			var parsed struct {
				Workspaces []protocol.WorkspaceSummary `json:"workspaces"`
			}
			_ = json.Unmarshal(resp.Data, &parsed)
			list = parsed.Workspaces
		} else {
			list = g.backend.GetWorkspaceSummaries(nodeID)
		}
		var filtered []map[string]any
		for _, ws := range list {
			if !auth.hasGrant(nodeID, ws.WorkspaceID, "workspace:read") {
				continue
			}
			item := map[string]any{
				"workspace_id":      ws.WorkspaceID,
				"name":              ws.Name,
				"enabled":           ws.Enabled,
				"read_enabled":      ws.ReadEnabled,
				"write_enabled":     ws.WriteEnabled,
				"git_enabled":       ws.GitEnabled,
				"tasks_enabled":     ws.TasksEnabled,
				"allow_any_command": ws.AllowAnyCommand,
				"tasks":             ws.Tasks,
			}
			if g.opt.ShowWorkspacePath {
				item["path"] = ws.RootPath
			}
			filtered = append(filtered, item)
		}
		audit("list_workspaces", "ok", "")
		return textResult(map[string]any{"node_id": nodeID, "workspaces": filtered}, false), nil

	case "farm_run_check":
		if nodeID == "" || wsID == "" {
			return textResult("缺少 node_id 或 workspace_id", true), nil
		}
		if !auth.hasGrant(nodeID, wsID, "tasks:run") {
			audit("run_check", "denied", "grant_denied")
			return nil, &rpcError{Code: rpcErrPermissionDenied, Message: "无权在该工作区执行检查任务"}
		}
		taskName := argStr(args, "task")
		command := argStr(args, "command")
		workSubDir := argStr(args, "work_subdir")
		if taskName == "" && command == "" {
			return textResult("缺少 task 或 command", true), nil
		}
		return g.startAsyncCheck(auth, nodeID, wsID, taskName, command, workSubDir, audit), nil

	case "farm_get_task_status":
		taskID := argStr(args, "task_id")
		if taskID == "" {
			return textResult("缺少 task_id", true), nil
		}
		// 优先查询异步 MCP 构建/检查任务
		if at := g.getAsyncTask(taskID); at != nil {
			if at.ClientID != auth.ClientID || at.UserID != auth.UserID {
				audit("get_task_status", "denied", "grant_denied")
				return nil, &rpcError{Code: rpcErrPermissionDenied, Message: "无权查看该任务"}
			}
			audit("get_task_status", "ok", "")
			return textResult(map[string]any{
				"task_id":      at.ID,
				"node_id":      at.NodeID,
				"workspace_id": at.WorkspaceID,
				"task":         at.Task,
				"status":       at.Status,
				"exit_code":    at.ExitCode,
				"output":       redact.Text(at.Output),
				"updated_at":   at.UpdatedAt.UTC().Format(time.RFC3339),
			}, false), nil
		}
		j, err := g.backend.GetJob(ctx, taskID)
		if err != nil {
			audit("get_task_status", "error", "not_found")
			return textResult("任务不存在或查询失败: "+err.Error(), true), nil
		}
		if !auth.hasGrant(j.TargetNode, "", "tasks:run") {
			audit("get_task_status", "denied", "grant_denied")
			return nil, &rpcError{Code: rpcErrPermissionDenied, Message: "无权查看该任务"}
		}
		audit("get_task_status", "ok", "")
		return textResult(map[string]any{
			"task_id":     j.JobID,
			"node_id":     j.TargetNode,
			"status":      j.Status,
			"exit_code":   j.ExitCode,
			"term_reason": j.TermReason,
			"summary":     redact.Text(j.Summary),
			"updated_at":  j.UpdatedAt.UTC().Format(time.RFC3339),
		}, false), nil

	case "farm_create_download_link":
		return g.createFileLinkTool(r, auth, "download", nodeID, wsID, relPath, args, audit), nil
	case "farm_create_upload_link":
		return g.createFileLinkTool(r, auth, "upload", nodeID, wsID, relPath, args, audit), nil
	case "farm_create_preview_link":
		return g.createFileLinkTool(r, auth, "preview", nodeID, wsID, relPath, args, audit), nil
	}

	// 其余工具统一走结构化 WorkspaceRequest 路由至 Worker。
	if nodeID == "" || wsID == "" {
		return textResult("缺少 node_id 或 workspace_id", true), nil
	}
	if !auth.hasGrant(nodeID, wsID, scope) {
		audit(name, "denied", "grant_denied")
		return nil, &rpcError{Code: rpcErrPermissionDenied, Message: "无权访问该节点或工作区"}
	}

	op, timeout := mapToolToOp(name)
	if op == "" {
		return nil, &rpcError{Code: -32602, Message: "不支持的工具操作"}
	}

	wsArgs, _ := json.Marshal(stripRoutingArgs(args))
	wsReq := protocol.WorkspaceRequest{
		RequestID:    reqID,
		Operation:    op,
		WorkspaceID:  wsID,
		RelativePath: relPath,
		Args:         wsArgs,
		Deadline:     time.Now().Add(timeout),
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := g.backend.WorkspaceCall(wctx, nodeID, wsReq)
	if err != nil {
		audit(string(op), "error", "route_error")
		return nil, classifyRouteError(err)
	}
	if !resp.OK {
		audit(string(op), "error", resp.ErrorCode)
		if resp.ErrorCode == "node_busy" || resp.ErrorCode == "rate_limited" {
			return nil, &rpcError{Code: rpcErrResourceExhausted, Message: redact.Text(resp.Error)}
		}
		if resp.ErrorCode == "unsupported_agent" {
			return nil, &rpcError{Code: rpcErrServiceUnavailable, Message: redact.Text(resp.Error)}
		}
		return textResult(fmt.Sprintf("%s (%s)", resp.Error, resp.ErrorCode), true), nil
	}
	audit(string(op), "ok", "")
	return textResult(string(resp.Data), false), nil
}

func mapToolToOp(name string) (protocol.WorkspaceOp, time.Duration) {
	switch name {
	case "farm_list_files":
		return protocol.WsListFiles, 10 * time.Second
	case "farm_read_file":
		return protocol.WsReadFile, 10 * time.Second
	case "farm_search_files":
		return protocol.WsSearchFiles, 30 * time.Second
	case "farm_get_git_status":
		return protocol.WsGitStatus, 15 * time.Second
	case "farm_get_git_diff":
		return protocol.WsGitDiff, 15 * time.Second
	case "farm_apply_patch":
		return protocol.WsApplyPatch, 30 * time.Second
	case "farm_write_file":
		return protocol.WsWriteFile, 30 * time.Second
	case "farm_run_check":
		return protocol.WsRunCheck, 3 * time.Minute
	default:
		return "", 0
	}
}

func stripRoutingArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		if k == "node_id" || k == "workspace_id" || k == "path" {
			continue
		}
		out[k] = v
	}
	return out
}

func (g *Gateway) startAsyncCheck(auth *authContext, nodeID, wsID, taskName, command, workSubDir string, audit func(op, result, errCode string)) map[string]any {
	if g.draining.Load() {
		audit("run_check", "denied", "draining")
		return textResult("MCP Gateway 正在关闭，不再接收新检查任务", true)
	}
	select {
	case g.buildSem <- struct{}{}:
	default:
		audit("run_check", "denied", "concurrency_limit")
		return textResult("并发构建检查任务已达上限，请等待现有任务完成后再试", true)
	}
	label := taskName
	if label == "" {
		label = "command"
	}
	payload := map[string]any{}
	if taskName != "" {
		payload["task"] = taskName
	} else {
		payload["command"] = command
		if workSubDir != "" {
			payload["work_subdir"] = workSubDir
		}
	}
	taskID := "chk_" + newRandomToken(10)
	tctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	now := time.Now()
	at := &asyncTask{
		ID:          taskID,
		NodeID:      nodeID,
		WorkspaceID: wsID,
		ClientID:    auth.ClientID,
		UserID:      auth.UserID,
		Task:        label,
		Status:      "running",
		CreatedAt:   now,
		UpdatedAt:   now,
		cancel:      cancel,
	}
	g.mu.Lock()
	g.asyncTasks[taskID] = at
	g.mu.Unlock()

	audit("run_check", "accepted", "")
	go func() {
		defer func() {
			cancel()
			<-g.buildSem
		}()
		argsBytes, _ := json.Marshal(payload)
		resp, err := g.backend.WorkspaceCall(tctx, nodeID, protocol.WorkspaceRequest{
			RequestID:   taskID,
			Operation:   protocol.WsRunCheck,
			WorkspaceID: wsID,
			Args:        argsBytes,
			Deadline:    time.Now().Add(3 * time.Minute),
		})
		g.mu.Lock()
		defer g.mu.Unlock()
		at.UpdatedAt = time.Now()
		if err != nil {
			at.Status = "failed"
			at.ExitCode = -1
			at.Output = redact.Text(err.Error())
			return
		}
		if !resp.OK {
			at.Status = "failed"
			at.ExitCode = -1
			at.Output = redact.Text(resp.Error)
			return
		}
		var out struct {
			Status   string `json:"status"`
			ExitCode int    `json:"exit_code"`
			Output   string `json:"output"`
		}
		_ = json.Unmarshal(resp.Data, &out)
		if out.Status != "" {
			at.Status = out.Status
		} else {
			at.Status = "done"
		}
		at.ExitCode = out.ExitCode
		at.Output = redact.Text(out.Output)
	}()

	return textResult(map[string]any{
		"task_id":      taskID,
		"node_id":      nodeID,
		"workspace_id": wsID,
		"task":         label,
		"status":       "running",
		"message":      "任务已异步提交，请调用 farm_get_task_status 查询状态与结果",
	}, false)
}

func (g *Gateway) getAsyncTask(id string) *asyncTask {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, ok := g.asyncTasks[id]
	if !ok {
		return nil
	}
	cp := *at
	return &cp
}
