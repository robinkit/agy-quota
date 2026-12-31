package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
)

var (
	// ErrNotFound 表示目标记录不存在或不属于当前车队。
	ErrNotFound = errors.New("目标记录不存在")
	// ErrEmailTaken 表示同车队内该邮箱已存在。
	ErrEmailTaken = errors.New("该邮箱在车队中已存在")
	// ErrInvalidEmail 表示邮箱格式不合法。
	ErrInvalidEmail = errors.New("请输入有效的邮箱地址（例如 alice@gmail.com）")
	// ErrNicknameTaken 表示同车队内昵称已被占用。
	ErrNicknameTaken = errors.New("该昵称在车队中已被占用")
	// ErrCarpoolLockedOrFull 表示车队已被车主或站长手动锁车，拒绝新成员或新设备绑定。
	ErrCarpoolLockedOrFull = errors.New("该车队已由车主手动锁车，暂不接受新成员或新设备绑定；已上车队友可直接以只读身份进入看板")
	// ErrMemberDisabled 表示目标成员已被禁用，禁止认领座位或绑定新设备。
	ErrMemberDisabled = errors.New("该成员已被车主或站长禁用，无法认领座位或绑定新设备")
)

const (
	RoleCaptain = "captain"
	RoleMember  = "member"

	SessionTypeOwner  = "owner"
	SessionTypeMember = "member"
	SessionTypeViewer = "viewer"
)

// Carpool 表示一个独立的拼车车队（所有用量/成员/池子配置严格按 carpool_id 隔离）。
type Carpool struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	CodeHash           string `json:"-"`
	CodeHint           string `json:"code_hint"`
	MaxSeats           int    `json:"max_seats"`
	UsedSeats          int    `json:"used_seats"`
	RemainingSeats     int    `json:"remaining_seats"`
	Locked             bool   `json:"locked"`
	IsFull             bool   `json:"is_full"`
	EffectiveLocked    bool   `json:"effective_locked"`
	StrictAccountMatch bool   `json:"strict_account_match"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
	PlanName           string `json:"plan_name"`
	CanRevealCode      bool   `json:"can_reveal_code"`
	BoundAccounts      string `json:"-"`
}

// PublicSeat 表示输码验证后返回的最小公开座位信息（仅暴露昵称、脱敏邮箱与角色，零完整邮箱/零用量泄露）。
type PublicSeat struct {
	Name      string `json:"name"`
	EmailMask string `json:"email_mask,omitempty"`
	Role      string `json:"role"`
}

// Member 表示车队内的同车成员记录（以 (carpool_id, email) 为唯一标识，name 为可选显示昵称备注，仅存凭据哈希）。
type Member struct {
	ID                  int64   `json:"id"`
	CarpoolID           int64   `json:"carpool_id"`
	Email               string  `json:"email"`
	Name                string  `json:"name"`
	Role                string  `json:"role"`
	ShareWeight         float64 `json:"share_weight"`
	DeviceTokenHash     string  `json:"-"`
	DeviceTokenPrefix   string  `json:"device_token_prefix"`
	DeviceCount         int     `json:"device_count"`
	Enabled             bool    `json:"enabled"`
	LastHeartbeatAt     string  `json:"last_heartbeat_at"`
	AgentVersion        string  `json:"agent_version"`
	AgentOS             string  `json:"agent_os"`
	DetectedAccountMask string  `json:"detected_account_mask"`
	AccountMatchStatus  string  `json:"account_match_status"`
	FilteredCount       int     `json:"filtered_count"`
	CreatedAt           string  `json:"created_at"`
	Note                string  `json:"note"`
	TGUserID            string  `json:"tg_user_id,omitempty"`
	TGNotifyAlerts      bool    `json:"tg_notify_alerts"`
	TGNotifyDigest      bool    `json:"tg_notify_digest"`
	TGNotifyPoolLow     bool    `json:"tg_notify_pool_low"`
	TGMutedUntil        string  `json:"tg_muted_until"`
	ShareGeminiPct      float64 `json:"share_gemini_pct"`
	Share3PPct          float64 `json:"share_3p_pct"`
}

// MemberToken 表示成员名下的独立设备凭据记录（仅存 SHA-256 哈希，不存明文）。
type MemberToken struct {
	ID           int64  `json:"id"`
	MemberID     int64  `json:"member_id"`
	CarpoolID    int64  `json:"carpool_id"`
	TokenHash    string `json:"-"`
	TokenPrefix  string `json:"token_prefix"`
	Label        string `json:"label"`
	DeviceID     string `json:"device_id"`
	AccountMatch int    `json:"account_match"`
	LastUsageAt  string `json:"last_usage_at"`
	AgentOS      string `json:"agent_os"`
	CreatedAt    string `json:"created_at"`
	LastUsedAt   string `json:"last_used_at"`
	ClientType   string `json:"client_type"`
	AgentVersion string `json:"agent_version"`
}

// NormalizeDeviceID 校验并规范化客户端上报的匿名十六进制机器指纹（仅允许 8~64 位 [a-f0-9]）。
func NormalizeDeviceID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) < 8 || len(s) > 64 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return ""
		}
	}
	return s
}

// NormalizeAgentOS 将各端上报的系统架构字符串（如 win32/x64）统一规范为 Go 风格（如 windows/amd64）。
func NormalizeAgentOS(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 {
		return s
	}
	osPart := strings.ToLower(strings.TrimSpace(parts[0]))
	archPart := strings.ToLower(strings.TrimSpace(parts[1]))
	if osPart == "win32" {
		osPart = "windows"
	}
	switch archPart {
	case "x64":
		archPart = "amd64"
	case "ia32":
		archPart = "386"
	}
	if osPart == "" || archPart == "" {
		return s
	}
	return osPart + "/" + archPart
}

// Session 表示浏览器 HttpOnly 会话记录。
type Session struct {
	TokenHash   string
	SessionType string
	CarpoolID   int64
	MemberID    int64
	ExpiresAt   string
	CreatedAt   string
}

// BootstrapResult 记录首次启动自动初始化的凭据（仅打印一次）。
type BootstrapResult struct {
	GeneratedOwnerKey  string
	DefaultCarpool     *Carpool
	DefaultCarpoolCode string
}

// AccountFilterSettings 表示单个车队的严格过滤配置（家庭组模式按各成员自身 email 自动过滤）。
type AccountFilterSettings struct {
	StrictAccountMatch bool   `json:"strict_account_match"`
	UpdatedAt          string `json:"updated_at"`
}

// UsageEventRow 表示服务端持久化的单条模型调用记录。
type UsageEventRow struct {
	ID              int64  `json:"id"`
	CarpoolID       int64  `json:"carpool_id"`
	MemberID        int64  `json:"member_id"`
	SessionHash     string `json:"session_hash"`
	StepIndex       int    `json:"step_index"`
	CreatedAt       string `json:"created_at"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
}

// PoolSetting 表示单个车队内单个配额池的 20x 官方参考额度与手动周期起算时间设置。
type PoolSetting struct {
	CarpoolID            int64   `json:"carpool_id"`
	Pool                 string  `json:"pool"`
	Cap5hUSD             float64 `json:"cap_5h_usd"`
	Cap7dUSD             float64 `json:"cap_7d_usd"`
	CycleStartOverride   string  `json:"cycle_start_override"`
	UpdatedAt            string  `json:"updated_at"`
	Cap30dUSD            float64 `json:"cap_30d_usd"`
	Cap5hCalibrated      float64 `json:"cap_5h_calibrated"`
	Cap7dCalibrated      float64 `json:"cap_7d_calibrated"`
	Cap5hPrevCalibrated  float64 `json:"cap_5h_prev_calibrated,omitempty"`
	Cap7dPrevCalibrated  float64 `json:"cap_7d_prev_calibrated,omitempty"`
	Cap5hCalibratedCycle string  `json:"cap_5h_calibrated_cycle,omitempty"`
	Cap7dCalibratedCycle string  `json:"cap_7d_calibrated_cycle,omitempty"`
	Reset30dAt           string  `json:"reset_30d_at,omitempty"`
	Reset30dReason       string  `json:"reset_30d_reason,omitempty"`
}

// OfficialQuotaSnapshot 表示官方共享池配额快照（来源可为手动单次 `agy-quota sync-official`/CLI 或网页手动填入）。
type OfficialQuotaSnapshot = QuotaSnapshot

// NormalizeOfficialQuotaSource 规范化官方配额快照来源（仅允许 cli 或 manual，默认 cli）。
func NormalizeOfficialQuotaSource(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "tg":
		return "tg"
	case "manual":
		return "manual"
	default:
		return "cli"
	}
}

// IsValidOfficialQuotaBucket 校验官方配额桶 ID 是否在严格白名单内。
func IsValidOfficialQuotaBucket(bucketID string) bool {
	switch strings.TrimSpace(bucketID) {
	case "gemini-weekly", "gemini-5h", "3p-weekly", "3p-5h":
		return true
	default:
		return false
	}
}

// ServerStore 封装服务端 SQLite 数据存取。
type ServerStore struct {
	db      *sql.DB
	nowFunc func() time.Time
}

// SetNowFunc 允许测试注入自定义时钟（默认使用 time.Now().UTC）。
func (s *ServerStore) SetNowFunc(fn func() time.Time) {
	if s == nil {
		return
	}
	if fn == nil {
		s.nowFunc = func() time.Time { return time.Now().UTC() }
		return
	}
	s.nowFunc = fn
}

func (s *ServerStore) nowUTC() time.Time {
	if s != nil && s.nowFunc != nil {
		return s.nowFunc().UTC()
	}
	return time.Now().UTC()
}

// OpenServerStore 打开或创建服务端 SQLite 数据库并执行建表（数据库文件权限收紧至 0600）。
func OpenServerStore(dbPath string) (*ServerStore, error) {
	isFile := dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:")
	if isFile {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("创建数据库目录失败: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 数据库失败: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("初始化 SQLite PRAGMA 失败 (%s): %w", p, err)
		}
	}

	s := &ServerStore{
		db:      db,
		nowFunc: func() time.Time { return time.Now().UTC() },
	}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if isFile {
		_ = os.Chmod(dbPath, 0o600)
	}
	return s, nil
}

