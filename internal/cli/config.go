package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/spengdada/farm/internal/acl"
)

// SaveConfig 原子写回 cli.yaml。权限收成 0600，并补回当前用户的 ACE：
// Windows 上 acl.Harden 只留 SYSTEM/Administrators，交互式进程下次会读不回自己的配置。
func SaveConfig(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建配置目录: %w", err)
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = acl.Harden(path)
	_ = acl.AllowCurrentUser(path)
	return nil
}
