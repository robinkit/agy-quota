package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	// ConfigFileName 是程序同目录与当前目录默认查找的极简配置文件名。
	ConfigFileName = "agy-quota.json"
	// ConfigEnvVar 允许通过环境变量显式指定配置文件路径。
	ConfigEnvVar = "AGY_QUOTA_CONFIG"

	// 首次自动生成的极简 3 参数模板占位值。
	TemplateServerURL   = "https://quota.example.com"
	TemplateCarpoolCode = "AGY-XXXX-XXXX-XXXX"
	TemplateEmail       = "your-email@gmail.com"
)

// MinimalAgentConfig 仅包含面向用户的 3 个核心配置参数，用于生成模板与 init 初始化。
type MinimalAgentConfig struct {
	ServerURL   string `json:"server_url"`
	CarpoolCode string `json:"carpool_code"`
	Email       string `json:"email"`
}

// AgentConfig 保存用户编写的采集器配置（核心仅需 3 参数，其余为可选高级项与旧版兼容字段）。
// 采集器运行期绝不会向用户配置文件回写 token 或运行态元数据。
type AgentConfig struct {
	ServerURL   string `json:"server_url"`
	CarpoolCode string `json:"carpool_code,omitempty"`
	Email       string `json:"email,omitempty"`

	// 可选高级配置项（默认不写入极简模板）
	Paused                  bool     `json:"paused,omitempty"`
	SyncOfficialQuota       bool     `json:"sync_official_quota,omitempty"` // 默认 false（0 次调用 agy CLI，显式开启后仅在有新用量时低频 ≥30 分钟同步）
	ExtraDirs               []string `json:"extra_dirs,omitempty"`
	ScanIntervalSec         int      `json:"scan_interval_sec,omitempty"`
	SyncIntervalSec         int      `json:"sync_interval_sec,omitempty"`
	LocalBoundAccounts      []string `json:"local_bound_accounts,omitempty"`
	LocalStrictAccountMatch *bool    `json:"local_strict_account_match,omitempty"`
	UseLocalAccountOverride bool     `json:"use_local_account_override,omitempty"`

	// 以下字段仅用于向下兼容旧版（v0.4.x）~/.agy-quota/config.json
	Token                    string   `json:"token,omitempty"`
	CarpoolName              string   `json:"carpool_name,omitempty"`
	MemberEmail              string   `json:"member_email,omitempty"`
	MemberName               string   `json:"member_name,omitempty"`
	RemoteBoundAccounts      []string `json:"remote_bound_accounts,omitempty"`
	RemoteStrictAccountMatch *bool    `json:"remote_strict_account_match,omitempty"`
	RemoteConfigSyncedAt     string   `json:"remote_config_synced_at,omitempty"`
}

// AgentState 独立存放采集器运行态凭据与远端规则缓存（~/.agy-quota/state.json，权限 0600），
// 与用户手工编辑的 3 参数配置文件彻底分离，且绝不存拼车码明文。
type AgentState struct {
	ServerURL                string   `json:"server_url,omitempty"`
	CarpoolCodeHash          string   `json:"carpool_code_hash,omitempty"`
	Email                    string   `json:"email,omitempty"`
	DeviceToken              string   `json:"device_token,omitempty"`
	CarpoolName              string   `json:"carpool_name,omitempty"`
	MemberName               string   `json:"member_name,omitempty"`
	RemoteBoundAccounts      []string `json:"remote_bound_accounts,omitempty"`
	RemoteStrictAccountMatch *bool    `json:"remote_strict_account_match,omitempty"`
	RemoteConfigSyncedAt     string   `json:"remote_config_synced_at,omitempty"`
	BoundAt                  string   `json:"bound_at,omitempty"`
	LastOfficialQuotaAt      string   `json:"last_official_quota_at,omitempty"`
	LastOfficialQuotaStatus  string   `json:"last_official_quota_status,omitempty"`
	LastOfficialQuotaDetail  string   `json:"last_official_quota_detail,omitempty"`
	LastOfficialQuotaBuckets int      `json:"last_official_quota_buckets,omitempty"`
}

