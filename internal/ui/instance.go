package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spengdada/farm/internal/acl"
	"github.com/spengdada/farm/internal/cli"
)

// 面板实例记录。
//
// 服务模式下由 SCM / systemd 管生命周期，`farm ui stop` 走服务控制；
// 前台模式下没有服务可停，就靠这份记录找到监听地址，用一次性令牌请求
// 面板自己优雅退出。文件与密码文件同目录，权限 0600（Windows 走 ACL）。
const (
	instanceStopPath = "/api/instance/stop"
	instancePingPath = "/api/instance/ping"
)

// ErrNotRunning 表示实例记录不存在，或记录里的进程已经不在了。
var ErrNotRunning = errors.New("farm ui 未在运行")

type instanceRecord struct {
	PID       int    `json:"pid"`
	Addr      string `json:"addr"`
	Token     string `json:"token"`
	Version   string `json:"version"`
	Mode      string `json:"mode"` // interactive / service
	StartedAt string `json:"started_at"`
}

// InstancePath 返回实例记录路径。跟 cli.yaml 放在同一目录，
// 用 --config 指向别的环境时各自独立。
func InstancePath(configPath string) string {
	if strings.TrimSpace(configPath) == "" {
		configPath = cli.DefaultConfigPath()
	}
	return filepath.Join(filepath.Dir(configPath), "ui-instance.json")
}

func writeInstance(path string, rec instanceRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建实例记录目录: %w", err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("写实例记录: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("保存实例记录: %w", err)
	}
	_ = acl.Harden(path)
	_ = acl.AllowCurrentUser(path)
	return nil
}

func readInstance(path string) (instanceRecord, error) {
	var rec instanceRecord
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rec, ErrNotRunning
		}
		return rec, err
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, fmt.Errorf("实例记录格式不对: %w", err)
	}
	return rec, nil
}

// removeInstance 只删自己那份记录：停止前可能已有新实例覆盖了文件。
func removeInstance(path string, pid int) {
	rec, err := readInstance(path)
	if err != nil {
		return
	}
	if rec.PID == pid {
		_ = os.Remove(path)
	}
}

// pingInstance 只认自己人：返回 200 且 app=farm-ui 才算面板。
// 端口上恰好蹲着别的服务时不能当成面板打开，否则等于把用户送到别人页面上。
func pingInstance(addr string, timeout time.Duration) bool {
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+instancePingPath, nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		App string `json:"app"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body); err != nil {
		return false
	}
	return body.App == "farm-ui"
}

// RunningAddr 判断面板是否已经在跑，返回它实际监听的地址。
//
// 端口只能有一个监听者：第二次 `farm ui` 再 bind 只会拿到
// “Only one usage of each socket address”。这里先看实例记录（PID 还活着、
// /api/instance/ping 有回应），再直接探一次目标地址，命中就让调用方去开浏览器。
func RunningAddr(cfgPath, want string) (string, bool) {
	path := InstancePath(cfgPath)
	if rec, err := readInstance(path); err == nil && rec.Addr != "" {
		deadline := time.Now().Add(1500 * time.Millisecond)
		for {
			if pingInstance(rec.Addr, 700*time.Millisecond) {
				return rec.Addr, true
			}
			if !pidAlive(rec.PID) {
				removeInstance(path, rec.PID)
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	if want != "" {
		if strings.HasPrefix(want, ":") {
			want = "127.0.0.1" + want
		}
		if pingInstance(want, 700*time.Millisecond) {
			return want, true
		}
	}
	return "", false
}

// OpenBrowser 用系统默认浏览器打开面板。失败也不报错：
// URL 已经打印在终端里，用户照样能手动点开。
func OpenBrowser(url string) { openBrowser(url) }

// StopInstance 请求前台运行的面板优雅退出，返回被停止进程的 PID。
// 没有实例、或进程已经退出时返回 ErrNotRunning，方便 CLI 做成幂等。
func StopInstance(path string) (int, error) {
	rec, err := readInstance(path)
	if err != nil {
		return 0, err
	}
	if rec.Addr == "" || rec.Token == "" {
		return 0, errors.New("实例记录不完整，可能不是 farm ui 写的")
	}

	req, err := http.NewRequest(http.MethodPost, "http://"+rec.Addr+instanceStopPath, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("X-Farm-Instance", rec.Token)

	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := client.Do(req)
	if err != nil {
		if !pidAlive(rec.PID) {
			removeInstance(path, rec.PID)
			return 0, ErrNotRunning
		}
		return 0, fmt.Errorf("连不上面板 %s（PID %d）：%w", rec.Addr, rec.PID, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("面板拒绝停止（HTTP %d）：%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	// 回包只代表「收到了停止请求」，再给进程最多 3 秒收尾。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !pidAlive(rec.PID) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return rec.PID, nil
}
