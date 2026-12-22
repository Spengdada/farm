// farm-mcp —— 把 farm 的 CLI 包成一个 MCP server（stdio 上的 JSON-RPC 2.0）。
//
// 为什么是「包一层 CLI」而不是直接引 internal/cli：CLI 的参数解析、TLS 指纹校验、
// 结果渲染都是现成的，MCP 只是换了个调用者。薄封装的好处是行为永远和命令行一致，
// 坏处是多起一个进程——本地执行，可忽略。
//
// 协议：stdio，一行一条 JSON-RPC（MCP 的 stdio transport 不允许消息里有裸换行）。
// 方法：initialize / notifications/* / ping / tools/list / tools/call。
//
//	go build -o bin\farm-mcp.exe .\cmd\farm-mcp
//	FARM_BIN=... farm-mcp     （不给就在 exe 旁边找 farm.exe / PATH 里找 farm）
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	serverName    = "farm-mcp"
	serverVersion = "1.0.1"
	protoVersion  = "2025-06-18"
)

const serverInstructions = "Farm 舰队：回复用户提到设备时，必须优先使用用户设置的显示名（备注名，即 farm_ls 返回的 alias 列）；" +
	"不要直接用 node id（例如 node-a、node-b）称呼设备，必要时写成「备注名（node id）」。工具参数 node 推荐填备注名，也接受 node id；" +
	"用户只给了名字时，先调用 farm_ls 按 alias 找到对应设备。"

const nodeParamDesc = "设备备注名（alias，优先）或 node id；回复用户时优先用该设备的显示名（备注名）"

// ---------------------------------------------------------------------------
// JSON-RPC 骨架
// ---------------------------------------------------------------------------

type req struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type resp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// ---------------------------------------------------------------------------
// 工具定义
// ---------------------------------------------------------------------------

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	run         func(map[string]any) (string, bool)
}