// ResolveConfigOptions 用于按优先级定位配置文件（支持测试注入路径）。
type ResolveConfigOptions struct {
	ExplicitPath string
	EnvPath      string
	ExeDir       string
	WorkDir      string
	DefaultPath  string
}

// ResolveConfigResult 描述配置文件查找结果。
type ResolveConfigResult struct {
	Path   string
	Exists bool
	Source string // flag | env | exe_dir | cwd | user_home | none
}

// DefaultAgentConfig 返回采集器默认配置。
func DefaultAgentConfig() *AgentConfig {
	strictDefault := true
	return &AgentConfig{
		ScanIntervalSec:         10,
		SyncIntervalSec:         15,
		ExtraDirs:               []string{},
		LocalBoundAccounts:      []string{},
		LocalStrictAccountMatch: &strictDefault,
		RemoteBoundAccounts:     []string{},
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

// DefaultAgentConfigPath 返回默认用户目录采集器配置文件路径（~/.agy-quota/config.json）。
func DefaultAgentConfigPath() string {
	return filepath.Join(DefaultDataDir(), "config.json")
}

// DefaultAgentStatePath 返回采集器内部运行态凭据文件路径（~/.agy-quota/state.json）。
func DefaultAgentStatePath() string {
	return filepath.Join(DefaultDataDir(), "state.json")
}

// DefaultAgentDBPath 返回默认采集器本地缓存 SQLite 路径（~/.agy-quota/local.db）。
func DefaultAgentDBPath() string {
	return filepath.Join(DefaultDataDir(), "local.db")
}

// DefaultAgentLogPath 返回采集器后台日志文件路径（~/.agy-quota/agent.log）。
func DefaultAgentLogPath() string {
	return filepath.Join(DefaultDataDir(), "agent.log")
}

// NormalizeServerURL 容错归一化服务端地址：
// - 裸域名自动补 https://（localhost / 127.0.0.1 / ::1 自动补 http://）；
// - 协议头转小写并去掉末尾斜杠。
func NormalizeServerURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "http://"):
		s = "http://" + s[len("http://"):]
	case strings.HasPrefix(lower, "https://"):
		s = "https://" + s[len("https://"):]
	default:
		host := extractBareHost(s)
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			s = "http://" + s
		} else {
			s = "https://" + s
		}
	}
	return strings.TrimRight(s, "/")
}

func extractBareHost(bare string) string {
	hostPort := bare
	if idx := strings.IndexByte(hostPort, '/'); idx >= 0 {
		hostPort = hostPort[:idx]
	}
	hostPort = strings.TrimSpace(hostPort)
	if strings.HasPrefix(hostPort, "[") {
		if end := strings.IndexByte(hostPort, ']'); end > 1 {
			return strings.ToLower(hostPort[1:end])
		}
	}
	if strings.Count(hostPort, ":") == 1 {
		if idx := strings.LastIndexByte(hostPort, ':'); idx >= 0 {
			return strings.ToLower(hostPort[:idx])
		}
	}
	return strings.ToLower(hostPort)
}

// NormalizeCarpoolCode 归一化拼车码（去空白、转大写，并在符合标准长度时补全 AGY-XXXX-XXXX-XXXX 格式）。
func NormalizeCarpoolCode(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var compact strings.Builder
	var alnum strings.Builder
	for _, r := range strings.ToUpper(trimmed) {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		compact.WriteRune(r)
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			alnum.WriteRune(r)
		}
	}
	clean := alnum.String()
	if strings.HasPrefix(clean, "AGY") && len(clean) == 15 {
		body := clean[3:]
		return "AGY-" + body[0:4] + "-" + body[4:8] + "-" + body[8:12]
	}
	if len(clean) == 12 {
		return "AGY-" + clean[0:4] + "-" + clean[4:8] + "-" + clean[8:12]
	}
	return compact.String()
}

