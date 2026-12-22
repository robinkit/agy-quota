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

	"github.com/agy-quota/agy-quota/internal/scanner"
)

// FileOffset 保存单个本地 transcript.jsonl 的扫描偏移状态（仅存本机，不上传）。
type FileOffset struct {
	FilePath  string
	Offset    int64
	LastModel string
}

// LocalUsageRow 表示采集器本地缓存的一条模型调用记录。
type LocalUsageRow struct {
	ID              int64  `json:"id"`
	SessionHash     string `json:"session_hash"`
	StepIndex       int    `json:"step_index"`
	CreatedAt       string `json:"created_at"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	Synced          bool   `json:"synced"`
	UploadSkipped   bool   `json:"upload_skipped"`
}

// LocalRateLimitRow 表示采集器本地缓存的一条脱敏限流记录。
type LocalRateLimitRow struct {
	ID            int64  `json:"id"`
	SessionHash   string `json:"session_hash"`
	StepIndex     int    `json:"step_index"`
	CreatedAt     string `json:"created_at"`
	Pool          string `json:"pool"`
	ErrorCategory string `json:"error_category"`
	Synced        bool   `json:"synced"`
	UploadSkipped bool   `json:"upload_skipped"`
}

// LocalSyncStats 汇总本机缓存记录的同步计数。
type LocalSyncStats struct {
	TotalUsage      int `json:"total_usage"`
	SyncedUsage     int `json:"synced_usage"`
	PendingUsage    int `json:"pending_usage"`
	SkippedUsage    int `json:"skipped_usage"`
	TotalRateLimits int `json:"total_rate_limits"`
	PendingLimits   int `json:"pending_rate_limits"`
}

// AgentStore 封装采集器本机 SQLite 缓存。
type AgentStore struct {
	db *sql.DB
}

// OpenAgentStore 打开或创建采集器本机 SQLite 缓存。
func OpenAgentStore(dbPath string) (*AgentStore, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("创建本机缓存目录失败: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开本机缓存数据库失败: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	for _, p := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
	} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, err
		}
	}

	s := &AgentStore{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭本机缓存数据库。
func (s *AgentStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *AgentStore) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS scan_offsets (
	file_path TEXT PRIMARY KEY,
	offset INTEGER NOT NULL DEFAULT 0,
	last_model TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS local_usage_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_hash TEXT NOT NULL,
	step_index INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	model TEXT NOT NULL,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	synced INTEGER NOT NULL DEFAULT 0,
	upload_skipped INTEGER NOT NULL DEFAULT 0,
	UNIQUE(session_hash, step_index)
);
CREATE INDEX IF NOT EXISTS idx_local_usage_created_at ON local_usage_events(created_at);
CREATE INDEX IF NOT EXISTS idx_local_usage_sync ON local_usage_events(synced, upload_skipped);

CREATE TABLE IF NOT EXISTS local_rate_limit_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_hash TEXT NOT NULL,
	step_index INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	pool TEXT NOT NULL,
	error_category TEXT NOT NULL,
	synced INTEGER NOT NULL DEFAULT 0,
	upload_skipped INTEGER NOT NULL DEFAULT 0,
	UNIQUE(session_hash, step_index)
);
CREATE INDEX IF NOT EXISTS idx_local_rl_sync ON local_rate_limit_events(synced, upload_skipped);
`
	_, err := s.db.Exec(schema)
	return err
}

// GetFileOffset 读取指定文件的已扫描字节偏移量。
func (s *AgentStore) GetFileOffset(filePath string) (FileOffset, error) {
	var fo FileOffset
	fo.FilePath = filePath
	err := s.db.QueryRow(`SELECT offset, last_model FROM scan_offsets WHERE file_path=?`, filePath).Scan(&fo.Offset, &fo.LastModel)
	if errors.Is(err, sql.ErrNoRows) {
		return fo, nil
	}
	return fo, err
}

// SaveFileOffset 保存文件最新字节偏移量。
func (s *AgentStore) SaveFileOffset(filePath string, offset int64, lastModel string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(`
		INSERT INTO scan_offsets(file_path, offset, last_model, updated_at)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(file_path) DO UPDATE SET
			offset=excluded.offset,
			last_model=excluded.last_model,
			updated_at=excluded.updated_at
	`, filePath, offset, lastModel, now)
	return err
}

