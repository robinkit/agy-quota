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

func TestPureCarpoolCodeIdentityPickerAndCrossCarpoolIDOR(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_test_identity_owner_key")
	if err != nil {
		t.Fatal(err)
	}
	cpB, codeB, err := store.CreateCarpool("二号家庭组", 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = codeB

	srv := New(store)
	fixedNow := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 准备车队 A 两位成员与车队 B 一位成员
	mA1, tokA1, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "alice@gmail.com", "爱丽丝", "agent")
	if err != nil {
		t.Fatal(err)
	}
	mA2, _, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "bob@gmail.com", "鲍勃", "agent")
	if err != nil {
		t.Fatal(err)
	}
	mB1, _, _, err := store.JoinCarpoolByEmail(cpB.ID, "charlie@gmail.com", "查理", "agent")
	if err != nil {
		t.Fatal(err)
	}
	// 上报一点消耗以便测试校准
	_ = mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokA1, map[string]any{
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "1111222233334444",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-1 * time.Hour).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 1_000_000, // $60
			},
		},
	})

	// 1. 纯拼车码进入车队主页 -> 直接查看全队，且返回可选成员列表
	enterResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/enter", "", map[string]any{
		"code": boot.DefaultCarpoolCode,
	})
	if enterResp.StatusCode != http.StatusOK {
		t.Fatalf("enter want 200, got %d", enterResp.StatusCode)
	}
	var sessCookie *http.Cookie
	for _, c := range enterResp.Cookies() {
		if c.Name == sessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || !sessCookie.HttpOnly || sessCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly SameSite=Lax cookie, got %+v", sessCookie)
	}

	dashViewer := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", sessCookie)
	if dashViewer.Role != storage.SessionTypeViewer || dashViewer.CurrentMember != nil {
		t.Fatalf("expected viewer mode before selecting identity: role=%s member=%+v", dashViewer.Role, dashViewer.CurrentMember)
	}
	if len(dashViewer.CarpoolMembers) != 2 {
		t.Fatalf("expected 2 carpool member options in topbar dropdown, got %d", len(dashViewer.CarpoolMembers))
	}

	// 2. 跨车队 IDOR 攻击：尝试选车队 B 的成员 ID -> 必须返回 403
	idorResp := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/select-identity", sessCookie, ts.URL, "agy-quota", map[string]any{
		"member_id": mB1.ID,
	})
	if idorResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-carpool select-identity want 403, got %d", idorResp.StatusCode)
	}

	// 3. 缺 CSRF 头的切换身份请求 -> 返回 403
	csrfResp := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/select-identity", sessCookie, ts.URL, "", map[string]any{
		"member_id": mA2.ID,
	})
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF header on select-identity want 403, got %d", csrfResp.StatusCode)
	}

	// 4. 正常点选自己邮箱（Bob）-> 持久绑定到当前会话，可改自己昵称和发起校准，但绝不能调用站长接口
	selBob := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/select-identity", sessCookie, ts.URL, "agy-quota", map[string]any{
		"member_id": mA2.ID,
	})
	if selBob.StatusCode != http.StatusOK {
		t.Fatalf("select bob want 200, got %d", selBob.StatusCode)
	}
	dashBob := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", sessCookie)
	if dashBob.CurrentMember == nil || dashBob.CurrentMember.ID != mA2.ID || dashBob.CanManageCarpool {
		t.Fatalf("unexpected dashboard after selecting bob: member=%+v canManage=%v", dashBob.CurrentMember, dashBob.CanManageCarpool)
	}
	// 改自己备注成功
	renameBob := mustCookieReq(t, http.MethodPut, ts.URL+"/api/member/profile", sessCookie, ts.URL, "agy-quota", map[string]any{
		"name": "小鲍",
	})
	if renameBob.StatusCode != http.StatusOK {
		t.Fatalf("bob rename self want 200, got %d", renameBob.StatusCode)
	}
	// 已删除的撞限流校准端点返回 404/405
	calBob := mustCookieReq(t, http.MethodPost, ts.URL+"/api/calibrations", sessCookie, ts.URL, "agy-quota", map[string]any{
		"pool":        pricing.PoolGemini,
		"window_type": "5h",
	})
	if calBob.StatusCode != http.StatusNotFound && calBob.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("removed /api/calibrations want 404/405, got %d", calBob.StatusCode)
	}
	// 越权调用站长接口一律 403（即使选择的是首位 captain 也不行）
	selAlice := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/select-identity", sessCookie, ts.URL, "agy-quota", map[string]any{
		"member_id": mA1.ID,
	})
	if selAlice.StatusCode != http.StatusOK {
		t.Fatalf("select alice want 200, got %d", selAlice.StatusCode)
	}
	if r := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/lock", sessCookie, ts.URL, "agy-quota", map[string]any{"locked": true}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("selected captain must not lock carpool (want 403), got %d", r.StatusCode)
	}
	if r := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", sessCookie, ts.URL, "agy-quota", map[string]any{"cap_5h_usd": 100, "cap_7d_usd": 500}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("selected captain must not edit pools (want 403), got %d", r.StatusCode)
	}

	// 5. 切回「仅查看全队」（member_id=0）-> 清除身份，不可再调用修改备注
	clearResp := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/select-identity", sessCookie, ts.URL, "agy-quota", map[string]any{
		"member_id": 0,
	})
	if clearResp.StatusCode != http.StatusOK {
		t.Fatalf("clear identity want 200, got %d", clearResp.StatusCode)
	}
	if r := mustCookieReq(t, http.MethodPut, ts.URL+"/api/member/profile", sessCookie, ts.URL, "agy-quota", map[string]any{"name": "非法修改"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("cleared viewer must not update profile (want 403), got %d", r.StatusCode)
	}
}

