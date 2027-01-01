package guard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type captureDispatcher struct {
	alerts []PendingAlert
}

func (c *captureDispatcher) SendAlert(a PendingAlert) (bool, bool, error) {
	c.alerts = append(c.alerts, a)
	return true, false, nil
}

func TestCalibrationAndRuleZeroDivisionSafety(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("测试车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "alice@gmail.com", "Alice", "", "999", storage.RoleAdmin, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	// Set member quota override to 0% to verify zero-division safety in rule evaluation
	if err := store.SetMemberQuotaOverrides(cp.ID, m.ID, []storage.MemberQuotaOverride{
		{Pool: pricing.PoolClaudeGPT, WindowKey: "7d", QuotaPct: 0},
	}); err != nil {
		t.Fatalf("SetMemberQuotaOverrides: %v", err)
	}

	now := time.Now().UTC()
	// Insert 1M output tokens of claude-opus-5-5 ($20)
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{
			SessionHash:  "abcd1234abcd1234",
			StepIndex:    1,
			CreatedAt:    now.Add(-5 * time.Minute).Format(time.RFC3339),
			Model:        "claude-opus-5-5",
			OutputTokens: 1_000_000,
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}

	// Official snapshot: 20% used => effective cap should calibrate to $20 / 0.2 = $100
	if err := store.UpsertQuotaSnapshot(cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "3p-weekly",
		RemainingFraction: 0.80,
		ResetTime:         now.Add(5 * 24 * time.Hour).Format(time.RFC3339),
		ObservedAt:        now.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("UpsertQuotaSnapshot: %v", err)
	}

	disp := &captureDispatcher{}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return now })

	rep, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}

	var claudeSummary PoolSummary
	for _, ps := range rep.Pools {
		if ps.Pool == pricing.PoolClaudeGPT {
			claudeSummary = ps
		}
	}
	if claudeSummary.CapSource != "calibrated" || math.Abs(claudeSummary.EffectiveCapUSD-100.0) > 0.01 {
		t.Fatalf("expected calibrated cap $100, got %+v", claudeSummary)
	}

	if len(rep.Members) != 1 {
		t.Fatalf("expected 1 member eval")
	}
	for _, rs := range rep.Members[0].RuleStatuses {
		if math.IsNaN(rs.UsedPct) || math.IsInf(rs.UsedPct, 0) {
			t.Fatalf("rule %s produced NaN/Inf used_pct", rs.Name)
		}
	}
}

func TestSubCentRankingNilDispatcherAndRetire(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("排序测试", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m1, _, err := store.CreateMember(cp.ID, "low@gmail.com", "Low", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m1: %v", err)
	}
	m2, _, err := store.CreateMember(cp.ID, "high@gmail.com", "High", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m2: %v", err)
	}

	now := time.Now().UTC()
	// m1: $0.001, m2: $0.002 (both round to $0.00 at cent precision, raw sort must put m2 first)
	if _, err := store.InsertUsageEvents(cp.ID, m1.ID, []scanner.UsageRecord{
		{
			SessionHash:  "sub1000000000001",
			StepIndex:    1,
			CreatedAt:    now.Add(-2 * time.Minute).Format(time.RFC3339),
			Model:        "claude-opus-5-5",
			OutputTokens: 50,
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents m1: %v", err)
	}
	if _, err := store.InsertUsageEvents(cp.ID, m2.ID, []scanner.UsageRecord{
		{
			SessionHash:  "sub2000000000001",
			StepIndex:    1,
			CreatedAt:    now.Add(-2 * time.Minute).Format(time.RFC3339),
			Model:        "claude-opus-5-5",
			OutputTokens: 100,
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents m2: %v", err)
	}

	// Seed a low-watermark snapshot so CheckAndAlert has an eligible alert to send
	if err := store.UpsertQuotaSnapshot(cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "3p-weekly",
		RemainingFraction: 0.05,
		ResetTime:         now.Add(4 * 24 * time.Hour).Format(time.RFC3339),
		ObservedAt:        now.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m2.ID); err != nil {
		t.Fatalf("UpsertQuotaSnapshot: %v", err)
	}

	// nil dispatcher must NOT claim alert cooldown rows
	engNil := New(store, DefaultLocation(), nil)
	engNil.SetNowFunc(func() time.Time { return now })
	rep, err := engNil.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}
	if len(rep.Members) != 2 || rep.Members[0].Member.ID != m2.ID || rep.Members[1].Member.ID != m1.ID {
		t.Fatalf("expected unrounded ranking m2 before m1, got %+v", rep.Members)
	}
	if _, err := engNil.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("CheckAndAlert with nil dispatcher: %v", err)
	}
	events, err := store.ListAlertEvents(cp.ID, 10)
	if err != nil {
		t.Fatalf("ListAlertEvents: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 alert claims when dispatcher is nil, got %d", len(events))
	}

	// RetireCarpool prevents subsequent async/sync evaluation and drains without deadlock while activeCount > 0
	engNil.RetireCarpool(cp.ID)
	engNil.TriggerAsyncCheck(cp.ID)
	if !engNil.isRetired(cp.ID) {
		t.Fatalf("expected carpool %d to remain marked retired", cp.ID)
	}

	// Regression (deterministic): real async goroutine hitting retired branch while sync holder keeps activeCount > 0 must NOT prematurely close drainedCh or delete state
	cp2, _, err := store.CreateCarpool("排空测试", 4)
	if err != nil {
		t.Fatalf("CreateCarpool cp2: %v", err)
	}
	eng2 := New(store, DefaultLocation(), nil)
	startedCh := make(chan struct{})
	releaseStartCh := make(chan struct{})
	exitedCh := make(chan struct{})
	eng2.asyncOnStart = func(id int64) {
		if id == cp2.ID {
			close(startedCh)
			<-releaseStartCh
		}
	}
	eng2.asyncOnExit = func(id int64) {
		if id == cp2.ID {
			close(exitedCh)
		}
	}

	if _, ok := eng2.acquireActiveCarpool(cp2.ID); !ok {
		t.Fatalf("acquireActiveCarpool cp2 failed")
	}
	eng2.TriggerAsyncCheck(cp2.ID)
	<-startedCh

	retiredDone := make(chan struct{})
	go func() {
		eng2.RetireCarpool(cp2.ID)
		close(retiredDone)
	}()

	// Wait until RetireCarpool marks st2.retired and allocates drainedCh
	deadline := time.Now().Add(2 * time.Second)
	var st2 *carpoolDispatchState
	for {
		eng2.locksMu.Lock()
		st2 = eng2.asyncState[cp2.ID]
		ready := st2 != nil && st2.retired && st2.drainedCh != nil
		eng2.locksMu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("RetireCarpool did not mark carpool %d retired in time", cp2.ID)
		}
		time.Sleep(time.Millisecond)
	}

	// Unblock real async goroutine so IT executes the retired cleanup branch while sync activeCount == 1
	close(releaseStartCh)
	select {
	case <-exitedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("real async goroutine did not exit retired branch in time")
	}

	eng2.locksMu.Lock()
	stillPresent := eng2.asyncState[cp2.ID] == st2 && st2.drainedCh != nil && st2.activeCount == 1
	eng2.locksMu.Unlock()
	if !stillPresent {
		t.Fatalf("state or drainedCh removed prematurely while activeCount == 1")
	}

	// Releasing final sync reference must complete RetireCarpool and clean up state
	eng2.releaseActiveCarpool(cp2.ID)
	select {
	case <-retiredDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("RetireCarpool deadlocked waiting for activeCount drain")
	}
	eng2.locksMu.Lock()
	_, leftover := eng2.asyncState[cp2.ID]
	eng2.locksMu.Unlock()
	if leftover {
		t.Fatalf("expected asyncState for retired carpool %d to be deleted after drain", cp2.ID)
	}

	// Verify EvaluateCarpoolContext exits promptly on canceled context
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := eng2.EvaluateCarpoolContext(cctx, cp.ID, "7d"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from EvaluateCarpoolContext, got %v", err)
	}
}

func TestMemberTelemetryHeartbeatAndPoolBreakdown(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("遥测车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	mOnline, _, err := store.CreateMember(cp.ID, "online@gmail.com", "Online", "", "", storage.RoleAdmin, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember mOnline: %v", err)
	}
	mRecent, _, err := store.CreateMember(cp.ID, "recent@gmail.com", "Recent", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember mRecent: %v", err)
	}
	mWarn, _, err := store.CreateMember(cp.ID, "warn@gmail.com", "Warn", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember mWarn: %v", err)
	}
	mNever, _, err := store.CreateMember(cp.ID, "never@gmail.com", "Never", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember mNever: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	if err := store.UpdateMemberHeartbeat(cp.ID, mOnline.ID, 0, "0.6.2", "darwin/arm64", "on***@gmail.com", "matched", 2, true, now.Add(-2*time.Minute)); err != nil {
		t.Fatalf("UpdateMemberHeartbeat mOnline: %v", err)
	}
	if err := store.UpdateMemberHeartbeat(cp.ID, mRecent.ID, 0, "0.6.2", "linux/amd64", "re***@gmail.com", "matched", 0, false, now.Add(-30*time.Minute)); err != nil {
		t.Fatalf("UpdateMemberHeartbeat mRecent: %v", err)
	}
	if err := store.UpdateMemberHeartbeat(cp.ID, mWarn.ID, 0, "0.6.2", "windows/amd64", "wa***@gmail.com", "matched", 0, false, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("UpdateMemberHeartbeat mWarn: %v", err)
	}

	if _, err := store.InsertUsageEvents(cp.ID, mOnline.ID, []scanner.UsageRecord{
		{
			SessionHash:     "tele000000000001",
			StepIndex:       1,
			CreatedAt:       now.Add(-10 * time.Minute).Format(time.RFC3339),
			Model:           "gemini-4-neon-high",
			InputTokens:     1000,
			CacheReadTokens: 3000,
			OutputTokens:    500,
		},
		{
			SessionHash:     "tele000000000002",
			StepIndex:       1,
			CreatedAt:       now.Add(-8 * time.Minute).Format(time.RFC3339),
			Model:           "claude-opus-5-5",
			InputTokens:     2000,
			CacheReadTokens: 2000,
			OutputTokens:    1000,
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents mOnline: %v", err)
	}

	eng := New(store, DefaultLocation(), nil)
	eng.SetNowFunc(func() time.Time { return now })
	rep, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}

	byID := make(map[int64]MemberEvaluation, len(rep.Members))
	for _, me := range rep.Members {
		byID[me.Member.ID] = me
	}

	onlineEval := byID[mOnline.ID]
	if onlineEval.HeartbeatStatus != "online" || !onlineEval.Online {
		t.Fatalf("expected mOnline online, got status=%q online=%v", onlineEval.HeartbeatStatus, onlineEval.Online)
	}
	if byID[mRecent.ID].HeartbeatStatus != "recent" || byID[mRecent.ID].Online {
		t.Fatalf("expected mRecent recent/offline, got status=%q online=%v", byID[mRecent.ID].HeartbeatStatus, byID[mRecent.ID].Online)
	}
	if byID[mWarn.ID].HeartbeatStatus != "offline_warn" {
		t.Fatalf("expected mWarn offline_warn, got %q", byID[mWarn.ID].HeartbeatStatus)
	}
	if byID[mNever.ID].HeartbeatStatus != "never" {
		t.Fatalf("expected mNever never, got %q", byID[mNever.ID].HeartbeatStatus)
	}

	if onlineEval.InputTokens != 3000 || onlineEval.CacheReadTokens != 5000 || onlineEval.OutputTokens != 1500 || onlineEval.EventCount != 2 {
		t.Fatalf("unexpected telemetry totals: %+v", onlineEval)
	}
	if math.Abs(onlineEval.CacheHitRate-62.5) > 0.01 {
		t.Fatalf("expected cache hit rate 62.5, got %v", onlineEval.CacheHitRate)
	}
	if math.Abs(onlineEval.ShareBenchmarkPct-25.0) > 0.01 {
		t.Fatalf("expected share_benchmark_pct 25, got %v", onlineEval.ShareBenchmarkPct)
	}
	if math.Abs(onlineEval.TeamSharePct-100.0) > 0.01 {
		t.Fatalf("expected team_share_pct 100, got %v", onlineEval.TeamSharePct)
	}
	gemTele := onlineEval.PoolTelemetry[pricing.PoolGemini]
	if gemTele.EventCount != 1 || gemTele.InputTokens != 1000 || gemTele.CacheReadTokens != 3000 || math.Abs(gemTele.CacheHitRate-75.0) > 0.01 {
		t.Fatalf("unexpected gemini pool telemetry: %+v", gemTele)
	}
	claTele := onlineEval.PoolTelemetry[pricing.PoolClaudeGPT]
	if claTele.EventCount != 1 || claTele.InputTokens != 2000 || claTele.CacheReadTokens != 2000 || math.Abs(claTele.CacheHitRate-50.0) > 0.01 {
		t.Fatalf("unexpected claude_gpt pool telemetry: %+v", claTele)
	}
	if len(onlineEval.TopModels) != 2 {
		t.Fatalf("expected 2 top models, got %d", len(onlineEval.TopModels))
	}
	for _, md := range onlineEval.TopModels {
		if md.Pool != pricing.PoolGemini && md.Pool != pricing.PoolClaudeGPT {
			t.Fatalf("unexpected model pool: %+v", md)
		}
		if md.EventCount != 1 {
			t.Fatalf("expected event_count=1 for %+v", md)
		}
	}
}

func TestFormatResetCountdown(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		iso  string
		want string
	}{
		{"empty", "   ", "未知"},
		{"invalid", "not-a-date", "not-a-date"},
		{"past", now.Add(-time.Second).Format(time.RFC3339), "即将重置"},
		{"zero", now.Format(time.RFC3339), "即将重置"},
		{"30s", now.Add(30 * time.Second).Format(time.RFC3339), "不足1分钟后"},
		{"41m", now.Add(41 * time.Minute).Format(time.RFC3339), "41分钟后"},
		{"exact 2h", now.Add(2 * time.Hour).Format(time.RFC3339), "2小时后"},
		{"1h 41m", now.Add(time.Hour + 41*time.Minute).Format(time.RFC3339), "1小时 41分钟后"},
		{"exact 3d", now.Add(72 * time.Hour).Format(time.RFC3339), "3天后"},
		{"3d 15h", now.Add((72 + 15) * time.Hour).Format(time.RFC3339), "3天 15小时后"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatResetCountdown(tc.iso, now); got != tc.want {
				t.Fatalf("formatResetCountdown(%q) = %q, want %q", tc.iso, got, tc.want)
			}
		})
	}
}

func TestTodayDailyQuotaOneSeventhOfWeekly(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("日均配额测试", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "bob@gmail.com", "Bob", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	if err := store.SetMemberQuotaOverrides(cp.ID, m.ID, []storage.MemberQuotaOverride{
		{Pool: pricing.PoolClaudeGPT, WindowKey: "7d", QuotaPct: 50},
	}); err != nil {
		t.Fatalf("SetMemberQuotaOverrides: %v", err)
	}

	loc := DefaultLocation()
	now := time.Now().UTC()
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc).UTC()
	eventAt := todayStart
	if now.Sub(todayStart) >= time.Minute {
		eventAt = now.Add(-time.Minute)
	}
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{
			SessionHash:  "todaytest00000001",
			StepIndex:    1,
			CreatedAt:    eventAt.Format(time.RFC3339),
			Model:        "claude-opus-5-5",
			OutputTokens: 1_000_000,
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}
	if err := store.UpsertQuotaSnapshot(cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "3p-weekly",
		RemainingFraction: 0.80,
		ResetTime:         now.Add(5 * 24 * time.Hour).Format(time.RFC3339),
		ObservedAt:        now.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("UpsertQuotaSnapshot: %v", err)
	}

	disp := &captureDispatcher{}
	eng := New(store, loc, disp)
	eng.SetNowFunc(func() time.Time { return now })

	rep, err := eng.EvaluateCarpool(cp.ID, "today")
	if err != nil {
		t.Fatalf("EvaluateCarpool today: %v", err)
	}

	gemToday := rep.AllPoolSummaries[pricing.PoolGemini]["today"]
	gem7d := rep.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if gemToday.HasOfficialSnapshot {
		t.Fatalf("expected gemini today HasOfficialSnapshot=false, got true")
	}
	if gemToday.CapSource != "reference" ||
		math.Abs(gemToday.ReferenceCapUSD-gem7d.ReferenceCapUSD) > 0.01 ||
		math.Abs(gemToday.rawEffectiveCapUSD-gem7d.rawEffectiveCapUSD) > 0.01 {
		t.Fatalf("expected uncalibrated gemini today cap = 7d cap, got today=%+v 7d=%+v", gemToday, gem7d)
	}

	claToday := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["today"]
	cla7d := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	if claToday.HasOfficialSnapshot {
		t.Fatalf("expected claude today HasOfficialSnapshot=false, got true")
	}
	if claToday.CapSource != "calibrated" ||
		math.Abs(claToday.ReferenceCapUSD-cla7d.ReferenceCapUSD) > 0.01 ||
		math.Abs(claToday.rawEffectiveCapUSD-cla7d.rawEffectiveCapUSD) > 0.01 {
		t.Fatalf("expected calibrated claude today cap = 7d cap, got today=%+v 7d=%+v", claToday, cla7d)
	}

	var foundToday bool
	var cap7d, capToday float64
	for _, q := range rep.Members[0].Quotas {
		if q.Pool == pricing.PoolClaudeGPT && q.WindowKey == "7d" {
			cap7d = q.CapUSD
		}
		if q.Pool == pricing.PoolClaudeGPT && q.WindowKey == "today" {
			foundToday = true
			capToday = q.CapUSD
			if q.QuotaSource != "override" || math.Abs(q.QuotaPct-50.0) > 0.01 {
				t.Fatalf("expected today to inherit 7d override 50%%, got %+v", q)
			}
			if q.SpentUSD <= 0 || q.CapUSD <= 0 || math.Abs(q.UsedPct-40.0) > 0.1 || q.Status != "ok" {
				t.Fatalf("expected today quota to reference 7d cap (40%%) with status ok, got %+v", q)
			}
		}
	}
	if !foundToday || math.Abs(capToday-cap7d) > 0.05 {
		t.Fatalf("expected member today cap = 7d cap (found=%v capToday=%.2f cap7d=%.2f)", foundToday, capToday, cap7d)
	}

	// 即使单日消费超过 7d 配额 100%，today 的 Status 也必须恒为 ok（绝不标 warn/critical）
	if err := store.SetMemberQuotaOverrides(cp.ID, m.ID, []storage.MemberQuotaOverride{
		{Pool: pricing.PoolClaudeGPT, WindowKey: "7d", QuotaPct: 50},
		{Pool: pricing.PoolGemini, WindowKey: "7d", QuotaPct: 1}, // 1% of $2400 = $24
	}); err != nil {
		t.Fatalf("SetMemberQuotaOverrides gemini 1%%: %v", err)
	}
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{
			SessionHash:  "todaytest00000002",
			StepIndex:    1,
			CreatedAt:    eventAt.Format(time.RFC3339),
			Model:        "gemini-4-carbon-high",
			OutputTokens: 500_000, // $30 > $24 (125% of member 7d cap)
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents gemini over 100%%: %v", err)
	}
	repOver, err := eng.EvaluateCarpool(cp.ID, "today")
	if err != nil {
		t.Fatalf("EvaluateCarpool today over: %v", err)
	}
	for _, q := range repOver.Members[0].Quotas {
		if q.Pool == pricing.PoolGemini && q.WindowKey == "today" {
			if q.UsedPct < 100 || q.Status != "ok" {
				t.Fatalf("expected today quota status always ok even at >=100%% of 7d cap, got %+v", q)
			}
		}
	}

	rules, err := store.ListLimitRules(cp.ID)
	if err != nil {
		t.Fatalf("ListLimitRules: %v", err)
	}
	var calDayRuleID int64
	for _, r := range rules {
		if r.Enabled && r.Pool == pricing.PoolClaudeGPT && r.WindowType == "calendar_day" {
			calDayRuleID = r.ID
			break
		}
	}
	if calDayRuleID == 0 {
		t.Fatalf("expected seeded enabled claude_gpt calendar_day rule")
	}
	wantCalDayKey := fmt.Sprintf("custom_limit_rule:%d:%d:critical", calDayRuleID, m.ID)

	if _, err := eng.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("CheckAndAlert: %v", err)
	}
	sawCustomRuleAlert := false
	for _, a := range disp.alerts {
		if containsSubstr(a.RuleKey, "member_window_quota:") && containsSubstr(a.RuleKey, ":today:") {
			t.Fatalf("unexpected default today quota alert emitted: %s", a.RuleKey)
		}
		if a.RuleKey == wantCalDayKey {
			sawCustomRuleAlert = true
		}
	}
	if !sawCustomRuleAlert {
		t.Fatalf("expected exact custom calendar_day rule alert %q, got alerts=%+v", wantCalDayKey, disp.alerts)
	}
}