func obj(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func s(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func b(desc string) map[string]any { return map[string]any{"type": "boolean", "description": desc} }
func i(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }

func tools() []tool {
	return []tool{
		{
			Name: "farm_ls",
			Description: "列出全舰队状态。返回每台的 id / 用户设置的显示名（备注名，alias） / 在线状态 / 槽位 / CPU / 内存 / 磁盘。" +
				"specs=true 追加硬件画像（CPU 型号、核数、运行时）。",
			InputSchema: obj(map[string]any{"specs": b("附带硬件画像")}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"ls"}
				if truthy(a["specs"]) {
					args = append(args, "--specs")
				}
				text, bad := farm(args...)
				if !bad {
					text += "\n\n[回复用户时请用「名字」列的备注名称呼设备；id 列仅用于工具参数或括号补充]"
				}
				return text, bad
			},
		},
		{
			Name: "farm_run",
			Description: "在远端执行一条命令。node 与 pool 二选一：定点用 node，自动分摊用 pool=\"*\"。" +
				"Windows 节点是 PowerShell、Linux 节点是 bash，命令里不要写 bash -lc 或 powershell -Command。" +
				"危险命令（reboot / dd / DROP TABLE 等）会被 hub 拒绝，除非 yes=true。",
			InputSchema: obj(map[string]any{
				"node":    s(nodeParamDesc + "；与 pool 二选一"),
				"pool":    s("池名；自动分摊用 *，只挑同系统节点"),
				"size":    map[string]any{"type": "string", "enum": []string{"auto", "small", "large"}, "description": "small 只挑快节点，large 允许全池"},
				"command": s("要执行的命令，单条字符串"),
				"cwd":     s("工作目录，必须在受管目录内"),
				"timeout": i("超时秒数，默认按类型取"),
				"yes":     b("确认执行高危命令"),
			}, "command"),
			run: func(a map[string]any) (string, bool) {
				cmd := str(a["command"])
				if cmd == "" {
					return "command 不能为空", true
				}
				node, pool := str(a["node"]), str(a["pool"])
				if (node == "") == (pool == "") {
					return "node 和 pool 必须二选一", true
				}
				var target nodeInfo
				if node != "" {
					n, msg, bad := guardNode(node)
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
				if v := str(a["size"]); v != "" {
					args = append(args, "--size", v)
				}
				if v := str(a["cwd"]); v != "" {
					args = append(args, "--cwd", v)
				}
				if v := num(a["timeout"]); v > 0 {
					args = append(args, "--timeout", strconv.Itoa(v))
				}
				if truthy(a["yes"]) {
					args = append(args, "--yes")
				}
				args = append(args, "--", cmd)
				if target.ID != "" {
					return farmNode(target, args...)
				}
				return farm(args...)
			},
		},
		{
			Name: "farm_batch",
			Description: "批量提交 N 条独立命令并按池分摊。小任务用 size=small（默认 1 路，只挑快节点），" +
				"大批量用 size=large（默认按池内空闲槽位并发）。命令里 {i} 会替换成 1..N。",
			InputSchema: obj(map[string]any{
				"pool":     s("池名，默认 *（所有已入池节点）"),
				"size":     map[string]any{"type": "string", "enum": []string{"auto", "small", "large"}},
				"repeat":   i("任务条数 1..1000"),
				"parallel": i("并发数；0=small 1 路 / large 按池内空闲槽位"),
				"command":  s("命令模板，可用 {i}"),
				"cwd":      s("工作目录，必须在受管目录内"),
				"timeout":  i("单任务超时秒数"),
				"yes":      b("确认执行高危命令"),
			}, "command", "repeat"),
			run: func(a map[string]any) (string, bool) {
				cmd := str(a["command"])
				n := num(a["repeat"])
				if cmd == "" || n <= 0 {
					return "command 和 repeat 必填，repeat 必须 >0", true
				}
				args := []string{"batch", "--repeat", strconv.Itoa(n)}
				if v := str(a["pool"]); v != "" {
					args = append(args, "--pool", v)
				}
				if v := str(a["size"]); v != "" {
					args = append(args, "--size", v)
				}
				if v := num(a["parallel"]); v > 0 {
					args = append(args, "--parallel", strconv.Itoa(v))
				}
				if v := str(a["cwd"]); v != "" {
					args = append(args, "--cwd", v)
				}
				if v := num(a["timeout"]); v > 0 {
					args = append(args, "--timeout", strconv.Itoa(v))
				}
				if truthy(a["yes"]) {
					args = append(args, "--yes")
				}
				args = append(args, "--", cmd)
				return farm(args...)
			},
		},
		{
			Name:        "farm_fs_put",
			Description: "把本地文件传到远端。远端路径必须落在该机的受管目录（Windows 常见 D:\\farm-work，Linux /var/lib/farm/work）。",
			InputSchema: obj(map[string]any{"node": s(nodeParamDesc), "local": s("本地路径"), "remote": s("远端路径")}, "node", "local", "remote"),
			run: func(a map[string]any) (string, bool) {
				n, msg, bad := guardNode(str(a["node"]))
				if bad {
					return msg, true
				}
				return farmNode(n, "fs", "put", "--node", n.ID, str(a["local"]), str(a["remote"]))
			},
		},
		{
			Name:        "farm_fs_get",
			Description: "从远端取回文件到本地。远端路径必须落在受管目录内。",
			InputSchema: obj(map[string]any{"node": s(nodeParamDesc), "remote": s("远端路径"), "local": s("本地路径")}, "node", "remote", "local"),
			run: func(a map[string]any) (string, bool) {
				n, msg, bad := guardNode(str(a["node"]))
				if bad {
					return msg, true
				}
				return farmNode(n, "fs", "get", "--node", n.ID, str(a["remote"]), str(a["local"]))
			},
		},
		{
			Name:        "farm_tail",
			Description: "看远端日志尾部，可带 grep 过滤。比 fs get 整份拉回来省带宽。",
			InputSchema: obj(map[string]any{"node": s(nodeParamDesc), "path": s("远端文件路径"), "lines": i("行数，默认 100"), "grep": s("只保留匹配这个正则的行")}, "node", "path"),
			run: func(a map[string]any) (string, bool) {
				n, msg, bad := guardNode(str(a["node"]))
				if bad {
					return msg, true
				}
				args := []string{"tail", "--node", n.ID, str(a["path"])}
				if v := num(a["lines"]); v > 0 {
					args = append(args, "-n", strconv.Itoa(v))
				}
				if v := str(a["grep"]); v != "" {
					args = append(args, "--grep", v)
				}
				return farmNode(n, args...)
			},
		},
		{
			Name:        "farm_job",
			Description: "看某个任务的详情与输出。默认给头 80 行 + 尾 100 行，full_log=true 给全量。",
			InputSchema: obj(map[string]any{"id": s("job id"), "full_log": b("给全量输出")}, "id"),
			run: func(a map[string]any) (string, bool) {
				args := []string{"job", str(a["id"])}
				if truthy(a["full_log"]) {
					args = append(args, "--full-log")
				}
				return farm(args...)
			},
		},
		{
			Name:        "farm_cancel",
			Description: "撤销一个排队中或运行中的任务。",
			InputSchema: obj(map[string]any{"id": s("job id")}, "id"),
			run: func(a map[string]any) (string, bool) {
				return farm("cancel", str(a["id"]))
			},
		},
		{
			Name: "farm_node_state",
			Description: "开关一台机器的调度：drain=排水（连 --node 定点都拒）、undrain=恢复、" +
				"disable/enable=停用/启用。参数二选一。",
			InputSchema: obj(map[string]any{
				"node": s(nodeParamDesc),
				"mode": map[string]any{"type": "string", "enum": []string{"drain", "undrain", "disable", "enable"}},
			}, "node", "mode"),
			run: func(a map[string]any) (string, bool) {
				m := str(a["mode"])
				switch m {
				case "drain", "undrain", "disable", "enable":
					n, err := resolveNode(str(a["node"]))
					if err != nil {
						return err.Error(), true
					}
					return farmNode(n, "node", n.ID, "--"+m)
				}
				return "mode 只能是 drain/undrain/disable/enable", true
			},
		},
		{
			Name: "farm_node_set",
			Description: "改一台机器的调度属性：pools（借出/收回算力，传 \"-\" 清空）、alias（显示名）、" +
				"max_slots（并发槽位）。日常办公机默认不进池，要借用才显式写池。",
			InputSchema: obj(map[string]any{
				"node":      s(nodeParamDesc),
				"pools":     s("池名，逗号分隔；\"-\" 表示清空"),
				"alias":     s("用户设置的显示名（备注名）"),
				"max_slots": i("并发槽位"),
			}, "node"),
			run: func(a map[string]any) (string, bool) {
				n, err := resolveNode(str(a["node"]))
				if err != nil {
					return err.Error(), true
				}
				args := []string{"node", "set", n.ID}
				hit := false
				if v, ok := a["pools"]; ok && v != nil {
					args = append(args, "--pools", str(v))
					hit = true
				}
				if v := str(a["alias"]); v != "" {
					args = append(args, "--alias", v)
					hit = true
				}
				if v := num(a["max_slots"]); v > 0 {
					args = append(args, "--max-slots", strconv.Itoa(v))
					hit = true
				}
				if !hit {
					return "至少要给 pools / alias / max_slots 之一", true
				}
				return farmNode(n, args...)
			},
		},
		{
			Name:        "farm_health",
			Description: "逐台探 hub：活没活、延迟、在线/在册、证书指纹是否匹配。排查「连不上」先跑这个。",
			InputSchema: obj(map[string]any{}),
			run: func(a map[string]any) (string, bool) {
				return farm("health")
			},
		},
		{
			Name:        "farm_metrics",
			Description: "hub 运行指标：运行时长、节点在线数、任务分布（queued/running/done/failed/unknown）、审计行数、库大小、磁盘余量。",
			InputSchema: obj(map[string]any{"json": b("返回原始 JSON")}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"metrics"}
				if truthy(a["json"]) {
					args = append(args, "--json")
				}
				return farm(args...)
			},
		},
		{
			Name:        "farm_audit",
			Description: "分页读审计：谁在什么时候对哪台机器做了什么。before 传上一页返回的 next_before。",
			InputSchema: obj(map[string]any{
				"node":   s("只看某台设备：可填备注名（优先）或 node id；回复用户时优先说该设备的显示名（备注名）"),
				"action": s("只看某个动作，如 submit / job_gc / danger_blocked"),
				"limit":  i("本页条数，默认 50"),
				"before": s("游标：上一页最后一条 id"),
				"json":   b("返回原始 JSON"),
			}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"audit"}
				var target nodeInfo
				if v := str(a["node"]); v != "" {
					n, err := resolveNode(v)
					if err != nil {
						return err.Error(), true
					}
					target = n
					args = append(args, "--node", n.ID)
				}
				if v := str(a["action"]); v != "" {
					args = append(args, "--action", v)
				}
				if v := num(a["limit"]); v > 0 {
					args = append(args, "--limit", strconv.Itoa(v))
				}
				if v := str(a["before"]); v != "" {
					args = append(args, "--before", v)
				}
				if truthy(a["json"]) {
					args = append(args, "--json")
				}
				if target.ID != "" {
					return farmNode(target, args...)
				}
				return farm(args...)
			},
		},
		{
			Name:        "farm_job_ls",
			Description: "列任务（默认最近 50 条）。按 node/status 过滤；翻页用 offset。",
			InputSchema: obj(map[string]any{
				"node":   s("只看某台设备：可填备注名（优先）或 node id；回复用户时优先说该设备的显示名（备注名）"),
				"status": map[string]any{"type": "string", "enum": []string{"queued", "running", "done", "failed", "unknown"}},
				"limit":  i("最多返回条数，默认 50"),
				"offset": i("跳过前 N 条"),
				"json":   b("返回原始 JSON"),
			}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"job", "ls"}
				var target nodeInfo
				if v := str(a["node"]); v != "" {
					n, err := resolveNode(v)
					if err != nil {
						return err.Error(), true
					}
					target = n
					args = append(args, "--node", n.ID)
				}
				if v := str(a["status"]); v != "" {
					args = append(args, "--status", v)
				}
				if v := num(a["limit"]); v > 0 {
					args = append(args, "--limit", strconv.Itoa(v))
				}
				if v := num(a["offset"]); v > 0 {
					args = append(args, "--offset", strconv.Itoa(v))
				}
				if truthy(a["json"]) {
					args = append(args, "--json")
				}
				if target.ID != "" {
					return farmNode(target, args...)
				}
				return farm(args...)
			},
		},
		{
			Name: "farm_job_resolve",
			Description: "人工处置 unknown 任务：done=按成功收尾、failed=按失败收尾、retry=重新排队。" +
				"unknown 绝不自动重跑，必须先确认现场再调用。",
			InputSchema: obj(map[string]any{
				"id":     s("job id"),
				"action": map[string]any{"type": "string", "enum": []string{"done", "failed", "retry"}},
				"note":   s("处置说明，写进审计"),
			}, "id", "action"),
			run: func(a map[string]any) (string, bool) {
				id := str(a["id"])
				act := str(a["action"])
				switch act {
				case "done", "failed", "retry":
				default:
					return "action 只能是 done/failed/retry", true
				}
				args := []string{"job", "resolve", id, "--" + act}
				if v := str(a["note"]); v != "" {
					args = append(args, "--note", v)
				}
				return farm(args...)
			},
		},
		{
			Name: "farm_gc",
			Description: "清理终态历史任务。默认 dry-run 只统计；真删必须 dry_run=false 且 yes=true。" +
				"unknown 永不自动清理。",
			InputSchema: obj(map[string]any{
				"older_than": s("多久以前，如 168h / 30m，默认 168h"),
				"statuses":   s("逗号分隔，只允许 done,failed"),
				"dry_run":    b("默认 true"),
				"yes":        b("确认真删"),
			}),
			run: func(a map[string]any) (string, bool) {
				args := []string{"job", "gc"}
				if v := str(a["older_than"]); v != "" {
					args = append(args, "--older-than", v)
				}
				if v := str(a["statuses"]); v != "" {
					args = append(args, "--status", v)
				}
				dry := true
				if v, ok := a["dry_run"]; ok && v != nil {
					dry = truthy(v)
				}
				if dry {
					args = append(args, "--dry-run")
				} else if truthy(a["yes"]) {
					args = append(args, "--yes")
				} else {
					return "真删必须 yes=true；先用 dry_run=true 看命中多少条", true
				}
				return farm(args...)
			},
		},
	}
}