func TestOfficialQuotaSnapshotsWindowAlignmentAndImpliedPool(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "official.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_official_test_key")
	if err != nil {
		t.Fatal(err)
	}
	// 验证新库默认官方参考额度：Gemini 5h=$600 / 7d=$2400，Claude & GPT 5h=$25 / 7d=$50
	psMap, err := store.ListPoolSettings(boot.DefaultCarpool.ID)
	if err != nil {
		t.Fatal(err)
	}
	if psMap[pricing.PoolGemini].Cap5hUSD != 600 || psMap[pricing.PoolGemini].Cap7dUSD != 2400 {
		t.Fatalf("unexpected default gemini reference caps: %+v", psMap[pricing.PoolGemini])
	}
	if psMap[pricing.PoolClaudeGPT].Cap5hUSD != 25 || psMap[pricing.PoolClaudeGPT].Cap7dUSD != 50 {
		t.Fatalf("unexpected default claude reference caps: %+v", psMap[pricing.PoolClaudeGPT])
	}

	srv := New(store)
	fixedNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	_, tok, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "alice@gmail.com", "Alice", "agent")
	if err != nil {
		t.Fatal(err)
	}

	// 官方 Gemini 周池重置时间 = 2026-12-30T10:00:00Z -> 官方周窗口 = [2026-12-23T10:00:00Z, 2026-12-30T10:00:00Z]
	gemReset := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	// 放一条窗口外（2026-12-22T09:00:00Z，虽在近 7 天内但早于官方周窗口起点！）和一条窗口内（2026-12-23T15:00:00Z）的记录
	ingResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tok, map[string]any{
		"agent_version": "0.5.0",
		"agent_os":      "windows/amd64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "outside-official-win",
				StepIndex:    1,
				CreatedAt:    time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 5_000_000, // $300 (不应计入对齐后的官方周期！)
			},
			{
				SessionHash:  "inside-official-win",
				StepIndex:    1,
				CreatedAt:    time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 4_000_000, // $240 (在官方周期内，@ $60/1M)
			},
		},
		"official_quotas": []storage.OfficialQuotaSnapshot{
			{
				BucketID:          "gemini-weekly",
				RemainingFraction: 0.90, // 已用 10%，反推满池 = $240 / 0.10 = $2400
				ResetTime:         gemReset.Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-5 * time.Minute).Format(time.RFC3339),
			},
			{
				BucketID:          "3p-weekly",
				RemainingFraction: 1.0, // 未消耗，无 reset_time
				ObservedAt:        fixedNow.Add(-5 * time.Minute).Format(time.RFC3339),
			},
			{
				BucketID:          "gemini-5h",
				RemainingFraction: 0.995, // 仅消耗 0.5% (<1%) -> 不得乱除反推 implied_pool_usd
				ResetTime:         fixedNow.Add(3 * time.Hour).Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-5 * time.Minute).Format(time.RFC3339),
			},
			{
				BucketID:          "invalid-bucket",
				RemainingFraction: 0.5,
				ObservedAt:        fixedNow.Format(time.RFC3339),
			},
		},
	})
	if ingResp.StatusCode != http.StatusOK {
		t.Fatalf("ingest with official_quotas want 200, got %d", ingResp.StatusCode)
	}
	var ingBody struct {
		OfficialQuotasUpdated int `json:"official_quotas_updated"`
	}
	_ = json.NewDecoder(ingResp.Body).Decode(&ingBody)
	if ingBody.OfficialQuotasUpdated != 3 {
		t.Fatalf("expected 3 valid official_quotas updated, got %d", ingBody.OfficialQuotasUpdated)
	}

	// 防离线旧包倒灌：发送 observed_at 更早的旧快照（remaining=0.50）应被忽略
	staleIng := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tok, map[string]any{
		"official_quotas": []storage.OfficialQuotaSnapshot{
			{
				BucketID:          "gemini-weekly",
				RemainingFraction: 0.50,
				ResetTime:         gemReset.Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-30 * time.Minute).Format(time.RFC3339),
			},
		},
	})
	if staleIng.StatusCode != http.StatusOK {
		t.Fatalf("stale ingest want 200, got %d", staleIng.StatusCode)
	}
	var staleBody struct {
		OfficialQuotasUpdated int `json:"official_quotas_updated"`
	}
	_ = json.NewDecoder(staleIng.Body).Decode(&staleBody)
	if staleBody.OfficialQuotasUpdated != 0 {
		t.Fatalf("older observed_at snapshot must be ignored, got updated=%d", staleBody.OfficialQuotasUpdated)
	}

	// 1. 验证 7d 看板：Gemini 精确对齐官方周期（仅计入 $240，排除 $300），remaining=90%，implied=$2400；Claude remaining=100% 无 reset_time
	dash7d := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", tok)
	gem7 := dash7d.Team.Pools[pricing.PoolGemini]
	if !gem7.OfficialAvailable || gem7.QuotaSource != "official_agy_usage" {
		t.Fatalf("expected gemini 7d official_available=true, got %+v", gem7)
	}
	if math.Abs(gem7.CostUSD-240.0) > 1e-4 {
		t.Fatalf("expected official-aligned gemini cost $240 (excluding pre-reset $300), got %v", gem7.CostUSD)
	}
	if gem7.OfficialRemainingPct == nil || math.Abs(*gem7.OfficialRemainingPct-90.0) > 1e-4 {
		t.Fatalf("expected gemini official_remaining_pct=90, got %v", gem7.OfficialRemainingPct)
	}
	if gem7.ImpliedPoolUSD == nil || math.Abs(*gem7.ImpliedPoolUSD-2400.0) > 1e-2 {
		t.Fatalf("expected gemini implied_pool_usd=2400, got %v", gem7.ImpliedPoolUSD)
	}

	cld7 := dash7d.Team.Pools[pricing.PoolClaudeGPT]
	if !cld7.OfficialAvailable || cld7.OfficialRemainingPct == nil || *cld7.OfficialRemainingPct != 100.0 || cld7.OfficialResetAt != "" {
		t.Fatalf("expected claude 7d remaining=100%% without reset_time, got %+v", cld7)
	}
	if cld7.ImpliedPoolUSD != nil {
		t.Fatalf("expected nil implied_pool_usd when remaining=100%%, got %v", *cld7.ImpliedPoolUSD)
	}

	// 2. 验证 5h 看板：Gemini 已用仅 0.5% (<1%) -> 不得计算 implied_pool_usd（避免极小分母放大误差）
	dash5h := fetchDashboard(t, ts.URL+"/api/dashboard?window=5h&pool=gemini", tok)
	gem5 := dash5h.Team.Pools[pricing.PoolGemini]
	if !gem5.OfficialAvailable || gem5.OfficialRemainingPct == nil || math.Abs(*gem5.OfficialRemainingPct-99.5) > 1e-4 {
		t.Fatalf("expected gemini 5h remaining=99.5%%, got %+v", gem5)
	}
	if gem5.ImpliedPoolUSD != nil {
		t.Fatalf("expected nil implied_pool_usd when used < 1%%, got %v", *gem5.ImpliedPoolUSD)
	}
}