func TestInferredPlanNameThresholds(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name       string
		outputToks int64
		wantCapUSD float64
		wantPlan   string
		wantSrc    string
	}{
		{"ultra exact 250", 62_500_000, 250.0, "Google AI Ultra（推算）", "inferred"},
		{"pro just below 250", 62_250_000, 249.0, "Google AI Pro（推算）", "inferred"},
		{"pro exact 40", 10_000_000, 40.0, "Google AI Pro（推算）", "inferred"},
		{"empty just below 40", 9_750_000, 39.0, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := storage.OpenServerStore(":memory:")
			if err != nil {
				t.Fatalf("OpenServerStore: %v", err)
			}
			defer store.Close()
			cp, _, err := store.CreateCarpool(tc.name, 4)
			if err != nil {
				t.Fatalf("CreateCarpool: %v", err)
			}
			// Seed exact $1.00 / 1M output token price for deterministic boundary math (25% used => cap = 4 * spend)
			if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
				ModelPattern: "gemini-boundary-test",
				MatchType:    pricing.MatchTypeExact,
				Pool:         pricing.PoolGemini,
				OutputPrice:  1.0,
			}); err != nil {
				t.Fatalf("UpsertPricing: %v", err)
			}
			m, _, err := store.CreateMember(cp.ID, "u@gmail.com", "U", "", "", storage.RoleMember, 1, -1, -1)
			if err != nil {
				t.Fatalf("CreateMember: %v", err)
			}
			if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
				{
					SessionHash:  "planinfer00000001",
					StepIndex:    1,
					CreatedAt:    now.Add(-5 * time.Minute).Format(time.RFC3339),
					Model:        "gemini-boundary-test",
					OutputTokens: tc.outputToks,
				},
			}, now); err != nil {
				t.Fatalf("InsertUsageEvents: %v", err)
			}
			if err := store.UpsertQuotaSnapshot(cp.ID, scanner.OfficialQuotaRecord{
				BucketID:          "gemini-weekly",
				RemainingFraction: 0.75,
				ResetTime:         now.Add(5 * 24 * time.Hour).Format(time.RFC3339),
				ObservedAt:        now.Format(time.RFC3339),
			}, storage.QuotaSourceCLI, m.ID); err != nil {
				t.Fatalf("UpsertQuotaSnapshot: %v", err)
			}
			eng := New(store, DefaultLocation(), nil)
			eng.SetNowFunc(func() time.Time { return now })
			rep, err := eng.EvaluateCarpool(cp.ID, "7d")
			if err != nil {
				t.Fatalf("EvaluateCarpool: %v", err)
			}
			gotCap := rep.AllPoolSummaries[pricing.PoolGemini]["7d"].EffectiveCapUSD
			if math.Abs(gotCap-tc.wantCapUSD) > 0.001 {
				t.Fatalf("%s: got cap=%.4f, want cap=%.4f", tc.name, gotCap, tc.wantCapUSD)
			}
			if rep.ResolvedPlanName != tc.wantPlan || rep.PlanSource != tc.wantSrc {
				t.Fatalf("%s: got plan=%q src=%q, want plan=%q src=%q", tc.name, rep.ResolvedPlanName, rep.PlanSource, tc.wantPlan, tc.wantSrc)
			}
		})
	}
}

func containsSubstr(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

type personalCaptureDispatcher struct {
	teamAlerts     []PendingAlert
	personalAlerts []struct {
		member storage.Member
		alert  PendingAlert
	}
}

func (p *personalCaptureDispatcher) SendAlert(a PendingAlert) (bool, bool, error) {
	p.teamAlerts = append(p.teamAlerts, a)
	return true, false, nil
}

func (p *personalCaptureDispatcher) SendPersonalAlert(m storage.Member, a PendingAlert) (bool, bool, error) {
	p.personalAlerts = append(p.personalAlerts, struct {
		member storage.Member
		alert  PendingAlert
	}{member: m, alert: a})
	return true, false, nil
}

func TestPersonalAlertLaneIsolationMuteAndAdminDedup(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("DM测试车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	mA, _, err := store.CreateMember(cp.ID, "a@example.com", "Alice", "", "1001", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember mA: %v", err)
	}
	mB, _, err := store.CreateMember(cp.ID, "b@example.com", "Bob", "", "1002", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember mB: %v", err)
	}
	mAdmin, _, err := store.CreateMember(cp.ID, "admin@example.com", "Admin", "", "9999", storage.RoleAdmin, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember mAdmin: %v", err)
	}
	// Pure personal DM mode: enabled=true, no group chat, warn target none, team muted
	now := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC) // 14:00 CST (outside quiet hours)
	teamMute := now.Add(2 * time.Hour).Format(time.RFC3339)
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:              true,
		NotifyWarnTarget:     "none",
		NotifyCriticalTarget: "admin",
		AdminChatID:          "9999",
		SilentStartHour:      23,
		SilentEndHour:        8,
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}
	if err := store.UpdateTelegramMutedUntil(cp.ID, teamMute); err != nil {
		t.Fatalf("UpdateTelegramMutedUntil: %v", err)
	}

	disp := &personalCaptureDispatcher{}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return now })

	tgCfg, _ := store.GetTelegramConfigRaw(cp.ID)
	members := []storage.Member{*mA, *mB, *mAdmin}

	// 1. Team muted does NOT block personal DM for mA quota alert; mB must NOT receive it
	eng.dispatchWithPolicy(cp.ID, tgCfg, PendingAlert{
		CarpoolID: cp.ID,
		MemberID:  mA.ID,
		RuleKey:   fmt.Sprintf("member_window_quota:%d:gemini:7d:warn", mA.ID),
		Severity:  "warn",
		Title:     "Alice warn",
		Message:   "quota",
		Cooldown:  time.Hour,
	}, members, now)
	if len(disp.teamAlerts) != 0 {
		t.Fatalf("expected team muted to suppress team alert, got %d", len(disp.teamAlerts))
	}
	if len(disp.personalAlerts) != 1 || disp.personalAlerts[0].member.ID != mA.ID {
		t.Fatalf("expected only mA to receive quota DM, got %+v", disp.personalAlerts)
	}

	// 2. unreported_gap & unknown_model NEVER DM members
	disp.personalAlerts = nil
	eng.dispatchWithPolicy(cp.ID, tgCfg, PendingAlert{
		CarpoolID: cp.ID,
		RuleKey:   "unreported_gap:gemini:7d",
		Severity:  "warn",
		Title:     "gap",
		Cooldown:  time.Hour,
	}, members, now)
	eng.dispatchWithPolicy(cp.ID, tgCfg, PendingAlert{
		CarpoolID: cp.ID,
		RuleKey:   "unknown_model:foo",
		Severity:  "info",
		Title:     "unknown",
		Cooldown:  time.Hour,
	}, members, now)
	if len(disp.personalAlerts) != 0 {
		t.Fatalf("expected zero personal DMs for gap/unknown_model, got %+v", disp.personalAlerts)
	}

	// 3. Unmute team and verify admin dedup for pool_low_watermark critical
	_ = store.UpdateTelegramMutedUntil(cp.ID, "")
	tgCfg, _ = store.GetTelegramConfigRaw(cp.ID)
	disp.teamAlerts = nil
	disp.personalAlerts = nil
	// Mute mB personally
	mBMute := now.Add(2 * time.Hour).Format(time.RFC3339)
	mBUpdated, err := store.UpdateMemberTGPrefsContext(context.Background(), cp.ID, mB.ID, true, true, true, &mBMute)
	if err != nil {
		t.Fatalf("mute mB: %v", err)
	}
	members = []storage.Member{*mA, *mBUpdated, *mAdmin}
	eng.dispatchWithPolicy(cp.ID, tgCfg, PendingAlert{
		CarpoolID: cp.ID,
		RuleKey:   "pool_low_watermark:gemini:7d:10",
		Severity:  "critical",
		Title:     "pool low",
		Cooldown:  time.Hour,
	}, members, now)
	if len(disp.teamAlerts) != 1 {
		t.Fatalf("expected 1 team alert to admin, got %d", len(disp.teamAlerts))
	}
	// mAdmin deduped, mB personally muted (even critical!), ONLY mA receives DM
	if len(disp.personalAlerts) != 1 || disp.personalAlerts[0].member.ID != mA.ID {
		t.Fatalf("expected only mA to receive pool_low DM, got %+v", disp.personalAlerts)
	}
}

