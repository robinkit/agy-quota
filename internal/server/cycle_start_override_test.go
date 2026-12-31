package server

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func TestCycleStartOverrideDualPoolIsolationAutoExpireAndLowSampleGuard(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "cycle_override.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const ownerKey = "agy_own_cycle_override_owner_key"
	boot, err := store.EnsureBootstrap(ownerKey)
	if err != nil {
		t.Fatal(err)
	}

	srv := New(store)
	// 模拟 2026-12-25 10:00 UTC+8 (02:00 UTC)
	fixedNow := time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 成员上车
	_, tokA, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "alice@gmail.com", "Alice", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, tokB, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "bob@gmail.com", "Bob", "agent")
	if err != nil {
		t.Fatal(err)
	}

	// 站长登录获取 Cookie
	ownerResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/login", "", map[string]any{"owner_key": ownerKey})
	if ownerResp.StatusCode != http.StatusOK {
		t.Fatalf("owner login want 200, got %d", ownerResp.StatusCode)
	}
	var ownerCookie *http.Cookie
	for _, c := range ownerResp.Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}
	if ownerCookie == nil {
		t.Fatal("missing owner cookie")
	}

	// 上报历史流水（12/24 12:00Z）与重置后新流水（12/25 00:30Z = 东八区 08:30）
	// Gemini: gemini-4-carbon-high 输出单价 $60 / 1M tokens（Antigravity 3× 权重价）
	// Claude: claude-sonnet-5-5-medium 输出单价 $10 / 1M tokens
	resetTime := time.Date(2026, 12, 30, 10, 51, 49, 0, time.UTC)
	ingA := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokA, map[string]any{
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "gem-old-1224",
				StepIndex:    1,
				CreatedAt:    time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 5_000_000, // $300 (12/24 旧流水)
			},
			{
				SessionHash:  "gem-new-1225",
				StepIndex:    1,
				CreatedAt:    time.Date(2026, 12, 25, 0, 30, 0, 0, time.UTC).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 1_000_000, // $60 (12/25 08:30 新流水)
			},
			{
				SessionHash:  "cld-old-1224",
				StepIndex:    1,
				CreatedAt:    time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
				Model:        "claude-sonnet-5-5-medium",
				OutputTokens: 1_500_000, // $15 (12/24 流水，Claude 未重置)
			},
		},
		"official_quotas": []storage.OfficialQuotaSnapshot{
			{
				BucketID:          "gemini-weekly",
				RemainingFraction: 0.984, // 剩余 98.4%，已用 1.6% (< 5% 低样本)
				ResetTime:         resetTime.Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-5 * time.Minute).Format(time.RFC3339),
			},
			{
				BucketID:          "3p-weekly",
				RemainingFraction: 0.667, // 剩余 66.7%，已用 33.3% (>= 5%)
				ResetTime:         resetTime.Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-5 * time.Minute).Format(time.RFC3339),
			},
		},
	})
	if ingA.StatusCode != http.StatusOK {
		t.Fatalf("ingest A want 200, got %d", ingA.StatusCode)
	}
	ingB := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokB, map[string]any{
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "cld-new-1225",
				StepIndex:    1,
				CreatedAt:    time.Date(2026, 12, 25, 0, 30, 0, 0, time.UTC).Format(time.RFC3339),
				Model:        "claude-sonnet-5-5-medium",
				OutputTokens: 500_000, // $5
			},
		},
	})
	if ingB.StatusCode != http.StatusOK {
		t.Fatalf("ingest B want 200, got %d", ingB.StatusCode)
	}

	// 站长仅对 Gemini 池设置本周期起算时间为 2026-12-25 08:00:00+08:00（即 2026-12-25T00:00:00Z）
	setOv := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cycle_start_override": "2026-12-25T08:00:00+08:00",
	})
	if setOv.StatusCode != http.StatusOK {
		t.Fatalf("set gemini cycle_start_override want 200, got %d", setOv.StatusCode)
	}

	// 1. 验证 7d + pool=all：双池隔离 + Gemini 低样本(<5%)回退参考池，Claude (>=5%)正常按实测满池均摊
	dash7dAll := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", tokA)
	gem7 := dash7dAll.Team.Pools[pricing.PoolGemini]
	cld7 := dash7dAll.Team.Pools[pricing.PoolClaudeGPT]

	if math.Abs(gem7.CostUSD-60.0) > 1e-4 {
		t.Fatalf("gemini 7d cost with override want $60 (excluding 12/24 $300), got %v", gem7.CostUSD)
	}
	if !gem7.CycleStartIsOverride || gem7.CycleStartOverride != "2026-12-25T00:00:00Z" || gem7.EffectiveCycleStart != "2026-12-25T00:00:00Z" {
		t.Fatalf("gemini 7d override metadata mismatch: %+v", gem7)
	}
	if !gem7.ImpliedPoolLowSample || gem7.ImpliedPoolUSD != nil || gem7.CapSource != "reference" || math.Abs(gem7.EffectiveCapUSD-2400.0) > 1e-2 {
		t.Fatalf("gemini used=1.6%% (<5%%) must trigger low_sample fallback to reference $2400, got %+v", gem7)
	}

	if math.Abs(cld7.CostUSD-20.0) > 1e-4 {
		t.Fatalf("claude 7d cost must remain $20 ($15+$5, unaffected by gemini override), got %v", cld7.CostUSD)
	}
	if cld7.CycleStartIsOverride || cld7.CycleStartOverride != "" || cld7.EffectiveCycleStart != resetTime.Add(-7*24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("claude 7d override metadata should stay default: %+v", cld7)
	}
	// Claude 已用 33.3% >= 5% -> 实测满池 = $20 / 0.333 = $60.06
	if cld7.ImpliedPoolLowSample || cld7.ImpliedPoolUSD == nil || cld7.CapSource != "calibrated" || math.Abs(*cld7.ImpliedPoolUSD-60.06) > 0.05 {
		t.Fatalf("claude used=33.3%% (>=5%%) should calibrate implied pool ~$60.06, got %+v", cld7)
	}
	if math.Abs(dash7dAll.Team.TotalCostUSD-80.0) > 1e-4 {
		t.Fatalf("pool=all 7d team total want $80 ($60+$20), got %v", dash7dAll.Team.TotalCostUSD)
	}

	// 2. 验证 5h / today / 30d 不受 cycle_start_override 影响，历史数据完整保留
	dash30d := fetchDashboard(t, ts.URL+"/api/dashboard?window=30d&pool=all", tokA)
	gem30 := dash30d.Team.Pools[pricing.PoolGemini]
	if math.Abs(gem30.CostUSD-360.0) > 1e-4 || gem30.CycleStartIsOverride {
		t.Fatalf("30d must preserve full history ($360) and not apply override, got %+v", gem30)
	}
	dashToday := fetchDashboard(t, ts.URL+"/api/dashboard?window=today&pool=all", tokA)
	if dashToday.Team.Pools[pricing.PoolGemini].CycleStartIsOverride || math.Abs(dashToday.Team.Pools[pricing.PoolGemini].CostUSD-60.0) > 1e-4 {
		t.Fatalf("today window must not apply override, got %+v", dashToday.Team.Pools[pricing.PoolGemini])
	}
	dash5h := fetchDashboard(t, ts.URL+"/api/dashboard?window=5h&pool=all", tokA)
	if dash5h.Team.Pools[pricing.PoolGemini].CycleStartIsOverride || math.Abs(dash5h.Team.Pools[pricing.PoolGemini].CostUSD-60.0) > 1e-4 {
		t.Fatalf("5h window must not apply override, got %+v", dash5h.Team.Pools[pricing.PoolGemini])
	}

	// 3. 验证 cycle_start_override 截断官方周期时绝不用部分消费反推满池，且清除 override 后 <5% 与 >=5% 边界正常
	updateGemSnap := func(remFrac float64, obs time.Time, reset time.Time) {
		r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokA, map[string]any{
			"official_quotas": []storage.OfficialQuotaSnapshot{
				{
					BucketID:          "gemini-weekly",
					RemainingFraction: remFrac,
					ResetTime:         reset.Format(time.RFC3339),
					ObservedAt:        obs.Format(time.RFC3339),
				},
			},
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("update gemini snap want 200, got %d", r.StatusCode)
		}
	}
	// 3a. override 仍生效时，即使官方已用达到 5.0%（剩余 95.0%），也不能拿截断后的 $60 / 0.05 污染池容
	updateGemSnap(0.950, fixedNow.Add(-3*time.Minute), resetTime)
	dashOv50 := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=gemini", tokA)
	gOv50 := dashOv50.Team.Pools[pricing.PoolGemini]
	if !gOv50.CycleStartIsOverride || gOv50.ImpliedPoolUSD != nil || gOv50.CapSource != "reference" || math.Abs(gOv50.EffectiveCapUSD-2400.0) > 1e-2 {
		t.Fatalf("active cycle_start_override must not calibrate implied pool from truncated spend, got %+v", gOv50)
	}

	// 3b. 清除 override 后，完整周期消费 $360 ($300+$60) 精确检验 <5%（4.9% 低样本）与 >=5%（5.0% -> $360/0.05=$7200）边界
	clearOv := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cycle_start_override": "",
	})
	if clearOv.StatusCode != http.StatusOK {
		t.Fatalf("clear gemini override want 200, got %d", clearOv.StatusCode)
	}
	updateGemSnap(0.951, fixedNow.Add(-2*time.Minute), resetTime)
	dashLow49 := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=gemini", tokA)
	g49 := dashLow49.Team.Pools[pricing.PoolGemini]
	if !g49.ImpliedPoolLowSample || g49.ImpliedPoolUSD != nil || g49.CapSource != "reference" || dashLow49.Team.ImpliedPoolUSD != nil || dashLow49.Team.EffectiveCapSource != "reference" {
		t.Fatalf("4.9%% used must stay low_sample without implied_pool_usd, got pool=%+v team=%+v", g49, dashLow49.Team)
	}
	updateGemSnap(0.950, fixedNow.Add(-1*time.Minute), resetTime)
	dashOk50 := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=gemini", tokA)
	g50 := dashOk50.Team.Pools[pricing.PoolGemini]
	if g50.ImpliedPoolLowSample || g50.ImpliedPoolUSD == nil || math.Abs(*g50.ImpliedPoolUSD-7200.0) > 1e-2 || g50.CapSource != "calibrated" || math.Abs(g50.EffectiveCapUSD-7200.0) > 1e-2 {
		t.Fatalf("5.0%% used without override must activate full-cycle calibrated implied pool $7200, got %+v", g50)
	}

	// 重新设置 override 以验证进入下个自然周期自动失效
	reSetOv := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cycle_start_override": "2026-12-25T08:00:00+08:00",
	})
	if reSetOv.StatusCode != http.StatusOK {
		t.Fatalf("re-set gemini override want 200, got %d", reSetOv.StatusCode)
	}

	// 4. 验证进入下个自然周期（reset_time - 7d >= cycle_start_override）后自动无痕失效
	nextNow := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return nextNow }
	nextReset := time.Date(2027, 1, 6, 10, 51, 49, 0, time.UTC) // baseStart = 2026-12-30T10:51:49Z > 2026-12-25T00:00:00Z
	updateGemSnap(0.90, nextNow.Add(-1*time.Minute), nextReset)

	dashNextCycle := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=gemini", tokA)
	gNext := dashNextCycle.Team.Pools[pricing.PoolGemini]
	if gNext.CycleStartIsOverride {
		t.Fatalf("override must auto-expire in next natural cycle, got %+v", gNext)
	}
	if gNext.EffectiveCycleStart != nextReset.Add(-7*24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("next cycle effective_cycle_start mismatch: got %s", gNext.EffectiveCycleStart)
	}
	// 同步校验 /api/dashboard 中由 guard.Engine 计算的成员 7d Quotas 与顶层池子汇总口径完全一致（已排除旧周期流水）
	for _, mc := range dashNextCycle.Members {
		for _, q := range mc.Quotas {
			if q.Pool == pricing.PoolGemini && q.WindowKey == "7d" && q.SpentUSD > 0.01 {
				t.Fatalf("member %s gemini 7d quota must also exclude pre-reset spend after rollover, got %+v", mc.Name, q)
			}
		}
	}
}

