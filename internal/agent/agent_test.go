package agent

import (
	"net/http/httptest"
	"os"
	"path/filepath"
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
