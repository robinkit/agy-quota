//go:build windows

package autostart

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

const windowsTaskName = "AGYQuotaAgent"

// Install 在 Windows 计划任务中注册当前用户登录时自动启动。
func Install(opts Options) error {
	args := BuildAgentArgs(opts)
	quotedArgs := make([]string, 0, len(args))
	for _, a := range args {
		if strings.ContainsAny(a, " \t") {
			quotedArgs = append(quotedArgs, fmt.Sprintf(`"%s"`, a))
		} else {
			quotedArgs = append(quotedArgs, a)
		}
	}
	taskRun := fmt.Sprintf(`"%s" %s`, opts.ExecutablePath, strings.Join(quotedArgs, " "))

	cmd := exec.Command("schtasks",
		"/Create",
		"/TN", windowsTaskName,
		"/TR", taskRun,
		"/SC", "ONLOGON",
		"/RL", "LIMITED",
		"/F",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("注册 Windows 计划任务失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Uninstall 移除 Windows 计划任务。
func Uninstall() error {
	cmd := exec.Command("schtasks", "/Delete", "/TN", windowsTaskName, "/F")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("删除 Windows 计划任务失败: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Query 查询 Windows 计划任务是否存在。
func Query() Status {
	st := Status{
		Platform: runtime.GOOS,
		Method:   "Windows 计划任务 (schtasks)",
	}
	cmd := exec.Command("schtasks", "/Query", "/TN", windowsTaskName)
	out, err := cmd.CombinedOutput()
	if err != nil {
		st.Installed = false
		st.Detail = "未安装开机自启计划任务 " + windowsTaskName
		return st
	}
	st.Installed = true
	st.Detail = strings.TrimSpace(string(out))
	return st
}
