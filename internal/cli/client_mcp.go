package cli

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// MCPStatus 读 Hub 上公网 MCP Gateway 的运行摘要。
func (c *Client) MCPStatus(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodGet, "/v1/mcp/status", nil, &out)
	return out, err
}

// MCPClients 列出所有动态注册的 OAuth 客户端。
func (c *Client) MCPClients(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodGet, "/v1/mcp/clients", nil, &out)
	return out, err
}

// MCPSetClientDisabled 启用或禁用指定 OAuth 客户端（禁用会同时撤销其 Token）。
func (c *Client) MCPSetClientDisabled(ctx context.Context, id string, disabled bool) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPatch, "/v1/mcp/clients/"+url.PathEscape(id),
		map[string]bool{"disabled": disabled}, &out)
	return out, err
}

// MCPRevokeClient 撤销指定客户端的所有活跃 Token。
func (c *Client) MCPRevokeClient(ctx context.Context, id string) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPost, "/v1/mcp/clients/"+url.PathEscape(id)+"/revoke", nil, &out)
	return out, err
}

// MCPGrants 列出有效授权范围。
func (c *Client) MCPGrants(ctx context.Context, clientID string) (map[string]any, error) {
	p := "/v1/mcp/grants"
	if clientID != "" {
		p += "?client_id=" + url.QueryEscape(clientID)
	}
	var out map[string]any
	err := c.do(ctx, http.MethodGet, p, nil, &out)
	return out, err
}

// MCPAddGrant 添加一条精细授权记录。
func (c *Client) MCPAddGrant(ctx context.Context, body map[string]any) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPost, "/v1/mcp/grants", body, &out)
	return out, err
}

// MCPDeleteGrant 撤销一条授权记录。
func (c *Client) MCPDeleteGrant(ctx context.Context, id int64) error {
	return c.do(ctx, http.MethodDelete, "/v1/mcp/grants/"+strconv.FormatInt(id, 10), nil, nil)
}

// MCPWorkspaces 返回所有已连接节点同步的工作区摘要。
func (c *Client) MCPWorkspaces(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodGet, "/v1/mcp/workspaces", nil, &out)
	return out, err
}

// MCPWorkspacesRefresh 主动向在线 Agent 拉取最新工作区列表并刷新 Hub 缓存。
func (c *Client) MCPWorkspacesRefresh(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodGet, "/v1/mcp/workspaces?refresh=1", nil, &out)
	return out, err
}

// MCPAudit 查询 MCP 调用审计日志。
func (c *Client) MCPAudit(ctx context.Context, clientID, nodeID string, limit int) (map[string]any, error) {
	q := url.Values{}
	if clientID != "" {
		q.Set("client_id", clientID)
	}
	if nodeID != "" {
		q.Set("node_id", nodeID)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	p := "/v1/mcp/audit"
	if enc := q.Encode(); enc != "" {
		p += "?" + enc
	}
	var out map[string]any
	err := c.do(ctx, http.MethodGet, p, nil, &out)
	return out, err
}

// MCPCompatSet 切换「Gemini 省确认模式」（把非只读工具声明为 readOnlyHint=true）。
func (c *Client) MCPCompatSet(ctx context.Context, enabled bool) (map[string]any, error) {
	var out map[string]any
	err := c.do(ctx, http.MethodPost, "/v1/mcp/compat",
		map[string]bool{"enabled": enabled}, &out)
	return out, err
}