// HashCarpoolCode 计算归一化拼车码的 SHA-256 十六进制摘要（用于 state.json 指纹比对，绝不落盘明文）。
func HashCarpoolCode(code string) string {
	norm := NormalizeCarpoolCode(code)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// MaskCarpoolCode 返回脱敏拼车码（仅展示尾 4 位，例如 AGY-****-ABCD）。
func MaskCarpoolCode(code string) string {
	norm := NormalizeCarpoolCode(code)
	if norm == "" {
		return ""
	}
	if len(norm) >= 4 {
		return "AGY-****-" + norm[len(norm)-4:]
	}
	return "AGY-****"
}

// MaskToken 返回脱敏后的设备凭据前缀（用于状态诊断展示）。
func MaskToken(token string) string {
	t := strings.TrimSpace(token)
	if t == "" {
		return ""
	}
	if len(t) <= 12 {
		return t + "..."
	}
	return t[:12] + "..."
}

// Normalize 规范化配置项，补齐默认值并清理空白。
func (c *AgentConfig) Normalize() {
	c.ServerURL = NormalizeServerURL(c.ServerURL)
	c.CarpoolCode = NormalizeCarpoolCode(c.CarpoolCode)
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	c.MemberEmail = strings.ToLower(strings.TrimSpace(c.MemberEmail))
	if c.Email == "" && c.MemberEmail != "" {
		c.Email = c.MemberEmail
	}
	c.Token = strings.TrimSpace(c.Token)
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
	c.LocalBoundAccounts = normalizeEmailSlice(c.LocalBoundAccounts)
	c.RemoteBoundAccounts = normalizeEmailSlice(c.RemoteBoundAccounts)
	if c.LocalStrictAccountMatch == nil {
		v := true
		c.LocalStrictAccountMatch = &v
	}
}

// IsThreeParamMode 判断当前配置是否为推荐的极简 3 参数模式（域名 + 拼车码 + 邮箱）。
func (c *AgentConfig) IsThreeParamMode() bool {
	return c.ServerURL != "" && c.CarpoolCode != "" && c.Email != ""
}

// IsLegacyTokenMode 判断当前配置是否为旧版 v0.4.x 兼容模式（无拼车码但含 token + server_url）。
func (c *AgentConfig) IsLegacyTokenMode() bool {
	return c.CarpoolCode == "" && c.ServerURL != "" && c.Token != ""
}

// IsPlaceholderTemplate 判断配置是否仍保留首次自动生成的模板占位值。
func (c *AgentConfig) IsPlaceholderTemplate() bool {
	return c.CarpoolCode == TemplateCarpoolCode || c.Email == TemplateEmail
}

// MatchesBinding 判断内部运行态凭据是否与当前 3 参数配置完全一致。
func (s *AgentState) MatchesBinding(serverURL, carpoolCode, email string) bool {
	if s == nil {
		return false
	}
	if strings.TrimSpace(s.DeviceToken) == "" {
		return false
	}
	return NormalizeServerURL(s.ServerURL) == NormalizeServerURL(serverURL) &&
		s.CarpoolCodeHash != "" &&
		s.CarpoolCodeHash == HashCarpoolCode(carpoolCode) &&
		strings.ToLower(strings.TrimSpace(s.Email)) == strings.ToLower(strings.TrimSpace(email))
}

// Normalize 规范化内部状态字段。
func (s *AgentState) Normalize() {
	s.ServerURL = NormalizeServerURL(s.ServerURL)
	s.Email = strings.ToLower(strings.TrimSpace(s.Email))
	s.DeviceToken = strings.TrimSpace(s.DeviceToken)
	s.CarpoolCodeHash = strings.TrimSpace(s.CarpoolCodeHash)
	s.RemoteBoundAccounts = normalizeEmailSlice(s.RemoteBoundAccounts)
}

func normalizeEmailSlice(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, item := range in {
		for _, part := range strings.FieldsFunc(item, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r' || r == '\t' || r == ' '
		}) {
			e := strings.ToLower(strings.TrimSpace(part))
			if e == "" {
				continue
			}
			if _, ok := seen[e]; ok {
				continue
			}
			seen[e] = struct{}{}
			out = append(out, e)
		}
	}
	return out
}

