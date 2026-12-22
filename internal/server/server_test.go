package server

import (
	"bytes"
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

func TestServerEndToEndAuthDashboardPricingAndCalibration(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	adminToken, err := store.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}

	srv := New(store)
	fixedNow := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 1. 管理员 Cookie 登录成功。
	loginResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/auth/login", "", map[string]any{"token": adminToken})
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("admin login want 200, got %d", loginResp.StatusCode)
	}
	var sessCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == sessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || !sessCookie.HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", sessCookie)
	}

	// 2. 创建另外 3 名成员凑齐 4 人拼车（默认 share_weight=1.0，每人 25% / 5x）。
	memberTokens := map[string]string{"管理员": adminToken}
	for _, name := range []string{"张三", "李四", "王五"} {
		resp := mustJSONReqWithCookie(t, http.MethodPost, ts.URL+"/api/admin/members", sessCookie, map[string]any{
			"name":         name,
			"role":         "member",
			"share_weight": 1.0,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create member %s failed: %d", name, resp.StatusCode)
		}
		var out struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		memberTokens[name] = out.Token
	}

	// 3. 普通成员访问管理员接口应被 403 拒绝。
	forbiddenResp := mustJSONReq(t, http.MethodGet, ts.URL+"/api/admin/members", memberTokens["张三"], nil)
	if forbiddenResp.StatusCode != http.StatusForbidden {
		t.Fatalf("member accessing admin API want 403, got %d", forbiddenResp.StatusCode)
	}

	// 4. 上报用量：
	// - 张三在 2 小时前消耗 1M output 的 gemini-4-carbon-high -> $20.00（位于 5h 与 7d 窗口内）
	// - 李四在 3 天前消耗 2M output 的 claude-sonnet-5-5-medium -> $20.00（位于 7d 窗口，不在 5h 窗口）
	// - 同时张三触发一条自动 429 限流事件
	ingestZhang := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", memberTokens["张三"], map[string]any{
		"agent_version": "0.1.0",
		"agent_os":      "windows/amd64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:     "aaaa1111bbbb2222",
				StepIndex:       1,
				CreatedAt:       fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
				Model:           "gemini-4-carbon-high",
				InputTokens:     0,
				CacheReadTokens: 0,
				OutputTokens:    1_000_000,
			},
		},
		"rate_limits": []scanner.RateLimitRecord{
			{
				SessionHash:   "aaaa1111bbbb2222",
				StepIndex:     2,
				CreatedAt:     fixedNow.Add(-1 * time.Hour).Format(time.RFC3339),
				Pool:          pricing.PoolGemini,
				ErrorCategory: "http_429",
			},
		},
	})
	if ingestZhang.StatusCode != http.StatusOK {
		t.Fatalf("ingest 张三 failed: %d", ingestZhang.StatusCode)
	}

	ingestLi := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", memberTokens["李四"], map[string]any{
		"agent_version": "0.1.0",
		"agent_os":      "darwin/arm64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:     "cccc3333dddd4444",
				StepIndex:       1,
				CreatedAt:       fixedNow.Add(-72 * time.Hour).Format(time.RFC3339),
				Model:           "claude-sonnet-5-5-medium",
				InputTokens:     0,
				CacheReadTokens: 0,
				OutputTokens:    2_000_000,
			},
		},
	})
	if ingestLi.StatusCode != http.StatusOK {
		t.Fatalf("ingest 李四 failed: %d", ingestLi.StatusCode)
	}

	// 5. 校验 5h 窗口（仅包含张三的 $20）与 7d 窗口（包含张三 $20 + 李四 $20 = $40，且每人均摊基准为 25%）。
	dash5h := fetchDashboard(t, ts.URL+"/api/dashboard?window=5h&pool=all", memberTokens["张三"])
	if math.Abs(dash5h.Team.TotalCostUSD-20.0) > 1e-6 {
		t.Fatalf("5h window total cost want $20, got %v", dash5h.Team.TotalCostUSD)
	}

	dash7d := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", memberTokens["张三"])
	if math.Abs(dash7d.Team.TotalCostUSD-40.0) > 1e-6 {
		t.Fatalf("7d window total cost want $40, got %v", dash7d.Team.TotalCostUSD)
	}
	if len(dash7d.Members) != 4 {
		t.Fatalf("want 4 member cards, got %d", len(dash7d.Members))
	}
	for _, mc := range dash7d.Members {
		if math.Abs(mc.SharePct-25.0) > 1e-6 {
			t.Fatalf("member %s share_pct want 25.0, got %v", mc.Name, mc.SharePct)
		}
	}

	// 6. 验证改价后历史统计立即重算：将 gemini-4-carbon 输出单价从 $20 改为 $30 -> 5h 总消耗立刻变为 $30。
	priceResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/admin/pricing", adminToken, map[string]any{
		"model_pattern":    "gemini-4-carbon",
		"pool":             pricing.PoolGemini,
		"input_price":      4.0,
		"cache_read_price": 0.2,
		"output_price":     30.0,
	})
	if priceResp.StatusCode != http.StatusOK {
		t.Fatalf("update pricing failed: %d", priceResp.StatusCode)
	}
	dash5hAfter := fetchDashboard(t, ts.URL+"/api/dashboard?window=5h&pool=gemini", adminToken)
	if math.Abs(dash5hAfter.Team.TotalCostUSD-30.0) > 1e-6 {
		t.Fatalf("after repricing, 5h gemini cost want $30, got %v", dash5hAfter.Team.TotalCostUSD)
	}

	// 7. 验证手动点击撞限流校准更新 Gemini 5h 20x 池子容量基准为 $30（并标记已校准）。
	calResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/calibrations", memberTokens["张三"], map[string]any{
		"pool":        pricing.PoolGemini,
		"window_type": "5h",
		"note":        "实测撞限流",
		"adopt":       true,
	})
	if calResp.StatusCode != http.StatusOK {
		t.Fatalf("manual calibration failed: %d", calResp.StatusCode)
	}
	dashCal := fetchDashboard(t, ts.URL+"/api/dashboard?window=5h&pool=gemini", adminToken)
	if !dashCal.Team.CapCalibrated || math.Abs(dashCal.Team.PoolCapUSD-30.0) > 1e-6 {
		t.Fatalf("expected calibrated gemini 5h cap=30, got cap=%v calibrated=%v", dashCal.Team.PoolCapUSD, dashCal.Team.CapCalibrated)
	}

	// 8. 验证登录防暴破限流（连续 10 次失败后返回 429）。
	for i := 0; i < 10; i++ {
		r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/auth/login", "", map[string]any{"token": "agy_invalid"})
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d want 401, got %d", i+1, r.StatusCode)
		}
	}
	blocked := mustJSONReq(t, http.MethodPost, ts.URL+"/api/auth/login", "", map[string]any{"token": "agy_invalid"})
	if blocked.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 rate limit after 10 failures, got %d", blocked.StatusCode)
	}

	// 9. 验证管理员配置拼车账号绑定接口权限、采集器 /api/agent/config 拉取与看板脱敏展示。
	memPutSettings := mustJSONReq(t, http.MethodPut, ts.URL+"/api/admin/settings", memberTokens["张三"], map[string]any{
		"bound_accounts":       "admin@koraalab.com",
		"strict_account_match": true,
	})
	if memPutSettings.StatusCode != http.StatusForbidden {
		t.Fatalf("member updating admin settings want 403, got %d", memPutSettings.StatusCode)
	}

	admPutSettings := mustJSONReq(t, http.MethodPut, ts.URL+"/api/admin/settings", adminToken, map[string]any{
		"bound_accounts":       "Admin@KoraaLab.com",
		"strict_account_match": true,
	})
	if admPutSettings.StatusCode != http.StatusOK {
		t.Fatalf("admin updating settings want 200, got %d", admPutSettings.StatusCode)
	}

	cfgResp := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", memberTokens["张三"], nil)
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/agent/config want 200, got %d", cfgResp.StatusCode)
	}
	var agCfg struct {
		BoundAccounts      []string `json:"bound_accounts"`
		StrictAccountMatch bool     `json:"strict_account_match"`
	}
	_ = json.NewDecoder(cfgResp.Body).Decode(&agCfg)
	if len(agCfg.BoundAccounts) != 1 || agCfg.BoundAccounts[0] != "admin@koraalab.com" || !agCfg.StrictAccountMatch {
		t.Fatalf("unexpected /api/agent/config response: %+v", agCfg)
	}

	// 看板返回：管理员可见明文绑定邮箱，普通成员仅见脱敏掩码
	dashAdmin := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", adminToken)
	if !dashAdmin.AccountFilter.Enabled || len(dashAdmin.AccountFilter.BoundAccounts) != 1 || dashAdmin.AccountFilter.BoundAccounts[0] != "admin@koraalab.com" {
		t.Fatalf("admin dashboard should expose bound account, got %+v", dashAdmin.AccountFilter)
	}
	dashMember := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", memberTokens["张三"])
	if !dashMember.AccountFilter.Enabled || len(dashMember.AccountFilter.BoundAccounts) != 1 || dashMember.AccountFilter.BoundAccounts[0] != "ad***@koraalab.com" {
		t.Fatalf("member dashboard should mask bound account, got %+v", dashMember.AccountFilter)
	}
}

func mustJSONReq(t *testing.T, method, url, bearer string, body any) *http.Response {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func mustJSONReqWithCookie(t *testing.T, method, url string, c *http.Cookie, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(method, url, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(c)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func fetchDashboard(t *testing.T, url, bearer string) DashboardResponse {
	t.Helper()
	resp := mustJSONReq(t, http.MethodGet, url, bearer, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s want 200, got %d", url, resp.StatusCode)
	}
	defer resp.Body.Close()
	var out DashboardResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}
