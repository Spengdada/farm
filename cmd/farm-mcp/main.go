// farm-mcp —— 兼容旧版独立入口；推荐直接使用单二进制 `farm mcp [--stdio]`。
// 核心逻辑已统一收口至 internal/mcpserver，与 `farm mcp` 完全一致。
package main

import (
	"context"
	"os"

	"github.com/spengdada/farm/internal/mcpserver"
)

// 保留别名供本包现有单测兼容调用。
const serverInstructions = mcpserver.LocalInstructions

type nodeInfo = mcpserver.LocalNodeInfo

func tools() []mcpserver.LocalTool                       { return mcpserver.LocalTools() }
func matchNode(n []nodeInfo, s string) (nodeInfo, error) { return mcpserver.LocalMatchNode(n, s) }
func displayName(n nodeInfo) string                      { return mcpserver.LocalDisplayName(n) }
func farmPath() string                                   { return mcpserver.FarmBinPath() }

func main() {
	_ = mcpserver.RunLocalStdio(context.Background(), os.Stdin, os.Stdout)
}