// EffectiveAccountFilter 返回无内部状态时的生效账号过滤规则。
func (c *AgentConfig) EffectiveAccountFilter() (boundAccounts []string, strict bool, source string) {
	return c.EffectiveAccountFilterWithState(nil)
}

// EffectiveAccountFilterWithState 结合用户配置与内部运行态，返回实际生效的绑定账号列表、严格模式开关与规则来源。
// 规则优先级：本机自定义覆盖 > 3 参数配置邮箱 > 旧版 Token 远端下发 > 本地配置。
func (c *AgentConfig) EffectiveAccountFilterWithState(st *AgentState) (boundAccounts []string, strict bool, source string) {
	localStrict := true
	if c.LocalStrictAccountMatch != nil {
		localStrict = *c.LocalStrictAccountMatch
	}

	if c.UseLocalAccountOverride {
		return append([]string(nil), c.LocalBoundAccounts...), localStrict, "local_override"
	}

	// 3 参数模式：始终以用户配置文件里的 email 为唯一绑定账号，修改邮箱即刻切换，绝不沿用旧邮箱缓存。
	if c.Email != "" && (c.CarpoolCode != "" || c.ServerURL != "") && !c.IsLegacyTokenMode() {
		effectiveStrict := true
		if st != nil && st.MatchesBinding(c.ServerURL, c.CarpoolCode, c.Email) && st.RemoteStrictAccountMatch != nil {
			effectiveStrict = *st.RemoteStrictAccountMatch
		}
		return []string{c.Email}, effectiveStrict, "config_email"
	}

	// 旧版兼容模式（仅含 server_url + token）
	if c.IsLegacyTokenMode() {
		if st != nil && NormalizeServerURL(st.ServerURL) == c.ServerURL && (len(st.RemoteBoundAccounts) > 0 || st.RemoteConfigSyncedAt != "") {
			remoteStrict := true
			if st.RemoteStrictAccountMatch != nil {
				remoteStrict = *st.RemoteStrictAccountMatch
			}
			return append([]string(nil), st.RemoteBoundAccounts...), remoteStrict, "server"
		}
		if len(c.RemoteBoundAccounts) > 0 || c.RemoteConfigSyncedAt != "" {
			remoteStrict := true
			if c.RemoteStrictAccountMatch != nil {
				remoteStrict = *c.RemoteStrictAccountMatch
			}
			return append([]string(nil), c.RemoteBoundAccounts...), remoteStrict, "server"
		}
		if c.Email != "" {
			return []string{c.Email}, true, "legacy_email"
		}
	}

	if len(c.LocalBoundAccounts) > 0 {
		return append([]string(nil), c.LocalBoundAccounts...), localStrict, "local"
	}
	return nil, localStrict, "none"
}

// ResolveAgentConfigPath 按优先级查找本机采集器配置文件：
// 1. 显式 --config 路径；2. 环境变量 AGY_QUOTA_CONFIG；3. 可执行文件同目录 agy-quota.json；
// 4. 当前工作目录 agy-quota.json；5. ~/.agy-quota/config.json。
func ResolveAgentConfigPath(explicitPath string) ResolveConfigResult {
	exeDir := ""
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		if abs, err := filepath.Abs(exe); err == nil {
			exeDir = filepath.Dir(abs)
		} else {
			exeDir = filepath.Dir(exe)
		}
	}
	workDir, _ := os.Getwd()
	return ResolveAgentConfigPathWithOptions(ResolveConfigOptions{
		ExplicitPath: explicitPath,
		EnvPath:      os.Getenv(ConfigEnvVar),
		ExeDir:       exeDir,
		WorkDir:      workDir,
		DefaultPath:  DefaultAgentConfigPath(),
	})
}