// SaveScannedRecords 将一次增量扫描产出的脱敏记录写入本机缓存（按 session_hash + step_index 去重）。
// 当 uploadSkipped=true（暂停上报/个人号模式）时，记录被标记为跳过上报，恢复上报后也不会上传。
func (s *AgentStore) SaveScannedRecords(usage []scanner.UsageRecord, limits []scanner.RateLimitRecord, uploadSkipped bool) (usageAdded, limitAdded int, err error) {
	if len(usage) == 0 && len(limits) == 0 {
		return 0, 0, nil
	}
	skipInt := 0
	if uploadSkipped {
		skipInt = 1
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if len(usage) > 0 {
		stmt, prepErr := tx.Prepare(`
			INSERT OR IGNORE INTO local_usage_events(
				session_hash, step_index, created_at, model,
				input_tokens, cache_read_tokens, output_tokens, synced, upload_skipped
			) VALUES(?, ?, ?, ?, ?, ?, ?, 0, ?)
		`)
		if prepErr != nil {
			err = prepErr
			return 0, 0, err
		}
		for _, r := range usage {
			res, execErr := stmt.Exec(
				r.SessionHash, r.StepIndex, r.CreatedAt, r.Model,
				r.InputTokens, r.CacheReadTokens, r.OutputTokens, skipInt,
			)
			if execErr != nil {
				_ = stmt.Close()
				err = execErr
				return 0, 0, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				usageAdded++
			}
		}
		_ = stmt.Close()
	}

	if len(limits) > 0 {
		stmt, prepErr := tx.Prepare(`
			INSERT OR IGNORE INTO local_rate_limit_events(
				session_hash, step_index, created_at, pool, error_category, synced, upload_skipped
			) VALUES(?, ?, ?, ?, ?, 0, ?)
		`)
		if prepErr != nil {
			err = prepErr
			return 0, 0, err
		}
		for _, r := range limits {
			res, execErr := stmt.Exec(
				r.SessionHash, r.StepIndex, r.CreatedAt, r.Pool, r.ErrorCategory, skipInt,
			)
			if execErr != nil {
				_ = stmt.Close()
				err = execErr
				return 0, 0, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				limitAdded++
			}
		}
		_ = stmt.Close()
	}

	if err = tx.Commit(); err != nil {
		return 0, 0, err
	}
	return usageAdded, limitAdded, nil
}

// GetPendingUsage 获取待上报的调用记录批次。
func (s *AgentStore) GetPendingUsage(limit int) ([]LocalUsageRow, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`
		SELECT id, session_hash, step_index, created_at, model, input_tokens, cache_read_tokens, output_tokens
		FROM local_usage_events
		WHERE synced = 0 AND upload_skipped = 0
		ORDER BY id ASC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]LocalUsageRow, 0)
	for rows.Next() {
		var r LocalUsageRow
		if err := rows.Scan(&r.ID, &r.SessionHash, &r.StepIndex, &r.CreatedAt, &r.Model, &r.InputTokens, &r.CacheReadTokens, &r.OutputTokens); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// GetPendingRateLimits 获取待上报的限流事件批次。
func (s *AgentStore) GetPendingRateLimits(limit int) ([]LocalRateLimitRow, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(`
		SELECT id, session_hash, step_index, created_at, pool, error_category
		FROM local_rate_limit_events
		WHERE synced = 0 AND upload_skipped = 0
		ORDER BY id ASC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]LocalRateLimitRow, 0)
	for rows.Next() {
		var r LocalRateLimitRow
		if err := rows.Scan(&r.ID, &r.SessionHash, &r.StepIndex, &r.CreatedAt, &r.Pool, &r.ErrorCategory); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// MarkUsageSynced 将一批调用记录标记为已同步。
func (s *AgentStore) MarkUsageSynced(ids []int64) error {
	return markTableSynced(s.db, "local_usage_events", ids)
}

// MarkRateLimitsSynced 将一批限流事件标记为已同步。
func (s *AgentStore) MarkRateLimitsSynced(ids []int64) error {
	return markTableSynced(s.db, "local_rate_limit_events", ids)
}

func markTableSynced(db *sql.DB, table string, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	q := fmt.Sprintf("UPDATE %s SET synced = 1 WHERE id IN (%s)", table, strings.Join(placeholders, ","))
	_, err := db.Exec(q, args...)
	return err
}

// QueryLocalUsageSince 查询本机缓存中指定时间段内的记录（用于纯本地展示）。
func (s *AgentStore) QueryLocalUsageSince(startUTC, endUTC time.Time) ([]LocalUsageRow, error) {
	rows, err := s.db.Query(`
		SELECT id, session_hash, step_index, created_at, model, input_tokens, cache_read_tokens, output_tokens, synced, upload_skipped
		FROM local_usage_events
		WHERE created_at >= ? AND created_at <= ?
		ORDER BY created_at ASC
	`, startUTC.UTC().Format(time.RFC3339), endUTC.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]LocalUsageRow, 0)
	for rows.Next() {
		var r LocalUsageRow
		var synced, skipped int
		if err := rows.Scan(
			&r.ID, &r.SessionHash, &r.StepIndex, &r.CreatedAt, &r.Model,
			&r.InputTokens, &r.CacheReadTokens, &r.OutputTokens, &synced, &skipped,
		); err != nil {
			return nil, err
		}
		r.Synced = synced == 1
		r.UploadSkipped = skipped == 1
		list = append(list, r)
	}
	return list, rows.Err()
}

// GetSyncStats 统计本机缓存同步状态。
func (s *AgentStore) GetSyncStats() (LocalSyncStats, error) {
	var st LocalSyncStats
	if err := s.db.QueryRow(`
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN synced = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN synced = 0 AND upload_skipped = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN upload_skipped = 1 THEN 1 ELSE 0 END), 0)
		FROM local_usage_events
	`).Scan(&st.TotalUsage, &st.SyncedUsage, &st.PendingUsage, &st.SkippedUsage); err != nil {
		return st, err
	}
	if err := s.db.QueryRow(`
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN synced = 0 AND upload_skipped = 0 THEN 1 ELSE 0 END), 0)
		FROM local_rate_limit_events
	`).Scan(&st.TotalRateLimits, &st.PendingLimits); err != nil {
		return st, err
	}
	return st, nil
}
