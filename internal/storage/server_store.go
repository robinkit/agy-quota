package storage

import (
	"database/sql"
	"errors"
	"fmt"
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
	// ErrNicknameTaken 表示同车队内昵称已被占用，禁止覆盖已有成员设备 Token。
	ErrNicknameTaken = errors.New("该昵称在车队中已被占用，如需换设备重绑请联系车主重置该成员设备 Token，或直接以队友身份只读进入看板")
	// ErrCarpoolLockedOrFull 表示车队已满员或被手动锁车，拒绝新占座。
	ErrCarpoolLockedOrFull = errors.New("该车队已满员并自动锁车，暂不接受新占座；已上车队友可直接以只读身份进入看板")
)

const (
	RoleCaptain = "captain"
	RoleMember  = "member"

	SessionTypeOwner  = "owner"
	SessionTypeMember = "member"
	SessionTypeViewer = "viewer"
)

// Carpool 表示一个独立的拼车车队（所有用量/成员/限流/池子配置严格按 carpool_id 隔离）。
type Carpool struct {
	ID                      int64    `json:"id"`
	Name                    string   `json:"name"`
	CodeHash                string   `json:"-"`
	CodeHint                string   `json:"code_hint"`
	MaxSeats                int      `json:"max_seats"`
	UsedSeats               int      `json:"used_seats"`
	RemainingSeats          int      `json:"remaining_seats"`
	Locked                  bool     `json:"locked"`
	IsFull                  bool     `json:"is_full"`
	EffectiveLocked         bool     `json:"effective_locked"`
	BoundAccountsRaw        string   `json:"bound_accounts_raw"`
	BoundAccounts           []string `json:"bound_accounts"`
	BoundAccountsConfigured bool     `json:"bound_accounts_configured"`
	StrictAccountMatch      bool     `json:"strict_account_match"`
	CreatedAt               string   `json:"created_at"`
	UpdatedAt               string   `json:"updated_at"`
}

