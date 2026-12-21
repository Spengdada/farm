package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// putTempTTL 是 .farm-put-* 残留的保留时间，超过即视为崩溃遗留。
const putTempTTL = 24 * time.Hour

// copyFile 复制并 fsync，用于「先备份、再替换」里的备份一步。
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

// installFile 把临时文件装到目标位置，返回备份路径（没有原文件时为空）。
//
// 旧做法是「目标改名 .bak → 临时文件改名目标」，中间崩溃会让目标文件消失。
// 现在改成「复制备份（目标原地不动）→ 原子替换」，任何时刻目标要么是旧的、
// 要么是新的，不会不存在。
func installFile(tmp, target string) (string, error) {
	bak := ""
	if _, err := os.Stat(target); err == nil {
		bak = target + ".bak"
		if err := copyFile(target, bak); err != nil {
			return "", fmt.Errorf("备份原文件失败: %w", err)
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		return "", fmt.Errorf("落盘失败: %w", err)
	}
	return bak, nil
}

// recoverDir 处理上一次崩溃的残留：
//  1. 超过 24h 的 .farm-put-* 临时文件直接删；
//  2. 目录里存在临时文件、目标却不见了、而备份还在 → 把备份还原回去。
func recoverDir(a *Agent, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	hasTemp := false
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), ".farm-put-") {
			continue
		}
		hasTemp = true
		info, ierr := e.Info()
		if ierr != nil || time.Since(info.ModTime()) < putTempTTL {
			continue
		}
		if rmErr := os.Remove(filepath.Join(dir, e.Name())); rmErr == nil {
			a.log.Info("清理崩溃遗留的临时文件", "path", e.Name())
		}
	}
	if !hasTemp {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".bak") {
			continue
		}
		bak := filepath.Join(dir, e.Name())
		target := strings.TrimSuffix(bak, ".bak")
		if _, serr := os.Stat(target); !errors.Is(serr, os.ErrNotExist) {
			continue
		}
		if rerr := os.Rename(bak, target); rerr == nil {
			a.log.Warn("目标文件缺失，已从备份还原", "target", target)
		}
	}
}
