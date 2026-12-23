//go:build !windows

package workspace

import (
	"context"
	"os/exec"
)

func hideWindow(_ *exec.Cmd) {}

func shellCommand(ctx context.Context, cmdStr string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", cmdStr)
}
