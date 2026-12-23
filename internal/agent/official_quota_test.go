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

	cfg := &config.AgentConfig{
		ServerURL:   ts.URL,
		CarpoolCode: "AGY-2345-6789-ABCD",
		Email:       "alice@gmail.com",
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
		OfficialQuotaInterval: 5 * time.Minute,
		NowFunc:               func() time.Time { return curNow },
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			runnerCalls++
			return sampleOut, nil
		},
	})

	// 1. CLI 登录为私人小号 -> 严禁上报 official_quotas，且日志记录跳过原因但不泄露邮箱明文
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
	if !strings.Contains(logBuf.String(), "官方共享池配额未上报（skipped_account_mismatch）") {
		t.Fatalf("expected skip log in agent.log, got: %s", logBuf.String())
	}
	if strings.Contains(logBuf.String(), "personal-alt@gmail.com") {
		t.Fatalf("official quota log must not leak mismatched personal email: %s", logBuf.String())
	}
	if st := ag.StateSnapshot(); st.LastOfficialQuotaStatus != "skipped_account_mismatch" {
		t.Fatalf("expected state status=skipped_account_mismatch, got %+v", st)
	}

	// 2. 6 分钟后切回绑定邮箱 -> 正常采集并随 /api/ingest 上报，日志与 state.json 均记录成功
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
	if !strings.Contains(logBuf.String(), "官方共享池配额同步成功：已上报 1 个配额桶") {
		t.Fatalf("expected success log in agent.log, got: %s", logBuf.String())
	}
	st := ag.StateSnapshot()
	if st.LastOfficialQuotaStatus != "ok" || st.LastOfficialQuotaBuckets != 1 {
		t.Fatalf("expected ok state with 1 bucket, got %+v", st)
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

func TestAgentStartBackgroundAsyncOfficialQuotaDoesNotBlockSync(t *testing.T) {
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
		ServerURL:       ts.URL,
		CarpoolCode:     "AGY-2345-6789-ABCD",
		Email:           "alice@gmail.com",
		SyncIntervalSec: 15,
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
		OfficialQuotaInterval: 5 * time.Minute,
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			// 模拟耗时命令，验证异步协程采集完成后立即触发上传
			select {
			case <-time.After(120 * time.Millisecond):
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

	// 等待客户端处理完 /api/ingest 响应并落盘 state.json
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
	if report.LastOfficialQuotaStatus != "ok" || report.LastOfficialQuotaBuckets != 4 {
		t.Fatalf("expected InspectStatus to expose ok 4 buckets, got %+v", report)
	}
}
