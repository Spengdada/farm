//go:build windows

package svcctl

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// openService 以「刚好够用」的权限打开服务。
//
// 不用 mgr.Connect：它要 SC_MANAGER_ALL_ACCESS，普通用户会被拒；这里只要
// SC_MANAGER_CONNECT + 服务本身的细粒度权限。安装器会用 sc sdset 给交互用户
// 授予查询 / 启停 / 改配置，托盘因此不需要管理员权限。
func openService(name string, access uint32) (*mgr.Service, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, fmt.Errorf("打开服务管理器失败: %w", err)
	}
	defer windows.CloseServiceHandle(scm)

	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenService(scm, p, access)
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: name, Handle: h}, nil
}

const queryAccess = windows.SERVICE_QUERY_STATUS | windows.SERVICE_QUERY_CONFIG

// Query 读取服务是否安装、是否在跑、启动类型。
func Query(name string) Status {
	st := Status{Name: name, State: "not_installed", StartType: "unknown"}
	s, err := openService(name, queryAccess)
	if err != nil {
		// 服务不存在时错误就是 ERROR_SERVICE_DOES_NOT_EXIST；权限不足要单独说出来。
		if err == windows.ERROR_ACCESS_DENIED {
			st.Detail = "没有权限读取服务状态"
		}
		return st
	}
	defer s.Close()

	st.Installed = true
	status, err := s.Query()
	if err != nil {
		st.State = "unknown"
		st.Detail = "读取服务状态失败：" + err.Error()
		return st
	}
	st.State = stateName(status.State)
	st.Running = status.State == svc.Running

	// 配置读取失败不影响「在不在跑」，启动类型留 unknown。
	if cfg, err := s.Config(); err == nil {
		switch cfg.StartType {
		case mgr.StartAutomatic:
			st.StartType = "auto"
		case mgr.StartManual:
			st.StartType = "manual"
		case mgr.StartDisabled:
			st.StartType = "disabled"
		}
	}
	return st
}

func stateName(s svc.State) string {
	switch s {
	case svc.Running:
		return "running"
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "starting"
	case svc.StopPending:
		return "stopping"
	case svc.Paused:
		return "paused"
	case svc.PausePending:
		return "pausing"
	case svc.ContinuePending:
		return "continuing"
	default:
		return "unknown"
	}
}

// Start 启动服务；已经在跑时视为成功。
func Start(name string) error {
	s, err := openService(name, windows.SERVICE_START|windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return fmt.Errorf("服务 %s 不可用: %w", name, err)
	}
	defer s.Close()
	status, err := s.Query()
	if err == nil && status.State == svc.Running {
		return nil
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("启动服务失败: %w", err)
	}
	return nil
}

// Stop 停止服务，最多等 15 秒确认状态落定。
func Stop(name string) error {
	s, err := openService(name, windows.SERVICE_STOP|windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return fmt.Errorf("服务 %s 不可用: %w", name, err)
	}
	defer s.Close()
	status, err := s.Query()
	if err != nil {
		return fmt.Errorf("读取服务状态失败: %w", err)
	}
	if status.State == svc.Stopped {
		return nil
	}
	if status.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil {
			return fmt.Errorf("停止服务失败: %w", err)
		}
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		status, err := s.Query()
		if err == nil && status.State == svc.Stopped {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("服务停止超时")
}

// Restart 先停再起。
// Restart 重启服务。
// 用脱离进程组的 cmd 辅助执行「先停再启」，避免面板服务重启自己时停在 Stop 而无法拉起。
func Restart(name string) error {
	// 先校验当前用户确实有权操作该服务，避免静默失败。
	s, err := openService(name, windows.SERVICE_STOP|windows.SERVICE_START|windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return fmt.Errorf("服务 %s 不可用: %w", name, err)
	}
	s.Close()

	const (
		detachedProcess       = 0x00000008
		createNewProcessGroup = 0x00000200
		createNoWindow        = 0x08000000
	)
	cmdLine := fmt.Sprintf(`ping -n 2 127.0.0.1 >nul & net stop "%s" >nul 2>&1 & net start "%s" >nul 2>&1`, name, name)
	cmd := exec.Command("cmd.exe", "/c", cmdLine)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: detachedProcess | createNewProcessGroup | createNoWindow,
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动重启助手失败: %w", err)
	}
	_ = cmd.Process.Release()
	return nil
}

// SetAuto 把服务启动类型改成自动（开机自启）或手动。
func SetAuto(name string, on bool) error {
	s, err := openService(name, windows.SERVICE_CHANGE_CONFIG|windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return fmt.Errorf("服务 %s 不可用: %w", name, err)
	}
	defer s.Close()
	cfg, err := s.Config()
	if err != nil {
		return fmt.Errorf("读取服务配置失败: %w", err)
	}
	if on {
		cfg.StartType = mgr.StartAutomatic
	} else {
		cfg.StartType = mgr.StartManual
	}
	if err := s.UpdateConfig(cfg); err != nil {
		return fmt.Errorf("修改启动类型失败: %w", err)
	}
	return nil
}