func TestManualOfficialQuotaEndpointAndCSRF(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "manual_official.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_manual_official_key")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)
	fixedNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	_, tok, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "alice@gmail.com", "Alice", "agent")
	if err != nil {
		t.Fatal(err)
	}
	// 上报 $120 Gemini 用量（在近 7 天内）
	_ = mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tok, map[string]any{
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "manual-official-01",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 2_000_000, // $120 (@ $60/1M)
			},
		},
	})

	// 纯拼车码进入获取 Cookie 会话（未选身份也可按需手填官方剩余%）
	enterResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/enter", "", map[string]any{
		"code": boot.DefaultCarpoolCode,
	})
	if enterResp.StatusCode != http.StatusOK {
		t.Fatalf("enter want 200, got %d", enterResp.StatusCode)
	}
	var sessCookie *http.Cookie
	for _, c := range enterResp.Cookies() {
		if c.Name == sessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil {
		t.Fatal("missing session cookie")
	}

	// 1. 缺 CSRF 头 -> 403
	if r := mustCookieReq(t, http.MethodPost, ts.URL+"/api/official-quotas/manual", sessCookie, ts.URL, "", map[string]any{
		"pool":          "gemini",
		"window_type":   "7d",
		"remaining_pct": 95.0,
	}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF header want 403, got %d", r.StatusCode)
	}

	// 2. 非法百分比 (>100) -> 400
	if r := mustCookieReq(t, http.MethodPost, ts.URL+"/api/official-quotas/manual", sessCookie, ts.URL, "agy-quota", map[string]any{
		"pool":          "gemini",
		"window_type":   "7d",
		"remaining_pct": 120.0,
	}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid remaining_pct want 400, got %d", r.StatusCode)
	}

	// 3. 合法手填（不填 reset_time 也能生效并立即反推：剩余 95% -> 已用 5% -> $120 / 0.05 = $2400）
	okResp := mustCookieReq(t, http.MethodPost, ts.URL+"/api/official-quotas/manual", sessCookie, ts.URL, "agy-quota", map[string]any{
		"pool":          "gemini",
		"window_type":   "7d",
		"remaining_pct": 95.0,
	})
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("manual official quota submit want 200, got %d", okResp.StatusCode)
	}

	dash := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", sessCookie)
	gem := dash.Team.Pools[pricing.PoolGemini]
	if !gem.OfficialAvailable || gem.QuotaSource != "manual_official" {
		t.Fatalf("expected manual_official source, got %+v", gem)
	}
	if gem.OfficialRemainingPct == nil || math.Abs(*gem.OfficialRemainingPct-95.0) > 1e-4 {
		t.Fatalf("expected remaining 95%%, got %v", gem.OfficialRemainingPct)
	}
	if gem.ImpliedPoolUSD == nil || math.Abs(*gem.ImpliedPoolUSD-2400.0) > 1e-2 {
		t.Fatalf("expected implied pool $2400 from manual input without reset_time, got %v", gem.ImpliedPoolUSD)
	}
}