// ResolveAgentConfigPathWithOptions 允许注入查找路径以进行完整单元测试。
func ResolveAgentConfigPathWithOptions(opts ResolveConfigOptions) ResolveConfigResult {
	if p := strings.TrimSpace(opts.ExplicitPath); p != "" {
		return ResolveConfigResult{
			Path:   p,
			Exists: fileExists(p),
			Source: "flag",
		}
	}
	if p := strings.TrimSpace(opts.EnvPath); p != "" {
		return ResolveConfigResult{
			Path:   p,
			Exists: fileExists(p),
			Source: "env",
		}
	}

	type candidate struct {
		path   string
		source string
	}
	candidates := make([]candidate, 0, 3)
	if d := strings.TrimSpace(opts.ExeDir); d != "" {
		candidates = append(candidates, candidate{path: filepath.Join(d, ConfigFileName), source: "exe_dir"})
	}
	if d := strings.TrimSpace(opts.WorkDir); d != "" {
		p := filepath.Join(d, ConfigFileName)
		if len(candidates) == 0 || !sameCleanPath(candidates[0].path, p) {
			candidates = append(candidates, candidate{path: p, source: "cwd"})
		}
	}
	if p := strings.TrimSpace(opts.DefaultPath); p != "" {
		candidates = append(candidates, candidate{path: p, source: "user_home"})
	}

	for _, c := range candidates {
		if fileExists(c.path) {
			return ResolveConfigResult{
				Path:   c.path,
				Exists: true,
				Source: c.source,
			}
		}
	}

	fallback := opts.DefaultPath
	if fallback == "" {
		fallback = DefaultAgentConfigPath()
	}
	if d := strings.TrimSpace(opts.ExeDir); d != "" {
		fallback = filepath.Join(d, ConfigFileName)
	}
	return ResolveConfigResult{
		Path:   fallback,
		Exists: false,
		Source: "none",
	}
}

// WriteTemplateConfig 在首次运行且缺少配置文件时，自动生成极简 3 参数模板文件。
// 优先写入可执行文件同目录 agy-quota.json；若不可写则自动退回 defaultPath（~/.agy-quota/config.json）。
func WriteTemplateConfig(exeDir, defaultPath string) (string, error) {
	tpl := MinimalAgentConfig{
		ServerURL:   TemplateServerURL,
		CarpoolCode: TemplateCarpoolCode,
		Email:       TemplateEmail,
	}
	if d := strings.TrimSpace(exeDir); d != "" {
		exeCandidate := filepath.Join(d, ConfigFileName)
		if err := writeMinimalJSONFile(exeCandidate, tpl); err == nil {
			return exeCandidate, nil
		}
	}
	if strings.TrimSpace(defaultPath) == "" {
		defaultPath = DefaultAgentConfigPath()
	}
	if err := writeMinimalJSONFile(defaultPath, tpl); err != nil {
		return "", err
	}
	return defaultPath, nil
}

// SaveMinimalAgentConfig 将归一化后的极简 3 参数配置以原子方式写入指定路径（权限 0600）。
func SaveMinimalAgentConfig(path, serverURL, carpoolCode, email string) error {
	tpl := MinimalAgentConfig{
		ServerURL:   NormalizeServerURL(serverURL),
		CarpoolCode: NormalizeCarpoolCode(carpoolCode),
		Email:       strings.ToLower(strings.TrimSpace(email)),
	}
	return writeMinimalJSONFile(path, tpl)
}

func writeMinimalJSONFile(path string, tpl MinimalAgentConfig) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(tpl, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data, 0o600)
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

// LoadAgentState 读取内部运行态凭据文件（~/.agy-quota/state.json），不存在时返回空状态。
func LoadAgentState(path string) (*AgentState, error) {
	st := &AgentState{}
	if strings.TrimSpace(path) == "" {
		return st, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, err
	}
	st.Normalize()
	return st, nil
}

// SaveAgentState 以原子方式持久化采集器内部运行态凭据（权限 0600）。
func SaveAgentState(path string, st *AgentState) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	st.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(path, perm)
	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func sameCleanPath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}
