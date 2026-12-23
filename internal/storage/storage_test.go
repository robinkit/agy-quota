package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
)

func TestCarpoolCodeCryptoNormalizationAndConstantTime(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 64; i++ {
		plain, hash, hint, err := GenerateCarpoolCode()
		if err != nil {
			t.Fatalf("GenerateCarpoolCode failed: %v", err)
		}
		if err := ValidateCarpoolCodeFormat(plain); err != nil {
			t.Fatalf("generated code %q failed validation: %v", plain, err)
		}
		// 确认剔除了 0/O/1/I
		body := strings.ReplaceAll(strings.TrimPrefix(plain, "AGY-"), "-", "")
		for _, ch := range "0O1I" {
			if strings.ContainsRune(body, ch) {
				t.Fatalf("code %q contains ambiguous char %c", plain, ch)
			}
		}
		if !strings.HasPrefix(hint, "AGY-****-") || !strings.HasSuffix(plain, strings.TrimPrefix(hint, "AGY-****-")) {
			t.Fatalf("unexpected hint %q for %q", hint, plain)
		}
		if !ConstantTimeHashEqual(hash, HashSecret(plain)) {
			t.Fatalf("constant time compare failed for %q", plain)
		}
		if ConstantTimeHashEqual(hash, HashSecret(plain+"X")) {
			t.Fatalf("constant time compare returned true for mismatched hashes")
		}
		// 测试去空格、小写、省略连字符归一化
		mangled := "  " + strings.ToLower(strings.ReplaceAll(plain, "-", " ")) + "  "
		if got := NormalizeCarpoolCode(mangled); got != plain {
			t.Fatalf("NormalizeCarpoolCode(%q) = %q, want %q", mangled, got, plain)
		}
		if _, dup := seen[plain]; dup {
			t.Fatalf("duplicate high-entropy carpool code generated: %q", plain)
		}
		seen[plain] = struct{}{}
	}
}

