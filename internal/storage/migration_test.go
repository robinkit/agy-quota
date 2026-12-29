package storage

import (
	"database/sql"
	"errors"
	"github.com/agy-quota/agy-quota/internal/pricing"
	"path/filepath"
	"testing"
)

// 固定旧版建表语句，避免调用新迁移创建测试前置数据。
const legacySchema062 = `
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

func TestUpgrade062InPlace(t *testing.T) {
	t.Setenv("AGY_QUOTA_CODE_SECRET", "")
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(legacySchema062 + `
 INSERT INTO carpools(id,name,code_hash,code_hint,created_at,updated_at) VALUES(1,'旧车队','hash','hint','a','b');
 INSERT INTO members(id,carpool_id,name,device_token_hash,device_token_prefix,created_at) VALUES(2,1,'旧成员','hash','prefix','a');
 INSERT INTO member_tokens(member_id,carpool_id,token_hash,token_prefix,created_at)VALUES(2,1,'hash','prefix','a');
 INSERT INTO model_pricing(carpool_id,model_pattern,pool,input_price,cache_read_price,output_price,updated_at)VALUES(1,'legacy','gemini',7,2,9,'a');
 INSERT INTO pool_settings(carpool_id,pool,cap_5h_usd,cap_7d_usd,updated_at)VALUES(1,'gemini',80,240,'a');
 INSERT INTO carpool_quota_snapshots VALUES(1,'gemini-weekly',0.63,'','2026-12-20T00:00:00Z','cli',2,'a');
 CREATE TABLE official_quota_snapshots AS SELECT * FROM carpool_quota_snapshots WHERE 0;
 CREATE UNIQUE INDEX legacy_official_key ON official_quota_snapshots(carpool_id,bucket_id);
 INSERT INTO official_quota_snapshots VALUES(1,'3p-5h',0.42,'','2026-12-20T00:00:00Z','manual',2,'a');`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	var code string
	for i := 0; i < 2; i++ {
		s, err := OpenServerStore(path)
		if err != nil {
			t.Fatal(err)
		}
		m, err := s.GetMemberByIDInCarpool(1, 2)
		if err != nil || m == nil || m.Name != "旧成员" || m.ShareGeminiPct != -1 || !m.TGNotifyDigest {
			t.Fatalf("成员迁移: %+v %v", m, err)
		}
		devs, err := s.ListMemberDevices(1, 2)
		if err != nil || len(devs) != 1 || devs[0].ClientType != "go" {
			t.Fatal(devs, err)
		}
		ps, err := s.GetPoolSetting(1, "gemini")
		if err != nil || ps == nil || ps.Cap7dUSD != 240 || ps.Cap30dUSD != 0 {
			t.Fatal(ps, err)
		}
		prices, err := s.ListPricing(1)
		if err != nil || pricing.NewCatalog(prices).Resolve("legacy-model").InputPrice != 7 {
			t.Fatal(prices, err)
		}
		snaps, err := s.ListOfficialQuotaSnapshots(1)
		if err != nil || len(snaps) != 2 || snaps["gemini-weekly"].RemainingFraction != 0.63 || snaps["3p-5h"].RemainingFraction != 0.42 || snaps["3p-5h"].PrevRemainingFraction != -1 {
			t.Fatal(snaps, err)
		}
		if i == 0 {
			if _, _, err := s.RevealCarpoolCode(1); !errors.Is(err, ErrCarpoolCodeUnavailable) {
				t.Fatal(err)
			}
			_, code, err = s.RotateCarpoolCode(1)
			if err != nil {
				t.Fatal(err)
			}
		} else if got, _, err := s.RevealCarpoolCode(1); err != nil || got != code {
			t.Fatal("轮换后重开无法回显", err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
