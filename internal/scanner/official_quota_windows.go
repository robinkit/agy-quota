//go:build windows

package scanner

import (
	"os/exec"
	"syscall"
)

const createNoWindowFlag = 0x08000000

// configureHiddenProcess 在 Windows 下使用 CREATE_NO_WINDOW 避免后台采集 agy usage 时闪出黑色控制台窗口。
func configureHiddenProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNoWindowFlag,
	}
}
