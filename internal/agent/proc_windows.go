//go:build windows

package agent

import (
	"os/exec"
	"strconv"
	"syscall"
)

// createNoWindow 是 Win32 的 CREATE_NO_WINDOW。
// 服务跑在 Session 0，本来就没有桌面；但一旦有人在前台手动跑 farm agent，
// 子进程就会弹出黑窗口。加上这个标志两边都干净。
const createNoWindow = 0x08000000

// createNewProcessGroup 让子进程自成一组，配合 taskkill /T 收整棵树。
const createNewProcessGroup = 0x00000200

// hideWindow 让子进程完全不出现窗口，并且不继承父进程的控制台。
func hideWindow(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.HideWindow = true
	c.SysProcAttr.CreationFlags |= createNoWindow | createNewProcessGroup
}

// killTree 杀掉整棵进程树。
// ctx 到期只会杀直接子进程，而 shell 里往往还挂着 python/node/java，
// 不连子树一起收，任务会「判超时但还在后台跑」。
func killTree(c *exec.Cmd) error {
	if c.Process == nil {
		return nil
	}
	pid := c.Process.Pid
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := kill.Run(); err != nil {
		return c.Process.Kill()
	}
	return nil
}
