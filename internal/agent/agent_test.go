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

func TestAgentScanSyncAndPauseIsolation(t *testing.T) {
	// 启动测试服务端
	srvStore, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()
	adminToken, err := srvStore.EnsureBootstrap("")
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

	// 启动采集器
	agentStore, err := storage.OpenAgentStore(filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agentStore.Close()

	cfg := config.DefaultAgentConfig()
	cfg.ServerURL = ts.URL
	cfg.Token = adminToken

	ag := New(cfg, agentStore, Options{
		ConfigPath: filepath.Join(t.TempDir(), "config.json"),
		DefaultRoots: []scanner.SourceRoot{
			{Kind: "agy_desktop", Label: "测试桌面端", Path: brainRoot},
		},
	})

	sum, err := ag.ScanOnce()
	if err != nil || sum.UsageAdded != 1 {
		t.Fatalf("ScanOnce want 1 usage added, got %+v err=%v", sum, err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}

	// 校验服务端已收到 1 条记录。
	ev1, err := srvStore.QueryUsageEventsSince(time.Now().UTC().Add(-1*time.Hour), time.Now().UTC().Add(1*time.Hour))
	if err != nil || len(ev1) != 1 {
		t.Fatalf("server want 1 usage event, got %d err=%v", len(ev1), err)
	}

	// 切换至暂停上报（个人号模式），追加新记录并扫描。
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

	// 恢复上报后同步，暂停期间记录仍不应上传到拼车服务端！
	ag.mu.Lock()
	ag.cfg.Paused = false
	ag.mu.Unlock()
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("resumed SyncOnce failed: %v", err)
	}
	ev2, err := srvStore.QueryUsageEventsSince(time.Now().UTC().Add(-1*time.Hour), time.Now().UTC().Add(1*time.Hour))
	if err != nil || len(ev2) != 1 {
		t.Fatalf("paused personal-account record leaked to team server! want 1, got %d", len(ev2))
	}
}

func TestAgentAccountFilterSyncPrivacyAndReevaluation(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	// 1. 启动真实服务端 + 请求体抓包代理，严防任何非目标私人邮箱泄露到服务端！
	srvStore, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()
	adminToken, err := srvStore.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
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

	// 2. 构造含多账号切换 + 孤儿记录的本地 Orca 会话目录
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
		"I" + fmtGlog(tTeamLogin) + "      10 server_oauth.go:385] applyAuthResult: email=team_ultra@koraalab.com, authMethod=consumer, quotaProject=",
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

	// 桌面端当前登录为非目标私人号（测试即使当前在用个人号，也绝不泄露个人邮箱到服务端）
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

	cfg := config.DefaultAgentConfig()
	cfg.ServerURL = proxy.URL
	cfg.Token = adminToken

	ag := New(cfg, agentStore, Options{
		ConfigPath:     filepath.Join(t.TempDir(), "config.json"),
		AppStoragePath: appStorage,
		LogLocation:    loc,
		DefaultRoots: []scanner.SourceRoot{
			{Kind: "orca_sessions", Label: "Orca", Path: orcaRoot},
		},
	})

	// 3. 模拟“先本地扫描入库（尚未拉取绑定配置）-> 服务端随后配置绑定账号 -> 客户端触发 SyncOnce”
	sum, err := ag.ScanOnce()
	if err != nil || sum.UsageAdded != 3 {
		t.Fatalf("ScanOnce want 3 usage records, got %+v err=%v", sum, err)
	}

	// 服务端配置仅统计 team_ultra@koraalab.com（严格模式）
	if _, err := srvStore.SaveAccountFilterSettings("team_ultra@koraalab.com", true); err != nil {
		t.Fatal(err)
	}

	// 客户端执行 SyncOnce：应先拉取最新规则重评本地待同步队列，仅上传 step 3（team_ultra）！
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}

	evStrict, err := srvStore.QueryUsageEventsSince(nowLocal.UTC().Add(-24*time.Hour), nowLocal.UTC().Add(1*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evStrict) != 1 || evStrict[0].StepIndex != 3 || evStrict[0].Model != "gemini-4-carbon-high" {
		t.Fatalf("strict mode should upload ONLY step 3 (team_ultra), got %+v", evStrict)
	}

	// 严格隐私校验：所有上传给服务端的 HTTP 请求体中绝不允许出现私人邮箱或 account_email 字段！
	wireMu.Lock()
	allWire := strings.Join(capturedIngestBodies, "\n")
	wireMu.Unlock()
	for _, forbidden := range []string{"secret_personal@gmail.com", "se***@gmail.com", "account_email"} {
		if strings.Contains(allWire, forbidden) {
			t.Fatalf("privacy leak! found %q in ingest payload: %s", forbidden, allWire)
		}
	}

	// 验证服务端成员状态记录为 mismatched（因为当前桌面端处于 secret_personal）且 filtered_count == 2
	members, _ := srvStore.ListMembers()
	if members[0].AccountMatchStatus != "mismatched" || members[0].AccountMasked != "" || members[0].FilteredCount != 2 {
		t.Fatalf("unexpected member account status: %+v", members[0])
	}

	// 4. 验证本地状态接口 account_scope=bound vs account_scope=all
	reqBound := httptest.NewRequest(http.MethodGet, "/api/local/status?window=7d&account_scope=bound", nil)
	recBound := httptest.NewRecorder()
	ag.ServeHTTP(recBound, reqBound)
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

	reqAll := httptest.NewRequest(http.MethodGet, "/api/local/status?window=7d&account_scope=all", nil)
	recAll := httptest.NewRecorder()
	ag.ServeHTTP(recAll, reqAll)
	var stAll struct {
		LocalSummary struct {
			EventCount int `json:"event_count"`
		} `json:"local_summary"`
	}
	_ = json.NewDecoder(recAll.Body).Decode(&stAll)
	if stAll.LocalSummary.EventCount != 3 {
		t.Fatalf("account_scope=all want 3 events, got %d", stAll.LocalSummary.EventCount)
	}

	// 5. 服务端切换为宽松模式（strict=false），再次 SyncOnce：孤儿 step 1 应被放行上传，但 secret_personal step 2 仍被严格拦截！
	if _, err := srvStore.SaveAccountFilterSettings("team_ultra@koraalab.com", false); err != nil {
		t.Fatal(err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("loose SyncOnce failed: %v", err)
	}
	evLoose, _ := srvStore.QueryUsageEventsSince(nowLocal.UTC().Add(-24*time.Hour), nowLocal.UTC().Add(1*time.Hour))
	if len(evLoose) != 2 {
		t.Fatalf("loose mode want 2 uploaded events (step 1 orphan + step 3 team), got %d: %+v", len(evLoose), evLoose)
	}
	for _, ev := range evLoose {
		if ev.StepIndex == 2 {
			t.Fatalf("personal account record step 2 MUST NEVER be uploaded even in loose mode!")
		}
	}
}
