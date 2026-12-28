package storage

import (
	"database/sql"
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
	CarpoolID          int64   `json:"carpool_id"`
	Pool               string  `json:"pool"`
	Cap5hUSD           float64 `json:"cap_5h_usd"`
	Cap7dUSD           float64 `json:"cap_7d_usd"`
	CycleStartOverride string  `json:"cycle_start_override"`
	UpdatedAt          string  `json:"updated_at"`
}

// OfficialQuotaSnapshot 表示官方共享池配额快照（来源可为手动单次 `agy-quota sync-official`/CLI 或网页手动填入）。
type OfficialQuotaSnapshot struct {
	CarpoolID          int64   `json:"carpool_id,omitempty"`
	BucketID           string  `json:"bucket_id"`
	RemainingFraction  float64 `json:"remaining_fraction"`
	ResetTime          string  `json:"reset_time,omitempty"`
	ObservedAt         string  `json:"observed_at"`
	Source             string  `json:"source,omitempty"` // cli | manual
	ReportedByMemberID int64   `json:"reported_by_member_id,omitempty"`
	UpdatedAt          string  `json:"updated_at,omitempty"`
}

// NormalizeOfficialQuotaSource 规范化官方配额快照来源（仅允许 cli 或 manual，默认 cli）。
func NormalizeOfficialQuotaSource(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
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

CREATE TABLE IF NOT EXISTS carpool_quota_snapshots (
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
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("数据库建表失败: %w", err)
	}
	// 安全清理历史已废弃的撞限流事件与手动校准旧表（平滑兼容线上既有数据库，不触碰任何业务表）。
	if _, err := s.db.Exec(`DROP TABLE IF EXISTS rate_limit_events; DROP TABLE IF EXISTS pool_calibrations;`); err != nil {
		return fmt.Errorf("清理历史废弃表失败: %w", err)
	}
	// 无损自动迁移旧库表结构（v0.3.x -> v0.4.0 / v0.5.0 -> v0.5.1）
	if err := ensureTableColumn(s.db, "members", "email", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return fmt.Errorf("迁移 members.email 列失败: %w", err)
	}
	if err := ensureTableColumn(s.db, "carpool_quota_snapshots", "source", "TEXT NOT NULL DEFAULT 'cli'"); err != nil {
		return fmt.Errorf("迁移 carpool_quota_snapshots.source 列失败: %w", err)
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

	res, err := tx.Exec(`
		INSERT INTO carpools(name, code_hash, code_hint, max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at)
		VALUES(?, ?, ?, ?, 0, '', 1, ?, ?)
	`, name, codeHash, codeHint, maxSeats, now, now)
	if err != nil {
		return nil, "", err
	}
	carpoolID, _ := res.LastInsertId()

	// 为该车队初始化独立的默认单价表。
	for _, p := range pricing.DefaultPrices() {
		if _, err = tx.Exec(`
			INSERT OR IGNORE INTO model_pricing(carpool_id, model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		`, carpoolID, strings.ToLower(p.ModelPattern), p.Pool, p.InputPrice, p.CacheReadPrice, p.OutputPrice, p.Note, now); err != nil {
			return nil, "", err
		}
	}

	// 为该车队初始化独立的双池 20x 官方参考额度（Gemini: 5h=$600 / 7d=$2400；Claude & GPT: 5h=$25 / 7d=$50）。
	defaultCaps := []struct {
		pool  string
		cap5h float64
		cap7d float64
	}{
		{pricing.PoolGemini, 600.0, 2400.0},
		{pricing.PoolClaudeGPT, 25.0, 50.0},
	}
	for _, c := range defaultCaps {
		if _, err = tx.Exec(`
			INSERT OR IGNORE INTO pool_settings(carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_5h_calibrated, cap_7d_calibrated, updated_at)
			VALUES(?, ?, ?, ?, 0, 0, ?)
		`, carpoolID, c.pool, c.cap5h, c.cap7d, now); err != nil {
			return nil, "", err
		}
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
		SELECT id, name, code_hash, code_hint, max_seats, locked, strict_account_match, created_at, updated_at
		FROM carpools WHERE id=?
	`, id).Scan(
		&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.MaxSeats,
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
		SELECT id, name, code_hash, code_hint, max_seats, locked, strict_account_match, created_at, updated_at
		FROM carpools WHERE code_hash=?
	`, wantHash).Scan(
		&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.MaxSeats,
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
		SELECT id, name, code_hash, code_hint, max_seats, locked, strict_account_match, created_at, updated_at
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
			&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.MaxSeats,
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
	res, err := s.db.Exec(`UPDATE carpools SET code_hash=?, code_hint=?, updated_at=? WHERE id=?`, hash, hint, now, carpoolID)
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
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at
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
			&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt,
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
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at
		FROM member_tokens mt
		JOIN members m ON m.id = mt.member_id AND m.carpool_id = mt.carpool_id
		WHERE mt.token_hash = ?
	`, wantHash).Scan(
		&tokenID, &tokenHash,
		&m.ID, &m.CarpoolID, &m.Email, &m.Name, &m.Role, &m.ShareWeight, &m.DeviceTokenHash, &m.DeviceTokenPrefix,
		&enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
		&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt,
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
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at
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
		       device_id, account_match, last_usage_at, agent_os, created_at, last_used_at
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
			&mt.Label, &mt.DeviceID, &mt.AccountMatch, &mt.LastUsageAt, &mt.AgentOS,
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
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at
		FROM members m WHERE m.id = ?
	`, id)
}

// GetMemberByIDInCarpool 严格按 carpool_id + member_id 查询成员，防止跨车越权。
func (s *ServerStore) GetMemberByIDInCarpool(carpoolID, memberID int64) (*Member, error) {
	return s.scanSingleMemberAt(s.nowUTC(), `
		SELECT m.id, m.carpool_id, m.email, m.name, m.role, m.share_weight, m.device_token_hash, m.device_token_prefix,
		       `+activeDeviceCountSubquery+`,
		       m.enabled, m.last_heartbeat_at, m.agent_version, m.agent_os,
		       m.detected_account_mask, m.account_match_status, m.filtered_count, m.created_at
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
		&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt,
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
	deviceID := ""
	if len(deviceIDs) > 0 {
		deviceID = NormalizeDeviceID(deviceIDs[0])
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
			INSERT INTO member_tokens(member_id, carpool_id, token_hash, token_prefix, label, device_id, created_at, last_used_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, '')
		`, existingID, carpoolID, tokenHash, displayPrefix, label, deviceID, now); err != nil {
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
		INSERT INTO member_tokens(member_id, carpool_id, token_hash, token_prefix, label, device_id, created_at, last_used_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, '')
	`, id, carpoolID, tokenHash, displayPrefix, label, deviceID, now); err != nil {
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
	if err = tx.Commit(); err != nil {
		return nil, "", err
	}
	m, err := s.GetMemberByIDInCarpool(carpoolID, id)
	return m, plain, err
}

// UpdateMemberInCarpool 修改车队内成员信息（兼容仅改昵称/权重/状态，或补填/修改邮箱；严格校验 carpool_id 归属）。
// 禁用成员时同步清空 member_tokens 并轮换 members.device_token_hash，确保该成员所有设备立刻失效。
func (s *ServerStore) UpdateMemberInCarpool(carpoolID, memberID int64, email, name string, shareWeight float64, enabled bool, role string) (*Member, error) {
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
		args = append(args, tokenID)
		if _, err := s.db.Exec(
			`UPDATE member_tokens SET `+strings.Join(setClauses, ", ")+` WHERE id=?`,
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
	rows, err := s.db.Query(`
		SELECT id, model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at
		FROM model_pricing WHERE carpool_id=? ORDER BY pool ASC, model_pattern ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]pricing.ModelPrice, 0)
	for rows.Next() {
		var p pricing.ModelPrice
		if err := rows.Scan(
			&p.ID, &p.ModelPattern, &p.Pool, &p.InputPrice, &p.CacheReadPrice, &p.OutputPrice, &p.Note, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// UpsertPricing 新增或更新指定车队的模型单价配置。
func (s *ServerStore) UpsertPricing(carpoolID int64, p pricing.ModelPrice) (*pricing.ModelPrice, error) {
	pattern := strings.ToLower(strings.TrimSpace(p.ModelPattern))
	if pattern == "" {
		return nil, errors.New("模型匹配前缀不能为空")
	}
	if p.InputPrice < 0 || p.CacheReadPrice < 0 || p.OutputPrice < 0 {
		return nil, errors.New("单价不能为负数")
	}
	pool := pricing.NormalizePool(p.Pool)
	now := time.Now().UTC().Format(time.RFC3339)

	_, err := s.db.Exec(`
		INSERT INTO model_pricing(carpool_id, model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(carpool_id, model_pattern) DO UPDATE SET
			pool=excluded.pool,
			input_price=excluded.input_price,
			cache_read_price=excluded.cache_read_price,
			output_price=excluded.output_price,
			note=excluded.note,
			updated_at=excluded.updated_at
	`, carpoolID, pattern, pool, p.InputPrice, p.CacheReadPrice, p.OutputPrice, strings.TrimSpace(p.Note), now)
	if err != nil {
		return nil, err
	}

	var out pricing.ModelPrice
	err = s.db.QueryRow(`
		SELECT id, model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at
		FROM model_pricing WHERE carpool_id=? AND model_pattern=?
	`, carpoolID, pattern).Scan(
		&out.ID, &out.ModelPattern, &out.Pool, &out.InputPrice, &out.CacheReadPrice, &out.OutputPrice, &out.Note, &out.UpdatedAt,
	)
	return &out, err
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
	rows, err := s.db.Query(`
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cycle_start_override, updated_at
		FROM pool_settings WHERE carpool_id=?
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]PoolSetting)
	for rows.Next() {
		var ps PoolSetting
		if err := rows.Scan(&ps.CarpoolID, &ps.Pool, &ps.Cap5hUSD, &ps.Cap7dUSD, &ps.CycleStartOverride, &ps.UpdatedAt); err != nil {
			return nil, err
		}
		out[ps.Pool] = ps
	}
	return out, rows.Err()
}

// GetPoolSetting 查询指定车队单个配额池的设置记录。
func (s *ServerStore) GetPoolSetting(carpoolID int64, pool string) (*PoolSetting, error) {
	pool = pricing.NormalizePool(pool)
	var ps PoolSetting
	err := s.db.QueryRow(`
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cycle_start_override, updated_at
		FROM pool_settings WHERE carpool_id=? AND pool=?
	`, carpoolID, pool).Scan(&ps.CarpoolID, &ps.Pool, &ps.Cap5hUSD, &ps.Cap7dUSD, &ps.CycleStartOverride, &ps.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ps, nil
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
			`SELECT observed_at FROM carpool_quota_snapshots WHERE carpool_id=? AND bucket_id=?`,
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
			INSERT INTO carpool_quota_snapshots(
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
	rows, err := s.db.Query(`
		SELECT carpool_id, bucket_id, remaining_fraction, reset_time, observed_at, source, reported_by_member_id, updated_at
		FROM carpool_quota_snapshots
		WHERE carpool_id=?
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]OfficialQuotaSnapshot)
	for rows.Next() {
		var snap OfficialQuotaSnapshot
		if err := rows.Scan(
			&snap.CarpoolID, &snap.BucketID, &snap.RemainingFraction,
			&snap.ResetTime, &snap.ObservedAt, &snap.Source, &snap.ReportedByMemberID, &snap.UpdatedAt,
		); err != nil {
			return nil, err
		}
		snap.Source = NormalizeOfficialQuotaSource(snap.Source)
		out[snap.BucketID] = snap
	}
	return out, rows.Err()
}

func parseFlexibleRFC3339(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}
