package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/config"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func TestAgentOfficialQuotaAntiAccountMixupAndThrottle(t *testing.T) {
	tmp := t.TempDir()
	cliRoot := filepath.Join(tmp, "antigravity-cli")
	cliBrain := filepath.Join(cliRoot, "brain")
	cliLogDir := filepath.Join(cliRoot, "log")
	if err := os.MkdirAll(cliBrain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cliLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(cliLogDir, "cli-20261223_160000.log")

	var ingested []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/carpool/join":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool":      map[string]any{"name": "家庭组", "strict_account_match": true},
				"member":       map[string]any{"email": "alice@gmail.com", "name": "Alice", "role": "member"},
				"device_token": "agy_dev_go_agent_test_token",
				"reclaimed":    false,
			})
		case "/api/agent/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool_name":              "家庭组",
				"member_name":               "Alice",
				"member_email":              "alice@gmail.com",
				"bound_accounts":            []string{"alice@gmail.com"},
				"bound_accounts_configured": true,
				"strict_account_match":      true,
				"updated_at":                "2026-12-23T16:00:00Z",
			})
		case "/api/ingest":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ingested = append(ingested, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "member_name": "Alice"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	store, err := storage.OpenAgentStore(filepath.Join(tmp, "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := &config.AgentConfig{
		ServerURL:   ts.URL,
		CarpoolCode: "AGY-2345-6789-ABCD",
		Email:       "alice@gmail.com",
	}
	cfg.Normalize()

	sampleOut := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.88,"reset_time":"2026-12-30T10:51:49Z"}]}]}}}`)
	curNow := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	runnerCalls := 0

	ag := New(cfg, store, Options{
		StatePath:             filepath.Join(tmp, "state.json"),
		DefaultRoots:          []scanner.SourceRoot{{Kind: "agy_cli", Label: "CLI", Path: cliBrain}},
		AppStoragePath:        filepath.Join(tmp, "missing-app.json"),
		LogLocation:           time.UTC,
		OfficialQuotaInterval: 5 * time.Minute,
		NowFunc:               func() time.Time { return curNow },
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			runnerCalls++
			return sampleOut, nil
		},
	})

	// 1. CLI 登录为私人小号 -> 严禁上报 official_quotas
	if err := os.WriteFile(logPath, []byte("I1223 15:59:00.000000 100 auth.go:1] applyAuthResult: email=personal-alt@gmail.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 0 {
		t.Fatalf("mismatched CLI account should skip runner, got calls=%d", runnerCalls)
	}
	if _, has := ingested[0]["official_quotas"]; has {
		t.Fatalf("mismatched CLI account must not upload official_quotas")
	}

	// 2. 6 分钟后切回绑定邮箱 -> 正常采集并随 /api/ingest 上报
	curNow = curNow.Add(6 * time.Minute)
	if err := os.WriteFile(logPath, []byte("I1223 16:05:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 1 {
		t.Fatalf("expected runner to execute once for matched CLI account, got %d", runnerCalls)
	}
	quotas, ok := ingested[1]["official_quotas"].([]any)
	if !ok || len(quotas) != 1 {
		t.Fatalf("expected 1 official quota uploaded, got %#v", ingested[1]["official_quotas"])
	}

	// 3. 5 分钟内再次同步 -> 节流跳过
	curNow = curNow.Add(2 * time.Minute)
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 1 {
		t.Fatalf("expected throttled runner calls=1, got %d", runnerCalls)
	}
	if _, has := ingested[2]["official_quotas"]; has {
		t.Fatalf("throttled sync must not re-upload official_quotas")
	}
}
