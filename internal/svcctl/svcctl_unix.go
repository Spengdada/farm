//go:build !windows

package svcctl

import (
	"fmt"
	"os/exec"
	"strings"
)

// Query 走 systemctl；未安装时返回 not_installed。
func Query(name string) Status {
	st := Status{Name: name, State: "not_installed", StartType: "unknown"}
	if _, err := exec.LookPath("systemctl"); err != nil {
		st.Detail = "没有 systemctl"
		return st
	}
	unit := name + ".service"
	out, err := exec.Command("systemctl", "is-active", unit).Output()
	if err != nil && len(out) == 0 {
		// is-active 对不存在的 unit 也会输出 inactive/failed，这里拿不到就直接当未安装。
		if _, e := exec.Command("systemctl", "cat", unit).Output(); e != nil {
			return st
		}
	}
	st.Installed = true
	st.State = strings.TrimSpace(string(out))
	if st.State == "" {
		st.State = "unknown"
	}
	st.Running = st.State == "active"

	enabled, _ := exec.Command("systemctl", "is-enabled", unit).Output()
	switch strings.TrimSpace(string(enabled)) {
	case "enabled", "enabled-runtime", "static", "indirect":
		st.StartType = "auto"
	case "disabled", "masked":
		st.StartType = "manual"
	default:
		st.StartType = "unknown"
	}
	return st
}

func run(args ...string) error {
	cmd := exec.Command("systemctl", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %v (%s)", "systemctl", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Start 启动服务。
func Start(name string) error { return run("start", name+".service") }

// Stop 停止服务。
func Stop(name string) error { return run("stop", name+".service") }

// Restart 重启服务。
func Restart(name string) error { return run("restart", name+".service") }

// SetAuto 切换开机自启。
func SetAuto(name string, on bool) error {
	if on {
		return run("enable", name+".service")
	}
	return run("disable", name+".service")
}