type receiptCaptureDispatcher struct {
	sentChatsFunc  func(a PendingAlert) ([]string, bool, error)
	teamCalls      int
	personalAlerts []struct {
		member storage.Member
		alert  PendingAlert
	}
}

func (r *receiptCaptureDispatcher) SendAlert(a PendingAlert) (bool, bool, error) {
	sc, sk, err := r.SendAlertWithReceipts(a)
	return len(sc) > 0, sk, err
}

func (r *receiptCaptureDispatcher) SendAlertWithReceipts(a PendingAlert) ([]string, bool, error) {
	r.teamCalls++
	if r.sentChatsFunc != nil {
		return r.sentChatsFunc(a)
	}
	return nil, true, nil
}

func (r *receiptCaptureDispatcher) SendPersonalAlert(m storage.Member, a PendingAlert) (bool, bool, error) {
	r.personalAlerts = append(r.personalAlerts, struct {
		member storage.Member
		alert  PendingAlert
	}{member: m, alert: a})
	return true, false, nil
}

func TestReceiptAlertDispatcherAdminDedupScenarios(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, _ := store.CreateCarpool("回执去重车队", 4)
	mAdmin, _, _ := store.CreateMember(cp.ID, "admin@example.com", "Admin", "", "9999", storage.RoleAdmin, 1, -1, -1)
	now := time.Date(2026, 5, 1, 6, 0, 0, 0, time.UTC)

	_, _ = store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:              true,
		NotifyWarnTarget:     "both",
		NotifyCriticalTarget: "both",
		AdminChatID:          "9999",
		GroupChatID:          "-1001",
		SilentStartHour:      23,
		SilentEndHour:        8,
	})
	tgCfg, _ := store.GetTelegramConfigRaw(cp.ID)
	members := []storage.Member{*mAdmin}

	// Scenario 1: target == "both", ONLY group succeeded -> admin DM must still be delivered
	disp1 := &receiptCaptureDispatcher{
		sentChatsFunc: func(a PendingAlert) ([]string, bool, error) {
			return []string{"-1001"}, false, nil
		},
	}
	eng1 := New(store, DefaultLocation(), disp1)
	eng1.SetNowFunc(func() time.Time { return now })
	eng1.dispatchWithPolicy(cp.ID, tgCfg, PendingAlert{
		CarpoolID: cp.ID,
		MemberID:  mAdmin.ID,
		RuleKey:   "member_window_quota:1:gemini:7d:warn",
		Severity:  "warn",
		Title:     "group only",
		Cooldown:  time.Hour,
	}, members, now)
	if len(disp1.personalAlerts) != 1 || disp1.personalAlerts[0].member.ID != mAdmin.ID {
		t.Fatalf("scenario 1: expected admin DM when only group succeeded, got %+v", disp1.personalAlerts)
	}

	// Scenario 2: actual admin delivery via production CheckAndAlert + repeat CheckAndAlert within cooldown -> zero duplicate DM
	if _, err := store.InsertUsageEvents(cp.ID, mAdmin.ID, []scanner.UsageRecord{
		{
			SessionHash:  "dedup1234567890",
			StepIndex:    1,
			CreatedAt:    now.Add(-5 * time.Minute).Format(time.RFC3339),
			Model:        "claude-opus-5-5",
			OutputTokens: 2_000_000,
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents scenario 2: %v", err)
	}
	disp2 := &receiptCaptureDispatcher{
		sentChatsFunc: func(a PendingAlert) ([]string, bool, error) {
			return []string{"-1001", "9999"}, false, nil
		},
	}
	eng2 := New(store, DefaultLocation(), disp2)
	eng2.SetNowFunc(func() time.Time { return now })
	if _, err := eng2.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("scenario 2 first CheckAndAlert: %v", err)
	}
	if len(disp2.personalAlerts) != 0 {
		t.Fatalf("scenario 2 first CheckAndAlert: expected zero duplicate DMs for admin, got %+v", disp2.personalAlerts)
	}
	eng2.SetNowFunc(func() time.Time { return now.Add(5 * time.Minute) })
	if _, err := eng2.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("scenario 2 repeat CheckAndAlert: %v", err)
	}
	if len(disp2.personalAlerts) != 0 {
		t.Fatalf("scenario 2 repeat CheckAndAlert: suppression receipt must block duplicate DM, got %+v", disp2.personalAlerts)
	}

	// Scenario 3: overlapping cooldown window
	// 06:00 personal DM while team muted -> 06:10 team unmuted & admin delivered (advances dedup sent_at to 06:10)
	// -> 07:05 (between 07:00 DM expiry and 07:10 team expiry): ZERO DM and ZERO team send
	t0 := time.Date(2026, 5, 2, 6, 0, 0, 0, time.UTC)
	_ = store.UpdateTelegramMutedUntil(cp.ID, t0.Add(5*time.Minute).Format(time.RFC3339))
	tgMuted, _ := store.GetTelegramConfigRaw(cp.ID)
	disp3 := &receiptCaptureDispatcher{
		sentChatsFunc: func(a PendingAlert) ([]string, bool, error) {
			return []string{"9999"}, false, nil
		},
	}
	eng3 := New(store, DefaultLocation(), disp3)
	alert3 := PendingAlert{
		CarpoolID: cp.ID,
		RuleKey:   "pool_low_watermark:gemini:7d:20",
		Severity:  "warn",
		Title:     "pool low",
		Cooldown:  time.Hour,
	}
	// 06:00 muted: 0 team calls, 1 personal DM
	eng3.dispatchWithPolicy(cp.ID, tgMuted, alert3, members, t0)
	if disp3.teamCalls != 0 || len(disp3.personalAlerts) != 1 {
		t.Fatalf("scenario 3 @06:00: expected 0 team calls & 1 DM, got team=%d dm=%d", disp3.teamCalls, len(disp3.personalAlerts))
	}
	// 06:10 unmuted: admin delivered, advances dmKey sent_at to 06:10
	_ = store.UpdateTelegramMutedUntil(cp.ID, "")
	tgUnmuted, _ := store.GetTelegramConfigRaw(cp.ID)
	eng3.dispatchWithPolicy(cp.ID, tgUnmuted, alert3, members, t0.Add(10*time.Minute))
	if disp3.teamCalls != 1 || len(disp3.personalAlerts) != 1 {
		t.Fatalf("scenario 3 @06:10: expected team call=1 & dm=1, got team=%d dm=%d", disp3.teamCalls, len(disp3.personalAlerts))
	}
	// 07:05 (65m after 06:00 DM, 55m after 06:10 admin delivery): ZERO team calls & ZERO new DMs
	eng3.dispatchWithPolicy(cp.ID, tgUnmuted, alert3, members, t0.Add(65*time.Minute))
	if disp3.teamCalls != 1 || len(disp3.personalAlerts) != 1 {
		t.Fatalf("scenario 3 @07:05: expected 0 new team calls & 0 new DMs, got team=%d dm=%d", disp3.teamCalls, len(disp3.personalAlerts))
	}
}