// PublicSeat 表示输码验证后返回的最小公开座位信息（仅暴露昵称与角色，零邮箱/零用量泄露）。
type PublicSeat struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// Member 表示车队内的同车成员记录（仅存 device_token SHA-256 哈希，不存明文）。
type Member struct {
	ID                  int64   `json:"id"`
	CarpoolID           int64   `json:"carpool_id"`
	Name                string  `json:"name"`
	Role                string  `json:"role"`
	ShareWeight         float64 `json:"share_weight"`
	DeviceTokenHash     string  `json:"-"`
	DeviceTokenPrefix   string  `json:"device_token_prefix"`
	Enabled             bool    `json:"enabled"`
	LastHeartbeatAt     string  `json:"last_heartbeat_at"`
	AgentVersion        string  `json:"agent_version"`
	AgentOS             string  `json:"agent_os"`
	DetectedAccountMask string  `json:"detected_account_mask"`
	AccountMatchStatus  string  `json:"account_match_status"`
	FilteredCount       int     `json:"filtered_count"`
	CreatedAt           string  `json:"created_at"`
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

// AccountFilterSettings 表示单个车队的 Google 账号绑定与过滤规则。
type AccountFilterSettings struct {
	BoundAccounts      []string `json:"bound_accounts"`
	BoundAccountsRaw   string   `json:"bound_accounts_raw"`
	StrictAccountMatch bool     `json:"strict_account_match"`
	UpdatedAt          string   `json:"updated_at"`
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

// RateLimitEventRow 表示服务端持久化的脱敏限流事件。
type RateLimitEventRow struct {
	ID             int64   `json:"id"`
	CarpoolID      int64   `json:"carpool_id"`
	MemberID       int64   `json:"member_id"`
	MemberName     string  `json:"member_name"`
	SessionHash    string  `json:"session_hash"`
	StepIndex      int     `json:"step_index"`
	CreatedAt      string  `json:"created_at"`
	Pool           string  `json:"pool"`
	ErrorCategory  string  `json:"error_category"`
	TotalCost5hUSD float64 `json:"total_cost_5h_usd"`
	TotalCost7dUSD float64 `json:"total_cost_7d_usd"`
	AdoptedWindow  string  `json:"adopted_window"`
}

// PoolSetting 表示单个车队内单个配额池的 20x 容量基准设置。
type PoolSetting struct {
	CarpoolID       int64   `json:"carpool_id"`
	Pool            string  `json:"pool"`
	Cap5hUSD        float64 `json:"cap_5h_usd"`
	Cap7dUSD        float64 `json:"cap_7d_usd"`
	Cap5hCalibrated bool    `json:"cap_5h_calibrated"`
	Cap7dCalibrated bool    `json:"cap_7d_calibrated"`
	UpdatedAt       string  `json:"updated_at"`
}

// PoolCalibration 表示单个车队的一次 20x 池子容量校准样本快照。
type PoolCalibration struct {
	ID             int64   `json:"id"`
	CarpoolID      int64   `json:"carpool_id"`
	Pool           string  `json:"pool"`
	WindowType     string  `json:"window_type"`
	TotalCostUSD   float64 `json:"total_cost_usd"`
	Source         string  `json:"source"`
	ReportedBy     int64   `json:"reported_by"`
	ReportedByName string  `json:"reported_by_name"`
	Note           string  `json:"note"`
	Adopted        bool    `json:"adopted"`
	CreatedAt      string  `json:"created_at"`
}

// ServerStore 封装服务端 SQLite 数据存取。
type ServerStore struct {
	db *sql.DB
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

	s := &ServerStore{db: db}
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
	max_seats INTEGER NOT NULL DEFAULT 4,
	locked INTEGER NOT NULL DEFAULT 0,
	bound_accounts TEXT NOT NULL DEFAULT '',
	strict_account_match INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS members (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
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
	created_at TEXT NOT NULL,
	UNIQUE(carpool_id, name)
);
CREATE INDEX IF NOT EXISTS idx_members_carpool ON members(carpool_id);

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

CREATE TABLE IF NOT EXISTS rate_limit_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	member_id INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	session_hash TEXT NOT NULL,
	step_index INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	pool TEXT NOT NULL,
	error_category TEXT NOT NULL,
	total_cost_5h_usd REAL NOT NULL DEFAULT 0,
	total_cost_7d_usd REAL NOT NULL DEFAULT 0,
	adopted_window TEXT NOT NULL DEFAULT '',
	ingested_at TEXT NOT NULL,
	UNIQUE(carpool_id, member_id, session_hash, step_index)
);
CREATE INDEX IF NOT EXISTS idx_rate_limit_carpool_time ON rate_limit_events(carpool_id, created_at);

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
	updated_at TEXT NOT NULL,
	PRIMARY KEY(carpool_id, pool)
);

CREATE TABLE IF NOT EXISTS pool_calibrations (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	pool TEXT NOT NULL,
	window_type TEXT NOT NULL,
	total_cost_usd REAL NOT NULL,
	source TEXT NOT NULL,
	reported_by INTEGER NOT NULL DEFAULT 0,
	reported_by_name TEXT NOT NULL DEFAULT '',
	note TEXT NOT NULL DEFAULT '',
	adopted INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_pool_calibrations_carpool_time ON pool_calibrations(carpool_id, created_at);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("数据库建表失败: %w", err)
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

// EnsureBootstrap 初始化站长口令哈希（AGY_QUOTA_OWNER_KEY 或自动生成高熵口令）与默认 4 人车队。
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

	// 2. 若尚无任何车队，自动创建默认 4 人拼车车队并生成高熵拼车码。
	var cpCount int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM carpools`).Scan(&cpCount); err != nil {
		return nil, err
	}
	if cpCount == 0 {
		cp, plainCode, err := s.CreateCarpool("默认拼车车队", 4)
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
	if maxSeats <= 0 {
		maxSeats = 4
	}
	if maxSeats > 20 {
		return nil, "", errors.New("单车最多支持 20 个座位")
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

	// 为该车队初始化独立的双池 20x 参考估算容量。
	defaultCaps := []struct {
		pool   string
		cap5h  float64
		cap7d  float64
	}{
		{pricing.PoolGemini, 60.0, 400.0},
		{pricing.PoolClaudeGPT, 40.0, 250.0},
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
	rem := cp.MaxSeats - used
	if rem < 0 {
		rem = 0
	}
	cp.RemainingSeats = rem
	cp.IsFull = used >= cp.MaxSeats
	cp.EffectiveLocked = cp.Locked || cp.IsFull
	cp.BoundAccounts = scanner.ParseBoundAccounts(cp.BoundAccountsRaw)
	cp.BoundAccountsRaw = scanner.FormatBoundAccounts(cp.BoundAccounts)
	cp.BoundAccountsConfigured = len(cp.BoundAccounts) > 0
	return nil
}

// GetCarpoolByID 按 ID 查询车队详情。
func (s *ServerStore) GetCarpoolByID(id int64) (*Carpool, error) {
	var cp Carpool
	var locked, strict int
	err := s.db.QueryRow(`
		SELECT id, name, code_hash, code_hint, max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at
		FROM carpools WHERE id=?
	`, id).Scan(
		&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.MaxSeats,
		&locked, &cp.BoundAccountsRaw, &strict, &cp.CreatedAt, &cp.UpdatedAt,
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
		SELECT id, name, code_hash, code_hint, max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at
		FROM carpools WHERE code_hash=?
	`, wantHash).Scan(
		&cp.ID, &cp.Name, &cp.CodeHash, &cp.CodeHint, &cp.MaxSeats,
		&locked, &cp.BoundAccountsRaw, &strict, &cp.CreatedAt, &cp.UpdatedAt,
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
		SELECT id, name, code_hash, code_hint, max_seats, locked, bound_accounts, strict_account_match, created_at, updated_at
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
			&locked, &cp.BoundAccountsRaw, &strict, &cp.CreatedAt, &cp.UpdatedAt,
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

// GetCarpoolAccountFilter 读取指定车队的绑定 Google 账号过滤规则。
func (s *ServerStore) GetCarpoolAccountFilter(carpoolID int64) (AccountFilterSettings, error) {
	cp, err := s.GetCarpoolByID(carpoolID)
	if err != nil {
		return AccountFilterSettings{}, err
	}
	if cp == nil {
		return AccountFilterSettings{}, ErrNotFound
	}
	return AccountFilterSettings{
		BoundAccounts:      cp.BoundAccounts,
		BoundAccountsRaw:   cp.BoundAccountsRaw,
		StrictAccountMatch: cp.StrictAccountMatch,
		UpdatedAt:          cp.UpdatedAt,
	}, nil
}

// SaveCarpoolAccountFilter 保存指定车队的拼车 Google 邮箱绑定与严格模式配置。
func (s *ServerStore) SaveCarpoolAccountFilter(carpoolID int64, boundAccountsRaw string, strict bool) (AccountFilterSettings, error) {
	parsed := scanner.ParseBoundAccounts(boundAccountsRaw)
	formatted := scanner.FormatBoundAccounts(parsed)
	strictInt := 0
	if strict {
		strictInt = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(`
		UPDATE carpools SET bound_accounts=?, strict_account_match=?, updated_at=? WHERE id=?
	`, formatted, strictInt, now, carpoolID)
	if err != nil {
		return AccountFilterSettings{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return AccountFilterSettings{}, ErrNotFound
	}
	return AccountFilterSettings{
		BoundAccounts:      parsed,
		BoundAccountsRaw:   formatted,
		StrictAccountMatch: strict,
		UpdatedAt:          now,
	}, nil
}

// UpdateCarpoolMeta 更新车队名称或座位数上限。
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
	if maxSeats <= 0 {
		maxSeats = existing.MaxSeats
	}
	if maxSeats > 20 {
		return nil, errors.New("单车最多支持 20 个座位")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE carpools SET name=?, max_seats=?, updated_at=? WHERE id=?`, name, maxSeats, now, carpoolID); err != nil {
		return nil, err
	}
	return s.GetCarpoolByID(carpoolID)
}

// ListPublicSeatsByCarpool 返回输码验证页展示的最小座位列表（仅昵称和角色）。
func (s *ServerStore) ListPublicSeatsByCarpool(carpoolID int64) ([]PublicSeat, error) {
	rows, err := s.db.Query(`
		SELECT name, role FROM members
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
		if err := rows.Scan(&seat.Name, &seat.Role); err != nil {
			return nil, err
		}
		seats = append(seats, seat)
	}
	return seats, rows.Err()
}

// ListMembersByCarpool 返回指定车队内的全部成员。
func (s *ServerStore) ListMembersByCarpool(carpoolID int64) ([]Member, error) {
	rows, err := s.db.Query(`
		SELECT id, carpool_id, name, role, share_weight, device_token_hash, device_token_prefix, enabled,
		       last_heartbeat_at, agent_version, agent_os,
		       detected_account_mask, account_match_status, filtered_count, created_at
		FROM members
		WHERE carpool_id=?
		ORDER BY CASE WHEN role='captain' THEN 0 ELSE 1 END, id ASC
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	members := make([]Member, 0)
	for rows.Next() {
		var m Member
		var enabled int
		if err := rows.Scan(
			&m.ID, &m.CarpoolID, &m.Name, &m.Role, &m.ShareWeight, &m.DeviceTokenHash, &m.DeviceTokenPrefix,
			&enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
			&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt,
		); err != nil {
			return nil, err
		}
		m.Enabled = enabled == 1
		members = append(members, m)
	}
	return members, rows.Err()
}

// GetMemberByDeviceToken 根据成员独立设备 Token（agy_dev_...）的 SHA-256 哈希与恒定时间比对查找成员。
func (s *ServerStore) GetMemberByDeviceToken(plainToken string) (*Member, error) {
	plainToken = strings.TrimSpace(plainToken)
	if plainToken == "" {
		return nil, nil
	}
	wantHash := HashSecret(plainToken)
	m, err := s.scanSingleMember(`
		SELECT id, carpool_id, name, role, share_weight, device_token_hash, device_token_prefix, enabled,
		       last_heartbeat_at, agent_version, agent_os,
		       detected_account_mask, account_match_status, filtered_count, created_at
		FROM members WHERE device_token_hash = ?
	`, wantHash)
	if err != nil || m == nil {
		return nil, err
	}
	if !ConstantTimeHashEqual(wantHash, m.DeviceTokenHash) {
		return nil, nil
	}
	return m, nil
}

// GetMemberByID 按 ID 查找成员（供会话恢复使用）。
func (s *ServerStore) GetMemberByID(id int64) (*Member, error) {
	return s.scanSingleMember(`
		SELECT id, carpool_id, name, role, share_weight, device_token_hash, device_token_prefix, enabled,
		       last_heartbeat_at, agent_version, agent_os,
		       detected_account_mask, account_match_status, filtered_count, created_at
		FROM members WHERE id = ?
	`, id)
}

// GetMemberByIDInCarpool 严格按 carpool_id + member_id 查询成员，防止跨车越权。
func (s *ServerStore) GetMemberByIDInCarpool(carpoolID, memberID int64) (*Member, error) {
	return s.scanSingleMember(`
		SELECT id, carpool_id, name, role, share_weight, device_token_hash, device_token_prefix, enabled,
		       last_heartbeat_at, agent_version, agent_os,
		       detected_account_mask, account_match_status, filtered_count, created_at
		FROM members WHERE carpool_id = ? AND id = ?
	`, carpoolID, memberID)
}

func (s *ServerStore) scanSingleMember(query string, args ...any) (*Member, error) {
	var m Member
	var enabled int
	err := s.db.QueryRow(query, args...).Scan(
		&m.ID, &m.CarpoolID, &m.Name, &m.Role, &m.ShareWeight, &m.DeviceTokenHash, &m.DeviceTokenPrefix,
		&enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
		&m.DetectedAccountMask, &m.AccountMatchStatus, &m.FilteredCount, &m.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.Enabled = enabled == 1
	return &m, nil
}

// JoinCarpool 在事务内校验防抢号（同名 409）与防超员/锁车（403），为新队友分配座位与独立 device_token。
// 首位上车的成员自动成为车主（captain），其余为乘客（member）。
func (s *ServerStore) JoinCarpool(carpoolID int64, name string) (*Member, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", errors.New("请输入你的昵称")
	}
	if len([]rune(name)) > 32 {
		return nil, "", errors.New("昵称长度不能超过 32 个字符")
	}

	plainToken, tokenHash, displayPrefix, err := GenerateSecretToken("agy_dev_")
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

	var maxSeats, locked int
	if err = tx.QueryRow(`SELECT max_seats, locked FROM carpools WHERE id=?`, carpoolID).Scan(&maxSeats, &locked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}

	// 1. 严格防同名抢占：同车队内已存在该昵称（忽略大小写）一律返回 ErrNicknameTaken (409)，绝不覆盖已有 device_token。
	var dupCount int
	if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND LOWER(TRIM(name))=LOWER(?)`, carpoolID, name).Scan(&dupCount); err != nil {
		return nil, "", err
	}
	if dupCount > 0 {
		err = ErrNicknameTaken
		return nil, "", err
	}

	// 2. 校验手动锁车与满员自动锁车。
	var enabledSeats int
	if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND enabled=1`, carpoolID).Scan(&enabledSeats); err != nil {
		return nil, "", err
	}
	if locked == 1 || enabledSeats >= maxSeats {
		err = ErrCarpoolLockedOrFull
		return nil, "", err
	}

	// 3. 若该车队尚无车主，首位上车者自动成为车主（captain）。
	var captainCount int
	if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND role='captain' AND enabled=1`, carpoolID).Scan(&captainCount); err != nil {
		return nil, "", err
	}
	role := RoleMember
	if captainCount == 0 {
		role = RoleCaptain
	}

	res, err := tx.Exec(`
		INSERT INTO members(carpool_id, name, role, share_weight, device_token_hash, device_token_prefix, enabled, created_at)
		VALUES(?, ?, ?, 1.0, ?, ?, 1, ?)
	`, carpoolID, name, role, tokenHash, displayPrefix, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			err = ErrNicknameTaken
			return nil, "", err
		}
		return nil, "", err
	}
	id, _ := res.LastInsertId()
	if err = tx.Commit(); err != nil {
		return nil, "", err
	}
	m, err := s.GetMemberByIDInCarpool(carpoolID, id)
	return m, plainToken, err
}

// CreateMemberInCarpool 由站长或车主在车队管理后台直接新增成员并返回一次性 device_token。
func (s *ServerStore) CreateMemberInCarpool(carpoolID int64, name, role string, shareWeight float64) (*Member, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", errors.New("成员昵称不能为空")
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

	var maxSeats int
	if err = tx.QueryRow(`SELECT max_seats FROM carpools WHERE id=?`, carpoolID).Scan(&maxSeats); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}
	var dupCount int
	if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND LOWER(TRIM(name))=LOWER(?)`, carpoolID, name).Scan(&dupCount); err != nil {
		return nil, "", err
	}
	if dupCount > 0 {
		err = ErrNicknameTaken
		return nil, "", err
	}
	var enabledSeats int
	if err = tx.QueryRow(`SELECT COUNT(1) FROM members WHERE carpool_id=? AND enabled=1`, carpoolID).Scan(&enabledSeats); err != nil {
		return nil, "", err
	}
	if enabledSeats >= maxSeats {
		err = fmt.Errorf("当前车队已满 %d 个座位，请先移出成员或调整座位数上限", maxSeats)
		return nil, "", err
	}

	res, err := tx.Exec(`
		INSERT INTO members(carpool_id, name, role, share_weight, device_token_hash, device_token_prefix, enabled, created_at)
		VALUES(?, ?, ?, ?, ?, ?, 1, ?)
	`, carpoolID, name, role, shareWeight, hash, displayPrefix, now)
	if err != nil {
		return nil, "", err
	}
	id, _ := res.LastInsertId()
	if err = tx.Commit(); err != nil {
		return nil, "", err
	}
	m, err := s.GetMemberByIDInCarpool(carpoolID, id)
	return m, plain, err
}

// UpdateMemberInCarpool 修改车队内成员信息（严格校验 carpool_id 归属）。
func (s *ServerStore) UpdateMemberInCarpool(carpoolID, memberID int64, name string, shareWeight float64, enabled bool, role string) (*Member, error) {
	existing, err := s.GetMemberByIDInCarpool(carpoolID, memberID)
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
	_, err = s.db.Exec(
		`UPDATE members SET name=?, role=?, share_weight=?, enabled=? WHERE carpool_id=? AND id=?`,
		name, role, shareWeight, enabledInt, carpoolID, memberID,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, fmt.Errorf("成员昵称 %q 已被占用", name)
		}
		return nil, err
	}
	if !enabled {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE member_id=?`, memberID)
	}
	return s.GetMemberByIDInCarpool(carpoolID, memberID)
}

