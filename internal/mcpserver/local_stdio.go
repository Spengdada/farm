package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	LocalServerName = "farm-mcp"
)

// LocalServerVersion 可由 cmd/farm 注入，与主二进制版本保持一致。
var LocalServerVersion = ServerVersion

const LocalInstructions = "Farm 舰队 MCP 调用指引：" +
	"1) 探测先行：执行远端操作前先调用 farm_ls(specs=true)，确认目标设备的显示名（备注名，alias）、在线状态与系统类型（windows/linux）；回复用户时必须优先用显示名（备注名），不要直接用 node id（必要时写成「备注名（node id）」），工具参数 node 优先填备注名。" +
	"2) 远端 Windows 节点：明确指定 node，使用 PowerShell 5.1 语法（用 ; 分隔，禁用 && / ||；有前后依赖的步骤用 $ErrorActionPreference='Stop' 或 if ($?) 保护），路径一律写绝对路径、不依赖 ~ 或 $HOME（agent 常运行于 NT AUTHORITY\\SYSTEM）。" +
	"3) 远端 Linux 节点：明确指定 node，使用 bash 语法。" +
	"4) 本机命令：若当前会话自带本机 pwsh/shell 工具，优先在本机直接执行，不要绕道 farm_run；仅在操作远端节点或本机工具不可用时走 farm_run。"

const localNodeParamDesc = "设备备注名（alias，优先，以 farm_ls 返回为准）或 node id；回复用户时优先用该设备的显示名（备注名）"

type LocalRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type LocalRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type LocalRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *LocalRPCError  `json:"error,omitempty"`
}

type localContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type localCallResult struct {
	Content []localContent `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

// LocalTool 描述单二进制 `farm mcp` 的本地 CLI 封装工具。
type LocalTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	run         func(map[string]any) (string, bool)
}

func localObj(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func localStr(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func localBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func localInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

// LocalTools 返回单二进制 `farm mcp` 提供的全部 16 个工具。
func LocalTools() []LocalTool {
	return []LocalTool{
		{
			Name: "farm_ls",
			Description: "列出全舰队状态。返回每台的 id / 显示名（备注名，alias） / 在线状态 / 槽位 / CPU / 内存 / 磁盘。" +
				"调用 farm_run 前建议先带 specs=true，可确认目标节点的系统类型（windows/linux）与硬件画像（CPU、核数、运行时）。",
			InputSchema: localObj(map[string]any{"specs": localBool("附带系统类型（windows/linux）与硬件画像，执行命令前建议开启")}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"ls"}
				if localTruthy(a["specs"]) {
					args = append(args, "--specs")
				}
				text, bad := runFarmCLI(args...)
				if !bad {
					text += "\n\n[提示：回复用户用「名字」列备注名；远端 Windows 用 PowerShell 5.1（; 分隔，不用 &&/||，写绝对路径）；远端 Linux 用 bash；本机优先用当前会话自带 shell]"
				}
				return text, bad
			},
		},
		{
			Name: "farm_run",
			Description: "在远端节点执行命令（本机任务请优先用当前会话自带 pwsh/shell，不要绕道 farm_run）。调用前先用 farm_ls(specs=true) 确认目标 node 与 OS。" +
				"node 与 pool 二选一：定点明确指定 node（优先用备注名），自动分摊用 pool=\"*\"。" +
				"远端 Windows 节点走 PowerShell 5.1（用 ; 分隔，禁用 && / ||，有依赖用 $ErrorActionPreference='Stop' 或 if ($?)，路径写绝对路径且不依赖 ~/$HOME）；" +
				"远端 Linux 节点走 bash。命令里不要套 bash -lc 或 powershell -Command。" +
				"危险命令（reboot / dd / DROP TABLE 等）会被 hub 拒绝，除非 yes=true。",
			InputSchema: localObj(map[string]any{
				"node":    localStr(localNodeParamDesc + "；与 pool 二选一"),
				"pool":    localStr("池名；自动分摊用 *，只挑同系统节点"),
				"size":    map[string]any{"type": "string", "enum": []string{"auto", "small", "large"}, "description": "small 只挑快节点，large 允许全池"},
				"command": localStr("要执行的命令（单条字符串）：Windows 写 PowerShell 5.1 语法（; 分隔，禁用 &&/||，用绝对路径）；Linux 写 bash；不要套外层 shell"),
				"cwd":     localStr("工作目录，必须在受管目录内"),
				"timeout": localInt("超时秒数，默认按类型取"),
				"yes":     localBool("确认执行高危命令"),
			}, "command"),
			run: func(a map[string]any) (string, bool) {
				cmd := localArgStr(a["command"])
				if cmd == "" {
					return "command 不能为空", true
				}
				node, pool := localArgStr(a["node"]), localArgStr(a["pool"])
				if (node == "") == (pool == "") {
					return "node 和 pool 必须二选一", true
				}
				var target LocalNodeInfo
				if node != "" {
					n, msg, bad := localGuardNode(node)
					if bad {
						return msg, true
					}
					target = n
				}
				args := []string{"run"}
				if node != "" {
					args = append(args, "--node", target.ID)
				} else {
					args = append(args, "--pool", pool)
				}
				if v := localArgStr(a["size"]); v != "" {
					args = append(args, "--size", v)
				}
				if v := localArgStr(a["cwd"]); v != "" {
					args = append(args, "--cwd", v)
				}
				if v := localArgInt(a["timeout"]); v > 0 {
					args = append(args, "--timeout", strconv.Itoa(v))
				}
				if localTruthy(a["yes"]) {
					args = append(args, "--yes")
				}
				args = append(args, "--", cmd)
				if target.ID != "" {
					return runFarmCLINode(target, args...)
				}
				return runFarmCLI(args...)
			},
		},
		{
			Name: "farm_batch",
			Description: "批量提交 N 条独立命令并按池分摊。小任务用 size=small（默认 1 路，只挑快节点），" +
				"大批量用 size=large（默认按池内空闲槽位并发）。命令里 {i} 会替换成 1..N。",
			InputSchema: localObj(map[string]any{
				"pool":     localStr("池名，默认 *（所有已入池节点）"),
				"size":     map[string]any{"type": "string", "enum": []string{"auto", "small", "large"}},
				"repeat":   localInt("任务条数 1..1000"),
				"parallel": localInt("并发数；0=small 1 路 / large 按池内空闲槽位"),
				"command":  localStr("命令模板，可用 {i}"),
				"cwd":      localStr("工作目录，必须在受管目录内"),
				"timeout":  localInt("单任务超时秒数"),
				"yes":      localBool("确认执行高危命令"),
			}, "command", "repeat"),
			run: func(a map[string]any) (string, bool) {
				cmd := localArgStr(a["command"])
				n := localArgInt(a["repeat"])
				if cmd == "" || n <= 0 {
					return "command 和 repeat 必填，repeat 必须 >0", true
				}
				args := []string{"batch", "--repeat", strconv.Itoa(n)}
				if v := localArgStr(a["pool"]); v != "" {
					args = append(args, "--pool", v)
				}
				if v := localArgStr(a["size"]); v != "" {
					args = append(args, "--size", v)
				}
				if v := localArgInt(a["parallel"]); v > 0 {
					args = append(args, "--parallel", strconv.Itoa(v))
				}
				if v := localArgStr(a["cwd"]); v != "" {
					args = append(args, "--cwd", v)
				}
				if v := localArgInt(a["timeout"]); v > 0 {
					args = append(args, "--timeout", strconv.Itoa(v))
				}
				if localTruthy(a["yes"]) {
					args = append(args, "--yes")
				}
				args = append(args, "--", cmd)
				return runFarmCLI(args...)
			},
		},
		{
			Name:        "farm_fs_put",
			Description: "把本地文件传到远端。远端路径必须落在该机的受管目录（Windows 常见 D:\\farm-work，Linux /var/lib/farm/work）。",
			InputSchema: localObj(map[string]any{"node": localStr(localNodeParamDesc), "local": localStr("本地路径"), "remote": localStr("远端路径")}, "node", "local", "remote"),
			run: func(a map[string]any) (string, bool) {
				n, msg, bad := localGuardNode(localArgStr(a["node"]))
				if bad {
					return msg, true
				}
				return runFarmCLINode(n, "fs", "put", "--node", n.ID, localArgStr(a["local"]), localArgStr(a["remote"]))
			},
		},
		{
			Name:        "farm_fs_get",
			Description: "从远端取回文件到本地。远端路径必须落在受管目录内。",
			InputSchema: localObj(map[string]any{"node": localStr(localNodeParamDesc), "remote": localStr("远端路径"), "local": localStr("本地路径")}, "node", "remote", "local"),
			run: func(a map[string]any) (string, bool) {
				n, msg, bad := localGuardNode(localArgStr(a["node"]))
				if bad {
					return msg, true
				}
				return runFarmCLINode(n, "fs", "get", "--node", n.ID, localArgStr(a["remote"]), localArgStr(a["local"]))
			},
		},
		{
			Name:        "farm_tail",
			Description: "看远端日志尾部，可带 grep 过滤。比 fs get 整份拉回来省带宽。",
			InputSchema: localObj(map[string]any{"node": localStr(localNodeParamDesc), "path": localStr("远端文件路径"), "lines": localInt("行数，默认 100"), "grep": localStr("只保留匹配这个正则的行")}, "node", "path"),
			run: func(a map[string]any) (string, bool) {
				n, msg, bad := localGuardNode(localArgStr(a["node"]))
				if bad {
					return msg, true
				}
				args := []string{"tail", "--node", n.ID, localArgStr(a["path"])}
				if v := localArgInt(a["lines"]); v > 0 {
					args = append(args, "-n", strconv.Itoa(v))
				}
				if v := localArgStr(a["grep"]); v != "" {
					args = append(args, "--grep", v)
				}
				return runFarmCLINode(n, args...)
			},
		},
		{
			Name:        "farm_job",
			Description: "看某个任务的详情与输出。默认给头 80 行 + 尾 100 行，full_log=true 给全量。",
			InputSchema: localObj(map[string]any{"id": localStr("job id"), "full_log": localBool("给全量输出")}, "id"),
			run: func(a map[string]any) (string, bool) {
				args := []string{"job", localArgStr(a["id"])}
				if localTruthy(a["full_log"]) {
					args = append(args, "--full-log")
				}
				return runFarmCLI(args...)
			},
		},
		{
			Name:        "farm_cancel",
			Description: "撤销一个排队中或运行中的任务。",
			InputSchema: localObj(map[string]any{"id": localStr("job id")}, "id"),
			run: func(a map[string]any) (string, bool) {
				return runFarmCLI("cancel", localArgStr(a["id"]))
			},
		},
		{
			Name: "farm_node_state",
			Description: "开关一台机器的调度：drain=排水（连 --node 定点都拒）、undrain=恢复、" +
				"disable/enable=停用/启用。参数二选一。",
			InputSchema: localObj(map[string]any{
				"node": localStr(localNodeParamDesc),
				"mode": map[string]any{"type": "string", "enum": []string{"drain", "undrain", "disable", "enable"}},
			}, "node", "mode"),
			run: func(a map[string]any) (string, bool) {
				m := localArgStr(a["mode"])
				switch m {
				case "drain", "undrain", "disable", "enable":
					n, err := localResolveNode(localArgStr(a["node"]))
					if err != nil {
						return err.Error(), true
					}
					return runFarmCLINode(n, "node", n.ID, "--"+m)
				}
				return "mode 只能是 drain/undrain/disable/enable", true
			},
		},
		{
			Name: "farm_node_set",
			Description: "改一台机器的调度属性：pools（借出/收回算力，传 \"-\" 清空）、alias（显示名）、" +
				"max_slots（并发槽位）。日常办公机默认不进池，要借用才显式写池。",
			InputSchema: localObj(map[string]any{
				"node":      localStr(localNodeParamDesc),
				"pools":     localStr("池名，逗号分隔；\"-\" 表示清空"),
				"alias":     localStr("用户设置的显示名（备注名）"),
				"max_slots": localInt("并发槽位"),
			}, "node"),
			run: func(a map[string]any) (string, bool) {
				n, err := localResolveNode(localArgStr(a["node"]))
				if err != nil {
					return err.Error(), true
				}
				args := []string{"node", "set", n.ID}
				hit := false
				if v, ok := a["pools"]; ok && v != nil {
					args = append(args, "--pools", localArgStr(v))
					hit = true
				}
				if v := localArgStr(a["alias"]); v != "" {
					args = append(args, "--alias", v)
					hit = true
				}
				if v := localArgInt(a["max_slots"]); v > 0 {
					args = append(args, "--max-slots", strconv.Itoa(v))
					hit = true
				}
				if !hit {
					return "至少要给 pools / alias / max_slots 之一", true
				}
				return runFarmCLINode(n, args...)
			},
		},
		{
			Name:        "farm_health",
			Description: "逐台探 hub：活没活、延迟、在线/在册、证书指纹是否匹配。排查「连不上」先跑这个。",
			InputSchema: localObj(map[string]any{}),
			run: func(a map[string]any) (string, bool) {
				return runFarmCLI("health")
			},
		},
		{
			Name:        "farm_metrics",
			Description: "hub 运行指标：运行时长、节点在线数、任务分布（queued/running/done/failed/unknown）、审计行数、库大小、磁盘余量。",
			InputSchema: localObj(map[string]any{"json": localBool("返回原始 JSON")}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"metrics"}
				if localTruthy(a["json"]) {
					args = append(args, "--json")
				}
				return runFarmCLI(args...)
			},
		},
		{
			Name:        "farm_audit",
			Description: "分页读审计：谁在什么时候对哪台机器做了什么。before 传上一页返回的 next_before。",
			InputSchema: localObj(map[string]any{
				"node":   localStr("只看某台设备：可填备注名（优先）或 node id；回复用户时优先说该设备的显示名（备注名）"),
				"action": localStr("只看某个动作，如 submit / job_gc / danger_blocked"),
				"limit":  localInt("本页条数，默认 50"),
				"before": localStr("游标：上一页最后一条 id"),
				"json":   localBool("返回原始 JSON"),
			}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"audit"}
				var target LocalNodeInfo
				if v := localArgStr(a["node"]); v != "" {
					n, err := localResolveNode(v)
					if err != nil {
						return err.Error(), true
					}
					target = n
					args = append(args, "--node", n.ID)
				}
				if v := localArgStr(a["action"]); v != "" {
					args = append(args, "--action", v)
				}
				if v := localArgInt(a["limit"]); v > 0 {
					args = append(args, "--limit", strconv.Itoa(v))
				}
				if v := localArgStr(a["before"]); v != "" {
					args = append(args, "--before", v)
				}
				if localTruthy(a["json"]) {
					args = append(args, "--json")
				}
				if target.ID != "" {
					return runFarmCLINode(target, args...)
				}
				return runFarmCLI(args...)
			},
		},
		{
			Name:        "farm_job_ls",
			Description: "列任务（默认最近 50 条）。按 node/status 过滤；翻页用 offset。",
			InputSchema: localObj(map[string]any{
				"node":   localStr("只看某台设备：可填备注名（优先）或 node id；回复用户时优先说该设备的显示名（备注名）"),
				"status": map[string]any{"type": "string", "enum": []string{"queued", "running", "done", "failed", "unknown"}},
				"limit":  localInt("最多返回条数，默认 50"),
				"offset": localInt("跳过前 N 条"),
				"json":   localBool("返回原始 JSON"),
			}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"job", "ls"}
				var target LocalNodeInfo
				if v := localArgStr(a["node"]); v != "" {
					n, err := localResolveNode(v)
					if err != nil {
						return err.Error(), true
					}
					target = n
					args = append(args, "--node", n.ID)
				}
				if v := localArgStr(a["status"]); v != "" {
					args = append(args, "--status", v)
				}
				if v := localArgInt(a["limit"]); v > 0 {
					args = append(args, "--limit", strconv.Itoa(v))
				}
				if v := localArgInt(a["offset"]); v > 0 {
					args = append(args, "--offset", strconv.Itoa(v))
				}
				if localTruthy(a["json"]) {
					args = append(args, "--json")
				}
				if target.ID != "" {
					return runFarmCLINode(target, args...)
				}
				return runFarmCLI(args...)
			},
		},
		{
			Name: "farm_job_resolve",
			Description: "人工处置 unknown 任务：done=按成功收尾、failed=按失败收尾、retry=重新排队。" +
				"unknown 绝不自动重跑，必须先确认现场再调用。",
			InputSchema: localObj(map[string]any{
				"id":     localStr("job id"),
				"action": map[string]any{"type": "string", "enum": []string{"done", "failed", "retry"}},
				"note":   localStr("处置说明，写进审计"),
			}, "id", "action"),
			run: func(a map[string]any) (string, bool) {
				id := localArgStr(a["id"])
				act := localArgStr(a["action"])
				switch act {
				case "done", "failed", "retry":
				default:
					return "action 只能是 done/failed/retry", true
				}
				args := []string{"job", "resolve", id, "--" + act}
				if v := localArgStr(a["note"]); v != "" {
					args = append(args, "--note", v)
				}
				return runFarmCLI(args...)
			},
		},
		{
			Name: "farm_gc",
			Description: "清理终态历史任务。默认 dry-run 只统计；真删必须 dry_run=false 且 yes=true。" +
				"unknown 永不自动清理。",
			InputSchema: localObj(map[string]any{
				"older_than": localStr("多久以前，如 168h / 30m，默认 168h"),
				"statuses":   localStr("逗号分隔，只允许 done,failed"),
				"dry_run":    localBool("默认 true"),
				"yes":        localBool("确认真删"),
			}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"job", "gc"}
				if v := localArgStr(a["older_than"]); v != "" {
					args = append(args, "--older-than", v)
				}
				if v := localArgStr(a["statuses"]); v != "" {
					args = append(args, "--status", v)
				}
				dry := true
				if v, ok := a["dry_run"]; ok && v != nil {
					dry = localTruthy(v)
				}
				if dry {
					args = append(args, "--dry-run")
				} else if localTruthy(a["yes"]) {
					args = append(args, "--yes")
				} else {
					return "真删必须 yes=true；先用 dry_run=true 看命中多少条", true
				}
				return runFarmCLI(args...)
			},
		},
	}
}

// FarmBinPath 定位主 farm 二进制：
//  1. 优先 FARM_BIN 环境变量；
//  2. 若当前进程本身就是 farm（单二进制 `farm mcp`），直接复用自身路径；
//  3. 否则在同目录找 farm / farm.exe；
//  4. 兜底走 PATH。
func FarmBinPath() string {
	if p := os.Getenv("FARM_BIN"); p != "" {
		return p
	}
	name := "farm"
	if runtime.GOOS == "windows" {
		name = "farm.exe"
	}
	if exe, err := os.Executable(); err == nil {
		base := strings.ToLower(filepath.Base(exe))
		if base == "farm" || base == "farm.exe" || (strings.HasPrefix(base, "farm-") && !strings.HasPrefix(base, "farm-mcp")) {
			return exe
		}
		cand := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return name
}

func runFarmCLI(args ...string) (string, bool) {
	cmd := exec.Command(FarmBinPath(), args...)
	cmd.Env = os.Environ()
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	text := strings.TrimRight(out.String(), "\r\n")
	if e := strings.TrimRight(errb.String(), "\r\n"); e != "" {
		if text != "" {
			text += "\n"
		}
		text += e
	}
	if text == "" {
		text = "(无输出)"
	}
	if err != nil {
		return text, true
	}
	return text, false
}

// LocalNodeInfo 是 farm ls --json 返回的节点摘要。
type LocalNodeInfo struct {
	ID         string `json:"node_id"`
	Alias      string `json:"alias"`
	ConnStatus string `json:"conn_status"`
}

// LocalDisplayName 返回优先展示的备注名。
func LocalDisplayName(n LocalNodeInfo) string {
	if strings.TrimSpace(n.Alias) != "" {
		return n.Alias
	}
	return n.ID
}

func localListNodes() ([]LocalNodeInfo, error) {
	cmd := exec.Command(FarmBinPath(), "ls", "--json")
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	var nodes []LocalNodeInfo
	if err := json.Unmarshal([]byte(out.String()), &nodes); err != nil {
		return nil, fmt.Errorf("舰队清单解析失败: %v", err)
	}
	return nodes, nil
}

// LocalMatchNode 先按 node id 精确匹配，再按备注名匹配；备注名重复时要求改用 id。
func LocalMatchNode(nodes []LocalNodeInfo, input string) (LocalNodeInfo, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return LocalNodeInfo{}, fmt.Errorf("缺 node 参数")
	}
	for _, n := range nodes {
		if n.ID == input {
			return n, nil
		}
	}
	var hits []LocalNodeInfo
	for _, n := range nodes {
		if n.Alias == input {
			hits = append(hits, n)
		}
	}
	if len(hits) == 0 {
		for _, n := range nodes {
			if n.Alias != "" && strings.EqualFold(n.Alias, input) {
				hits = append(hits, n)
			}
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	if len(hits) > 1 {
		ids := make([]string, 0, len(hits))
		for _, n := range hits {
			ids = append(ids, n.ID)
		}
		return LocalNodeInfo{}, fmt.Errorf("备注名 %q 对应多台设备（%s），请改传 node id", input, strings.Join(ids, ", "))
	}
	return LocalNodeInfo{}, fmt.Errorf("没有这个设备: %s（先用 farm_ls 查看备注名与 node id）", input)
}

func localResolveNode(input string) (LocalNodeInfo, error) {
	nodes, err := localListNodes()
	if err != nil {
		return LocalNodeInfo{}, fmt.Errorf("读不到舰队清单: %v", err)
	}
	return LocalMatchNode(nodes, input)
}

func localNodeHint(n LocalNodeInfo) string {
	return fmt.Sprintf("\n\n[设备：%s（node id：%s）｜回复用户时请用备注名「%s」]", LocalDisplayName(n), n.ID, LocalDisplayName(n))
}

func runFarmCLINode(n LocalNodeInfo, args ...string) (string, bool) {
	text, bad := runFarmCLI(args...)
	return text + localNodeHint(n), bad
}

func localGuardNode(input string) (LocalNodeInfo, string, bool) {
	n, err := localResolveNode(input)
	if err != nil {
		return LocalNodeInfo{}, err.Error(), true
	}
	if n.ConnStatus == "ONLINE" {
		return n, "", false
	}
	alias := LocalDisplayName(n)
	if alias == n.ID {
		return LocalNodeInfo{}, fmt.Sprintf("设备 %s 当前不在线（状态 %s），任务派不出去。先确认机器有没有关机/挂起、agent 服务在不在。", alias, n.ConnStatus), true
	}
	return LocalNodeInfo{}, fmt.Sprintf("设备 %s（%s）当前不在线（状态 %s），任务派不出去。先确认机器有没有关机/挂起、agent 服务在不在。", alias, n.ID, n.ConnStatus), true
}

func localArgStr(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func localArgInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

func localTruthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1" || t == "yes"
	case float64:
		return t != 0
	}
	return false
}

// HandleLocalRPC 处理单条 MCP JSON-RPC 2.0 请求（L1 Stdio 与 L2/L3 Streamable HTTP 共用）。
func HandleLocalRPC(raw []byte) (*LocalRPCResponse, bool) {
	var r LocalRPCRequest
	if err := json.Unmarshal(raw, &r); err != nil {
		return &LocalRPCResponse{
			JSONRPC: "2.0",
			Error:   &LocalRPCError{Code: -32700, Message: "parse error: " + err.Error()},
		}, true
	}
	isNotification := len(r.ID) == 0 || string(r.ID) == "null"

	switch r.Method {
	case "initialize":
		var init struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(r.Params, &init)
		ver := MCPProtoVersion
		if init.ProtocolVersion != "" {
			ver = init.ProtocolVersion
		}
		return &LocalRPCResponse{
			JSONRPC: "2.0",
			ID:      r.ID,
			Result: map[string]any{
				"protocolVersion": ver,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": LocalServerName, "version": LocalServerVersion},
				"instructions":    LocalInstructions,
			},
		}, true
	case "notifications/initialized", "notifications/cancelled":
		return nil, false
	case "ping":
		return &LocalRPCResponse{JSONRPC: "2.0", ID: r.ID, Result: map[string]any{}}, true
	case "tools/list":
		list := LocalTools()
		out := make([]map[string]any, 0, len(list))
		for _, t := range list {
			out = append(out, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": t.InputSchema,
			})
		}
		return &LocalRPCResponse{JSONRPC: "2.0", ID: r.ID, Result: map[string]any{"tools": out}}, true
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(r.Params, &p); err != nil {
			return &LocalRPCResponse{
				JSONRPC: "2.0",
				ID:      r.ID,
				Error:   &LocalRPCError{Code: -32602, Message: "bad params: " + err.Error()},
			}, true
		}
		var found *LocalTool
		for _, t := range LocalTools() {
			if t.Name == p.Name {
				tt := t
				found = &tt
				break
			}
		}
		if found == nil {
			return &LocalRPCResponse{
				JSONRPC: "2.0",
				ID:      r.ID,
				Error:   &LocalRPCError{Code: -32602, Message: "未知工具: " + p.Name},
			}, true
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		text, failed := found.run(p.Arguments)
		return &LocalRPCResponse{
			JSONRPC: "2.0",
			ID:      r.ID,
			Result: localCallResult{
				Content: []localContent{{Type: "text", Text: text}},
				IsError: failed,
			},
		}, true
	default:
		if isNotification {
			return nil, false
		}
		return &LocalRPCResponse{
			JSONRPC: "2.0",
			ID:      r.ID,
			Error:   &LocalRPCError{Code: -32601, Message: "未实现的方法: " + r.Method},
		}, true
	}
}

// RunLocalStdio 以 L1 纯本机 Stdio 模式运行 MCP server（不监听任何端口）。
func RunLocalStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	w := bufio.NewWriter(out)
	defer w.Flush()

	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		_, _ = w.Write(b)
		_ = w.WriteByte('\n')
		_ = w.Flush()
	}

	for sc.Scan() {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if resp, ok := HandleLocalRPC([]byte(line)); ok && resp != nil {
			send(resp)
		}
	}
	return sc.Err()
}