func TestEffectivePersonalCapCalibratedAndReferenceFallback(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "effective_cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_effective_cap_test_key")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)
	fixedNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 4 位等权重成员（默认参考池：Gemini 7d=$2400，Claude 7d=$50，合计 $2450，每人参考 $612.50）
	_, tokA, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "alice@gmail.com", "Alice", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, tokB, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "bob@gmail.com", "Bob", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, tokC, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "carol@gmail.com", "Carol", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, tokD, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "dave@gmail.com", "Dave", "agent")
	if err != nil {
		t.Fatal(err)
	}

	// 上报 4 位成员的 Gemini 用量：
	// Alice=$390 (output 6.5M @ $60/M), Bob=$315 (5.25M), Carol=$105 (1.75M), Dave=$30 (0.5M) => 合计 $840
	// 再给 Alice 报一点 Claude 用量 $10 (claude-sonnet-5-5 output 1M @ $10/M)
	ingestCost := func(tok, sess, model string, outTok int64) {
		r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tok, map[string]any{
			"usage": []scanner.UsageRecord{
				{
					SessionHash:  sess,
					StepIndex:    1,
					CreatedAt:    fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
					Model:        model,
					OutputTokens: outTok,
				},
			},
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("ingest %s want 200, got %d", sess, r.StatusCode)
		}
	}
	ingestCost(tokA, "eff-a-gem", "gemini-4-carbon-high", 6_500_000)     // $390
	ingestCost(tokA, "eff-a-cld", "claude-sonnet-5-5-medium", 1_000_000) // $10
	ingestCost(tokB, "eff-b-gem", "gemini-4-carbon-high", 5_250_000)     // $315
	ingestCost(tokC, "eff-c-gem", "gemini-4-carbon-high", 1_750_000)     // $105
	ingestCost(tokD, "eff-d-gem", "gemini-4-carbon-high", 500_000)       // $30

	// 1. 未校准状态：全部回退静态参考均摊（$2450/4 = $612.50），status 按 effective_used_pct 判断
	dashRef := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", tokA)
	if dashRef.Team.EffectiveCapSource != "reference" || math.Abs(dashRef.Team.EffectivePoolCapUSD-2450.0) > 1e-2 {
		t.Fatalf("uncalibrated team effective cap mismatch: cap=%v source=%s", dashRef.Team.EffectivePoolCapUSD, dashRef.Team.EffectiveCapSource)
	}
	byName := func(cards []MemberCard) map[string]MemberCard {
		m := make(map[string]MemberCard, len(cards))
		for _, c := range cards {
			m[c.Name] = c
		}
		return m
	}
	refMembers := byName(dashRef.Members)
	aliceRef := refMembers["Alice"]
	if aliceRef.EffectiveCapSource != "reference" ||
		math.Abs(aliceRef.EffectiveCapUSD-612.50) > 1e-2 ||
		math.Abs(aliceRef.ReferenceCapUSD-612.50) > 1e-2 ||
		math.Abs(aliceRef.QuotaCapUSD-612.50) > 1e-2 ||
		math.Abs(aliceRef.EffectiveUsedPct-65.31) > 0.05 ||
		aliceRef.QuotaStatus != "ok" {
		t.Fatalf("uncalibrated Alice mismatch: %+v", aliceRef)
	}

	// 2. 上报 Gemini 官方剩余 50%（已用 50%）-> Gemini 实测满池 = $840 / 0.50 = $1680
	// Claude 未校准 -> 回退静态参考 $50
	gemReset := fixedNow.Add(5 * 24 * time.Hour)
	calResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokA, map[string]any{
		"official_quotas": []storage.OfficialQuotaSnapshot{
			{
				BucketID:          "gemini-weekly",
				RemainingFraction: 0.50,
				ResetTime:         gemReset.Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-2 * time.Minute).Format(time.RFC3339),
			},
		},
	})
	if calResp.StatusCode != http.StatusOK {
		t.Fatalf("official ingest want 200, got %d", calResp.StatusCode)
	}

	// 2a. 筛选 pool=gemini：有效满池 = $1680，每人实测均摊 = $420（参考均摊 = $600）
	// Alice=$390 => 390/420 = 92.86% (warn, 75~95%)
	// Bob=$315 => 315/420 = 75.0% (warn, >=75%)
	// Carol=$105 => 105/420 = 25.0% (ok, <75%)
	dashGem := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=gemini", tokA)
	gemPool := dashGem.Team.Pools[pricing.PoolGemini]
	if gemPool.CapSource != "calibrated" || math.Abs(gemPool.EffectiveCapUSD-1680.0) > 1e-2 {
		t.Fatalf("calibrated gemini pool mismatch: %+v", gemPool)
	}
	if dashGem.Team.EffectiveCapSource != "calibrated" || math.Abs(dashGem.Team.EffectivePoolCapUSD-1680.0) > 1e-2 {
		t.Fatalf("calibrated gemini team summary mismatch: cap=%v source=%s", dashGem.Team.EffectivePoolCapUSD, dashGem.Team.EffectiveCapSource)
	}
	gemMembers := byName(dashGem.Members)
	if m := gemMembers["Alice"]; m.EffectiveCapSource != "calibrated" ||
		math.Abs(m.EffectiveCapUSD-420.0) > 1e-2 ||
		math.Abs(m.ReferenceCapUSD-600.0) > 1e-2 ||
		math.Abs(m.QuotaCapUSD-600.0) > 1e-2 ||
		math.Abs(m.EffectiveUsedPct-92.86) > 0.05 ||
		m.QuotaStatus != "warn" {
		t.Fatalf("calibrated gemini Alice mismatch: %+v", m)
	}
	if m := gemMembers["Bob"]; math.Abs(m.EffectiveUsedPct-75.0) > 0.05 || m.QuotaStatus != "warn" {
		t.Fatalf("calibrated gemini Bob (75%%) should be warn: %+v", m)
	}
	if m := gemMembers["Carol"]; math.Abs(m.EffectiveUsedPct-25.0) > 0.05 || m.QuotaStatus != "ok" {
		t.Fatalf("calibrated gemini Carol (25%%) should be ok: %+v", m)
	}

	// 2b. 筛选 pool=all：有效满池 = $1680(实测) + $50(参考) = $1730，每人有效额度 = $432.50，参考额度 = $612.50
	// Alice 总计 $400 => 400 / 432.50 = 92.49% (warn)，同时保留 legacy quota_cap_usd=$612.50 & quota_usage_pct=65.31%
	dashAll := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", tokA)
	if dashAll.Team.EffectiveCapSource != "calibrated" || math.Abs(dashAll.Team.EffectivePoolCapUSD-1730.0) > 1e-2 {
		t.Fatalf("calibrated all team summary mismatch: cap=%v source=%s", dashAll.Team.EffectivePoolCapUSD, dashAll.Team.EffectiveCapSource)
	}
	allMembers := byName(dashAll.Members)
	if m := allMembers["Alice"]; m.EffectiveCapSource != "calibrated" ||
		math.Abs(m.EffectiveCapUSD-432.50) > 1e-2 ||
		math.Abs(m.ReferenceCapUSD-612.50) > 1e-2 ||
		math.Abs(m.QuotaCapUSD-612.50) > 1e-2 ||
		math.Abs(m.QuotaUsagePct-65.31) > 0.05 ||
		math.Abs(m.EffectiveUsedPct-92.49) > 0.05 ||
		m.QuotaStatus != "warn" {
		t.Fatalf("calibrated all Alice mismatch: %+v", m)
	}

	// 2c. 筛选 pool=claude_gpt：Claude 池未校准，回退静态参考 ($50 / 4 = $12.50)，Alice=$10 => 80% (warn)
	dashCld := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=claude_gpt", tokA)
	if dashCld.Team.EffectiveCapSource != "reference" || math.Abs(dashCld.Team.EffectivePoolCapUSD-50.0) > 1e-2 {
		t.Fatalf("uncalibrated claude team summary mismatch: cap=%v source=%s", dashCld.Team.EffectivePoolCapUSD, dashCld.Team.EffectiveCapSource)
	}
	cldMembers := byName(dashCld.Members)
	if m := cldMembers["Alice"]; m.EffectiveCapSource != "reference" ||
		math.Abs(m.EffectiveCapUSD-12.50) > 1e-2 ||
		math.Abs(m.EffectiveUsedPct-80.0) > 0.05 ||
		m.QuotaStatus != "warn" {
		t.Fatalf("claude Alice mismatch: %+v", m)
	}

	// 3. 验证 >=95% 触发 over 状态：给 Alice 再补 $30 Gemini 用量 -> Gemini 总计 $870 (implied $1740, 人均 $435), Alice=$420 => 420/435 = 96.55% -> over
	ingestCost(tokA, "eff-a-gem-over", "gemini-4-carbon-high", 500_000) // +$30
	dashOver := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=gemini", tokA)
	overMembers := byName(dashOver.Members)
	if m := overMembers["Alice"]; m.EffectiveUsedPct < 95.0 || m.QuotaStatus != "over" {
		t.Fatalf("Alice >=95%% should have status=over, got pct=%v status=%s", m.EffectiveUsedPct, m.QuotaStatus)
	}
}