// DeleteMemberInCarpool 删除车队内指定成员（严格校验 carpool_id）。
func (s *ServerStore) DeleteMemberInCarpool(carpoolID, memberID int64) error {
	res, err := s.db.Exec(`DELETE FROM members WHERE carpool_id=? AND id=?`, carpoolID, memberID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE member_id=?`, memberID)
	return nil
}

// ResetMemberDeviceTokenInCarpool 重置车队内指定成员的设备 Token，并作废旧会话，返回一次性明文。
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
	if _, err := s.db.Exec(
		`UPDATE members SET device_token_hash=?, device_token_prefix=? WHERE carpool_id=? AND id=?`,
		hash, displayPrefix, carpoolID, memberID,
	); err != nil {
		return nil, "", err
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE member_id=?`, memberID)
	updated, err := s.GetMemberByIDInCarpool(carpoolID, memberID)
	return updated, plain, err
}

// UpdateHeartbeatWithAccountStatus 更新成员心跳及脱敏后的账号匹配状态（仅在 matched 状态存脱敏掩码，绝不存非目标邮箱）。
func (s *ServerStore) UpdateHeartbeatWithAccountStatus(carpoolID, memberID int64, agentVersion, agentOS, matchStatus, matchedAccountMask string, filteredCount int) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if filteredCount < 0 {
		filteredCount = 0
	}
	if matchStatus != "matched" {
		matchedAccountMask = ""
	}
	_, err := s.db.Exec(`
		UPDATE members
		SET last_heartbeat_at=?, agent_version=?, agent_os=?,
		    account_match_status=?, detected_account_mask=?, filtered_count=?
		WHERE carpool_id=? AND id=?
	`, now, strings.TrimSpace(agentVersion), strings.TrimSpace(agentOS),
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

// IngestRateLimitEvents 幂等写入成员自动扫描到的脱敏限流事件，附带本车队当时窗口消耗快照。
func (s *ServerStore) IngestRateLimitEvents(carpoolID, memberID int64, records []scanner.RateLimitRecord, calcSnapshot func(pool string, at time.Time) (cost5h, cost7d float64)) (inserted int, err error) {
	if len(records) == 0 {
		return 0, nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, r := range records {
		if strings.TrimSpace(r.SessionHash) == "" {
			continue
		}
		at, parseErr := time.Parse(time.RFC3339, r.CreatedAt)
		if parseErr != nil {
			at = time.Now().UTC()
		}
		var cost5h, cost7d float64
		if calcSnapshot != nil {
			cost5h, cost7d = calcSnapshot(r.Pool, at)
		}
		res, execErr := s.db.Exec(`
			INSERT OR IGNORE INTO rate_limit_events(
				carpool_id, member_id, session_hash, step_index, created_at, pool, error_category,
				total_cost_5h_usd, total_cost_7d_usd, ingested_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, carpoolID, memberID, r.SessionHash, r.StepIndex, r.CreatedAt, r.Pool, r.ErrorCategory, cost5h, cost7d, now)
		if execErr != nil {
			return inserted, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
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

// ListPoolSettings 返回指定车队各配额池的 20x 容量基准设置。
func (s *ServerStore) ListPoolSettings(carpoolID int64) (map[string]PoolSetting, error) {
	rows, err := s.db.Query(`
		SELECT carpool_id, pool, cap_5h_usd, cap_7d_usd, cap_5h_calibrated, cap_7d_calibrated, updated_at
		FROM pool_settings WHERE carpool_id=?
	`, carpoolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]PoolSetting)
	for rows.Next() {
		var ps PoolSetting
		var c5, c7 int
		if err := rows.Scan(&ps.CarpoolID, &ps.Pool, &ps.Cap5hUSD, &ps.Cap7dUSD, &c5, &c7, &ps.UpdatedAt); err != nil {
			return nil, err
		}
		ps.Cap5hCalibrated = c5 == 1
		ps.Cap7dCalibrated = c7 == 1
		out[ps.Pool] = ps
	}
	return out, rows.Err()
}

// UpdatePoolCap 更新指定车队某池子 5h 或 7d 的 20x 容量基准。
func (s *ServerStore) UpdatePoolCap(carpoolID int64, pool, windowType string, capUSD float64, calibrated bool) error {
	if capUSD <= 0 {
		return errors.New("容量基准必须大于 0")
	}
	pool = pricing.NormalizePool(pool)
	now := time.Now().UTC().Format(time.RFC3339)
	calInt := 0
	if calibrated {
		calInt = 1
	}
	switch windowType {
	case "5h":
		_, err := s.db.Exec(`UPDATE pool_settings SET cap_5h_usd=?, cap_5h_calibrated=?, updated_at=? WHERE carpool_id=? AND pool=?`, capUSD, calInt, now, carpoolID, pool)
		return err
	case "7d":
		_, err := s.db.Exec(`UPDATE pool_settings SET cap_7d_usd=?, cap_7d_calibrated=?, updated_at=? WHERE carpool_id=? AND pool=?`, capUSD, calInt, now, carpoolID, pool)
		return err
	default:
		return errors.New("窗口类型仅支持 5h 或 7d")
	}
}

// UpdatePoolSetting 车主或站长同时更新某池子的 5h 与 7d 容量基准。
func (s *ServerStore) UpdatePoolSetting(carpoolID int64, pool string, cap5h, cap7d float64) error {
	if cap5h <= 0 || cap7d <= 0 {
		return errors.New("容量基准必须大于 0")
	}
	pool = pricing.NormalizePool(pool)
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(`
		UPDATE pool_settings SET cap_5h_usd=?, cap_7d_usd=?, cap_5h_calibrated=1, cap_7d_calibrated=1, updated_at=?
		WHERE carpool_id=? AND pool=?
	`, cap5h, cap7d, now, carpoolID, pool)
	return err
}

// AddCalibration 记录指定车队的一条 20x 池子容量校准样本。
func (s *ServerStore) AddCalibration(carpoolID int64, c PoolCalibration) (*PoolCalibration, error) {
	c.CarpoolID = carpoolID
	c.Pool = pricing.NormalizePool(c.Pool)
	if c.WindowType != "5h" && c.WindowType != "7d" {
		return nil, errors.New("校准窗口仅支持 5h 或 7d")
	}
	if c.TotalCostUSD <= 0 {
		return nil, errors.New("校准金额必须大于 0")
	}
	if c.CreatedAt == "" {
		c.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	adoptedInt := 0
	if c.Adopted {
		adoptedInt = 1
	}
	res, err := s.db.Exec(`
		INSERT INTO pool_calibrations(carpool_id, pool, window_type, total_cost_usd, source, reported_by, reported_by_name, note, adopted, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, carpoolID, c.Pool, c.WindowType, c.TotalCostUSD, c.Source, c.ReportedBy, c.ReportedByName, strings.TrimSpace(c.Note), adoptedInt, c.CreatedAt)
	if err != nil {
		return nil, err
	}
	c.ID, _ = res.LastInsertId()
	if c.Adopted {
		if err := s.UpdatePoolCap(carpoolID, c.Pool, c.WindowType, c.TotalCostUSD, true); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// ListRecentCalibrations 返回指定车队近期池子校准样本。
func (s *ServerStore) ListRecentCalibrations(carpoolID int64, limit int) ([]PoolCalibration, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT id, carpool_id, pool, window_type, total_cost_usd, source, reported_by, reported_by_name, note, adopted, created_at
		FROM pool_calibrations WHERE carpool_id=? ORDER BY created_at DESC, id DESC LIMIT ?
	`, carpoolID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]PoolCalibration, 0)
	for rows.Next() {
		var c PoolCalibration
		var adopted int
		if err := rows.Scan(
			&c.ID, &c.CarpoolID, &c.Pool, &c.WindowType, &c.TotalCostUSD, &c.Source,
			&c.ReportedBy, &c.ReportedByName, &c.Note, &adopted, &c.CreatedAt,
		); err != nil {
			return nil, err
		}
		c.Adopted = adopted == 1
		list = append(list, c)
	}
	return list, rows.Err()
}

// ListRecentRateLimits 返回指定车队近期成员自动上报的限流事件。
func (s *ServerStore) ListRecentRateLimits(carpoolID int64, limit int) ([]RateLimitEventRow, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT r.id, r.carpool_id, r.member_id, m.name, r.session_hash, r.step_index, r.created_at,
		       r.pool, r.error_category, r.total_cost_5h_usd, r.total_cost_7d_usd, r.adopted_window
		FROM rate_limit_events r
		JOIN members m ON m.id = r.member_id
		WHERE r.carpool_id = ?
		ORDER BY r.created_at DESC, r.id DESC
		LIMIT ?
	`, carpoolID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]RateLimitEventRow, 0)
	for rows.Next() {
		var r RateLimitEventRow
		if err := rows.Scan(
			&r.ID, &r.CarpoolID, &r.MemberID, &r.MemberName, &r.SessionHash, &r.StepIndex, &r.CreatedAt,
			&r.Pool, &r.ErrorCategory, &r.TotalCost5hUSD, &r.TotalCost7dUSD, &r.AdoptedWindow,
		); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// GetRateLimitEventByID 严格按 carpool_id + id 获取一条自动限流事件。
func (s *ServerStore) GetRateLimitEventByID(carpoolID, id int64) (*RateLimitEventRow, error) {
	var r RateLimitEventRow
	err := s.db.QueryRow(`
		SELECT r.id, r.carpool_id, r.member_id, m.name, r.session_hash, r.step_index, r.created_at,
		       r.pool, r.error_category, r.total_cost_5h_usd, r.total_cost_7d_usd, r.adopted_window
		FROM rate_limit_events r
		JOIN members m ON m.id = r.member_id
		WHERE r.carpool_id = ? AND r.id = ?
	`, carpoolID, id).Scan(
		&r.ID, &r.CarpoolID, &r.MemberID, &r.MemberName, &r.SessionHash, &r.StepIndex, &r.CreatedAt,
		&r.Pool, &r.ErrorCategory, &r.TotalCost5hUSD, &r.TotalCost7dUSD, &r.AdoptedWindow,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// MarkRateLimitAdopted 将车队内某条自动限流事件标记为已采纳。
func (s *ServerStore) MarkRateLimitAdopted(carpoolID, id int64, windowType string) error {
	_, err := s.db.Exec(`UPDATE rate_limit_events SET adopted_window=? WHERE carpool_id=? AND id=?`, windowType, carpoolID, id)
	return err
}