func TestUsageAdjustmentsCalibrationWindowIsolationAndExpiry(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("校准测试车队", 2)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	alice, _, err := store.CreateMember(cp.ID, "alice@gmail.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember alice: %v", err)
	}
	bob, _, err := store.CreateMember(cp.ID, "bob@gmail.com", "Bob", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember bob: %v", err)
	}

	loc := DefaultLocation()
	// Use 4 days ago so initial snapshots and nextNow (resetAt + 1h) stay strictly in the past relative to wall clock
	now := time.Now().UTC().Add(-4 * 24 * time.Hour).Truncate(time.Second)
	resetAt := now.Add(3 * 24 * time.Hour)
	cycleStart := resetAt.Add(-7 * 24 * time.Hour)
	obsAt := now.Add(-5 * time.Minute)
	prevObsAt := now.Add(-2 * time.Hour)

	// Official gemini-weekly snapshot: remaining 60% (used 40%)
	if err := store.UpsertQuotaSnapshot(cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.70,
		ResetTime:         resetAt.Format(time.RFC3339),
		ObservedAt:        prevObsAt.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, bob.ID); err != nil {
		t.Fatalf("UpsertQuotaSnapshot prev: %v", err)
	}
	if err := store.UpsertQuotaSnapshot(cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.60,
		ResetTime:         resetAt.Format(time.RFC3339),
		ObservedAt:        obsAt.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, bob.ID); err != nil {
		t.Fatalf("UpsertQuotaSnapshot cur: %v", err)
	}

	// gemini-4-carbon output price = $60 / 1M tokens -> 1M output tokens = $60
	// Alice real usage: $200 (200/60 M output at now - 2d)
	// Bob real usage: $400 (400/60 M output at now - 2d)
	// Wait use exact integer tokens with gemini-4-carbon input=$12/1M, output=$60/1M:
	// 10_000_000 input ($120) + 1_333_333? Simpler: use custom model price $100/1M output!
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern:   "gemini-test-100",
		MatchType:      pricing.MatchTypeExact,
		Pool:           pricing.PoolGemini,
		InputPrice:     0,
		CacheReadPrice: 0,
		OutputPrice:    100,
	}); err != nil {
		t.Fatalf("UpsertPricing: %v", err)
	}
	if _, err := store.InsertUsageEvents(cp.ID, alice.ID, []scanner.UsageRecord{
		{
			SessionHash:  "adj_alice_000001",
			StepIndex:    1,
			CreatedAt:    now.Add(-2 * 24 * time.Hour).Format(time.RFC3339),
			Model:        "gemini-test-100",
			OutputTokens: 2_000_000, // $200
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents alice: %v", err)
	}
	if _, err := store.InsertUsageEvents(cp.ID, bob.ID, []scanner.UsageRecord{
		{
			SessionHash:  "adj_bob_00000001",
			StepIndex:    1,
			CreatedAt:    now.Add(-2 * 24 * time.Hour).Format(time.RFC3339),
			Model:        "gemini-test-100",
			OutputTokens: 4_000_000, // $400
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents bob: %v", err)
	}

	eng := New(store, loc, nil)
	eng.SetNowFunc(func() time.Time { return now })

	// 1. Before adjustment: team=$600, offUsed=0.40 => calibrated cap = $1500, bob seat cap = $750
	rep0, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool before: %v", err)
	}
	gem7d0 := rep0.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if math.Abs(gem7d0.EffectiveCapUSD-1500) > 0.01 || gem7d0.CapSource != "calibrated" {
		t.Fatalf("expected initial calibrated cap $1500, got %+v", gem7d0)
	}
	gapBefore := gem7d0.UnreportedGapPct

	// 2. Resolve 7d adjustment anchor (fixed cycle) -> cycleStart + 10m
	anchor7d, err := eng.ResolveAdjustmentAnchorContext(context.Background(), cp.ID, alice.ID, pricing.PoolGemini, "7d")
	if err != nil {
		t.Fatalf("ResolveAdjustmentAnchorContext 7d: %v", err)
	}
	wantEff := cycleStart.Add(10 * time.Minute)
	if !anchor7d.DefaultEffectiveAt.Equal(wantEff) {
		t.Fatalf("expected fixed-cycle anchor %v, got %v", wantEff, anchor7d.DefaultEffectiveAt)
	}
	if math.Abs(anchor7d.CurrentSpentUSD-200) > 0.01 {
		t.Fatalf("expected alice current 7d spent $200, got %v", anchor7d.CurrentSpentUSD)
	}

	// 3. Add +$200 adjustment for Alice at anchor7d.DefaultEffectiveAt
	adj, err := store.CreateUsageAdjustment(cp.ID, alice.ID, pricing.PoolGemini, 200, anchor7d.DefaultEffectiveAt, "补录旧版记录", now)
	if err != nil {
		t.Fatalf("CreateUsageAdjustment +200: %v", err)
	}
	rep1, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool after +200: %v", err)
	}
	gem7d1 := rep1.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if math.Abs(gem7d1.SpentUSD-800) > 0.01 || math.Abs(gem7d1.ManualAdjustmentUSD-200) > 0.01 {
		t.Fatalf("expected pool spent=$800 adj=$200, got %+v", gem7d1)
	}
	if math.Abs(gem7d1.EffectiveCapUSD-2000) > 0.01 {
		t.Fatalf("expected recalibrated cap $2000, got %+v", gem7d1)
	}
	if math.Abs(gem7d1.UnreportedGapPct-gapBefore) > 0.01 {
		t.Fatalf("adjustment must NOT pollute unreported gap: before=%.2f after=%.2f", gapBefore, gem7d1.UnreportedGapPct)
	}
	if len(rep1.UnconfiguredModels) != 0 {
		t.Fatalf("adjustment must NOT pollute unconfigured models: %+v", rep1.UnconfiguredModels)
	}
	var aliceEval, bobEval *MemberEvaluation
	for i := range rep1.Members {
		if rep1.Members[i].Member.ID == alice.ID {
			aliceEval = &rep1.Members[i]
		}
		if rep1.Members[i].Member.ID == bob.ID {
			bobEval = &rep1.Members[i]
		}
	}
	if aliceEval == nil || bobEval == nil {
		t.Fatalf("missing member evaluations")
	}
	if math.Abs(aliceEval.GeminiSpent-400) > 0.01 || math.Abs(aliceEval.ManualAdjustmentUSD-200) > 0.01 || aliceEval.EventCount != 1 || aliceEval.OutputTokens != 2_000_000 {
		t.Fatalf("unexpected alice eval after +200: %+v", aliceEval)
	}
	if len(aliceEval.TopModels) != 1 || math.Abs(aliceEval.TopModels[0].SpentUSD-200) > 0.01 {
		t.Fatalf("adjustment must NOT pollute TopModels: %+v", aliceEval.TopModels)
	}
	var bobGem7dCap float64
	for _, q := range bobEval.Quotas {
		if q.Pool == pricing.PoolGemini && q.WindowKey == "7d" {
			bobGem7dCap = q.CapUSD
		}
	}
	if math.Abs(bobGem7dCap-1000) > 0.01 {
		t.Fatalf("expected bob 7d cap raised to $1000, got %.2f", bobGem7dCap)
	}

	// Verify 5h and today are NOT polluted
	rep5h, _ := eng.EvaluateCarpool(cp.ID, "5h")
	if rep5h.AllPoolSummaries[pricing.PoolGemini]["5h"].SpentUSD != 0 {
		t.Fatalf("expected 5h spent=0, got %+v", rep5h.AllPoolSummaries[pricing.PoolGemini]["5h"])
	}
	repToday, _ := eng.EvaluateCarpool(cp.ID, "today")
	if repToday.AllPoolSummaries[pricing.PoolGemini]["today"].SpentUSD != 0 {
		t.Fatalf("expected today spent=0, got %+v", repToday.AllPoolSummaries[pricing.PoolGemini]["today"])
	}

	// 4. Subsequent real usage ($12) continues billing on top of $400 -> $412
	if _, err := store.InsertUsageEvents(cp.ID, alice.ID, []scanner.UsageRecord{
		{
			SessionHash:  "adj_alice_000002",
			StepIndex:    1,
			CreatedAt:    now.Add(-1 * time.Minute).Format(time.RFC3339),
			Model:        "gemini-test-100",
			OutputTokens: 120_000, // $12
		},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents alice +12: %v", err)
	}
	repCont, _ := eng.EvaluateCarpool(cp.ID, "7d")
	for _, me := range repCont.Members {
		if me.Member.ID == alice.ID && math.Abs(me.GeminiSpent-412) > 0.01 {
			t.Fatalf("expected alice continuous spend $412, got %.2f", me.GeminiSpent)
		}
	}

	// 5. Negative adjustment clamping: -$999 clamps Alice to $0 without lowering Bob ($400)
	negAdj, err := store.CreateUsageAdjustment(cp.ID, alice.ID, pricing.PoolGemini, -999, anchor7d.DefaultEffectiveAt, "极端扣减", now)
	if err != nil {
		t.Fatalf("CreateUsageAdjustment -999: %v", err)
	}
	repNeg, _ := eng.EvaluateCarpool(cp.ID, "7d")
	gemNeg := repNeg.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if math.Abs(gemNeg.SpentUSD-400) > 0.01 {
		t.Fatalf("expected negative clamp to keep pool spent at Bob's $400, got %.2f", gemNeg.SpentUSD)
	}
	for _, me := range repNeg.Members {
		if me.Member.ID == alice.ID && me.GeminiSpent != 0 {
			t.Fatalf("expected alice clamped to $0, got %.2f", me.GeminiSpent)
		}
		if me.Member.ID == bob.ID && math.Abs(me.GeminiSpent-400) > 0.01 {
			t.Fatalf("expected bob unaffected at $400, got %.2f", me.GeminiSpent)
		}
	}
	_ = store.DeleteUsageAdjustment(cp.ID, negAdj.ID)
	_ = store.DeleteUsageAdjustment(cp.ID, adj.ID)

	// 6. Advance clock past reset_time -> old cycle adjustment automatically expires
	if _, err := store.CreateUsageAdjustment(cp.ID, alice.ID, pricing.PoolGemini, 200, anchor7d.DefaultEffectiveAt, "旧周期校准", now); err != nil {
		t.Fatalf("CreateUsageAdjustment old cycle: %v", err)
	}
	nextNow := resetAt.Add(time.Hour)
	eng.SetNowFunc(func() time.Time { return nextNow })
	repNext, _ := eng.EvaluateCarpool(cp.ID, "7d")
	gemNext := repNext.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if gemNext.ManualAdjustmentUSD != 0 || math.Abs(gemNext.SpentUSD-612) > 0.01 {
		t.Fatalf("expected adjustment to expire after reset_time (leaving only $612 in rolling 7d), got %+v", gemNext)
	}
	// With the new cycle's official snapshot active, both old events and adjustments drop to $0
	if err := store.UpsertQuotaSnapshot(cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 1.0,
		ResetTime:         resetAt.Add(7 * 24 * time.Hour).Format(time.RFC3339),
		ObservedAt:        nextNow.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, bob.ID); err != nil {
		t.Fatalf("UpsertQuotaSnapshot next cycle: %v", err)
	}
	repNewCycle, _ := eng.EvaluateCarpool(cp.ID, "7d")
	gemNewCycle := repNewCycle.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if gemNewCycle.SpentUSD != 0 || gemNewCycle.ManualAdjustmentUSD != 0 {
		t.Fatalf("expected new cycle spent=0 adj=0, got %+v", gemNewCycle)
	}

	// 7. Rolling 7d anchor (no official snapshot) at midday & 02:00 CST
	cpRoll, _, err := store.CreateCarpool("滚动测试车队", 2)
	if err != nil {
		t.Fatalf("CreateCarpool rolling: %v", err)
	}
	mRoll, _, err := store.CreateMember(cpRoll.ID, "roll@gmail.com", "Roll", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember roll: %v", err)
	}
	checkRollingAnchor := func(label string, localTime time.Time) {
		t.Helper()
		utcNow := localTime.UTC()
		eng.SetNowFunc(func() time.Time { return utcNow })
		a, err := eng.ResolveAdjustmentAnchorContext(context.Background(), cpRoll.ID, mRoll.ID, pricing.PoolGemini, "7d")
		if err != nil {
			t.Fatalf("%s ResolveAdjustmentAnchorContext: %v", label, err)
		}
		todayStart := time.Date(localTime.Year(), localTime.Month(), localTime.Day(), 0, 0, 0, 0, loc).UTC()
		fiveHStart := utcNow.Add(-5 * time.Hour)
		sevenDStart := utcNow.Add(-7 * 24 * time.Hour)
		if !a.DefaultEffectiveAt.Before(todayStart) {
			t.Fatalf("%s expected anchor %v before todayStart %v", label, a.DefaultEffectiveAt, todayStart)
		}
		if !a.DefaultEffectiveAt.Before(fiveHStart) {
			t.Fatalf("%s expected anchor %v before 5hStart %v", label, a.DefaultEffectiveAt, fiveHStart)
		}
		if a.DefaultEffectiveAt.Before(sevenDStart) {
			t.Fatalf("%s expected anchor %v inside 7dStart %v", label, a.DefaultEffectiveAt, sevenDStart)
		}
	}
	checkRollingAnchor("midday", time.Date(2026, 12, 28, 14, 0, 0, 0, loc))
	checkRollingAnchor("02:00", time.Date(2026, 12, 28, 2, 0, 0, 0, loc))
}

func TestOfficialResetAnchorZeroesCycleAndCalibratesOnlyPostReset(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("官方重置车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "reset-anchor@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(5 * 24 * time.Hour)
	// Pre-reset spend $20 (1M output tokens) and post-reset spend $10 (500k).
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "resetpre00000001", StepIndex: 1, CreatedAt: now.Add(-30 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 1_000_000},
		{SessionHash: "resetpost0000001", StepIndex: 1, CreatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 500_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}

	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.25, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-25 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert prev snapshot: %v", err)
	}
	res, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.99, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID, storage.QuotaSnapshotUpsertOptions{})
	if err != nil || !res.AutoResetTriggered {
		t.Fatalf("expected auto reset, res=%+v err=%v", res, err)
	}

	eng := New(store, DefaultLocation(), nil)
	eng.SetNowFunc(func() time.Time { return now })
	rep, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}
	claude7d, ok7d := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	claude30d, ok30 := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["30d"]
	claudeToday, okToday := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["today"]
	if !ok7d || !ok30 || !okToday {
		t.Fatalf("expected claude 7d/30d/today summaries, flags=%v/%v/%v", ok7d, ok30, okToday)
	}
	if math.Abs(claude7d.SpentUSD-10) > 0.01 || !claude7d.HasOfficialSnapshot || math.Abs(claude7d.OfficialRemainingPct-99) > 0.01 {
		t.Fatalf("expected post-reset 7d spend $10 with 99%% remaining, got %+v", claude7d)
	}
	if claude7d.CycleResetAt == "" || claude7d.CycleResetReason != storage.QuotaResetReasonOfficialRefill {
		t.Fatalf("expected cycle reset fields on summary, got %+v", claude7d)
	}
	if claude7d.CapSource != "reference" {
		t.Fatalf("expected reference cap while <5%% used post-reset, got %s", claude7d.CapSource)
	}
	if math.Abs(claude30d.SpentUSD-10) > 0.01 {
		t.Fatalf("expected 30d spend to follow weekly reset at $10, got %.2f", claude30d.SpentUSD)
	}
	if claude30d.CycleResetAt == "" || claude30d.CycleResetReason != storage.QuotaResetReasonOfficialRefill {
		t.Fatalf("expected 30d cycle reset fields synced from weekly refill, got %+v", claude30d)
	}
	if claude30d.HasOfficialSnapshot {
		t.Fatalf("30d must not falsely claim HasOfficialSnapshot, got %+v", claude30d)
	}
	// today 窗口不受周期锚点影响：按本地日界统计两笔事件的实际基线。
	loc := DefaultLocation()
	localNow := now.In(loc)
	dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	wantTodaySpend := 0.0
	if !now.Add(-30 * time.Minute).Before(dayStart) {
		wantTodaySpend += 20
	}
	if !now.Add(-1 * time.Minute).Before(dayStart) {
		wantTodaySpend += 10
	}
	if math.Abs(claudeToday.SpentUSD-wantTodaySpend) > 0.01 {
		t.Fatalf("expected today spend baseline $%.2f preserved, got %.2f", wantTodaySpend, claudeToday.SpentUSD)
	}
	for _, me := range rep.Members {
		if me.Member.ID != m.ID {
			continue
		}
		for _, q := range me.Quotas {
			if q.Pool == pricing.PoolClaudeGPT && q.WindowKey == "7d" && math.Abs(q.SpentUSD-10) > 0.01 {
				t.Fatalf("expected member 7d spend $10 after reset, got %.2f", q.SpentUSD)
			}
		}
	}

	// Post-reset observation of 0.90 against refill baseline 0.99 gives 0.09 post-reset burn:
	// calibrated cap = $10 / (0.99 - 0.90) = $111.11.
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.90, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-30 * time.Second).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert calibrated snapshot: %v", err)
	}
	rep2, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool after calibration: %v", err)
	}
	for _, ps := range rep2.Pools {
		if ps.Pool == pricing.PoolClaudeGPT && ps.WindowKey == "7d" {
			wantCap := 10.0 / (0.99 - 0.90)
			if ps.CapSource != "calibrated" || math.Abs(ps.EffectiveCapUSD-wantCap) > 0.05 {
				t.Fatalf("expected calibrated cap $%.2f from post-reset baseline delta, got %+v", wantCap, ps)
			}
		}
	}
}

func TestManualResetBaselineCalibrationThresholdsAndLegacyFallback(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("基线校准车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "baseline@example.com", "Bob", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(5 * 24 * time.Hour)

	// Pre-reset spend $20 (1M output tokens) + post-reset spend $120 (6M output tokens).
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "basepre000000001", StepIndex: 1, CreatedAt: now.Add(-30 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 1_000_000},
		{SessionHash: "basepost00000001", StepIndex: 1, CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 6_000_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}

	// Capture manual_reset baseline = 0.9672.
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.9672, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-15 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert baseline snapshot: %v", err)
	}
	setSnap, err := store.SetQuotaSnapshotCycleResetContext(context.Background(), cp.ID, "3p-weekly", now.Add(-10*time.Minute), storage.QuotaResetReasonManual)
	if err != nil {
		t.Fatalf("SetQuotaSnapshotCycleResetContext: %v", err)
	}
	if math.Abs(setSnap.DetectedResetRemainingFraction-0.9672) > 1e-9 {
		t.Fatalf("expected baseline 0.9672, got %+v", setSnap)
	}

	eng := New(store, DefaultLocation(), nil)
	eng.SetNowFunc(func() time.Time { return now })

	evalClaude7d := func(e *Engine, cpID int64) PoolSummary {
		t.Helper()
		rep, evalErr := e.EvaluateCarpool(cpID, "7d")
		if evalErr != nil {
			t.Fatalf("EvaluateCarpool: %v", evalErr)
		}
		ps, ok := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
		if !ok {
			t.Fatalf("missing claude 7d summary")
		}
		return ps
	}

	// 1. remaining=0.93 -> total offUsed=7%, but post-reset calOffUsed=3.72% in [1%,5%) => early estimated with no history.
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.93, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert 0.93: %v", err)
	}
	psLowBurn := evalClaude7d(eng, cp.ID)
	if psLowBurn.CapSource != "estimated" || psLowBurn.CapConfidence != "early" || math.Abs(psLowBurn.OfficialRemainingPct-93) > 0.01 {
		t.Fatalf("expected early estimated cap with 93%% displayed remaining, got %+v", psLowBurn)
	}

	// 1b. < 1% post-reset burn (remaining=0.962 -> calOffUsed=0.52% < 1%) => stays reference with no history.
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.962, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-3*time.Minute - 30*time.Second).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert 0.962: %v", err)
	}
	psTinyBurn := evalClaude7d(eng, cp.ID)
	if psTinyBurn.CapSource != "reference" || psTinyBurn.CapConfidence != "reference" {
		t.Fatalf("expected reference cap when post-reset burn < 1%%, got %+v", psTinyBurn)
	}

	// 2. Slight upward bounce remaining=0.97 > 0.9672 => stays reference, no negative/NaN cap.
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.97, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-3 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert 0.97: %v", err)
	}
	psBounce := evalClaude7d(eng, cp.ID)
	if psBounce.CapSource != "reference" || math.IsNaN(psBounce.EffectiveCapUSD) || math.IsInf(psBounce.EffectiveCapUSD, 0) || psBounce.EffectiveCapUSD <= 0 {
		t.Fatalf("expected safe reference cap on upward bounce, got %+v", psBounce)
	}

	// 3. >= 5pt post-reset burn: remaining=0.9072, calOffUsed=0.06, spent=$120 => cap=$2000 (not $1293).
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.9072, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert 0.9072: %v", err)
	}
	psCal := evalClaude7d(eng, cp.ID)
	if psCal.CapSource != "calibrated" || math.Abs(psCal.EffectiveCapUSD-2000.0) > 0.5 || math.Abs(psCal.OfficialRemainingPct-90.72) > 0.01 {
		t.Fatalf("expected calibrated cap $2000 with 90.72%% remaining, got %+v", psCal)
	}

	// 4. Legacy row with detected_reset_at != "" and detected_reset_remaining_fraction = -1
	// falls back gracefully to offUsed = 1.0 - remaining_fraction.
	dbPath := filepath.Join(t.TempDir(), "legacy_fallback.db")
	stLeg, err := storage.OpenServerStore(dbPath)
	if err != nil {
		t.Fatalf("OpenServerStore legacy: %v", err)
	}
	cpLeg, _, err := stLeg.CreateCarpool("旧基线回退车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool legacy: %v", err)
	}
	mLeg, _, err := stLeg.CreateMember(cpLeg.ID, "legacy@example.com", "Leg", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember legacy: %v", err)
	}
	if _, err := stLeg.InsertUsageEvents(cpLeg.ID, mLeg.ID, []scanner.UsageRecord{
		{SessionHash: "legpost000000001", StepIndex: 1, CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 500_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents legacy: %v", err)
	}
	if err := stLeg.UpsertQuotaSnapshotContext(context.Background(), cpLeg.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.90, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, mLeg.ID); err != nil {
		t.Fatalf("upsert legacy snapshot: %v", err)
	}
	if _, err := stLeg.SetQuotaSnapshotCycleResetContext(context.Background(), cpLeg.ID, "3p-weekly", now.Add(-10*time.Minute), storage.QuotaResetReasonManual); err != nil {
		t.Fatalf("set legacy reset anchor: %v", err)
	}
	_ = stLeg.Close()

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw legacy db: %v", err)
	}
	if _, err := rawDB.Exec(`UPDATE official_quota_snapshots SET detected_reset_remaining_fraction = -1 WHERE carpool_id = ? AND bucket_id = '3p-weekly'`, cpLeg.ID); err != nil {
		_ = rawDB.Close()
		t.Fatalf("force baseline=-1: %v", err)
	}
	_ = rawDB.Close()

	stLeg2, err := storage.OpenServerStore(dbPath)
	if err != nil {
		t.Fatalf("reopen legacy db: %v", err)
	}
	defer stLeg2.Close()
	engLeg := New(stLeg2, DefaultLocation(), nil)
	engLeg.SetNowFunc(func() time.Time { return now })
	psLeg := evalClaude7d(engLeg, cpLeg.ID)
	// Legacy fallback: $10 / (1.0 - 0.90) = $100.
	if psLeg.CapSource != "calibrated" || math.Abs(psLeg.EffectiveCapUSD-100.0) > 0.05 {
		t.Fatalf("expected legacy fallback calibrated cap $100, got %+v", psLeg)
	}
}