// Close 关闭数据库连接。
func (s *ServerStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *ServerStore) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS carpools (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	code_hash TEXT NOT NULL UNIQUE,
	code_hint TEXT NOT NULL,
	max_seats INTEGER NOT NULL DEFAULT 0,
	locked INTEGER NOT NULL DEFAULT 0,
	bound_accounts TEXT NOT NULL DEFAULT '',
	strict_account_match INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS members (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	email TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'member',
	share_weight REAL NOT NULL DEFAULT 1.0,
	device_token_hash TEXT NOT NULL UNIQUE,
	device_token_prefix TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	last_heartbeat_at TEXT NOT NULL DEFAULT '',
	agent_version TEXT NOT NULL DEFAULT '',
	agent_os TEXT NOT NULL DEFAULT '',
	detected_account_mask TEXT NOT NULL DEFAULT '',
	account_match_status TEXT NOT NULL DEFAULT '',
	filtered_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_members_carpool ON members(carpool_id);

CREATE TABLE IF NOT EXISTS member_tokens (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	member_id INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	token_hash TEXT NOT NULL UNIQUE,
	token_prefix TEXT NOT NULL,
	label TEXT NOT NULL DEFAULT '',
	device_id TEXT NOT NULL DEFAULT '',
	account_match INTEGER NOT NULL DEFAULT -1,
	last_usage_at TEXT NOT NULL DEFAULT '',
	agent_os TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_member_tokens_member ON member_tokens(member_id);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	session_type TEXT NOT NULL,
	carpool_id INTEGER NOT NULL DEFAULT 0,
	member_id INTEGER NOT NULL DEFAULT 0,
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_member ON sessions(member_id);
CREATE INDEX IF NOT EXISTS idx_sessions_carpool ON sessions(carpool_id);

CREATE TABLE IF NOT EXISTS usage_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	member_id INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	session_hash TEXT NOT NULL,
	step_index INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	model TEXT NOT NULL,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	ingested_at TEXT NOT NULL,
	UNIQUE(carpool_id, member_id, session_hash, step_index)
);
CREATE INDEX IF NOT EXISTS idx_usage_events_carpool_time ON usage_events(carpool_id, created_at);
CREATE INDEX IF NOT EXISTS idx_usage_events_carpool_member ON usage_events(carpool_id, member_id, created_at);

CREATE TABLE IF NOT EXISTS model_pricing (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	model_pattern TEXT NOT NULL,
	pool TEXT NOT NULL,
	input_price REAL NOT NULL,
	cache_read_price REAL NOT NULL,
	output_price REAL NOT NULL,
	note TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	UNIQUE(carpool_id, model_pattern)
);

CREATE TABLE IF NOT EXISTS pool_settings (
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	pool TEXT NOT NULL,
	cap_5h_usd REAL NOT NULL,
	cap_7d_usd REAL NOT NULL,
	cap_5h_calibrated INTEGER NOT NULL DEFAULT 0,
	cap_7d_calibrated INTEGER NOT NULL DEFAULT 0,
	cycle_start_override TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	PRIMARY KEY(carpool_id, pool)
);

CREATE TABLE IF NOT EXISTS official_quota_snapshots (
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	bucket_id TEXT NOT NULL,
	remaining_fraction REAL NOT NULL,
	reset_time TEXT NOT NULL DEFAULT '',
	observed_at TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'cli',
	reported_by_member_id INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	PRIMARY KEY(carpool_id, bucket_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_members_carpool_id ON members(carpool_id,id);
CREATE TABLE IF NOT EXISTS member_quota_overrides (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL,
	member_id INTEGER NOT NULL,
	pool TEXT NOT NULL,
	window_key TEXT NOT NULL,
	quota_pct REAL NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(carpool_id, member_id, pool, window_key),
	FOREIGN KEY(carpool_id, member_id) REFERENCES members(carpool_id, id) ON DELETE CASCADE,
	FOREIGN KEY(carpool_id) REFERENCES carpools(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS limit_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL,
	member_id INTEGER NOT NULL DEFAULT 0,
	name TEXT NOT NULL,
	pool TEXT NOT NULL DEFAULT 'claude_gpt',
	window_type TEXT NOT NULL DEFAULT 'calendar_day',
	window_seconds INTEGER NOT NULL DEFAULT 86400,
	basis TEXT NOT NULL DEFAULT 'member_quota',
	reference_window TEXT NOT NULL DEFAULT '7d',
	warn_pct REAL NOT NULL DEFAULT 80,
	limit_pct REAL NOT NULL DEFAULT 100,
	cooldown_minutes INTEGER NOT NULL DEFAULT 60,
	enabled INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY(carpool_id) REFERENCES carpools(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS usage_adjustments (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			carpool_id INTEGER NOT NULL,
			member_id INTEGER NOT NULL,
			pool TEXT NOT NULL DEFAULT 'gemini' CHECK(pool IN ('gemini', 'claude_gpt')),
			amount_usd REAL NOT NULL,
			effective_at TEXT NOT NULL,
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			FOREIGN KEY(carpool_id, member_id) REFERENCES members(carpool_id, id) ON DELETE CASCADE,
			FOREIGN KEY(carpool_id) REFERENCES carpools(id) ON DELETE CASCADE
		);
CREATE TABLE IF NOT EXISTS telegram_configs (
	carpool_id INTEGER PRIMARY KEY,
	enabled INTEGER NOT NULL DEFAULT 0,
	bot_token TEXT NOT NULL DEFAULT '',
	allow_member_code_bind INTEGER NOT NULL DEFAULT 1,
	group_chat_id TEXT NOT NULL DEFAULT '',
	admin_chat_id TEXT NOT NULL DEFAULT '',
	notify_warn_target TEXT NOT NULL DEFAULT 'admin',
	notify_critical_target TEXT NOT NULL DEFAULT 'both',
	notify_digest_target TEXT NOT NULL DEFAULT 'group',
	digest_enabled INTEGER NOT NULL DEFAULT 0,
	digest_hour INTEGER NOT NULL DEFAULT 22,
	gap_alert_pct REAL NOT NULL DEFAULT 15,
	pool_low_thresholds TEXT NOT NULL DEFAULT '50,20,10',
	silent_start_hour INTEGER NOT NULL DEFAULT 23,
	silent_end_hour INTEGER NOT NULL DEFAULT 8,
	muted_until TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	FOREIGN KEY(carpool_id) REFERENCES carpools(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS member_tg_bind_tokens (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			carpool_id INTEGER NOT NULL,
			member_id INTEGER NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			expires_at TEXT NOT NULL,
			used_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			FOREIGN KEY(carpool_id, member_id) REFERENCES members(carpool_id, id) ON DELETE CASCADE,
			FOREIGN KEY(carpool_id) REFERENCES carpools(id) ON DELETE CASCADE
		);
CREATE TABLE IF NOT EXISTS alert_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL,
	member_id INTEGER NOT NULL DEFAULT 0,
	rule_key TEXT NOT NULL,
	severity TEXT NOT NULL DEFAULT 'info',
	title TEXT NOT NULL,
	message TEXT NOT NULL,
	target_chat TEXT NOT NULL DEFAULT '',
	sent_at TEXT NOT NULL,
	resolved_at TEXT NOT NULL DEFAULT '',
	FOREIGN KEY(carpool_id) REFERENCES carpools(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_limit_rules_carpool ON limit_rules(carpool_id);
CREATE INDEX IF NOT EXISTS idx_alert_events_lookup ON alert_events(carpool_id, rule_key, sent_at);
CREATE INDEX IF NOT EXISTS idx_member_tg_bind_tokens_lookup ON member_tg_bind_tokens(carpool_id, member_id);
CREATE INDEX IF NOT EXISTS idx_usage_adjustments_carpool_effective ON usage_adjustments(carpool_id, effective_at);
CREATE INDEX IF NOT EXISTS idx_usage_adjustments_carpool_member_effective ON usage_adjustments(carpool_id, member_id, effective_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_alert_events_daily_digest_unique
		ON alert_events(carpool_id, rule_key)
		WHERE rule_key LIKE 'daily_digest:____-__-__'
	;
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("数据库建表失败: %w", err)
	}
	// 安全清理历史已废弃的撞限流事件与手动校准旧表（平滑兼容线上既有数据库，不触碰任何业务表）。
	// 已废弃的表退出旧名称，归档保存历史行。
	for _, table := range []string{"rate_limit_events", "pool_calibrations"} {
		var exists int
		if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			if _, err := s.db.Exec("ALTER TABLE " + table + " RENAME TO archived_" + table); err != nil {
				return err
			}
		}
	}
	for _, col := range []struct{ table, name, definition string }{
		{"carpools", "plan_name", "TEXT NOT NULL DEFAULT ''"},
		{"carpools", "code_enc", "TEXT NOT NULL DEFAULT ''"},
		{"members", "note", "TEXT NOT NULL DEFAULT ''"},
		{"members", "tg_user_id", "TEXT NOT NULL DEFAULT ''"},
		{"members", "tg_notify_alerts", "INTEGER NOT NULL DEFAULT 1"},
		{"members", "tg_notify_digest", "INTEGER NOT NULL DEFAULT 1"},
		{"members", "tg_notify_pool_low", "INTEGER NOT NULL DEFAULT 1"},
		{"members", "tg_muted_until", "TEXT NOT NULL DEFAULT ''"},
		{"members", "share_gemini_pct", "REAL NOT NULL DEFAULT -1.0"},
		{"members", "share_3p_pct", "REAL NOT NULL DEFAULT -1.0"},
		{"member_tokens", "client_type", "TEXT NOT NULL DEFAULT 'go'"},
		{"member_tokens", "agent_version", "TEXT NOT NULL DEFAULT ''"},
		{"model_pricing", "match_type", "TEXT NOT NULL DEFAULT 'prefix'"},
		{"model_pricing", "enabled", "INTEGER NOT NULL DEFAULT 1"},
		{"pool_settings", "cap_30d_usd", "REAL NOT NULL DEFAULT 0"},
		{"pool_settings", "cap_5h_calibrated", "REAL NOT NULL DEFAULT 0"},
		{"pool_settings", "cap_7d_calibrated", "REAL NOT NULL DEFAULT 0"},
		{"pool_settings", "cap_5h_prev_calibrated", "REAL NOT NULL DEFAULT 0"},
		{"pool_settings", "cap_7d_prev_calibrated", "REAL NOT NULL DEFAULT 0"},
		{"pool_settings", "cap_5h_calibrated_cycle", "TEXT NOT NULL DEFAULT ''"},
		{"pool_settings", "cap_7d_calibrated_cycle", "TEXT NOT NULL DEFAULT ''"},
		{"pool_settings", "reset_30d_at", "TEXT NOT NULL DEFAULT ''"},
		{"pool_settings", "reset_30d_reason", "TEXT NOT NULL DEFAULT ''"},
		{"official_quota_snapshots", "prev_remaining_fraction", "REAL NOT NULL DEFAULT -1.0"},
		{"official_quota_snapshots", "prev_observed_at", "TEXT NOT NULL DEFAULT ''"},
		{"official_quota_snapshots", "detected_reset_at", "TEXT NOT NULL DEFAULT ''"},
		{"official_quota_snapshots", "reset_reason", "TEXT NOT NULL DEFAULT ''"},
		{"official_quota_snapshots", "detected_reset_remaining_fraction", "REAL NOT NULL DEFAULT -1.0"},
	} {
		if err := ensureTableColumn(s.db, col.table, col.name, col.definition); err != nil {
			return fmt.Errorf("迁移 %s.%s: %w", col.table, col.name, err)
		}
	}
	// 兼容曾以 carpool 前缀建表的版本，保留原表，不覆盖官方记录。
	var legacy int
	if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='carpool_quota_snapshots'`).Scan(&legacy); err != nil {
		return err
	}
	if legacy > 0 {
		if err := ensureTableColumn(s.db, "carpool_quota_snapshots", "source", "TEXT NOT NULL DEFAULT 'cli'"); err != nil {
			return err
		}
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO official_quota_snapshots(carpool_id,bucket_id,remaining_fraction,reset_time,observed_at,source,reported_by_member_id,updated_at) SELECT carpool_id,bucket_id,remaining_fraction,reset_time,observed_at,source,reported_by_member_id,updated_at FROM carpool_quota_snapshots`); err != nil {
			return err
		}
	}
	if err := ensureTableColumn(s.db, "members", "email", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("迁移 members.email 列失败: %w", err)
	}
	if err := ensureTableColumn(s.db, "official_quota_snapshots", "source", "TEXT NOT NULL DEFAULT 'cli'"); err != nil {
		return fmt.Errorf("迁移 official_quota_snapshots.source 列失败: %w", err)
	}
	if err := ensureTableColumn(s.db, "pool_settings", "cycle_start_override", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("迁移 pool_settings.cycle_start_override 列失败: %w", err)
	}
	if err := ensureTableColumn(s.db, "member_tokens", "device_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("迁移 member_tokens.device_id 列失败: %w", err)
	}
	if err := ensureTableColumn(s.db, "member_tokens", "account_match", "INTEGER NOT NULL DEFAULT -1"); err != nil {
		return fmt.Errorf("迁移 member_tokens.account_match 列失败: %w", err)
	}
	if err := ensureTableColumn(s.db, "member_tokens", "last_usage_at", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("迁移 member_tokens.last_usage_at 列失败: %w", err)
	}
	if err := ensureTableColumn(s.db, "member_tokens", "agent_os", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("迁移 member_tokens.agent_os 列失败: %w", err)
	}
	if _, err := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_members_carpool_email ON members(carpool_id, email) WHERE email != ''`); err != nil {
		return fmt.Errorf("创建 members 邮箱唯一索引失败: %w", err)
	}
	// 无损补齐新增默认模型费率（仅对已有车队按 INSERT OR IGNORE 补录，绝不覆盖站长已自定义单价）。
	for _, pattern := range []string{
		"gemini-3.5-flash-lite",
		"gemini-pro-orchestrator-neon",
		"gemini-flash-worker-agy",
		"gemini-pro-orchestrator",
	} {
		if err := ensureDefaultModelPrice(s.db, pattern); err != nil {
			return fmt.Errorf("补齐默认模型费率(%s)失败: %w", pattern, err)
		}
	}
	return nil
}

func ensureDefaultModelPrice(db *sql.DB, modelPattern string) error {
	target := strings.ToLower(strings.TrimSpace(modelPattern))
	if target == "" {
		return nil
	}
	for _, p := range pricing.DefaultPrices() {
		if strings.ToLower(strings.TrimSpace(p.ModelPattern)) != target {
			continue
		}
		now := time.Now().UTC().Format(time.RFC3339)
		_, err := db.Exec(`
			INSERT OR IGNORE INTO model_pricing(
				carpool_id, model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at
			)
			SELECT id, ?, ?, ?, ?, ?, ?, ? FROM carpools
		`, target, p.Pool, p.InputPrice, p.CacheReadPrice, p.OutputPrice, p.Note, now)
		return err
	}
	return nil
}

func ensureTableColumn(db *sql.DB, table, column, colDef string) error {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if strings.EqualFold(name, column) {
			return nil
		}
	}
	_, err = db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, colDef))
	return err
}

// EnsureBootstrap 初始化站长口令哈希（AGY_QUOTA_OWNER_KEY 或自动生成高熵口令）与默认拼车车队（不限人数）。
func (s *ServerStore) EnsureBootstrap(envOwnerKey string) (*BootstrapResult, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	res := &BootstrapResult{}

	// 1. 站长口令哈希初始化（若设置了环境变量则同步其哈希；否则首次自动生成并仅返回一次）。
	envOwnerKey = strings.TrimSpace(envOwnerKey)
	if envOwnerKey != "" {
		if _, err := s.db.Exec(`
			INSERT INTO settings(key, value, updated_at) VALUES('owner_key_hash', ?, ?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at
		`, HashSecret(envOwnerKey), now); err != nil {
			return nil, err
		}
	} else {
		var existingHash string
		err := s.db.QueryRow(`SELECT value FROM settings WHERE key='owner_key_hash'`).Scan(&existingHash)
		if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(existingHash) == "" {
			plain, hash, _, genErr := GenerateSecretToken("agy_own_")
			if genErr != nil {
				return nil, genErr
			}
			if _, execErr := s.db.Exec(`
				INSERT INTO settings(key, value, updated_at) VALUES('owner_key_hash', ?, ?)
				ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at
			`, hash, now); execErr != nil {
				return nil, execErr
			}
			res.GeneratedOwnerKey = plain
		} else if err != nil {
			return nil, err
		}
	}

	// 2. 若尚无任何车队，自动创建默认拼车车队（max_seats=0 表示不限人数）并生成高熵拼车码。
	var cpCount int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM carpools`).Scan(&cpCount); err != nil {
		return nil, err
	}
	if cpCount == 0 {
		cp, plainCode, err := s.CreateCarpool("默认拼车车队", 0)
		if err != nil {
			return nil, err
		}
		res.DefaultCarpool = cp
		res.DefaultCarpoolCode = plainCode
	}

	return res, nil
}

// VerifyOwnerKey 以 SHA-256 + 恒定时间比对校验站长口令。
func (s *ServerStore) VerifyOwnerKey(plain string) (bool, error) {
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return false, nil
	}
	var storedHash string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key='owner_key_hash'`).Scan(&storedHash)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return ConstantTimeHashEqual(HashSecret(plain), storedHash), nil
}

// CreateCarpool 创建新的拼车车队并初始化其独立的默认单价表与双池容量基准。
func (s *ServerStore) CreateCarpool(name string, maxSeats int) (*Carpool, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "拼车车队"
	}
	if len([]rune(name)) > 40 {
		return nil, "", errors.New("车队名称不能超过 40 个字符")
	}
	if maxSeats < 0 {
		maxSeats = 0
	}

	plainCode, codeHash, codeHint, err := GenerateCarpoolCode()
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	key, err := s.getOrInitCodeEncKeyTx(tx)
	if err != nil {
		return nil, "", err
	}
	enc, err := EncryptCarpoolCode(key, codeHash, plainCode)
	if err != nil {
		return nil, "", err
	}
	res, err := tx.Exec(`
  INSERT INTO carpools(name, code_hash, code_hint, code_enc,max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?,0, '', 1, ?, ?)
	`, name, codeHash, codeHint, enc, maxSeats, now, now)
	if err != nil {
		return nil, "", err
	}
	carpoolID, _ := res.LastInsertId()

	// 为该车队初始化独立的默认单价表。
	if err = seedCarpoolDefaultsTx(tx, carpoolID, now); err != nil {
		return nil, "", err
	}
	if err = tx.Commit(); err != nil {
		return nil, "", err
	}
	cp, err := s.GetCarpoolByID(carpoolID)
	return cp, plainCode, err
}

func (s *ServerStore) hydrateCarpool(cp *Carpool) error {
	var used int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND enabled=1`, cp.ID).Scan(&used); err != nil {
		return err
	}
	cp.UsedSeats = used
	cp.RemainingSeats = -1
	cp.IsFull = false
	cp.EffectiveLocked = cp.Locked
	return nil
}

// GetCarpoolByID 按 ID 查询车队详情。
func (s *ServerStore) GetCarpoolByID(id int64) (*Carpool, error) {
	var cp Carpool
	var locked, strict int
	err := s.db.QueryRow(`
		SELECT id, name, code_hash, code_hint, plan_name, length(code_enc)>0, max_seats, locked, strict_account_match, created_at, updated_at
		FROM carpools WHERE id=?
	`, id).Scan(
		&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.PlanName, &cp.CanRevealCode, &cp.MaxSeats,
		&locked, &strict, &cp.CreatedAt, &cp.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cp.Locked = locked == 1
	cp.StrictAccountMatch = strict == 1
	if err := s.hydrateCarpool(&cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

// GetCarpoolByCode 按拼车码查找车队（自动归一化 + SHA-256 + 恒定时间校验）。
func (s *ServerStore) GetCarpoolByCode(rawCode string) (*Carpool, error) {
	norm := NormalizeCarpoolCode(rawCode)
	if err := ValidateCarpoolCodeFormat(norm); err != nil {
		return nil, nil
	}
	wantHash := HashSecret(norm)
	var cp Carpool
	var locked, strict int
	err := s.db.QueryRow(`
		SELECT id, name, code_hash, code_hint, plan_name, length(code_enc)>0, max_seats, locked, strict_account_match, created_at, updated_at
		FROM carpools WHERE code_hash=?
	`, wantHash).Scan(
		&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.PlanName, &cp.CanRevealCode, &cp.MaxSeats,
		&locked, &strict, &cp.CreatedAt, &cp.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !ConstantTimeHashEqual(wantHash, cp.CodeHash) {
		return nil, nil
	}
	cp.Locked = locked == 1
	cp.StrictAccountMatch = strict == 1
	if err := s.hydrateCarpool(&cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

// ListCarpools 列出全部车队（仅站长接口调用）。
func (s *ServerStore) ListCarpools() ([]Carpool, error) {
	rows, err := s.db.Query(`
		SELECT id, name, code_hash, code_hint, plan_name, length(code_enc)>0, max_seats, locked, strict_account_match, created_at, updated_at
		FROM carpools ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]Carpool, 0)
	for rows.Next() {
		var cp Carpool
		var locked, strict int
		if err := rows.Scan(
			&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.PlanName, &cp.CanRevealCode, &cp.MaxSeats,
			&locked, &strict, &cp.CreatedAt, &cp.UpdatedAt,
		); err != nil {
			return nil, err
		}
		cp.Locked = locked == 1
		cp.StrictAccountMatch = strict == 1
		list = append(list, cp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range list {
		if err := s.hydrateCarpool(&list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// SetCarpoolLocked 手动锁定或解锁车队。
func (s *ServerStore) SetCarpoolLocked(carpoolID int64, locked bool) (*Carpool, error) {
	lockedInt := 0
	if locked {
		lockedInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(`UPDATE carpools SET locked=?, updated_at=? WHERE id=?`, lockedInt, now, carpoolID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetCarpoolByID(carpoolID)
}

// RotateCarpoolCode 重设车队拼车码，返回一次性明文新拼车码（旧拼车码立即失效）。
func (s *ServerStore) RotateCarpoolCode(carpoolID int64) (*Carpool, string, error) {
	plain, hash, hint, err := GenerateCarpoolCode()
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	key, err := s.getOrInitCodeEncKey(context.Background())
	if err != nil {
		return nil, "", err
	}
	enc, err := EncryptCarpoolCode(key, hash, plain)
	if err != nil {
		return nil, "", err
	}
	res, err := s.db.Exec(`UPDATE carpools SET code_hash=?,code_enc=?, code_hint=?, updated_at=? WHERE id=?`, hash, enc, hint, now, carpoolID)
	if err != nil {
		return nil, "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, "", ErrNotFound
	}
	cp, err := s.GetCarpoolByID(carpoolID)
	return cp, plain, err
}

// DeleteCarpool 删除指定车队（保留最后一个车队防止空库）。
func (s *ServerStore) DeleteCarpool(carpoolID int64) error {
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM carpools`).Scan(&total); err != nil {
		return err
	}
	if total <= 1 {
		return errors.New("至少保留一个拼车车队")
	}
	res, err := s.db.Exec(`DELETE FROM carpools WHERE id=?`, carpoolID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE carpool_id=?`, carpoolID)
	return nil
}

// GetCarpoolAccountFilter 读取指定车队的严格过滤开关配置。
func (s *ServerStore) GetCarpoolAccountFilter(carpoolID int64) (AccountFilterSettings, error) {
	cp, err := s.GetCarpoolByID(carpoolID)
	if err != nil {
		return AccountFilterSettings{}, err
	}
	if cp == nil {
		return AccountFilterSettings{}, ErrNotFound
	}
	return AccountFilterSettings{
		StrictAccountMatch: cp.StrictAccountMatch,
		UpdatedAt:          cp.UpdatedAt,
	}, nil
}

// SaveCarpoolStrictMatch 保存指定车队的严格账号匹配开关（家庭组模式默认按各成员本人邮箱过滤）。
func (s *ServerStore) SaveCarpoolStrictMatch(carpoolID int64, strict bool) (AccountFilterSettings, error) {
	strictInt := 0
	if strict {
		strictInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(`
		UPDATE carpools SET strict_account_match=?, updated_at=? WHERE id=?
	`, strictInt, now, carpoolID)
	if err != nil {
		return AccountFilterSettings{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return AccountFilterSettings{}, ErrNotFound
	}
	return s.GetCarpoolAccountFilter(carpoolID)
}

// UpdateCarpoolMeta 更新车队名称或座位数配置（0 表示不限人数）。
func (s *ServerStore) UpdateCarpoolMeta(carpoolID int64, name string, maxSeats int) (*Carpool, error) {
	existing, err := s.GetCarpoolByID(carpoolID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, ErrNotFound
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = existing.Name
	}
	if len([]rune(name)) > 40 {
		return nil, errors.New("车队名称不能超过 40 个字符")
	}
	if maxSeats < 0 {
		maxSeats = 0
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE carpools SET name=?, max_seats=?, updated_at=? WHERE id=?`, name, maxSeats, now, carpoolID); err != nil {
		return nil, err
	}
	return s.GetCarpoolByID(carpoolID)
}

// ListPublicSeatsByCarpool 返回输码验证页展示的最小座位列表（仅昵称、脱敏邮箱和角色，绝不泄露完整邮箱）。
func (s *ServerStore) ListPublicSeatsByCarpool(carpoolID int64) ([]PublicSeat, error) {
	rows, err := s.db.Query(`
		SELECT name, email, role FROM members
		WHERE carpool_id=? AND enabled=1
		ORDER BY CASE WHEN role='captain' THEN 0 ELSE 1 END, id ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seats := make([]PublicSeat, 0)
	for rows.Next() {
		var seat PublicSeat
		var email string
		if err := rows.Scan(&seat.Name, &email, &seat.Role); err != nil {
			return nil, err
		}
		if strings.TrimSpace(email) != "" {
			seat.EmailMask = scanner.MaskEmail(email)
		}
		seats = append(seats, seat)
	}
	return seats, rows.Err()
}

const activeDeviceCountWindow = 7 * 24 * time.Hour

const activeDeviceCountSubquery = `
	(SELECT COUNT(DISTINCT COALESCE(NULLIF(mt.device_id, ''), 'tok:' || mt.id))
	 FROM member_tokens mt
	 WHERE mt.member_id = m.id
	   AND mt.last_used_at != ''
	   AND mt.last_used_at >= ?
	   AND (
	     mt.account_match = 1
	     OR (mt.last_usage_at != '' AND mt.last_usage_at >= ?)
	     OR (mt.account_match = -1 AND mt.last_used_at >= ?)
	   )
	) AS dev_cnt,
	(SELECT COUNT(1) FROM member_tokens mt_all WHERE mt_all.member_id = m.id) AS total_tok_cnt`

func resolveEffectiveDeviceCount(devCnt, totalTokCnt int, m *Member, cutoff7d string) int {
	if devCnt == 0 && totalTokCnt == 0 && m.Enabled &&
		strings.TrimSpace(m.DeviceTokenHash) != "" &&
		m.LastHeartbeatAt != "" && m.LastHeartbeatAt >= cutoff7d {
		return 1
	}
	return devCnt
}

// ListMembersByCarpool 返回指定车队内的全部成员（附带近 7 天活跃有效且按 device_id 去重后的设备数）。
func (s *ServerStore) ListMembersByCarpool(carpoolID int64) ([]Member, error) {
	return s.ListMembersByCarpoolAt(carpoolID, s.nowUTC())
}

// ListMembersByCarpoolAt 按指定参考时间返回指定车队内的全部成员与活跃去重设备数。
func (s *ServerStore) ListMembersByCarpoolAt(carpoolID int64, nowUTC time.Time) ([]Member, error) {
	if nowUTC.IsZero() {
		nowUTC = s.nowUTC()
	} else {
		nowUTC = nowUTC.UTC()
	}
	cutoff7d := nowUTC.Add(-activeDeviceCountWindow).Format(time.RFC3339)

	rows, err := s.db.Query(`
		SELECT m.id, m.carpool_id, m.email, m.name, m.role, m.share_weight, m.device_token_hash, m.device_token_prefix,
		       `+activeDeviceCountSubquery+`,
		       m.enabled, m.last_heartbeat_at, m.agent_version, m.agent_os,
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at,m.note,m.tg_user_id,m.share_gemini_pct,m.share_3p_pct,m.tg_notify_alerts,m.tg_notify_digest,m.tg_notify_pool_low,m.tg_muted_until
		FROM members m
		WHERE m.carpool_id=?
		ORDER BY CASE WHEN m.role='captain' THEN 0 ELSE 1 END, m.id ASC
	`, cutoff7d, cutoff7d, cutoff7d, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	members := make([]Member, 0)
	for rows.Next() {
		var m Member
		var enabled int
		var devCnt int
		var totalTokCnt int
		if err := rows.Scan(
			&m.ID, &m.CarpoolID, &m.Email, &m.Name, &m.Role, &m.ShareWeight, &m.DeviceTokenHash, &m.DeviceTokenPrefix,
			&devCnt, &totalTokCnt, &enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
			&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt, &m.Note, &m.TGUserID, &m.ShareGeminiPct, &m.Share3PPct, &m.TGNotifyAlerts, &m.TGNotifyDigest, &m.TGNotifyPoolLow, &m.TGMutedUntil,
		); err != nil {
			return nil, err
		}
		m.Enabled = enabled == 1
		m.DeviceCount = resolveEffectiveDeviceCount(devCnt, totalTokCnt, &m, cutoff7d)
		members = append(members, m)
	}
	return members, rows.Err()
}

// GetMemberByDeviceToken 根据设备 Token（agy_dev_...）的 SHA-256 哈希与恒定时间比对查找已启用成员及命中的 tokenID。
// 同时支持多设备表 member_tokens（命中时更新 last_used_at 并返回 tokenID）与原有单设备字段 members.device_token_hash（回退时 tokenID=0）。
func (s *ServerStore) GetMemberByDeviceToken(plainToken string) (*Member, int64, error) {
	return s.GetMemberByDeviceTokenAt(plainToken, s.nowUTC())
}

// GetMemberByDeviceTokenAt 按指定参考时间根据设备 Token 查找已启用成员及命中的 tokenID。
func (s *ServerStore) GetMemberByDeviceTokenAt(plainToken string, nowUTC time.Time) (*Member, int64, error) {
	plainToken = strings.TrimSpace(plainToken)
	if plainToken == "" {
		return nil, 0, nil
	}
	if nowUTC.IsZero() {
		nowUTC = s.nowUTC()
	} else {
		nowUTC = nowUTC.UTC()
	}
	nowStr := nowUTC.Format(time.RFC3339)
	cutoff7d := nowUTC.Add(-activeDeviceCountWindow).Format(time.RFC3339)
	wantHash := HashSecret(plainToken)

	// 1. 优先查询多设备凭据表 member_tokens，命中且成员启用即更新 last_used_at，再按最新活跃态统计设备数。
	var tokenID int64
	var tokenHash string
	var m Member
	var enabled int
	err := s.db.QueryRow(`
		SELECT mt.id, mt.token_hash,
		       m.id, m.carpool_id, m.email, m.name, m.role, m.share_weight, m.device_token_hash, m.device_token_prefix,
		       m.enabled, m.last_heartbeat_at, m.agent_version, m.agent_os,
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at,m.note,m.tg_user_id,m.share_gemini_pct,m.share_3p_pct,m.tg_notify_alerts,m.tg_notify_digest,m.tg_notify_pool_low,m.tg_muted_until
		FROM member_tokens mt
		JOIN members m ON m.id = mt.member_id AND m.carpool_id = mt.carpool_id
		WHERE mt.token_hash = ?
	`, wantHash).Scan(
		&tokenID, &tokenHash,
		&m.ID, &m.CarpoolID, &m.Email, &m.Name, &m.Role, &m.ShareWeight, &m.DeviceTokenHash, &m.DeviceTokenPrefix,
		&enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
		&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt, &m.Note, &m.TGUserID, &m.ShareGeminiPct, &m.Share3PPct, &m.TGNotifyAlerts, &m.TGNotifyDigest, &m.TGNotifyPoolLow, &m.TGMutedUntil,
	)
	if err == nil {
		if !ConstantTimeHashEqual(wantHash, tokenHash) {
			return nil, 0, nil
		}
		m.Enabled = enabled == 1
		if !m.Enabled {
			return nil, 0, nil
		}
		_, _ = s.db.Exec(`UPDATE member_tokens SET last_used_at=? WHERE id=?`, nowStr, tokenID)
		var devCnt, totalTokCnt int
		_ = s.db.QueryRow(`
			SELECT
				(SELECT COUNT(DISTINCT COALESCE(NULLIF(mt.device_id, ''), 'tok:' || mt.id))
				 FROM member_tokens mt
				 WHERE mt.member_id = ?
				   AND mt.last_used_at != ''
				   AND mt.last_used_at >= ?
				   AND (
				     mt.account_match = 1
				     OR (mt.last_usage_at != '' AND mt.last_usage_at >= ?)
				     OR (mt.account_match = -1 AND mt.last_used_at >= ?)
				   )
				),
				(SELECT COUNT(1) FROM member_tokens mt_all WHERE mt_all.member_id = ?)
		`, m.ID, cutoff7d, cutoff7d, cutoff7d, m.ID).Scan(&devCnt, &totalTokCnt)
		m.DeviceCount = resolveEffectiveDeviceCount(devCnt, totalTokCnt, &m, cutoff7d)
		return &m, tokenID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, err
	}

	// 2. 向下兼容原有单设备字段 members.device_token_hash（无损兼容既有 SQLite 数据库中的老成员，tokenID=0）。
	legacyMember, err := s.scanSingleMemberAt(nowUTC, `
		SELECT m.id, m.carpool_id, m.email, m.name, m.role, m.share_weight, m.device_token_hash, m.device_token_prefix,
		       `+activeDeviceCountSubquery+`,
		       m.enabled, m.last_heartbeat_at, m.agent_version, m.agent_os,
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at,m.note,m.tg_user_id,m.share_gemini_pct,m.share_3p_pct,m.tg_notify_alerts,m.tg_notify_digest,m.tg_notify_pool_low,m.tg_muted_until
		FROM members m WHERE m.device_token_hash = ?
	`, wantHash)
	if err != nil || legacyMember == nil {
		return nil, 0, err
	}
	if !ConstantTimeHashEqual(wantHash, legacyMember.DeviceTokenHash) || !legacyMember.Enabled {
		return nil, 0, nil
	}
	return legacyMember, 0, nil
}

// FindMemberByToken 为 GetMemberByDeviceToken 的语义别名（忽略 tokenID）。
func (s *ServerStore) FindMemberByToken(plainToken string) (*Member, error) {
	m, _, err := s.GetMemberByDeviceToken(plainToken)
	return m, err
}

// ListMemberTokens 列出指定成员名下的多设备凭据记录（仅脱敏前缀、匿名指纹与活跃时间，不含明文）。
func (s *ServerStore) ListMemberTokens(carpoolID, memberID int64) ([]MemberToken, error) {
	rows, err := s.db.Query(`
		SELECT id, member_id, carpool_id, token_hash, token_prefix, label,
		       device_id, account_match, last_usage_at, agent_os, client_type,agent_version,created_at, last_used_at
		FROM member_tokens
		WHERE carpool_id=? AND member_id=?
		ORDER BY id ASC
	`, carpoolID, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]MemberToken, 0)
	for rows.Next() {
		var mt MemberToken
		if err := rows.Scan(
			&mt.ID, &mt.MemberID, &mt.CarpoolID, &mt.TokenHash, &mt.TokenPrefix,
			&mt.Label, &mt.DeviceID, &mt.AccountMatch, &mt.LastUsageAt, &mt.AgentOS, &mt.ClientType, &mt.AgentVersion,
			&mt.CreatedAt, &mt.LastUsedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, mt)
	}
	return list, rows.Err()
}

// GetMemberByID 按 ID 查找成员（供会话恢复使用）。
func (s *ServerStore) GetMemberByID(id int64) (*Member, error) {
	return s.scanSingleMemberAt(s.nowUTC(), `
		SELECT m.id, m.carpool_id, m.email, m.name, m.role, m.share_weight, m.device_token_hash, m.device_token_prefix,
		       `+activeDeviceCountSubquery+`,
		       m.enabled, m.last_heartbeat_at, m.agent_version, m.agent_os,
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at,m.note,m.tg_user_id,m.share_gemini_pct,m.share_3p_pct,m.tg_notify_alerts,m.tg_notify_digest,m.tg_notify_pool_low,m.tg_muted_until
		FROM members m WHERE m.id = ?
	`, id)
}

// GetMemberByIDInCarpool 严格按 carpool_id + member_id 查询成员，防止跨车越权。
func (s *ServerStore) GetMemberByIDInCarpool(carpoolID, memberID int64) (*Member, error) {
	return s.scanSingleMemberAt(s.nowUTC(), `
		SELECT m.id, m.carpool_id, m.email, m.name, m.role, m.share_weight, m.device_token_hash, m.device_token_prefix,
		       `+activeDeviceCountSubquery+`,
		       m.enabled, m.last_heartbeat_at, m.agent_version, m.agent_os,
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at,m.note,m.tg_user_id,m.share_gemini_pct,m.share_3p_pct,m.tg_notify_alerts,m.tg_notify_digest,m.tg_notify_pool_low,m.tg_muted_until
		FROM members m WHERE m.carpool_id = ? AND m.id = ?
	`, carpoolID, memberID)
}

func (s *ServerStore) scanSingleMemberAt(nowUTC time.Time, query string, args ...any) (*Member, error) {
	if nowUTC.IsZero() {
		nowUTC = s.nowUTC()
	} else {
		nowUTC = nowUTC.UTC()
	}
	cutoff7d := nowUTC.Add(-activeDeviceCountWindow).Format(time.RFC3339)
	fullArgs := make([]any, 0, 3+len(args))
	fullArgs = append(fullArgs, cutoff7d, cutoff7d, cutoff7d)
	fullArgs = append(fullArgs, args...)

	var m Member
	var enabled int
	var devCnt int
	var totalTokCnt int
	err := s.db.QueryRow(query, fullArgs...).Scan(
		&m.ID, &m.CarpoolID, &m.Email, &m.Name, &m.Role, &m.ShareWeight, &m.DeviceTokenHash, &m.DeviceTokenPrefix,
		&devCnt, &totalTokCnt, &enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
		&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt, &m.Note, &m.TGUserID, &m.ShareGeminiPct, &m.Share3PPct, &m.TGNotifyAlerts, &m.TGNotifyDigest, &m.TGNotifyPoolLow, &m.TGMutedUntil,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.Enabled = enabled == 1
	m.DeviceCount = resolveEffectiveDeviceCount(devCnt, totalTokCnt, &m, cutoff7d)
	return &m, nil
}

// JoinCarpool 使用邮箱上车或绑定新设备（昵称默认取邮箱 @ 前缀）。
func (s *ServerStore) JoinCarpool(carpoolID int64, email string) (*Member, string, error) {
	m, tok, _, err := s.JoinCarpoolByEmail(carpoolID, email, "", "")
	return m, tok, err
}

// JoinCarpoolByEmail 以 (carpool_id, email) 作为成员唯一标识执行上车或同邮箱多设备认领：
// - 车队已手动锁车（locked=true）时一律返回 ErrCarpoolLockedOrFull（403）；
// - 邮箱尚不存在时创建新成员（首位自动为 captain，name 可选，默认取邮箱 @ 前缀），并签发独立 device_token；
// - 邮箱已存在且启用时复用同一成员并向 member_tokens 追加签发独立新设备 Token，绝不踢掉已有设备；
// - 邮箱对应成员已被禁用时返回 ErrMemberDisabled（403）。
func (s *ServerStore) JoinCarpoolByEmail(carpoolID int64, rawEmail, rawNickname, label string, deviceIDs ...string) (*Member, string, bool, error) {
	var id string
	if len(deviceIDs) > 0 {
		id = deviceIDs[0]
	}
	return s.JoinWithDevice(carpoolID, rawEmail, rawNickname, label, id, "go", "", "")
}
func (s *ServerStore) JoinWithDevice(carpoolID int64, rawEmail, rawNickname, label, idRaw, clientType, agentOS, agentVersion string) (*Member, string, bool, error) {
	deviceID := NormalizeDeviceID(idRaw)
	email := scanner.NormalizeEmail(rawEmail)
	if !scanner.IsValidEmail(email) {
		return nil, "", false, ErrInvalidEmail
	}
	nickname := strings.TrimSpace(rawNickname)
	if len([]rune(nickname)) > 32 {
		return nil, "", false, errors.New("昵称长度不能超过 32 个字符")
	}
	label = strings.TrimSpace(label)
	if len([]rune(label)) > 32 {
		label = string([]rune(label)[:32])
	}
	plainToken, tokenHash, displayPrefix, err := GenerateSecretToken("agy_dev_")
	if err != nil {
		return nil, "", false, err
	}
	now := s.nowUTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, "", false, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	var locked int
	if err = tx.QueryRow(`SELECT locked FROM carpools WHERE id=?`, carpoolID).Scan(&locked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
			return nil, "", false, err
		}
		return nil, "", false, err
	}

	// 1. 优先校验手动锁车：locked=true 时统一拦截新加入与同邮箱新设备绑定（403）。
	if locked == 1 {
		err = ErrCarpoolLockedOrFull
		return nil, "", false, err
	}

	// 2. 在同车队内按归一化邮箱查找已有成员。
	var existingID int64
	var existingName string
	var existingEnabled int
	err = tx.QueryRow(`
		SELECT id, name, enabled FROM members
		WHERE carpool_id=? AND LOWER(TRIM(email))=?
		LIMIT 1
	`, carpoolID, email).Scan(&existingID, &existingName, &existingEnabled)
	if err == nil {
		if existingEnabled != 1 {
			err = ErrMemberDisabled
			return nil, "", false, err
		}
		// 若已有成员尚未设置昵称且本次传入了昵称，补填默认显示昵称；已有昵称则保留不误覆盖。
		if strings.TrimSpace(existingName) == "" && nickname != "" {
			_, _ = tx.Exec(`UPDATE members SET name=? WHERE carpool_id=? AND id=?`, nickname, carpoolID, existingID)
		}
		if _, err = tx.Exec(`
			INSERT INTO member_tokens(member_id, carpool_id, token_hash, token_prefix, label, device_id,client_type,agent_os,agent_version, created_at, last_used_at)
			VALUES(?, ?, ?, ?, ?, ?, ?,?,?,?, '')
		`, existingID, carpoolID, tokenHash, displayPrefix, label, deviceID, NormalizeClientType(clientType), NormalizeAgentOS(agentOS), strings.TrimSpace(agentVersion), now); err != nil {
			return nil, "", false, err
		}
		if err = tx.Commit(); err != nil {
			return nil, "", false, err
		}
		m, getErr := s.GetMemberByIDInCarpool(carpoolID, existingID)
		return m, plainToken, false, getErr
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, err
	}
	err = nil

	// 3. 新邮箱成员：未填昵称时默认取邮箱 @ 前缀，车队尚无车主时首位自动成为 captain。
	if nickname == "" {
		nickname = scanner.DefaultNicknameFromEmail(email)
	}
	var captainCount int
	if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND role='captain' AND enabled=1`, carpoolID).Scan(&captainCount); err != nil {
		return nil, "", false, err
	}
	role := RoleMember
	if captainCount == 0 {
		role = RoleCaptain
	}

	res, insertErr := tx.Exec(`
		INSERT INTO members(carpool_id, email, name, role, share_weight, device_token_hash, device_token_prefix, enabled, created_at)
		VALUES(?, ?, ?, ?, 1.0, ?, ?, 1, ?)
	`, carpoolID, email, nickname, role, tokenHash, displayPrefix, now)
	if insertErr != nil && strings.Contains(strings.ToLower(insertErr.Error()), "unique") && strings.Contains(strings.ToLower(insertErr.Error()), "name") {
		// 兼容旧版数据库遗留的 UNIQUE(carpool_id, name) 约束：同名不同邮箱自动追加短后缀避免阻塞注册。
		disamb := nickname
		if at := strings.IndexByte(email, '@'); at >= 0 && at+1 < len(email) {
			dom := email[at+1:]
			if dot := strings.IndexByte(dom, '.'); dot > 0 {
				dom = dom[:dot]
			}
			cand := nickname + " (" + dom + ")"
			if len([]rune(cand)) <= 32 {
				disamb = cand
			}
		}
		res, insertErr = tx.Exec(`
			INSERT INTO members(carpool_id, email, name, role, share_weight, device_token_hash, device_token_prefix, enabled, created_at)
			VALUES(?, ?, ?, ?, 1.0, ?, ?, 1, ?)
		`, carpoolID, email, disamb, role, tokenHash, displayPrefix, now)
	}
	if insertErr != nil {
		err = insertErr
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			err = ErrEmailTaken
		}
		return nil, "", false, err
	}
	id, _ := res.LastInsertId()
	if _, err = tx.Exec(`
		INSERT INTO member_tokens(member_id, carpool_id, token_hash, token_prefix, label, device_id,client_type,agent_os,agent_version, created_at, last_used_at)
		VALUES(?, ?, ?, ?, ?, ?, ?,?,?,?, '')
	`, id, carpoolID, tokenHash, displayPrefix, label, deviceID, NormalizeClientType(clientType), NormalizeAgentOS(agentOS), strings.TrimSpace(agentVersion), now); err != nil {
		return nil, "", false, err
	}
	if err = tx.Commit(); err != nil {
		return nil, "", false, err
	}
	m, getErr := s.GetMemberByIDInCarpool(carpoolID, id)
	return m, plainToken, true, getErr
}

// UpdateMemberNickname 允许成员修改自己的显示昵称备注（不影响邮箱身份、多设备绑定与历史额度）。
func (s *ServerStore) UpdateMemberNickname(carpoolID, memberID int64, nickname string) (*Member, error) {
	nickname = strings.TrimSpace(nickname)
	if nickname == "" {
		return nil, errors.New("昵称备注不能为空")
	}
	if len([]rune(nickname)) > 32 {
		return nil, errors.New("昵称长度不能超过 32 个字符")
	}
	res, err := s.db.Exec(
		`UPDATE members SET name=? WHERE carpool_id=? AND id=?`,
		nickname, carpoolID, memberID,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, fmt.Errorf("昵称 %q 已被同车其他成员使用", nickname)
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetMemberByIDInCarpool(carpoolID, memberID)
}

// CreateMemberInCarpool 由站长或车主在车队管理后台直接新增成员并返回一次性 device_token。
func (s *ServerStore) CreateMemberInCarpool(carpoolID int64, name, role string, shareWeight float64) (*Member, string, error) {
	return s.CreateMemberInCarpoolWithEmail(carpoolID, "", name, role, shareWeight)
}

// CreateMemberInCarpoolWithEmail 由站长或车主在车队管理后台新增带邮箱的成员并返回一次性 device_token。
func (s *ServerStore) CreateMemberInCarpoolWithEmail(carpoolID int64, rawEmail, name, role string, shareWeight float64) (*Member, string, error) {
	return s.CreateMemberWithDetails(carpoolID, rawEmail, name, role, shareWeight, MemberDetails{})
}
func (s *ServerStore) CreateMemberWithDetails(carpoolID int64, rawEmail, name, role string, shareWeight float64, details MemberDetails) (*Member, string, error) {
	email := scanner.NormalizeEmail(rawEmail)
	if email != "" && !scanner.IsValidEmail(email) {
		return nil, "", ErrInvalidEmail
	}
	name = strings.TrimSpace(name)
	if name == "" && email != "" {
		name = scanner.DefaultNicknameFromEmail(email)
	}
	if name == "" {
		return nil, "", errors.New("请填写成员邮箱或昵称")
	}
	if len([]rune(name)) > 32 {
		return nil, "", errors.New("昵称长度不能超过 32 个字符")
	}
	if role != RoleCaptain {
		role = RoleMember
	}
	if shareWeight <= 0 {
		shareWeight = 1.0
	}

	plain, hash, displayPrefix, err := GenerateSecretToken("agy_dev_")
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	var existingID int64
	if err = tx.QueryRow(`SELECT id FROM carpools WHERE id=?`, carpoolID).Scan(&existingID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
			return nil, "", err
		}
		return nil, "", err
	}
	if email != "" {
		var dupEmail int
		if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND LOWER(TRIM(email))=?`, carpoolID, email).Scan(&dupEmail); err != nil {
			return nil, "", err
		}
		if dupEmail > 0 {
			err = ErrEmailTaken
			return nil, "", err
		}
	}

	res, err := tx.Exec(`
		INSERT INTO members(carpool_id, email, name, role, share_weight, device_token_hash, device_token_prefix, enabled, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, 1, ?)
	`, carpoolID, email, name, role, shareWeight, hash, displayPrefix, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			if strings.Contains(strings.ToLower(err.Error()), "email") {
				err = ErrEmailTaken
			} else {
				err = ErrNicknameTaken
			}
		}
		return nil, "", err
	}
	id, _ := res.LastInsertId()
	if _, err = tx.Exec(`
		INSERT INTO member_tokens(member_id, carpool_id, token_hash, token_prefix, label, created_at, last_used_at)
		VALUES(?, ?, ?, ?, 'admin', ?, '')
	`, id, carpoolID, hash, displayPrefix, now); err != nil {
		return nil, "", err
	}
	if err = details.save(tx, carpoolID, id); err != nil {
		return nil, "", err
	}
	if err = tx.Commit(); err != nil {
		return nil, "", err
	}
	m, err := s.GetMemberByIDInCarpool(carpoolID, id)
	return m, plain, err
}

// UpdateMemberInCarpool 修改车队内成员信息（兼容仅改昵称/权重/状态，或补填/修改邮箱；严格校验 carpool_id 归属）。
// 禁用成员时同步清空 member_tokens 并轮换 members.device_token_hash，确保该成员所有设备立刻失效。
func (s *ServerStore) UpdateMemberInCarpool(carpoolID, memberID int64, email, name string, shareWeight float64, enabled bool, role string) (*Member, error) {
	return s.UpdateMemberWithDetails(carpoolID, memberID, email, name, shareWeight, &enabled, role, MemberDetails{})
}
func (s *ServerStore) UpdateMemberWithDetails(carpoolID, memberID int64, email, name string, shareWeight float64, enable *bool, role string, details MemberDetails) (*Member, error) {
	existing, err := s.GetMemberByIDInCarpool(carpoolID, memberID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, ErrNotFound
	}
	nextEmail := existing.Email
	if strings.TrimSpace(email) != "" {
		normEmail := scanner.NormalizeEmail(email)
		if !scanner.IsValidEmail(normEmail) {
			return nil, ErrInvalidEmail
		}
		nextEmail = normEmail
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = existing.Name
	}
	if len([]rune(name)) > 32 {
		return nil, errors.New("昵称长度不能超过 32 个字符")
	}
	if shareWeight <= 0 {
		shareWeight = existing.ShareWeight
	}
	if role != RoleCaptain && role != RoleMember {
		role = existing.Role
	}

	enabled := existing.Enabled
	if enable != nil {
		enabled = *enable
	}
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if nextEmail != "" {
		var dup int
		if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND LOWER(TRIM(email))=? AND id!=?`, carpoolID, nextEmail, memberID).Scan(&dup); err != nil {
			return nil, err
		}
		if dup > 0 {
			err = ErrEmailTaken
			return nil, err
		}
	}

	if !enabled {
		_, rotatedHash, rotatedPrefix, genErr := GenerateSecretToken("agy_dev_")
		if genErr != nil {
			err = genErr
			return nil, err
		}
		if _, err = tx.Exec(
			`UPDATE members SET email=?, name=?, role=?, share_weight=?, enabled=?, device_token_hash=?, device_token_prefix=? WHERE carpool_id=? AND id=?`,
			nextEmail, name, role, shareWeight, enabledInt, rotatedHash, rotatedPrefix, carpoolID, memberID,
		); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique") {
				err = fmt.Errorf("邮箱或昵称已被占用")
				return nil, err
			}
			return nil, err
		}
		if _, err = tx.Exec(`DELETE FROM member_tokens WHERE member_id=?`, memberID); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(`DELETE FROM sessions WHERE member_id=?`, memberID); err != nil {
			return nil, err
		}
	} else {
		if _, err = tx.Exec(
			`UPDATE members SET email=?, name=?, role=?, share_weight=?, enabled=? WHERE carpool_id=? AND id=?`,
			nextEmail, name, role, shareWeight, enabledInt, carpoolID, memberID,
		); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique") {
				err = fmt.Errorf("邮箱或昵称已被占用")
				return nil, err
			}
			return nil, err
		}
	}

	if err = details.save(tx, carpoolID, memberID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetMemberByIDInCarpool(carpoolID, memberID)
}

// DeleteMemberInCarpool 删除车队内指定成员并清空其全部设备 Token 与会话（严格校验 carpool_id）。
func (s *ServerStore) DeleteMemberInCarpool(carpoolID, memberID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.Exec(`DELETE FROM member_tokens WHERE carpool_id=? AND member_id=?`, carpoolID, memberID); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM members WHERE carpool_id=? AND id=?`, carpoolID, memberID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		err = ErrNotFound
		return err
	}
	if _, err = tx.Exec(`DELETE FROM sessions WHERE member_id=?`, memberID); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetMemberDeviceTokenInCarpool 吊销并重置车队内指定成员的全部设备 Token（清空 member_tokens 并轮换 members.device_token_hash），
// 同步作废旧会话，返回一次性明文新 Token。
func (s *ServerStore) ResetMemberDeviceTokenInCarpool(carpoolID, memberID int64) (*Member, string, error) {
	existing, err := s.GetMemberByIDInCarpool(carpoolID, memberID)
	if err != nil {
		return nil, "", err
	}
	if existing == nil {
		return nil, "", ErrNotFound
	}
	plain, hash, displayPrefix, err := GenerateSecretToken("agy_dev_")
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.Exec(`DELETE FROM member_tokens WHERE member_id=?`, memberID); err != nil {
		return nil, "", err
	}
	if _, err = tx.Exec(
		`UPDATE members SET device_token_hash=?, device_token_prefix=? WHERE carpool_id=? AND id=?`,
		hash, displayPrefix, carpoolID, memberID,
	); err != nil {
		return nil, "", err
	}
	if _, err = tx.Exec(`
		INSERT INTO member_tokens(member_id, carpool_id, token_hash, token_prefix, label, created_at, last_used_at)
		VALUES(?, ?, ?, ?, 'reset', ?, '')
	`, memberID, carpoolID, hash, displayPrefix, now); err != nil {
		return nil, "", err
	}
	if _, err = tx.Exec(`DELETE FROM sessions WHERE member_id=?`, memberID); err != nil {
		return nil, "", err
	}
	if err = tx.Commit(); err != nil {
		return nil, "", err
	}
	updated, err := s.GetMemberByIDInCarpool(carpoolID, memberID)
	return updated, plain, err
}

// UpdateHeartbeatWithAccountStatus 更新成员心跳及脱敏后的账号匹配状态（仅在 matched 状态存脱敏掩码，绝不存非目标邮箱）。
func (s *ServerStore) UpdateHeartbeatWithAccountStatus(carpoolID, memberID int64, agentVersion, agentOS, matchStatus, matchedAccountMask string, filteredCount int) error {
	return s.RecordTokenHeartbeat(carpoolID, memberID, 0, "", agentVersion, agentOS, matchStatus, matchedAccountMask, nil, false, filteredCount, s.nowUTC())
}

// RecordTokenHeartbeat 记录单条设备 Token 的心跳与状态回填，并按防同步副机污染规则更新成员级状态。
// 当当前设备为未匹配目标反重力账号且本次无用量上报的副机（detectedAccountMatch=false 且 hasUsage=false），
// 且该成员在最近 10 分钟内已有其他 account_match=1 的活跃主设备时，仅更新当前 token 行，绝不覆盖成员级已匹配状态与主设备系统信息。
func (s *ServerStore) RecordTokenHeartbeat(
	carpoolID, memberID, tokenID int64,
	rawDeviceID, agentVersion, agentOS, matchStatus, matchedAccountMask string,
	detectedAccountMatch *bool,
	hasUsage bool,
	filteredCount int,
	nowUTC time.Time,
) error {
	if nowUTC.IsZero() {
		nowUTC = s.nowUTC()
	} else {
		nowUTC = nowUTC.UTC()
	}
	nowStr := nowUTC.Format(time.RFC3339)
	normDeviceID := NormalizeDeviceID(rawDeviceID)
	normOS := NormalizeAgentOS(agentOS)
	if filteredCount < 0 {
		filteredCount = 0
	}
	if matchStatus != "matched" {
		matchedAccountMask = ""
	}

	// 1. 精准更新当前命中的 member_tokens 记录（含老客户端升级后的 device_id 回填）。
	if tokenID > 0 {
		setClauses := []string{"last_used_at=?"}
		args := []any{nowStr}
		if normDeviceID != "" {
			setClauses = append(setClauses, "device_id=?")
			args = append(args, normDeviceID)
		}
		if detectedAccountMatch != nil {
			am := 0
			if *detectedAccountMatch {
				am = 1
			}
			setClauses = append(setClauses, "account_match=?")
			args = append(args, am)
		}
		if hasUsage {
			setClauses = append(setClauses, "last_usage_at=?")
			args = append(args, nowStr)
		}
		if normOS != "" {
			setClauses = append(setClauses, "agent_os=?")
			args = append(args, normOS)
		}
		if version := strings.TrimSpace(agentVersion); version != "" {
			setClauses = append(setClauses, "agent_version=?")
			args = append(args, version)
		}
		args = append(args, tokenID, carpoolID, memberID)
		if _, err := s.db.Exec(
			`UPDATE member_tokens SET `+strings.Join(setClauses, ", ")+` WHERE id=? AND carpool_id=? AND member_id=?`,
			args...,
		); err != nil {
			return err
		}
	}

	// 2. 防同步副机污染成员级状态：未登录目标反重力账号且无有效流水的副机，在近 10 分钟内存在其他已匹配主设备时，不覆盖 members 级状态。
	isUnmatchedSecondary := detectedAccountMatch != nil && !*detectedAccountMatch && !hasUsage && matchStatus != "paused"
	if isUnmatchedSecondary {
		cutoff10m := nowUTC.Add(-10 * time.Minute).Format(time.RFC3339)
		var matchedPeers int
		err := s.db.QueryRow(`
			SELECT COUNT(1)
			FROM member_tokens
			WHERE carpool_id=? AND member_id=?
			  AND id != ?
			  AND account_match = 1
			  AND last_used_at != ''
			  AND last_used_at >= ?
		`, carpoolID, memberID, tokenID, cutoff10m).Scan(&matchedPeers)
		if err == nil && matchedPeers > 0 {
			return nil
		}
	}

	_, err := s.db.Exec(`
		UPDATE members
		SET last_heartbeat_at=?, agent_version=?, agent_os=?,
		    account_match_status=?, detected_account_mask=?, filtered_count=?
		WHERE carpool_id=? AND id=?
	`, nowStr, strings.TrimSpace(agentVersion), normOS,
		strings.TrimSpace(matchStatus), strings.TrimSpace(matchedAccountMask), filteredCount, carpoolID, memberID)
	return err
}

// CreateSession 签发浏览器 HttpOnly 会话，返回明文 Cookie 值。
func (s *ServerStore) CreateSession(sessionType string, carpoolID, memberID int64, ttl time.Duration) (string, time.Time, error) {
	plain, hash, _, err := GenerateSecretToken("agy_sess_")
	if err != nil {
		return "", time.Time{}, err
	}
	now := time.Now().UTC()
	exp := now.Add(ttl)
	if _, err := s.db.Exec(
		`INSERT INTO sessions(token_hash, session_type, carpool_id, member_id, expires_at, created_at) VALUES(?, ?, ?, ?, ?, ?)`,
		hash, sessionType, carpoolID, memberID, exp.Format(time.RFC3339), now.Format(time.RFC3339),
	); err != nil {
		return "", time.Time{}, err
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, now.Format(time.RFC3339))
	return plain, exp, nil
}

// GetSession 校验 Cookie 会话并返回有效会话记录。
func (s *ServerStore) GetSession(plainSession string) (*Session, error) {
	if strings.TrimSpace(plainSession) == "" {
		return nil, nil
	}
	wantHash := HashSecret(plainSession)
	now := time.Now().UTC().Format(time.RFC3339)
	var sess Session
	err := s.db.QueryRow(`
		SELECT token_hash, session_type, carpool_id, member_id, expires_at, created_at
		FROM sessions WHERE token_hash=? AND expires_at > ?
	`, wantHash, now).Scan(
		&sess.TokenHash, &sess.SessionType, &sess.CarpoolID, &sess.MemberID, &sess.ExpiresAt, &sess.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !ConstantTimeHashEqual(wantHash, sess.TokenHash) {
		return nil, nil
	}
	return &sess, nil
}

// UpdateSessionCarpool 切换站长会话当前查看的车队 ID。
func (s *ServerStore) UpdateSessionCarpool(plainSession string, carpoolID int64) error {
	if strings.TrimSpace(plainSession) == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE sessions SET carpool_id=? WHERE token_hash=?`, carpoolID, HashSecret(plainSession))
	return err
}

// UpdateSessionIdentity 在当前车队内切换普通拼车码会话绑定的成员身份（memberID=0 表示仅查看全队）。
func (s *ServerStore) UpdateSessionIdentity(plainSession string, carpoolID, memberID int64) error {
	if strings.TrimSpace(plainSession) == "" {
		return ErrNotFound
	}
	sessType := SessionTypeViewer
	if memberID > 0 {
		sessType = SessionTypeMember
	} else {
		memberID = 0
	}
	res, err := s.db.Exec(
		`UPDATE sessions SET session_type=?, member_id=? WHERE token_hash=? AND carpool_id=? AND session_type != ?`,
		sessType, memberID, HashSecret(plainSession), carpoolID, SessionTypeOwner,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteSession 注销指定会话。
func (s *ServerStore) DeleteSession(plainSession string) error {
	if strings.TrimSpace(plainSession) == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, HashSecret(plainSession))
	return err
}

// IngestUsageEvents 幂等批量写入成员模型调用记录（严格隔离在 carpool_id 内）。
func (s *ServerStore) IngestUsageEvents(carpoolID, memberID int64, records []scanner.UsageRecord) (inserted int, err error) {
	if len(records) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	stmt, err := tx.Prepare(`
		INSERT OR IGNORE INTO usage_events(
			carpool_id, member_id, session_hash, step_index, created_at, model,
			input_tokens, cache_read_tokens, output_tokens, ingested_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	for _, r := range records {
		if strings.TrimSpace(r.SessionHash) == "" || strings.TrimSpace(r.Model) == "" {
			continue
		}
		res, execErr := stmt.Exec(
			carpoolID, memberID, r.SessionHash, r.StepIndex, r.CreatedAt, r.Model,
			r.InputTokens, r.CacheReadTokens, r.OutputTokens, now,
		)
		if execErr != nil {
			err = execErr
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}

	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return inserted, nil
}

// QueryUsageEventsSince 查询指定车队在时间段内的全部调用事件。
func (s *ServerStore) QueryUsageEventsSince(carpoolID int64, startUTC, endUTC time.Time) ([]UsageEventRow, error) {
	rows, err := s.db.Query(`
		SELECT id, carpool_id, member_id, session_hash, step_index, created_at, model, input_tokens, cache_read_tokens, output_tokens
		FROM usage_events
		WHERE carpool_id = ? AND created_at >= ? AND created_at <= ?
		ORDER BY created_at ASC
	`, carpoolID, startUTC.UTC().Format(time.RFC3339), endUTC.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]UsageEventRow, 0)
	for rows.Next() {
		var r UsageEventRow
		if err := rows.Scan(
			&r.ID, &r.CarpoolID, &r.MemberID, &r.SessionHash, &r.StepIndex, &r.CreatedAt,
			&r.Model, &r.InputTokens, &r.CacheReadTokens, &r.OutputTokens,
		); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// ListPricing 返回指定车队的模型单价表。
func (s *ServerStore) ListPricing(carpoolID int64) ([]pricing.ModelPrice, error) {
	return s.ListPricingContext(context.Background(), carpoolID)
}

// UpsertPricing 新增或更新指定车队的模型单价配置。
func (s *ServerStore) UpsertPricing(carpoolID int64, p pricing.ModelPrice) (*pricing.ModelPrice, error) {
	if p.InputPrice < 0 || p.CacheReadPrice < 0 || p.OutputPrice < 0 {
		return nil, errors.New("单价不能为负数")
	}
	pattern := strings.ToLower(strings.TrimSpace(p.ModelPattern))
	if pattern == "" {
		return nil, errors.New("模型匹配模式不能为空")
	}
	matchType := pricing.NormalizeMatchType(p.MatchType)
	pool := pricing.NormalizePool(p.Pool)
	enabledInt := 0
	if p.IsEnabled() {
		enabledInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)

	_, err := s.db.Exec(`
		INSERT INTO model_pricing(carpool_id, model_pattern, match_type, pool, input_price, cache_read_price, output_price, note, enabled, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(carpool_id, model_pattern) DO UPDATE SET
			match_type=excluded.match_type,
			pool=excluded.pool,
			input_price=excluded.input_price,
			cache_read_price=excluded.cache_read_price,
			output_price=excluded.output_price,
			note=excluded.note,
			enabled=excluded.enabled,
			updated_at=excluded.updated_at
	`, carpoolID, pattern, matchType, pool, maxZeroFloat(p.InputPrice), maxZeroFloat(p.CacheReadPrice), maxZeroFloat(p.OutputPrice), strings.TrimSpace(p.Note), enabledInt, now)
	if err != nil {
		return nil, err
	}
	var out pricing.ModelPrice
	var en int
	err = s.db.QueryRow(`
		SELECT id, carpool_id, model_pattern, match_type, pool, input_price, cache_read_price, output_price, note, enabled, updated_at
		FROM model_pricing WHERE carpool_id=? AND model_pattern=?
	`, carpoolID, pattern).Scan(&out.ID, &out.CarpoolID, &out.ModelPattern, &out.MatchType, &out.Pool, &out.InputPrice, &out.CacheReadPrice, &out.OutputPrice, &out.Note, &en, &out.UpdatedAt)
	if err != nil {
		return nil, err
	}
	out.Enabled = boolPtr(en == 1)
	return &out, nil
}

// DeletePricing 删除指定车队内的单价记录。
func (s *ServerStore) DeletePricing(carpoolID, id int64) error {
	res, err := s.db.Exec(`DELETE FROM model_pricing WHERE carpool_id=? AND id=?`, carpoolID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListPoolSettings 返回指定车队各配额池的 20x 官方参考额度与周期起算覆盖设置。
func (s *ServerStore) ListPoolSettings(carpoolID int64) (map[string]PoolSetting, error) {
	rows, err := s.ListPoolSettingsContext(context.Background(), carpoolID)
	out := map[string]PoolSetting{}
	for _, p := range rows {
		out[p.Pool] = p
	}
	return out, err
}

// GetPoolSetting 查询指定车队单个配额池的设置记录。
func (s *ServerStore) GetPoolSetting(carpoolID int64, pool string) (*PoolSetting, error) {
	rows, err := s.ListPoolSettings(carpoolID)
	p, ok := rows[pricing.NormalizePool(pool)]
	if !ok {
		return nil, err
	}
	return &p, err
}

// UpdatePoolSetting 站长更新某池子的 5h / 7d 官方参考额度；若显式传入 cycleStartOverride（非 nil），同步更新本周期起算时间覆盖（空串表示清除恢复默认），未传（nil）时保留既有覆盖值。
func (s *ServerStore) UpdatePoolSetting(carpoolID int64, pool string, cap5h, cap7d float64, cycleStartOverride *string) error {
	if cap5h <= 0 || cap7d <= 0 {
		return errors.New("官方参考额度必须大于 0")
	}
	pool = pricing.NormalizePool(pool)
	now := time.Now().UTC().Format(time.RFC3339)

	if cycleStartOverride == nil {
		_, err := s.db.Exec(`
			UPDATE pool_settings SET cap_5h_usd=?, cap_7d_usd=?, updated_at=?
			WHERE carpool_id=? AND pool=?
		`, cap5h, cap7d, now, carpoolID, pool)
		return err
	}

	normalizedOverride := strings.TrimSpace(*cycleStartOverride)
	if normalizedOverride != "" {
		t, err := parseFlexibleRFC3339(normalizedOverride)
		if err != nil {
			return errors.New("本周期起算时间格式无效，请使用 RFC3339 时间戳")
		}
		normalizedOverride = t.UTC().Format(time.RFC3339)
	}
	_, err := s.db.Exec(`
		UPDATE pool_settings SET cap_5h_usd=?, cap_7d_usd=?, cycle_start_override=?, updated_at=?
		WHERE carpool_id=? AND pool=?
	`, cap5h, cap7d, normalizedOverride, now, carpoolID, pool)
	return err
}

// UpsertOfficialQuotaSnapshots 校验并幂等入库来自 `agy usage --json` 的官方共享池配额快照。
// 仅接受合法白名单 bucket_id 与 [0, 1] 比例值；若收到的 observed_at 早于库内已有快照则忽略（防止离线旧包倒灌）。
func (s *ServerStore) UpsertOfficialQuotaSnapshots(carpoolID, memberID int64, snapshots []OfficialQuotaSnapshot, nowUTC time.Time) (int, error) {
	if len(snapshots) == 0 {
		return 0, nil
	}
	if nowUTC.IsZero() {
		nowUTC = time.Now().UTC()
	} else {
		nowUTC = nowUTC.UTC()
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	updated := 0
	nowStr := nowUTC.Format(time.RFC3339)
	for _, snap := range snapshots {
		bucketID := strings.TrimSpace(snap.BucketID)
		if !IsValidOfficialQuotaBucket(bucketID) {
			continue
		}
		rf := snap.RemainingFraction
		if math.IsNaN(rf) || math.IsInf(rf, 0) || rf < 0 || rf > 1 {
			continue
		}

		// 规范化 observed_at（允许缺省回落至服务端当前时间；防止时钟超前超过 5 分钟导致后续正常快照被拒绝）
		obsTime := nowUTC
		if rawObs := strings.TrimSpace(snap.ObservedAt); rawObs != "" {
			if t, parseErr := parseFlexibleRFC3339(rawObs); parseErr == nil {
				obsTime = t.UTC()
			} else {
				continue
			}
		}
		if obsTime.After(nowUTC.Add(5 * time.Minute)) {
			obsTime = nowUTC
		}

		// 规范化 reset_time（允许为空；非空时必须为合法 RFC3339）
		resetStr := ""
		if rawReset := strings.TrimSpace(snap.ResetTime); rawReset != "" {
			t, parseErr := parseFlexibleRFC3339(rawReset)
			if parseErr != nil {
				continue
			}
			resetStr = t.UTC().Format(time.RFC3339)
		}

		// 防离线旧包倒灌：若已有快照且本次 observed_at 更早则跳过
		var existingObsStr string
		qErr := tx.QueryRow(
			`SELECT observed_at FROM official_quota_snapshots WHERE carpool_id=? AND bucket_id=?`,
			carpoolID, bucketID,
		).Scan(&existingObsStr)
		if qErr == nil && existingObsStr != "" {
			if existingObs, parseErr := parseFlexibleRFC3339(existingObsStr); parseErr == nil {
				if obsTime.Before(existingObs.UTC()) {
					continue
				}
			}
		} else if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
			err = qErr
			return updated, err
		}

		src := NormalizeOfficialQuotaSource(snap.Source)

		if _, err = tx.Exec(`
			INSERT INTO official_quota_snapshots(
				carpool_id, bucket_id, remaining_fraction, reset_time, observed_at, source, reported_by_member_id, updated_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(carpool_id, bucket_id) DO UPDATE SET
				remaining_fraction=excluded.remaining_fraction,
				reset_time=excluded.reset_time,
				observed_at=excluded.observed_at,
				source=excluded.source,
				reported_by_member_id=excluded.reported_by_member_id,
				updated_at=excluded.updated_at
		`, carpoolID, bucketID, rf, resetStr, obsTime.Format(time.RFC3339), src, memberID, nowStr); err != nil {
			return updated, err
		}
		updated++
	}

	if err = tx.Commit(); err != nil {
		return updated, err
	}
	return updated, nil
}

// ListOfficialQuotaSnapshots 返回指定车队各官方配额桶的最新快照。
func (s *ServerStore) ListOfficialQuotaSnapshots(carpoolID int64) (map[string]OfficialQuotaSnapshot, error) {
	rows, err := s.ListQuotaSnapshots(carpoolID)
	out := map[string]OfficialQuotaSnapshot{}
	for _, p := range rows {
		out[p.BucketID] = p
	}
	return out, err
}

func parseFlexibleRFC3339(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

const (
	RoleAdmin = "admin"

	ClientTypeGo     = "go"
	ClientTypeOrca   = "orca"
	ClientTypeMagpie = "magpie"

	QuotaSourceCLI    = "cli"
	QuotaSourceManual = "manual"
	QuotaSourceTG     = "tg"

	QuotaResetReasonOfficialRefill   = "official_refill"
	QuotaResetReasonOfficialRollover = "official_rollover"
	QuotaResetReasonManual           = "manual_reset"

	AutoResetMinRemainingFraction = 0.95
	AutoResetMinJumpFraction      = 0.15

	ResetTimeAdvanceThreshold = 1 * time.Hour

	autoResetFloatEpsilon = 1e-9

	DefaultGeminiCap5hUSD     = 600.0
	DefaultGeminiCap7dUSD     = 2400.0
	DefaultGeminiCap30dUSD    = 9600.0
	DefaultClaudeGPTCap5hUSD  = 25.0
	DefaultClaudeGPTCap7dUSD  = 50.0
	DefaultClaudeGPTCap30dUSD = 200.0

	MinRuleWindowSeconds = 60
	MaxRuleWindowSeconds = 30 * 86400
	MaxCooldownMinutes   = 43200 // 30 days
	DefaultTGBindTTL     = 10 * time.Minute
	MaxSnapshotSkew      = 5 * time.Minute

	deviceTokenPrefix = "agy_dev_"
	tgBindTokenPrefix = "TGB_"

	settingCodeEncKey = "carpool_code_enc_key"
)

var (
	ErrCarpoolNotFound        = errors.New("未找到对应的车队")
	ErrCarpoolLocked          = errors.New("该车队已锁车，暂不接受新成员或新设备绑定")
	ErrCarpoolFull            = errors.New("该车队座位已满")
	ErrMemberNotFound         = errors.New("未找到对应的成员")
	ErrDuplicateEmail         = errors.New("该邮箱已在当前车队中存在")
	ErrRuleNotFound           = errors.New("未找到对应的限制规则")
	ErrPricingNotFound        = errors.New("未找到对应的模型定价")
	ErrInvalidPool            = errors.New("无效的配额池标识")
	ErrInvalidWindowKey       = errors.New("无效的窗口标识")
	ErrLastCarpool            = errors.New("至少需保留一个车队，无法删除最后一个车队")
	ErrStaleQuotaSnapshot     = errors.New("官方配额快照时间过旧或与现有记录重复")
	ErrInvalidTimestamp       = errors.New("时间戳格式无效，需为 RFC3339")
	ErrInvalidRuleConfig      = errors.New("规则阈值配置无效")
	ErrCarpoolCodeUnavailable = errors.New("该车队未保存可回显拼车码，请点击「轮换拼车码」生成新码（已绑定设备不受影响）")
	ErrInvalidTGBindToken     = errors.New("Telegram 绑定码无效、已过期或已被使用")
	ErrTGAlreadyBound         = errors.New("该成员已绑定其他 Telegram 账号，请先解绑或使用一次性绑定码换绑")
	ErrTGUserInUse            = errors.New("当前 Telegram 账号已绑定到该车队的其他成员")
	ErrMemberCodeBindDisabled = errors.New("该车队已关闭「拼车码 + 邮箱」自助绑定，请通过客户端生成一次性绑定码")
	ErrAdjustmentNotFound     = errors.New("未找到对应的用量校准记录")
	ErrQuotaSnapshotNotFound  = errors.New("当前配额桶暂无官方快照")
)

type UsageEvent struct {
	ID              int64  `json:"id"`
	CarpoolID       int64  `json:"carpool_id"`
	MemberID        int64  `json:"member_id"`
	SessionHash     string `json:"session_hash"`
	StepIndex       int    `json:"step_index"`
	CreatedAt       string `json:"created_at"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	IngestedAt      string `json:"ingested_at"`
}

type UsageAdjustment struct {
	ID          int64   `json:"id"`
	CarpoolID   int64   `json:"carpool_id"`
	MemberID    int64   `json:"member_id"`
	MemberName  string  `json:"member_name,omitempty"`
	MemberEmail string  `json:"member_email,omitempty"`
	Pool        string  `json:"pool"`         // gemini | claude_gpt
	AmountUSD   float64 `json:"amount_usd"`   // 正数=补录/调增，负数=扣减/调减（不可为 0）
	EffectiveAt string  `json:"effective_at"` // RFC3339 UTC
	Note        string  `json:"note"`
	CreatedAt   string  `json:"created_at"`
}

type MemberQuotaOverride struct {
	ID        int64   `json:"id"`
	CarpoolID int64   `json:"carpool_id"`
	MemberID  int64   `json:"member_id"`
	Pool      string  `json:"pool"`
	WindowKey string  `json:"window_key"`
	QuotaPct  float64 `json:"quota_pct"`
	UpdatedAt string  `json:"updated_at"`
}

type LimitRule struct {
	ID              int64   `json:"id"`
	CarpoolID       int64   `json:"carpool_id"`
	MemberID        int64   `json:"member_id"`
	Name            string  `json:"name"`
	Pool            string  `json:"pool"`
	WindowType      string  `json:"window_type"`      // calendar_day | rolling
	WindowSeconds   int     `json:"window_seconds"`   // rolling 时使用 [60, 30*86400]
	Basis           string  `json:"basis"`            // pool | member_quota
	ReferenceWindow string  `json:"reference_window"` // 5h | 7d | 30d
	WarnPct         float64 `json:"warn_pct"`
	LimitPct        float64 `json:"limit_pct"`
	CooldownMinutes int     `json:"cooldown_minutes"`
	Enabled         bool    `json:"enabled"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
}

type QuotaSnapshot struct {
	CarpoolID                      int64   `json:"carpool_id"`
	BucketID                       string  `json:"bucket_id"`
	RemainingFraction              float64 `json:"remaining_fraction"`
	PrevRemainingFraction          float64 `json:"prev_remaining_fraction"`
	PrevObservedAt                 string  `json:"prev_observed_at"`
	ResetTime                      string  `json:"reset_time"`
	ObservedAt                     string  `json:"observed_at"`
	Source                         string  `json:"source"`
	ReportedByMemberID             int64   `json:"reported_by_member_id"`
	UpdatedAt                      string  `json:"updated_at"`
	DetectedResetAt                string  `json:"detected_reset_at,omitempty"`
	ResetReason                    string  `json:"reset_reason,omitempty"`
	DetectedResetRemainingFraction float64 `json:"detected_reset_remaining_fraction"`
}

type QuotaSnapshotUpsertOptions struct {
	NowUTC               time.Time
	AllowLegacyResetTime bool
	// ForceResetAnchor 由站长手动归零触发，强制把周期起点对齐到本次观测时刻。
	ForceResetAnchor bool
}

type QuotaSnapshotUpsertResult struct {
	AutoResetTriggered    bool
	DetectedResetAt       string
	ResetReason           string
	PrevRemainingFraction float64
	NewRemainingFraction  float64
}

type TelegramConfig struct {
	CarpoolID            int64   `json:"carpool_id"`
	Enabled              bool    `json:"enabled"`
	BotToken             string  `json:"bot_token"`
	HasEnvFallback       bool    `json:"has_env_fallback,omitempty"`
	AllowMemberCodeBind  *bool   `json:"allow_member_code_bind,omitempty"`
	GroupChatID          string  `json:"group_chat_id"`
	AdminChatID          string  `json:"admin_chat_id"`
	NotifyWarnTarget     string  `json:"notify_warn_target"`     // none | admin | group | both
	NotifyCriticalTarget string  `json:"notify_critical_target"` // none | admin | group | both
	NotifyDigestTarget   string  `json:"notify_digest_target"`   // none | admin | group | both
	DigestEnabled        bool    `json:"digest_enabled"`
	DigestHour           int     `json:"digest_hour"`
	GapAlertPct          float64 `json:"gap_alert_pct"`
	PoolLowThresholds    string  `json:"pool_low_thresholds"`
	SilentStartHour      int     `json:"silent_start_hour"`
	SilentEndHour        int     `json:"silent_end_hour"`
	MutedUntil           string  `json:"muted_until"`
	UpdatedAt            string  `json:"updated_at"`
}

type AlertEvent struct {
	ID         int64  `json:"id"`
	CarpoolID  int64  `json:"carpool_id"`
	MemberID   int64  `json:"member_id"`
	RuleKey    string `json:"rule_key"`
	Severity   string `json:"severity"` // info | warn | critical
	Title      string `json:"title"`
	Message    string `json:"message"`
	TargetChat string `json:"target_chat"`
	SentAt     string `json:"sent_at"`
	ResolvedAt string `json:"resolved_at"`
}

type MemberUpdateInput struct {
	Name           string  `json:"name"`
	Note           string  `json:"note"`
	TGUserID       string  `json:"tg_user_id"`
	Role           string  `json:"role"`
	ShareWeight    float64 `json:"share_weight"`
	ShareGeminiPct float64 `json:"share_gemini_pct"`
	Share3PPct     float64 `json:"share_3p_pct"`
	Enabled        bool    `json:"enabled"`
}

const memberSelectCols = `
	m.id, m.carpool_id, m.email, m.name, m.note, m.tg_user_id,
	m.tg_notify_alerts, m.tg_notify_digest, m.tg_notify_pool_low, m.tg_muted_until,
	m.role, m.share_weight, m.share_gemini_pct, m.share_3p_pct,
	m.device_token_prefix, m.enabled, m.last_heartbeat_at, m.agent_version,
	m.agent_os, m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at,
	(SELECT COUNT(1) FROM member_tokens mt WHERE mt.member_id = m.id AND mt.carpool_id = m.carpool_id)
`

func (c *TelegramConfig) MemberCodeBindAllowed() bool {
	return c == nil || c.AllowMemberCodeBind == nil || *c.AllowMemberCodeBind
}

func normalizeResetBaselineFraction(rf float64) float64 {
	if !math.IsNaN(rf) && !math.IsInf(rf, 0) && rf >= 0 && rf <= 1.0 {
		return rf
	}
	return -1.0
}

func (s *ServerStore) getOrInitCodeEncKey(ctx context.Context) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if env := strings.TrimSpace(os.Getenv("AGY_QUOTA_CODE_SECRET")); env != "" {
		return DeriveCodeEncKey(env), nil
	}
	var hexKey string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, settingCodeEncKey).Scan(&hexKey)
	if err == nil {
		if key, decErr := hex.DecodeString(strings.TrimSpace(hexKey)); decErr == nil && len(key) == 32 {
			return key, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO settings(key, value, updated_at) VALUES(?, ?, ?)
	`, settingCodeEncKey, hex.EncodeToString(buf), now); err != nil {
		return nil, err
	}

	if err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, settingCodeEncKey).Scan(&hexKey); err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(key) != 32 {
		return nil, errors.New("数据库中的拼车码加密密钥无效")
	}
	return key, nil
}

func (s *ServerStore) getOrInitCodeEncKeyTx(tx *sql.Tx) ([]byte, error) {
	if env := strings.TrimSpace(os.Getenv("AGY_QUOTA_CODE_SECRET")); env != "" {
		return DeriveCodeEncKey(env), nil
	}
	var hexKey string
	err := tx.QueryRow(`SELECT value FROM settings WHERE key=?`, settingCodeEncKey).Scan(&hexKey)
	if err == nil {
		if key, decErr := hex.DecodeString(strings.TrimSpace(hexKey)); decErr == nil && len(key) == 32 {
			return key, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO settings(key, value, updated_at) VALUES(?, ?, ?)
	`, settingCodeEncKey, hex.EncodeToString(buf), now); err != nil {
		return nil, err
	}

	if err := tx.QueryRow(`SELECT value FROM settings WHERE key=?`, settingCodeEncKey).Scan(&hexKey); err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(key) != 32 {
		return nil, errors.New("数据库中的拼车码加密密钥无效")
	}
	return key, nil
}

func validateMemberInCarpoolTx(tx *sql.Tx, carpoolID, memberID int64) error {
	return validateMemberInCarpoolTxContext(context.Background(), tx, carpoolID, memberID)
}

func validateMemberInCarpoolTxContext(ctx context.Context, tx *sql.Tx, carpoolID, memberID int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if memberID <= 0 {
		return nil
	}
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM members WHERE carpool_id=? AND id=? LIMIT 1`, carpoolID, memberID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMemberNotFound
	}
	return err
}

func (s *ServerStore) GetSetting(key string) (string, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func (s *ServerStore) SetSetting(key, value string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(`
		INSERT INTO settings(key, value, updated_at)
		VALUES(?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at
	`, key, value, now)
	return err
}

func seedCarpoolDefaultsTx(tx *sql.Tx, carpoolID int64, now string) error {
	for _, p := range pricing.DefaultPrices() {
		enabledInt := 0
		if p.IsEnabled() {
			enabledInt = 1
		}
		if _, err := tx.Exec(`
			INSERT INTO model_pricing(carpool_id, model_pattern, match_type, pool, input_price, cache_read_price, output_price, note, enabled, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, carpoolID, strings.ToLower(p.ModelPattern), pricing.NormalizeMatchType(p.MatchType), pricing.NormalizePool(p.Pool),
			p.InputPrice, p.CacheReadPrice, p.OutputPrice, p.Note, enabledInt, now); err != nil {
			return err
		}
	}

	pools := []struct {
		pool   string
		cap5h  float64
		cap7d  float64
		cap30d float64
	}{
		{pricing.PoolGemini, DefaultGeminiCap5hUSD, DefaultGeminiCap7dUSD, DefaultGeminiCap30dUSD},
		{pricing.PoolClaudeGPT, DefaultClaudeGPTCap5hUSD, DefaultClaudeGPTCap7dUSD, DefaultClaudeGPTCap30dUSD},
	}
	for _, ps := range pools {
		if _, err := tx.Exec(`
			INSERT INTO pool_settings(carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd, cap_5h_calibrated, cap_7d_calibrated, cycle_start_override, updated_at)
			VALUES(?, ?, ?, ?, ?, 0, 0, '', ?)
		`, carpoolID, ps.pool, ps.cap5h, ps.cap7d, ps.cap30d, now); err != nil {
			return err
		}
	}

	defaultRules := []LimitRule{
		{
			Name:            "Claude/GPT 自然日限",
			Pool:            pricing.PoolClaudeGPT,
			WindowType:      "calendar_day",
			WindowSeconds:   86400,
			Basis:           "member_quota",
			ReferenceWindow: "7d",
			WarnPct:         25,
			LimitPct:        35,
			CooldownMinutes: 120,
			Enabled:         true,
		},
		{
			Name:            "Claude/GPT 15分钟突增保护",
			Pool:            pricing.PoolClaudeGPT,
			WindowType:      "rolling",
			WindowSeconds:   900,
			Basis:           "pool",
			ReferenceWindow: "5h",
			WarnPct:         15,
			LimitPct:        25,
			CooldownMinutes: 30,
			Enabled:         true,
		},
	}
	for _, r := range defaultRules {
		if _, err := tx.Exec(`
			INSERT INTO limit_rules(carpool_id, member_id, name, pool, window_type, window_seconds, basis, reference_window, warn_pct, limit_pct, cooldown_minutes, enabled, created_at, updated_at)
			VALUES(?, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		`, carpoolID, r.Name, r.Pool, r.WindowType, r.WindowSeconds, r.Basis, r.ReferenceWindow, r.WarnPct, r.LimitPct, r.CooldownMinutes, now, now); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`
		INSERT INTO telegram_configs(
			carpool_id, enabled, bot_token, allow_member_code_bind, group_chat_id, admin_chat_id,
			notify_warn_target, notify_critical_target, notify_digest_target,
			digest_enabled, digest_hour, gap_alert_pct, pool_low_thresholds,
			silent_start_hour, silent_end_hour, muted_until, updated_at
		) VALUES(?, 0, '', 1, '', '', 'admin', 'both', 'group', 0, 22, 15, '50,20,10', 23, 8, '', ?)
	`, carpoolID, now); err != nil {
		return err
	}
	return nil
}

func scanCarpool(sc interface{ Scan(dest ...any) error }) (*Carpool, error) {
	var cp Carpool
	var locked, strict, canReveal int
	if err := sc.Scan(&cp.ID, &cp.Name, &cp.PlanName, &cp.CodeHint, &cp.MaxSeats, &locked, &cp.BoundAccounts, &strict, &cp.CreatedAt, &cp.UpdatedAt, &canReveal); err != nil {
		return nil, err
	}
	cp.Locked = locked == 1
	cp.StrictAccountMatch = strict == 1
	cp.CanRevealCode = canReveal == 1
	return &cp, nil
}

func (s *ServerStore) ListCarpoolsContext(ctx context.Context) ([]Carpool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, plan_name, code_hint, max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at,
		       CASE WHEN code_enc <> '' THEN 1 ELSE 0 END
		FROM carpools ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Carpool, 0)
	for rows.Next() {
		cp, err := scanCarpool(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *cp)
	}
	return out, rows.Err()
}

func (s *ServerStore) GetCarpoolByIDContext(ctx context.Context, id int64) (*Carpool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cp, err := scanCarpool(s.db.QueryRowContext(ctx, `
		SELECT id, name, plan_name, code_hint, max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at,
		       CASE WHEN code_enc <> '' THEN 1 ELSE 0 END
		FROM carpools WHERE id=?
	`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return cp, err
}

func (s *ServerStore) UpdateCarpoolSettings(carpoolID int64, name string, maxSeats int, boundAccounts string, strict bool) (*Carpool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("车队名称不能为空")
	}
	if maxSeats < 0 {
		maxSeats = 0
	}
	normBound := scanner.FormatBoundAccounts(scanner.ParseBoundAccounts(boundAccounts))
	strictInt := 0
	if strict {
		strictInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(`
		UPDATE carpools SET name=?, max_seats=?, bound_accounts=?, strict_account_match=?, updated_at=?
		WHERE id=?
	`, name, maxSeats, normBound, strictInt, now, carpoolID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrCarpoolNotFound
	}
	return s.GetCarpoolByID(carpoolID)
}

func (s *ServerStore) UpdateCarpoolSettingsWithPlan(carpoolID int64, name, planName string, maxSeats int, boundAccounts string, strict bool) (*Carpool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("车队名称不能为空")
	}
	if maxSeats < 0 {
		maxSeats = 0
	}
	planName = strings.TrimSpace(planName)
	if runes := []rune(planName); len(runes) > 64 {
		planName = string(runes[:64])
	}
	normBound := scanner.FormatBoundAccounts(scanner.ParseBoundAccounts(boundAccounts))
	strictInt := 0
	if strict {
		strictInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(`
		UPDATE carpools SET name=?, plan_name=?, max_seats=?, bound_accounts=?, strict_account_match=?, updated_at=?
		WHERE id=?
	`, name, planName, maxSeats, normBound, strictInt, now, carpoolID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrCarpoolNotFound
	}
	return s.GetCarpoolByID(carpoolID)
}

func (s *ServerStore) RevealCarpoolCode(carpoolID int64) (string, *Carpool, error) {
	var codeHash, codeEnc string
	err := s.db.QueryRow(`SELECT code_hash, code_enc FROM carpools WHERE id=?`, carpoolID).Scan(&codeHash, &codeEnc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrCarpoolNotFound
	}
	if err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(codeEnc) == "" {
		return "", nil, ErrCarpoolCodeUnavailable
	}
	encKey, err := s.getOrInitCodeEncKey(context.Background())
	if err != nil {
		return "", nil, err
	}
	plain, err := DecryptCarpoolCode(encKey, codeHash, codeEnc)
	if err != nil {
		return "", nil, ErrCarpoolCodeUnavailable
	}
	cp, err := s.GetCarpoolByID(carpoolID)
	if err != nil {
		return "", nil, err
	}
	if cp == nil {
		return "", nil, ErrCarpoolNotFound
	}
	return plain, cp, nil
}

func NormalizeClientType(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case s == ClientTypeOrca || strings.HasPrefix(s, "orca"):
		return ClientTypeOrca
	case s == ClientTypeMagpie || strings.HasPrefix(s, "magpie"):
		return ClientTypeMagpie
	default:
		return ClientTypeGo
	}
}

func normalizeMemberRole(raw string) string {
	if raw == RoleCaptain {
		return RoleCaptain
	}
	if strings.EqualFold(strings.TrimSpace(raw), RoleAdmin) {
		return RoleAdmin
	}
	return RoleMember
}

func scanMember(sc interface{ Scan(dest ...any) error }) (*Member, error) {
	var m Member
	var enabled, tgAlerts, tgDigest, tgPoolLow int
	if err := sc.Scan(
		&m.ID, &m.CarpoolID, &m.Email, &m.Name, &m.Note, &m.TGUserID,
		&tgAlerts, &tgDigest, &tgPoolLow, &m.TGMutedUntil,
		&m.Role, &m.ShareWeight, &m.ShareGeminiPct, &m.Share3PPct,
		&m.DeviceTokenPrefix, &enabled, &m.LastHeartbeatAt, &m.AgentVersion,
		&m.AgentOS, &m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt, &m.DeviceCount,
	); err != nil {
		return nil, err
	}
	m.Enabled = enabled == 1
	m.TGNotifyAlerts = tgAlerts == 1
	m.TGNotifyDigest = tgDigest == 1
	m.TGNotifyPoolLow = tgPoolLow == 1
	return &m, nil
}

func (s *ServerStore) ListMembers(carpoolID int64) ([]Member, error) {
	return s.ListMembersContext(context.Background(), carpoolID)
}

func (s *ServerStore) ListMembersContext(ctx context.Context, carpoolID int64) ([]Member, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+memberSelectCols+`
		FROM members m
		WHERE m.carpool_id=?
		ORDER BY m.id ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Member, 0)
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (s *ServerStore) GetMemberByEmail(carpoolID int64, email string) (*Member, error) {
	norm := scanner.NormalizeEmail(email)
	m, err := scanMember(s.db.QueryRow(`
		SELECT `+memberSelectCols+`
		FROM members m
		WHERE m.carpool_id=? AND m.email=?
	`, carpoolID, norm))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (s *ServerStore) FindMemberByTGUserID(carpoolID int64, tgUserID string) (*Member, error) {
	return s.FindMemberByTGUserIDContext(context.Background(), carpoolID, tgUserID)
}

func (s *ServerStore) FindMemberByTGUserIDContext(ctx context.Context, carpoolID int64, tgUserID string) (*Member, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	uid := strings.TrimSpace(tgUserID)
	if uid == "" {
		return nil, nil
	}
	m, err := scanMember(s.db.QueryRowContext(ctx, `
		SELECT `+memberSelectCols+`
		FROM members m
		WHERE m.carpool_id=? AND m.tg_user_id=?
		LIMIT 1
	`, carpoolID, uid))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (s *ServerStore) CreateMember(carpoolID int64, email, name, note, tgUserID, role string, shareWeight, shareGeminiPct, share3PPct float64) (*Member, string, error) {
	normEmail := scanner.NormalizeEmail(email)
	if !scanner.IsValidEmail(normEmail) {
		return nil, "", ErrInvalidEmail
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = scanner.DefaultNicknameFromEmail(normEmail)
	}
	if math.IsNaN(shareWeight) || math.IsInf(shareWeight, 0) || shareWeight <= 0 {
		shareWeight = 1.0
	} else if shareWeight > 1e6 {
		shareWeight = 1e6
	}
	if shareGeminiPct < -1 || shareGeminiPct > 100 {
		shareGeminiPct = -1
	}
	if share3PPct < -1 || share3PPct > 100 {
		share3PPct = -1
	}
	plain, hash, prefix, err := GenerateSecretToken(deviceTokenPrefix)
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`
		INSERT INTO members(
			carpool_id, email, name, note, tg_user_id, role,
			share_weight, share_gemini_pct, share_3p_pct,
			device_token_hash, device_token_prefix, enabled, created_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
	`, carpoolID, normEmail, name, strings.TrimSpace(note), strings.TrimSpace(tgUserID), normalizeMemberRole(role),
		shareWeight, shareGeminiPct, share3PPct, hash, prefix, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, "", ErrDuplicateEmail
		}
		return nil, "", err
	}
	memberID, err := res.LastInsertId()
	if err != nil {
		return nil, "", err
	}
	if _, err = tx.Exec(`
		INSERT INTO member_tokens(member_id, carpool_id, token_hash, token_prefix, client_type, label, created_at)
		VALUES(?, ?, ?, ?, 'go', '默认设备', ?)
	`, memberID, carpoolID, hash, prefix, now); err != nil {
		return nil, "", err
	}
	if err = tx.Commit(); err != nil {
		return nil, "", err
	}
	m, err := s.GetMemberByIDInCarpool(carpoolID, memberID)
	return m, plain, err
}

func (s *ServerStore) UpdateMember(carpoolID, memberID int64, in MemberUpdateInput) (*Member, error) {
	if math.IsNaN(in.ShareWeight) || math.IsInf(in.ShareWeight, 0) || in.ShareWeight <= 0 {
		in.ShareWeight = 1.0
	} else if in.ShareWeight > 1e6 {
		in.ShareWeight = 1e6
	}
	if in.ShareGeminiPct < -1 || in.ShareGeminiPct > 100 {
		in.ShareGeminiPct = -1
	}
	if in.Share3PPct < -1 || in.Share3PPct > 100 {
		in.Share3PPct = -1
	}
	enabledInt := 0
	if in.Enabled {
		enabledInt = 1
	}
	tgUID := strings.TrimSpace(in.TGUserID)
	res, err := s.db.Exec(`
		UPDATE members
		SET name=?, note=?, tg_user_id=?, tg_muted_until=CASE WHEN ?='' THEN '' ELSE tg_muted_until END,
		    role=?, share_weight=?, share_gemini_pct=?, share_3p_pct=?, enabled=?
		WHERE carpool_id=? AND id=?
	`, strings.TrimSpace(in.Name), strings.TrimSpace(in.Note), tgUID, tgUID,
		normalizeMemberRole(in.Role), in.ShareWeight, in.ShareGeminiPct, in.Share3PPct, enabledInt, carpoolID, memberID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrMemberNotFound
	}
	return s.GetMemberByIDInCarpool(carpoolID, memberID)
}

func (s *ServerStore) ListMemberDevices(carpoolID, memberID int64) ([]MemberToken, error) {
	rows, err := s.db.Query(`
		SELECT id, member_id, carpool_id, token_prefix, client_type, label, device_id, account_match, last_usage_at, agent_os, agent_version, created_at, last_used_at
		FROM member_tokens
		WHERE carpool_id=? AND member_id=?
		ORDER BY id DESC
	`, carpoolID, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MemberToken, 0)
	for rows.Next() {
		var tk MemberToken
		if err := rows.Scan(&tk.ID, &tk.MemberID, &tk.CarpoolID, &tk.TokenPrefix, &tk.ClientType, &tk.Label, &tk.DeviceID, &tk.AccountMatch, &tk.LastUsageAt, &tk.AgentOS, &tk.AgentVersion, &tk.CreatedAt, &tk.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, tk)
	}
	return out, rows.Err()
}

func (s *ServerStore) DeleteMemberDevice(carpoolID, memberID, tokenID int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`DELETE FROM member_tokens WHERE carpool_id=? AND member_id=? AND id=?`, carpoolID, memberID, tokenID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("未找到该设备凭据")
	}

	var nextHash, nextPrefix string
	err = tx.QueryRow(`
		SELECT token_hash, token_prefix FROM member_tokens
		WHERE carpool_id=? AND member_id=? ORDER BY id DESC LIMIT 1
	`, carpoolID, memberID).Scan(&nextHash, &nextPrefix)
	if errors.Is(err, sql.ErrNoRows) {
		nextHash = fmt.Sprintf("revoked:%d:%d", carpoolID, memberID)
		nextPrefix = ""
	} else if err != nil {
		return err
	}
	if _, err = tx.Exec(`
		UPDATE members SET device_token_hash=?, device_token_prefix=? WHERE carpool_id=? AND id=?
	`, nextHash, nextPrefix, carpoolID, memberID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *ServerStore) UpdateMemberHeartbeat(carpoolID, memberID, tokenID int64, agentVersion, agentOS, detectedMask, matchStatus string, filteredCount int, hasUsage bool, now time.Time) error {
	var match *bool
	if matchStatus == "matched" || matchStatus == "mismatched" {
		match = boolPtr(matchStatus == "matched")
	}
	return s.RecordTokenHeartbeat(carpoolID, memberID, tokenID, "", agentVersion, agentOS, matchStatus, detectedMask, match, hasUsage, filteredCount, now)
}

func (s *ServerStore) InsertUsageEvents(carpoolID, memberID int64, events []scanner.UsageRecord, ingestedAt time.Time) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	ts := ingestedAt.UTC().Format(time.RFC3339)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := validateMemberInCarpoolTx(tx, carpoolID, memberID); err != nil {
		return 0, err
	}
	stmt, prepErr := tx.Prepare(`
		INSERT OR IGNORE INTO usage_events(
			carpool_id, member_id, session_hash, step_index, created_at, model,
			input_tokens, cache_read_tokens, output_tokens, ingested_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if prepErr != nil {
		return 0, prepErr
	}
	defer stmt.Close()

	added := 0
	for _, e := range events {
		model := strings.TrimSpace(e.Model)
		if model == "" {
			continue
		}
		res, execErr := stmt.Exec(
			carpoolID, memberID, strings.TrimSpace(e.SessionHash), e.StepIndex,
			strings.TrimSpace(e.CreatedAt), model,
			maxZeroInt64(e.InputTokens), maxZeroInt64(e.CacheReadTokens), maxZeroInt64(e.OutputTokens), ts,
		)
		if execErr != nil {
			return 0, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added++
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return added, nil
}

func (s *ServerStore) QueryUsageEvents(carpoolID int64, startUTC, endUTC time.Time) ([]UsageEvent, error) {
	return s.QueryUsageEventsContext(context.Background(), carpoolID, startUTC, endUTC)
}

func (s *ServerStore) QueryUsageEventsContext(ctx context.Context, carpoolID int64, startUTC, endUTC time.Time) ([]UsageEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, carpool_id, member_id, session_hash, step_index, created_at, model, input_tokens, cache_read_tokens, output_tokens, ingested_at
		FROM usage_events
		WHERE carpool_id=? AND created_at >= ? AND created_at <= ?
		ORDER BY created_at ASC
	`, carpoolID, startUTC.UTC().Format(time.RFC3339), endUTC.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UsageEvent, 0)
	for rows.Next() {
		var e UsageEvent
		if err := rows.Scan(&e.ID, &e.CarpoolID, &e.MemberID, &e.SessionHash, &e.StepIndex, &e.CreatedAt, &e.Model, &e.InputTokens, &e.CacheReadTokens, &e.OutputTokens, &e.IngestedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *ServerStore) ListDistinctModels(carpoolID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT model FROM usage_events WHERE carpool_id=? ORDER BY model ASC`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *ServerStore) CreateUsageAdjustment(carpoolID, memberID int64, pool string, amountUSD float64, effectiveAt time.Time, note string, createdAt time.Time) (*UsageAdjustment, error) {
	return s.CreateUsageAdjustmentContext(context.Background(), carpoolID, memberID, pool, amountUSD, effectiveAt, note, createdAt)
}

func (s *ServerStore) CreateUsageAdjustmentContext(ctx context.Context, carpoolID, memberID int64, pool string, amountUSD float64, effectiveAt time.Time, note string, createdAt time.Time) (*UsageAdjustment, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p := strings.ToLower(strings.TrimSpace(pool))
	if p != pricing.PoolGemini && p != pricing.PoolClaudeGPT {
		return nil, ErrInvalidPool
	}
	if math.IsNaN(amountUSD) || math.IsInf(amountUSD, 0) {
		return nil, errors.New("校准金额必须为有限数值")
	}
	absAmt := math.Abs(amountUSD)
	if absAmt < 0.005 {
		return nil, errors.New("校准金额绝对值不能小于 $0.005")
	}
	if absAmt > 1_000_000 {
		return nil, errors.New("单笔校准金额绝对值不能超过 $1,000,000")
	}
	amountUSD = math.Round(amountUSD*10000) / 10000
	if effectiveAt.IsZero() {
		return nil, ErrInvalidTimestamp
	}
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	trimmedNote := strings.TrimSpace(note)
	if len([]rune(trimmedNote)) > 200 {
		return nil, errors.New("备注长度不能超过 200 个字符")
	}

	m, err := s.GetMemberByIDInCarpoolContext(ctx, carpoolID, memberID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, ErrMemberNotFound
	}

	effStr := effectiveAt.UTC().Format(time.RFC3339)
	createdStr := createdAt.UTC().Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO usage_adjustments(carpool_id, member_id, pool, amount_usd, effective_at, note, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
	`, carpoolID, memberID, p, amountUSD, effStr, trimmedNote, createdStr)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &UsageAdjustment{
		ID:          id,
		CarpoolID:   carpoolID,
		MemberID:    memberID,
		MemberName:  m.Name,
		MemberEmail: m.Email,
		Pool:        p,
		AmountUSD:   amountUSD,
		EffectiveAt: effStr,
		Note:        trimmedNote,
		CreatedAt:   createdStr,
	}, nil
}

func (s *ServerStore) ListUsageAdjustments(carpoolID, memberID int64, limit int) ([]UsageAdjustment, error) {
	return s.ListUsageAdjustmentsContext(context.Background(), carpoolID, memberID, limit)
}

func (s *ServerStore) ListUsageAdjustmentsContext(ctx context.Context, carpoolID, memberID int64, limit int) ([]UsageAdjustment, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	var rows *sql.Rows
	var err error
	if memberID > 0 {
		rows, err = s.db.QueryContext(ctx, `
			SELECT ua.id, ua.carpool_id, ua.member_id, m.name, m.email, ua.pool, ua.amount_usd, ua.effective_at, ua.note, ua.created_at
			FROM usage_adjustments ua
			JOIN members m ON m.carpool_id = ua.carpool_id AND m.id = ua.member_id
			WHERE ua.carpool_id = ? AND ua.member_id = ?
			ORDER BY ua.effective_at DESC, ua.id DESC
			LIMIT ?
		`, carpoolID, memberID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT ua.id, ua.carpool_id, ua.member_id, m.name, m.email, ua.pool, ua.amount_usd, ua.effective_at, ua.note, ua.created_at
			FROM usage_adjustments ua
			JOIN members m ON m.carpool_id = ua.carpool_id AND m.id = ua.member_id
			WHERE ua.carpool_id = ?
			ORDER BY ua.effective_at DESC, ua.id DESC
			LIMIT ?
		`, carpoolID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UsageAdjustment, 0)
	for rows.Next() {
		var a UsageAdjustment
		if err := rows.Scan(&a.ID, &a.CarpoolID, &a.MemberID, &a.MemberName, &a.MemberEmail, &a.Pool, &a.AmountUSD, &a.EffectiveAt, &a.Note, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *ServerStore) QueryUsageAdjustments(carpoolID int64, startUTC, endUTC time.Time) ([]UsageAdjustment, error) {
	return s.QueryUsageAdjustmentsContext(context.Background(), carpoolID, startUTC, endUTC)
}

func (s *ServerStore) QueryUsageAdjustmentsContext(ctx context.Context, carpoolID int64, startUTC, endUTC time.Time) ([]UsageAdjustment, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, carpool_id, member_id, pool, amount_usd, effective_at, note, created_at
		FROM usage_adjustments
		WHERE carpool_id=? AND effective_at >= ? AND effective_at <= ?
		ORDER BY effective_at ASC, id ASC
	`, carpoolID, startUTC.UTC().Format(time.RFC3339), endUTC.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UsageAdjustment, 0)
	for rows.Next() {
		var a UsageAdjustment
		if err := rows.Scan(&a.ID, &a.CarpoolID, &a.MemberID, &a.Pool, &a.AmountUSD, &a.EffectiveAt, &a.Note, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *ServerStore) DeleteUsageAdjustment(carpoolID, id int64) error {
	return s.DeleteUsageAdjustmentContext(context.Background(), carpoolID, id)
}

func (s *ServerStore) DeleteUsageAdjustmentContext(ctx context.Context, carpoolID, id int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM usage_adjustments WHERE carpool_id=? AND id=?`, carpoolID, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAdjustmentNotFound
	}
	return nil
}

func (s *ServerStore) ListPricingContext(ctx context.Context, carpoolID int64) ([]pricing.ModelPrice, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, carpool_id, model_pattern, match_type, pool, input_price, cache_read_price, output_price, note, enabled, updated_at
		FROM model_pricing
		WHERE carpool_id=?
		ORDER BY pool ASC, model_pattern ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]pricing.ModelPrice, 0)
	for rows.Next() {
		var p pricing.ModelPrice
		var enabled int
		if err := rows.Scan(&p.ID, &p.CarpoolID, &p.ModelPattern, &p.MatchType, &p.Pool, &p.InputPrice, &p.CacheReadPrice, &p.OutputPrice, &p.Note, &enabled, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.Enabled = boolPtr(enabled == 1)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *ServerStore) UpdatePricingByID(carpoolID, pricingID int64, p pricing.ModelPrice) (*pricing.ModelPrice, error) {
	if p.InputPrice < 0 || p.CacheReadPrice < 0 || p.OutputPrice < 0 {
		return nil, errors.New("单价不能为负数")
	}
	pattern := strings.ToLower(strings.TrimSpace(p.ModelPattern))
	if pattern == "" {
		return nil, errors.New("模型匹配模式不能为空")
	}
	matchType := pricing.NormalizeMatchType(p.MatchType)
	pool := pricing.NormalizePool(p.Pool)
	enabledInt := 0
	if p.IsEnabled() {
		enabledInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)

	res, err := s.db.Exec(`
		UPDATE model_pricing
		SET model_pattern=?, match_type=?, pool=?, input_price=?, cache_read_price=?, output_price=?, note=?, enabled=?, updated_at=?
		WHERE carpool_id=? AND id=?
	`, pattern, matchType, pool, maxZeroFloat(p.InputPrice), maxZeroFloat(p.CacheReadPrice), maxZeroFloat(p.OutputPrice), strings.TrimSpace(p.Note), enabledInt, now, carpoolID, pricingID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, errors.New("目标模型模式已存在")
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrPricingNotFound
	}
	var out pricing.ModelPrice
	var en int
	err = s.db.QueryRow(`
		SELECT id, carpool_id, model_pattern, match_type, pool, input_price, cache_read_price, output_price, note, enabled, updated_at
		FROM model_pricing WHERE carpool_id=? AND id=?
	`, carpoolID, pricingID).Scan(&out.ID, &out.CarpoolID, &out.ModelPattern, &out.MatchType, &out.Pool, &out.InputPrice, &out.CacheReadPrice, &out.OutputPrice, &out.Note, &en, &out.UpdatedAt)
	if err != nil {
		return nil, err
	}
	out.Enabled = boolPtr(en == 1)
	return &out, nil
}

func defaultCapsForPool(pool string) (cap5h, cap7d, cap30d float64) {
	if pool == pricing.PoolGemini {
		return DefaultGeminiCap5hUSD, DefaultGeminiCap7dUSD, DefaultGeminiCap30dUSD
	}
	return DefaultClaudeGPTCap5hUSD, DefaultClaudeGPTCap7dUSD, DefaultClaudeGPTCap30dUSD
}

func scanPoolSetting(row interface{ Scan(dest ...any) error }) (*PoolSetting, error) {
	var ps PoolSetting
	if err := row.Scan(
		&ps.CarpoolID,
		&ps.Pool,
		&ps.Cap5hUSD,
		&ps.Cap7dUSD,
		&ps.Cap30dUSD,
		&ps.Cap5hCalibrated,
		&ps.Cap7dCalibrated,
		&ps.Cap5hPrevCalibrated,
		&ps.Cap7dPrevCalibrated,
		&ps.Cap5hCalibratedCycle,
		&ps.Cap7dCalibratedCycle,
		&ps.CycleStartOverride,
		&ps.Reset30dAt,
		&ps.Reset30dReason,
		&ps.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &ps, nil
}

func poolForWeeklyBucket(bucketID string) (string, bool) {
	switch strings.TrimSpace(bucketID) {
	case "gemini-weekly":
		return pricing.PoolGemini, true
	case "3p-weekly":
		return pricing.PoolClaudeGPT, true
	default:
		return "", false
	}
}

func setPool30dResetTx(ctx context.Context, tx *sql.Tx, carpoolID int64, pool, resetAt, reason, nowStr string) error {
	def5h, def7d, def30d := defaultCapsForPool(pool)
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO pool_settings(
			carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
			cap_5h_calibrated, cap_7d_calibrated,
			cap_5h_prev_calibrated, cap_7d_prev_calibrated,
			cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
			cycle_start_override, reset_30d_at, reset_30d_reason, updated_at
		) VALUES(?, ?, ?, ?, ?, 0, 0, 0, 0, '', '', '', '', '', ?)
	`, carpoolID, pool, def5h, def7d, def30d, nowStr); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE pool_settings
		SET reset_30d_at=?, reset_30d_reason=?, updated_at=?
		WHERE carpool_id=? AND pool=?
	`, strings.TrimSpace(resetAt), strings.TrimSpace(reason), nowStr, carpoolID, pool)
	return err
}

func (s *ServerStore) ListPoolSettingsContext(ctx context.Context, carpoolID int64) ([]PoolSetting, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
		       cap_5h_calibrated, cap_7d_calibrated,
		       cap_5h_prev_calibrated, cap_7d_prev_calibrated,
		       cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
		       cycle_start_override, reset_30d_at, reset_30d_reason, updated_at
		FROM pool_settings WHERE carpool_id=? ORDER BY pool ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PoolSetting, 0)
	for rows.Next() {
		ps, err := scanPoolSetting(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *ps)
	}
	return out, rows.Err()
}

func (s *ServerStore) UpsertPoolSetting(carpoolID int64, ps PoolSetting) (*PoolSetting, error) {
	pool := strings.ToLower(strings.TrimSpace(ps.Pool))
	if pool != pricing.PoolGemini && pool != pricing.PoolClaudeGPT {
		return nil, ErrInvalidPool
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(`
		INSERT INTO pool_settings(
			carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
			cap_5h_calibrated, cap_7d_calibrated,
			cap_5h_prev_calibrated, cap_7d_prev_calibrated,
			cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
			cycle_start_override, reset_30d_at, reset_30d_reason, updated_at
		)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(carpool_id, pool) DO UPDATE SET
			cap_5h_usd=excluded.cap_5h_usd,
			cap_7d_usd=excluded.cap_7d_usd,
			cap_30d_usd=excluded.cap_30d_usd,
			cap_5h_calibrated=CASE WHEN excluded.cap_5h_calibrated > 0 THEN excluded.cap_5h_calibrated ELSE pool_settings.cap_5h_calibrated END,
			cap_7d_calibrated=CASE WHEN excluded.cap_7d_calibrated > 0 THEN excluded.cap_7d_calibrated ELSE pool_settings.cap_7d_calibrated END,
			cap_5h_prev_calibrated=CASE WHEN excluded.cap_5h_calibrated > 0 THEN excluded.cap_5h_prev_calibrated ELSE pool_settings.cap_5h_prev_calibrated END,
			cap_7d_prev_calibrated=CASE WHEN excluded.cap_7d_calibrated > 0 THEN excluded.cap_7d_prev_calibrated ELSE pool_settings.cap_7d_prev_calibrated END,
			cap_5h_calibrated_cycle=CASE WHEN excluded.cap_5h_calibrated > 0 THEN excluded.cap_5h_calibrated_cycle ELSE pool_settings.cap_5h_calibrated_cycle END,
			cap_7d_calibrated_cycle=CASE WHEN excluded.cap_7d_calibrated > 0 THEN excluded.cap_7d_calibrated_cycle ELSE pool_settings.cap_7d_calibrated_cycle END,
			cycle_start_override=excluded.cycle_start_override,
			updated_at=excluded.updated_at
	`, carpoolID, pool, maxZeroFloat(ps.Cap5hUSD), maxZeroFloat(ps.Cap7dUSD), maxZeroFloat(ps.Cap30dUSD),
		maxZeroFloat(ps.Cap5hCalibrated), maxZeroFloat(ps.Cap7dCalibrated),
		maxZeroFloat(ps.Cap5hPrevCalibrated), maxZeroFloat(ps.Cap7dPrevCalibrated),
		strings.TrimSpace(ps.Cap5hCalibratedCycle), strings.TrimSpace(ps.Cap7dCalibratedCycle),
		strings.TrimSpace(ps.CycleStartOverride), strings.TrimSpace(ps.Reset30dAt), strings.TrimSpace(ps.Reset30dReason), now)
	if err != nil {
		return nil, err
	}
	return scanPoolSetting(s.db.QueryRow(`
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
		       cap_5h_calibrated, cap_7d_calibrated,
		       cap_5h_prev_calibrated, cap_7d_prev_calibrated,
		       cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
		       cycle_start_override, reset_30d_at, reset_30d_reason, updated_at
		FROM pool_settings WHERE carpool_id=? AND pool=?
	`, carpoolID, pool))
}

func (s *ServerStore) RecordCalibratedPoolCap(carpoolID int64, pool, windowKey, cycleKey string, liveCap, calOffUsed float64) error {
	return s.RecordCalibratedPoolCapContext(context.Background(), carpoolID, pool, windowKey, cycleKey, liveCap, calOffUsed)
}

func (s *ServerStore) RecordCalibratedPoolCapContext(ctx context.Context, carpoolID int64, pool, windowKey, cycleKey string, liveCap, calOffUsed float64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p := strings.ToLower(strings.TrimSpace(pool))
	if p != pricing.PoolGemini && p != pricing.PoolClaudeGPT {
		return ErrInvalidPool
	}
	wk := strings.ToLower(strings.TrimSpace(windowKey))
	if wk != "5h" && wk != "7d" {
		return ErrInvalidWindowKey
	}
	ck := strings.TrimSpace(cycleKey)
	if ck == "" {
		return errors.New("周期标识不能为空")
	}
	if math.IsNaN(liveCap) || math.IsInf(liveCap, 0) || liveCap < 1.0 || liveCap > 1_000_000.0 {
		return errors.New("实测容量必须为 [1, 1000000] 范围内的有限数值")
	}
	if math.IsNaN(calOffUsed) || math.IsInf(calOffUsed, 0) || calOffUsed+1e-9 < 0.05 || calOffUsed > 1.0+1e-9 {
		return errors.New("样本消耗占比必须在 [5%, 100%] 范围内")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	def5h, def7d, def30d := defaultCapsForPool(p)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO pool_settings(
			carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
			cap_5h_calibrated, cap_7d_calibrated,
			cap_5h_prev_calibrated, cap_7d_prev_calibrated,
			cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
			cycle_start_override, updated_at
		) VALUES(?, ?, ?, ?, ?, 0, 0, 0, 0, '', '', '', ?)
	`, carpoolID, p, def5h, def7d, def30d, now); err != nil {
		return err
	}

	var refCap, curCal, curPrev float64
	var curCycle string
	if wk == "5h" {
		err = tx.QueryRowContext(ctx, `
			SELECT cap_5h_usd, cap_5h_calibrated, cap_5h_prev_calibrated, cap_5h_calibrated_cycle
			FROM pool_settings WHERE carpool_id=? AND pool=?
		`, carpoolID, p).Scan(&refCap, &curCal, &curPrev, &curCycle)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT cap_7d_usd, cap_7d_calibrated, cap_7d_prev_calibrated, cap_7d_calibrated_cycle
			FROM pool_settings WHERE carpool_id=? AND pool=?
		`, carpoolID, p).Scan(&refCap, &curCal, &curPrev, &curCycle)
	}
	if err != nil {
		return err
	}

	minCap := minPersistedPoolCapUSD(wk, refCap)
	if liveCap < minCap {
		return fmt.Errorf("实测容量 %.2f 低于当前池合理下限 %.2f，拒绝持久化异常校准值", liveCap, minCap)
	}

	newPrev := curPrev
	newCycle := curCycle
	if curCycle != ck {
		newPrev = curCal
		newCycle = ck
	}
	// 丢弃历史残留的极端失真基线，避免新周期 EMA 融合被旧脏值拉低。
	if newPrev < minCap || newPrev > 1_000_000.0 {
		newPrev = 0
	}
	var newCal float64
	if newPrev > 0 {
		if (liveCap/newPrev >= 2.5 || newPrev/liveCap >= 2.5) && calOffUsed+1e-9 >= 0.15 {
			newCal = liveCap
			newPrev = 0
		} else {
			newCal = 0.35*newPrev + 0.65*liveCap
		}
	} else {
		newCal = liveCap
	}

	if curCycle == newCycle && math.Abs(curCal-newCal) <= 1e-9 && math.Abs(curPrev-newPrev) <= 1e-9 {
		return tx.Commit()
	}

	if wk == "5h" {
		_, err = tx.ExecContext(ctx, `
			UPDATE pool_settings
			SET cap_5h_calibrated=?, cap_5h_prev_calibrated=?, cap_5h_calibrated_cycle=?, updated_at=?
			WHERE carpool_id=? AND pool=?
		`, newCal, newPrev, newCycle, now, carpoolID, p)
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE pool_settings
			SET cap_7d_calibrated=?, cap_7d_prev_calibrated=?, cap_7d_calibrated_cycle=?, updated_at=?
			WHERE carpool_id=? AND pool=?
		`, newCal, newPrev, newCycle, now, carpoolID, p)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func minPersistedPoolCapUSD(windowKey string, refCap float64) float64 {
	floor := 1.0
	if refCap > 0 && !math.IsNaN(refCap) && !math.IsInf(refCap, 0) {
		ratioFloor := refCap * 0.25
		ceiling := 30.0
		if strings.EqualFold(strings.TrimSpace(windowKey), "5h") {
			ceiling = 10.0
		}
		if ratioFloor > ceiling {
			ratioFloor = ceiling
		}
		if ratioFloor > floor {
			floor = ratioFloor
		}
	}
	return floor
}

func (s *ServerStore) ClearPoolCalibratedCap(carpoolID int64, pool string) (*PoolSetting, error) {
	p := strings.ToLower(strings.TrimSpace(pool))
	if p != pricing.PoolGemini && p != pricing.PoolClaudeGPT {
		return nil, ErrInvalidPool
	}
	now := time.Now().UTC().Format(time.RFC3339)
	def5h, def7d, def30d := defaultCapsForPool(p)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO pool_settings(
			carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
			cap_5h_calibrated, cap_7d_calibrated,
			cap_5h_prev_calibrated, cap_7d_prev_calibrated,
			cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
			cycle_start_override, updated_at
		) VALUES(?, ?, ?, ?, ?, 0, 0, 0, 0, '', '', '', ?)
	`, carpoolID, p, def5h, def7d, def30d, now); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`
		UPDATE pool_settings
		SET cap_5h_calibrated=0, cap_7d_calibrated=0,
		    cap_5h_prev_calibrated=0, cap_7d_prev_calibrated=0,
		    cap_5h_calibrated_cycle='', cap_7d_calibrated_cycle='',
		    updated_at=?
		WHERE carpool_id=? AND pool=?
	`, now, carpoolID, p); err != nil {
		return nil, err
	}
	out, err := scanPoolSetting(tx.QueryRow(`
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
		       cap_5h_calibrated, cap_7d_calibrated,
		       cap_5h_prev_calibrated, cap_7d_prev_calibrated,
		       cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
		       cycle_start_override, reset_30d_at, reset_30d_reason, updated_at
		FROM pool_settings WHERE carpool_id=? AND pool=?
	`, carpoolID, p))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ServerStore) SetPool30dCycleResetContext(ctx context.Context, carpoolID int64, pool string, resetAt time.Time, reason string) (*PoolSetting, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p := strings.ToLower(strings.TrimSpace(pool))
	if p != pricing.PoolGemini && p != pricing.PoolClaudeGPT {
		return nil, ErrInvalidPool
	}
	if resetAt.IsZero() {
		return nil, errors.New("重置时间不能为空")
	}
	resetUTC := resetAt.UTC()
	nowUTC := time.Now().UTC()
	if resetUTC.After(nowUTC.Add(MaxSnapshotSkew)) {
		return nil, errors.New("重置时间不能晚于当前时间")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = QuotaResetReasonManual
	}
	if reason != QuotaResetReasonManual && reason != QuotaResetReasonOfficialRefill {
		return nil, errors.New("无效的重置原因")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	nowStr := nowUTC.Format(time.RFC3339Nano)
	if err := setPool30dResetTx(ctx, tx, carpoolID, p, resetUTC.Format(time.RFC3339Nano), reason, nowStr); err != nil {
		return nil, err
	}
	out, err := scanPoolSetting(tx.QueryRowContext(ctx, `
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
		       cap_5h_calibrated, cap_7d_calibrated,
		       cap_5h_prev_calibrated, cap_7d_prev_calibrated,
		       cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
		       cycle_start_override, reset_30d_at, reset_30d_reason, updated_at
		FROM pool_settings WHERE carpool_id=? AND pool=?
	`, carpoolID, p))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ServerStore) ClearPool30dCycleResetContext(ctx context.Context, carpoolID int64, pool string) (*PoolSetting, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p := strings.ToLower(strings.TrimSpace(pool))
	if p != pricing.PoolGemini && p != pricing.PoolClaudeGPT {
		return nil, ErrInvalidPool
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if err := setPool30dResetTx(ctx, tx, carpoolID, p, "", "", nowStr); err != nil {
		return nil, err
	}
	out, err := scanPoolSetting(tx.QueryRowContext(ctx, `
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_30d_usd,
		       cap_5h_calibrated, cap_7d_calibrated,
		       cap_5h_prev_calibrated, cap_7d_prev_calibrated,
		       cap_5h_calibrated_cycle, cap_7d_calibrated_cycle,
		       cycle_start_override, reset_30d_at, reset_30d_reason, updated_at
		FROM pool_settings WHERE carpool_id=? AND pool=?
	`, carpoolID, p))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ServerStore) ListMemberQuotaOverrides(carpoolID, memberID int64) ([]MemberQuotaOverride, error) {
	return s.ListMemberQuotaOverridesContext(context.Background(), carpoolID, memberID)
}

func (s *ServerStore) ListMemberQuotaOverridesContext(ctx context.Context, carpoolID, memberID int64) ([]MemberQuotaOverride, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	q := `SELECT id, carpool_id, member_id, pool, window_key, quota_pct, updated_at FROM member_quota_overrides WHERE carpool_id=?`
	args := []any{carpoolID}
	if memberID > 0 {
		q += ` AND member_id=?`
		args = append(args, memberID)
	}
	q += ` ORDER BY member_id ASC, pool ASC, window_key ASC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MemberQuotaOverride, 0)
	for rows.Next() {
		var o MemberQuotaOverride
		if err := rows.Scan(&o.ID, &o.CarpoolID, &o.MemberID, &o.Pool, &o.WindowKey, &o.QuotaPct, &o.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *ServerStore) SetMemberQuotaOverrides(carpoolID, memberID int64, items []MemberQuotaOverride) error {
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := validateMemberInCarpoolTx(tx, carpoolID, memberID); err != nil {
		return err
	}
	for _, it := range items {
		pool := strings.ToLower(strings.TrimSpace(it.Pool))
		if pool != pricing.PoolGemini && pool != pricing.PoolClaudeGPT {
			return ErrInvalidPool
		}
		wk := strings.ToLower(strings.TrimSpace(it.WindowKey))
		if wk != "5h" && wk != "7d" && wk != "30d" {
			return ErrInvalidWindowKey
		}
		if it.QuotaPct < 0 {
			if _, err = tx.Exec(`
				DELETE FROM member_quota_overrides WHERE carpool_id=? AND member_id=? AND pool=? AND window_key=?
			`, carpoolID, memberID, pool, wk); err != nil {
				return err
			}
			continue
		}
		pct := it.QuotaPct
		if pct > 100 {
			pct = 100
		}
		if _, err = tx.Exec(`
			INSERT INTO member_quota_overrides(carpool_id, member_id, pool, window_key, quota_pct, updated_at)
			VALUES(?, ?, ?, ?, ?, ?)
			ON CONFLICT(carpool_id, member_id, pool, window_key) DO UPDATE SET
				quota_pct=excluded.quota_pct,
				updated_at=excluded.updated_at
		`, carpoolID, memberID, pool, wk, pct, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scanLimitRule(sc interface{ Scan(dest ...any) error }) (*LimitRule, error) {
	var r LimitRule
	var enabled int
	if err := sc.Scan(&r.ID, &r.CarpoolID, &r.MemberID, &r.Name, &r.Pool, &r.WindowType, &r.WindowSeconds, &r.Basis, &r.ReferenceWindow, &r.WarnPct, &r.LimitPct, &r.CooldownMinutes, &enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	r.Enabled = enabled == 1
	return &r, nil
}

func normalizeAndValidateLimitRule(r *LimitRule) error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return errors.New("规则名称不能为空")
	}
	switch strings.ToLower(strings.TrimSpace(r.Pool)) {
	case pricing.PoolGemini:
		r.Pool = pricing.PoolGemini
	case pricing.PoolClaudeGPT, "3p":
		r.Pool = pricing.PoolClaudeGPT
	default:
		r.Pool = pricing.PoolAll
	}
	if strings.ToLower(strings.TrimSpace(r.WindowType)) == "rolling" {
		r.WindowType = "rolling"
	} else {
		r.WindowType = "calendar_day"
	}
	if r.WindowSeconds <= 0 {
		r.WindowSeconds = 86400
	}
	if r.WindowSeconds < MinRuleWindowSeconds {
		r.WindowSeconds = MinRuleWindowSeconds
	}
	if r.WindowSeconds > MaxRuleWindowSeconds {
		r.WindowSeconds = MaxRuleWindowSeconds
	}
	if strings.ToLower(strings.TrimSpace(r.Basis)) == "pool" {
		r.Basis = "pool"
	} else {
		r.Basis = "member_quota"
	}
	switch strings.ToLower(strings.TrimSpace(r.ReferenceWindow)) {
	case "5h":
		r.ReferenceWindow = "5h"
	case "30d":
		r.ReferenceWindow = "30d"
	default:
		r.ReferenceWindow = "7d"
	}
	if math.IsNaN(r.WarnPct) || math.IsInf(r.WarnPct, 0) || math.IsNaN(r.LimitPct) || math.IsInf(r.LimitPct, 0) {
		return ErrInvalidRuleConfig
	}
	if r.WarnPct < 0 || r.LimitPct < 0 {
		return errors.New("预警与上限阈值不能为负数")
	}
	if r.WarnPct == 0 && r.LimitPct == 0 {
		return errors.New("预警阈值与上限阈值至少需设置一项大于 0（0 表示禁用该档）")
	}
	if r.WarnPct > 0 && r.LimitPct > 0 && r.WarnPct > r.LimitPct {
		return errors.New("预警阈值不能大于上限阈值")
	}
	if r.CooldownMinutes < 0 {
		r.CooldownMinutes = 0
	}
	if r.CooldownMinutes > MaxCooldownMinutes {
		r.CooldownMinutes = MaxCooldownMinutes
	}
	return nil
}

func (s *ServerStore) ListLimitRules(carpoolID int64) ([]LimitRule, error) {
	return s.ListLimitRulesContext(context.Background(), carpoolID)
}

func (s *ServerStore) ListLimitRulesContext(ctx context.Context, carpoolID int64) ([]LimitRule, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, carpool_id, member_id, name, pool, window_type, window_seconds, basis, reference_window, warn_pct, limit_pct, cooldown_minutes, enabled, created_at, updated_at
		FROM limit_rules WHERE carpool_id=? ORDER BY id ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LimitRule, 0)
	for rows.Next() {
		r, err := scanLimitRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *ServerStore) CreateLimitRule(carpoolID int64, r LimitRule) (*LimitRule, error) {
	if err := normalizeAndValidateLimitRule(&r); err != nil {
		return nil, err
	}
	enabledInt := 0
	if r.Enabled {
		enabledInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if r.MemberID > 0 {
		if err := validateMemberInCarpoolTx(tx, carpoolID, r.MemberID); err != nil {
			return nil, err
		}
	} else {
		r.MemberID = 0
	}
	res, err := tx.Exec(`
		INSERT INTO limit_rules(
			carpool_id, member_id, name, pool, window_type, window_seconds, basis, reference_window, warn_pct, limit_pct, cooldown_minutes, enabled, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, carpoolID, r.MemberID, r.Name, r.Pool, r.WindowType, r.WindowSeconds, r.Basis, r.ReferenceWindow, r.WarnPct, r.LimitPct, r.CooldownMinutes, enabledInt, now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	out, err := scanLimitRule(tx.QueryRow(`
		SELECT id, carpool_id, member_id, name, pool, window_type, window_seconds, basis, reference_window, warn_pct, limit_pct, cooldown_minutes, enabled, created_at, updated_at
		FROM limit_rules WHERE carpool_id=? AND id=?
	`, carpoolID, id))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ServerStore) UpdateLimitRule(carpoolID, ruleID int64, r LimitRule) (*LimitRule, error) {
	if err := normalizeAndValidateLimitRule(&r); err != nil {
		return nil, err
	}
	enabledInt := 0
	if r.Enabled {
		enabledInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if r.MemberID > 0 {
		if err := validateMemberInCarpoolTx(tx, carpoolID, r.MemberID); err != nil {
			return nil, err
		}
	} else {
		r.MemberID = 0
	}
	res, err := tx.Exec(`
		UPDATE limit_rules
		SET member_id=?, name=?, pool=?, window_type=?, window_seconds=?, basis=?, reference_window=?, warn_pct=?, limit_pct=?, cooldown_minutes=?, enabled=?, updated_at=?
		WHERE carpool_id=? AND id=?
	`, r.MemberID, r.Name, r.Pool, r.WindowType, r.WindowSeconds, r.Basis, r.ReferenceWindow, r.WarnPct, r.LimitPct, r.CooldownMinutes, enabledInt, now, carpoolID, ruleID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrRuleNotFound
	}
	out, err := scanLimitRule(tx.QueryRow(`
		SELECT id, carpool_id, member_id, name, pool, window_type, window_seconds, basis, reference_window, warn_pct, limit_pct, cooldown_minutes, enabled, created_at, updated_at
		FROM limit_rules WHERE carpool_id=? AND id=?
	`, carpoolID, ruleID))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ServerStore) DeleteLimitRule(carpoolID, ruleID int64) error {
	res, err := s.db.Exec(`DELETE FROM limit_rules WHERE carpool_id=? AND id=?`, carpoolID, ruleID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrRuleNotFound
	}
	return nil
}

func parseStrictRFC3339UTC(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, ErrInvalidTimestamp
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, ErrInvalidTimestamp
}

func bucketDurationForID(bucketID string) time.Duration {
	if strings.HasSuffix(bucketID, "-5h") {
		return 5 * time.Hour
	}
	return 7 * 24 * time.Hour
}

func (s *ServerStore) UpsertQuotaSnapshot(carpoolID int64, rec scanner.OfficialQuotaRecord, source string, reportedByMemberID int64) error {
	return s.UpsertQuotaSnapshotContext(context.Background(), carpoolID, rec, source, reportedByMemberID)
}

func (s *ServerStore) UpsertQuotaSnapshotContext(ctx context.Context, carpoolID int64, rec scanner.OfficialQuotaRecord, source string, reportedByMemberID int64) error {
	_, err := s.UpsertQuotaSnapshotDetailedContext(ctx, carpoolID, rec, source, reportedByMemberID, QuotaSnapshotUpsertOptions{})
	return err
}

func (s *ServerStore) UpsertQuotaSnapshotDetailedContext(ctx context.Context, carpoolID int64, rec scanner.OfficialQuotaRecord, source string, reportedByMemberID int64, opts QuotaSnapshotUpsertOptions) (QuotaSnapshotUpsertResult, error) {
	res := QuotaSnapshotUpsertResult{}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	bucketID := strings.TrimSpace(rec.BucketID)
	if !IsValidOfficialQuotaBucket(bucketID) {
		return res, fmt.Errorf("不支持的配额桶: %s", bucketID)
	}
	if math.IsNaN(rec.RemainingFraction) || math.IsInf(rec.RemainingFraction, 0) || rec.RemainingFraction < 0 || rec.RemainingFraction > 1 {
		return res, errors.New("无效的剩余比例（需在 0–1 之间）")
	}
	src := strings.ToLower(strings.TrimSpace(source))
	if src != QuotaSourceCLI && src != QuotaSourceManual && src != QuotaSourceTG {
		src = QuotaSourceManual
	}
	nowUTC := opts.NowUTC.UTC()
	if nowUTC.IsZero() {
		nowUTC = s.nowUTC()
	}
	var obsTime time.Time
	var err error
	if strings.TrimSpace(rec.ObservedAt) == "" {
		obsTime = nowUTC
	} else {
		obsTime, err = parseStrictRFC3339UTC(rec.ObservedAt)
		if err != nil {
			return res, fmt.Errorf("observed_at %w", err)
		}
	}
	if obsTime.After(nowUTC.Add(MaxSnapshotSkew)) {
		return res, fmt.Errorf("observed_at 超出允许的未来时钟偏差 (%v)", MaxSnapshotSkew)
	}
	bucketDur := bucketDurationForID(bucketID)
	var resetTime time.Time
	hasReset := false
	if strings.TrimSpace(rec.ResetTime) != "" {
		resetTime, err = parseStrictRFC3339UTC(rec.ResetTime)
		if err != nil {
			return res, fmt.Errorf("reset_time %w", err)
		}
		if !resetTime.After(obsTime) {
			return res, errors.New("reset_time 必须晚于 observed_at")
		}
		if !opts.AllowLegacyResetTime && resetTime.After(obsTime.Add(bucketDur+MaxSnapshotSkew)) {
			return res, fmt.Errorf("reset_time 超出该配额桶合理周期上限 (%v)", bucketDur)
		}
		hasReset = true
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()

	if reportedByMemberID > 0 {
		if err := validateMemberInCarpoolTxContext(ctx, tx, carpoolID, reportedByMemberID); err != nil {
			return res, err
		}
	} else {
		reportedByMemberID = 0
	}

	var curRF, curPrevRF, curDetectedResetRF float64
	var curReset, curObs, curPrevObs, curDetectedResetAt, curResetReason string
	err = tx.QueryRowContext(ctx, `
		SELECT remaining_fraction, prev_remaining_fraction, prev_observed_at, reset_time, observed_at, detected_reset_at, reset_reason, detected_reset_remaining_fraction
		FROM official_quota_snapshots WHERE carpool_id=? AND bucket_id=?
	`, carpoolID, bucketID).Scan(&curRF, &curPrevRF, &curPrevObs, &curReset, &curObs, &curDetectedResetAt, &curResetReason, &curDetectedResetRF)

	prevRF := -1.0
	prevObs := ""
	resetStr := ""
	if hasReset {
		resetStr = resetTime.Format(time.RFC3339Nano)
	}

	hasExistingRow := false
	var curObsTime time.Time
	var curObsErr error
	var curResetTime time.Time
	hasCurReset := false
	if err == nil {
		hasExistingRow = true
		curObsTime, curObsErr = parseStrictRFC3339UTC(curObs)
		if curObsErr == nil && !obsTime.After(curObsTime) {
			return res, ErrStaleQuotaSnapshot
		}
		if strings.TrimSpace(curReset) != "" {
			if crt, pErr := parseStrictRFC3339UTC(curReset); pErr == nil {
				curResetTime = crt
				hasCurReset = true
			}
		}
		// 若 manual/tg 未提供 reset_time，仅当已有 reset_time 未过期且在合理桶周期上限内时继承。
		if !hasReset && (src == QuotaSourceManual || src == QuotaSourceTG) && hasCurReset &&
			curResetTime.After(obsTime) && !curResetTime.After(obsTime.Add(bucketDur+MaxSnapshotSkew)) {
			resetTime = curResetTime
			resetStr = curResetTime.Format(time.RFC3339Nano)
			hasReset = true
		}
		// 仅当双方观测均落在同一有效周期 [reset - bucketDur, reset] 内且 reset 未过期时视为同一周期。
		sameCycle := false
		if hasReset && hasCurReset && curObsErr == nil && curResetTime.After(obsTime) && curResetTime.Equal(resetTime) {
			cycleStart := resetTime.Add(-bucketDur)
			curInCycle := !curObsTime.Before(cycleStart) && !curObsTime.After(resetTime)
			newInCycle := !obsTime.Before(cycleStart) && !obsTime.After(resetTime)
			sameCycle = curInCycle && newInCycle
		}
		if sameCycle && rec.RemainingFraction < curRF {
			prevRF = curRF
			prevObs = curObs
		} else {
			prevRF = -1.0
			prevObs = ""
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return res, err
	}

	// 计算本周期自然起点（未截断前），用于锚点有效期与自动检测判定。
	baseStart := obsTime.Add(-bucketDur)
	if hasReset {
		baseStart = resetTime.Add(-bucketDur)
	}

	nextDetectedResetAt := ""
	nextResetReason := ""
	nextDetectedResetRF := -1.0
	if hasExistingRow {
		nextDetectedResetAt = curDetectedResetAt
		nextResetReason = curResetReason
		nextDetectedResetRF = curDetectedResetRF
	}

	// 区分「真实自然跨周期轮转」与「周期中段 reset_time 前移 + 明显回满跳变」：
	// 若旧周期已接近或超过截止时间，或新周期自然起点已晚于旧观测（自然排除重置前花费），
	// 则视为真实自然轮转，清理旧锚点且不得触发自动重置。
	// 若仍在旧周期中段且 baseStart <= curObsTime（新周期回溯窗口仍会拉回旧花费），
	// 则在无回满跳变时仍清理旧锚点（保持既有行为），在满足 CLI 回满条件时允许触发 official_refill。
	resetTimeAdvanced := hasReset && hasCurReset && resetTime.After(curResetTime.Add(ResetTimeAdvanceThreshold))
	blankResetAfterDeadline := !hasReset && hasCurReset && !obsTime.Before(curResetTime)
	oldCycleEnded := hasCurReset && !obsTime.Before(curResetTime.Add(-ResetTimeAdvanceThreshold))
	baseStartPastCurObs := curObsErr == nil && baseStart.After(curObsTime)
	midCycleResetShift := resetTimeAdvanced && !oldCycleEnded && !baseStartPastCurObs
	trueRollover := blankResetAfterDeadline || (resetTimeAdvanced && !midCycleResetShift)
	if trueRollover || resetTimeAdvanced {
		nextDetectedResetAt = ""
		nextResetReason = ""
		nextDetectedResetRF = -1.0
	}
	// 当旧周期已越过 curResetTime 且新快照因尚未消耗而不带 reset_time（如 100% 满额待启）时，
	// 以旧周期截止时刻 curResetTime 作为新周期统计起点锚点（不视为中段官方回满，不触发 30d 归零或通知），
	// 直到后续首笔消耗带上新 reset_time（其 baseStart >= curResetTime）后自动清除。
	if blankResetAfterDeadline && !opts.ForceResetAnchor && curResetTime.After(baseStart) {
		nextDetectedResetAt = curResetTime.Format(time.RFC3339Nano)
		nextResetReason = QuotaResetReasonOfficialRollover
		nextDetectedResetRF = 1.0
	}
	if nextDetectedResetAt != "" {
		if detT, dErr := parseStrictRFC3339UTC(nextDetectedResetAt); dErr != nil || !detT.After(baseStart) {
			nextDetectedResetAt = ""
			nextResetReason = ""
			nextDetectedResetRF = -1.0
		}
	}

	autoReset := false
	if opts.ForceResetAnchor {
		nextDetectedResetAt = obsTime.Format(time.RFC3339Nano)
		nextResetReason = QuotaResetReasonManual
		nextDetectedResetRF = normalizeResetBaselineFraction(rec.RemainingFraction)
		prevRF = -1.0
		prevObs = ""
	} else if src == QuotaSourceCLI && hasExistingRow && curObsErr == nil &&
		rec.RemainingFraction+autoResetFloatEpsilon >= AutoResetMinRemainingFraction &&
		(rec.RemainingFraction-curRF)+autoResetFloatEpsilon >= AutoResetMinJumpFraction &&
		!trueRollover &&
		!curObsTime.Before(baseStart) {
		nextDetectedResetAt = obsTime.Format(time.RFC3339Nano)
		nextResetReason = QuotaResetReasonOfficialRefill
		nextDetectedResetRF = normalizeResetBaselineFraction(rec.RemainingFraction)
		prevRF = -1.0
		prevObs = ""
		autoReset = true
		res.PrevRemainingFraction = curRF
		res.NewRemainingFraction = rec.RemainingFraction
	}
	res.AutoResetTriggered = autoReset
	res.DetectedResetAt = nextDetectedResetAt
	res.ResetReason = nextResetReason
	if !autoReset {
		res.PrevRemainingFraction = curRF
		res.NewRemainingFraction = rec.RemainingFraction
	}

	obsStr := obsTime.Format(time.RFC3339Nano)
	nowStr := nowUTC.Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO official_quota_snapshots(
			carpool_id, bucket_id, remaining_fraction, prev_remaining_fraction, prev_observed_at,
			reset_time, observed_at, source, reported_by_member_id, updated_at, detected_reset_at, reset_reason, detected_reset_remaining_fraction
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(carpool_id, bucket_id) DO UPDATE SET
			remaining_fraction=excluded.remaining_fraction,
			prev_remaining_fraction=excluded.prev_remaining_fraction,
			prev_observed_at=excluded.prev_observed_at,
			reset_time=excluded.reset_time,
			observed_at=excluded.observed_at,
			source=excluded.source,
			reported_by_member_id=excluded.reported_by_member_id,
			updated_at=excluded.updated_at,
			detected_reset_at=excluded.detected_reset_at,
			reset_reason=excluded.reset_reason,
			detected_reset_remaining_fraction=excluded.detected_reset_remaining_fraction
	`, carpoolID, bucketID, rec.RemainingFraction, prevRF, prevObs, resetStr, obsStr, src, reportedByMemberID, nowStr, nextDetectedResetAt, nextResetReason, nextDetectedResetRF)
	if err != nil {
		return res, err
	}
	if (opts.ForceResetAnchor || autoReset) && nextDetectedResetAt != "" {
		if pool, ok := poolForWeeklyBucket(bucketID); ok {
			if err := setPool30dResetTx(ctx, tx, carpoolID, pool, nextDetectedResetAt, nextResetReason, nowStr); err != nil {
				return res, err
			}
		}
	}
	return res, tx.Commit()
}

func (s *ServerStore) ListQuotaSnapshots(carpoolID int64) ([]QuotaSnapshot, error) {
	return s.ListQuotaSnapshotsContext(context.Background(), carpoolID)
}

func (s *ServerStore) ListQuotaSnapshotsContext(ctx context.Context, carpoolID int64) ([]QuotaSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT carpool_id, bucket_id, remaining_fraction, prev_remaining_fraction, prev_observed_at, reset_time, observed_at, source, reported_by_member_id, updated_at, detected_reset_at, reset_reason, detected_reset_remaining_fraction
		FROM official_quota_snapshots WHERE carpool_id=? ORDER BY bucket_id ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]QuotaSnapshot, 0)
	for rows.Next() {
		var qs QuotaSnapshot
		if err := rows.Scan(&qs.CarpoolID, &qs.BucketID, &qs.RemainingFraction, &qs.PrevRemainingFraction, &qs.PrevObservedAt, &qs.ResetTime, &qs.ObservedAt, &qs.Source, &qs.ReportedByMemberID, &qs.UpdatedAt, &qs.DetectedResetAt, &qs.ResetReason, &qs.DetectedResetRemainingFraction); err != nil {
			return nil, err
		}
		out = append(out, qs)
	}
	return out, rows.Err()
}

func getQuotaSnapshotTxContext(ctx context.Context, tx *sql.Tx, carpoolID int64, bucketID string) (*QuotaSnapshot, error) {
	var qs QuotaSnapshot
	err := tx.QueryRowContext(ctx, `
		SELECT carpool_id, bucket_id, remaining_fraction, prev_remaining_fraction, prev_observed_at, reset_time, observed_at, source, reported_by_member_id, updated_at, detected_reset_at, reset_reason, detected_reset_remaining_fraction
		FROM official_quota_snapshots WHERE carpool_id=? AND bucket_id=?
	`, carpoolID, bucketID).Scan(&qs.CarpoolID, &qs.BucketID, &qs.RemainingFraction, &qs.PrevRemainingFraction, &qs.PrevObservedAt, &qs.ResetTime, &qs.ObservedAt, &qs.Source, &qs.ReportedByMemberID, &qs.UpdatedAt, &qs.DetectedResetAt, &qs.ResetReason, &qs.DetectedResetRemainingFraction)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrQuotaSnapshotNotFound
		}
		return nil, err
	}
	return &qs, nil
}

func (s *ServerStore) SetQuotaSnapshotCycleReset(carpoolID int64, bucketID string, resetAt time.Time, reason string) (*QuotaSnapshot, error) {
	return s.SetQuotaSnapshotCycleResetContext(context.Background(), carpoolID, bucketID, resetAt, reason)
}

func (s *ServerStore) SetQuotaSnapshotCycleResetContext(ctx context.Context, carpoolID int64, bucketID string, resetAt time.Time, reason string) (*QuotaSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	bucketID = strings.TrimSpace(bucketID)
	if !IsValidOfficialQuotaBucket(bucketID) {
		return nil, fmt.Errorf("不支持的配额桶: %s", bucketID)
	}
	if resetAt.IsZero() {
		return nil, errors.New("重置时间不能为空")
	}
	resetUTC := resetAt.UTC()
	nowUTC := time.Now().UTC()
	if resetUTC.After(nowUTC.Add(MaxSnapshotSkew)) {
		return nil, errors.New("重置时间不能晚于当前时间")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = QuotaResetReasonManual
	}
	if reason != QuotaResetReasonManual && reason != QuotaResetReasonOfficialRefill {
		return nil, errors.New("无效的重置原因")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var curRF float64
	err = tx.QueryRowContext(ctx, `SELECT remaining_fraction FROM official_quota_snapshots WHERE carpool_id=? AND bucket_id=?`, carpoolID, bucketID).Scan(&curRF)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrQuotaSnapshotNotFound
	}
	if err != nil {
		return nil, err
	}

	baselineRF := normalizeResetBaselineFraction(curRF)
	nowStr := nowUTC.Format(time.RFC3339Nano)
	resetAnchorStr := resetUTC.Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `
		UPDATE official_quota_snapshots
		SET detected_reset_at=?, reset_reason=?, detected_reset_remaining_fraction=?, prev_remaining_fraction=-1.0, prev_observed_at='', updated_at=?
		WHERE carpool_id=? AND bucket_id=?
	`, resetAnchorStr, reason, baselineRF, nowStr, carpoolID, bucketID); err != nil {
		return nil, err
	}
	if pool, ok := poolForWeeklyBucket(bucketID); ok {
		if err := setPool30dResetTx(ctx, tx, carpoolID, pool, resetAnchorStr, reason, nowStr); err != nil {
			return nil, err
		}
	}
	snap, err := getQuotaSnapshotTxContext(ctx, tx, carpoolID, bucketID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return snap, nil
}

func (s *ServerStore) ClearQuotaSnapshotCycleReset(carpoolID int64, bucketID string) (*QuotaSnapshot, error) {
	return s.ClearQuotaSnapshotCycleResetContext(context.Background(), carpoolID, bucketID)
}

func (s *ServerStore) ClearQuotaSnapshotCycleResetContext(ctx context.Context, carpoolID int64, bucketID string) (*QuotaSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	bucketID = strings.TrimSpace(bucketID)
	if !IsValidOfficialQuotaBucket(bucketID) {
		return nil, fmt.Errorf("不支持的配额桶: %s", bucketID)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var prevDetectedResetAt string
	err = tx.QueryRowContext(ctx, `SELECT detected_reset_at FROM official_quota_snapshots WHERE carpool_id=? AND bucket_id=?`, carpoolID, bucketID).Scan(&prevDetectedResetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrQuotaSnapshotNotFound
	}
	if err != nil {
		return nil, err
	}

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `
		UPDATE official_quota_snapshots
		SET detected_reset_at='', reset_reason='', detected_reset_remaining_fraction=-1.0, updated_at=?
		WHERE carpool_id=? AND bucket_id=?
	`, nowStr, carpoolID, bucketID); err != nil {
		return nil, err
	}
	if pool, ok := poolForWeeklyBucket(bucketID); ok && strings.TrimSpace(prevDetectedResetAt) != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE pool_settings
			SET reset_30d_at='', reset_30d_reason='', updated_at=?
			WHERE carpool_id=? AND pool=? AND reset_30d_at=?
		`, nowStr, carpoolID, pool, strings.TrimSpace(prevDetectedResetAt)); err != nil {
			return nil, err
		}
	}
	snap, err := getQuotaSnapshotTxContext(ctx, tx, carpoolID, bucketID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return snap, nil
}

func normalizeNotifyTarget(t string, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "none", "admin", "group", "both":
		return strings.ToLower(strings.TrimSpace(t))
	default:
		return fallback
	}
}

func boolPtr(v bool) *bool {
	b := v
	return &b
}

func defaultTelegramConfig(carpoolID int64) TelegramConfig {
	return TelegramConfig{
		CarpoolID:            carpoolID,
		Enabled:              false,
		AllowMemberCodeBind:  boolPtr(true),
		NotifyWarnTarget:     "admin",
		NotifyCriticalTarget: "both",
		NotifyDigestTarget:   "group",
		DigestEnabled:        false,
		DigestHour:           22,
		GapAlertPct:          15,
		PoolLowThresholds:    "50,20,10",
		SilentStartHour:      23,
		SilentEndHour:        8,
	}
}

func (s *ServerStore) GetTelegramConfigRaw(carpoolID int64) (*TelegramConfig, error) {
	return s.GetTelegramConfigRawContext(context.Background(), carpoolID)
}

func (s *ServerStore) GetTelegramConfigRawContext(ctx context.Context, carpoolID int64) (*TelegramConfig, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := defaultTelegramConfig(carpoolID)
	var enabled, digestEnabled, allowCodeBind int
	err := s.db.QueryRowContext(ctx, `
		SELECT carpool_id, enabled, bot_token, allow_member_code_bind, group_chat_id, admin_chat_id,
		       notify_warn_target, notify_critical_target, notify_digest_target,
		       digest_enabled, digest_hour, gap_alert_pct, pool_low_thresholds,
		       silent_start_hour, silent_end_hour, muted_until, updated_at
		FROM telegram_configs WHERE carpool_id=?
	`, carpoolID).Scan(
		&cfg.CarpoolID, &enabled, &cfg.BotToken, &allowCodeBind, &cfg.GroupChatID, &cfg.AdminChatID,
		&cfg.NotifyWarnTarget, &cfg.NotifyCriticalTarget, &cfg.NotifyDigestTarget,
		&digestEnabled, &cfg.DigestHour, &cfg.GapAlertPct, &cfg.PoolLowThresholds,
		&cfg.SilentStartHour, &cfg.SilentEndHour, &cfg.MutedUntil, &cfg.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return &cfg, nil
	}
	if err != nil {
		return nil, err
	}
	cfg.Enabled = enabled == 1
	cfg.DigestEnabled = digestEnabled == 1
	cfg.AllowMemberCodeBind = boolPtr(allowCodeBind == 1)
	return &cfg, nil
}

func (s *ServerStore) GetTelegramConfigMasked(carpoolID int64) (*TelegramConfig, error) {
	cfg, err := s.GetTelegramConfigRaw(carpoolID)
	if err != nil {
		return nil, err
	}
	cfg.HasEnvFallback = strings.TrimSpace(os.Getenv("AGY_QUOTA_TG_BOT_TOKEN")) != ""
	cfg.BotToken = MaskBotToken(cfg.BotToken)
	return cfg, nil
}

func (s *ServerStore) UpdateTelegramConfig(carpoolID int64, in TelegramConfig) (*TelegramConfig, error) {
	existing, err := s.GetTelegramConfigRaw(carpoolID)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(in.BotToken)
	if IsMaskedPlaceholder(token) {
		token = existing.BotToken
	}
	enabledInt := 0
	if in.Enabled {
		enabledInt = 1
	}
	digestInt := 0
	if in.DigestEnabled {
		digestInt = 1
	}
	digestHour := in.DigestHour
	if digestHour < 0 || digestHour > 23 {
		digestHour = 22
	}
	silentStart := in.SilentStartHour
	if silentStart < 0 || silentStart > 23 {
		silentStart = 23
	}
	silentEnd := in.SilentEndHour
	if silentEnd < 0 || silentEnd > 23 {
		silentEnd = 8
	}
	gapPct := in.GapAlertPct
	if gapPct <= 0 {
		gapPct = 15
	}
	thresholds := strings.TrimSpace(in.PoolLowThresholds)
	if thresholds == "" {
		thresholds = "50,20,10"
	}
	allowCodeBind := existing.MemberCodeBindAllowed()
	if in.AllowMemberCodeBind != nil {
		allowCodeBind = *in.AllowMemberCodeBind
	}
	allowCodeBindInt := 0
	if allowCodeBind {
		allowCodeBindInt = 1
	}
	// UpdateTelegramConfig 保留现有 muted_until，防止网页保存无关配置覆盖 Bot 刚设置的静音状态。
	mutedUntil := existing.MutedUntil
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.Exec(`
		INSERT INTO telegram_configs(
			carpool_id, enabled, bot_token, allow_member_code_bind, group_chat_id, admin_chat_id,
			notify_warn_target, notify_critical_target, notify_digest_target,
			digest_enabled, digest_hour, gap_alert_pct, pool_low_thresholds,
			silent_start_hour, silent_end_hour, muted_until, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(carpool_id) DO UPDATE SET
			enabled=excluded.enabled,
			bot_token=excluded.bot_token,
			allow_member_code_bind=excluded.allow_member_code_bind,
			group_chat_id=excluded.group_chat_id,
			admin_chat_id=excluded.admin_chat_id,
			notify_warn_target=excluded.notify_warn_target,
			notify_critical_target=excluded.notify_critical_target,
			notify_digest_target=excluded.notify_digest_target,
			digest_enabled=excluded.digest_enabled,
			digest_hour=excluded.digest_hour,
			gap_alert_pct=excluded.gap_alert_pct,
			pool_low_thresholds=excluded.pool_low_thresholds,
			silent_start_hour=excluded.silent_start_hour,
			silent_end_hour=excluded.silent_end_hour,
			updated_at=excluded.updated_at
	`, carpoolID, enabledInt, token, allowCodeBindInt, strings.TrimSpace(in.GroupChatID), strings.TrimSpace(in.AdminChatID),
		normalizeNotifyTarget(in.NotifyWarnTarget, "admin"),
		normalizeNotifyTarget(in.NotifyCriticalTarget, "both"),
		normalizeNotifyTarget(in.NotifyDigestTarget, "group"),
		digestInt, digestHour, gapPct, thresholds, silentStart, silentEnd, mutedUntil, now)
	if err != nil {
		return nil, err
	}
	return s.GetTelegramConfigMasked(carpoolID)
}

func (s *ServerStore) UpdateTelegramMutedUntil(carpoolID int64, mutedUntil string) error {
	return s.UpdateTelegramMutedUntilContext(context.Background(), carpoolID, mutedUntil)
}

func (s *ServerStore) UpdateTelegramMutedUntilContext(ctx context.Context, carpoolID int64, mutedUntil string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx, `
		UPDATE telegram_configs SET muted_until=?, updated_at=? WHERE carpool_id=?
	`, strings.TrimSpace(mutedUntil), now, carpoolID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO telegram_configs(
				carpool_id, enabled, bot_token, allow_member_code_bind, group_chat_id, admin_chat_id,
				notify_warn_target, notify_critical_target, notify_digest_target,
				digest_enabled, digest_hour, gap_alert_pct, pool_low_thresholds,
				silent_start_hour, silent_end_hour, muted_until, updated_at
			) VALUES(?, 0, '', 1, '', '', 'admin', 'both', 'group', 0, 22, 15, '50,20,10', 23, 8, ?, ?)
		`, carpoolID, strings.TrimSpace(mutedUntil), now)
		return err
	}
	return nil
}

func (s *ServerStore) SetTelegramMutedUntil(carpoolID int64, mutedUntil string) error {
	return s.UpdateTelegramMutedUntil(carpoolID, mutedUntil)
}

func generateTGBindToken() (plain string, hash string, err error) {
	buf := make([]byte, 10)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	plain = tgBindTokenPrefix + strings.ToUpper(hex.EncodeToString(buf))
	return plain, HashSecret(plain), nil
}

func containsInt64(slice []int64, target int64) bool {
	for _, v := range slice {
		if v == target {
			return true
		}
	}
	return false
}

func (s *ServerStore) GetMemberByIDInCarpoolContext(ctx context.Context, carpoolID, memberID int64) (*Member, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m, err := scanMember(s.db.QueryRowContext(ctx, `
		SELECT `+memberSelectCols+`
		FROM members m
		WHERE m.carpool_id=? AND m.id=?
	`, carpoolID, memberID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (s *ServerStore) CreateTGBindTokenContext(ctx context.Context, carpoolID, memberID int64, ttl time.Duration) (string, time.Time, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ttl <= 0 || ttl > 24*time.Hour {
		ttl = DefaultTGBindTTL
	}
	plain, hash, err := generateTGBindToken()
	if err != nil {
		return "", time.Time{}, err
	}
	nowUTC := time.Now().UTC()
	exp := nowUTC.Add(ttl)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := validateMemberInCarpoolTxContext(ctx, tx, carpoolID, memberID); err != nil {
		return "", time.Time{}, err
	}
	_, _ = tx.ExecContext(ctx, `
		DELETE FROM member_tg_bind_tokens
		WHERE carpool_id=? AND member_id=? AND (used_at <> '' OR expires_at <= ?)
	`, carpoolID, memberID, nowUTC.Format(time.RFC3339Nano))

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO member_tg_bind_tokens(carpool_id, member_id, token_hash, expires_at, used_at, created_at)
		VALUES(?, ?, ?, ?, '', ?)
	`, carpoolID, memberID, hash, exp.Format(time.RFC3339Nano), nowUTC.Format(time.RFC3339Nano)); err != nil {
		return "", time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, err
	}
	return plain, exp, nil
}

func (s *ServerStore) ConsumeTGBindTokenContext(ctx context.Context, rawToken string, allowedCarpoolIDs []int64, tgUserID string) (*Carpool, *Member, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tok := strings.TrimSpace(rawToken)
	uid := strings.TrimSpace(tgUserID)
	if tok == "" || uid == "" || len(allowedCarpoolIDs) == 0 {
		return nil, nil, ErrInvalidTGBindToken
	}
	nowUTC := time.Now().UTC()
	nowStr := nowUTC.Format(time.RFC3339Nano)
	hash := HashSecret(tok)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var tokID, carpoolID, memberID int64
	var expStr, usedAt string
	err = tx.QueryRowContext(ctx, `
		SELECT id, carpool_id, member_id, expires_at, used_at
		FROM member_tg_bind_tokens
		WHERE token_hash=? LIMIT 1
	`, hash).Scan(&tokID, &carpoolID, &memberID, &expStr, &usedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrInvalidTGBindToken
	}
	if err != nil {
		return nil, nil, err
	}
	if !containsInt64(allowedCarpoolIDs, carpoolID) {
		return nil, nil, ErrInvalidTGBindToken
	}
	if strings.TrimSpace(usedAt) != "" {
		return nil, nil, ErrInvalidTGBindToken
	}
	expT, pErr := parseStrictRFC3339UTC(expStr)
	if pErr != nil || !expT.After(nowUTC) {
		return nil, nil, ErrInvalidTGBindToken
	}

	var curTG string
	var enabled int
	err = tx.QueryRowContext(ctx, `
		SELECT tg_user_id, enabled FROM members WHERE carpool_id=? AND id=? LIMIT 1
	`, carpoolID, memberID).Scan(&curTG, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrMemberNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if enabled != 1 {
		return nil, nil, ErrMemberDisabled
	}

	var otherID int64
	oErr := tx.QueryRowContext(ctx, `
		SELECT id FROM members WHERE carpool_id=? AND tg_user_id=? AND id<>? LIMIT 1
	`, carpoolID, uid, memberID).Scan(&otherID)
	if oErr == nil && otherID > 0 {
		return nil, nil, ErrTGUserInUse
	}
	if oErr != nil && !errors.Is(oErr, sql.ErrNoRows) {
		return nil, nil, oErr
	}

	updTok, err := tx.ExecContext(ctx, `
		UPDATE member_tg_bind_tokens SET used_at=? WHERE id=? AND used_at=''
	`, nowStr, tokID)
	if err != nil {
		return nil, nil, err
	}
	if n, _ := updTok.RowsAffected(); n != 1 {
		return nil, nil, ErrInvalidTGBindToken
	}

	if strings.TrimSpace(curTG) != uid {
		if _, err := tx.ExecContext(ctx, `
			UPDATE members
			SET tg_user_id=?, tg_notify_alerts=1, tg_notify_digest=1, tg_notify_pool_low=1, tg_muted_until=''
			WHERE carpool_id=? AND id=?
		`, uid, carpoolID, memberID); err != nil {
			return nil, nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	cp, err := s.GetCarpoolByIDContext(ctx, carpoolID)
	if err != nil {
		return nil, nil, err
	}
	m, err := s.GetMemberByIDInCarpoolContext(ctx, carpoolID, memberID)
	if err != nil {
		return nil, nil, err
	}
	return cp, m, nil
}

func (s *ServerStore) BindMemberTGByCarpoolCodeContext(ctx context.Context, code, email string, allowedCarpoolIDs []int64, tgUserID string) (*Carpool, *Member, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normCode := NormalizeCarpoolCode(code)
	normEmail := scanner.NormalizeEmail(email)
	uid := strings.TrimSpace(tgUserID)
	if normCode == "" {
		return nil, nil, false, ErrCarpoolNotFound
	}
	if !scanner.IsValidEmail(normEmail) {
		return nil, nil, false, ErrInvalidEmail
	}
	if uid == "" || len(allowedCarpoolIDs) == 0 {
		return nil, nil, false, ErrCarpoolNotFound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	cp, err := scanCarpool(tx.QueryRowContext(ctx, `
		SELECT id, name, plan_name, code_hint, max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at,
		       CASE WHEN code_enc <> '' THEN 1 ELSE 0 END
		FROM carpools WHERE code_hash=?
	`, HashSecret(normCode)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, ErrCarpoolNotFound
	}
	if err != nil {
		return nil, nil, false, err
	}
	if !containsInt64(allowedCarpoolIDs, cp.ID) {
		return nil, nil, false, ErrCarpoolNotFound
	}

	var allowCodeBind int
	cfgErr := tx.QueryRowContext(ctx, `
		SELECT allow_member_code_bind FROM telegram_configs WHERE carpool_id=? LIMIT 1
	`, cp.ID).Scan(&allowCodeBind)
	if cfgErr == nil && allowCodeBind != 1 {
		return nil, nil, false, ErrMemberCodeBindDisabled
	}
	if cfgErr != nil && !errors.Is(cfgErr, sql.ErrNoRows) {
		return nil, nil, false, cfgErr
	}

	var memberID int64
	var curTG string
	var enabled int
	err = tx.QueryRowContext(ctx, `
		SELECT id, tg_user_id, enabled FROM members WHERE carpool_id=? AND email=? LIMIT 1
	`, cp.ID, normEmail).Scan(&memberID, &curTG, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, ErrMemberNotFound
	}
	if err != nil {
		return nil, nil, false, err
	}
	if enabled != 1 {
		return nil, nil, false, ErrMemberDisabled
	}

	curTG = strings.TrimSpace(curTG)
	if curTG != "" && curTG != uid {
		return nil, nil, false, ErrTGAlreadyBound
	}
	if curTG == uid {
		if err := tx.Commit(); err != nil {
			return nil, nil, false, err
		}
		m, mErr := s.GetMemberByIDInCarpoolContext(ctx, cp.ID, memberID)
		return cp, m, true, mErr
	}

	var otherID int64
	oErr := tx.QueryRowContext(ctx, `
		SELECT id FROM members WHERE carpool_id=? AND tg_user_id=? AND id<>? LIMIT 1
	`, cp.ID, uid, memberID).Scan(&otherID)
	if oErr == nil && otherID > 0 {
		return nil, nil, false, ErrTGUserInUse
	}
	if oErr != nil && !errors.Is(oErr, sql.ErrNoRows) {
		return nil, nil, false, oErr
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE members
		SET tg_user_id=?, tg_notify_alerts=1, tg_notify_digest=1, tg_notify_pool_low=1, tg_muted_until=''
		WHERE carpool_id=? AND id=?
	`, uid, cp.ID, memberID); err != nil {
		return nil, nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, false, err
	}
	m, err := s.GetMemberByIDInCarpoolContext(ctx, cp.ID, memberID)
	return cp, m, false, err
}

func (s *ServerStore) UnbindMemberTGContext(ctx context.Context, carpoolID, memberID int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE members SET tg_user_id='', tg_muted_until='' WHERE carpool_id=? AND id=?
	`, carpoolID, memberID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrMemberNotFound
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM member_tg_bind_tokens WHERE carpool_id=? AND member_id=? AND used_at=''
	`, carpoolID, memberID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *ServerStore) UpdateMemberTGPrefsContext(ctx context.Context, carpoolID, memberID int64, notifyAlerts, notifyDigest, notifyPoolLow bool, mutedUntil *string) (*Member, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	alertsInt, digestInt, poolInt := 0, 0, 0
	if notifyAlerts {
		alertsInt = 1
	}
	if notifyDigest {
		digestInt = 1
	}
	if notifyPoolLow {
		poolInt = 1
	}
	var res sql.Result
	var err error
	if mutedUntil != nil {
		res, err = s.db.ExecContext(ctx, `
			UPDATE members
			SET tg_notify_alerts=?, tg_notify_digest=?, tg_notify_pool_low=?, tg_muted_until=?
			WHERE carpool_id=? AND id=?
		`, alertsInt, digestInt, poolInt, strings.TrimSpace(*mutedUntil), carpoolID, memberID)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE members
			SET tg_notify_alerts=?, tg_notify_digest=?, tg_notify_pool_low=?
			WHERE carpool_id=? AND id=?
		`, alertsInt, digestInt, poolInt, carpoolID, memberID)
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrMemberNotFound
	}
	return s.GetMemberByIDInCarpoolContext(ctx, carpoolID, memberID)
}

func (s *ServerStore) RecordAlertEvent(ev AlertEvent) (int64, error) {
	return s.RecordAlertEventContext(context.Background(), ev)
}

func (s *ServerStore) RecordAlertEventContext(ctx context.Context, ev AlertEvent) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sentAt := strings.TrimSpace(ev.SentAt)
	if sentAt == "" {
		sentAt = time.Now().UTC().Format(time.RFC3339)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if ev.MemberID > 0 {
		if err := validateMemberInCarpoolTxContext(ctx, tx, ev.CarpoolID, ev.MemberID); err != nil {
			return 0, err
		}
	} else {
		ev.MemberID = 0
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO alert_events(carpool_id, member_id, rule_key, severity, title, message, target_chat, sent_at, resolved_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, ev.CarpoolID, ev.MemberID, ev.RuleKey, ev.Severity, ev.Title, ev.Message, ev.TargetChat, sentAt, ev.ResolvedAt)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *ServerStore) TryClaimAlertEvent(ev AlertEvent, cooldownSinceUTC time.Time) (int64, bool, error) {
	return s.TryClaimAlertEventContext(context.Background(), ev, cooldownSinceUTC)
}

func (s *ServerStore) TryClaimAlertEventContext(ctx context.Context, ev AlertEvent, cooldownSinceUTC time.Time) (int64, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	sentAt := strings.TrimSpace(ev.SentAt)
	if sentAt == "" {
		sentAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if ev.MemberID > 0 {
		if err := validateMemberInCarpoolTxContext(ctx, tx, ev.CarpoolID, ev.MemberID); err != nil {
			return 0, false, err
		}
	} else {
		ev.MemberID = 0
	}

	var count int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM alert_events
		WHERE carpool_id=? AND rule_key=? AND sent_at >= ?
	`, ev.CarpoolID, ev.RuleKey, cooldownSinceUTC.UTC().Format(time.RFC3339Nano)).Scan(&count); err != nil {
		return 0, false, err
	}
	if count > 0 {
		return 0, false, nil
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO alert_events(carpool_id, member_id, rule_key, severity, title, message, target_chat, sent_at, resolved_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, ev.CarpoolID, ev.MemberID, ev.RuleKey, ev.Severity, ev.Title, ev.Message, ev.TargetChat, sentAt, ev.ResolvedAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return 0, false, nil
		}
		return 0, false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return id, true, nil
}

func (s *ServerStore) ReleaseAlertClaimContext(ctx context.Context, carpoolID, alertID int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM alert_events WHERE carpool_id=? AND id=?`, carpoolID, alertID)
	return err
}

func (s *ServerStore) UpdateAlertTargetChat(carpoolID, alertID int64, targetChat string) error {
	return s.UpdateAlertTargetChatContext(context.Background(), carpoolID, alertID, targetChat)
}

func (s *ServerStore) UpdateAlertTargetChatContext(ctx context.Context, carpoolID, alertID int64, targetChat string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE alert_events SET target_chat=? WHERE carpool_id=? AND id=?`, targetChat, carpoolID, alertID)
	return err
}

func (s *ServerStore) DeleteAlertEvent(carpoolID, alertID int64) error {
	_, err := s.db.Exec(`DELETE FROM alert_events WHERE carpool_id=? AND id=?`, carpoolID, alertID)
	return err
}

func (s *ServerStore) HasRecentAlert(carpoolID int64, ruleKey string, sinceUTC time.Time) (bool, error) {
	var count int
	err := s.db.QueryRow(`
		SELECT COUNT(1) FROM alert_events
		WHERE carpool_id=? AND rule_key=? AND sent_at >= ?
	`, carpoolID, ruleKey, sinceUTC.UTC().Format(time.RFC3339)).Scan(&count)
	return count > 0, err
}

func (s *ServerStore) ListAlertEvents(carpoolID int64, limit int) ([]AlertEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(`
		SELECT id, carpool_id, member_id, rule_key, severity, title, message, target_chat, sent_at, resolved_at
		FROM alert_events WHERE carpool_id=? ORDER BY id DESC LIMIT ?
	`, carpoolID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AlertEvent, 0)
	for rows.Next() {
		var ev AlertEvent
		if err := rows.Scan(&ev.ID, &ev.CarpoolID, &ev.MemberID, &ev.RuleKey, &ev.Severity, &ev.Title, &ev.Message, &ev.TargetChat, &ev.SentAt, &ev.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func maxZeroInt64(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func maxZeroFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	const maxAllowed = 1e12
	if v > maxAllowed {
		return maxAllowed
	}
	return v
}

type MemberDetails struct {
	Note           *string  `json:"note"`
	TGUserID       *string  `json:"tg_user_id"`
	ShareGeminiPct *float64 `json:"share_gemini_pct"`
	Share3PPct     *float64 `json:"share_3p_pct"`
}

func (d MemberDetails) save(tx *sql.Tx, cp, id int64) error {
	for _, pct := range []*float64{d.ShareGeminiPct, d.Share3PPct} {
		if pct != nil && (*pct > 100 || (*pct < 0 && *pct != -1)) {
			return errors.New("份额须为 -1 或 0 到 100")
		}
	}
	if d.TGUserID != nil && strings.TrimSpace(*d.TGUserID) != "" {
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM members WHERE carpool_id=? AND id<>? AND tg_user_id=trim(?)`, cp, id, d.TGUserID).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return ErrTGUserInUse
		}
	}
	_, err := tx.Exec(`UPDATE members SET note=coalesce(trim(?),note), tg_user_id=coalesce(trim(?),tg_user_id),tg_muted_until=CASE WHEN trim(?)='' THEN '' ELSE tg_muted_until END,share_gemini_pct=coalesce(?,share_gemini_pct),share_3p_pct=coalesce(?,share_3p_pct) WHERE carpool_id=? AND id=?`, d.Note, d.TGUserID, d.TGUserID, d.ShareGeminiPct, d.Share3PPct, cp, id)
	return err
}

func (s *ServerStore) SetPlanName(id int64, name string) error {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 64 {
		return errors.New("套餐名称不能超过 64 个字符")
	}
	_, err := s.db.Exec(`UPDATE carpools SET plan_name=?,updated_at=? WHERE id=?`, name, s.nowUTC().Format(time.RFC3339), id)
	return err
}

func (s *ServerStore) UpsertOfficialQuotaSnapshotDetailed(carpoolID, memberID int64, snap OfficialQuotaSnapshot, now time.Time, opts QuotaSnapshotUpsertOptions) (QuotaSnapshotUpsertResult, error) {
	opts.NowUTC = now
	return s.UpsertQuotaSnapshotDetailedContext(context.Background(), carpoolID, scanner.OfficialQuotaRecord{BucketID: snap.BucketID, RemainingFraction: snap.RemainingFraction, ResetTime: snap.ResetTime, ObservedAt: snap.ObservedAt}, NormalizeOfficialQuotaSource(snap.Source), memberID, opts)
}
