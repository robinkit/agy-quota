//go:build !windows

package scanner

import "os/exec"

// configureHiddenProcess 在非 Windows 平台上无需特殊隐藏窗口标志。
func configureHiddenProcess(cmd *exec.Cmd) {}
