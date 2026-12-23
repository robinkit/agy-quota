package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/config"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func TestAgentOfficialQuotaDisabledByDefaultZeroCLICalls(t *testing.T) {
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
	if err := os.WriteFile(
		filepath.Join(cliLogDir, "cli-20261224_010000.log"),
		[]byte("I1224 01:00:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/carpool/join":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool":      map[string]any{"name": "家庭组", "strict_account_match": true},
				"member":       map[string]any{"email": "alice@gmail.com", "name": "Alice", "role": "member"},
				"device_token": "agy_dev_zero_cli_test_token",
			})
		case "/api/agent/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool_name":              "家庭组",
				"member_name":               "Alice",
				"member_email":              "alice@gmail.com",
				"bound_accounts":            []string{"alice@gmail.com"},
				"bound_accounts_configured": true,
				"strict_account_match":      true,
			})
		case "/api/ingest":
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

	// 默认配置（不设置 SyncOfficialQuota -> 默认 false）
	cfg := &config.AgentConfig{
		ServerURL:   ts.URL,
		CarpoolCode: "AGY-2345-6789-ABCD",
		Email:       "alice@gmail.com",
	}
	cfg.Normalize()
	if cfg.SyncOfficialQuota {
		t.Fatalf("SyncOfficialQuota must default to false")
	}

	runnerCalls := 0
	ag := New(cfg, store, Options{
		StatePath:      filepath.Join(tmp, "state.json"),
		DefaultRoots:   []scanner.SourceRoot{{Kind: "agy_cli", Label: "CLI", Path: cliBrain}},
		AppStoragePath: filepath.Join(tmp, "missing-app.json"),
		LogLocation:    time.UTC,
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			runnerCalls++
			return nil, nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	ag.StartBackground(ctx)
	time.Sleep(100 * time.Millisecond)
	cancel()

	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 0 {
		t.Fatalf("default mode must make 0 agy CLI calls, got %d", runnerCalls)
	}
}

func TestAgentSyncOfficialOnceManualCommandAndAntiMixup(t *testing.T) {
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
	logPath := filepath.Join(cliLogDir, "cli-20261224_010000.log")

	var ingested []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/carpool/join":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool":      map[string]any{"name": "家庭组", "strict_account_match": true},
				"member":       map[string]any{"email": "alice@gmail.com", "name": "Alice", "role": "member"},
				"device_token": "agy_dev_sync_official_token",
			})
		case "/api/agent/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool_name":              "家庭组",
				"member_name":               "Alice",
				"member_email":              "alice@gmail.com",
				"bound_accounts":            []string{"alice@gmail.com"},
				"bound_accounts_configured": true,
				"strict_account_match":      true,
			})
		case "/api/ingest":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ingested = append(ingested, body)
			updated := 0
			if oq, ok := body["official_quotas"].([]any); ok {
				updated = len(oq)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                      true,
				"member_name":             "Alice",
				"official_quotas_updated": updated,
			})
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

	// 即使默认 SyncOfficialQuota=false，手动单次命令 SyncOfficialOnce 也应按需执行一次并立即退出
	cfg := &config.AgentConfig{
		ServerURL:   ts.URL,
		CarpoolCode: "AGY-2345-6789-ABCD",
		Email:       "alice@gmail.com",
	}
	cfg.Normalize()

	sampleOut := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.85,"reset_time":"2026-12-30T10:51:49Z"},{"id":"gemini-5h","window":"5h","remaining_fraction":0.90,"reset_time":"2026-12-24T05:00:00Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":1},{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`)
	var logBuf bytes.Buffer
	statePath := filepath.Join(tmp, "state.json")

	ag := New(cfg, store, Options{
		StatePath:      statePath,
		DefaultRoots:   []scanner.SourceRoot{{Kind: "agy_cli", Label: "CLI", Path: cliBrain}},
		AppStoragePath: filepath.Join(tmp, "missing-app.json"),
		LogLocation:    time.UTC,
		Logger:         log.New(&logBuf, "", 0),
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			return sampleOut, nil
		},
	})

	// 1. CLI 登录为私人小号 -> SyncOfficialOnce 必须拒绝上报且不泄露小号邮箱
	if err := os.WriteFile(logPath, []byte("I1224 01:00:00.000000 100 auth.go:1] applyAuthResult: email=alt-private@gmail.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ag.SyncOfficialOnce(context.Background()); err == nil {
		t.Fatalf("expected error on mismatched CLI account")
	}
	if len(ingested) != 0 {
		t.Fatalf("mismatched CLI account must not call /api/ingest")
	}
	if strings.Contains(logBuf.String(), "alt-private@gmail.com") {
		t.Fatalf("log must not leak mismatched email: %s", logBuf.String())
	}

	// 2. 切回绑定邮箱 -> 手动单次命令成功上报 4 个配额桶并更新 state.json
	if err := os.WriteFile(logPath, []byte("I1224 01:05:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ag.SyncOfficialOnce(context.Background())
	if err != nil {
		t.Fatalf("SyncOfficialOnce failed: %v", err)
	}
	if len(res.Records) != 4 || res.ServerUpdated != 4 {
		t.Fatalf("expected 4 records & 4 server updated, got %+v", res)
	}
	if st := ag.StateSnapshot(); st.LastOfficialQuotaStatus != "ok" || st.LastOfficialQuotaBuckets != 4 {
		t.Fatalf("expected state status=ok buckets=4, got %+v", st)
	}
}

func TestAgentOfficialQuotaOptInThrottleAndNewUsageGate(t *testing.T) {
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
	if err := os.WriteFile(logPath, []byte("I1223 16:00:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var ingested []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/carpool/join":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool":      map[string]any{"name": "家庭组", "strict_account_match": true},
				"member":       map[string]any{"email": "alice@gmail.com", "name": "Alice", "role": "member"},
				"device_token": "agy_dev_optin_test_token",
			})
		case "/api/agent/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool_name":              "家庭组",
				"member_name":               "Alice",
				"member_email":              "alice@gmail.com",
				"bound_accounts":            []string{"alice@gmail.com"},
				"bound_accounts_configured": true,
				"strict_account_match":      true,
			})
		case "/api/ingest":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ingested = append(ingested, body)
			updated := 0
			if oq, ok := body["official_quotas"].([]any); ok {
				updated = len(oq)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                      true,
				"member_name":             "Alice",
				"official_quotas_updated": updated,
			})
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

	// 显式开启 SyncOfficialQuota = true
	cfg := &config.AgentConfig{
		ServerURL:         ts.URL,
		CarpoolCode:       "AGY-2345-6789-ABCD",
		Email:             "alice@gmail.com",
		SyncOfficialQuota: true,
	}
	cfg.Normalize()

	sampleOut := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.88,"reset_time":"2026-12-30T10:51:49Z"}]}]}}}`)
	curNow := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	runnerCalls := 0
	var logBuf bytes.Buffer
	statePath := filepath.Join(tmp, "state.json")

	ag := New(cfg, store, Options{
		StatePath:             statePath,
		DefaultRoots:          []scanner.SourceRoot{{Kind: "agy_cli", Label: "CLI", Path: cliBrain}},
		AppStoragePath:        filepath.Join(tmp, "missing-app.json"),
		LogLocation:           time.UTC,
		Logger:                log.New(&logBuf, "", 0),
		OfficialQuotaInterval: 30 * time.Minute,
		NowFunc:               func() time.Time { return curNow },
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			runnerCalls++
			return sampleOut, nil
		},
	})

	// 1. 显式开启后首次同步 -> 允许采集一次
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 1 {
		t.Fatalf("expected 1 initial runner call when opt-in enabled, got %d", runnerCalls)
	}

	// 2. 10 分钟后（<30m）即使有新用量也应节流跳过
	curNow = curNow.Add(10 * time.Minute)
	ag.mu.Lock()
	ag.officialHasNewUsage = true
	ag.mu.Unlock()
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 1 {
		t.Fatalf("expected throttle within 30m, got calls=%d", runnerCalls)
	}

	// 3. 超过 30 分钟但没有任何新增本地用量 -> 不空转轮询
	curNow = curNow.Add(35 * time.Minute)
	ag.mu.Lock()
	ag.officialHasNewUsage = false
	ag.mu.Unlock()
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 1 {
		t.Fatalf("expected no idle polling without new local usage, got calls=%d", runnerCalls)
	}

	// 4. 有新增本地用量且已超过 30 分钟 -> 触发新一轮低频同步
	ag.mu.Lock()
	ag.officialHasNewUsage = true
	ag.mu.Unlock()
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 2 {
		t.Fatalf("expected 2nd runner call when new usage exists after 30m, got calls=%d", runnerCalls)
	}
}