func TestManualCycleResetKeepsRecentSnapshotVisibleAndUndoRestoresSpend(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("手动归零车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "manual-reset@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(5 * 24 * time.Hour)
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "manualpre0000001", StepIndex: 1, CreatedAt: now.Add(-30 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 1_000_000},
		{SessionHash: "manualpost000001", StepIndex: 1, CreatedAt: now.Add(-1 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 500_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.50, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-15 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert snapshot: %v", err)
	}
	if _, err := store.SetQuotaSnapshotCycleResetContext(context.Background(), cp.ID, "3p-weekly", now.Add(-3*time.Minute), storage.QuotaResetReasonManual); err != nil {
		t.Fatalf("SetQuotaSnapshotCycleReset: %v", err)
	}

	eng := New(store, DefaultLocation(), nil)
	eng.SetNowFunc(func() time.Time { return now })
	rep, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}
	for _, ps := range rep.Pools {
		if ps.Pool == pricing.PoolClaudeGPT && ps.WindowKey == "7d" {
			if !ps.HasOfficialSnapshot || math.Abs(ps.OfficialRemainingPct-50) > 0.01 {
				t.Fatalf("manual reset must keep recent 08:15 snapshot visible, got %+v", ps)
			}
			if math.Abs(ps.SpentUSD-10) > 0.01 || ps.CycleResetReason != storage.QuotaResetReasonManual {
				t.Fatalf("expected $10 post-anchor spend with manual reset, got %+v", ps)
			}
		}
	}

	if _, err := store.ClearQuotaSnapshotCycleResetContext(context.Background(), cp.ID, "3p-weekly"); err != nil {
		t.Fatalf("ClearQuotaSnapshotCycleReset: %v", err)
	}
	rep2, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool after undo: %v", err)
	}
	for _, ps := range rep2.Pools {
		if ps.Pool == pricing.PoolClaudeGPT && ps.WindowKey == "7d" {
			if math.Abs(ps.SpentUSD-30) > 0.01 || ps.CycleResetAt != "" {
				t.Fatalf("expected undo to restore full $30 spend, got %+v", ps)
			}
		}
	}
}

func TestExpiredCycleStartOverrideFallsBackToSnapshot(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("过期起算车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool: pricing.PoolGemini, Cap5hUSD: 600, Cap7dUSD: 2400, Cap30dUSD: 9600,
		CycleStartOverride: now.Add(-8 * 24 * time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("UpsertPoolSetting: %v", err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-weekly", RemainingFraction: 0.60, ResetTime: now.Add(5 * 24 * time.Hour).Format(time.RFC3339), ObservedAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, 0); err != nil {
		t.Fatalf("upsert snapshot: %v", err)
	}
	eng := New(store, DefaultLocation(), nil)
	eng.SetNowFunc(func() time.Time { return now })
	rep, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}
	for _, ps := range rep.Pools {
		if ps.Pool == pricing.PoolGemini && ps.WindowKey == "7d" {
			if !ps.HasOfficialSnapshot || ps.CycleStartIsOverride {
				t.Fatalf("expired override must fall back to official snapshot, got %+v", ps)
			}
		}
	}
}

func TestNotifyPoolOfficialResetLaneAOnlyAndCooldown(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("重置通知车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	if _, _, err := store.CreateMember(cp.ID, "resetdm@example.com", "Alice", "", "1001", storage.RoleMember, 1, -1, -1); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "123:TOK",
		AdminChatID: "77",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}

	now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	disp := &personalCaptureDispatcher{}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return now })

	eng.NotifyPoolOfficialReset(cp.ID, "gemini-weekly", 26.0, 99.0, now.Add(-time.Minute).Format(time.RFC3339Nano))
	if len(disp.teamAlerts) != 1 {
		t.Fatalf("expected 1 team alert, got %d", len(disp.teamAlerts))
	}
	if disp.teamAlerts[0].RuleKey != "pool_official_reset:gemini-weekly" || disp.teamAlerts[0].Severity != "info" {
		t.Fatalf("unexpected alert: %+v", disp.teamAlerts[0])
	}
	if len(disp.personalAlerts) != 0 {
		t.Fatalf("pool official reset must not send personal DMs, got %d", len(disp.personalAlerts))
	}

	// Second call within 30m cooldown must be suppressed.
	eng.NotifyPoolOfficialReset(cp.ID, "gemini-weekly", 26.0, 99.0, now.Add(-time.Minute).Format(time.RFC3339Nano))
	if len(disp.teamAlerts) != 1 {
		t.Fatalf("expected cooldown suppression, got %d team alerts", len(disp.teamAlerts))
	}
}

// blockingDispatcher 在首次投递时阻塞，用于验证官方重置通知参与车队退役排空。
type blockingDispatcher struct {
	entered chan struct{}
	release chan struct{}
	mu      sync.Mutex
	sent    int
}

func (b *blockingDispatcher) SendAlert(_ PendingAlert) (bool, bool, error) {
	b.mu.Lock()
	b.sent++
	b.mu.Unlock()
	if b.entered != nil {
		select {
		case b.entered <- struct{}{}:
		default:
		}
	}
	<-b.release
	return true, false, nil
}

func TestNotifyPoolOfficialResetJoinsRetirementDrain(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("退役排空通知车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "123:TOK",
		AdminChatID: "77",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}

	now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	disp := &blockingDispatcher{entered: make(chan struct{}, 1), release: make(chan struct{})}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return now })

	notifyDone := make(chan struct{})
	go func() {
		defer close(notifyDone)
		eng.NotifyPoolOfficialReset(cp.ID, "gemini-weekly", 26.0, 99.0, now.Add(-time.Minute).Format(time.RFC3339Nano))
	}()

	select {
	case <-disp.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("NotifyPoolOfficialReset did not reach dispatcher")
	}

	retired := make(chan struct{})
	go func() {
		eng.RetireCarpool(cp.ID)
		close(retired)
	}()

	select {
	case <-retired:
		t.Fatal("RetireCarpool returned while official-reset dispatch was blocked")
	case <-time.After(200 * time.Millisecond):
	}

	close(disp.release)

	select {
	case <-retired:
	case <-time.After(5 * time.Second):
		t.Fatal("RetireCarpool did not drain after dispatch released")
	}
	select {
	case <-notifyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("NotifyPoolOfficialReset did not finish after release")
	}

	// 退役后再次通知必须被 acquireActiveCarpool 拒绝，不得新增投递。
	eng.NotifyPoolOfficialReset(cp.ID, "gemini-weekly", 26.0, 99.0, now.Add(-time.Minute).Format(time.RFC3339Nano))
	disp.mu.Lock()
	got := disp.sent
	disp.mu.Unlock()
	if got != 1 {
		t.Fatalf("expected exactly 1 dispatch after retirement, got %d", got)
	}
}

func TestDynamicCapacityEstimatorBlendingCouplingAndSnapshotBeforeReset(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("动态容量估计车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "dyn@example.com", "Dyn", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(5 * 24 * time.Hour)
	// Custom price: 1M output tokens = $100.
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "claude-dyn-100", MatchType: "exact", Pool: pricing.PoolClaudeGPT, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing: %v", err)
	}
	// Spent = $32 (0.32M output tokens).
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "dyncap0000000001", StepIndex: 1, CreatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Model: "claude-dyn-100", OutputTokens: 320_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}
	// 3.2% used => liveCap = $32 / 0.032 = $1000.
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.968, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert 3.2%%: %v", err)
	}

	eng := New(store, DefaultLocation(), nil)
	eng.SetNowFunc(func() time.Time { return now })

	// 1. Cold start at 3.2% => estimated / early, today (same as 7d) and 30d (*30/7) coupled, EvaluateCarpool strictly read-only.
	preRows, err := store.ListPoolSettings(cp.ID)
	if err != nil || len(preRows) != 2 {
		t.Fatalf("expected 2 seeded pool_settings rows before EvaluateCarpool, got len=%d err=%v rows=%+v", len(preRows), err, preRows)
	}
	rep1, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}
	p7 := rep1.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	pToday := rep1.AllPoolSummaries[pricing.PoolClaudeGPT]["today"]
	p30 := rep1.AllPoolSummaries[pricing.PoolClaudeGPT]["30d"]
	if p7.CapSource != "estimated" || p7.CapConfidence != "early" || math.Abs(p7.EffectiveCapUSD-1000) > 0.1 || math.Abs(p7.CalibratedSamplePct-3.2) > 0.01 {
		t.Fatalf("expected cold start early estimate $1000 (3.2%%), got %+v", p7)
	}
	if pToday.CapSource != "estimated" || math.Abs(pToday.EffectiveCapUSD-1000.0) > 0.1 {
		t.Fatalf("expected today coupled to 7d cap $1000, got %+v", pToday)
	}
	if p30.CapSource != "reference" || p30.EffectiveCapUSD != 0 || math.Abs(p30.SpentUSD-32) > 0.01 {
		t.Fatalf("expected 30d pure monthly stats (cap=0, spent=$32), got %+v", p30)
	}
	// Verify EvaluateCarpool wrote nothing to pool_settings.
	postRows, err := store.ListPoolSettings(cp.ID)
	if err != nil || len(postRows) != 2 {
		t.Fatalf("expected 2 pool_settings rows after EvaluateCarpool, got len=%d err=%v rows=%+v", len(postRows), err, postRows)
	}
	preByPool := make(map[string]storage.PoolSetting, len(preRows))
	for _, r := range preRows {
		preByPool[r.Pool] = r
	}
	for _, post := range postRows {
		pre, ok := preByPool[post.Pool]
		if !ok {
			t.Fatalf("unexpected pool %s after EvaluateCarpool", post.Pool)
		}
		if post.Cap5hCalibrated != 0 || post.Cap7dCalibrated != 0 ||
			post.Cap5hPrevCalibrated != 0 || post.Cap7dPrevCalibrated != 0 ||
			post.Cap5hCalibratedCycle != "" || post.Cap7dCalibratedCycle != "" ||
			post.UpdatedAt != pre.UpdatedAt {
			t.Fatalf("EvaluateCarpool must be strictly read-only: pre=%+v post=%+v", pre, post)
		}
	}

	// 2. With historical baseline $2000 from prior cycle, 3.2% blends with w = 0.032/(0.032+0.05) = 0.39024...
	if err := store.RecordCalibratedPoolCap(cp.ID, pricing.PoolClaudeGPT, "7d", "prior-cycle", 2000, 0.20); err != nil {
		t.Fatalf("seed prior baseline: %v", err)
	}
	rep2, _ := eng.EvaluateCarpool(cp.ID, "7d")
	p7Blend := rep2.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	pTodayBlend := rep2.AllPoolSummaries[pricing.PoolClaudeGPT]["today"]
	w32 := 0.032 / (0.032 + 0.05)
	wantBlend := (1-w32)*2000 + w32*1000
	if p7Blend.CapSource != "estimated" || p7Blend.CapConfidence != "blended" || math.Abs(p7Blend.EffectiveCapUSD-wantBlend) > 0.5 || math.Abs(p7Blend.LearnedCapUSD-2000) > 0.01 {
		t.Fatalf("expected blended %.2f with learned 2000, got %+v", wantBlend, p7Blend)
	}
	if pTodayBlend.CapSource != "estimated" || math.Abs(pTodayBlend.EffectiveCapUSD-wantBlend) > 0.5 || math.Abs(pTodayBlend.LearnedCapUSD-2000) > 0.01 {
		t.Fatalf("expected today to inherit 7d blended cap %.2f and learned cap 2000, got %+v", wantBlend, pTodayBlend)
	}

	// 3. Extreme spike at 3.2% is clamped to [0.2x, 5.0x] of historical baseline ($2000 -> max $10000).
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "dyncap0000000002", StepIndex: 1, CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339), Model: "claude-dyn-100", OutputTokens: 10_000_000},
	}, now); err != nil {
		t.Fatalf("insert spike event: %v", err)
	}
	repSpike, _ := eng.EvaluateCarpool(cp.ID, "7d")
	p7Spike := repSpike.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	wantSpike := (1-w32)*2000 + w32*10000
	if math.Abs(p7Spike.EffectiveCapUSD-wantSpike) > 1.0 {
		t.Fatalf("expected extreme spike clamped to 5x ($%.2f), got %+v", wantSpike, p7Spike)
	}

	// 4. < 1% post-reset retains historical baseline (estimated/historical).
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.995, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-30 * time.Second).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("upsert 0.5%%: %v", err)
	}
	repHist, _ := eng.EvaluateCarpool(cp.ID, "7d")
	p7Hist := repHist.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	if p7Hist.CapSource != "estimated" || p7Hist.CapConfidence != "historical" || math.Abs(p7Hist.EffectiveCapUSD-2000) > 0.01 {
		t.Fatalf("expected historical fallback $2000, got %+v", p7Hist)
	}

	// 5. 5%-15% blend vs >= 15% pure live & >= 2.5x plan jump at >= 15%.
	cp2, _, _ := store.CreateCarpool("融合与跳变车队", 4)
	m2, _, _ := store.CreateMember(cp2.ID, "jump@example.com", "Jump", "", "", storage.RoleMember, 1, -1, -1)
	_, _ = store.UpsertPricing(cp2.ID, pricing.ModelPrice{
		ModelPattern: "gem-dyn-100", MatchType: "exact", Pool: pricing.PoolGemini, OutputPrice: 100,
	})
	_ = store.RecordCalibratedPoolCap(cp2.ID, pricing.PoolGemini, "7d", "old-cycle", 2000, 0.20)
	// $240 spent at 10% used => liveCap = $2400. w(0.10) = 0.75 => 0.25*2000 + 0.75*2400 = $2300.
	_, _ = store.InsertUsageEvents(cp2.ID, m2.ID, []scanner.UsageRecord{
		{SessionHash: "dynjump000000001", StepIndex: 1, CreatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Model: "gem-dyn-100", OutputTokens: 2_400_000},
	}, now)
	_ = store.UpsertQuotaSnapshotContext(context.Background(), cp2.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-weekly", RemainingFraction: 0.90, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m2.ID)
	repMid, _ := eng.EvaluateCarpool(cp2.ID, "7d")
	g7Mid := repMid.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if g7Mid.CapSource != "calibrated" || g7Mid.CapConfidence != "blended" || math.Abs(g7Mid.EffectiveCapUSD-2300) > 0.5 {
		t.Fatalf("expected 10%% blended $2300, got %+v", g7Mid)
	}
	// Snapshot before manual reset persists $2400 liveCap blended into EMA (0.35*2000 + 0.65*2400 = 2260).
	eng.SnapshotCalibratedCapsBeforeReset(cp2.ID)
	psAfterSnap, err := store.ListPoolSettings(cp2.ID)
	if err != nil || len(psAfterSnap) != 2 {
		t.Fatalf("expected 2 pool_settings rows after snapshot, got len=%d err=%v rows=%+v", len(psAfterSnap), err, psAfterSnap)
	}
	var gemSnap, claSnap storage.PoolSetting
	var hasGem, hasCla bool
	for _, r := range psAfterSnap {
		if r.Pool == pricing.PoolGemini {
			gemSnap = r
			hasGem = true
		} else if r.Pool == pricing.PoolClaudeGPT {
			claSnap = r
			hasCla = true
		}
	}
	if !hasGem || !hasCla {
		t.Fatalf("expected both gemini and claude_gpt rows, got %+v", psAfterSnap)
	}
	if math.Abs(gemSnap.Cap7dCalibrated-2260) > 0.5 || math.Abs(gemSnap.Cap7dPrevCalibrated-2000) > 0.5 {
		t.Fatalf("expected SnapshotCalibratedCapsBeforeReset to persist gemini EMA 2260, got %+v", gemSnap)
	}
	if claSnap.Cap5hCalibrated != 0 || claSnap.Cap7dCalibrated != 0 || claSnap.Cap5hPrevCalibrated != 0 || claSnap.Cap7dPrevCalibrated != 0 || claSnap.Cap5hCalibratedCycle != "" || claSnap.Cap7dCalibratedCycle != "" {
		t.Fatalf("expected claude_gpt row untouched after gemini snapshot, got %+v", claSnap)
	}
	// Now jump liveCap to $6000 (>= 2.5x * 2000) at 20% used => pure live $6000.
	_, _ = store.InsertUsageEvents(cp2.ID, m2.ID, []scanner.UsageRecord{
		{SessionHash: "dynjump000000002", StepIndex: 1, CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339), Model: "gem-dyn-100", OutputTokens: 9_600_000},
	}, now)
	_ = store.UpsertQuotaSnapshotContext(context.Background(), cp2.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-weekly", RemainingFraction: 0.80, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-30 * time.Second).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m2.ID)
	repJump, _ := eng.EvaluateCarpool(cp2.ID, "7d")
	g7Jump := repJump.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if g7Jump.CapSource != "calibrated" || g7Jump.CapConfidence != "live" || math.Abs(g7Jump.EffectiveCapUSD-6000) > 0.5 {
		t.Fatalf("expected >=15%% plan jump to pure live $6000, got %+v", g7Jump)
	}
}

