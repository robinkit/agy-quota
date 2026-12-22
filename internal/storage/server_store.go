package storage

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

// Member 表示拼车成员记录（数据库不存明文 Token，仅存 SHA-256 哈希）。
type Member struct {
	ID                 int64   `json:"id"`
	Name               string  `json:"name"`
	Role               string  `json:"role"`
	ShareWeight        float64 `json:"share_weight"`
	TokenHash          string  `json:"-"`
	TokenPrefix        string  `json:"token_prefix"`
	Enabled            bool    `json:"enabled"`
	LastHeartbeatAt    string  `json:"last_heartbeat_at"`
	AgentVersion       string  `json:"agent_version"`
	AgentOS            string  `json:"agent_os"`
	AccountMatchStatus string  `json:"account_match_status"`
	AccountMasked      string  `json:"account_masked"`
	FilteredCount      int     `json:"filtered_count"`
	CreatedAt          string  `json:"created_at"`
}

// AccountFilterSettings 表示团队全局的 Google 账号绑定与过滤规则。
type AccountFilterSettings struct {
	BoundAccounts      []string `json:"bound_accounts"`
	BoundAccountsRaw   string   `json:"bound_accounts_raw"`
	StrictAccountMatch bool     `json:"strict_account_match"`
	UpdatedAt          string   `json:"updated_at"`
}

