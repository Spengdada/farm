// Package svcctl 管本机「控制台服务」的启停与开机自启。
//
// 只服务一个对象：farm-ui。它由安装包注册成系统服务，也可以从网页面板里
// 启停；面板本身跑在这个服务里，所以停止/重启动作会先回包、再异步执行。
package svcctl

// Name 是控制台服务的系统服务名（Windows 服务名 / systemd unit 名）。
const Name = "farm-ui"

// Status 是面板需要展示的服务状态快照。
type Status struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	State     string `json:"state"`      // running / stopped / starting / stopping / not_installed / unknown
	StartType string `json:"start_type"` // auto / manual / disabled / unknown
	Detail    string `json:"detail,omitempty"`
}
