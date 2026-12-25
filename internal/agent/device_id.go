package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"runtime"
	"strings"
)

// NormalizeDeviceOS 将各端平台标识统一映射为 Go 风格标准 OS 名称（windows / darwin / linux 等）。
func NormalizeDeviceOS(osName string) string {
	s := strings.ToLower(strings.TrimSpace(osName))
	if s == "win32" {
		return "windows"
	}
	return s
}

// NormalizeDeviceArch 将各端架构标识统一映射为 Go 风格标准架构名称（amd64 / arm64 / 386 等）。
func NormalizeDeviceArch(arch string) string {
	s := strings.ToLower(strings.TrimSpace(arch))
	switch s {
	case "x64":
		return "amd64"
	case "ia32":
		return "386"
	default:
		return s
	}
}

// NormalizeDeviceHome 归一化用户主目录路径（统一使用正斜杠、去除末尾多余斜杠并转小写）。
func NormalizeDeviceHome(homeDir string) string {
	s := strings.TrimSpace(homeDir)
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimRight(s, "/")
	return strings.ToLower(s)
}

// ComputeDeviceIDFromParts 基于归一化后的四元组计算匿名 16 位十六进制机器指纹（SHA-256 前 16 位）。
// 仅作为单向匿名哈希，绝不上传任何明文主机名、用户名或目录路径。
func ComputeDeviceIDFromParts(hostname, osName, arch, homeDir string) string {
	normHost := strings.ToLower(strings.TrimSpace(hostname))
	stdOS := NormalizeDeviceOS(osName)
	stdArch := NormalizeDeviceArch(arch)
	normHome := NormalizeDeviceHome(homeDir)
	raw := normHost + "|" + stdOS + "|" + stdArch + "|" + normHome
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

// ComputeDeviceID 读取当前本机四元组并返回跨端逐字节一致的 16 位匿名 device_id。
func ComputeDeviceID() string {
	hostname, _ := os.Hostname()
	homeDir, _ := os.UserHomeDir()
	return ComputeDeviceIDFromParts(hostname, runtime.GOOS, runtime.GOARCH, homeDir)
}