func TestAdminPoolsCycleStartOverrideValidationAndAuth(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "admin_pools.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const ownerKey = "agy_own_admin_pools_key"
	boot, err := store.EnsureBootstrap(ownerKey)
	if err != nil {
		t.Fatal(err)
	}

	srv := New(store)
	fixedNow := time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 站长 Cookie
	ownerLogin := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/login", "", map[string]any{"owner_key": ownerKey})
	var ownerCookie *http.Cookie
	for _, c := range ownerLogin.Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}
	// 普通访客 Cookie
	enterResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/enter", "", map[string]any{"code": boot.DefaultCarpoolCode})
	var viewerCookie *http.Cookie
	for _, c := range enterResp.Cookies() {
		if c.Name == sessionCookieName {
			viewerCookie = c
		}
	}

	// 1. 无权限访问 GET / PUT /api/admin/pools -> 401 / 403
	if r := mustJSONReq(t, http.MethodGet, ts.URL+"/api/admin/pools", "", nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthed GET /api/admin/pools want 401, got %d", r.StatusCode)
	}
	if r := mustCookieReq(t, http.MethodGet, ts.URL+"/api/admin/pools", viewerCookie, ts.URL, "agy-quota", nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer GET /api/admin/pools want 403, got %d", r.StatusCode)
	}
	if r := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", viewerCookie, ts.URL, "agy-quota", map[string]any{
		"cycle_start_override": "2026-12-25T00:00:00Z",
	}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer PUT /api/admin/pools/gemini want 403, got %d", r.StatusCode)
	}

	// 2. 站长缺 CSRF 头 -> 403
	if r := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "", map[string]any{
		"cycle_start_override": "2026-12-25T00:00:00Z",
	}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF header want 403, got %d", r.StatusCode)
	}

	// 3. 非法时间格式 -> 400
	for _, bad := range []string{"2026-12-25 08:00", "not-a-timestamp", "2026-12-25"} {
		if r := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
			"cycle_start_override": bad,
		}); r.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid RFC3339 %q want 400, got %d", bad, r.StatusCode)
		}
	}

	// 4. 未来时间（> now + 5m）-> 400
	if r := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cycle_start_override": fixedNow.Add(10 * time.Minute).Format(time.RFC3339),
	}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("future override (> now+5m) want 400, got %d", r.StatusCode)
	}

	// 5. 非法池名 -> 400
	if r := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/invalid_pool", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cycle_start_override": "2026-12-25T00:00:00Z",
	}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid pool name want 400, got %d", r.StatusCode)
	}

	// 6. 合法保存 -> 200 并通过 GET /api/admin/pools 读回归一化 UTC 值
	saveResp := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cap_5h_usd":           620,
		"cap_7d_usd":           2500,
		"cycle_start_override": "2026-12-25T08:00:00+08:00",
	})
	if saveResp.StatusCode != http.StatusOK {
		t.Fatalf("save pool with override want 200, got %d", saveResp.StatusCode)
	}

	getResp := mustCookieReq(t, http.MethodGet, ts.URL+"/api/admin/pools", ownerCookie, ts.URL, "agy-quota", nil)
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/admin/pools want 200, got %d", getResp.StatusCode)
	}
	var poolsBody struct {
		PoolSettings map[string]storage.PoolSetting `json:"pool_settings"`
	}
	_ = json.NewDecoder(getResp.Body).Decode(&poolsBody)
	if gem := poolsBody.PoolSettings[pricing.PoolGemini]; gem.Cap5hUSD != 620 || gem.Cap7dUSD != 2500 || gem.CycleStartOverride != "2026-12-25T00:00:00Z" {
		t.Fatalf("GET /api/admin/pools unexpected gemini setting: %+v", gem)
	}

	// 7. 仅改参考额度且未传 cycle_start_override -> 不得静默清空既有 override
	partialResp := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cap_5h_usd": 640,
		"cap_7d_usd": 2600,
	})
	if partialResp.StatusCode != http.StatusOK {
		t.Fatalf("partial cap update want 200, got %d", partialResp.StatusCode)
	}
	var partialBody struct {
		PoolSettings map[string]storage.PoolSetting `json:"pool_settings"`
	}
	_ = json.NewDecoder(partialResp.Body).Decode(&partialBody)
	if gem := partialBody.PoolSettings[pricing.PoolGemini]; gem.Cap5hUSD != 640 || gem.CycleStartOverride != "2026-12-25T00:00:00Z" {
		t.Fatalf("omitting cycle_start_override must preserve existing value, got %+v", gem)
	}

	// 8. 显式传空串清除 -> 恢复默认空串且保留参考额度
	clearResp := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cycle_start_override": "",
	})
	if clearResp.StatusCode != http.StatusOK {
		t.Fatalf("clear override want 200, got %d", clearResp.StatusCode)
	}
	var clearBody struct {
		PoolSettings map[string]storage.PoolSetting `json:"pool_settings"`
	}
	_ = json.NewDecoder(clearResp.Body).Decode(&clearBody)
	if gem := clearBody.PoolSettings[pricing.PoolGemini]; gem.Cap5hUSD != 640 || gem.Cap7dUSD != 2600 || gem.CycleStartOverride != "" {
		t.Fatalf("clearing override should set empty string and preserve caps, got %+v", gem)
	}
}