func TestPool30dFollowsWeeklyResetSurvivesRolloverAndSuppressesEarlyAlerts(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("30d跟随重置与Early抑制", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "follow30d@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "123:TOK",
		AdminChatID: "77",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "claude-test-100", MatchType: "exact", Pool: pricing.PoolClaudeGPT, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(5 * 24 * time.Hour)

	// 1. Pre-reset spend $100 exceeds default member cap ($50 for 7d, $200 for 30d? add another $150 -> $250).
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "f30pre0000000001", StepIndex: 1, CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339), Model: "claude-test-100", OutputTokens: 2_500_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents pre: %v", err)
	}
	// Weekly official_refill resets both 7d and 30d to now-1h.
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.25, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-90 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("seed 3p-weekly: %v", err)
	}
	refillRes, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.99, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-60 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID, storage.QuotaSnapshotUpsertOptions{})
	if err != nil || !refillRes.AutoResetTriggered {
		t.Fatalf("expected 3p-weekly refill, res=%+v err=%v", refillRes, err)
	}

	disp := &personalCaptureDispatcher{}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return now })

	rep, err := eng.EvaluateCarpool(cp.ID, "30d")
	if err != nil {
		t.Fatalf("EvaluateCarpool 30d: %v", err)
	}
	p30 := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["30d"]
	if math.Abs(p30.SpentUSD) > 0.01 || p30.CycleResetAt == "" || p30.HasOfficialSnapshot {
		t.Fatalf("expected 30d spend zeroed with CycleResetAt and HasOfficialSnapshot=false, got %+v", p30)
	}
	if _, err := eng.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("CheckAndAlert after reset: %v", err)
	}
	for _, a := range disp.teamAlerts {
		if containsSubstr(a.RuleKey, "member_window_quota:") && containsSubstr(a.RuleKey, ":30d:") {
			t.Fatalf("must not emit 30d quota alert for pre-reset spend, got %+v", a)
		}
	}

	// 2. 5h reset does NOT zero 30d spend (on gemini pool).
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "f30gem0000000001", StepIndex: 1, CreatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339), Model: "gemini-4-carbon", OutputTokens: 1_000_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents gemini: %v", err)
	}
	_ = store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-5h", RemainingFraction: 0.25, ResetTime: now.Add(3 * time.Hour).Format(time.RFC3339), ObservedAt: now.Add(-90 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID)
	res5h, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-5h", RemainingFraction: 0.99, ResetTime: now.Add(3 * time.Hour).Format(time.RFC3339), ObservedAt: now.Add(-60 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID, storage.QuotaSnapshotUpsertOptions{})
	if err != nil || !res5h.AutoResetTriggered {
		t.Fatalf("expected gemini-5h refill, res=%+v err=%v", res5h, err)
	}
	repGem, _ := eng.EvaluateCarpool(cp.ID, "30d")
	gem30 := repGem.AllPoolSummaries[pricing.PoolGemini]["30d"]
	if math.Abs(gem30.SpentUSD-60) > 0.01 || gem30.CycleResetAt != "" {
		t.Fatalf("5h refill must not reset gemini 30d spend ($60), got %+v", gem30)
	}

	// 3. Natural 7d rollover clears 7d anchor while 30d retains anchor and excludes pre-reset spend; after 31 days 30d drops anchor.
	cpRoll, _, _ := store.CreateCarpool("自然轮转30d测试", 4)
	mRoll, _, _ := store.CreateMember(cpRoll.ID, "roll30d@example.com", "Bob", "", "", storage.RoleMember, 1, -1, -1)
	_, _ = store.UpsertPricing(cpRoll.ID, pricing.ModelPrice{
		ModelPattern: "claude-roll-100", MatchType: "exact", Pool: pricing.PoolClaudeGPT, OutputPrice: 100,
	})
	_, _ = store.InsertUsageEvents(cpRoll.ID, mRoll.ID, []scanner.UsageRecord{
		{SessionHash: "roll30pre0000001", StepIndex: 1, CreatedAt: now.Add(-3 * time.Hour).Format(time.RFC3339), Model: "claude-roll-100", OutputTokens: 500_000},
		{SessionHash: "roll30post000001", StepIndex: 1, CreatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Model: "claude-roll-100", OutputTokens: 200_000},
	}, now)
	oldReset := now.Add(-10 * time.Minute)
	_ = store.UpsertQuotaSnapshotContext(context.Background(), cpRoll.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.40, ResetTime: oldReset.Format(time.RFC3339), ObservedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, mRoll.ID)
	if _, err := store.SetQuotaSnapshotCycleResetContext(context.Background(), cpRoll.ID, "3p-weekly", now.Add(-90*time.Minute), storage.QuotaResetReasonManual); err != nil {
		t.Fatalf("SetQuotaSnapshotCycleResetContext roll: %v", err)
	}
	_ = store.UpsertQuotaSnapshotContext(context.Background(), cpRoll.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.99, ResetTime: oldReset.Add(7 * 24 * time.Hour).Format(time.RFC3339), ObservedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, mRoll.ID)

	engRoll := New(store, DefaultLocation(), nil)
	engRoll.SetNowFunc(func() time.Time { return now })
	repRoll, _ := engRoll.EvaluateCarpool(cpRoll.ID, "30d")
	if repRoll.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"].CycleResetAt != "" {
		t.Fatalf("expected 7d CycleResetAt cleared on rollover, got %+v", repRoll.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"])
	}
	r30 := repRoll.AllPoolSummaries[pricing.PoolClaudeGPT]["30d"]
	if r30.CycleResetAt == "" || math.Abs(r30.SpentUSD-20) > 0.01 {
		t.Fatalf("expected 30d to retain anchor and post-reset spend $20, got %+v", r30)
	}
	engRoll.SetNowFunc(func() time.Time { return now.Add(31 * 24 * time.Hour) })
	repExpired, _ := engRoll.EvaluateCarpool(cpRoll.ID, "30d")
	if repExpired.AllPoolSummaries[pricing.PoolClaudeGPT]["30d"].CycleResetAt != "" {
		t.Fatalf("expected 30d anchor expired after 31d, got %+v", repExpired.AllPoolSummaries[pricing.PoolClaudeGPT]["30d"])
	}

	// 4. Cold-start early confidence (1%-5%) suppresses member_window_quota alerts; >=5% calibrated fires normally.
	cpEarly, _, _ := store.CreateCarpool("Early告警抑制车队", 4)
	mEarly, _, _ := store.CreateMember(cpEarly.ID, "early@example.com", "Eve", "", "", storage.RoleMember, 1, -1, -1)
	if _, err := store.UpdateTelegramConfig(cpEarly.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "123:TOK",
		AdminChatID: "77",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig early: %v", err)
	}
	if err := store.SetMemberQuotaOverrides(cpEarly.ID, mEarly.ID, []storage.MemberQuotaOverride{
		{Pool: pricing.PoolClaudeGPT, WindowKey: "7d", QuotaPct: 3.0},
		{Pool: pricing.PoolClaudeGPT, WindowKey: "30d", QuotaPct: 0.5},
	}); err != nil {
		t.Fatalf("SetMemberQuotaOverrides: %v", err)
	}
	_, _ = store.UpsertPricing(cpEarly.ID, pricing.ModelPrice{
		ModelPattern: "claude-early-100", MatchType: "exact", Pool: pricing.PoolClaudeGPT, OutputPrice: 100,
	})
	_, _ = store.InsertUsageEvents(cpEarly.ID, mEarly.ID, []scanner.UsageRecord{
		{SessionHash: "early00000000001", StepIndex: 1, CreatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Model: "claude-early-100", OutputTokens: 320_000}, // $32
	}, now)
	_ = store.UpsertQuotaSnapshotContext(context.Background(), cpEarly.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.968, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, mEarly.ID)

	dispEarly := &personalCaptureDispatcher{}
	engEarly := New(store, DefaultLocation(), dispEarly)
	engEarly.SetNowFunc(func() time.Time { return now })
	repEarly, _ := engEarly.EvaluateCarpool(cpEarly.ID, "7d")
	if repEarly.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"].CapConfidence != "early" {
		t.Fatalf("expected early confidence on 7d, got 7d=%+v", repEarly.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"])
	}
	if p30Early := repEarly.AllPoolSummaries[pricing.PoolClaudeGPT]["30d"]; p30Early.EffectiveCapUSD != 0 || p30Early.CapConfidence != "reference" {
		t.Fatalf("expected 30d pure stats without fake cap, got %+v", p30Early)
	}
	if _, err := engEarly.CheckAndAlert(cpEarly.ID); err != nil {
		t.Fatalf("CheckAndAlert early: %v", err)
	}
	for _, a := range dispEarly.teamAlerts {
		if containsSubstr(a.RuleKey, "member_window_quota:") &&
			(containsSubstr(a.RuleKey, ":7d:") || containsSubstr(a.RuleKey, ":30d:")) {
			t.Fatalf("must suppress 7d/30d member_window_quota while CapConfidence==early, got %+v", a)
		}
	}

	// Cross 5% threshold -> live calibrated cap ($60 / 0.06 = $1000) -> 7d alert fires normally, 30d stays pure-stats (no alert).
	_, _ = store.InsertUsageEvents(cpEarly.ID, mEarly.ID, []scanner.UsageRecord{
		{SessionHash: "early00000000002", StepIndex: 1, CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339), Model: "claude-early-100", OutputTokens: 280_000}, // +$28 = $60
	}, now)
	_ = store.UpsertQuotaSnapshotContext(context.Background(), cpEarly.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.94, ResetTime: reset.Format(time.RFC3339), ObservedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, mEarly.ID)
	if _, err := engEarly.CheckAndAlert(cpEarly.ID); err != nil {
		t.Fatalf("CheckAndAlert calibrated: %v", err)
	}
	want7dKey := fmt.Sprintf("member_window_quota:%d:claude_gpt:7d:critical", mEarly.ID)
	want30dKey := fmt.Sprintf("member_window_quota:%d:claude_gpt:30d:critical", mEarly.ID)
	saw7d, saw30d := false, false
	for _, a := range dispEarly.teamAlerts {
		if a.RuleKey == want7dKey {
			saw7d = true
		}
		if a.RuleKey == want30dKey {
			saw30d = true
		}
	}
	if !saw7d || saw30d {
		t.Fatalf("expected calibrated 7d alert %s and zero 30d alert %s, got %+v", want7dKey, want30dKey, dispEarly.teamAlerts)
	}
}