func TestServerStoreBootstrapZeroPlaintextAndMultiCarpoolIsolation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "server.db")
	store, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(boot.GeneratedOwnerKey, "agy_own_") || len(boot.GeneratedOwnerKey) < 70 {
		t.Fatalf("expected high-entropy agy_own_ key, got %q", boot.GeneratedOwnerKey)
	}
	if boot.DefaultCarpool == nil || boot.DefaultCarpoolCode == "" {
		t.Fatalf("expected default carpool and code, got %+v", boot)
	}
	if boot.DefaultCarpool.MaxSeats != 0 {
		t.Fatalf("default carpool max_seats want 0 (unlimited), got %d", boot.DefaultCarpool.MaxSeats)
	}
	if boot.DefaultCarpool.IsFull || boot.DefaultCarpool.RemainingSeats != -1 || boot.DefaultCarpool.EffectiveLocked {
		t.Fatalf("default carpool should be unlimited and unlocked: %+v", boot.DefaultCarpool)
	}

	// 二次启动不应重新生成站长口令或重复建车队。
	boot2, err := store.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	if boot2.GeneratedOwnerKey != "" || boot2.DefaultCarpoolCode != "" {
		t.Fatalf("second bootstrap should not regenerate credentials: %+v", boot2)
	}

	okOwner, err := store.VerifyOwnerKey(boot.GeneratedOwnerKey)
	if err != nil || !okOwner {
		t.Fatalf("VerifyOwnerKey want true, got %v err=%v", okOwner, err)
	}
	badOwner, _ := store.VerifyOwnerKey("agy_own_wrong")
	if badOwner {
		t.Fatalf("VerifyOwnerKey must reject invalid owner key")
	}

	// 不限人数拼车上车测试 + 同名防抢占 + 兼容旧库 max_seats=4 仍可 5 人、6 人顺利上车 + 手动锁车拦截
	cpA := boot.DefaultCarpool
	m1, tok1, err := store.JoinCarpool(cpA.ID, "老王")
	if err != nil || m1.Role != RoleCaptain || !strings.HasPrefix(tok1, "agy_dev_") {
		t.Fatalf("first join should be captain with agy_dev_ token: m=%+v tok=%q err=%v", m1, tok1, err)
	}
	// 同名（含大小写与空白变体）必须返回 ErrNicknameTaken，绝不覆盖原 Token
	if _, _, err := store.JoinCarpool(cpA.ID, " 老王 "); !errors.Is(err, ErrNicknameTaken) {
		t.Fatalf("duplicate nickname want ErrNicknameTaken, got %v", err)
	}
	if checkM1, _ := store.GetMemberByDeviceToken(tok1); checkM1 == nil || checkM1.ID != m1.ID {
		t.Fatalf("original device token must remain valid after duplicate join attempt")
	}

	// 模拟旧数据库遗留 max_seats=4 的车队，验证 5 人、6 人依旧可以无缝上车不触发满员自动锁车
	if _, err := store.db.Exec(`UPDATE carpools SET max_seats=4 WHERE id=?`, cpA.ID); err != nil {
		t.Fatalf("simulate legacy max_seats=4 failed: %v", err)
	}
	for _, name := range []string{"Alice", "Bob", "Charlie", "David", "Eve"} {
		m, tok, jErr := store.JoinCarpool(cpA.ID, name)
		if jErr != nil || m.Role != RoleMember || !strings.HasPrefix(tok, "agy_dev_") {
			t.Fatalf("join %s failed (unlimited seats expected): m=%+v err=%v", name, m, jErr)
		}
	}
	refreshedA, err := store.GetCarpoolByID(cpA.ID)
	if err != nil || refreshedA.UsedSeats != 6 || refreshedA.IsFull || refreshedA.RemainingSeats != -1 || refreshedA.EffectiveLocked {
		t.Fatalf("legacy max_seats=4 carpool with 6 members should remain unlimited and unlocked: %+v err=%v", refreshedA, err)
	}

	// 仅当车主/站长显式手动锁车（locked=true）后，才拒绝第 7 人加入
	if _, err := store.SetCarpoolLocked(cpA.ID, true); err != nil {
		t.Fatalf("SetCarpoolLocked(true) failed: %v", err)
	}
	if _, _, err := store.JoinCarpool(cpA.ID, "Frank"); !errors.Is(err, ErrCarpoolLockedOrFull) {
		t.Fatalf("join while manually locked want ErrCarpoolLockedOrFull, got %v", err)
	}
	// 手动解锁后第 7 人可重新顺利加入，且管理员后台新增第 8 人也不受人数上限阻拦
	if _, err := store.SetCarpoolLocked(cpA.ID, false); err != nil {
		t.Fatalf("SetCarpoolLocked(false) failed: %v", err)
	}
	if _, _, err := store.JoinCarpool(cpA.ID, "Frank"); err != nil {
		t.Fatalf("join after manual unlock failed: %v", err)
	}
	if _, _, err := store.CreateMemberInCarpool(cpA.ID, "Grace", RoleMember, 1.0); err != nil {
		t.Fatalf("CreateMemberInCarpool beyond legacy max_seats=4 failed: %v", err)
	}

	// 确认 SQLite 数据库文件中绝不存在任何明文凭据（站长口令、拼车码、设备 Token）。
	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	rawStr := string(rawDB)
	for _, secret := range []string{boot.GeneratedOwnerKey, boot.DefaultCarpoolCode, tok1} {
		if strings.Contains(rawStr, secret) {
			t.Fatalf("plaintext secret %q must NEVER be stored in SQLite!", secret)
		}
	}

	// 创建车队 B 验证多车数据隔离（默认不限人数 max_seats=0）
	cpB, codeB, err := store.CreateCarpool("二号车队", 0)
	if err != nil || cpB == nil || codeB == "" || cpB.MaxSeats != 0 {
		t.Fatalf("CreateCarpool B failed: cp=%+v err=%v", cpB, err)
	}
	mB1, _, err := store.JoinCarpool(cpB.ID, "老王") // 车队 B 可重名，互不冲突
	if err != nil || mB1.Role != RoleCaptain {
		t.Fatalf("carpool B join failed: %+v err=%v", mB1, err)
	}

	// 幂等去重 + 隔离查询
	recsA := []scanner.UsageRecord{
		{SessionHash: "aaaa1111bbbb2222", StepIndex: 1, CreatedAt: "2026-12-20T10:00:00Z", Model: "gemini-4-neon-high", InputTokens: 1000, CacheReadTokens: 2000, OutputTokens: 300},
		{SessionHash: "aaaa1111bbbb2222", StepIndex: 2, CreatedAt: "2026-12-20T10:01:00Z", Model: "gemini-4-neon-high", InputTokens: 500, CacheReadTokens: 1000, OutputTokens: 100},
	}
	n1, err := store.IngestUsageEvents(cpA.ID, m1.ID, recsA)
	if err != nil || n1 != 2 {
		t.Fatalf("first ingest want 2, got %d err=%v", n1, err)
	}
	n2, err := store.IngestUsageEvents(cpA.ID, m1.ID, recsA)
	if err != nil || n2 != 0 {
		t.Fatalf("duplicate ingest want 0, got %d err=%v", n2, err)
	}

	// 车队 B 查询用量应为 0
	evB, err := store.QueryUsageEventsSince(cpB.ID, mustParseTime("2026-12-19T00:00:00Z"), mustParseTime("2026-12-21T00:00:00Z"))
	if err != nil || len(evB) != 0 {
		t.Fatalf("carpool B must not see carpool A usage events: got %d err=%v", len(evB), err)
	}

	// 车队 A 的单价修改不影响车队 B
	if _, err := store.UpsertPricing(cpA.ID, pricing.ModelPrice{
		ModelPattern: "custom-a-only", Pool: pricing.PoolGemini, InputPrice: 1, CacheReadPrice: 0.1, OutputPrice: 5,
	}); err != nil {
		t.Fatal(err)
	}
	pricesB, _ := store.ListPricing(cpB.ID)
	for _, p := range pricesB {
		if p.ModelPattern == "custom-a-only" {
			t.Fatalf("carpool A pricing leaked to carpool B")
		}
	}

	// 跨车删除成员必须返回 ErrNotFound
	if err := store.DeleteMemberInCarpool(cpA.ID, mB1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-carpool delete member want ErrNotFound, got %v", err)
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

func TestCarpoolAccountSettingsAndAgentReevaluation(t *testing.T) {
	srvStore, err := OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer srvStore.Close()

	boot, err := srvStore.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	cpID := boot.DefaultCarpool.ID

	def, err := srvStore.GetCarpoolAccountFilter(cpID)
	if err != nil || len(def.BoundAccounts) != 0 || !def.StrictAccountMatch {
		t.Fatalf("unexpected default settings: %+v err=%v", def, err)
	}

	saved, err := srvStore.SaveCarpoolAccountFilter(cpID, " Ultra@Gmail.com, admin@example.com ", true)
	if err != nil || len(saved.BoundAccounts) != 2 || saved.BoundAccountsRaw != "ultra@gmail.com,admin@example.com" {
		t.Fatalf("unexpected saved settings: %+v err=%v", saved, err)
	}

	m, _, err := srvStore.JoinCarpool(cpID, "车主")
	if err != nil {
		t.Fatal(err)
	}
	if err := srvStore.UpdateHeartbeatWithAccountStatus(cpID, m.ID, "0.3.0", "windows/amd64", "mismatched", "private@gmail.com", 7); err != nil {
		t.Fatal(err)
	}
	gotM, _ := srvStore.GetMemberByIDInCarpool(cpID, m.ID)
	if gotM.AccountMatchStatus != "mismatched" || gotM.DetectedAccountMask != "" || gotM.FilteredCount != 7 {
		t.Fatalf("mismatched status must clear detected_account_mask, got %+v", gotM)
	}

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
	_, _, err = agStore.SaveScannedRecordsWithFilter([]scanner.UsageRecord{
		{SessionHash: "s1", StepIndex: 4, CreatedAt: "2026-12-22T01:03:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: "ultra@gmail.com"},
	}, nil, true, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}

	matched, filtered, err := agStore.ReevaluateAccountFilter([]string{"ultra@gmail.com"}, true)
	if err != nil || matched != 2 || filtered != 2 {
		t.Fatalf("strict reevaluate want matched=2 filtered=2, got matched=%d filtered=%d err=%v", matched, filtered, err)
	}
	pendingStrict, _ := agStore.GetPendingUsage(50)
	if len(pendingStrict) != 1 || pendingStrict[0].StepIndex != 1 {
		t.Fatalf("strict pending want only step 1, got %+v", pendingStrict)
	}

	matched, filtered, err = agStore.ReevaluateAccountFilter([]string{"ultra@gmail.com"}, false)
	if err != nil || matched != 3 || filtered != 1 {
		t.Fatalf("loose reevaluate want matched=3 filtered=1, got matched=%d filtered=%d err=%v", matched, filtered, err)
	}
	pendingLoose, _ := agStore.GetPendingUsage(50)
	if len(pendingLoose) != 2 || pendingLoose[0].StepIndex != 1 || pendingLoose[1].StepIndex != 3 {
		t.Fatalf("loose pending want steps 1 & 3, got %+v", pendingLoose)
	}
}

func mustParseTime(s string) time.Time {
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return tm
}
