package protocol

import (
	"encoding/json"
	"time"
)

// WorkspaceOp 是 Worker 允许的结构化工作区操作枚举。
// 未知操作必须直接拒绝，绝不降级为 shell 执行。
type WorkspaceOp string

const (
	WsListWorkspaces WorkspaceOp = "LIST_WORKSPACES"
	WsListFiles      WorkspaceOp = "LIST_FILES"
	WsReadFile       WorkspaceOp = "READ_FILE"
	WsSearchFiles    WorkspaceOp = "SEARCH_FILES"
	WsGitStatus      WorkspaceOp = "GIT_STATUS"
	WsGitDiff        WorkspaceOp = "GIT_DIFF"
	WsApplyPatch     WorkspaceOp = "APPLY_PATCH"
	WsWriteFile      WorkspaceOp = "WRITE_FILE"
	WsRunCheck       WorkspaceOp = "RUN_CHECK"
	WsGetTaskStatus  WorkspaceOp = "GET_TASK_STATUS"
	WsUploadFile     WorkspaceOp = "UPLOAD_FILE"
	WsDownloadFile   WorkspaceOp = "DOWNLOAD_FILE"
	WsPreviewFile    WorkspaceOp = "PREVIEW_FILE"
)

// ValidWorkspaceOp 检查操作是否在明确白名单内。
func ValidWorkspaceOp(op WorkspaceOp) bool {
	switch op {
	case WsListWorkspaces,
		WsListFiles, WsReadFile, WsSearchFiles,
		WsGitStatus, WsGitDiff,
		WsApplyPatch, WsWriteFile,
		WsRunCheck, WsGetTaskStatus,
		WsUploadFile, WsDownloadFile, WsPreviewFile:
		return true
	}
	return false
}

// WorkspaceSummary 是同步给 Hub 的工作区元数据（不包含任何敏感凭证）。
type WorkspaceSummary struct {
	WorkspaceID       string   `json:"workspace_id"`
	Name              string   `json:"name"`
	NodeID            string   `json:"node_id,omitempty"`
	RootPath          string   `json:"root_path,omitempty"`
	Enabled           bool     `json:"enabled"`
	ReadEnabled       bool     `json:"read_enabled"`
	WriteEnabled      bool     `json:"write_enabled"`
	GitEnabled        bool     `json:"git_enabled"`
	TasksEnabled      bool     `json:"tasks_enabled"`
	AllowAnyCommand   bool     `json:"allow_any_command,omitempty"`
	Tasks             []string `json:"tasks,omitempty"`
	MaxFileSize       int64    `json:"max_file_size,omitempty"`
	AllowedExtensions []string `json:"allowed_extensions,omitempty"`
	UpdatedAt         string   `json:"updated_at,omitempty"`
}

// WorkspaceRequest 是 Hub 经已有认证 WS 链路下发给 Worker 的结构化工作区请求。
type WorkspaceRequest struct {
	RequestID    string          `json:"request_id"`
	Operation    WorkspaceOp     `json:"operation"`
	WorkspaceID  string          `json:"workspace_id,omitempty"`
	RelativePath string          `json:"relative_path,omitempty"`
	Args         json.RawMessage `json:"args,omitempty"`
	Deadline     time.Time       `json:"deadline,omitempty"`
}

// WorkspaceResponse 是 Worker 返回给 Hub 的结构化响应。
type WorkspaceResponse struct {
	RequestID string          `json:"request_id"`
	OK        bool            `json:"ok"`
	ErrorCode string          `json:"error_code,omitempty"`
	Error     string          `json:"error,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}
