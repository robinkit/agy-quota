package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agy-quota/agy-quota/internal/scanner"
)

func TestServerStoreBootstrapHashAndIdempotency(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "server.db")
	store, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	plainAdmin, err := store.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plainAdmin, "agy_adm_") {
		t.Fatalf("expected generated admin token with prefix agy_adm_, got %q", plainAdmin)
	}

	// 确认二次启动不会再生成新管理员。
	second, err := store.EnsureBootstrap("")
	if err != nil || second != "" {
		t.Fatalf("expected empty token on second bootstrap, got %q err=%v", second, err)
	}

	// 确认数据库文件中绝不存明文 Token。
	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDB), plainAdmin) {
		t.Fatalf("plaintext admin token must NEVER be stored in SQLite!")
	}

	admin, err := store.GetMemberByToken(plainAdmin)
	if err != nil || admin == nil || admin.Role != "admin" {
		t.Fatalf("GetMemberByToken failed: member=%+v err=%v", admin, err)
	}

	// 幂等去重测试：重复写入同一 (member_id, session_hash, step_index) 仅计一次。
	recs := []scanner.UsageRecord{
		{SessionHash: "abcd1234abcd1234", StepIndex: 1, CreatedAt: "2026-12-20T10:00:00Z", Model: "gemini-4-neon-high", InputTokens: 1000, CacheReadTokens: 2000, OutputTokens: 300},
		{SessionHash: "abcd1234abcd1234", StepIndex: 2, CreatedAt: "2026-12-20T10:01:00Z", Model: "gemini-4-neon-high", InputTokens: 500, CacheReadTokens: 1000, OutputTokens: 100},
	}
	n1, err := store.IngestUsageEvents(admin.ID, recs)
	if err != nil || n1 != 2 {
		t.Fatalf("first ingest want 2, got %d err=%v", n1, err)
	}
	n2, err := store.IngestUsageEvents(admin.ID, recs)
	if err != nil || n2 != 0 {
		t.Fatalf("duplicate ingest want 0, got %d err=%v", n2, err)
	}
}

func TestAgentStoreDedupeAndPauseSkip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "local.db")
	store, err := OpenAgentStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	normal := []scanner.UsageRecord{
		{SessionHash: "1111222233334444", StepIndex: 1, CreatedAt: "2026-12-20T10:00:00Z", Model: "gemini-4-neon-medium", InputTokens: 1000, OutputTokens: 200},
	}
	uAdded, _, err := store.SaveScannedRecords(normal, nil, false)
	if err != nil || uAdded != 1 {
		t.Fatalf("want 1 normal record, got %d err=%v", uAdded, err)
	}

	// 暂停期间（个人号模式）写入的记录应标记 upload_skipped=1，不进入待上报队列。
	personal := []scanner.UsageRecord{
		{SessionHash: "1111222233334444", StepIndex: 2, CreatedAt: "2026-12-20T10:05:00Z", Model: "claude-opus-5-5-medium", InputTokens: 5000, OutputTokens: 1000},
	}
	uSkipped, _, err := store.SaveScannedRecords(personal, nil, true)
	if err != nil || uSkipped != 1 {
		t.Fatalf("want 1 skipped record, got %d err=%v", uSkipped, err)
	}

	pending, err := store.GetPendingUsage(50)
	if err != nil || len(pending) != 1 || pending[0].StepIndex != 1 {
		t.Fatalf("expected only step 1 in pending queue, got %+v err=%v", pending, err)
	}

	stats, err := store.GetSyncStats()
	if err != nil || stats.TotalUsage != 2 || stats.PendingUsage != 1 || stats.SkippedUsage != 1 {
		t.Fatalf("unexpected sync stats: %+v err=%v", stats, err)
	}
}