func TestStaleCycleStartOverrideAutoExpiresOnOfficialResetAndStopsFalseAlerts(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("线上复现车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	// 4 名成员均摊：Gemini 参考池 7d $2400 -> 每人 $600；Claude 参考池 7d $50 -> 每人 $12.50
	m1, _, err := store.CreateMember(cp.ID, "sunzk1025@example.com", "sunzk1025", "", "101", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m1: %v", err)
	}
	m2, _, err := store.CreateMember(cp.ID, "jiangpan@example.com", "江畔", "", "102", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m2: %v", err)
	}
	m3, _, err := store.CreateMember(cp.ID, "ikirito@example.com", "ikirito", "", "103", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m3: %v", err)
	}
	m4, _, err := store.CreateMember(cp.ID, "member4@example.com", "队友4", "", "104", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m4: %v", err)
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "123:TOK",
		AdminChatID: "900",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "gemini-exact-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolGemini, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing gemini: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "claude-exact-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolClaudeGPT, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing claude: %v", err)
	}

	// 复现 2026-12-30 20:29 CST (12:29 UTC) 线上状态
	now := time.Date(2026, 12, 30, 12, 29, 0, 0, time.UTC)
	store.SetNowFunc(func() time.Time { return now })

	// 1. 两个池都配置了 cycle_start_override（均未满 7 天）：
	//    - gemini: 2026-12-28T21:00:00Z（已落后于 2026-12-30T10:51:49Z 官方重置起点，应自动失效）
	//    - claude_gpt: 2026-12-24T22:51:00Z（仍落在当前官方周期 [2026-12-23T20:01:13Z, 2026-12-30T20:01:13Z] 内，应继续生效但保留官方 reset_time 与快照）
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool:               pricing.PoolGemini,
		Cap5hUSD:           600,
		Cap7dUSD:           2400,
		Cap30dUSD:          9600,
		CycleStartOverride: "2026-12-28T21:00:00Z",
	}); err != nil {
		t.Fatalf("UpsertPoolSetting gemini: %v", err)
	}
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool:               pricing.PoolClaudeGPT,
		Cap5hUSD:           25,
		Cap7dUSD:           50,
		Cap30dUSD:          200,
		CycleStartOverride: "2026-12-24T22:51:00Z",
	}); err != nil {
		t.Fatalf("UpsertPoolSetting claude_gpt: %v", err)
	}

	// 2. 写入重置前旧周期高额流水（12/29 12:00Z，处于 12/28 21:00Z 之后、12/30 10:51:49Z 之前）
	//    以及重置后新周期少量流水（12/30 11:30Z）
	if _, err := store.InsertUsageEvents(cp.ID, m1.ID, []scanner.UsageRecord{
		{SessionHash: "pre-m1-gem-00001", StepIndex: 1, CreatedAt: "2026-12-29T12:00:00Z", Model: "gemini-exact-100", OutputTokens: 6_135_200}, // $613.52 (> $600 触限)
		{SessionHash: "post-m1-gem-0001", StepIndex: 1, CreatedAt: "2026-12-30T11:30:00Z", Model: "gemini-exact-100", OutputTokens: 600_000},   // $60.00
		{SessionHash: "pre-ov-cld-00001", StepIndex: 1, CreatedAt: "2026-12-24T12:00:00Z", Model: "claude-exact-100", OutputTokens: 150_000},   // $15.00 (早于 claude override)
		{SessionHash: "post-ov-cld-0001", StepIndex: 1, CreatedAt: "2026-12-29T12:00:00Z", Model: "claude-exact-100", OutputTokens: 23_300},    // $2.33 (晚于 claude override)
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents m1: %v", err)
	}
	if _, err := store.InsertUsageEvents(cp.ID, m2.ID, []scanner.UsageRecord{
		{SessionHash: "pre-m2-gem-00001", StepIndex: 1, CreatedAt: "2026-12-29T12:00:00Z", Model: "gemini-exact-100", OutputTokens: 5_327_600}, // $532.76 (> 80% 预警)
		{SessionHash: "post-m2-gem-0001", StepIndex: 1, CreatedAt: "2026-12-30T11:40:00Z", Model: "gemini-exact-100", OutputTokens: 400_000},   // $40.00
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents m2: %v", err)
	}
	if _, err := store.InsertUsageEvents(cp.ID, m3.ID, []scanner.UsageRecord{
		{SessionHash: "pre-m3-gem-00001", StepIndex: 1, CreatedAt: "2026-12-29T12:00:00Z", Model: "gemini-exact-100", OutputTokens: 5_866_000}, // $586.60 (> 80% 预警)
		{SessionHash: "post-m3-gem-0001", StepIndex: 1, CreatedAt: "2026-12-30T11:50:00Z", Model: "gemini-exact-100", OutputTokens: 200_000},   // $20.00
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents m3: %v", err)
	}
	if _, err := store.InsertUsageEvents(cp.ID, m4.ID, []scanner.UsageRecord{
		{SessionHash: "pre-m4-gem-00001", StepIndex: 1, CreatedAt: "2026-12-29T12:00:00Z", Model: "gemini-exact-100", OutputTokens: 2_968_200}, // $296.82
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents m4: %v", err)
	}

	// 3. 写入官方快照（先写旧周期快照，再自然轮转到新周期并连续上报两次）
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.20,
		ResetTime:         "2026-12-30T10:51:49Z",
		ObservedAt:        "2026-12-30T10:30:00Z",
	}, storage.QuotaSourceCLI, m3.ID); err != nil {
		t.Fatalf("seed old gemini-weekly: %v", err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.951824,
		ResetTime:         "2027-01-06T10:51:49Z",
		ObservedAt:        "2026-12-30T11:51:11Z",
	}, storage.QuotaSourceCLI, m3.ID); err != nil {
		t.Fatalf("upsert post-rollover gemini-weekly #1: %v", err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.946548,
		ResetTime:         "2027-01-06T10:51:49Z",
		ObservedAt:        "2026-12-30T12:19:30Z",
	}, storage.QuotaSourceCLI, m3.ID); err != nil {
		t.Fatalf("upsert post-rollover gemini-weekly #2: %v", err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "3p-weekly",
		RemainingFraction: 0.609931,
		ResetTime:         "2026-12-30T20:01:13Z",
		ObservedAt:        "2026-12-30T12:19:30Z",
	}, storage.QuotaSourceCLI, m3.ID); err != nil {
		t.Fatalf("upsert 3p-weekly: %v", err)
	}

	disp := &personalCaptureDispatcher{}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return now })

	rep, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}

	// 验证 Gemini 7d：旧 override 已失效，对齐官方新周期，使用官方快照并反推校准容量
	gem7 := rep.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if !gem7.HasOfficialSnapshot || math.Abs(gem7.OfficialRemainingPct-94.65) > 0.02 {
		t.Fatalf("gemini 7d must use fresh official snapshot (~94.65%%), got %+v", gem7)
	}
	if gem7.CycleStartIsOverride {
		t.Fatalf("stale gemini cycle_start_override must auto-expire after official reset, got %+v", gem7)
	}
	if gem7.EffectiveCycleStart != "2026-12-30T10:51:49Z" || gem7.ResetTime != "2027-01-06T10:51:49Z" {
		t.Fatalf("gemini 7d cycle bounds must match official reset_time, got start=%s reset=%s", gem7.EffectiveCycleStart, gem7.ResetTime)
	}
	if math.Abs(gem7.SpentUSD-120.0) > 0.01 {
		t.Fatalf("gemini 7d spent must exclude pre-reset spend and equal $120, got %.2f", gem7.SpentUSD)
	}
	wantGemCap := 120.0 / (1.0 - 0.946548)
	if gem7.CapSource != "calibrated" || math.Abs(gem7.EffectiveCapUSD-wantGemCap) > 1.0 {
		t.Fatalf("gemini 7d must calibrate cap (~$%.2f) once >=5%% used post-reset, got %+v", wantGemCap, gem7)
	}

	// 验证 Claude & GPT 7d：合法周期内 override 继续截断起点，但不伪造 reset_time 也不丢弃官方快照
	cld7 := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	if !cld7.HasOfficialSnapshot || math.Abs(cld7.OfficialRemainingPct-60.99) > 0.02 {
		t.Fatalf("claude_gpt 7d with valid mid-cycle override must retain official snapshot (~60.99%%), got %+v", cld7)
	}
	if !cld7.CycleStartIsOverride || cld7.EffectiveCycleStart != "2026-12-24T22:51:00Z" {
		t.Fatalf("claude_gpt 7d valid mid-cycle override must stay active at 2026-12-24T22:51:00Z, got %+v", cld7)
	}
	if cld7.ResetTime != "2026-12-30T20:01:13Z" {
		t.Fatalf("claude_gpt 7d must preserve official reset_time 2026-12-30T20:01:13Z instead of override+7d, got %s", cld7.ResetTime)
	}
	if math.Abs(cld7.SpentUSD-2.33) > 0.01 {
		t.Fatalf("claude_gpt 7d must count only post-override spend $2.33, got %.2f", cld7.SpentUSD)
	}

	// 验证 CheckAndAlert：不会再误发任何 gemini:7d 成员配额预警/触限，且持久化了 cap_7d_calibrated
	if _, err := eng.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("CheckAndAlert: %v", err)
	}
	for _, a := range disp.teamAlerts {
		if containsSubstr(a.RuleKey, "member_window_quota:") && containsSubstr(a.RuleKey, ":gemini:7d:") {
			t.Fatalf("must not emit false gemini:7d quota alert after official reset, got %+v", a)
		}
	}
	psGem, err := store.GetPoolSetting(cp.ID, pricing.PoolGemini)
	if err != nil || psGem == nil {
		t.Fatalf("GetPoolSetting gemini: %v", err)
	}
	if math.Abs(psGem.Cap7dCalibrated-wantGemCap) > 1.0 {
		t.Fatalf("expected persisted cap_7d_calibrated ~$%.2f, got %+v", wantGemCap, psGem)
	}
}

func TestOfficialResetPollingGapAndBlankResetRolloverPreventStaleSpend(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("轮询空窗与空Reset测试车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "gap@example.com", "Alice", "", "201", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "123:TOK",
		AdminChatID: "901",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "gemini-gap-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolGemini, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing: %v", err)
	}

	oldReset := time.Date(2026, 12, 30, 10, 51, 49, 0, time.UTC)
	// 旧周期起算覆盖早于 oldReset
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool:               pricing.PoolGemini,
		Cap5hUSD:           600,
		Cap7dUSD:           2400,
		Cap30dUSD:          9600,
		CycleStartOverride: "2026-12-28T21:00:00Z",
	}); err != nil {
		t.Fatalf("UpsertPoolSetting: %v", err)
	}

	// 旧周期大额消耗 $2500（超过全队参考池 $2400），发生在 oldReset 前 2 小时
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "gap-old-spend-01", StepIndex: 1, CreatedAt: oldReset.Add(-2 * time.Hour).Format(time.RFC3339), Model: "gemini-gap-100", OutputTokens: 25_000_000},
	}, oldReset); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}
	// oldReset 前 10 分钟采到的旧快照
	store.SetNowFunc(func() time.Time { return oldReset.Add(-10 * time.Minute) })
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.10,
		ResetTime:         oldReset.Format(time.RFC3339),
		ObservedAt:        oldReset.Add(-10 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("seed pre-reset snapshot: %v", err)
	}

	// 1. 刚过 oldReset 15 分钟、CLI 尚未同步新快照（轮询空窗期）：
	//    HasOfficialSnapshot 必须为 false，但起点已推进至 oldReset，旧周期 $2500 不被拉回，也不误告警。
	gapNow := oldReset.Add(15 * time.Minute)
	disp := &personalCaptureDispatcher{}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return gapNow })
	repGap, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool gap: %v", err)
	}
	gGap := repGap.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if gGap.HasOfficialSnapshot || gGap.CycleStartIsOverride {
		t.Fatalf("during post-reset polling gap expected HasOfficialSnapshot=false CycleStartIsOverride=false, got %+v", gGap)
	}
	if gGap.EffectiveCycleStart != oldReset.Format(time.RFC3339) || gGap.SpentUSD != 0 {
		t.Fatalf("during post-reset polling gap expected start=%s spent=0, got %+v", oldReset.Format(time.RFC3339), gGap)
	}
	if _, err := eng.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("CheckAndAlert gap: %v", err)
	}
	for _, a := range disp.teamAlerts {
		if containsSubstr(a.RuleKey, "member_window_quota:") && containsSubstr(a.RuleKey, ":gemini:7d:") {
			t.Fatalf("must not emit false gemini:7d alert during polling gap, got %+v", a)
		}
	}

	// 2. CLI 上报满额待启快照（remaining_fraction=1.0, reset_time=""）并连续上报两次：
	//    以 oldReset 作为新周期锚点，7d=0 且官方剩 100%，同时 30d 完整保留历史账单。
	obs1 := oldReset.Add(20 * time.Minute)
	store.SetNowFunc(func() time.Time { return obs1 })
	res1, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 1.0,
		ResetTime:         "",
		ObservedAt:        obs1.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID, storage.QuotaSnapshotUpsertOptions{})
	if err != nil {
		t.Fatalf("upsert blank-reset #1: %v", err)
	}
	if res1.AutoResetTriggered || res1.ResetReason != storage.QuotaResetReasonOfficialRollover || res1.DetectedResetAt == "" {
		t.Fatalf("expected official_rollover anchor without AutoResetTriggered, got %+v", res1)
	}

	obs2 := oldReset.Add(30 * time.Minute)
	store.SetNowFunc(func() time.Time { return obs2 })
	res2, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 1.0,
		ResetTime:         "",
		ObservedAt:        obs2.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID, storage.QuotaSnapshotUpsertOptions{})
	if err != nil {
		t.Fatalf("upsert blank-reset #2: %v", err)
	}
	if res2.DetectedResetAt != res1.DetectedResetAt {
		t.Fatalf("subsequent blank-reset report must preserve rollover anchor %q, got %q", res1.DetectedResetAt, res2.DetectedResetAt)
	}

	eng.SetNowFunc(func() time.Time { return obs2.Add(time.Minute) })
	repBlank, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool blank rollover: %v", err)
	}
	gBlank := repBlank.AllPoolSummaries[pricing.PoolGemini]["7d"]
	g30Blank := repBlank.AllPoolSummaries[pricing.PoolGemini]["30d"]
	if !gBlank.HasOfficialSnapshot || math.Abs(gBlank.OfficialRemainingPct-100) > 0.01 || gBlank.SpentUSD != 0 {
		t.Fatalf("expected 100%% official remaining and $0 spent after blank-reset rollover, got %+v", gBlank)
	}
	if gBlank.EffectiveCycleStart != oldReset.Format(time.RFC3339) {
		t.Fatalf("expected blank-reset rollover effective start %s, got %s", oldReset.Format(time.RFC3339), gBlank.EffectiveCycleStart)
	}
	if math.Abs(g30Blank.SpentUSD-2500) > 0.01 {
		t.Fatalf("natural rollover must not wipe 30d history ($2500), got %+v", g30Blank)
	}

	// 3. 产生新周期消费并带上新 reset_time（oldReset + 7d）后，rollover 锚点自动清除
	obs3 := oldReset.Add(45 * time.Minute)
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "gap-new-spend-01", StepIndex: 1, CreatedAt: oldReset.Add(40 * time.Minute).Format(time.RFC3339), Model: "gemini-gap-100", OutputTokens: 1_000_000}, // $100
	}, obs3); err != nil {
		t.Fatalf("InsertUsageEvents new cycle: %v", err)
	}
	store.SetNowFunc(func() time.Time { return obs3 })
	res3, err := store.UpsertQuotaSnapshotDetailedContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "gemini-weekly",
		RemainingFraction: 0.94,
		ResetTime:         oldReset.Add(7 * 24 * time.Hour).Format(time.RFC3339),
		ObservedAt:        obs3.Format(time.RFC3339),
	}, storage.QuotaSourceCLI, m.ID, storage.QuotaSnapshotUpsertOptions{})
	if err != nil {
		t.Fatalf("upsert active new cycle snapshot: %v", err)
	}
	if res3.DetectedResetAt != "" {
		t.Fatalf("rollover anchor must clear once new reset_time arrives, got %+v", res3)
	}
	eng.SetNowFunc(func() time.Time { return obs3.Add(time.Minute) })
	repActive, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool active: %v", err)
	}
	gActive := repActive.AllPoolSummaries[pricing.PoolGemini]["7d"]
	if !gActive.HasOfficialSnapshot || math.Abs(gActive.SpentUSD-100) > 0.01 || gActive.CycleResetAt != "" {
		t.Fatalf("expected clean active new cycle with $100 spent and empty CycleResetAt, got %+v", gActive)
	}
}

