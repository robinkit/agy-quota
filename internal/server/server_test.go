package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func TestCarpoolBoardingUnlimitedSeatsManualLockAndReadOnlyEnter(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)
	fixedNow := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	code := boot.DefaultCarpoolCode

	// 1. 输码验证（小写+空格归一化）：返回最小公开座位信息，不泄露邮箱/用量
	peekResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/peek", "", map[string]any{
		"code": "  " + strings.ToLower(strings.ReplaceAll(code, "-", " ")) + "  ",
	})
	if peekResp.StatusCode != http.StatusOK {
		t.Fatalf("peek want 200, got %d", peekResp.StatusCode)
	}
	var peekBody struct {
		Carpool struct {
			Name           string               `json:"name"`
			MaxSeats       int                  `json:"max_seats"`
			UsedSeats      int                  `json:"used_seats"`
			RemainingSeats int                  `json:"remaining_seats"`
			SeatsRemaining int                  `json:"seats_remaining"`
			IsFull         bool                 `json:"is_full"`
			CanJoin        bool                 `json:"can_join"`
			Seats          []storage.PublicSeat `json:"seats"`
		} `json:"carpool"`
	}
	_ = json.NewDecoder(peekResp.Body).Decode(&peekBody)
	if peekBody.Carpool.MaxSeats != 0 || peekBody.Carpool.RemainingSeats != -1 || peekBody.Carpool.SeatsRemaining != -1 || peekBody.Carpool.IsFull || !peekBody.Carpool.CanJoin {
		t.Fatalf("unexpected peek body: %+v", peekBody.Carpool)
	}

	// 2. 首位队友通过 Web 上车 -> 自动成为车主 captain，获得 HttpOnly + SameSite=Strict Cookie + device_token
	join1 := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"name":   "车主老王",
		"client": "web",
	})
	if join1.StatusCode != http.StatusCreated {
		t.Fatalf("first join want 201, got %d", join1.StatusCode)
	}
	var captainCookie *http.Cookie
	for _, c := range join1.Cookies() {
		if c.Name == sessionCookieName {
			captainCookie = c
		}
	}
	if captainCookie == nil || !captainCookie.HttpOnly || captainCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict cookie, got %+v", captainCookie)
	}
	var j1Body struct {
		DeviceToken string         `json:"device_token"`
		IsCaptain   bool           `json:"is_captain"`
		Member      storage.Member `json:"member"`
	}
	_ = json.NewDecoder(join1.Body).Decode(&j1Body)
	if !j1Body.IsCaptain || !strings.HasPrefix(j1Body.DeviceToken, "agy_dev_") {
		t.Fatalf("unexpected first join payload: %+v", j1Body)
	}

	// 3. 尝试用同名抢占已有成员座位 -> 409 Conflict，原 Token 仍有效
	dupResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"name":   "车主老王",
		"client": "agent",
	})
	if dupResp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate nickname join want 409, got %d", dupResp.StatusCode)
	}
	if checkCfg := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", j1Body.DeviceToken, nil); checkCfg.StatusCode != http.StatusOK {
		t.Fatalf("original device token must stay valid after 409 attempt, got %d", checkCfg.StatusCode)
	}

	// 4. 再加入 4 名队友共 5 人（突破旧 4 人上限，全部顺利上车）
	memberTokens := map[string]string{"车主老王": j1Body.DeviceToken}
	memberIDs := map[string]int64{"车主老王": j1Body.Member.ID}
	for _, name := range []string{"张三", "李四", "王五", "赵六"} {
		resp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
			"code":   code,
			"name":   name,
			"client": "agent",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("join %s want 201, got %d", name, resp.StatusCode)
		}
		var out struct {
			DeviceToken string         `json:"device_token"`
			Member      storage.Member `json:"member"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		memberTokens[name] = out.DeviceToken
		memberIDs[name] = out.Member.ID
	}

	// 5. 5 人在车时 peek 仍显示 is_full=false, can_join=true, remaining_seats=-1；第 6 人同样顺利上车
	peek5 := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/peek", "", map[string]any{"code": code})
	var p5Body struct {
		Carpool struct {
			UsedSeats      int  `json:"used_seats"`
			RemainingSeats int  `json:"remaining_seats"`
			IsFull         bool `json:"is_full"`
			CanJoin        bool `json:"can_join"`
		} `json:"carpool"`
	}
	_ = json.NewDecoder(peek5.Body).Decode(&p5Body)
	if p5Body.Carpool.UsedSeats != 5 || p5Body.Carpool.RemainingSeats != -1 || p5Body.Carpool.IsFull || !p5Body.Carpool.CanJoin {
		t.Fatalf("5-member carpool should remain unlimited & joinable: %+v", p5Body.Carpool)
	}

	// 验证 5 人动态平分占比均为 20.0%
	dash5 := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", captainCookie)
	if len(dash5.Members) != 5 {
		t.Fatalf("5-member dashboard want 5 members, got %d", len(dash5.Members))
	}
	for _, mc := range dash5.Members {
		if math.Abs(mc.SharePct-20.0) > 1e-6 {
			t.Fatalf("5-member carpool: member %s share_pct want 20.0, got %v", mc.Name, mc.SharePct)
		}
	}

	// 第 6 人继续顺利上车
	sixthResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"name":   "第六人",
		"client": "agent",
	})
	if sixthResp.StatusCode != http.StatusCreated {
		t.Fatalf("6th person join on unlimited carpool want 201, got %d", sixthResp.StatusCode)
	}

	// 车主显式手动锁车 -> 第 7 人尝试加入返回 403 Forbidden，peek 返回 can_join=false 且 is_full=false
	lockResp := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/lock", captainCookie, ts.URL, "agy-quota", map[string]any{"locked": true})
	if lockResp.StatusCode != http.StatusOK {
		t.Fatalf("captain manual lock want 200, got %d", lockResp.StatusCode)
	}
	peekLocked := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/peek", "", map[string]any{"code": code})
	var pLockedBody struct {
		Carpool struct {
			UsedSeats int  `json:"used_seats"`
			Locked    bool `json:"locked"`
			IsFull    bool `json:"is_full"`
			CanJoin   bool `json:"can_join"`
		} `json:"carpool"`
	}
	_ = json.NewDecoder(peekLocked.Body).Decode(&pLockedBody)
	if pLockedBody.Carpool.UsedSeats != 6 || !pLockedBody.Carpool.Locked || pLockedBody.Carpool.IsFull || pLockedBody.Carpool.CanJoin {
		t.Fatalf("manually locked carpool peek mismatch: %+v", pLockedBody.Carpool)
	}
	seventhResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"name":   "第七人",
		"client": "agent",
	})
	if seventhResp.StatusCode != http.StatusForbidden {
		t.Fatalf("7th person join on manually locked carpool want 403, got %d", seventhResp.StatusCode)
	}

	// 6. 手动锁车状态下，老队友换手机只读进入看板 -> 200 OK，不占新名额
	enterResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/enter", "", map[string]any{"code": code})
	if enterResp.StatusCode != http.StatusOK {
		t.Fatalf("readonly enter want 200, got %d", enterResp.StatusCode)
	}
	var viewerCookie *http.Cookie
	for _, c := range enterResp.Cookies() {
		if c.Name == sessionCookieName {
			viewerCookie = c
		}
	}
	if viewerCookie == nil {
		t.Fatal("expected viewer session cookie")
	}

	// 7. 上报用量并验证 5h / 7d / 均摊 25% / 动态改价重算 / 校准
	ingestZhang := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", memberTokens["张三"], map[string]any{
		"agent_version": "0.3.0",
		"agent_os":      "windows/amd64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "aaaa1111bbbb2222",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 1_000_000, // $20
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
		"agent_version": "0.3.0",
		"agent_os":      "darwin/arm64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "cccc3333dddd4444",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-72 * time.Hour).Format(time.RFC3339),
				Model:        "claude-sonnet-5-5-medium",
				OutputTokens: 2_000_000, // $20
			},
		},
	})
	if ingestLi.StatusCode != http.StatusOK {
		t.Fatalf("ingest 李四 failed: %d", ingestLi.StatusCode)
	}

	// 只读队友可正常拉取看板且看到 6 名成员（动态均摊每人 16.67%）
	dashViewer := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", viewerCookie)
	if len(dashViewer.Members) != 6 {
		t.Fatalf("viewer dashboard want 6 members, got %d", len(dashViewer.Members))
	}
	if math.Abs(dashViewer.Team.TotalCostUSD-40.0) > 1e-6 {
		t.Fatalf("7d total cost want $40, got %v", dashViewer.Team.TotalCostUSD)
	}
	for _, mc := range dashViewer.Members {
		if math.Abs(mc.SharePct-16.67) > 1e-6 {
			t.Fatalf("6-member carpool: member %s share_pct want 16.67, got %v", mc.Name, mc.SharePct)
		}
	}

	// 8. 权限边界严格断言：普通乘客（张三）与只读队友（viewer）禁止修改绑定邮箱、改价、删人、锁车、重设拼车码、重置他人 Token、建新车
	forbiddenCases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"bind_email", http.MethodPut, "/api/carpool/settings", map[string]any{"bound_accounts": "hack@gmail.com"}},
		{"pricing", http.MethodPost, "/api/admin/pricing", map[string]any{"model_pattern": "x", "pool": "gemini", "output_price": 1}},
		{"delete_member", http.MethodDelete, fmt.Sprintf("/api/admin/members/%d", memberIDs["李四"]), nil},
		{"lock_carpool", http.MethodPost, "/api/carpool/lock", map[string]any{"locked": false}},
		{"rotate_code", http.MethodPost, "/api/carpool/rotate-code", map[string]any{}},
		{"reset_other_token", http.MethodPost, fmt.Sprintf("/api/admin/members/%d/reset-token", memberIDs["李四"]), map[string]any{}},
		{"create_carpool", http.MethodPost, "/api/owner/carpools", map[string]any{"name": "白嫖车", "max_seats": 4}},
	}
	for _, tc := range forbiddenCases {
		rMem := mustJSONReq(t, tc.method, ts.URL+tc.path, memberTokens["张三"], tc.body)
		if rMem.StatusCode != http.StatusForbidden {
			t.Fatalf("member %s want 403, got %d", tc.name, rMem.StatusCode)
		}
		rView := mustCookieReq(t, tc.method, ts.URL+tc.path, viewerCookie, ts.URL, "agy-quota", tc.body)
		if rView.StatusCode != http.StatusForbidden {
			t.Fatalf("viewer %s want 403, got %d", tc.name, rView.StatusCode)
		}
	}
	// 车主也不能建新车（仅站长可建车）
	capCreateCP := mustCookieReq(t, http.MethodPost, ts.URL+"/api/owner/carpools", captainCookie, ts.URL, "agy-quota", map[string]any{"name": "车主建车"})
	if capCreateCP.StatusCode != http.StatusForbidden {
		t.Fatalf("captain creating carpool want 403, got %d", capCreateCP.StatusCode)
	}
	// 未登录也不能建新车（401）
	anonCreateCP := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/carpools", "", map[string]any{"name": "匿名建车"})
	if anonCreateCP.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous creating carpool want 401, got %d", anonCreateCP.StatusCode)
	}

	// 9. 车主绑定拼车 Google 邮箱 -> 采集器 /api/agent/config 同步 + 看板按角色脱敏
	bindResp := mustCookieReq(t, http.MethodPut, ts.URL+"/api/carpool/settings", captainCookie, ts.URL, "agy-quota", map[string]any{
		"bound_accounts":       "UltraTeam@Example.com",
		"strict_account_match": true,
	})
	if bindResp.StatusCode != http.StatusOK {
		t.Fatalf("captain bind email want 200, got %d", bindResp.StatusCode)
	}
	dashCaptain := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d", captainCookie)
	if !dashCaptain.AccountFilter.Enabled || dashCaptain.AccountFilter.BoundAccounts[0] != "ultrateam@example.com" {
		t.Fatalf("captain should see plain bound email, got %+v", dashCaptain.AccountFilter)
	}
	dashMember := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d", memberTokens["张三"])
	if !dashMember.AccountFilter.Enabled || dashMember.AccountFilter.BoundAccounts[0] != "ul***@example.com" {
		t.Fatalf("member should see masked bound email, got %+v", dashMember.AccountFilter)
	}

	// 10. 车主动态改价 + 乘客提交校准
	reprice := mustCookieReq(t, http.MethodPost, ts.URL+"/api/admin/pricing", captainCookie, ts.URL, "agy-quota", map[string]any{
		"model_pattern":    "gemini-4-carbon",
		"pool":             pricing.PoolGemini,
		"input_price":      4.0,
		"cache_read_price": 0.2,
		"output_price":     30.0,
	})
	if reprice.StatusCode != http.StatusOK {
		t.Fatalf("captain reprice want 200, got %d", reprice.StatusCode)
	}
	calResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/calibrations", memberTokens["张三"], map[string]any{
		"pool":        pricing.PoolGemini,
		"window_type": "5h",
		"note":        "实测撞限流",
		"adopt":       true,
	})
	if calResp.StatusCode != http.StatusOK {
		t.Fatalf("member calibration want 200, got %d", calResp.StatusCode)
	}
	dashCal := fetchDashboard(t, ts.URL+"/api/dashboard?window=5h&pool=gemini", memberTokens["张三"])
	if !dashCal.Team.CapCalibrated || math.Abs(dashCal.Team.PoolCapUSD-30.0) > 1e-6 {
		t.Fatalf("expected calibrated gemini 5h cap=30, got cap=%v cal=%v", dashCal.Team.PoolCapUSD, dashCal.Team.CapCalibrated)
	}
}

func TestMultiCarpoolStrictIsolation(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "iso.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_test_owner_secret_key_1234567890")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(store))
	defer ts.Close()

	// 站长登录并创建车队 B
	ownerLogin := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/login", "", map[string]any{
		"owner_key": "agy_own_test_owner_secret_key_1234567890",
	})
	if ownerLogin.StatusCode != http.StatusOK {
		t.Fatalf("owner login want 200, got %d", ownerLogin.StatusCode)
	}
	var ownerCookie *http.Cookie
	for _, c := range ownerLogin.Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}

	createB := mustCookieReq(t, http.MethodPost, ts.URL+"/api/owner/carpools", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"name": "B 车队",
	})
	if createB.StatusCode != http.StatusCreated {
		t.Fatalf("owner create carpool B want 201, got %d", createB.StatusCode)
	}
	var cpBResp struct {
		Carpool     storage.Carpool `json:"carpool"`
		CarpoolCode string          `json:"carpool_code"`
	}
	_ = json.NewDecoder(createB.Body).Decode(&cpBResp)

	// 车队 A 与车队 B 各自上车一名车主
	jA := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": boot.DefaultCarpoolCode, "name": "A车主", "client": "agent"})
	var aOut struct {
		DeviceToken string         `json:"device_token"`
		Member      storage.Member `json:"member"`
	}
	_ = json.NewDecoder(jA.Body).Decode(&aOut)

	jB := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": cpBResp.CarpoolCode, "name": "B车主", "client": "agent"})
	var bOut struct {
		DeviceToken string         `json:"device_token"`
		Member      storage.Member `json:"member"`
	}
	_ = json.NewDecoder(jB.Body).Decode(&bOut)

	// 车队 A 上报用量，车队 B 不应看到
	_ = mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", aOut.DeviceToken, map[string]any{
		"usage": []scanner.UsageRecord{
			{SessionHash: "sA", StepIndex: 1, CreatedAt: time.Now().UTC().Format(time.RFC3339), Model: "gemini-4-carbon-high", OutputTokens: 1_000_000},
		},
	})
	dashB := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d", bOut.DeviceToken)
	if dashB.Team.TotalCostUSD != 0 || len(dashB.Members) != 1 || dashB.Members[0].Name != "B车主" {
		t.Fatalf("carpool B leaked data from carpool A: %+v", dashB)
	}

	// 车队 A 尝试指定 carpool_id=B 跨车查询 -> 403 Forbidden
	crossDash := mustJSONReq(t, http.MethodGet, fmt.Sprintf("%s/api/dashboard?carpool_id=%d", ts.URL, cpBResp.Carpool.ID), aOut.DeviceToken, nil)
	if crossDash.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-carpool dashboard want 403, got %d", crossDash.StatusCode)
	}

	// 车队 A 车主尝试踢掉或重置车队 B 成员 -> 404 Not Found
	crossDel := mustJSONReq(t, http.MethodDelete, fmt.Sprintf("%s/api/admin/members/%d", ts.URL, bOut.Member.ID), aOut.DeviceToken, nil)
	if crossDel.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-carpool delete member want 404, got %d", crossDel.StatusCode)
	}
	crossReset := mustJSONReq(t, http.MethodPost, fmt.Sprintf("%s/api/admin/members/%d/reset-token", ts.URL, bOut.Member.ID), aOut.DeviceToken, map[string]any{})
	if crossReset.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-carpool reset token want 404, got %d", crossReset.StatusCode)
	}
}

func TestSecurityHeadersRateLimitAntiSpoofCSRFAndBodyLimit(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "sec.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("")
	if err != nil {
		t.Fatal(err)
	}

	// 配置可信代理为 10.99.99.99（这样本机 127.0.0.1 直连不被视为可信代理，用于验证防 X-Forwarded-For 伪造！）
	srv := NewWithOptions(store, Options{TrustProxy: "10.99.99.99"})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 1. 断言全站安全响应头
	respHealth, err := http.Get(ts.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	defer respHealth.Body.Close()
	if got := respHealth.Header.Get("Content-Security-Policy"); got != strictCSPHeader {
		t.Fatalf("CSP mismatch:\ngot:  %q\nwant: %q", got, strictCSPHeader)
	}
	if got := respHealth.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options want nosniff, got %q", got)
	}
	if got := respHealth.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options want DENY, got %q", got)
	}
	if got := respHealth.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy want no-referrer, got %q", got)
	}
	if got := respHealth.Header.Get("Permissions-Policy"); got != "camera=(), microphone=(), geolocation=()" {
		t.Fatalf("Permissions-Policy mismatch: %q", got)
	}

	// 2. 伪造 X-Forwarded-For / X-Real-IP / CF-Connecting-IP 试拼车码 5 次 -> 仍按真实 IP 封禁并返回 429 + Retry-After
	for i := 1; i <= 5; i++ {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/carpool/peek", bytes.NewReader([]byte(`{"code":"AGY-AAAA-BBBB-CCCC"}`)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i))
		req.Header.Set("X-Real-IP", fmt.Sprintf("198.51.100.%d", i))
		req.Header.Set("CF-Connecting-IP", fmt.Sprintf("192.0.2.%d", i))
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if i < 5 && r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d want 401, got %d", i, r.StatusCode)
		}
		if i == 5 {
			if r.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("5th failed attempt want 429, got %d", r.StatusCode)
			}
			if r.Header.Get("Retry-After") == "" {
				t.Fatalf("expected Retry-After header on 429")
			}
		}
	}
	// 第 6 次即使换新伪造 IP 且用正确拼车码，仍被 429 封禁
	req6, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/carpool/peek", bytes.NewReader([]byte(`{"code":"`+boot.DefaultCarpoolCode+`"}`)))
	req6.Header.Set("Content-Type", "application/json")
	req6.Header.Set("X-Forwarded-For", "8.8.8.8")
	r6, _ := http.DefaultClient.Do(req6)
	r6.Body.Close()
	if r6.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th attempt while blocked want 429, got %d", r6.StatusCode)
	}

	// 3. 启用默认可信代理（127.0.0.1,::1），测试 CSRF、Cookie Secure 与超大 Body 413
	srv2 := New(store)
	ts2 := httptest.NewServer(srv2)
	defer ts2.Close()

	// 携带可信代理的 X-Forwarded-Proto: https -> Cookie 应自动设置 Secure: true + SameSite=Strict
	reqOwner, _ := http.NewRequest(http.MethodPost, ts2.URL+"/api/owner/login", bytes.NewReader([]byte(`{"owner_key":"`+boot.GeneratedOwnerKey+`"}`)))
	reqOwner.Header.Set("Content-Type", "application/json")
	reqOwner.Header.Set("X-Forwarded-Proto", "https")
	respOwner, err := http.DefaultClient.Do(reqOwner)
	if err != nil {
		t.Fatal(err)
	}
	defer respOwner.Body.Close()
	if respOwner.StatusCode != http.StatusOK {
		t.Fatalf("owner login want 200, got %d", respOwner.StatusCode)
	}
	var ownerCookie *http.Cookie
	for _, c := range respOwner.Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}
	if ownerCookie == nil || !ownerCookie.HttpOnly || !ownerCookie.Secure || ownerCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly+Secure+SameSite=Strict cookie behind HTTPS proxy, got %+v", ownerCookie)
	}

	// CSRF 测试：跨站 Origin 被拒 (403)
	rEvilOrigin := mustCookieReq(t, http.MethodPut, ts2.URL+"/api/carpool/settings", ownerCookie, "https://evil.attacker.com", "agy-quota", map[string]any{"bound_accounts": "a@b.com"})
	if rEvilOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin CSRF write want 403, got %d", rEvilOrigin.StatusCode)
	}
	// CSRF 测试：缺少 X-Requested-With 被拒 (403)
	rNoXRW := mustCookieReq(t, http.MethodPut, ts2.URL+"/api/carpool/settings", ownerCookie, ts2.URL, "", map[string]any{"bound_accounts": "a@b.com"})
	if rNoXRW.StatusCode != http.StatusForbidden {
		t.Fatalf("missing X-Requested-With CSRF write want 403, got %d", rNoXRW.StatusCode)
	}
	// CSRF 测试：同源 Origin + X-Requested-With: agy-quota 放行 (200)
	rGoodCSRF := mustCookieReq(t, http.MethodPut, ts2.URL+"/api/carpool/settings", ownerCookie, ts2.URL, "agy-quota", map[string]any{"bound_accounts": "team@example.com"})
	if rGoodCSRF.StatusCode != http.StatusOK {
		t.Fatalf("same-origin CSRF write want 200, got %d", rGoodCSRF.StatusCode)
	}

	// 超大 Body 截断保护：普通 JSON 接口 > 64 KiB 返回 413
	hugePayload := `{"code":"` + strings.Repeat("A", 70*1024) + `"}`
	rHuge, err := http.Post(ts2.URL+"/api/carpool/peek", "application/json", strings.NewReader(hugePayload))
	if err != nil {
		t.Fatal(err)
	}
	rHuge.Body.Close()
	if rHuge.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON body want 413, got %d", rHuge.StatusCode)
	}

	// 采集器单批超过 500 条记录 -> 413
	jMem := mustJSONReq(t, http.MethodPost, ts2.URL+"/api/carpool/join", "", map[string]any{"code": boot.DefaultCarpoolCode, "name": "大批量测试", "client": "agent"})
	var jmOut struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.NewDecoder(jMem.Body).Decode(&jmOut)
	tooMany := make([]scanner.UsageRecord, 501)
	for i := range tooMany {
		tooMany[i] = scanner.UsageRecord{SessionHash: "s", StepIndex: i + 1, CreatedAt: time.Now().UTC().Format(time.RFC3339), Model: "gemini-4-neon"}
	}
	rBatch := mustJSONReq(t, http.MethodPost, ts2.URL+"/api/ingest", jmOut.DeviceToken, map[string]any{"usage": tooMany})
	if rBatch.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("ingest > 500 records want 413, got %d", rBatch.StatusCode)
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

func mustCookieReq(t *testing.T, method, url string, c *http.Cookie, origin, xrw string, body any) *http.Response {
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
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if xrw != "" {
		req.Header.Set("X-Requested-With", xrw)
	}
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

func fetchDashboardWithCookie(t *testing.T, url string, c *http.Cookie) DashboardResponse {
	t.Helper()
	resp := mustCookieReq(t, http.MethodGet, url, c, "", "", nil)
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
