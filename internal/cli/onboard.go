package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spengdada/farm/internal/nodeos"
)

// defaultKitOutputDir 返回「桌面」。接入向导和 node kit 的默认输出位置。
//
// Windows 优先用 OneDrive 桌面（很多机器的真实桌面被重定向到那里），
// 其次是 %USERPROFILE%\Desktop；Linux 用 ~/Desktop。目录不存在就由 WriteTo 建。
func defaultKitOutputDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "."
	}
	if od := strings.TrimSpace(os.Getenv("OneDrive")); od != "" {
		if c := filepath.Join(od, "Desktop"); isExistingDir(c) {
			return c
		}
	}
	return filepath.Join(home, "Desktop")
}

func isExistingDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// promptNodeOnboard 是 CLI 的简化接入向导：只问目标系统、显示名、可选组网地址。
//
// 不再询问「服务器 / PC / 工位」类型，也不询问任务派发强度；CLI 添加一律
// 用默认强度，其它调度项以后在设备设置里改。
func promptNodeOnboard(in io.Reader, out io.Writer, askOS, askAlias, askVIP bool) (string, string, int, error) {
	r := bufio.NewReader(in)
	fmt.Fprintln(out)
	fmt.Fprintln(out, "接入新设备")

	osName := ""
	if askOS {
		fmt.Fprintln(out, "  1  Windows")
		fmt.Fprintln(out, "  2  Linux")
		for {
			line, err := readPromptLine(r, out, "系统 [1-2]: ")
			if err != nil {
				return "", "", 0, err
			}
			if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(nodeos.All()) {
				osName = nodeos.All()[n-1].OS
				break
			}
			if s, ok := nodeos.Lookup(line); ok {
				osName = s.OS
				break
			}
			fmt.Fprintln(out, "  请输入 1 或 2，或直接输入 windows / linux")
		}
	}

	alias := ""
	if askAlias {
		var err error
		alias, err = readPromptLine(r, out, "显示名（留空用设备 id）: ")
		if err != nil {
			return "", "", 0, err
		}
	}
	vip := 0
	if askVIP {
		for {
			line, err := readPromptLine(r, out, "组网地址末段 2-254（留空自动）: ")
			if err != nil {
				return "", "", 0, err
			}
			if line == "" {
				break
			}
			n, err := strconv.Atoi(line)
			if err == nil && n >= 2 && n <= 254 {
				vip = n
				break
			}
			fmt.Fprintln(out, "  请输入 2–254 之间的整数，或直接回车")
		}
	}
	return osName, alias, vip, nil
}

func readPromptLine(r *bufio.Reader, out io.Writer, prompt string) (string, error) {
	fmt.Fprint(out, prompt)
	line, err := r.ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", fmt.Errorf("读取输入失败: %w", err)
	}
	return strings.TrimSpace(line), nil
}
