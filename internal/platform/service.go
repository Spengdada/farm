// Package platform 只做一件事：把「同一份 main 逻辑」挂到各家的原生服务管理器上。
// Windows 走 SCM，Linux 走 systemd，中间不自己写看门狗——用操作系统的。
package platform

import (
	"context"

	"github.com/kardianos/service"
)

// Label 描述一个服务在系统里的身份。
type Label struct {
	Name        string
	DisplayName string
	Description string
}

// Program 把 farm 的阻塞主循环适配成 service.Interface。
type Program struct {
	// Run 是阻塞主循环，收到 ctx 取消时应当干净退出。
	Run func(ctx context.Context) error
	// Stop 由服务管理器调用，用来触发取消。
	cancel context.CancelFunc
	done   chan error
}

// Start 由服务管理器在启动时调用，必须立刻返回。
func (p *Program) Start(_ service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan error, 1)
	go func() { p.done <- p.Run(ctx) }()
	return nil
}

// Stop 请求优雅退出，并最多等主循环自己收尾。
func (p *Program) Stop(_ service.Service) error {
	if p.cancel != nil {
		p.cancel()
	}
	select {
	case <-p.done:
	default:
	}
	return nil
}

// New 造一个服务对象。control 取空、install、uninstall。
func New(l Label, args []string, run func(ctx context.Context) error) (service.Service, error) {
	cfg := &service.Config{
		Name:        l.Name,
		DisplayName: l.DisplayName,
		Description: l.Description,
		Arguments:   args,
		// systemd 侧的关键参数：崩溃后 5 秒重拉，永不放弃。
		Option: service.KeyValue{
			"Restart":           "always",
			"RestartSec":        "5",
			"SuccessExitStatus": "0",
		},
	}
	return service.New(&Program{Run: run}, cfg)
}

// Control 执行 install / uninstall / start / stop，返回给调用方打印。
func Control(svc service.Service, action string) (string, error) {
	switch action {
	case "install":
		if err := svc.Install(); err != nil {
			return "", err
		}
		if err := svc.Start(); err != nil {
			return "已安装，但启动失败: " + err.Error(), nil
		}
		return "已注册为系统服务并启动", nil
	case "uninstall":
		_ = svc.Stop()
		if err := svc.Uninstall(); err != nil {
			return "", err
		}
		return "已从系统服务中移除", nil
	case "start":
		return "已启动", svc.Start()
	case "stop":
		return "已停止", svc.Stop()
	default:
		return "", nil
	}
}

// Interactive 判断当前进程是不是由人直接敲起来的。
// 由系统服务管理器拉起时为 false，此时必须走 svc.Run()，
// 否则 Windows SCM 收不到 SERVICE_RUNNING，会报 "did not respond in a timely fashion"。
func Interactive() bool { return service.Interactive() }

// Run 把控制权交给服务管理器。
func Run(svc service.Service) error { return svc.Run() }