func TestAgentStartBackgroundOptInAsyncOfficialQuota(t *testing.T) {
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
	if err := os.WriteFile(
		filepath.Join(cliLogDir, "cli-20261224_010000.log"),
		[]byte("I1224 01:00:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotOfficialCount int
	doneCh := make(chan struct{}, 1)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/carpool/join":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool":      map[string]any{"name": "家庭组", "strict_account_match": true},
				"member":       map[string]any{"email": "alice@gmail.com", "name": "Alice", "role": "member"},
				"device_token": "agy_dev_async_test_token",
			})
		case "/api/agent/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"carpool_name":              "家庭组",
				"member_name":               "Alice",
				"member_email":              "alice@gmail.com",
				"bound_accounts":            []string{"alice@gmail.com"},
				"bound_accounts_configured": true,
				"strict_account_match":      true,
			})
		case "/api/ingest":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			n := 0
			if oq, ok := body["official_quotas"].([]any); ok && len(oq) > 0 {
				n = len(oq)
				mu.Lock()
				gotOfficialCount = n
				mu.Unlock()
				select {
				case doneCh <- struct{}{}:
				default:
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                      true,
				"member_name":             "Alice",
				"official_quotas_updated": n,
			})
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
		ServerURL:         ts.URL,
		CarpoolCode:       "AGY-2345-6789-ABCD",
		Email:             "alice@gmail.com",
		SyncIntervalSec:   15,
		SyncOfficialQuota: true,
	}
	cfg.Normalize()

	sampleOut := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.88,"reset_time":"2026-12-30T10:51:49Z"},{"id":"gemini-5h","window":"5h","remaining_fraction":0.95,"reset_time":"2026-12-24T05:00:00Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":1},{"id":"3p-5h","window":"5h","remaining_fraction":1}]}]}}}`)
	var logBuf bytes.Buffer
	statePath := filepath.Join(tmp, "state.json")

	ag := New(cfg, store, Options{
		StatePath:             statePath,
		DefaultRoots:          []scanner.SourceRoot{{Kind: "agy_cli", Label: "CLI", Path: cliBrain}},
		AppStoragePath:        filepath.Join(tmp, "missing-app.json"),
		LogLocation:           time.UTC,
		Logger:                log.New(&logBuf, "", 0),
		OfficialQuotaInterval: 30 * time.Minute,
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			select {
			case <-time.After(100 * time.Millisecond):
				return sampleOut, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ag.StartBackground(ctx)

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for async official quota upload; logs:\n%s", logBuf.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := ag.StateSnapshot(); st.LastOfficialQuotaStatus == "ok" && st.LastOfficialQuotaBuckets == 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()

	mu.Lock()
	got := gotOfficialCount
	mu.Unlock()
	if got != 4 {
		t.Fatalf("expected 4 official buckets uploaded asynchronously, got %d", got)
	}

	stLoaded, err := config.LoadAgentState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	report := InspectStatus(config.ResolveConfigResult{Path: filepath.Join(tmp, "agy-quota.json"), Exists: true}, cfg, stLoaded, store, Options{
		StatePath:      statePath,
		DefaultRoots:   []scanner.SourceRoot{{Kind: "agy_cli", Label: "CLI", Path: cliBrain}},
		AppStoragePath: filepath.Join(tmp, "missing-app.json"),
	})
	if !report.SyncOfficialQuotaEnabled || report.LastOfficialQuotaStatus != "ok" || report.LastOfficialQuotaBuckets != 4 {
		t.Fatalf("expected InspectStatus to expose enabled ok 4 buckets, got %+v", report)
	}
}
