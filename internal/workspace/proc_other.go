//go:build !windows

package workspace

import "os/exec"

func hideWindow(_ *exec.Cmd) {}
