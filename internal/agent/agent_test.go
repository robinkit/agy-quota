package agent

import (
	"bytes"
	"encoding/json"
	"io"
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
	"github.com/agy-quota/agy-quota/internal/server"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func TestAgentOneClickCarpoolJoinScanSyncAndPauseIsolation(t *testing.T) {
	srvStore, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()
	boot, err := srvStore.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.New(srvStore))
	defer ts.Close()

	// 准备模拟 AGY 目录与日志
	brainRoot := filepath.Join(t.TempDir(), "brain")
	logDir := filepath.Join(brainRoot, "conv-001", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logDir, "transcript.jsonl")
	nowISO := time.Now().UTC().Format(time.RFC3339)
	line1 := `{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + nowISO + `","model":"gemini-4-neon-high","input_tokens":10000,"cache_read_tokens":20000,"output_tokens":500}` + "\n"
	if err := os.WriteFile(logFile, []byte(line1), 0o644); err != nil {
		t.Fatal(err)
	}

	agentStore, err := storage.OpenAgentStore(filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agentStore.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.DefaultAgentConfig()

	ag := New(cfg, agentStore, Options{
		ConfigPath: cfgPath,
		DefaultRoots: []scanner.SourceRoot{
			{Kind: "agy_desktop", Label: "测试桌面端", Path: brainRoot},
		},
	})

	// 1. 通过本地 HTTP 接口 POST /api/local/join 一键拼车码上车
	joinBody, _ := json.Marshal(map[string]any{
		"server_url":   ts.URL,
		"carpool_code": boot.DefaultCarpoolCode,
		"name":         "老王",
	})
	rec := httptest.NewRecorder()
	ag.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/local/join", bytes.NewReader(joinBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/local/join want 201, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. 验证本地 config.json 存有 agy_dev_ 设备 Token，且绝不存拼车码明文！
	cfgRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgRaw), "agy_dev_") {
		t.Fatalf("expected agy_dev_ token persisted in config.json, got: %s", string(cfgRaw))
	}
	if strings.Contains(string(cfgRaw), boot.DefaultCarpoolCode) {
		t.Fatalf("carpool code MUST NEVER be persisted in plaintext in local config.json!")
	}

	// 3. 验证服务端已自动收到首次扫描并同步的 1 条记录
	ev1, err := srvStore.QueryUsageEventsSince(boot.DefaultCarpool.ID, time.Now().UTC().Add(-1*time.Hour), time.Now().UTC().Add(1*time.Hour))
	if err != nil || len(ev1) != 1 {
		t.Fatalf("server want 1 usage event after join+sync, got %d err=%v", len(ev1), err)
	}

	// 4. 重复用同名上车应透传 409 Conflict
	recDup := httptest.NewRecorder()
	ag.ServeHTTP(recDup, httptest.NewRequest(http.MethodPost, "/api/local/join", bytes.NewReader(joinBody)))
	if recDup.Code != http.StatusConflict {
		t.Fatalf("duplicate join via agent want 409, got %d", recDup.Code)
	}

	// 5. 切换至暂停上报（个人号模式），追加新记录并扫描 -> 恢复上报后该记录绝不上传
	ag.mu.Lock()
	ag.cfg.Paused = true
	ag.mu.Unlock()

	f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line2 := `{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"` + nowISO + `","model":"claude-opus-5-5-medium","input_tokens":50000,"cache_read_tokens":0,"output_tokens":5000}` + "\n"
	_, _ = f.WriteString(line2)
	_ = f.Close()

	sum2, err := ag.ScanOnce()
	if err != nil || sum2.UsageAdded != 1 {
		t.Fatalf("paused ScanOnce want 1 local record, got %+v err=%v", sum2, err)
	}

	ag.mu.Lock()
	ag.cfg.Paused = false
	ag.mu.Unlock()
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("resumed SyncOnce failed: %v", err)
	}
	ev2, err := srvStore.QueryUsageEventsSince(boot.DefaultCarpool.ID, time.Now().UTC().Add(-1*time.Hour), time.Now().UTC().Add(1*time.Hour))
	if err != nil || len(ev2) != 1 {
		t.Fatalf("paused personal-account record leaked to team server! want 1, got %d", len(ev2))
	}
}