func TestCycleStartOverrideBlocksTruncatedCalibrationAndRolloverEqualityDisablesOverride(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("校准防护与等值边界测试", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	m, _, err := store.CreateMember(cp.ID, "guard-sym@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "claude-sym-10", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolClaudeGPT, OutputPrice: 10,
	}); err != nil {
		t.Fatalf("UpsertPricing: %v", err)
	}

	// 1. 验证 MinSensiblePoolCapUSD 对称下限公式
	if got := MinSensiblePoolCapUSD("7d", 50); math.Abs(got-12.5) > 1e-9 {
		t.Fatalf("7d ref=$50 floor want $12.5, got %.2f", got)
	}
	if got := MinSensiblePoolCapUSD("5h", 25); math.Abs(got-6.25) > 1e-9 {
		t.Fatalf("5h ref=$25 floor want $6.25, got %.2f", got)
	}
	if got := MinSensiblePoolCapUSD("7d", 2400); math.Abs(got-30.0) > 1e-9 {
		t.Fatalf("7d ref=$2400 floor want $30 (Pro compatible), got %.2f", got)
	}
	if got := MinSensiblePoolCapUSD("5h", 600); math.Abs(got-10.0) > 1e-9 {
		t.Fatalf("5h ref=$600 floor want $10, got %.2f", got)
	}

	// 2. 验证 official_rollover 锚点与 cycle_start_override 相等时，override 彻底失效且不伪造 ResetTime
	now := time.Date(2026, 12, 31, 2, 38, 0, 0, time.UTC)
	rolloverAt := time.Date(2026, 12, 30, 20, 1, 13, 0, time.UTC)
	boundsEq := ComputeWindowBounds("7d", storage.PoolSetting{
		Pool:               pricing.PoolClaudeGPT,
		Cap7dUSD:           50,
		CycleStartOverride: rolloverAt.Format(time.RFC3339),
	}, &storage.QuotaSnapshot{
		BucketID:          "3p-weekly",
		RemainingFraction: 1.0,
		ResetTime:         "",
		ObservedAt:        now.Add(-10 * time.Minute).Format(time.RFC3339),
		DetectedResetAt:   rolloverAt.Format(time.RFC3339),
		ResetReason:       storage.QuotaResetReasonOfficialRollover,
	}, now, DefaultLocation())
	if boundsEq.CycleStartIsOverride || boundsEq.ResetTime != "" || boundsEq.CycleResetAt != rolloverAt.Format(time.RFC3339) {
		t.Fatalf("rollover == cycle_start_override must disable override and keep empty ResetTime, got %+v", boundsEq)
	}

	// 3. 验证无 override 时，极端漏报导致反推值低于合理下限（如 $2.33 / 0.39 = $5.97 < $12.50）会被自动拒绝，不污染有效上限与持久化
	if _, err := store.InsertUsageEvents(cp.ID, m.ID, []scanner.UsageRecord{
		{SessionHash: "underrep-cld-001", StepIndex: 1, CreatedAt: "2026-12-28T10:00:00Z", Model: "claude-sym-10", OutputTokens: 233_000}, // $2.33
	}, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}
	evalNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	store.SetNowFunc(func() time.Time { return evalNow })
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID:          "3p-weekly",
		RemainingFraction: 0.61,
		ResetTime:         "2026-12-30T20:01:13Z",
		ObservedAt:        "2026-12-30T11:55:00Z",
	}, storage.QuotaSourceCLI, m.ID); err != nil {
		t.Fatalf("UpsertQuotaSnapshot: %v", err)
	}
	eng := New(store, DefaultLocation(), nil)
	eng.SetNowFunc(func() time.Time { return evalNow })
	rep, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}
	c7 := rep.AllPoolSummaries[pricing.PoolClaudeGPT]["7d"]
	if c7.CapSource != "reference" || math.Abs(c7.EffectiveCapUSD-50.0) > 0.01 {
		t.Fatalf("distorted $5.97 liveCap (< $12.50 floor) must fall back to reference $50, got %+v", c7)
	}
	if _, err := eng.CheckAndAlert(cp.ID); err != nil {
		t.Fatalf("CheckAndAlert: %v", err)
	}
	ps, err := store.GetPoolSetting(cp.ID, pricing.PoolClaudeGPT)
	if err != nil || ps == nil || ps.Cap7dCalibrated != 0 {
		t.Fatalf("distorted liveCap must not be persisted into cap_7d_calibrated, got %+v err=%v", ps, err)
	}
}

func TestThirtyDayWindowIsPureStatsNoDefaultAlertsAndExplicitRuleSafe(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	cp, _, err := store.CreateCarpool("30d纯统计车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool: %v", err)
	}
	xialu, _, err := store.CreateMember(cp.ID, "xialu352@example.com", "xialu352", "", "801", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember xialu: %v", err)
	}
	for _, name := range []string{"m2", "m3", "m4"} {
		if _, _, err := store.CreateMember(cp.ID, name+"@example.com", name, "", "", storage.RoleMember, 1, -1, -1); err != nil {
			t.Fatalf("CreateMember %s: %v", name, err)
		}
	}
	if _, err := store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:     true,
		BotToken:    "801:PURE30D",
		AdminChatID: "801",
	}); err != nil {
		t.Fatalf("UpdateTelegramConfig: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "gem-pure30-100", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolGemini, OutputPrice: 100,
	}); err != nil {
		t.Fatalf("UpsertPricing gemini: %v", err)
	}
	if _, err := store.UpsertPricing(cp.ID, pricing.ModelPrice{
		ModelPattern: "cld-pure30-10", MatchType: pricing.MatchTypeExact, Pool: pricing.PoolClaudeGPT, OutputPrice: 10,
	}); err != nil {
		t.Fatalf("UpsertPricing claude: %v", err)
	}
	// 清空默认规则并模拟线上 cap_30d_usd=0、cap_7d_calibrated=$2269.30
	rules, _ := store.ListLimitRules(cp.ID)
	for _, r := range rules {
		_ = store.DeleteLimitRule(cp.ID, r.ID)
	}
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool: pricing.PoolGemini, Cap5hUSD: 600, Cap7dUSD: 2400, Cap30dUSD: 0,
	}); err != nil {
		t.Fatalf("UpsertPoolSetting gemini: %v", err)
	}
	if _, err := store.UpsertPoolSetting(cp.ID, storage.PoolSetting{
		Pool: pricing.PoolClaudeGPT, Cap5hUSD: 25, Cap7dUSD: 50, Cap30dUSD: 0,
	}); err != nil {
		t.Fatalf("UpsertPoolSetting claude: %v", err)
	}
	if err := store.RecordCalibratedPoolCap(cp.ID, pricing.PoolGemini, "7d", "prior-7d", 2269.30, 0.20); err != nil {
		t.Fatalf("RecordCalibratedPoolCap: %v", err)
	}

	now := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	// 15 天前（仅在 30d 内、不在 5h/7d 内）高额消耗：Gemini $2,800（超过原伪上限 $2,431.40 的 115%），Claude $500（超过原伪上限 $50 的 1000%）
	if _, err := store.InsertUsageEvents(cp.ID, xialu.ID, []scanner.UsageRecord{
		{SessionHash: "p30-gem-00000001", StepIndex: 1, CreatedAt: now.Add(-15 * 24 * time.Hour).Format(time.RFC3339), Model: "gem-pure30-100", OutputTokens: 28_000_000}, // $2800
		{SessionHash: "p30-cld-00000001", StepIndex: 1, CreatedAt: now.Add(-15 * 24 * time.Hour).Format(time.RFC3339), Model: "cld-pure30-10", OutputTokens: 50_000_000},  // $500
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}

	disp := &personalCaptureDispatcher{}
	eng := New(store, DefaultLocation(), disp)
	eng.SetNowFunc(func() time.Time { return now })

	rep, err := eng.EvaluateCarpool(cp.ID, "30d")
	if err != nil {
		t.Fatalf("EvaluateCarpool: %v", err)
	}
	// 双池 30d 池汇总均为纯月度消费统计（EffectiveCapUSD=0, ReferenceCapUSD=0）
	for _, tc := range []struct {
		pool string
		want float64
	}{
		{pricing.PoolGemini, 2800},
		{pricing.PoolClaudeGPT, 500},
	} {
		p30 := rep.AllPoolSummaries[tc.pool]["30d"]
		if p30.EffectiveCapUSD != 0 || p30.ReferenceCapUSD != 0 || math.Abs(p30.SpentUSD-tc.want) > 0.01 {
			t.Fatalf("%s 30d must be pure monthly stats (cap=0, spent=$%.2f), got %+v", tc.pool, tc.want, p30)
		}
	}
	// 成员 30d 配额状态在双池下恒为 ok、CapUSD=0、UsedPct=0
	for _, me := range rep.Members {
		if me.Member.ID != xialu.ID {
			continue
		}
		for _, q := range me.Quotas {
			if q.WindowKey == "30d" && (q.Status != "ok" || q.CapUSD != 0 || q.UsedPct != 0) {
				t.Fatalf("member 30d quota must stay pure-stats ok with zero cap, got %+v", q)
			}
		}
	}
	// CheckAndAlert 零 30d 告警
	alerts, err := eng.CheckAndAlert(cp.ID)
	if err != nil {
		t.Fatalf("CheckAndAlert: %v", err)
	}
	for _, a := range alerts {
		if containsSubstr(a.RuleKey, ":30d:") {
			t.Fatalf("must never emit default 30d alert, got %+v", a)
		}
	}

	// 验证显式创建的自定义 limit_rule 引用 ReferenceWindow="30d" 仍安全计算（不除 0）且可正常触发
	rule30, err := store.CreateLimitRule(cp.ID, storage.LimitRule{
		Name:            "自定义30d成员限额",
		Pool:            pricing.PoolGemini,
		WindowType:      "rolling",
		WindowSeconds:   20 * 86400,
		Basis:           "member_quota",
		ReferenceWindow: "30d",
		WarnPct:         80,
		LimitPct:        100,
		CooldownMinutes: 60,
		Enabled:         true,
	})
	if err != nil {
		t.Fatalf("CreateLimitRule 30d: %v", err)
	}
	repRule, err := eng.EvaluateCarpool(cp.ID, "7d")
	if err != nil {
		t.Fatalf("EvaluateCarpool with explicit 30d rule: %v", err)
	}
	foundRule := false
	for _, me := range repRule.Members {
		if me.Member.ID != xialu.ID {
			continue
		}
		for _, rs := range me.RuleStatuses {
			if rs.RuleID == rule30.ID {
				foundRule = true
				if rs.BaseUSD <= 0 || math.IsNaN(rs.UsedPct) || math.IsInf(rs.UsedPct, 0) || rs.Status != "critical" {
					t.Fatalf("explicit 30d custom rule must compute safe non-zero base and trigger critical, got %+v", rs)
				}
			}
		}
	}
	if !foundRule {
		t.Fatalf("expected explicit 30d custom rule in evaluation report")
	}

	// 验证真实 5h / 7d 窗口超限依然正常触发告警
	if _, err := store.InsertUsageEvents(cp.ID, xialu.ID, []scanner.UsageRecord{
		{SessionHash: "p30-gem-7d-00001", StepIndex: 1, CreatedAt: now.Add(-1 * time.Hour).Format(time.RFC3339), Model: "gem-pure30-100", OutputTokens: 7_000_000}, // $700 > $567.32 (7d) & > $150 (5h)
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents 5h/7d: %v", err)
	}
	alerts2, err := eng.CheckAndAlert(cp.ID)
	if err != nil {
		t.Fatalf("CheckAndAlert 5h/7d: %v", err)
	}
	saw5h, saw7d, sawCustom := false, false, false
	for _, a := range alerts2 {
		if containsSubstr(a.RuleKey, ":30d:") {
			t.Fatalf("must still never emit default 30d alert, got %+v", a)
		}
		if a.RuleKey == fmt.Sprintf("member_window_quota:%d:gemini:5h:critical", xialu.ID) {
			saw5h = true
		}
		if a.RuleKey == fmt.Sprintf("member_window_quota:%d:gemini:7d:critical", xialu.ID) {
			saw7d = true
		}
		if a.RuleKey == fmt.Sprintf("custom_limit_rule:%d:%d:critical", rule30.ID, xialu.ID) {
			sawCustom = true
		}
	}
	if !saw5h || !saw7d || !sawCustom {
		t.Fatalf("expected 5h=%v 7d=%v custom30d=%v alerts to fire normally, got %+v", saw5h, saw7d, sawCustom, alerts2)
	}
}
