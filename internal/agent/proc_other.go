//go:build !windows

package agent

import (
	"os/exec"
	"syscall"
)

// hideWindow 在非 Windows 平台不需要窗口控制，但要给子进程独立进程组：
// killTree 靠 -pgid 一次收掉整棵树。
func hideWindow(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Setpgid = true
}

// killTree 向整个进程组发 SIGKILL。
func killTree(c *exec.Cmd) error {
	if c.Process == nil {
		return nil
	}
	pid := c.Process.Pid
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		return c.Process.Kill()
	}
	return nil
}