func TestAgentAccountFilterSyncPrivacyAndReevaluation(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	srvStore, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()
	boot, err := srvStore.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	cpID := boot.DefaultCarpool.ID
	srvHandler := server.New(srvStore)

	var wireMu sync.Mutex
	var capturedIngestBodies []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ingest" {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			wireMu.Lock()
			capturedIngestBodies = append(capturedIngestBodies, string(raw))
			wireMu.Unlock()
		}
		srvHandler.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	// 构造含多账号切换 + 孤儿记录的本地 Orca 会话目录
	baseDir := t.TempDir()
	orcaRoot := filepath.Join(baseDir, "agy-sessions")
	sessDir := filepath.Join(orcaRoot, "sess-mixed")
	logDir := filepath.Join(sessDir, "log")
	convDir := filepath.Join(sessDir, "brain", "conv-mix", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatal(err)
	}

	nowLocal := time.Now().In(loc)
	tOrphan := nowLocal.Add(-3 * time.Hour)
	tPersonalLogin := nowLocal.Add(-2 * time.Hour)
	tPersonalUse := nowLocal.Add(-110 * time.Minute)
	tTeamLogin := nowLocal.Add(-1 * time.Hour)
	tTeamUse := nowLocal.Add(-30 * time.Minute)

	fmtGlog := func(tm time.Time) string {
		return tm.Format("0102 15:04:05.000000")
	}
	authLogContent := strings.Join([]string{
		"I" + fmtGlog(tPersonalLogin) + "      10 server_oauth.go:385] applyAuthResult: email=secret_personal@gmail.com, authMethod=consumer, quotaProject=",
		"I" + fmtGlog(tTeamLogin) + "      10 server_oauth.go:385] applyAuthResult: email=team_ultra@example.com, authMethod=consumer, quotaProject=",
	}, "\n") + "\n"
	authLogName := "acp-server-" + nowLocal.Format("20060102_150405") + "-9999.log"
	if err := os.WriteFile(filepath.Join(logDir, authLogName), []byte(authLogContent), 0o644); err != nil {
		t.Fatal(err)
	}

	transcriptLines := []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + tOrphan.UTC().Format(time.RFC3339) + `","model":"gemini-4-neon-high","input_tokens":1000,"output_tokens":100}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"` + tPersonalUse.UTC().Format(time.RFC3339) + `","model":"claude-opus-5-5-medium","input_tokens":9000,"output_tokens":900}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"` + tTeamUse.UTC().Format(time.RFC3339) + `","model":"gemini-4-carbon-high","input_tokens":5000,"output_tokens":500}`,
	}
	if err := os.WriteFile(filepath.Join(convDir, "transcript.jsonl"), []byte(strings.Join(transcriptLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	appStorage := filepath.Join(baseDir, "app_storage.json")
	if err := os.WriteFile(appStorage, []byte(`{"agy.onboarding.lastLoginUsername":"secret_personal@gmail.com"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tDeskSwitch := nowLocal.Add(-5 * time.Minute)
	_ = os.Chtimes(appStorage, tDeskSwitch, tDeskSwitch)

	agentStore, err := storage.OpenAgentStore(filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agentStore.Close()

	// 先在服务端绑定车队拼车邮箱（严格模式）
	if _, err := srvStore.SaveCarpoolAccountFilter(cpID, "team_ultra@example.com", true); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultAgentConfig()
	ag := New(cfg, agentStore, Options{
		ConfigPath:     filepath.Join(t.TempDir(), "config.json"),
		AppStoragePath: appStorage,
		LogLocation:    loc,
		DefaultRoots: []scanner.SourceRoot{
			{Kind: "orca_sessions", Label: "Orca", Path: orcaRoot},
		},
	})

	// 通过拼车码一键上车 -> 自动拉取车队绑定邮箱规则 -> 仅上传 step 3（team_ultra）！
	if _, _, err := ag.JoinCarpool(proxy.URL, boot.DefaultCarpoolCode, "测试队友"); err != nil {
		t.Fatalf("JoinCarpool failed: %v", err)
	}

	evStrict, err := srvStore.QueryUsageEventsSince(cpID, nowLocal.UTC().Add(-24*time.Hour), nowLocal.UTC().Add(1*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evStrict) != 1 || evStrict[0].StepIndex != 3 || evStrict[0].Model != "gemini-4-carbon-high" {
		t.Fatalf("strict mode should upload ONLY step 3 (team_ultra), got %+v", evStrict)
	}

	// 严格隐私校验：上报请求体绝不含非目标私人邮箱或 account_email 字段
	wireMu.Lock()
	allWire := strings.Join(capturedIngestBodies, "\n")
	wireMu.Unlock()
	for _, forbidden := range []string{"secret_personal@gmail.com", "se***@gmail.com", "account_email"} {
		if strings.Contains(allWire, forbidden) {
			t.Fatalf("privacy leak! found %q in ingest payload: %s", forbidden, allWire)
		}
	}

	members, _ := srvStore.ListMembersByCarpool(cpID)
	if members[0].AccountMatchStatus != "mismatched" || members[0].DetectedAccountMask != "" || members[0].FilteredCount != 2 {
		t.Fatalf("unexpected member account status: %+v", members[0])
	}

	// 验证本地状态接口 account_scope=bound vs all 及 CSP 头
	recBound := httptest.NewRecorder()
	ag.ServeHTTP(recBound, httptest.NewRequest(http.MethodGet, "/api/local/status?window=7d&account_scope=bound", nil))
	if recBound.Header().Get("Content-Security-Policy") != agentStrictCSPHeader {
		t.Fatalf("expected strict CSP header on agent UI")
	}
	var stBound struct {
		LocalSummary struct {
			EventCount int `json:"event_count"`
		} `json:"local_summary"`
		AccountStatus struct {
			DetectedAccount    string `json:"detected_account"`
			CurrentMatchStatus string `json:"current_match_status"`
			IncludedUsage      int    `json:"included_usage"`
			FilteredUsage      int    `json:"filtered_usage"`
		} `json:"account_status"`
	}
	_ = json.NewDecoder(recBound.Body).Decode(&stBound)
	if stBound.LocalSummary.EventCount != 1 || stBound.AccountStatus.IncludedUsage != 1 || stBound.AccountStatus.FilteredUsage != 2 || stBound.AccountStatus.CurrentMatchStatus != "mismatched" {
		t.Fatalf("unexpected bound status response: %+v", stBound)
	}

	recAll := httptest.NewRecorder()
	ag.ServeHTTP(recAll, httptest.NewRequest(http.MethodGet, "/api/local/status?window=7d&account_scope=all", nil))
	var stAll struct {
		LocalSummary struct {
			EventCount int `json:"event_count"`
		} `json:"local_summary"`
	}
	_ = json.NewDecoder(recAll.Body).Decode(&stAll)
	if stAll.LocalSummary.EventCount != 3 {
		t.Fatalf("account_scope=all want 3 events, got %d", stAll.LocalSummary.EventCount)
	}

	// 车队切换为宽松模式（strict=false），再次 SyncOnce：孤儿 step 1 放行，但 secret_personal step 2 仍被拦截！
	if _, err := srvStore.SaveCarpoolAccountFilter(cpID, "team_ultra@example.com", false); err != nil {
		t.Fatal(err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("loose SyncOnce failed: %v", err)
	}
	evLoose, _ := srvStore.QueryUsageEventsSince(cpID, nowLocal.UTC().Add(-24*time.Hour), nowLocal.UTC().Add(1*time.Hour))
	if len(evLoose) != 2 {
		t.Fatalf("loose mode want 2 uploaded events (step 1 orphan + step 3 team), got %d: %+v", len(evLoose), evLoose)
	}
	for _, ev := range evLoose {
		if ev.StepIndex == 2 {
			t.Fatalf("personal account record step 2 MUST NEVER be uploaded even in loose mode!")
		}
	}
}