// ---------------------------------------------------------------------------
// 调 farm
// ---------------------------------------------------------------------------

func farmPath() string {
	if p := os.Getenv("FARM_BIN"); p != "" {
		return p
	}
	name := "farm"
	if runtime.GOOS == "windows" {
		name = "farm.exe"
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return name
}

func farm(args ...string) (string, bool) {
	cmd := exec.Command(farmPath(), args...)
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

type nodeInfo struct {
	ID         string `json:"node_id"`
	Alias      string `json:"alias"`
	ConnStatus string `json:"conn_status"`
}

func displayName(n nodeInfo) string {
	if strings.TrimSpace(n.Alias) != "" {
		return n.Alias
	}
	return n.ID
}

func listNodes() ([]nodeInfo, error) {
	cmd := exec.Command(farmPath(), "ls", "--json")
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	var nodes []nodeInfo
	if err := json.Unmarshal([]byte(out.String()), &nodes); err != nil {
		return nil, fmt.Errorf("舰队清单解析失败: %v", err)
	}
	return nodes, nil
}

// matchNode 先按 node id 精确匹配，再按备注名匹配；备注名重复时要求改用 id。
func matchNode(nodes []nodeInfo, input string) (nodeInfo, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nodeInfo{}, fmt.Errorf("缺 node 参数")
	}
	for _, n := range nodes {
		if n.ID == input {
			return n, nil
		}
	}
	var hits []nodeInfo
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
		return nodeInfo{}, fmt.Errorf("备注名 %q 对应多台设备（%s），请改传 node id", input, strings.Join(ids, ", "))
	}
	return nodeInfo{}, fmt.Errorf("没有这个设备: %s（先用 farm_ls 查看备注名与 node id）", input)
}

