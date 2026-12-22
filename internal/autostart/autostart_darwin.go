//go:build darwin

package autostart

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const darwinLabel = "com.agy-quota.agent"

func plistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", darwinLabel+".plist"), nil
}

// RenderLaunchAgentPlist 生成 macOS LaunchAgent plist 内容。
func RenderLaunchAgentPlist(opts Options) string {
	args := append([]string{opts.ExecutablePath}, BuildAgentArgs(opts)...)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	b.WriteString("\t<key>Label</key>\n\t<string>" + darwinLabel + "</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, a := range args {
		var escaped bytes.Buffer
		_ = xml.EscapeText(&escaped, []byte(a))
		b.WriteString("\t\t<string>" + escaped.String() + "</string>\n")
	}
	b.WriteString("\t</array>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<true/>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

// Install 写入 macOS LaunchAgent plist 并尝试加载。
func Install(opts Options) error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	content := RenderLaunchAgentPlist(opts)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "unload", p).Run()
	if out, err := exec.Command("launchctl", "load", p).CombinedOutput(); err != nil {
		return fmt.Errorf("已写入 %s，但 launchctl load 失败: %w (%s)", p, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Uninstall 卸载并删除 macOS LaunchAgent plist。
func Uninstall() error {
	p, err := plistPath()
	if err != nil {
		return err
	}
	_ = exec.Command("launchctl", "unload", p).Run()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Query 查询 macOS LaunchAgent 是否已安装。
func Query() Status {
	st := Status{
		Platform: runtime.GOOS,
		Method:   "macOS LaunchAgent",
	}
	p, err := plistPath()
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
