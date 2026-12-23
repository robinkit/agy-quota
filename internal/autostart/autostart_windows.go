//go:build windows

package autostart

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	windowsTaskName    = "AGYQuotaAgent"
	windowsVBSFileName = "AGYQuotaAgent.vbs"
)

func startupVBSPath() (string, error) {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", fmt.Errorf("无法定位 Windows Startup 目录（APPDATA 环境变量为空）")
		}
		appData = filepath.Join(home, "AppData", "Roaming")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", windowsVBSFileName), nil
}

func buildWindowsCommandLine(opts Options) string {
	args := BuildAgentArgs(opts)
	quotedArgs := make([]string, 0, len(args))
	for _, a := range args {
		if strings.ContainsAny(a, " \t") {
			quotedArgs = append(quotedArgs, fmt.Sprintf(`"%s"`, a))
		} else {
			quotedArgs = append(quotedArgs, a)
		}
	}
	return fmt.Sprintf(`"%s" %s`, opts.ExecutablePath, strings.Join(quotedArgs, " "))
}

// RenderStartupVBS 生成 Windows 启动目录静默自启脚本内容（窗口风格 0 = 静默隐藏，无黑框弹窗）。
func RenderStartupVBS(opts Options) string {
	cmdLine := buildWindowsCommandLine(opts)
	escaped := strings.ReplaceAll(cmdLine, `"`, `""`)
	return "Set WshShell = CreateObject(\"WScript.Shell\")\r\n" +
		"WshShell.Run \"" + escaped + "\", 0, False\r\n"
}

// Install 优先注册 Windows 计划任务；在无管理员权限或受限环境下自动回退到用户启动目录 .vbs 静默自启。
func Install(opts Options) error {
	taskRun := buildWindowsCommandLine(opts)
	cmd := exec.Command("schtasks",
		"/Create",
		"/TN", windowsTaskName,
		"/TR", taskRun,
		"/SC", "ONLOGON",
		"/RL", "LIMITED",
		"/F",
	)
	out, schErr := cmd.CombinedOutput()
	if schErr == nil {
		// 计划任务注册成功时清理可能残留的 .vbs，避免重复拉起。
		if vbs, err := startupVBSPath(); err == nil {
			_ = os.Remove(vbs)
		}
		return nil
	}

	// 友好回退：写入当前用户 Startup 目录下的静默 .vbs 启动脚本（无需管理员权限）。
	vbsPath, pathErr := startupVBSPath()
	if pathErr != nil {
		return fmt.Errorf("注册 Windows 计划任务失败（%s），且无法回退启动目录 .vbs: %w", strings.TrimSpace(string(out)), pathErr)
	}
	if err := os.MkdirAll(filepath.Dir(vbsPath), 0o755); err != nil {
		return fmt.Errorf("注册 Windows 计划任务失败（%s），且创建启动目录失败: %w", strings.TrimSpace(string(out)), err)
	}
	if err := os.WriteFile(vbsPath, []byte(RenderStartupVBS(opts)), 0o600); err != nil {
		return fmt.Errorf("注册 Windows 计划任务失败（%s），且写入静默启动脚本 %s 失败: %w", strings.TrimSpace(string(out)), vbsPath, err)
	}
	return nil
}

// Uninstall 同时清理 Windows 计划任务与启动目录静默 .vbs 脚本。
func Uninstall() error {
	schOut, schErr := exec.Command("schtasks", "/Delete", "/TN", windowsTaskName, "/F").CombinedOutput()

	var vbsRemoved bool
	var vbsErr error
	if vbs, err := startupVBSPath(); err == nil {
		if _, statErr := os.Stat(vbs); statErr == nil {
			if rmErr := os.Remove(vbs); rmErr != nil {
				vbsErr = rmErr
			} else {
				vbsRemoved = true
			}
		}
	}

	if vbsErr != nil {
		return fmt.Errorf("删除 Windows 启动目录脚本失败: %w", vbsErr)
	}
	if schErr != nil && !vbsRemoved {
		// 若两者均未安装，仍视为清理完成而非致命报错。
		if !Query().Installed {
			return nil
		}
		return fmt.Errorf("删除 Windows 计划任务失败: %w (%s)", schErr, strings.TrimSpace(string(schOut)))
	}
	return nil
}

// Query 查询 Windows 计划任务或用户启动目录 .vbs 静默自启状态。
func Query() Status {
	st := Status{
		Platform: runtime.GOOS,
		Method:   "Windows 计划任务 (schtasks)",
	}
	cmd := exec.Command("schtasks", "/Query", "/TN", windowsTaskName)
	out, err := cmd.CombinedOutput()
	if err == nil {
		st.Installed = true
		st.Detail = strings.TrimSpace(string(out))
		return st
	}

	if vbs, pErr := startupVBSPath(); pErr == nil {
		if _, statErr := os.Stat(vbs); statErr == nil {
			st.Method = "Windows 启动目录静默脚本 (.vbs)"
			st.Installed = true
			st.Detail = "已安装: " + vbs
			return st
		}
		st.Method = "Windows 计划任务 (schtasks) / 启动目录 (.vbs)"
		st.Installed = false
		st.Detail = "未安装开机自启（支持 schtasks 或 " + vbs + "）"
		return st
	}

	st.Installed = false
	st.Detail = "未安装开机自启计划任务 " + windowsTaskName
	return st
}
