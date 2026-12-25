package agent

import (
	"bytes"
	"context"
	"io"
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
	"github.com/agy-quota/agy-quota/internal/server"
	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/web"
)

func TestAgentThreeParamAutoJoinStateSeparationAndPauseIsolation(t *testing.T) {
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

	// 准备模拟 AGY 目录与日志（模拟桌面端已登录 laowang@gmail.com）
	baseDir := t.TempDir()
	brainRoot := filepath.Join(baseDir, "brain")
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
	appStorage := filepath.Join(baseDir, "app_storage.json")
	if err := os.WriteFile(appStorage, []byte(`{"agy.onboarding.lastLoginUsername":"laowang@gmail.com"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	agentStore, err := storage.OpenAgentStore(filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agentStore.Close()

	cfgPath := filepath.Join(t.TempDir(), "agy-quota.json")
	statePath := filepath.Join(t.TempDir(), "state.json")

	// 模拟用户手工编写的 3 参数配置文件（使用裸 host:port 验证容错归一化，同时检验文件内容绝对不被修改）
	bareHost := strings.TrimPrefix(ts.URL, "http://")
	userConfigContent := "{\n  \"server_url\": \"" + bareHost + "/\",\n  \"carpool_code\": \" " + strings.ToLower(boot.DefaultCarpoolCode) + " \",\n  \"email\": \"LaoWang@Gmail.com\"\n}\n"
	if err := os.WriteFile(cfgPath, []byte(userConfigContent), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadAgentConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	ag := New(cfg, agentStore, Options{
		ConfigPath:     cfgPath,
		StatePath:      statePath,
		AppStoragePath: appStorage,
		Logger:         log.New(&logBuf, "", 0),
		DefaultRoots: []scanner.SourceRoot{
			{Kind: "agy_desktop", Label: "测试桌面端", Path: brainRoot},
		},
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			return nil, scanner.ErrAgyNotFound
		},
	})

	// 1. 首次扫描与同步：自动调用 /api/carpool/join 换取 device_token，仅写入 state.json
	if _, err := ag.ScanOnce(); err != nil {
		t.Fatalf("ScanOnce failed: %v", err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("SyncOnce failed: %v", err)
	}

	// 2. 验证用户的 3 参数配置文件原样不被污染（字节级完全一致！）
	cfgAfter, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(cfgAfter) != userConfigContent {
		t.Fatalf("user 3-param config file was polluted!\nwant:\n%s\ngot:\n%s", userConfigContent, string(cfgAfter))
	}

	// 3. 验证内部 state.json 存有 agy_dev_ 设备 Token 与绑定指纹，且绝不存拼车码明文！
	stateRaw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("expected state.json to be created: %v", err)
	}
	if !strings.Contains(string(stateRaw), "agy_dev_") || !strings.Contains(string(stateRaw), "laowang@gmail.com") {
		t.Fatalf("expected device_token and email in state.json, got: %s", string(stateRaw))
	}
	if strings.Contains(string(stateRaw), boot.DefaultCarpoolCode) {
		t.Fatalf("carpool code MUST NEVER be persisted in plaintext in state.json!")
	}

	// 4. 验证服务端已收到 1 条记录
	ev1, err := srvStore.QueryUsageEventsSince(boot.DefaultCarpool.ID, time.Now().UTC().Add(-1*time.Hour), time.Now().UTC().Add(1*time.Hour))
	if err != nil || len(ev1) != 1 {
		t.Fatalf("server want 1 usage event after auto join+sync, got %d err=%v", len(ev1), err)
	}

	// 5. 第二台设备（独立 state.json）用相同 3 参数上车，签发独立新设备 Token，原 Token 仍有效
	firstToken := ag.StateSnapshot().DeviceToken
	res2, status2, err := ag.JoinCarpool(ts.URL, boot.DefaultCarpoolCode, "laowang@gmail.com", "")
	if err != nil || status2 != http.StatusOK || res2 == nil {
		t.Fatalf("same-email multi-device join want 200, got status=%d err=%v", status2, err)
	}
	secondToken := ag.StateSnapshot().DeviceToken
	if secondToken == "" || secondToken == firstToken {
		t.Fatalf("second device join should receive a distinct new device token")
	}
	if m1, _, err := srvStore.GetMemberByDeviceToken(firstToken); err != nil || m1 == nil || m1.Email != "laowang@gmail.com" {
		t.Fatalf("first device token must remain valid after second device join: m=%+v err=%v", m1, err)
	}
	if m2, _, err := srvStore.GetMemberByDeviceToken(secondToken); err != nil || m2 == nil || m2.Email != "laowang@gmail.com" {
		t.Fatalf("second device token must be valid: m=%+v err=%v", m2, err)
	}

	// 6. 暂停上报（个人号模式）期间的记录，恢复上报后绝不泄露上传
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

func TestAgentHotReloadEmailChangeRebindsAndProtectsPrivacy(t *testing.T) {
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

	// 构造含 3 个账号切换 + 1 条孤儿记录的本地 Orca 会话目录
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
	tOrphan := nowLocal.Add(-4 * time.Hour)
	tPersonalLogin := nowLocal.Add(-3 * time.Hour)
	tPersonalUse := nowLocal.Add(-170 * time.Minute)
	tAliceLogin := nowLocal.Add(-2 * time.Hour)
	tAliceUse := nowLocal.Add(-110 * time.Minute)
	tBobLogin := nowLocal.Add(-1 * time.Hour)
	tBobUse := nowLocal.Add(-30 * time.Minute)

	fmtGlog := func(tm time.Time) string {
		return tm.Format("0102 15:04:05.000000")
	}
	authLogContent := strings.Join([]string{
		"I" + fmtGlog(tPersonalLogin) + "      10 server_oauth.go:385] applyAuthResult: email=secret_personal@gmail.com, authMethod=consumer, quotaProject=",
		"I" + fmtGlog(tAliceLogin) + "      10 server_oauth.go:385] applyAuthResult: email=alice_team@example.com, authMethod=consumer, quotaProject=",
		"I" + fmtGlog(tBobLogin) + "      10 server_oauth.go:385] applyAuthResult: email=bob_team@example.com, authMethod=consumer, quotaProject=",
	}, "\n") + "\n"
	authLogName := "acp-server-" + nowLocal.Format("20060102_150405") + "-9999.log"
	if err := os.WriteFile(filepath.Join(logDir, authLogName), []byte(authLogContent), 0o644); err != nil {
		t.Fatal(err)
	}

	transcriptLines := []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + tOrphan.UTC().Format(time.RFC3339) + `","model":"gemini-4-neon-high","input_tokens":1000,"output_tokens":100}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"` + tPersonalUse.UTC().Format(time.RFC3339) + `","model":"claude-opus-5-5-medium","input_tokens":9000,"output_tokens":900}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"` + tAliceUse.UTC().Format(time.RFC3339) + `","model":"gemini-4-carbon-high","input_tokens":5000,"output_tokens":500}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","created_at":"` + tBobUse.UTC().Format(time.RFC3339) + `","model":"gemini-4-neon-medium","input_tokens":7000,"output_tokens":700}`,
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

	cfgPath := filepath.Join(t.TempDir(), "agy-quota.json")
	statePath := filepath.Join(t.TempDir(), "state.json")

	// 1. 初始配置为 alice_team@example.com
	if err := config.SaveMinimalAgentConfig(cfgPath, proxy.URL, boot.DefaultCarpoolCode, "alice_team@example.com"); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadAgentConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	ag := New(cfg, agentStore, Options{
		ConfigPath:     cfgPath,
		StatePath:      statePath,
		AppStoragePath: appStorage,
		LogLocation:    loc,
		Logger:         log.New(&logBuf, "", 0),
		DefaultRoots: []scanner.SourceRoot{
			{Kind: "orca_sessions", Label: "Orca", Path: orcaRoot},
		},
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			return nil, scanner.ErrAgyNotFound
		},
	})

	if _, err := ag.ScanOnce(); err != nil {
		t.Fatalf("initial ScanOnce failed: %v", err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("initial SyncOnce failed: %v", err)
	}

	evAlice, err := srvStore.QueryUsageEventsSince(cpID, nowLocal.UTC().Add(-24*time.Hour), nowLocal.UTC().Add(1*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evAlice) != 1 || evAlice[0].StepIndex != 3 || evAlice[0].Model != "gemini-4-carbon-high" {
		t.Fatalf("alice strict mode should upload ONLY step 3, got %+v", evAlice)
	}
	aliceToken := ag.StateSnapshot().DeviceToken

	// 2. 用户直接编辑 3 参数配置文件，把 email 改为 bob_team@example.com
	if err := config.SaveMinimalAgentConfig(cfgPath, proxy.URL, boot.DefaultCarpoolCode, "bob_team@example.com"); err != nil {
		t.Fatal(err)
	}
	bobConfigBefore, _ := os.ReadFile(cfgPath)

	// 触发一次 SyncOnce -> 应自动感知配置变化、重新调用 /api/carpool/join、切换 state.json 并重评过滤队列
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("hot-reload SyncOnce failed: %v", err)
	}

	// 验证日志输出清晰的中文切换提示
	if !strings.Contains(logBuf.String(), "已切换到新邮箱 bob_team@example.com 并重新绑定成功") {
		t.Fatalf("expected clear Chinese switch log, got:\n%s", logBuf.String())
	}

	// 验证 state.json 已更新为 bob_team@example.com 的新凭据，且用户配置文件原样不变
	bobState := ag.StateSnapshot()
	if bobState.Email != "bob_team@example.com" || bobState.DeviceToken == "" || bobState.DeviceToken == aliceToken {
		t.Fatalf("expected new bound state for bob, got %+v", bobState)
	}
	bobConfigAfter, _ := os.ReadFile(cfgPath)
	if string(bobConfigAfter) != string(bobConfigBefore) {
		t.Fatalf("user config file must stay untouched after hot-reload rebind")
	}

	// 验证服务端现在只多出了 bob 的 step 4，且按成员精准归属；secret_personal (step 2) 与 orphan (step 1) 绝不上传！
	evAfterSwitch, err := srvStore.QueryUsageEventsSince(cpID, nowLocal.UTC().Add(-24*time.Hour), nowLocal.UTC().Add(1*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(evAfterSwitch) != 2 {
		t.Fatalf("want exactly 2 uploaded events (step 3 alice + step 4 bob), got %d: %+v", len(evAfterSwitch), evAfterSwitch)
	}

	members, err := srvStore.ListMembersByCarpool(cpID)
	if err != nil || len(members) != 2 {
		t.Fatalf("expected 2 members (alice + bob), got %d err=%v", len(members), err)
	}
	memberEmailByID := map[int64]string{}
	for _, m := range members {
		memberEmailByID[m.ID] = m.Email
	}
	for _, ev := range evAfterSwitch {
		switch ev.StepIndex {
		case 3:
			if memberEmailByID[ev.MemberID] != "alice_team@example.com" {
				t.Fatalf("step 3 should belong to alice, got %q", memberEmailByID[ev.MemberID])
			}
		case 4:
			if memberEmailByID[ev.MemberID] != "bob_team@example.com" {
				t.Fatalf("step 4 should belong to bob, got %q", memberEmailByID[ev.MemberID])
			}
		default:
			t.Fatalf("forbidden event step %d leaked to server!", ev.StepIndex)
		}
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

	// 3. 车队切换为宽松模式（strict=false），再次 SyncOnce：孤儿 step 1 放行给 bob，但 secret_personal step 2 仍被拦截！
	if _, err := srvStore.SaveCarpoolStrictMatch(cpID, false); err != nil {
		t.Fatal(err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatalf("loose SyncOnce failed: %v", err)
	}
	evLoose, _ := srvStore.QueryUsageEventsSince(cpID, nowLocal.UTC().Add(-24*time.Hour), nowLocal.UTC().Add(1*time.Hour))
	if len(evLoose) != 3 {
		t.Fatalf("loose mode want 3 uploaded events (step 1 orphan + step 3 alice + step 4 bob), got %d: %+v", len(evLoose), evLoose)
	}
	for _, ev := range evLoose {
		if ev.StepIndex == 2 {
			t.Fatalf("personal account record step 2 MUST NEVER be uploaded even in loose mode!")
		}
	}
}

func TestAgentLegacyTokenConfigCompatibility(t *testing.T) {
	srvStore, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()
	boot, err := srvStore.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	_, legacyTok, _, err := srvStore.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "legacy@gmail.com", "老用户", "agent")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.New(srvStore))
	defer ts.Close()

	baseDir := t.TempDir()
	brainRoot := filepath.Join(baseDir, "brain")
	logDir := filepath.Join(brainRoot, "conv-legacy", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nowISO := time.Now().UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"`+nowISO+`","model":"gemini-4-neon-high","input_tokens":2000,"output_tokens":200}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appStorage := filepath.Join(baseDir, "app_storage.json")
	if err := os.WriteFile(appStorage, []byte(`{"agy.onboarding.lastLoginUsername":"legacy@gmail.com"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	statePath := filepath.Join(t.TempDir(), "state.json")
	legacyJSON := `{"server_url":"` + ts.URL + `","token":"` + legacyTok + `","member_email":"legacy@gmail.com"}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadAgentConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IsLegacyTokenMode() {
		t.Fatalf("expected IsLegacyTokenMode=true")
	}

	agentStore, err := storage.OpenAgentStore(filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agentStore.Close()

	var logBuf bytes.Buffer
	ag := New(cfg, agentStore, Options{
		ConfigPath:     cfgPath,
		StatePath:      statePath,
		AppStoragePath: appStorage,
		Logger:         log.New(&logBuf, "", 0),
		DefaultRoots:   []scanner.SourceRoot{{Kind: "agy_desktop", Label: "测试", Path: brainRoot}},
		OfficialQuotaRunner: func(ctx context.Context) ([]byte, error) {
			return nil, scanner.ErrAgyNotFound
		},
	})
	if !strings.Contains(logBuf.String(), "建议简化为 3 参数配置") {
		t.Fatalf("expected legacy migration hint in log, got: %s", logBuf.String())
	}

	if _, err := ag.ScanOnce(); err != nil {
		t.Fatal(err)
	}
	if err := ag.SyncOnce(); err != nil {
		t.Fatal(err)
	}

	ev, err := srvStore.QueryUsageEventsSince(boot.DefaultCarpool.ID, time.Now().UTC().Add(-1*time.Hour), time.Now().UTC().Add(1*time.Hour))
	if err != nil || len(ev) != 1 {
		t.Fatalf("legacy config should sync 1 event, got %d err=%v", len(ev), err)
	}
	// 旧版 config.json 也不被回写污染
	afterRaw, _ := os.ReadFile(cfgPath)
	if string(afterRaw) != legacyJSON {
		t.Fatalf("legacy config.json should remain unmodified")
	}
}

func TestAgentNoLocalHTTPServerAndNoAgentWebAssets(t *testing.T) {
	agentStore, err := storage.OpenAgentStore(filepath.Join(t.TempDir(), "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agentStore.Close()

	ag := New(config.DefaultAgentConfig(), agentStore, Options{
		DefaultRoots: []scanner.SourceRoot{},
		Logger:       log.New(io.Discard, "", 0),
	})

	// 1. 编译期/运行期双重确认：Agent 彻底不再实现 http.Handler
	if _, isHTTPHandler := any(ag).(http.Handler); isHTTPHandler {
		t.Fatalf("Agent must NOT implement http.Handler in v0.5.0!")
	}

	// 2. 启动后台协程并迅速优雅关闭（无任何网络监听）
	ctx, cancel := context.WithCancel(context.Background())
	ag.StartBackground(ctx)
	cancel()

	// 3. 确认 embed.FS 已彻底移除本地客户端网页资源
	for _, removed := range []string{"static/agent.html", "static/js/agent.js"} {
		if _, err := web.StaticFiles.ReadFile(removed); err == nil {
			t.Fatalf("removed agent web asset %s should not exist in embed.FS", removed)
		}
	}
}

func TestInspectStatusAndRotatingLogger(t *testing.T) {
	tmp := t.TempDir()
	appStorage := filepath.Join(tmp, "app_storage.json")
	if err := os.WriteFile(appStorage, []byte(`{"agy.onboarding.lastLoginUsername":"alice@gmail.com"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenAgentStore(filepath.Join(tmp, "local.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfg := &config.AgentConfig{
		ServerURL:   "quota.example.com",
		CarpoolCode: "AGY-2345-6789-ABCD",
		Email:       "alice@gmail.com",
	}
	cfg.Normalize()
	st := &config.AgentState{
		ServerURL:       cfg.ServerURL,
		CarpoolCodeHash: config.HashCarpoolCode(cfg.CarpoolCode),
		Email:           cfg.Email,
		DeviceToken:     "agy_dev_1234567890abcdef",
		CarpoolName:     "测试家庭组",
		MemberName:      "Alice",
	}

	rep := InspectStatus(
		config.ResolveConfigResult{Path: filepath.Join(tmp, "agy-quota.json"), Exists: true, Source: "exe_dir"},
		cfg, st, store,
		Options{AppStoragePath: appStorage, DefaultRoots: []scanner.SourceRoot{}},
	)
	if rep.Mode != "three_param" || rep.BindingStatus != "bound" || rep.AccountMatchStatus != "matched" {
		t.Fatalf("unexpected status report: %+v", rep)
	}
	if rep.CarpoolCodeMasked != "AGY-****-ABCD" {
		t.Fatalf("expected masked carpool code AGY-****-ABCD, got %q", rep.CarpoolCodeMasked)
	}

	// 测试单文件日志轮转
	logFile := filepath.Join(tmp, "agent.log")
	w, err := NewRotatingFileWriter(logFile, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.Write([]byte(strings.Repeat("A", 50) + "\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(strings.Repeat("B", 50) + "\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(logFile + ".1"); err != nil {
		t.Fatalf("expected rotated backup log %s.1 to exist: %v", logFile, err)
	}
}