func resolveNode(input string) (nodeInfo, error) {
	nodes, err := listNodes()
	if err != nil {
		return nodeInfo{}, fmt.Errorf("读不到舰队清单: %v", err)
	}
	return matchNode(nodes, input)
}

func nodeHint(n nodeInfo) string {
	return fmt.Sprintf("\n\n[设备：%s（node id：%s）｜回复用户时请用备注名「%s」]", displayName(n), n.ID, displayName(n))
}

func farmNode(n nodeInfo, args ...string) (string, bool) {
	text, bad := farm(args...)
	return text + nodeHint(n), bad
}

// guardNode 把备注名或 node id 解析成设备，并先确认在线再动手。
//
// 为什么要这一层：CLI 的 run/fs/tail 派给一台离线节点时会一直等到 timeout（默认 300s），
// 对人是「等着就等着」，对 AI 是直接把一个 tool call 卡死。离线就直接说清楚。
func guardNode(input string) (nodeInfo, string, bool) {
	n, err := resolveNode(input)
	if err != nil {
		return nodeInfo{}, err.Error(), true
	}
	if n.ConnStatus == "ONLINE" {
		return n, "", false
	}
	alias := displayName(n)
	if alias == n.ID {
		return nodeInfo{}, fmt.Sprintf("设备 %s 当前不在线（状态 %s），任务派不出去。先确认机器有没有关机/挂起、agent 服务在不在。", alias, n.ConnStatus), true
	}
	return nodeInfo{}, fmt.Sprintf("设备 %s（%s）当前不在线（状态 %s），任务派不出去。先确认机器有没有关机/挂起、agent 服务在不在。", alias, n.ID, n.ConnStatus), true
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func num(v any) int {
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

func truthy(v any) bool {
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

// ---------------------------------------------------------------------------
// 主循环
// ---------------------------------------------------------------------------

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()

	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		w.Write(b)
		w.WriteByte('\n')
		w.Flush()
	}

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r req
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			send(resp{JSONRPC: "2.0", Error: &rpcErr{Code: -32700, Message: "parse error: " + err.Error()}})
			continue
		}
		// 通知没有 id，不回。
		isNotification := len(r.ID) == 0 || string(r.ID) == "null"

		switch r.Method {
		case "initialize":
			// 回显客户端请求的协议版本：本 server 只实现 initialize/tools，
			// 不依赖版本差异的字段，跟随客户端可以避免新版客户端判为不兼容。
			var init struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(r.Params, &init)
			ver := protoVersion
			if init.ProtocolVersion != "" {
				ver = init.ProtocolVersion
			}
			send(resp{JSONRPC: "2.0", ID: r.ID, Result: map[string]any{
				"protocolVersion": ver,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": serverName, "version": serverVersion},
				"instructions":    serverInstructions,
			}})
		case "notifications/initialized", "notifications/cancelled":
			// 不需要回应
		case "ping":
			send(resp{JSONRPC: "2.0", ID: r.ID, Result: map[string]any{}})
		case "tools/list":
			list := tools()
			out := make([]map[string]any, 0, len(list))
			for _, t := range list {
				out = append(out, map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"inputSchema": t.InputSchema,
				})
			}
			send(resp{JSONRPC: "2.0", ID: r.ID, Result: map[string]any{"tools": out}})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(r.Params, &p); err != nil {
				send(resp{JSONRPC: "2.0", ID: r.ID, Error: &rpcErr{Code: -32602, Message: "bad params: " + err.Error()}})
				continue
			}
			var found *tool
			for _, t := range tools() {
				if t.Name == p.Name {
					tt := t
					found = &tt
					break
				}
			}
			if found == nil {
				send(resp{JSONRPC: "2.0", ID: r.ID, Error: &rpcErr{Code: -32602, Message: "未知工具: " + p.Name}})
				continue
			}
			if p.Arguments == nil {
				p.Arguments = map[string]any{}
			}
			text, failed := found.run(p.Arguments)
			send(resp{JSONRPC: "2.0", ID: r.ID, Result: callResult{
				Content: []content{{Type: "text", Text: text}},
				IsError: failed,
			}})
		default:
			if isNotification {
				continue
			}
			send(resp{JSONRPC: "2.0", ID: r.ID, Error: &rpcErr{Code: -32601, Message: "未实现的方法: " + r.Method}})
		}
	}
}