// UsageEventRow 表示服务端持久化的单条模型调用记录。
type UsageEventRow struct {
	ID              int64  `json:"id"`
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

// PoolSetting 表示单个配额池的 20x 容量基准设置。
type PoolSetting struct {
	Pool            string  `json:"pool"`
	Cap5hUSD        float64 `json:"cap_5h_usd"`
	Cap7dUSD        float64 `json:"cap_7d_usd"`
	Cap5hCalibrated bool    `json:"cap_5h_calibrated"`
	Cap7dCalibrated bool    `json:"cap_7d_calibrated"`
	UpdatedAt       string  `json:"updated_at"`
}

// PoolCalibration 表示一次 20x 池子容量校准样本快照。
type PoolCalibration struct {
	ID             int64   `json:"id"`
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

// OpenServerStore 打开或创建服务端 SQLite 数据库并执行建表迁移。
func OpenServerStore(dbPath string) (*ServerStore, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("创建数据库目录失败: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 数据库失败: %w", err)
	}
	// 纯 Go SQLite 串行化写入连接，杜绝高并发下 SQLITE_BUSY。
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
CREATE TABLE IF NOT EXISTS members (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	role TEXT NOT NULL DEFAULT 'member',
	share_weight REAL NOT NULL DEFAULT 1.0,
	token_hash TEXT NOT NULL UNIQUE,
	token_prefix TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	last_heartbeat_at TEXT NOT NULL DEFAULT '',
	agent_version TEXT NOT NULL DEFAULT '',
	agent_os TEXT NOT NULL DEFAULT '',
	account_match_status TEXT NOT NULL DEFAULT '',
	account_masked TEXT NOT NULL DEFAULT '',
	filtered_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	member_id INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS usage_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	member_id INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	session_hash TEXT NOT NULL,
	step_index INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	model TEXT NOT NULL,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	ingested_at TEXT NOT NULL,
	UNIQUE(member_id, session_hash, step_index)
);
CREATE INDEX IF NOT EXISTS idx_usage_events_created_at ON usage_events(created_at);
CREATE INDEX IF NOT EXISTS idx_usage_events_member_time ON usage_events(member_id, created_at);

CREATE TABLE IF NOT EXISTS rate_limit_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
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
	UNIQUE(member_id, session_hash, step_index)
);
CREATE INDEX IF NOT EXISTS idx_rate_limit_created_at ON rate_limit_events(created_at);

CREATE TABLE IF NOT EXISTS model_pricing (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	model_pattern TEXT NOT NULL UNIQUE,
	pool TEXT NOT NULL,
	input_price REAL NOT NULL,
	cache_read_price REAL NOT NULL,
	output_price REAL NOT NULL,
	note TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pool_settings (
	pool TEXT PRIMARY KEY,
	cap_5h_usd REAL NOT NULL,
	cap_7d_usd REAL NOT NULL,
	cap_5h_calibrated INTEGER NOT NULL DEFAULT 0,
	cap_7d_calibrated INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pool_calibrations (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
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
CREATE INDEX IF NOT EXISTS idx_pool_calibrations_created_at ON pool_calibrations(created_at);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("数据库建表失败: %w", err)
	}
	// 兼容旧版数据库平滑增量补齐列。
	alterCols := [][3]string{
		{"members", "account_match_status", "TEXT NOT NULL DEFAULT ''"},
		{"members", "account_masked", "TEXT NOT NULL DEFAULT ''"},
		{"members", "filtered_count", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range alterCols {
		if err := ensureTableColumn(s.db, c[0], c[1], c[2]); err != nil {
			return fmt.Errorf("迁移表 %s.%s 失败: %w", c[0], c[1], err)
		}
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

// HashToken 返回明文 Token 的 SHA-256 小写十六进制摘要。
func HashToken(plain string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(plain)))
	return hex.EncodeToString(sum[:])
}

// TokenDisplayPrefix 返回脱敏后的前缀用于界面辨识。
func TokenDisplayPrefix(plain string) string {
	p := strings.TrimSpace(plain)
	if len(p) <= 12 {
		return p + "..."
	}
	return p[:12] + "..."
}

// GenerateToken 生成高强度随机 Token（24 字节随机熵 -> 48 位 hex）。
func GenerateToken(prefix string) (plain, hash, displayPrefix string, err error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", err
	}
	plain = prefix + hex.EncodeToString(buf)
	return plain, HashToken(plain), TokenDisplayPrefix(plain), nil
}

// EnsureBootstrap 初始化默认模型单价、默认池容量估算值及首个管理员账号。
// 若自动生成了管理员 Token，返回明文（仅首次启动打印一次）；若已存在管理员或由环境变量指定，返回空字符串。
func (s *ServerStore) EnsureBootstrap(envAdminToken string) (generatedAdminToken string, err error) {
	now := time.Now().UTC().Format(time.RFC3339)

	// 1. 初始化默认模型单价表（仅表为空时注入）。
	var priceCount int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM model_pricing`).Scan(&priceCount); err != nil {
		return "", err
	}
	if priceCount == 0 {
		for _, p := range pricing.DefaultPrices() {
			if _, err := s.db.Exec(
				`INSERT OR IGNORE INTO model_pricing(model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at) VALUES(?, ?, ?, ?, ?, ?, ?)`,
				strings.ToLower(p.ModelPattern), p.Pool, p.InputPrice, p.CacheReadPrice, p.OutputPrice, p.Note, now,
			); err != nil {
				return "", err
			}
		}
	}

	// 2. 初始化默认双池 20x 参考估算容量（未校准状态）。
	defaultCaps := []PoolSetting{
		{Pool: pricing.PoolGemini, Cap5hUSD: 60.0, Cap7dUSD: 400.0},
		{Pool: pricing.PoolClaudeGPT, Cap5hUSD: 40.0, Cap7dUSD: 250.0},
	}
	for _, cap := range defaultCaps {
		if _, err := s.db.Exec(
			`INSERT OR IGNORE INTO pool_settings(pool, cap_5h_usd, cap_7d_usd, cap_5h_calibrated, cap_7d_calibrated, updated_at) VALUES(?, ?, ?, 0, 0, ?)`,
			cap.Pool, cap.Cap5hUSD, cap.Cap7dUSD, now,
		); err != nil {
			return "", err
		}
	}

	// 3. 初始化首个管理员账号。
	var adminCount int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM members WHERE role = 'admin'`).Scan(&adminCount); err != nil {
		return "", err
	}
	if adminCount == 0 {
		plain := strings.TrimSpace(envAdminToken)
		var hash, prefix string
		if plain != "" {
			hash = HashToken(plain)
			prefix = TokenDisplayPrefix(plain)
		} else {
			plain, hash, prefix, err = GenerateToken("agy_adm_")
			if err != nil {
				return "", err
			}
			generatedAdminToken = plain
		}
		if _, err := s.db.Exec(
			`INSERT INTO members(name, role, share_weight, token_hash, token_prefix, enabled, created_at) VALUES(?, 'admin', 1.0, ?, ?, 1, ?)`,
			"管理员", hash, prefix, now,
		); err != nil {
			return "", err
		}
	}
	return generatedAdminToken, nil
}

// ListMembers 返回全部成员列表。
func (s *ServerStore) ListMembers() ([]Member, error) {
	rows, err := s.db.Query(`
		SELECT id, name, role, share_weight, token_hash, token_prefix, enabled,
		       last_heartbeat_at, agent_version, agent_os,
		       account_match_status, account_masked, filtered_count, created_at
		FROM members ORDER BY CASE WHEN role='admin' THEN 0 ELSE 1 END, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	members := make([]Member, 0)
	for rows.Next() {
		var m Member
		var enabled int
		if err := rows.Scan(
			&m.ID, &m.Name, &m.Role, &m.ShareWeight, &m.TokenHash, &m.TokenPrefix,
			&enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
			&m.AccountMatchStatus, &m.AccountMasked, &m.FilteredCount, &m.CreatedAt,
		); err != nil {
			return nil, err
		}
		m.Enabled = enabled == 1
		members = append(members, m)
	}
	return members, rows.Err()
}

// GetMemberByToken 根据明文 Token 的 SHA-256 哈希查找成员。
func (s *ServerStore) GetMemberByToken(plainToken string) (*Member, error) {
	hash := HashToken(plainToken)
	return s.scanSingleMember(`
		SELECT id, name, role, share_weight, token_hash, token_prefix, enabled,
		       last_heartbeat_at, agent_version, agent_os,
		       account_match_status, account_masked, filtered_count, created_at
		FROM members WHERE token_hash = ?
	`, hash)
}

// GetMemberByID 按 ID 查找成员。
func (s *ServerStore) GetMemberByID(id int64) (*Member, error) {
	return s.scanSingleMember(`
		SELECT id, name, role, share_weight, token_hash, token_prefix, enabled,
		       last_heartbeat_at, agent_version, agent_os,
		       account_match_status, account_masked, filtered_count, created_at
		FROM members WHERE id = ?
	`, id)
}

func (s *ServerStore) scanSingleMember(query string, args ...any) (*Member, error) {
	var m Member
	var enabled int
	err := s.db.QueryRow(query, args...).Scan(
		&m.ID, &m.Name, &m.Role, &m.ShareWeight, &m.TokenHash, &m.TokenPrefix,
		&enabled, &m.LastHeartbeatAt, &m.AgentVersion, &m.AgentOS,
		&m.AccountMatchStatus, &m.AccountMasked, &m.FilteredCount, &m.CreatedAt,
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

// CreateMember 新增拼车成员并返回一次性明文 Token。
func (s *ServerStore) CreateMember(name, role string, shareWeight float64) (*Member, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", errors.New("成员名称不能为空")
	}
	if role != "admin" {
		role = "member"
	}
	if shareWeight <= 0 {
		shareWeight = 1.0
	}
	prefixTag := "agy_mem_"
	if role == "admin" {
		prefixTag = "agy_adm_"
	}
	plain, hash, displayPrefix, err := GenerateToken(prefixTag)
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.db.Exec(
		`INSERT INTO members(name, role, share_weight, token_hash, token_prefix, enabled, created_at) VALUES(?, ?, ?, ?, ?, 1, ?)`,
		name, role, shareWeight, hash, displayPrefix, now,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, "", fmt.Errorf("成员名称 %q 已存在", name)
		}
		return nil, "", err
	}
	id, _ := res.LastInsertId()
	m, err := s.GetMemberByID(id)
	return m, plain, err
}

// UpdateMember 修改成员名称、角色、权重或启用状态。
func (s *ServerStore) UpdateMember(id int64, name string, shareWeight float64, enabled bool, role string) (*Member, error) {
	existing, err := s.GetMemberByID(id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, errors.New("成员不存在")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = existing.Name
	}
	if shareWeight <= 0 {
		shareWeight = existing.ShareWeight
	}
	if role != "admin" && role != "member" {
		role = existing.Role
	}
	// 防止禁用或降级最后一个启用的管理员，避免系统被锁死。
	if existing.Role == "admin" && (role != "admin" || !enabled) {
		var otherAdmins int
		if err := s.db.QueryRow(`SELECT COUNT(1) FROM members WHERE role='admin' AND enabled=1 AND id != ?`, id).Scan(&otherAdmins); err != nil {
			return nil, err
		}
		if otherAdmins == 0 {
			return nil, errors.New("至少保留一位启用中的管理员")
		}
	}

	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	_, err = s.db.Exec(
		`UPDATE members SET name=?, role=?, share_weight=?, enabled=? WHERE id=?`,
		name, role, shareWeight, enabledInt, id,
	)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, fmt.Errorf("成员名称 %q 已被占用", name)
		}
		return nil, err
	}
	// 若成员被禁用，立即清除其所有登录态。
	if !enabled {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE member_id=?`, id)
	}
	return s.GetMemberByID(id)
}

// DeleteMember 删除成员（保留最后一个管理员）。
func (s *ServerStore) DeleteMember(id int64) error {
	existing, err := s.GetMemberByID(id)
	if err != nil {
		return err
	}
	if existing == nil {
		return errors.New("成员不存在")
	}
	if existing.Role == "admin" {
		var otherAdmins int
		if err := s.db.QueryRow(`SELECT COUNT(1) FROM members WHERE role='admin' AND id != ?`, id).Scan(&otherAdmins); err != nil {
			return err
		}
		if otherAdmins == 0 {
			return errors.New("不能删除唯一的管理员账号")
		}
	}
	_, err = s.db.Exec(`DELETE FROM members WHERE id=?`, id)
	return err
}

// ResetMemberToken 重置指定成员的专属 Token，同时作废旧会话，返回一次性明文。
func (s *ServerStore) ResetMemberToken(id int64) (*Member, string, error) {
	existing, err := s.GetMemberByID(id)
	if err != nil {
		return nil, "", err
	}
	if existing == nil {
		return nil, "", errors.New("成员不存在")
	}
	prefixTag := "agy_mem_"
	if existing.Role == "admin" {
		prefixTag = "agy_adm_"
	}
	plain, hash, displayPrefix, err := GenerateToken(prefixTag)
	if err != nil {
		return nil, "", err
	}
	if _, err := s.db.Exec(`UPDATE members SET token_hash=?, token_prefix=? WHERE id=?`, hash, displayPrefix, id); err != nil {
		return nil, "", err
	}
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE member_id=?`, id)
	updated, err := s.GetMemberByID(id)
	return updated, plain, err
}

// UpdateHeartbeat 更新成员采集器心跳信息。
func (s *ServerStore) UpdateHeartbeat(memberID int64, agentVersion, agentOS string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(
		`UPDATE members SET last_heartbeat_at=?, agent_version=?, agent_os=? WHERE id=?`,
		now, strings.TrimSpace(agentVersion), strings.TrimSpace(agentOS), memberID,
	)
	return err
}

// UpdateHeartbeatWithAccountStatus 更新成员心跳及脱敏后的账号匹配状态（仅在匹配时存脱敏掩码，绝不存非目标邮箱）。
func (s *ServerStore) UpdateHeartbeatWithAccountStatus(memberID int64, agentVersion, agentOS, matchStatus, matchedAccountMask string, filteredCount int) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if filteredCount < 0 {
		filteredCount = 0
	}
	// 仅在 matched 状态允许保存匹配到的账号掩码，杜绝意外留存非目标邮箱信息。
	if matchStatus != "matched" {
		matchedAccountMask = ""
	}
	_, err := s.db.Exec(`
		UPDATE members
		SET last_heartbeat_at=?, agent_version=?, agent_os=?,
		    account_match_status=?, account_masked=?, filtered_count=?
		WHERE id=?
	`, now, strings.TrimSpace(agentVersion), strings.TrimSpace(agentOS),
		strings.TrimSpace(matchStatus), strings.TrimSpace(matchedAccountMask), filteredCount, memberID)
	return err
}

// GetAccountFilterSettings 读取团队全局绑定 Google 账号过滤规则。
func (s *ServerStore) GetAccountFilterSettings() (AccountFilterSettings, error) {
	out := AccountFilterSettings{
		BoundAccounts:      []string{},
		StrictAccountMatch: true,
	}
	rows, err := s.db.Query(`SELECT key, value, updated_at FROM settings WHERE key IN ('bound_accounts', 'strict_account_match')`)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	var latestUpdated string
	for rows.Next() {
		var k, v, u string
		if err := rows.Scan(&k, &v, &u); err != nil {
			return out, err
		}
		if u > latestUpdated {
			latestUpdated = u
		}
		switch k {
		case "bound_accounts":
			out.BoundAccounts = scanner.ParseBoundAccounts(v)
			out.BoundAccountsRaw = scanner.FormatBoundAccounts(out.BoundAccounts)
		case "strict_account_match":
			out.StrictAccountMatch = !strings.EqualFold(strings.TrimSpace(v), "false")
		}
	}
	out.UpdatedAt = latestUpdated
	return out, rows.Err()
}

// SaveAccountFilterSettings 保存团队全局绑定 Google 账号过滤规则。
func (s *ServerStore) SaveAccountFilterSettings(boundAccountsRaw string, strict bool) (AccountFilterSettings, error) {
	parsed := scanner.ParseBoundAccounts(boundAccountsRaw)
	formatted := scanner.FormatBoundAccounts(parsed)
	strictVal := "true"
	if !strict {
		strictVal = "false"
	}
	now := time.Now().UTC().Format(time.RFC3339)

	tx, err := s.db.Begin()
	if err != nil {
		return AccountFilterSettings{}, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, kv := range [][2]string{
		{"bound_accounts", formatted},
		{"strict_account_match", strictVal},
	} {
		if _, err = tx.Exec(`
			INSERT INTO settings(key, value, updated_at)
			VALUES(?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at
		`, kv[0], kv[1], now); err != nil {
			return AccountFilterSettings{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return AccountFilterSettings{}, err
	}
	return AccountFilterSettings{
		BoundAccounts:      parsed,
		BoundAccountsRaw:   formatted,
		StrictAccountMatch: strict,
		UpdatedAt:          now,
	}, nil
}

// CreateSession 为登录成功的成员签发 Web 会话，返回明文 Cookie 值。
func (s *ServerStore) CreateSession(memberID int64, ttl time.Duration) (string, time.Time, error) {
	plain, hash, _, err := GenerateToken("agy_sess_")
	if err != nil {
		return "", time.Time{}, err
	}
	now := time.Now().UTC()
	exp := now.Add(ttl)
	if _, err := s.db.Exec(
		`INSERT INTO sessions(token_hash, member_id, expires_at, created_at) VALUES(?, ?, ?, ?)`,
		hash, memberID, exp.Format(time.RFC3339), now.Format(time.RFC3339),
	); err != nil {
		return "", time.Time{}, err
	}
	// 顺手清理过期会话。
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, now.Format(time.RFC3339))
	return plain, exp, nil
}

// GetMemberBySession 校验 Cookie 会话并返回对应启用中的成员。
func (s *ServerStore) GetMemberBySession(plainSession string) (*Member, error) {
	if strings.TrimSpace(plainSession) == "" {
		return nil, nil
	}
	hash := HashToken(plainSession)
	now := time.Now().UTC().Format(time.RFC3339)
	var memberID int64
	err := s.db.QueryRow(
		`SELECT member_id FROM sessions WHERE token_hash=? AND expires_at > ?`,
		hash, now,
	).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m, err := s.GetMemberByID(memberID)
	if err != nil || m == nil || !m.Enabled {
		return nil, err
	}
	return m, nil
}

// DeleteSession 注销指定会话。
func (s *ServerStore) DeleteSession(plainSession string) error {
	if strings.TrimSpace(plainSession) == "" {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, HashToken(plainSession))
	return err
}

// IngestUsageEvents 幂等批量写入成员模型调用记录（按 member_id + session_hash + step_index 去重）。
func (s *ServerStore) IngestUsageEvents(memberID int64, records []scanner.UsageRecord) (inserted int, err error) {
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
			member_id, session_hash, step_index, created_at, model,
			input_tokens, cache_read_tokens, output_tokens, ingested_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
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
			memberID, r.SessionHash, r.StepIndex, r.CreatedAt, r.Model,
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

// IngestRateLimitEvents 幂等写入成员自动扫描到的脱敏限流事件，并附带当时窗口全队消耗快照。
func (s *ServerStore) IngestRateLimitEvents(memberID int64, records []scanner.RateLimitRecord, calcSnapshot func(pool string, at time.Time) (cost5h, cost7d float64)) (inserted int, err error) {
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
				member_id, session_hash, step_index, created_at, pool, error_category,
				total_cost_5h_usd, total_cost_7d_usd, ingested_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, memberID, r.SessionHash, r.StepIndex, r.CreatedAt, r.Pool, r.ErrorCategory, cost5h, cost7d, now)
		if execErr != nil {
			return inserted, execErr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			inserted++
		}
	}
	return inserted, nil
}

// QueryUsageEventsSince 查询指定时间点（含）至结束时间点（含）内的全部调用事件。
func (s *ServerStore) QueryUsageEventsSince(startUTC, endUTC time.Time) ([]UsageEventRow, error) {
	rows, err := s.db.Query(`
		SELECT id, member_id, session_hash, step_index, created_at, model, input_tokens, cache_read_tokens, output_tokens
		FROM usage_events
		WHERE created_at >= ? AND created_at <= ?
		ORDER BY created_at ASC
	`, startUTC.UTC().Format(time.RFC3339), endUTC.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]UsageEventRow, 0)
	for rows.Next() {
		var r UsageEventRow
		if err := rows.Scan(
			&r.ID, &r.MemberID, &r.SessionHash, &r.StepIndex, &r.CreatedAt,
			&r.Model, &r.InputTokens, &r.CacheReadTokens, &r.OutputTokens,
		); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// ListPricing 返回当前模型单价表。
func (s *ServerStore) ListPricing() ([]pricing.ModelPrice, error) {
	rows, err := s.db.Query(`
		SELECT id, model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at
		FROM model_pricing ORDER BY pool ASC, model_pattern ASC
	`)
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

// UpsertPricing 新增或更新一条模型单价配置，修改后历史统计立即按新价格重算。
func (s *ServerStore) UpsertPricing(p pricing.ModelPrice) (*pricing.ModelPrice, error) {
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
		INSERT INTO model_pricing(model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(model_pattern) DO UPDATE SET
			pool=excluded.pool,
			input_price=excluded.input_price,
			cache_read_price=excluded.cache_read_price,
			output_price=excluded.output_price,
			note=excluded.note,
			updated_at=excluded.updated_at
	`, pattern, pool, p.InputPrice, p.CacheReadPrice, p.OutputPrice, strings.TrimSpace(p.Note), now)
	if err != nil {
		return nil, err
	}

	var out pricing.ModelPrice
	err = s.db.QueryRow(`
		SELECT id, model_pattern, pool, input_price, cache_read_price, output_price, note, updated_at
		FROM model_pricing WHERE model_pattern=?
	`, pattern).Scan(
		&out.ID, &out.ModelPattern, &out.Pool, &out.InputPrice, &out.CacheReadPrice, &out.OutputPrice, &out.Note, &out.UpdatedAt,
	)
	return &out, err
}

// DeletePricing 删除指定单价记录。
func (s *ServerStore) DeletePricing(id int64) error {
	_, err := s.db.Exec(`DELETE FROM model_pricing WHERE id=?`, id)
	return err
}

// ListPoolSettings 返回各配额池的 20x 容量基准设置。
func (s *ServerStore) ListPoolSettings() (map[string]PoolSetting, error) {
	rows, err := s.db.Query(`
		SELECT pool, cap_5h_usd, cap_7d_usd, cap_5h_calibrated, cap_7d_calibrated, updated_at
		FROM pool_settings
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]PoolSetting)
	for rows.Next() {
		var ps PoolSetting
		var c5, c7 int
		if err := rows.Scan(&ps.Pool, &ps.Cap5hUSD, &ps.Cap7dUSD, &c5, &c7, &ps.UpdatedAt); err != nil {
			return nil, err
		}
		ps.Cap5hCalibrated = c5 == 1
		ps.Cap7dCalibrated = c7 == 1
		out[ps.Pool] = ps
	}
	return out, rows.Err()
}

// UpdatePoolCap 更新指定池子 5h 或 7d 的 20x 容量基准。
func (s *ServerStore) UpdatePoolCap(pool, windowType string, capUSD float64, calibrated bool) error {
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
		_, err := s.db.Exec(`UPDATE pool_settings SET cap_5h_usd=?, cap_5h_calibrated=?, updated_at=? WHERE pool=?`, capUSD, calInt, now, pool)
		return err
	case "7d":
		_, err := s.db.Exec(`UPDATE pool_settings SET cap_7d_usd=?, cap_7d_calibrated=?, updated_at=? WHERE pool=?`, capUSD, calInt, now, pool)
		return err
	default:
		return errors.New("窗口类型仅支持 5h 或 7d")
	}
}

// UpdatePoolSetting 管理员同时更新某池子的 5h 与 7d 容量基准。
func (s *ServerStore) UpdatePoolSetting(pool string, cap5h, cap7d float64) error {
	if cap5h <= 0 || cap7d <= 0 {
		return errors.New("容量基准必须大于 0")
	}
	pool = pricing.NormalizePool(pool)
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(`
		UPDATE pool_settings SET cap_5h_usd=?, cap_7d_usd=?, cap_5h_calibrated=1, cap_7d_calibrated=1, updated_at=?
		WHERE pool=?
	`, cap5h, cap7d, now, pool)
	return err
}

// AddCalibration 记录一条 20x 池子容量校准样本，并在 adopt=true 时更新当前容量基准。
func (s *ServerStore) AddCalibration(c PoolCalibration) (*PoolCalibration, error) {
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
		INSERT INTO pool_calibrations(pool, window_type, total_cost_usd, source, reported_by, reported_by_name, note, adopted, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.Pool, c.WindowType, c.TotalCostUSD, c.Source, c.ReportedBy, c.ReportedByName, strings.TrimSpace(c.Note), adoptedInt, c.CreatedAt)
	if err != nil {
		return nil, err
	}
	c.ID, _ = res.LastInsertId()
	if c.Adopted {
		if err := s.UpdatePoolCap(c.Pool, c.WindowType, c.TotalCostUSD, true); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// ListRecentCalibrations 返回近期池子校准样本。
func (s *ServerStore) ListRecentCalibrations(limit int) ([]PoolCalibration, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT id, pool, window_type, total_cost_usd, source, reported_by, reported_by_name, note, adopted, created_at
		FROM pool_calibrations ORDER BY created_at DESC, id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]PoolCalibration, 0)
	for rows.Next() {
		var c PoolCalibration
		var adopted int
		if err := rows.Scan(
			&c.ID, &c.Pool, &c.WindowType, &c.TotalCostUSD, &c.Source,
			&c.ReportedBy, &c.ReportedByName, &c.Note, &adopted, &c.CreatedAt,
		); err != nil {
			return nil, err
		}
		c.Adopted = adopted == 1
		list = append(list, c)
	}
	return list, rows.Err()
}

// ListRecentRateLimits 返回近期成员自动上报的限流事件。
func (s *ServerStore) ListRecentRateLimits(limit int) ([]RateLimitEventRow, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT r.id, r.member_id, m.name, r.session_hash, r.step_index, r.created_at,
		       r.pool, r.error_category, r.total_cost_5h_usd, r.total_cost_7d_usd, r.adopted_window
		FROM rate_limit_events r
		JOIN members m ON m.id = r.member_id
		ORDER BY r.created_at DESC, r.id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]RateLimitEventRow, 0)
	for rows.Next() {
		var r RateLimitEventRow
		if err := rows.Scan(
			&r.ID, &r.MemberID, &r.MemberName, &r.SessionHash, &r.StepIndex, &r.CreatedAt,
			&r.Pool, &r.ErrorCategory, &r.TotalCost5hUSD, &r.TotalCost7dUSD, &r.AdoptedWindow,
		); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// GetRateLimitEventByID 按 ID 获取一条自动限流事件。
func (s *ServerStore) GetRateLimitEventByID(id int64) (*RateLimitEventRow, error) {
	var r RateLimitEventRow
	err := s.db.QueryRow(`
		SELECT r.id, r.member_id, m.name, r.session_hash, r.step_index, r.created_at,
		       r.pool, r.error_category, r.total_cost_5h_usd, r.total_cost_7d_usd, r.adopted_window
		FROM rate_limit_events r
		JOIN members m ON m.id = r.member_id
		WHERE r.id = ?
	`, id).Scan(
		&r.ID, &r.MemberID, &r.MemberName, &r.SessionHash, &r.StepIndex, &r.CreatedAt,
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

// MarkRateLimitAdopted 将某条自动限流事件标记为已采纳。
func (s *ServerStore) MarkRateLimitAdopted(id int64, windowType string) error {
	_, err := s.db.Exec(`UPDATE rate_limit_events SET adopted_window=? WHERE id=?`, windowType, id)
	return err
}