func TestDashboardTodayWindowUsesWeeklyCapAndNeverWarns(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "today_dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const ownerKey = "agy_own_today_dashboard_key"
	boot, err := store.EnsureBootstrap(ownerKey)
	if err != nil {
		t.Fatal(err)
	}

	srv := New(store)
	// 2026-12-25 20:00 UTC+8 (12:00 UTC)
	fixedNow := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	_, tokA, _, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "alice@gmail.com", "Alice", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "bob@gmail.com", "Bob", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "carol@gmail.com", "Carol", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "dave@gmail.com", "Dave", "agent")
	if err != nil {
		t.Fatal(err)
	}

	// Alice 今日消费 Gemini $240（上午 09:00 $180 + 下午 18:00 $60，超过 7d/7 = $85.71，但占 7d 个人参考额 $600 仅 40%）
	ingResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokA, map[string]any{
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "today-dash-am",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-11 * time.Hour).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 3_000_000, // $180
			},
			{
				SessionHash:  "today-dash-pm",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 1_000_000, // $60
			},
		},
	})
	if ingResp.StatusCode != http.StatusOK {
		t.Fatalf("ingest want 200, got %d", ingResp.StatusCode)
	}

	findAlice := func(cards []MemberCard) MemberCard {
		t.Helper()
		for _, c := range cards {
			if c.Name == "Alice" {
				return c
			}
		}
		t.Fatalf("Alice card not found")
		return MemberCard{}
	}

	// 1. 未校准：today 窗口对照 7d 参考容量 $2400（人均 $600），CapLabel 准确，Alice 占 40% 且 QuotaStatus == "ok"
	dashRef := fetchDashboard(t, ts.URL+"/api/dashboard?window=today&pool=gemini", tokA)
	if dashRef.Team.CapLabel != "今日消费（对照 7d 周配额）" {
		t.Fatalf("unexpected today cap_label: %q", dashRef.Team.CapLabel)
	}
	if math.Abs(dashRef.Team.PoolCapUSD-2400.0) > 1e-2 || math.Abs(dashRef.Team.EffectivePoolCapUSD-2400.0) > 1e-2 {
		t.Fatalf("today team cap must reference 7d $2400, got cap=%v eff=%v", dashRef.Team.PoolCapUSD, dashRef.Team.EffectivePoolCapUSD)
	}
	gemRef := dashRef.Team.Pools[pricing.PoolGemini]
	if math.Abs(gemRef.CapUSD-2400.0) > 1e-2 || math.Abs(gemRef.EffectiveCapUSD-2400.0) > 1e-2 {
		t.Fatalf("today gemini pool cap must reference 7d $2400, got %+v", gemRef)
	}
	aliceRef := findAlice(dashRef.Members)
	if math.Abs(aliceRef.QuotaCapUSD-600.0) > 1e-2 ||
		math.Abs(aliceRef.EffectiveCapUSD-600.0) > 1e-2 ||
		math.Abs(aliceRef.EffectiveUsedPct-40.0) > 0.05 ||
		aliceRef.QuotaStatus != "ok" {
		t.Fatalf("today uncalibrated Alice mismatch: %+v", aliceRef)
	}

	// 2. 7d 官方校准为 $1200（剩余 80%，已用 20% => $240/0.20 = $1200，人均 $300，Alice 占 80%）：
	// today 窗口继承 7d 校准容量 $1200（不除以 7），且即使 80% >= 75% 仍保持 QuotaStatus == "ok"
	gemReset := fixedNow.Add(5 * 24 * time.Hour)
	calResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokA, map[string]any{
		"official_quotas": []storage.OfficialQuotaSnapshot{
			{
				BucketID:          "gemini-weekly",
				RemainingFraction: 0.80,
				ResetTime:         gemReset.Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-2 * time.Minute).Format(time.RFC3339),
			},
		},
	})
	if calResp.StatusCode != http.StatusOK {
		t.Fatalf("official ingest want 200, got %d", calResp.StatusCode)
	}

	dashCal := fetchDashboard(t, ts.URL+"/api/dashboard?window=today&pool=gemini", tokA)
	if dashCal.Team.EffectiveCapSource != "calibrated" || math.Abs(dashCal.Team.EffectivePoolCapUSD-1200.0) > 1e-2 {
		t.Fatalf("today calibrated team cap must match 7d $1200, got source=%s cap=%v", dashCal.Team.EffectiveCapSource, dashCal.Team.EffectivePoolCapUSD)
	}
	aliceCal := findAlice(dashCal.Members)
	if math.Abs(aliceCal.EffectiveCapUSD-300.0) > 1e-2 ||
		math.Abs(aliceCal.EffectiveUsedPct-80.0) > 0.05 ||
		aliceCal.QuotaStatus != "ok" {
		t.Fatalf("today calibrated Alice (80%%) must keep quota_status=ok, got %+v", aliceCal)
	}

	// pool=all 同样对照 7d 有效容量（$1200 + $50 = $1250）
	dashAll := fetchDashboard(t, ts.URL+"/api/dashboard?window=today&pool=all", tokA)
	if dashAll.Team.EffectiveCapSource != "calibrated" || math.Abs(dashAll.Team.EffectivePoolCapUSD-1250.0) > 1e-2 {
		t.Fatalf("today pool=all effective cap want $1250, got source=%s cap=%v", dashAll.Team.EffectiveCapSource, dashAll.Team.EffectivePoolCapUSD)
	}
	if aliceAll := findAlice(dashAll.Members); aliceAll.QuotaStatus != "ok" {
		t.Fatalf("today pool=all Alice must keep quota_status=ok, got %+v", aliceAll)
	}

	// 3. 即使单日消费达到 7d 个人有效额度的 120%（>= 95%），today 窗口成员卡片 QuotaStatus 依然恒为 "ok"
	overResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tokA, map[string]any{
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "today-dash-eve",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-30 * time.Minute).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 2_000_000, // +$120 => total $360
			},
		},
		"official_quotas": []storage.OfficialQuotaSnapshot{
			{
				BucketID:          "gemini-weekly",
				RemainingFraction: 0.70, // $360 / 0.30 = $1200 => per-member $300 => Alice 120%
				ResetTime:         gemReset.Format(time.RFC3339),
				ObservedAt:        fixedNow.Add(-1 * time.Minute).Format(time.RFC3339),
			},
		},
	})
	if overResp.StatusCode != http.StatusOK {
		t.Fatalf("over ingest want 200, got %d", overResp.StatusCode)
	}
	dashOver := fetchDashboard(t, ts.URL+"/api/dashboard?window=today&pool=gemini", tokA)
	aliceOver := findAlice(dashOver.Members)
	if aliceOver.EffectiveUsedPct < 100.0 || aliceOver.QuotaStatus != "ok" {
		t.Fatalf("today Alice at >=100%% of 7d cap must still have quota_status=ok, got pct=%v status=%s", aliceOver.EffectiveUsedPct, aliceOver.QuotaStatus)
	}
}
