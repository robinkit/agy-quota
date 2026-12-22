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

func TestServerAccountSettingsAndAgentReevaluation(t *testing.T) {
	srvStore, err := OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()

	// 默认未设置时 bound_accounts 为空、strict 默认 true
	def, err := srvStore.GetAccountFilterSettings()
	if err != nil || len(def.BoundAccounts) != 0 || !def.StrictAccountMatch {
		t.Fatalf("unexpected default settings: %+v err=%v", def, err)
	}

	saved, err := srvStore.SaveAccountFilterSettings(" Ultra@Gmail.com, admin@koraalab.com ", true)
	if err != nil || len(saved.BoundAccounts) != 2 || saved.BoundAccountsRaw != "ultra@gmail.com,admin@koraalab.com" {
		t.Fatalf("unexpected saved settings: %+v err=%v", saved, err)
	}

	// 心跳隐私守卫：非 matched 状态绝不持久化 account_masked
	_, _ = srvStore.EnsureBootstrap("")
	members, _ := srvStore.ListMembers()
	adminID := members[0].ID
	if err := srvStore.UpdateHeartbeatWithAccountStatus(adminID, "0.1.0", "windows/amd64", "mismatched", "private@gmail.com", 7); err != nil {
		t.Fatal(err)
	}
	m, _ := srvStore.GetMemberByID(adminID)
	if m.AccountMatchStatus != "mismatched" || m.AccountMasked != "" || m.FilteredCount != 7 {
		t.Fatalf("mismatched status must clear account_masked, got %+v", m)
	}

	// 本地 AgentStore：写入多账号 + 孤儿 + 手动暂停记录，变更规则重评应保持手动暂停不变、精准过滤其他账号
	agStore, err := OpenAgentStore(filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer agStore.Close()

	_, _, err = agStore.SaveScannedRecordsWithFilter([]scanner.UsageRecord{
		{SessionHash: "s1", StepIndex: 1, CreatedAt: "2026-12-22T01:00:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: "ultra@gmail.com"},
		{SessionHash: "s1", StepIndex: 2, CreatedAt: "2026-12-22T01:01:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: "personal@gmail.com"},
		{SessionHash: "s1", StepIndex: 3, CreatedAt: "2026-12-22T01:02:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: ""},
	}, nil, false, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	// 手动暂停期间写入一条 ultra@gmail.com 记录
	_, _, err = agStore.SaveScannedRecordsWithFilter([]scanner.UsageRecord{
		{SessionHash: "s1", StepIndex: 4, CreatedAt: "2026-12-22T01:03:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: "ultra@gmail.com"},
	}, nil, true, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}

	// 启用严格模式绑定 ultra@gmail.com
	matched, filtered, err := agStore.ReevaluateAccountFilter([]string{"ultra@gmail.com"}, true)
	if err != nil || matched != 2 || filtered != 2 {
		t.Fatalf("strict reevaluate want matched=2 filtered=2, got matched=%d filtered=%d err=%v", matched, filtered, err)
	}
	pendingStrict, _ := agStore.GetPendingUsage(50)
	if len(pendingStrict) != 1 || pendingStrict[0].StepIndex != 1 {
		t.Fatalf("strict pending want only step 1 (step 4 is manually paused), got %+v", pendingStrict)
	}

	// 切换宽松模式：孤儿记录 step 3 应放行，personal@gmail.com step 2 仍过滤，step 4 仍因手动暂停不上报
	matched, filtered, err = agStore.ReevaluateAccountFilter([]string{"ultra@gmail.com"}, false)
	if err != nil || matched != 3 || filtered != 1 {
		t.Fatalf("loose reevaluate want matched=3 filtered=1, got matched=%d filtered=%d err=%v", matched, filtered, err)
	}
	pendingLoose, _ := agStore.GetPendingUsage(50)
	if len(pendingLoose) != 2 || pendingLoose[0].StepIndex != 1 || pendingLoose[1].StepIndex != 3 {
		t.Fatalf("loose pending want steps 1 & 3, got %+v", pendingLoose)
	}
}
