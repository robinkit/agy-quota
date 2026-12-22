package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// AgentConfig 保存本机采集器配置。
type AgentConfig struct {
	ServerURL       string   `json:"server_url"`
	Token           string   `json:"token"`
	Paused          bool     `json:"paused"`
	ExtraDirs       []string `json:"extra_dirs"`
	ListenAddr      string   `json:"listen_addr"`
	ScanIntervalSec int      `json:"scan_interval_sec"`
	SyncIntervalSec int      `json:"sync_interval_sec"`
}

// DefaultAgentConfig 返回采集器默认配置。
func DefaultAgentConfig() *AgentConfig {
	return &AgentConfig{
		ListenAddr:      "127.0.0.1:17890",
		ScanIntervalSec: 10,
		SyncIntervalSec: 15,
		ExtraDirs:       []string{},
	}
}

// DefaultDataDir 返回默认本机数据目录（~/.agy-quota）。
func DefaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ".agy-quota"
	}
	return filepath.Join(home, ".agy-quota")
}

// DefaultAgentConfigPath 返回默认采集器配置文件路径。
func DefaultAgentConfigPath() string {
	return filepath.Join(DefaultDataDir(), "config.json")
}

// DefaultAgentDBPath 返回默认采集器本地缓存 SQLite 路径。
func DefaultAgentDBPath() string {
	return filepath.Join(DefaultDataDir(), "local.db")
}

// Normalize 规范化配置项，补齐默认值并清理空白。
func (c *AgentConfig) Normalize() {
	c.ServerURL = strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	c.Token = strings.TrimSpace(c.Token)
	c.ListenAddr = strings.TrimSpace(c.ListenAddr)
	if c.ListenAddr == "" {
		c.ListenAddr = "127.0.0.1:17890"
	}
	if c.ScanIntervalSec < 3 {
		c.ScanIntervalSec = 10
	}
	if c.SyncIntervalSec < 5 {
		c.SyncIntervalSec = 15
	}
	cleaned := make([]string, 0, len(c.ExtraDirs))
	seen := make(map[string]struct{}, len(c.ExtraDirs))
	for _, d := range c.ExtraDirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		cleaned = append(cleaned, d)
	}
	c.ExtraDirs = cleaned
}

// LoadAgentConfig 读取本机采集器配置，文件不存在时返回默认配置。
func LoadAgentConfig(path string) (*AgentConfig, error) {
	cfg := DefaultAgentConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, err
	}
	cfg.Normalize()
	return cfg, nil
}

// SaveAgentConfig 以原子写方式持久化采集器配置，并限制文件权限仅当前用户可读。
func SaveAgentConfig(path string, cfg *AgentConfig) error {
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
