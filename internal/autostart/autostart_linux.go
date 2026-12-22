//go:build linux

package autostart

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const linuxServiceName = "agy-quota-agent.service"

func servicePath() (string, error) {
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		xdg = filepath.Join(home, ".config")
	}
	return filepath.Join(xdg, "systemd", "user", linuxServiceName), nil
}

// RenderSystemdUnit 生成 Linux systemd 用户级服务文件内容。
func RenderSystemdUnit(opts Options) string {
	args := BuildAgentArgs(opts)
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, quoteSystemd(opts.ExecutablePath))
	for _, a := range args {
		parts = append(parts, quoteSystemd(a))
	}
	return fmt.Sprintf(`[Unit]
Description=AGY Quota Local Agent
After=network.target

[Service]
Type=simple
ExecStart=%s
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`, strings.Join(parts, " "))
}

func quoteSystemd(s string) string {
	if strings.ContainsAny(s, " \t\"") {
		return fmt.Sprintf("%q", s)
	}
	return s
}

// Install 写入 systemd user unit 并启用服务。
func Install(opts Options) error {
	p, err := servicePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(RenderSystemdUnit(opts)), 0o644); err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", linuxServiceName).CombinedOutput(); err != nil {
		return fmt.Errorf("已写入 %s，但 systemctl 启用失败: %w (%s)", p, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Uninstall 停用并删除 systemd user unit。
func Uninstall() error {
	p, err := servicePath()
	if err != nil {
		return err
	}
	_ = exec.Command("systemctl", "--user", "disable", "--now", linuxServiceName).Run()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return nil
}

// Query 查询 Linux systemd user service 安装状态。
func Query() Status {
	st := Status{
		Platform: runtime.GOOS,
		Method:   "systemd 用户服务 (~/.config/systemd/user)",
	}
	p, err := servicePath()
	if err != nil {
		st.Detail = err.Error()
		return st
	}
	if _, err := os.Stat(p); err == nil {
		st.Installed = true
		st.Detail = "已安装: " + p
	} else {
		st.Installed = false
		st.Detail = "未安装: " + p
	}
	return st
}
