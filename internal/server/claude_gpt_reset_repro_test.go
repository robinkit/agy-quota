package server

import (
	"context"
	"database/sql"
	"math"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/agy-quota/agy-quota/internal/guard"
	"github.com/agy-quota/agy-quota/internal/notify"
	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type reproAlertCapturer struct {
	alerts []guard.PendingAlert
}

func (c *reproAlertCapturer) SendAlert(a guard.PendingAlert) (bool, bool, error) {
	c.alerts = append(c.alerts, a)
	return true, false, nil
}

func TestClaudeGPTAndGeminiCycleOverrideCalibrationGuardAndRolloverSelfHeal(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "repro_3p_fix.db")
	store, err := storage.OpenServerStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_repro_3p_fix")
	if err != nil {
		t.Fatal(err)
	}
	cp := boot.DefaultCarpool

	// 4 名成员均摊（每人 25%）
	ikirito, tokIki, _, err := store.JoinCarpoolByEmail(cp.ID, "ikirito@example.com", "ikirito", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.JoinCarpoolByEmail(cp.ID, "m2@example.com", "成员2", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.JoinCarpoolByEmail(cp.ID, "m3@example.com", "成员3", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.JoinCarpoolByEmail(cp.ID, "m4@example.com", "成员4", "agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateMemberWithDetails(cp.ID, ikirito.ID, ikirito.Email, ikirito.Name, 1, nil, storage.RoleAdmin, storage.MemberDetails{
		TGUserID: strPtr("7001"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:              true,
		BotToken:             "700:REPROTOK",
		AdminChatID:          "7001",
		GroupChatID:          "-1007001",
		NotifyWarnTarget:     "admin",
		NotifyCriticalTarget: "both",
		NotifyDigestTarget:   "group",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "claude-repro-10", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolClaudeGPT, OutputPrice: 10,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "gemini-repro-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolGemini, OutputPrice: 100,
	}); err != nil {
		t.Fatal(err)
	}

	// 写入上个官方 7d 周期 [2026-12-23T20:01:13Z, 2026-12-30T20:01:13Z] 的真实流水：
	// claude_gpt: override 之前 $13.39 + override 之后 $2.33 = $15.72（全周期官方消耗 39.01% => 真实隐含池容 ~$40.30）
	// gemini: 对称验证：override 之前 $500 + override 之后 $10 = $510
	if _, err := store.InsertUsageEvents(cp.ID, ikirito.ID, []scanner.UsageRecord{
		{SessionHash: "cld-pre-ov-00001", StepIndex: 1, CreatedAt: "2026-12-24T12:00:00Z", Model: "claude-repro-10", OutputTokens: 1_339_000},
		{SessionHash: "cld-post-ov-0001", StepIndex: 1, CreatedAt: "2026-12-26T12:00:00Z", Model: "claude-repro-10", OutputTokens: 233_000},
		{SessionHash: "gem-pre-ov-00001", StepIndex: 1, CreatedAt: "2026-12-24T12:00:00Z", Model: "gemini-repro-100", OutputTokens: 5_000_000},
		{SessionHash: "gem-post-ov-0001", StepIndex: 1, CreatedAt: "2026-12-26T12:00:00Z", Model: "gemini-repro-100", OutputTokens: 100_000},
	}, time.Date(2026, 12, 31, 2, 38, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	// ── 阶段 A（2026-12-30 12:29Z）：双池均处于 cycle_start_override 截断官方自然周期态 ──
	tBefore := time.Date(2026, 12, 30, 12, 29, 0, 0, time.UTC)
	clock := newTestClock(tBefore)
	store.SetNowFunc(clock.Now)
	for _, ps := range []storage.PoolSetting{
		{Pool: pricing.PoolClaudeGPT, Cap5hUSD: 25, Cap7dUSD: 50, Cap30dUSD: 200, CycleStartOverride: "2026-12-24T22:51:00Z"},
		{Pool: pricing.PoolGemini, Cap5hUSD: 600, Cap7dUSD: 2400, Cap30dUSD: 9600, CycleStartOverride: "2026-12-24T22:51:00Z"},
	} {
		if _, err := store.UpsertPoolSetting(cp.ID, ps); err != nil {
			t.Fatal(err)
		}
	}
	for _, rec := range []scanner.OfficialQuotaRecord{
		{BucketID: "3p-weekly", RemainingFraction: 0.609931, ResetTime: "2026-12-30T20:01:13Z", ObservedAt: "2026-12-30T12:19:30Z"},
		{BucketID: "3p-5h", RemainingFraction: 1.0, ResetTime: "", ObservedAt: "2026-12-30T12:19:30Z"},
		{BucketID: "gemini-weekly", RemainingFraction: 0.60, ResetTime: "2026-12-30T20:01:13Z", ObservedAt: "2026-12-30T12:19:30Z"},
		{BucketID: "gemini-5h", RemainingFraction: 1.0, ResetTime: "", ObservedAt: "2026-12-30T12:19:30Z"},
	} {
		if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, rec, storage.QuotaSourceCLI, ikirito.ID); err != nil {
			t.Fatal(err)
		}
	}

	dispA := &reproAlertCapturer{}
	eng := guard.New(store, guard.DefaultLocation(), dispA)
	eng.SetNowFunc(clock.Now)
	notifier := notify.New(store, eng, guard.DefaultLocation())
	srv := NewWithOptions(store, Options{Engine: eng, Notifier: notifier})
	srv.nowFunc = clock.Now
	ts := httptest.NewServer(srv)
	defer ts.Close()

	if _, err := eng.CheckAndAlert(cp.ID); err != nil {
		t.Fatal(err)
	}
	// 断言阶段 A：双池被 cycle_start_override 截断后，绝不把截断花费除以全周期占比持久化为畸低 cap_7d_calibrated（$5.97 / $25）
	for _, poolKey := range []string{pricing.PoolClaudeGPT, pricing.PoolGemini} {
		psA, err := store.GetPoolSetting(cp.ID, poolKey)
		if err != nil || psA == nil {
			t.Fatalf("GetPoolSetting %s: %v", poolKey, err)
		}
		if psA.Cap7dCalibrated != 0 {
			t.Fatalf("pool %s with active cycle_start_override must not persist distorted cap_7d_calibrated, got %.4f", poolKey, psA.Cap7dCalibrated)
		}
	}
	dashA := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", tokIki)
	if cldA := dashA.Team.Pools[pricing.PoolClaudeGPT]; cldA.ImpliedPoolUSD != nil || cldA.CapSource != "reference" || math.Abs(cldA.EffectiveCapUSD-50) > 0.01 || !cldA.OfficialAvailable || cldA.OfficialResetAt != "2026-12-30T20:01:13Z" {
		t.Fatalf("Phase A claude_gpt dashboard must stay reference $50 with official snapshot and real reset_time, got %+v", cldA)
	}
	if gemA := dashA.Team.Pools[pricing.PoolGemini]; gemA.ImpliedPoolUSD != nil || gemA.CapSource != "reference" || math.Abs(gemA.EffectiveCapUSD-2400) > 0.01 || !gemA.OfficialAvailable {
		t.Fatalf("Phase A gemini dashboard must stay reference $2400 with official snapshot, got %+v", gemA)
	}

	// ── 阶段 B（2026-12-31 02:38Z）：双池均自然轮转为 remaining=1.0, reset_time=""（official_rollover），旧 override 仍留存 ──
	tAfter := time.Date(2026, 12, 31, 2, 38, 0, 0, time.UTC)
	clock.Set(tAfter)
	for _, rec := range []scanner.OfficialQuotaRecord{
		{BucketID: "3p-weekly", RemainingFraction: 1.0, ResetTime: "", ObservedAt: "2026-12-31T02:28:25Z"},
		{BucketID: "3p-5h", RemainingFraction: 1.0, ResetTime: "", ObservedAt: "2026-12-31T02:28:25Z"},
		{BucketID: "gemini-weekly", RemainingFraction: 1.0, ResetTime: "", ObservedAt: "2026-12-31T02:28:25Z"},
		{BucketID: "gemini-5h", RemainingFraction: 1.0, ResetTime: "", ObservedAt: "2026-12-31T02:28:25Z"},
	} {
		if _, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, rec, storage.QuotaSourceCLI, ikirito.ID, storage.QuotaSnapshotUpsertOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	verifyHealthyPhaseB := func(label string) {
		t.Helper()
		dispB := &reproAlertCapturer{}
		eng.SetDispatcher(dispB)

		rep7, err := eng.EvaluateCarpool(cp.ID, "7d")
		if err != nil {
			t.Fatalf("%s EvaluateCarpool: %v", label, err)
		}
		for _, tc := range []struct {
			pool     string
			cap7d    float64
			cap30d   float64
			spent30d float64
		}{
			{pricing.PoolClaudeGPT, 50, 200, 15.72},
			{pricing.PoolGemini, 2400, 9600, 510},
		} {
			p7 := rep7.AllPoolSummaries[tc.pool]["7d"]
			p30 := rep7.AllPoolSummaries[tc.pool]["30d"]
			if !p7.HasOfficialSnapshot || math.Abs(p7.OfficialRemainingPct-100) > 0.01 {
				t.Fatalf("%s %s 7d must show 100%% official snapshot, got %+v", label, tc.pool, p7)
			}
			if p7.CycleStartIsOverride || p7.ResetTime != "" || p7.EffectiveCycleStart != "2026-12-30T20:01:13Z" || p7.SpentUSD != 0 {
				t.Fatalf("%s %s 7d stale override must be completely disabled with no fake ResetTime, got %+v", label, tc.pool, p7)
			}
			if math.Abs(p7.EffectiveCapUSD-tc.cap7d) > 0.01 || p7.CapSource != "reference" {
				t.Fatalf("%s %s 7d cap want $%.2f reference, got %+v", label, tc.pool, tc.cap7d, p7)
			}
			if math.Abs(p30.EffectiveCapUSD) > 0.01 || math.Abs(p30.SpentUSD-tc.spent30d) > 0.01 {
				t.Fatalf("%s %s 30d want pure stats cap=$0 spent=$%.2f, got %+v", label, tc.pool, tc.spent30d, p30)
			}
		}

		alertsB, err := eng.CheckAndAlert(cp.ID)
		if err != nil {
			t.Fatalf("%s CheckAndAlert: %v", label, err)
		}
		for _, a := range alertsB {
			if strings.HasPrefix(a.RuleKey, "member_window_quota:") {
				t.Fatalf("%s must not emit false member_window_quota alert, got %+v", label, a)
			}
		}

		ctx := context.Background()
		statusReply := notifier.HandleCommandText(ctx, "700:REPROTOK", "7001", "private", "7001", "/status")
		for _, want := range []string{
			"<b>100.0%</b> · $0.00/$25.00 (官方)",
			"<b>100.0%</b> · $0.00/$50.00 (官方)",
			"🔹 <code>30d\u00a0</code> 累计 <b>$15.72</b>",
			"<b>100.0%</b> · $0.00/$2,400 (官方)",
		} {
			if !strings.Contains(statusReply, want) {
				t.Fatalf("%s /status missing %q, got:\n%s", label, want, statusReply)
			}
		}
		for _, forbidden := range []string{"01/01 06:51", "$5.97", "$25.58", "$25.60", "$15.72/", "重置 ("} {
			if strings.Contains(statusReply, forbidden) {
				t.Fatalf("%s /status must not contain %q, got:\n%s", label, forbidden, statusReply)
			}
		}

		meReply := notifier.HandleCommandText(ctx, "700:REPROTOK", "7001", "private", "7001", "/me")
		if !strings.Contains(meReply, "🟠 <b>Claude &amp; GPT 池</b> · 🟢 正常") || !strings.Contains(meReply, "🔹 <code>30d\u00a0</code> <b>$15.72</b>") || strings.Contains(meReply, "$6.40") || strings.Contains(meReply, "$1.49") || strings.Contains(meReply, "$15.72/") {
			t.Fatalf("%s /me unexpected claude_gpt section:\n%s", label, meReply)
		}

		d7 := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", tokIki)
		d30 := fetchDashboard(t, ts.URL+"/api/dashboard?window=30d&pool=all", tokIki)
		if p := d7.Team.Pools[pricing.PoolClaudeGPT]; math.Abs(p.EffectiveCapUSD-50) > 0.01 || p.CycleStartIsOverride || !p.OfficialAvailable || p.OfficialResetAt != "" || p.EffectiveCycleStart != "2026-12-30T20:01:13Z" {
			t.Fatalf("%s /api/dashboard 7d claude_gpt mismatch: %+v", label, p)
		}
		if d30.Team.CapLabel != "近 30 天消费统计" {
			t.Fatalf("%s /api/dashboard 30d CapLabel want 近 30 天消费统计, got %q", label, d30.Team.CapLabel)
		}
		if p := d30.Team.Pools[pricing.PoolClaudeGPT]; p.CapUSD != 0 || p.EffectiveCapUSD != 0 || p.UsagePctOfCap != 0 || math.Abs(p.CostUSD-15.72) > 0.01 {
			t.Fatalf("%s /api/dashboard 30d claude_gpt must be pure stats (cap=0, cost=$15.72), got %+v", label, p)
		}
		for _, mc := range d30.Members {
			if mc.QuotaStatus != "ok" || mc.EffectiveUsedPct != 0 || mc.EffectiveCapUSD != 0 {
				t.Fatalf("%s /api/dashboard 30d member %s must have ok status & zero cap, got %+v", label, mc.Name, mc)
			}
		}
	}

	verifyHealthyPhaseB("Phase B clean")

	// ── 阶段 C（存量脏库自愈验证）：直接往 SQLite 注入线上已污染的 cap_7d_calibrated=5.968114（以及 gemini 脏值 10.0）──
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`
		UPDATE pool_settings
		SET cap_7d_calibrated = 5.9681141252885155, cap_7d_calibrated_cycle = '2026-12-30T20:01:13Z'
		WHERE carpool_id = ? AND pool = 'claude_gpt'
	`, cp.ID); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`
		UPDATE pool_settings
		SET cap_7d_calibrated = 10.0, cap_7d_calibrated_cycle = '2026-12-30T20:01:13Z'
		WHERE carpool_id = ? AND pool = 'gemini'
	`, cp.ID); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	_ = rawDB.Close()

	// 即使未手工清库，读取链路也必须自动忽略低于合理下限的存量脏值并恢复参考上限，不触发 30d 误告警
	verifyHealthyPhaseB("Phase C dirty-db self-heal")

	// 下一新周期产生真实有效消费（$4.03，官方已用 10% => liveCap=$40.30）时，持久化必须丢弃旧脏值 $5.97，不得做 EMA 污染融合
	tNext := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	clock.Set(tNext)
	if _, err := store.InsertUsageEvents(cp.ID, ikirito.ID, []scanner.UsageRecord{
		{SessionHash: "cld-new-clean-01", StepIndex: 1, CreatedAt: "2026-12-31T03:30:00Z", Model: "claude-repro-10", OutputTokens: 403_000}, // $4.03
	}, tNext); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "3p-weekly",
		RemainingFraction: 0.90,
		ResetTime:         "2027-01-07T03:30:00Z",
		ObservedAt:        "2026-12-31T03:55:00Z",
	}, storage.QuotaSourceCLI, ikirito.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CheckAndAlert(cp.ID); err != nil {
		t.Fatal(err)
	}
	psHealed, err := store.GetPoolSetting(cp.ID, pricing.PoolClaudeGPT)
	if err != nil || psHealed == nil {
		t.Fatal(err)
	}
	if math.Abs(psHealed.Cap7dCalibrated-40.30) > 0.05 || psHealed.Cap7dPrevCalibrated != 0 {
		t.Fatalf("expected clean new cycle to discard dirty $5.97 prev baseline and persist $40.30, got %+v", psHealed)
	}
}

func strPtr(s string) *string { return &s }
