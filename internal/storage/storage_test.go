package storage

import (
	"context"
	"database/sql"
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

	// 不限人数拼车上车测试 + (carpool_id, email) 唯一标识与同邮箱多设备无损认领 + 改昵称备注 + 兼容旧库
	cpA := boot.DefaultCarpool
	m1, tok1, created1, err := store.JoinCarpoolByEmail(cpA.ID, "Wang@Gmail.com", "老王", "web")
	if err != nil || !created1 || m1.Role != RoleCaptain || m1.Email != "wang@gmail.com" || m1.Name != "老王" || !strings.HasPrefix(tok1, "agy_dev_") {
		t.Fatalf("first join should create captain with normalized email: m=%+v created=%v tok=%q err=%v", m1, created1, tok1, err)
	}
	// 同邮箱（含大小写与空白变体）复用已有成员并追加签发独立多设备 Token，绝不覆盖原 Token
	m1Device2, tok2, created2, err := store.JoinCarpoolByEmail(cpA.ID, "  wang@gmail.com ", "", "agent")
	if err != nil || created2 || m1Device2.ID != m1.ID || m1Device2.Name != "老王" || tok2 == tok1 || !strings.HasPrefix(tok2, "agy_dev_") {
		t.Fatalf("same-email multi-device join should reuse member and issue distinct token: m=%+v created=%v err=%v", m1Device2, created2, err)
	}
	if checkM1, tokID1, _ := store.GetMemberByDeviceToken(tok1); checkM1 == nil || checkM1.ID != m1.ID || tokID1 <= 0 {
		t.Fatalf("original device token must remain valid after second device join")
	}
	if checkM2, _ := store.FindMemberByToken(tok2); checkM2 == nil || checkM2.ID != m1.ID || checkM2.DeviceCount != 2 {
		t.Fatalf("second device token must authenticate same member with device_count=2, got %+v", checkM2)
	}
	// 验证 member_tokens 表记录了 2 条凭据且 last_used_at 已更新
	m1Tokens, err := store.ListMemberTokens(cpA.ID, m1.ID)
	if err != nil || len(m1Tokens) != 2 || m1Tokens[0].LastUsedAt == "" || m1Tokens[1].LastUsedAt == "" {
		t.Fatalf("expected 2 member_tokens with updated last_used_at, got %+v err=%v", m1Tokens, err)
	}
	// 修改昵称备注完全不影响邮箱身份与多设备凭据
	renamedM1, err := store.UpdateMemberNickname(cpA.ID, m1.ID, "王老板")
	if err != nil || renamedM1.Name != "王老板" || renamedM1.Email != "wang@gmail.com" {
		t.Fatalf("UpdateMemberNickname failed: m=%+v err=%v", renamedM1, err)
	}
	// 无效邮箱格式拒绝
	if _, _, _, err := store.JoinCarpoolByEmail(cpA.ID, "not-an-email", "测试", "web"); !errors.Is(err, ErrInvalidEmail) {
		t.Fatalf("invalid email want ErrInvalidEmail, got %v", err)
	}

	// 兼容旧数据库直存 members.device_token_hash（email='' 且无 member_tokens 记录，模拟存量升级前老成员）
	legacyPlain, legacyHash, legacyPrefix, err := GenerateSecretToken("agy_dev_")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`
		INSERT INTO members(carpool_id, email, name, role, share_weight, device_token_hash, device_token_prefix, enabled, created_at)
		VALUES(?, '', '老成员', 'member', 1.0, ?, ?, 1, ?)
	`, cpA.ID, legacyHash, legacyPrefix, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("insert legacy member failed: %v", err)
	}
	legacyMember, legacyTokID, err := store.GetMemberByDeviceToken(legacyPlain)
	if err != nil || legacyMember == nil || legacyMember.Name != "老成员" || legacyTokID != 0 {
		t.Fatalf("legacy members.device_token_hash lookup failed: m=%+v tokID=%d err=%v", legacyMember, legacyTokID, err)
	}
	// 管理后台为存量老成员补填邮箱后，新电脑用拼车码+邮箱认领 -> 复用同一成员，新旧两台设备 Token 同时有效
	legacyMember, err = store.UpdateMemberInCarpool(cpA.ID, legacyMember.ID, "legacy@example.com", "老成员", 1.0, true, RoleMember)
	if err != nil || legacyMember.Email != "legacy@example.com" {
		t.Fatalf("backfill legacy member email failed: m=%+v err=%v", legacyMember, err)
	}
	legacyDev2, legacyTok2, createdLegacy, err := store.JoinCarpoolByEmail(cpA.ID, "Legacy@Example.com", "", "agent")
	if err != nil || createdLegacy || legacyDev2.ID != legacyMember.ID {
		t.Fatalf("legacy second device claim failed: m=%+v created=%v err=%v", legacyDev2, createdLegacy, err)
	}
	if checkLegacy, _, _ := store.GetMemberByDeviceToken(legacyPlain); checkLegacy == nil || checkLegacy.ID != legacyMember.ID {
		t.Fatalf("legacy token must remain valid after binding second device")
	}
	if checkNew, _, _ := store.GetMemberByDeviceToken(legacyTok2); checkNew == nil || checkNew.ID != legacyMember.ID {
		t.Fatalf("new device token must be valid")
	}

	// 模拟旧数据库遗留 max_seats=4 的车队，验证 5 人、6 人依旧可以无缝上车不触发满员自动锁车；未填昵称自动取邮箱 @ 前缀
	if _, err := store.db.Exec(`UPDATE carpools SET max_seats=4 WHERE id=?`, cpA.ID); err != nil {
		t.Fatalf("simulate legacy max_seats=4 failed: %v", err)
	}
	for _, em := range []string{"alice@gmail.com", "bob@gmail.com", "charlie@gmail.com", "david@gmail.com"} {
		m, tok, jErr := store.JoinCarpool(cpA.ID, em)
		if jErr != nil || m.Role != RoleMember || m.Email != em || m.Name != strings.Split(em, "@")[0] || !strings.HasPrefix(tok, "agy_dev_") {
			t.Fatalf("join %s failed (unlimited seats expected): m=%+v err=%v", em, m, jErr)
		}
	}
	refreshedA, err := store.GetCarpoolByID(cpA.ID)
	if err != nil || refreshedA.UsedSeats != 6 || refreshedA.IsFull || refreshedA.RemainingSeats != -1 || refreshedA.EffectiveLocked {
		t.Fatalf("legacy max_seats=4 carpool with 6 members should remain unlimited and unlocked: %+v err=%v", refreshedA, err)
	}

	// 仅当车主/站长显式手动锁车（locked=true）后，拒绝新邮箱与同邮箱新设备绑定
	if _, err := store.SetCarpoolLocked(cpA.ID, true); err != nil {
		t.Fatalf("SetCarpoolLocked(true) failed: %v", err)
	}
	if _, _, err := store.JoinCarpool(cpA.ID, "frank@gmail.com"); !errors.Is(err, ErrCarpoolLockedOrFull) {
		t.Fatalf("new email join while manually locked want ErrCarpoolLockedOrFull, got %v", err)
	}
	if _, _, err := store.JoinCarpool(cpA.ID, "wang@gmail.com"); !errors.Is(err, ErrCarpoolLockedOrFull) {
		t.Fatalf("existing email join while manually locked want ErrCarpoolLockedOrFull, got %v", err)
	}
	// 手动解锁后第 7 人可重新顺利加入，且管理员后台新增第 8 人也不受人数上限阻拦
	if _, err := store.SetCarpoolLocked(cpA.ID, false); err != nil {
		t.Fatalf("SetCarpoolLocked(false) failed: %v", err)
	}
	if _, _, err := store.JoinCarpool(cpA.ID, "frank@gmail.com"); err != nil {
		t.Fatalf("join after manual unlock failed: %v", err)
	}
	if _, _, err := store.CreateMemberInCarpoolWithEmail(cpA.ID, "grace@gmail.com", "Grace", RoleMember, 1.0); err != nil {
		t.Fatalf("CreateMemberInCarpoolWithEmail beyond legacy max_seats=4 failed: %v", err)
	}

	// 重置成员设备凭据 -> 原有全部设备 Token（含 legacy + member_tokens）立刻失效，仅新 Token 有效
	_, resetJPPlain, err := store.ResetMemberDeviceTokenInCarpool(cpA.ID, legacyMember.ID)
	if err != nil {
		t.Fatalf("ResetMemberDeviceTokenInCarpool failed: %v", err)
	}
	if mCheck, _, _ := store.GetMemberByDeviceToken(legacyPlain); mCheck != nil {
		t.Fatalf("legacy token must be invalidated after reset")
	}
	if mCheck, _, _ := store.GetMemberByDeviceToken(legacyTok2); mCheck != nil {
		t.Fatalf("member_tokens entry must be invalidated after reset")
	}
	if mCheck, _, _ := store.GetMemberByDeviceToken(resetJPPlain); mCheck == nil || mCheck.ID != legacyMember.ID {
		t.Fatalf("new reset token must be valid")
	}

	// 禁用成员 -> 清空 member_tokens 且轮换 members.device_token_hash，同时拒绝同邮箱重新认领（ErrMemberDisabled）
	if _, err := store.UpdateMemberInCarpool(cpA.ID, legacyMember.ID, legacyMember.Email, legacyMember.Name, legacyMember.ShareWeight, false, legacyMember.Role); err != nil {
		t.Fatalf("disable member failed: %v", err)
	}
	if mCheck, _, _ := store.GetMemberByDeviceToken(resetJPPlain); mCheck != nil {
		t.Fatalf("disabled member token must be invalidated")
	}
	if _, _, err := store.JoinCarpool(cpA.ID, "legacy@example.com"); !errors.Is(err, ErrMemberDisabled) {
		t.Fatalf("disabled member reclaim want ErrMemberDisabled, got %v", err)
	}

	// 确认 SQLite 数据库文件中绝不存在任何明文凭据（站长口令、拼车码、设备 Token）。
	rawDB, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	rawStr := string(rawDB)
	for _, secret := range []string{boot.GeneratedOwnerKey, boot.DefaultCarpoolCode, tok1, tok2, legacyPlain, legacyTok2, resetJPPlain} {
		if strings.Contains(rawStr, secret) {
			t.Fatalf("plaintext secret %q must NEVER be stored in SQLite!", secret)
		}
	}

	// 创建车队 B 验证多车数据隔离（默认不限人数 max_seats=0）
	cpB, codeB, err := store.CreateCarpool("二号车队", 0)
	if err != nil || cpB == nil || codeB == "" || cpB.MaxSeats != 0 {
		t.Fatalf("CreateCarpool B failed: cp=%+v err=%v", cpB, err)
	}
	mB1, _, err := store.JoinCarpool(cpB.ID, "wang@gmail.com") // 同邮箱可加入不同车队，互不冲突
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
	uAdded, err := store.SaveScannedRecords(normal, false)
	if err != nil || uAdded != 1 {
		t.Fatalf("want 1 normal record, got %d err=%v", uAdded, err)
	}

	personal := []scanner.UsageRecord{
		{SessionHash: "1111222233334444", StepIndex: 2, CreatedAt: "2026-12-20T10:05:00Z", Model: "claude-opus-5-5-medium", InputTokens: 5000, OutputTokens: 1000},
	}
	uSkipped, err := store.SaveScannedRecords(personal, true)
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
	if err != nil || !def.StrictAccountMatch {
		t.Fatalf("unexpected default settings: %+v err=%v", def, err)
	}

	saved, err := srvStore.SaveCarpoolStrictMatch(cpID, false)
	if err != nil || saved.StrictAccountMatch {
		t.Fatalf("unexpected saved strict settings: %+v err=%v", saved, err)
	}

	m, _, err := srvStore.JoinCarpool(cpID, "owner@gmail.com")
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

	_, err = agStore.SaveScannedRecordsWithFilter([]scanner.UsageRecord{
		{SessionHash: "s1", StepIndex: 1, CreatedAt: "2026-12-22T01:00:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: "ultra@gmail.com"},
		{SessionHash: "s1", StepIndex: 2, CreatedAt: "2026-12-22T01:01:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: "personal@gmail.com"},
		{SessionHash: "s1", StepIndex: 3, CreatedAt: "2026-12-22T01:02:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: ""},
	}, false, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = agStore.SaveScannedRecordsWithFilter([]scanner.UsageRecord{
		{SessionHash: "s1", StepIndex: 4, CreatedAt: "2026-12-22T01:03:00Z", Model: "gemini-4-neon", InputTokens: 100, AccountEmail: "ultra@gmail.com"},
	}, true, nil, true, false)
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

func TestLegacyDatabaseDropsDeprecatedRateLimitTablesPreservingData(t *testing.T) {
	// 1. 构造含历史废弃表的服务端旧库，验证迁移平滑 DROP 且不损任何核心业务表数据
	srvDBPath := filepath.Join(t.TempDir(), "legacy-srv.db")
	store1, err := OpenServerStore(srvDBPath)
	if err != nil {
		t.Fatal(err)
	}
	boot, err := store1.EnsureBootstrap("agy_own_legacy_migrate_key")
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := store1.JoinCarpool(boot.DefaultCarpool.ID, "alice@gmail.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store1.IngestUsageEvents(boot.DefaultCarpool.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "legacyhash000001", StepIndex: 1, CreatedAt: "2026-12-20T10:00:00Z", Model: "gemini-4-neon", InputTokens: 1000, OutputTokens: 500},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store1.UpsertOfficialQuotaSnapshots(boot.DefaultCarpool.ID, m.ID, []OfficialQuotaSnapshot{
		{BucketID: "gemini-weekly", RemainingFraction: 0.75, ObservedAt: "2026-12-20T10:00:00Z", Source: "manual"},
	}, mustParseTime("2026-12-20T10:00:00Z")); err != nil {
		t.Fatal(err)
	}
	// 手工模拟旧版 SQLite 中遗留的 rate_limit_events 与 pool_calibrations 表
	if _, err := store1.db.Exec(`
		CREATE TABLE rate_limit_events (id INTEGER PRIMARY KEY AUTOINCREMENT, note TEXT);
		CREATE TABLE pool_calibrations (id INTEGER PRIMARY KEY AUTOINCREMENT, note TEXT);
		INSERT INTO rate_limit_events(note) VALUES('old');
		INSERT INTO pool_calibrations(note) VALUES('old');
	`); err != nil {
		t.Fatal(err)
	}
	_ = store1.Close()

	// 重新打开旧库触发迁移
	store2, err := OpenServerStore(srvDBPath)
	if err != nil {
		t.Fatalf("reopen legacy server db failed: %v", err)
	}
	defer store2.Close()

	for _, dropped := range []string{"rate_limit_events", "pool_calibrations"} {
		var name string
		qErr := store2.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, dropped).Scan(&name)
		if !errors.Is(qErr, sql.ErrNoRows) {
			t.Fatalf("deprecated table %s should have been dropped, got name=%q err=%v", dropped, name, qErr)
		}
	}
	// 核验所有核心业务表数据丝毫无损
	cps, err := store2.ListCarpools()
	if err != nil || len(cps) != 1 {
		t.Fatalf("carpools lost after migration: %+v err=%v", cps, err)
	}
	members, err := store2.ListMembersByCarpool(boot.DefaultCarpool.ID)
	if err != nil || len(members) != 1 || members[0].Email != "alice@gmail.com" {
		t.Fatalf("members lost after migration: %+v err=%v", members, err)
	}
	evs, err := store2.QueryUsageEventsSince(boot.DefaultCarpool.ID, mustParseTime("2026-12-19T00:00:00Z"), mustParseTime("2026-12-21T00:00:00Z"))
	if err != nil || len(evs) != 1 {
		t.Fatalf("usage_events lost after migration: %+v err=%v", evs, err)
	}
	snaps, err := store2.ListOfficialQuotaSnapshots(boot.DefaultCarpool.ID)
	if err != nil || snaps["gemini-weekly"].RemainingFraction != 0.75 {
		t.Fatalf("carpool_quota_snapshots lost after migration: %+v err=%v", snaps, err)
	}
	pools, err := store2.ListPoolSettings(boot.DefaultCarpool.ID)
	if err != nil || pools[pricing.PoolGemini].Cap7dUSD <= 0 {
		t.Fatalf("pool_settings lost after migration: %+v err=%v", pools, err)
	}

	// 2. 构造含历史 local_rate_limit_events 表的客户端旧库，验证平滑 DROP 且保留本地用量
	agDBPath := filepath.Join(t.TempDir(), "legacy-agent.db")
	ag1, err := OpenAgentStore(agDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ag1.SaveScannedRecords([]scanner.UsageRecord{
		{SessionHash: "localhash0000001", StepIndex: 1, CreatedAt: "2026-12-20T10:00:00Z", Model: "gemini-4-neon", InputTokens: 500},
	}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := ag1.db.Exec(`CREATE TABLE local_rate_limit_events (id INTEGER PRIMARY KEY AUTOINCREMENT, note TEXT);`); err != nil {
		t.Fatal(err)
	}
	_ = ag1.Close()

	ag2, err := OpenAgentStore(agDBPath)
	if err != nil {
		t.Fatalf("reopen legacy agent db failed: %v", err)
	}
	defer ag2.Close()

	var localRL string
	if qErr := ag2.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='local_rate_limit_events'`).Scan(&localRL); !errors.Is(qErr, sql.ErrNoRows) {
		t.Fatalf("deprecated local_rate_limit_events should have been dropped, got %q err=%v", localRL, qErr)
	}
	st, err := ag2.GetSyncStats()
	if err != nil || st.TotalUsage != 1 {
		t.Fatalf("local_usage_events lost after migration: %+v err=%v", st, err)
	}
}

func TestMigrateBackfillsGemini35FlashLiteWithoutOverwritingCustom(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "pricing-backfill.db")
	store1, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	boot, err := store1.EnsureBootstrap("agy_own_pricing_backfill_key")
	if err != nil {
		t.Fatal(err)
	}
	cp1 := boot.DefaultCarpool
	cp2, _, err := store1.CreateCarpool("自定义费率车队", 0)
	if err != nil {
		t.Fatal(err)
	}

	// 模拟存量老库：cp1 缺失 gemini-3.5-flash-lite 且自定义了 gemini-4-neon；cp2 已自定义了 gemini-3.5-flash-lite。
	if _, err := store1.db.Exec(`DELETE FROM model_pricing WHERE carpool_id=? AND model_pattern='gemini-3.5-flash-lite'`, cp1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store1.UpsertPricing(cp1.ID, pricing.ModelPrice{
		ModelPattern:   "gemini-4-neon",
		Pool:           pricing.PoolGemini,
		InputPrice:     3.33,
		CacheReadPrice: 0.33,
		OutputPrice:    16.66,
		Note:           "站长自定义 Neon",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store1.UpsertPricing(cp2.ID, pricing.ModelPrice{
		ModelPattern:   "gemini-3.5-flash-lite",
		Pool:           pricing.PoolGemini,
		InputPrice:     0.88,
		CacheReadPrice: 0.088,
		OutputPrice:    2.88,
		Note:           "站长自定义 Flash Lite",
	}); err != nil {
		t.Fatal(err)
	}
	_ = store1.Close()

	// 重新打开旧库触发平滑补齐
	store2, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatalf("reopen db failed: %v", err)
	}
	defer store2.Close()

	prices1, err := store2.ListPricing(cp1.ID)
	if err != nil {
		t.Fatal(err)
	}
	map1 := make(map[string]pricing.ModelPrice, len(prices1))
	for _, p := range prices1 {
		map1[p.ModelPattern] = p
	}
	fl1, ok := map1["gemini-3.5-flash-lite"]
	if !ok {
		t.Fatalf("cp1 missing backfilled gemini-3.5-flash-lite")
	}
	if fl1.Pool != pricing.PoolGemini || fl1.InputPrice != 0.25 || fl1.CacheReadPrice != 0.025 || fl1.OutputPrice != 1.50 || fl1.Note != "Gemini 极速轻量档（3.5 Flash Lite）" {
		t.Fatalf("cp1 backfilled gemini-3.5-flash-lite mismatch: %+v", fl1)
	}
	neon1, ok := map1["gemini-4-neon"]
	if !ok || neon1.InputPrice != 3.33 || neon1.CacheReadPrice != 0.33 || neon1.OutputPrice != 16.66 || neon1.Note != "站长自定义 Neon" {
		t.Fatalf("cp1 custom gemini-4-neon must not be overwritten: %+v", neon1)
	}

	prices2, err := store2.ListPricing(cp2.ID)
	if err != nil {
		t.Fatal(err)
	}
	var fl2 *pricing.ModelPrice
	for i := range prices2 {
		if prices2[i].ModelPattern == "gemini-3.5-flash-lite" {
			fl2 = &prices2[i]
			break
		}
	}
	if fl2 == nil || fl2.InputPrice != 0.88 || fl2.CacheReadPrice != 0.088 || fl2.OutputPrice != 2.88 || fl2.Note != "站长自定义 Flash Lite" {
		t.Fatalf("cp2 custom gemini-3.5-flash-lite must not be overwritten: %+v", fl2)
	}
}

func TestMigrateBackfillsOrchestratorPricingWithoutOverwritingCustom(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "orchestrator-pricing-backfill.db")
	store1, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	boot, err := store1.EnsureBootstrap("agy_own_orch_backfill_key")
	if err != nil {
		t.Fatal(err)
	}
	cp1 := boot.DefaultCarpool
	cp2, _, err := store1.CreateCarpool("自定义编排费率车队", 0)
	if err != nil {
		t.Fatal(err)
	}

	// 模拟存量老库：cp1 缺失 3 条 Orchestrator 规则；cp2 自定义了 gemini-pro-orchestrator-neon 并缺失其余 2 条。
	if _, err := store1.db.Exec(`DELETE FROM model_pricing WHERE carpool_id=? AND model_pattern IN ('gemini-pro-orchestrator-neon', 'gemini-flash-worker-agy', 'gemini-pro-orchestrator')`, cp1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store1.db.Exec(`DELETE FROM model_pricing WHERE carpool_id=? AND model_pattern IN ('gemini-flash-worker-agy', 'gemini-pro-orchestrator')`, cp2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store1.UpsertPricing(cp2.ID, pricing.ModelPrice{
		ModelPattern:   "gemini-pro-orchestrator-neon",
		Pool:           pricing.PoolGemini,
		InputPrice:     4.44,
		CacheReadPrice: 0.44,
		OutputPrice:    22.22,
		Note:           "站长自定义 Orchestrator Neon",
	}); err != nil {
		t.Fatal(err)
	}
	_ = store1.Close()

	store2, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatalf("reopen db failed: %v", err)
	}
	defer store2.Close()

	prices1, err := store2.ListPricing(cp1.ID)
	if err != nil {
		t.Fatal(err)
	}
	map1 := make(map[string]pricing.ModelPrice, len(prices1))
	for _, p := range prices1 {
		map1[p.ModelPattern] = p
	}
	for _, want := range []struct {
		pattern string
		in      float64
		cache   float64
		out     float64
	}{
		{"gemini-pro-orchestrator-neon", 3.00, 0.15, 15.00},
		{"gemini-flash-worker-agy", 1.50, 0.075, 7.50},
		{"gemini-pro-orchestrator", 12.00, 0.60, 60.00},
	} {
		got, ok := map1[want.pattern]
		if !ok {
			t.Fatalf("cp1 missing backfilled %s", want.pattern)
		}
		if got.Pool != pricing.PoolGemini || got.InputPrice != want.in || got.CacheReadPrice != want.cache || got.OutputPrice != want.out {
			t.Fatalf("cp1 backfilled %s mismatch: %+v", want.pattern, got)
		}
	}

	prices2, err := store2.ListPricing(cp2.ID)
	if err != nil {
		t.Fatal(err)
	}
	map2 := make(map[string]pricing.ModelPrice, len(prices2))
	for _, p := range prices2 {
		map2[p.ModelPattern] = p
	}
	customNeon, ok := map2["gemini-pro-orchestrator-neon"]
	if !ok || customNeon.InputPrice != 4.44 || customNeon.CacheReadPrice != 0.44 || customNeon.OutputPrice != 22.22 || customNeon.Note != "站长自定义 Orchestrator Neon" {
		t.Fatalf("cp2 custom gemini-pro-orchestrator-neon must not be overwritten: %+v", customNeon)
	}
	if _, ok := map2["gemini-flash-worker-agy"]; !ok {
		t.Fatal("cp2 missing backfilled gemini-flash-worker-agy")
	}
	if _, ok := map2["gemini-pro-orchestrator"]; !ok {
		t.Fatal("cp2 missing backfilled gemini-pro-orchestrator")
	}
}

func TestMigratePoolSettingsCycleStartOverrideAndPreserveOnPartialUpdate(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-pool-override.db")
	// 1. 直接构造不含 cycle_start_override 列的老库（保留 usage_events 历史流水）
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacySQL := `
CREATE TABLE carpools (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	code_hash TEXT NOT NULL UNIQUE,
	code_hint TEXT NOT NULL,
	max_seats INTEGER NOT NULL DEFAULT 0,
	locked INTEGER NOT NULL DEFAULT 0,
	bound_accounts TEXT NOT NULL DEFAULT '',
	strict_account_match INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE members (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	email TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'member',
	share_weight REAL NOT NULL DEFAULT 1.0,
	device_token_hash TEXT NOT NULL UNIQUE,
	device_token_prefix TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	last_heartbeat_at TEXT NOT NULL DEFAULT '',
	agent_version TEXT NOT NULL DEFAULT '',
	agent_os TEXT NOT NULL DEFAULT '',
	detected_account_mask TEXT NOT NULL DEFAULT '',
	account_match_status TEXT NOT NULL DEFAULT '',
	filtered_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE TABLE usage_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	member_id INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	session_hash TEXT NOT NULL,
	step_index INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	model TEXT NOT NULL,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	ingested_at TEXT NOT NULL,
	UNIQUE(carpool_id, member_id, session_hash, step_index)
);
CREATE TABLE pool_settings (
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	pool TEXT NOT NULL,
	cap_5h_usd REAL NOT NULL,
	cap_7d_usd REAL NOT NULL,
	cap_5h_calibrated INTEGER NOT NULL DEFAULT 0,
	cap_7d_calibrated INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	PRIMARY KEY(carpool_id, pool)
);
INSERT INTO carpools(id, name, code_hash, code_hint, created_at, updated_at)
VALUES(1, '老车队', 'legacy-code-hash', 'AGY-****-OLD1', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO members(id, carpool_id, email, name, role, device_token_hash, device_token_prefix, created_at)
VALUES(1, 1, 'alice@gmail.com', 'Alice', 'captain', 'legacy-tok-hash', 'agy_dev_old...', '2026-12-01T00:00:00Z');
INSERT INTO usage_events(carpool_id, member_id, session_hash, step_index, created_at, model, input_tokens, cache_read_tokens, output_tokens, ingested_at)
VALUES(1, 1, 'hist-session-01', 1, '2026-12-24T04:00:00Z', 'gemini-4-neon', 1000, 500, 200, '2026-12-24T04:01:00Z');
INSERT INTO pool_settings(carpool_id, pool, cap_5h_usd, cap_7d_usd, updated_at)
VALUES(1, 'gemini', 600, 2400, '2026-12-01T00:00:00Z'), (1, 'claude_gpt', 25, 50, '2026-12-01T00:00:00Z');
`
	if _, err := rawDB.Exec(legacySQL); err != nil {
		t.Fatalf("seed legacy db failed: %v", err)
	}
	_ = rawDB.Close()

	// 2. 用 OpenServerStore 打开老库，验证平滑新增 cycle_start_override 列且不损 usage_events
	store, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatalf("OpenServerStore migrate failed: %v", err)
	}
	defer store.Close()

	pools, err := store.ListPoolSettings(1)
	if err != nil {
		t.Fatalf("ListPoolSettings failed: %v", err)
	}
	if pools[pricing.PoolGemini].CycleStartOverride != "" || pools[pricing.PoolClaudeGPT].CycleStartOverride != "" {
		t.Fatalf("migrated cycle_start_override should default to empty string, got %+v", pools)
	}
	evs, err := store.QueryUsageEventsSince(1, mustParseTime("2026-12-20T00:00:00Z"), mustParseTime("2026-12-26T00:00:00Z"))
	if err != nil || len(evs) != 1 || evs[0].SessionHash != "hist-session-01" {
		t.Fatalf("usage_events must remain intact after migration, got %+v err=%v", evs, err)
	}

	// 3. 写入带时区的 override -> 自动归一化为 UTC RFC3339
	ov := "2026-12-25T08:00:00+08:00"
	if err := store.UpdatePoolSetting(1, pricing.PoolGemini, 600, 2400, &ov); err != nil {
		t.Fatalf("UpdatePoolSetting with override failed: %v", err)
	}
	gem, err := store.GetPoolSetting(1, pricing.PoolGemini)
	if err != nil || gem == nil || gem.CycleStartOverride != "2026-12-25T00:00:00Z" {
		t.Fatalf("expected normalized UTC override 2026-12-25T00:00:00Z, got %+v err=%v", gem, err)
	}

	// 4. 老路径（cycleStartOverride == nil）仅更新参考额度 -> 绝不静默清空已有 cycle_start_override
	if err := store.UpdatePoolSetting(1, pricing.PoolGemini, 650, 2600, nil); err != nil {
		t.Fatalf("UpdatePoolSetting with nil override failed: %v", err)
	}
	gem, err = store.GetPoolSetting(1, pricing.PoolGemini)
	if err != nil || gem.Cap5hUSD != 650 || gem.Cap7dUSD != 2600 || gem.CycleStartOverride != "2026-12-25T00:00:00Z" {
		t.Fatalf("nil override must preserve existing cycle_start_override, got %+v err=%v", gem, err)
	}

	// 5. 显式传空串 -> 清除恢复默认
	empty := ""
	if err := store.UpdatePoolSetting(1, pricing.PoolGemini, 650, 2600, &empty); err != nil {
		t.Fatalf("UpdatePoolSetting clear override failed: %v", err)
	}
	gem, err = store.GetPoolSetting(1, pricing.PoolGemini)
	if err != nil || gem.CycleStartOverride != "" {
		t.Fatalf("empty override should clear value, got %+v err=%v", gem, err)
	}
}

func TestMigrateMemberTokensNewColumnsAndLegacyFallback(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-member-tokens.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// 构造不含 device_id / account_match / last_usage_at / agent_os 的旧版 member_tokens 表
	legacySQL := `
CREATE TABLE carpools (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	code_hash TEXT NOT NULL UNIQUE,
	code_hint TEXT NOT NULL,
	max_seats INTEGER NOT NULL DEFAULT 0,
	locked INTEGER NOT NULL DEFAULT 0,
	bound_accounts TEXT NOT NULL DEFAULT '',
	strict_account_match INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE members (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	email TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'member',
	share_weight REAL NOT NULL DEFAULT 1.0,
	device_token_hash TEXT NOT NULL UNIQUE,
	device_token_prefix TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	last_heartbeat_at TEXT NOT NULL DEFAULT '',
	agent_version TEXT NOT NULL DEFAULT '',
	agent_os TEXT NOT NULL DEFAULT '',
	detected_account_mask TEXT NOT NULL DEFAULT '',
	account_match_status TEXT NOT NULL DEFAULT '',
	filtered_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE TABLE member_tokens (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	member_id INTEGER NOT NULL REFERENCES members(id) ON DELETE CASCADE,
	carpool_id INTEGER NOT NULL REFERENCES carpools(id) ON DELETE CASCADE,
	token_hash TEXT NOT NULL UNIQUE,
	token_prefix TEXT NOT NULL,
	label TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL DEFAULT ''
);
INSERT INTO carpools(id, name, code_hash, code_hint, created_at, updated_at)
VALUES(1, '旧车队', 'hash-cp-1', 'AGY-****-0001', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO members(id, carpool_id, email, name, role, device_token_hash, device_token_prefix, last_heartbeat_at, created_at)
VALUES
  (1, 1, 'alice@gmail.com', 'Alice', 'captain', 'hash-a-legacy', 'agy_dev_a...', '2026-12-25T10:00:00Z', '2026-12-01T00:00:00Z'),
  (2, 1, 'bob@gmail.com', 'Bob', 'member', 'hash-b-legacy', 'agy_dev_b...', '2026-12-25T10:00:00Z', '2026-12-01T00:00:00Z');
INSERT INTO member_tokens(id, member_id, carpool_id, token_hash, token_prefix, label, created_at, last_used_at)
VALUES(10, 1, 1, 'hash-a-tok1', 'agy_dev_a1..', 'agent', '2026-12-01T00:00:00Z', '2026-12-25T10:00:00Z');
`
	if _, err := rawDB.Exec(legacySQL); err != nil {
		t.Fatalf("seed legacy member_tokens db failed: %v", err)
	}
	_ = rawDB.Close()

	store, err := OpenServerStore(dbPath)
	if err != nil {
		t.Fatalf("OpenServerStore migrate failed: %v", err)
	}
	defer store.Close()

	fixedNow := mustParseTime("2026-12-25T12:00:00Z")
	store.SetNowFunc(func() time.Time { return fixedNow })

	// 1. 核验平滑新增的 4 列默认值及老数据完整保留
	toks, err := store.ListMemberTokens(1, 1)
	if err != nil || len(toks) != 1 {
		t.Fatalf("ListMemberTokens failed: %+v err=%v", toks, err)
	}
	if toks[0].DeviceID != "" || toks[0].AccountMatch != -1 || toks[0].LastUsageAt != "" || toks[0].AgentOS != "" {
		t.Fatalf("unexpected migrated defaults: %+v", toks[0])
	}

	// 2. 核验老版本未报 account_match (-1) 的活跃 token 与无 member_tokens 行的 legacy member 均兼容计为 1 台设备
	members, err := store.ListMembersByCarpoolAt(1, fixedNow)
	if err != nil || len(members) != 2 {
		t.Fatalf("ListMembersByCarpoolAt failed: %+v err=%v", members, err)
	}
	if members[0].DeviceCount != 1 || members[1].DeviceCount != 1 {
		t.Fatalf("expected legacy active alice=1 & legacy-only bob=1, got alice=%d bob=%d",
			members[0].DeviceCount, members[1].DeviceCount)
	}

	// 3. 超过 7 天无心跳后，两者设备数均自然降为 0
	expiredNow := fixedNow.Add(8 * 24 * time.Hour)
	membersExpired, err := store.ListMembersByCarpoolAt(1, expiredNow)
	if err != nil || membersExpired[0].DeviceCount != 0 || membersExpired[1].DeviceCount != 0 {
		t.Fatalf("after >7d inactivity both should drop to 0, got %+v err=%v", membersExpired, err)
	}
}

func mustParseTime(s string) time.Time {
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return tm
}

func TestQuotaSnapshotContinuousReportingPreservesResetAnchorAndBlankRollover(t *testing.T) {
	store, err := OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("连续上报重置测试", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "cont@example.com", "Alice", "", "", RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	reset1 := mustParseTime("2026-12-30T10:51:49Z")
	t0 := mustParseTime("2026-12-28T09:00:00Z")
	store.SetNowFunc(func() time.Time { return t0 })
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.40,
		ResetTime:         reset1.Format(time.RFC3339),
		ObservedAt:        t0.Format(time.RFC3339),
	}, QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// 1. 周期中段官方回满（0.40 -> 0.99），触发 official_refill 并写入 detected_reset_at
	t1 := mustParseTime("2026-12-28T10:00:00Z")
	store.SetNowFunc(func() time.Time { return t1 })
	r1, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.99,
		ResetTime:         reset1.Format(time.RFC3339),
		ObservedAt:        t1.Format(time.RFC3339),
	}, QuotaSourceCLI, m.ID, QuotaSnapshotUpsertOptions{})
	if err != nil || !r1.AutoResetTriggered || r1.DetectedResetAt == "" {
		t.Fatalf("expected mid-cycle official_refill anchor, got res=%+v err=%v", r1, err)
	}

	// 2. 同周期内连续 CLI 上报（含轻微 reset_time 抖动 < 1h），必须完整保留 detected_reset_at
	t2 := mustParseTime("2026-12-28T10:30:00Z")
	store.SetNowFunc(func() time.Time { return t2 })
	r2, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.93,
		ResetTime:         reset1.Add(3 * time.Minute).Format(time.RFC3339),
		ObservedAt:        t2.Format(time.RFC3339),
	}, QuotaSourceCLI, m.ID, QuotaSnapshotUpsertOptions{})
	if err != nil || r2.AutoResetTriggered {
		t.Fatalf("subsequent report must not re-trigger auto reset: res=%+v err=%v", r2, err)
	}
	if r2.DetectedResetAt != r1.DetectedResetAt || r2.ResetReason != QuotaResetReasonOfficialRefill {
		t.Fatalf("subsequent report must preserve detected_reset_at=%q, got %+v", r1.DetectedResetAt, r2)
	}

	// 3. 越过 reset1 后上报空 reset_time（100% 满额待启），写入 official_rollover 锚点并跨连续上报保留
	t3 := mustParseTime("2026-12-30T11:05:00Z")
	store.SetNowFunc(func() time.Time { return t3 })
	r3, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 1.0,
		ResetTime:         "",
		ObservedAt:        t3.Format(time.RFC3339),
	}, QuotaSourceCLI, m.ID, QuotaSnapshotUpsertOptions{})
	if err != nil {
		t.Fatalf("blank rollover upsert #1: %v", err)
	}
	if r3.AutoResetTriggered || r3.ResetReason != QuotaResetReasonOfficialRollover {
		t.Fatalf("expected official_rollover without AutoResetTriggered, got %+v", r3)
	}
	wantRolloverAnchor := reset1.Add(3 * time.Minute).Format(time.RFC3339Nano)
	if r3.DetectedResetAt != wantRolloverAnchor {
		t.Fatalf("expected rollover anchor %q, got %q", wantRolloverAnchor, r3.DetectedResetAt)
	}

	t4 := mustParseTime("2026-12-30T11:20:00Z")
	store.SetNowFunc(func() time.Time { return t4 })
	r4, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 1.0,
		ResetTime:         "",
		ObservedAt:        t4.Format(time.RFC3339),
	}, QuotaSourceCLI, m.ID, QuotaSnapshotUpsertOptions{})
	if err != nil || r4.DetectedResetAt != r3.DetectedResetAt {
		t.Fatalf("expected second blank rollover report to keep anchor %q, got %+v err=%v", r3.DetectedResetAt, r4, err)
	}

	// 4. 新周期首次消耗产生新 reset_time（2027-01-06T11:30:00Z，其 baseStart=12-30T11:30:00Z > rollover anchor）-> 自动清理锚点
	t5 := mustParseTime("2026-12-30T11:40:00Z")
	store.SetNowFunc(func() time.Time { return t5 })
	r5, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.95,
		ResetTime:         "2027-01-06T11:30:00Z",
		ObservedAt:        t5.Format(time.RFC3339),
	}, QuotaSourceCLI, m.ID, QuotaSnapshotUpsertOptions{})
	if err != nil || r5.DetectedResetAt != "" || r5.ResetReason != "" {
		t.Fatalf("expected rollover anchor cleared once new reset_time starts, got %+v err=%v", r5, err)
	}
}

func TestRecordCalibratedPoolCapRejectsDistortedFloorAndDiscardsDirtyBaseline(t *testing.T) {
	store, err := OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("校准下限防护测试", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}

	// 1. claude_gpt 7d 参考上限 $50 -> 合理下限 $12.50，拒绝持久化 $5.97
	if err := store.RecordCalibratedPoolCap(cp.ID, pricing.PoolClaudeGPT, "7d", "2026-12-30T20:01:13Z", 5.97, 0.39); err == nil {
		t.Fatalf("expected RecordCalibratedPoolCap to reject distorted $5.97 for claude_gpt 7d")
	}
	// gemini 7d 参考上限 $2400 -> 合理下限 $30（兼容 Pro 套餐 $40+），拒绝 $10 但允许 $40
	if err := store.RecordCalibratedPoolCap(cp.ID, pricing.PoolGemini, "7d", "2026-12-30T10:51:49Z", 10.0, 0.20); err == nil {
		t.Fatalf("expected RecordCalibratedPoolCap to reject distorted $10 for gemini 7d")
	}
	if err := store.RecordCalibratedPoolCap(cp.ID, pricing.PoolGemini, "7d", "2026-12-30T10:51:49Z", 40.0, 0.20); err != nil {
		t.Fatalf("expected Pro-level $40 gemini 7d cap to be accepted, got %v", err)
	}

	// 2. 即使旧库中已残留 $5.97 脏基线，新周期写入 $40.30（10% 样本）时也必须丢弃旧脏基线，绝不做 EMA 融合
	if _, err := store.db.Exec(`
		UPDATE pool_settings
		SET cap_7d_calibrated = 5.97, cap_7d_calibrated_cycle = '2026-12-30T20:01:13Z'
		WHERE carpool_id = ? AND pool = 'claude_gpt'
	`, cp.ID); err != nil {
		t.Fatalf("inject dirty baseline: %v", err)
	}
	if err := store.RecordCalibratedPoolCap(cp.ID, pricing.PoolClaudeGPT, "7d", "2027-01-06T20:01:13Z", 40.30, 0.10); err != nil {
		t.Fatalf("RecordCalibratedPoolCap clean new cycle: %v", err)
	}
	ps, err := store.GetPoolSetting(cp.ID, pricing.PoolClaudeGPT)
	if err != nil || ps == nil {
		t.Fatalf("GetPoolSetting: %v", err)
	}
	if ps.Cap7dCalibrated != 40.30 || ps.Cap7dPrevCalibrated != 0 {
		t.Fatalf("expected dirty baseline discarded and exact $40.30 persisted, got %+v", ps)
	}
}
