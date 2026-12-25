package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/internal/version"
)

func TestCarpoolEmailBoardingUnlimitedSeatsManualLockAndProfileEdit(t *testing.T) {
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

	// 1. 网页首屏：输入拼车码（小写+空格归一化）直接进入车队主页（获得只读 viewer 会话）
	enterFirst := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/enter", "", map[string]any{
		"code": "  " + strings.ToLower(strings.ReplaceAll(code, "-", " ")) + "  ",
	})
	if enterFirst.StatusCode != http.StatusOK {
		t.Fatalf("enter want 200, got %d", enterFirst.StatusCode)
	}
	var viewerInitCookie *http.Cookie
	for _, c := range enterFirst.Cookies() {
		if c.Name == sessionCookieName {
			viewerInitCookie = c
		}
	}
	if viewerInitCookie == nil || !viewerInitCookie.HttpOnly || viewerInitCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly SameSite=Lax cookie on enter, got %+v", viewerInitCookie)
	}

	// 2. 在主页顶部绑定个人 Google 邮箱（POST /api/carpool/bind-self）-> 首位成员自动成为 captain，升级为成员 Cookie
	bindFirst := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/bind-self", viewerInitCookie, ts.URL, "agy-quota", map[string]any{
		"email": "Captain.Wang@Gmail.com",
		"name":  "车主老王",
	})
	if bindFirst.StatusCode != http.StatusCreated {
		t.Fatalf("first bind-self want 201, got %d", bindFirst.StatusCode)
	}
	var captainCookie *http.Cookie
	for _, c := range bindFirst.Cookies() {
		if c.Name == sessionCookieName {
			captainCookie = c
		}
	}
	if captainCookie == nil || !captainCookie.HttpOnly || captainCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected upgraded HttpOnly SameSite=Lax captain cookie, got %+v", captainCookie)
	}
	var bindBody struct {
		IsCaptain bool           `json:"is_captain"`
		Member    storage.Member `json:"member"`
	}
	_ = json.NewDecoder(bindFirst.Body).Decode(&bindBody)
	if !bindBody.IsCaptain || bindBody.Member.Email != "captain.wang@gmail.com" || bindBody.Member.Name != "车主老王" {
		t.Fatalf("unexpected bind-self payload: %+v", bindBody)
	}

	// 2b. /api/carpool/peek 隐私校验：绝不泄露完整邮箱，仅返回昵称 + 脱敏邮箱 + 角色
	peekResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/peek", "", map[string]any{"code": code})
	if peekResp.StatusCode != http.StatusOK {
		t.Fatalf("peek want 200, got %d", peekResp.StatusCode)
	}
	var peekRaw bytes.Buffer
	_, _ = peekRaw.ReadFrom(peekResp.Body)
	if strings.Contains(peekRaw.String(), "captain.wang@gmail.com") {
		t.Fatalf("/api/carpool/peek leaked raw email! body=%s", peekRaw.String())
	}
	if !strings.Contains(peekRaw.String(), "ca***@gmail.com") {
		t.Fatalf("/api/carpool/peek should contain masked email, got %s", peekRaw.String())
	}

	// 3. 同一邮箱用客户端一键上车 -> 返回 200 OK 并签发独立设备 Token，复用同一成员
	dev1Join := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"email":  " captain.wang@gmail.com ",
		"client": "agent",
	})
	if dev1Join.StatusCode != http.StatusOK {
		t.Fatalf("same-email agent join want 200, got %d", dev1Join.StatusCode)
	}
	var dev1Body struct {
		DeviceToken string         `json:"device_token"`
		IsCaptain   bool           `json:"is_captain"`
		Reclaimed   bool           `json:"reclaimed"`
		Member      storage.Member `json:"member"`
	}
	_ = json.NewDecoder(dev1Join.Body).Decode(&dev1Body)
	if !dev1Body.Reclaimed || !dev1Body.IsCaptain || dev1Body.Member.ID != bindBody.Member.ID || !strings.HasPrefix(dev1Body.DeviceToken, "agy_dev_") {
		t.Fatalf("unexpected reclaim payload: %+v", dev1Body)
	}

	// 验证 /api/agent/config 自动下发该成员自己的邮箱作为过滤白名单
	cfgCapResp := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", dev1Body.DeviceToken, nil)
	if cfgCapResp.StatusCode != http.StatusOK {
		t.Fatalf("agent config want 200, got %d", cfgCapResp.StatusCode)
	}
	var cfgCap struct {
		MemberEmail        string   `json:"member_email"`
		BoundAccounts      []string `json:"bound_accounts"`
		StrictAccountMatch bool     `json:"strict_account_match"`
	}
	_ = json.NewDecoder(cfgCapResp.Body).Decode(&cfgCap)
	if cfgCap.MemberEmail != "captain.wang@gmail.com" || len(cfgCap.BoundAccounts) != 1 || cfgCap.BoundAccounts[0] != "captain.wang@gmail.com" || !cfgCap.StrictAccountMatch {
		t.Fatalf("unexpected family-group agent config: %+v", cfgCap)
	}

	// 3b. 车主换浏览器用网页重新认领自己邮箱 -> 恢复车主态，但绝无站长建车权限
	capReclaimWeb := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"email":  "captain.wang@gmail.com",
		"client": "web",
	})
	if capReclaimWeb.StatusCode != http.StatusOK {
		t.Fatalf("captain web reclaim want 200, got %d", capReclaimWeb.StatusCode)
	}
	var captainReclaimCookie *http.Cookie
	for _, c := range capReclaimWeb.Cookies() {
		if c.Name == sessionCookieName {
			captainReclaimCookie = c
		}
	}
	if ownerTry := mustCookieReq(t, http.MethodPost, ts.URL+"/api/owner/carpools", captainReclaimCookie, ts.URL, "agy-quota", map[string]any{"name": "越权建车"}); ownerTry.StatusCode != http.StatusForbidden {
		t.Fatalf("reclaimed captain must NEVER get owner privileges (want 403), got %d", ownerTry.StatusCode)
	}

	// 4. 再加入 4 名家庭组成员共 5 人（突破旧 4 人上限，其中 1 人不填昵称自动取邮箱前缀）
	memberTokens := map[string]string{"captain.wang@gmail.com": dev1Body.DeviceToken}
	memberIDs := map[string]int64{"captain.wang@gmail.com": bindBody.Member.ID}
	extras := []struct {
		email string
		name  string
	}{
		{"zhangsan@gmail.com", "张三"},
		{"lisi@gmail.com", "李四"},
		{"wangwu@gmail.com", ""}, // 留空自动取 wangwu
		{"zhaoliu@gmail.com", "赵六"},
	}
	for _, ex := range extras {
		resp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
			"code":   code,
			"email":  ex.email,
			"name":   ex.name,
			"client": "agent",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("join %s want 201, got %d", ex.email, resp.StatusCode)
		}
		var out struct {
			DeviceToken string         `json:"device_token"`
			Member      storage.Member `json:"member"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if ex.name == "" && out.Member.Name != "wangwu" {
			t.Fatalf("empty nickname should default to @ prefix 'wangwu', got %q", out.Member.Name)
		}
		memberTokens[ex.email] = out.DeviceToken
		memberIDs[ex.email] = out.Member.ID
	}

	// 5. 验证 5 人动态平分占比均为 20.0%，第 6 人也可自由上车
	dash5 := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", captainCookie)
	if len(dash5.Members) != 5 {
		t.Fatalf("5-member dashboard want 5 members, got %d", len(dash5.Members))
	}
	for _, mc := range dash5.Members {
		if math.Abs(mc.SharePct-20.0) > 1e-6 {
			t.Fatalf("5-member carpool: member %s share_pct want 20.0, got %v", mc.Name, mc.SharePct)
		}
	}
	sixthResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"email":  "sixth@gmail.com",
		"name":   "第六人",
		"client": "agent",
	})
	if sixthResp.StatusCode != http.StatusCreated {
		t.Fatalf("6th person join on unlimited carpool want 201, got %d", sixthResp.StatusCode)
	}

	// 6. 普通拼车码会话（含首位 captain）绝不能越权锁车；仅站长可手动锁车
	if capLockTry := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/lock", captainCookie, ts.URL, "agy-quota", map[string]any{"locked": true}); capLockTry.StatusCode != http.StatusForbidden {
		t.Fatalf("captain manual lock must be 403 (owner only), got %d", capLockTry.StatusCode)
	}
	ownerLogin := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/login", "", map[string]any{"owner_key": boot.GeneratedOwnerKey})
	if ownerLogin.StatusCode != http.StatusOK {
		t.Fatalf("owner login want 200, got %d", ownerLogin.StatusCode)
	}
	var ownerCookie *http.Cookie
	for _, c := range ownerLogin.Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}
	lockResp := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/lock", ownerCookie, ts.URL, "agy-quota", map[string]any{"locked": true})
	if lockResp.StatusCode != http.StatusOK {
		t.Fatalf("owner manual lock want 200, got %d", lockResp.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": code, "email": "seventh@gmail.com", "client": "agent"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("7th person join while locked want 403, got %d", r.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": code, "email": "zhangsan@gmail.com", "client": "agent"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("existing email agent join while locked want 403, got %d", r.StatusCode)
	}
	enterResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/enter", "", map[string]any{"code": code})
	if enterResp.StatusCode != http.StatusOK {
		t.Fatalf("readonly enter while locked want 200, got %d", enterResp.StatusCode)
	}
	var viewerCookie *http.Cookie
	for _, c := range enterResp.Cookies() {
		if c.Name == sessionCookieName {
			viewerCookie = c
		}
	}
	if r := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/bind-self", viewerCookie, ts.URL, "agy-quota", map[string]any{"email": "captain.wang@gmail.com"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("bind-self while locked want 403, got %d", r.StatusCode)
	}

	// 7. 上报用量（同时验证向后兼容旧版客户端附带的 rate_limits 字段仍 200 OK）+ 成员修改昵称备注不影响额度与去重
	ingestZhang := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", memberTokens["zhangsan@gmail.com"], map[string]any{
		"agent_version": "0.4.0",
		"agent_os":      "windows/amd64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "aaaa1111bbbb2222",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 1_000_000, // $60
			},
		},
		"rate_limits": []map[string]any{
			{
				"session_hash":   "aaaa1111bbbb2222",
				"step_index":     2,
				"created_at":     fixedNow.Add(-1 * time.Hour).Format(time.RFC3339),
				"pool":           pricing.PoolGemini,
				"error_category": "http_429",
			},
		},
	})
	if ingestZhang.StatusCode != http.StatusOK {
		t.Fatalf("ingest 张三 failed: %d", ingestZhang.StatusCode)
	}
	// 张三修改自己的昵称备注为「三哥」
	renameZhang := mustJSONReq(t, http.MethodPut, ts.URL+"/api/member/profile", memberTokens["zhangsan@gmail.com"], map[string]any{
		"name": "三哥",
	})
	if renameZhang.StatusCode != http.StatusOK {
		t.Fatalf("member update profile want 200, got %d", renameZhang.StatusCode)
	}
	// 只读队友无权调用 /api/member/profile
	if rViewProf := mustCookieReq(t, http.MethodPut, ts.URL+"/api/member/profile", viewerCookie, ts.URL, "agy-quota", map[string]any{"name": "黑客"}); rViewProf.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer update profile want 403, got %d", rViewProf.StatusCode)
	}
	// 改完昵称后重复上报同一条记录仍幂等去重，历史额度保持 $60 且显示新备注「三哥」
	_ = mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", memberTokens["zhangsan@gmail.com"], map[string]any{
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "aaaa1111bbbb2222",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-2 * time.Hour).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 1_000_000,
			},
		},
	})
	dashZhang := fetchDashboard(t, ts.URL+"/api/dashboard?window=7d&pool=all", memberTokens["zhangsan@gmail.com"])
	foundZhang := false
	for _, mc := range dashZhang.Members {
		if mc.ID == memberIDs["zhangsan@gmail.com"] {
			foundZhang = true
			if mc.Name != "三哥" || mc.Email != "zhangsan@gmail.com" || math.Abs(mc.CostUSD-60.0) > 1e-6 || mc.EventCount != 1 {
				t.Fatalf("renamed member card mismatch: %+v", mc)
			}
		}
	}
	if !foundZhang {
		t.Fatal("renamed member 三哥 not found in dashboard")
	}

	// 8. 权限边界严格断言：普通成员、首位 captain 与只读队友均禁止修改车队设置、改价、删人、锁车、重设拼车码、重置他人凭据、建新车
	forbiddenCases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"carpool_settings", http.MethodPut, "/api/carpool/settings", map[string]any{"strict_account_match": false}},
		{"pricing", http.MethodPost, "/api/admin/pricing", map[string]any{"model_pattern": "x", "pool": "gemini", "output_price": 1}},
		{"delete_member", http.MethodDelete, fmt.Sprintf("/api/admin/members/%d", memberIDs["lisi@gmail.com"]), nil},
		{"lock_carpool", http.MethodPost, "/api/carpool/lock", map[string]any{"locked": false}},
		{"rotate_code", http.MethodPost, "/api/carpool/rotate-code", map[string]any{}},
		{"reset_other_token", http.MethodPost, fmt.Sprintf("/api/admin/members/%d/reset-token", memberIDs["lisi@gmail.com"]), map[string]any{}},
		{"update_pool", http.MethodPut, "/api/admin/pools/gemini", map[string]any{"cap_5h_usd": 100, "cap_7d_usd": 500}},
		{"create_carpool", http.MethodPost, "/api/owner/carpools", map[string]any{"name": "白嫖车", "max_seats": 4}},
	}
	for _, tc := range forbiddenCases {
		rMem := mustJSONReq(t, tc.method, ts.URL+tc.path, memberTokens["zhangsan@gmail.com"], tc.body)
		if rMem.StatusCode != http.StatusForbidden {
			t.Fatalf("member %s want 403, got %d", tc.name, rMem.StatusCode)
		}
		rCap := mustCookieReq(t, tc.method, ts.URL+tc.path, captainCookie, ts.URL, "agy-quota", tc.body)
		if rCap.StatusCode != http.StatusForbidden {
			t.Fatalf("captain %s want 403 (owner only), got %d", tc.name, rCap.StatusCode)
		}
		rView := mustCookieReq(t, tc.method, ts.URL+tc.path, viewerCookie, ts.URL, "agy-quota", tc.body)
		if rView.StatusCode != http.StatusForbidden {
			t.Fatalf("viewer %s want 403, got %d", tc.name, rView.StatusCode)
		}
	}
	if anonCreateCP := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/carpools", "", map[string]any{"name": "匿名建车"}); anonCreateCP.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous creating carpool want 401, got %d", anonCreateCP.StatusCode)
	}

	// 9. 站长动态改价 + 池子参考额度更新 + 已清理的撞限流端点返回 404/405
	reprice := mustCookieReq(t, http.MethodPost, ts.URL+"/api/admin/pricing", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"model_pattern":    "gemini-4-carbon",
		"pool":             pricing.PoolGemini,
		"input_price":      12.0,
		"cache_read_price": 0.6,
		"output_price":     30.0,
	})
	if reprice.StatusCode != http.StatusOK {
		t.Fatalf("owner reprice want 200, got %d", reprice.StatusCode)
	}
	updatePool := mustCookieReq(t, http.MethodPut, ts.URL+"/api/admin/pools/gemini", ownerCookie, ts.URL, "agy-quota", map[string]any{
		"cap_5h_usd": 30.0,
		"cap_7d_usd": 120.0,
	})
	if updatePool.StatusCode != http.StatusOK {
		t.Fatalf("owner update pool want 200, got %d", updatePool.StatusCode)
	}
	dashPool := fetchDashboard(t, ts.URL+"/api/dashboard?window=5h&pool=gemini", memberTokens["zhangsan@gmail.com"])
	if math.Abs(dashPool.Team.PoolCapUSD-30.0) > 1e-6 || math.Abs(dashPool.Team.TotalCostUSD-30.0) > 1e-6 {
		t.Fatalf("expected repriced gemini 5h cost=30 cap=30, got cost=%v cap=%v", dashPool.Team.TotalCostUSD, dashPool.Team.PoolCapUSD)
	}

	// 旧撞限流校准路由已彻底删除，返回 404 或 405
	calResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/calibrations", memberTokens["zhangsan@gmail.com"], map[string]any{
		"pool":        pricing.PoolGemini,
		"window_type": "5h",
	})
	if calResp.StatusCode != http.StatusNotFound && calResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("removed /api/calibrations want 404/405, got %d", calResp.StatusCode)
	}
	adoptResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/rate-limits/1/adopt", memberTokens["zhangsan@gmail.com"], map[string]any{
		"pool":        pricing.PoolGemini,
		"window_type": "5h",
	})
	if adoptResp.StatusCode != http.StatusNotFound && adoptResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("removed /api/rate-limits/1/adopt want 404/405, got %d", adoptResp.StatusCode)
	}
}

func TestMultiDeviceConcurrentIngestLegacyCompatAndRevocation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "multidev.db")
	store, err := storage.OpenServerStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_multidev_owner_secret_key_99999")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)
	fixedNow := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	srv.nowFunc = func() time.Time { return fixedNow }
	ts := httptest.NewServer(srv)
	defer ts.Close()

	code := boot.DefaultCarpoolCode

	// 1. 网页端首次以邮箱上车「小李」（成为首位车主）
	webJoin := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"email":  "xiaoli@gmail.com",
		"name":   "小李",
		"client": "web",
	})
	if webJoin.StatusCode != http.StatusCreated {
		t.Fatalf("web join want 201, got %d", webJoin.StatusCode)
	}
	var capCookie *http.Cookie
	for _, c := range webJoin.Cookies() {
		if c.Name == sessionCookieName {
			capCookie = c
		}
	}
	var webBody struct {
		DeviceToken string         `json:"device_token"`
		Member      storage.Member `json:"member"`
	}
	_ = json.NewDecoder(webJoin.Body).Decode(&webBody)

	// 2. 公司电脑(设备 A)与家里电脑(设备 B)用相同拼车码 + 同邮箱一键上车 -> 均返回 200 且签发独立 Token
	devAJoin := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"email":  " XiaoLi@Gmail.COM ",
		"client": "agent",
	})
	if devAJoin.StatusCode != http.StatusOK {
		t.Fatalf("device A join want 200, got %d", devAJoin.StatusCode)
	}
	var devABody struct {
		DeviceToken string         `json:"device_token"`
		Member      storage.Member `json:"member"`
		Reclaimed   bool           `json:"reclaimed"`
	}
	_ = json.NewDecoder(devAJoin.Body).Decode(&devABody)

	devBJoin := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"email":  "xiaoli@gmail.com",
		"client": "agent",
	})
	if devBJoin.StatusCode != http.StatusOK {
		t.Fatalf("device B join want 200, got %d", devBJoin.StatusCode)
	}
	var devBBody struct {
		DeviceToken string         `json:"device_token"`
		Member      storage.Member `json:"member"`
		Reclaimed   bool           `json:"reclaimed"`
	}
	_ = json.NewDecoder(devBJoin.Body).Decode(&devBBody)

	if devABody.Member.ID != webBody.Member.ID || devBBody.Member.ID != webBody.Member.ID {
		t.Fatalf("all joins must map to same member ID: web=%d A=%d B=%d", webBody.Member.ID, devABody.Member.ID, devBBody.Member.ID)
	}
	if devABody.DeviceToken == devBBody.DeviceToken || devABody.DeviceToken == webBody.DeviceToken {
		t.Fatalf("each device must receive a distinct token")
	}

	// 3. 设备 A 与设备 B 同时上报各自会话的数据 -> 互不踢下线，用量精准合并到同一成员「小李」名下
	ingA := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", devABody.DeviceToken, map[string]any{
		"agent_version": "0.4.0",
		"agent_os":      "windows/amd64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "devA-session-001",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-30 * time.Minute).Format(time.RFC3339),
				Model:        "gemini-4-carbon-high",
				OutputTokens: 1_000_000, // $60
			},
		},
	})
	if ingA.StatusCode != http.StatusOK {
		t.Fatalf("device A ingest want 200, got %d", ingA.StatusCode)
	}
	ingB := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", devBBody.DeviceToken, map[string]any{
		"agent_version": "0.4.0",
		"agent_os":      "darwin/arm64",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "devB-session-002",
				StepIndex:    1,
				CreatedAt:    fixedNow.Add(-10 * time.Minute).Format(time.RFC3339),
				Model:        "claude-sonnet-5-5-medium",
				OutputTokens: 1_500_000, // $15
			},
		},
	})
	if ingB.StatusCode != http.StatusOK {
		t.Fatalf("device B ingest want 200, got %d", ingB.StatusCode)
	}
	if cfgA := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", devABody.DeviceToken, nil); cfgA.StatusCode != http.StatusOK {
		t.Fatalf("device A must stay online after device B ingest, got %d", cfgA.StatusCode)
	}

	dashMerged := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", capCookie)
	// 仅统计近 7 天实际活跃的设备（设备 A 与设备 B 均上报了心跳与流水，未上报心跳的网页登录 Token 不计入设备数）
	if len(dashMerged.Members) != 1 || dashMerged.Members[0].Name != "小李" || dashMerged.Members[0].DeviceCount != 2 {
		t.Fatalf("expected single merged member 小李 with 2 active devices, got %+v", dashMerged.Members)
	}
	if math.Abs(dashMerged.Members[0].CostUSD-75.0) > 1e-6 || dashMerged.Members[0].EventCount != 2 {
		t.Fatalf("expected merged cost=$75.0 and event_count=2, got cost=%v events=%d", dashMerged.Members[0].CostUSD, dashMerged.Members[0].EventCount)
	}

	// 4. 模拟存量数据库仅有 members.device_token_hash（删除其 member_tokens 行）的老成员
	mLegacy, legacyToken, err := store.CreateMemberInCarpoolWithEmail(boot.DefaultCarpool.ID, "legacy@example.com", "老成员", storage.RoleMember, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	rawSQL, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawSQL.Exec(`DELETE FROM member_tokens WHERE member_id=?`, mLegacy.ID); err != nil {
		rawSQL.Close()
		t.Fatal(err)
	}
	rawSQL.Close()

	// 仅有 members.device_token_hash 时老 Token 依然有效（200 OK）
	if r := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", legacyToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("legacy members.device_token_hash token want 200, got %d", r.StatusCode)
	}
	// 再绑定第二台设备 -> 两个 Token 均有效
	legacyDev2Resp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{
		"code":   code,
		"email":  "legacy@example.com",
		"client": "agent",
	})
	if legacyDev2Resp.StatusCode != http.StatusOK {
		t.Fatalf("legacy second device join want 200, got %d", legacyDev2Resp.StatusCode)
	}
	var legacyDev2Body struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.NewDecoder(legacyDev2Resp.Body).Decode(&legacyDev2Body)

	// 5. 站长重置该成员设备凭据 -> 其老 Token 与第二台设备 Token 全部返回 401，仅重置后的新 Token 返回 200
	ownerLogin := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/login", "", map[string]any{
		"owner_key": "agy_own_multidev_owner_secret_key_99999",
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
	resetLegacy := mustCookieReq(t, http.MethodPost, fmt.Sprintf("%s/api/admin/members/%d/reset-token", ts.URL, mLegacy.ID), ownerCookie, ts.URL, "agy-quota", map[string]any{})
	if resetLegacy.StatusCode != http.StatusOK {
		t.Fatalf("reset legacy token want 200, got %d", resetLegacy.StatusCode)
	}
	var resetLegacyBody struct {
		DeviceToken string `json:"device_token"`
	}
	_ = json.NewDecoder(resetLegacy.Body).Decode(&resetLegacyBody)
	if r := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", legacyToken, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old legacy token after reset want 401, got %d", r.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", legacyDev2Body.DeviceToken, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old device 2 token after reset want 401, got %d", r.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", resetLegacyBody.DeviceToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("new reset token want 200, got %d", r.StatusCode)
	}

	// 6. 禁用「阿强」-> 其设备 A 和设备 B 的 Token 全部立即返回 401，且尝试同邮箱重新认领返回 403
	mQiang, qiangTokA, err := store.JoinCarpool(boot.DefaultCarpool.ID, "aqiang@gmail.com")
	if err != nil {
		t.Fatal(err)
	}
	_, qiangTokB, createdQ2, err := store.JoinCarpoolByEmail(boot.DefaultCarpool.ID, "aqiang@gmail.com", "", "agent")
	if err != nil || createdQ2 {
		t.Fatalf("阿强 device B join failed: created=%v err=%v", createdQ2, err)
	}
	disableQiang := mustCookieReq(t, http.MethodPut, fmt.Sprintf("%s/api/admin/members/%d", ts.URL, mQiang.ID), ownerCookie, ts.URL, "agy-quota", map[string]any{
		"email":        mQiang.Email,
		"name":         mQiang.Name,
		"role":         mQiang.Role,
		"share_weight": mQiang.ShareWeight,
		"enabled":      false,
	})
	if disableQiang.StatusCode != http.StatusOK {
		t.Fatalf("disable 阿强 want 200, got %d", disableQiang.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodGet, ts.URL+"/api/agent/config", qiangTokA, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled member device A token want 401, got %d", r.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", qiangTokB, map[string]any{"usage": []scanner.UsageRecord{}}); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled member device B ingest want 401, got %d", r.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": code, "email": "aqiang@gmail.com", "client": "agent"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("disabled member reclaim want 403, got %d", r.StatusCode)
	}

	// 7. 站长开启手动锁车 -> 锁车后新邮箱与同邮箱认领均返回 403
	if lockRes := mustCookieReq(t, http.MethodPost, ts.URL+"/api/carpool/lock", ownerCookie, ts.URL, "agy-quota", map[string]any{"locked": true}); lockRes.StatusCode != http.StatusOK {
		t.Fatalf("owner lock carpool want 200, got %d", lockRes.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": code, "email": "stranger@gmail.com", "client": "web"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("locked new email want 403, got %d", r.StatusCode)
	}
	if r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": code, "email": "xiaoli@gmail.com", "client": "web"}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("locked existing captain reclaim want 403, got %d", r.StatusCode)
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
	jA := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": boot.DefaultCarpoolCode, "email": "cap-a@gmail.com", "name": "A车主", "client": "agent"})
	var aOut struct {
		DeviceToken string         `json:"device_token"`
		Member      storage.Member `json:"member"`
	}
	_ = json.NewDecoder(jA.Body).Decode(&aOut)

	jB := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", map[string]any{"code": cpBResp.CarpoolCode, "email": "cap-b@gmail.com", "name": "B车主", "client": "agent"})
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

	// 车队 A 成员尝试越权删除或重置车队 B 成员 -> 403 Forbidden（所有管理接口仅限站长）
	crossDel := mustJSONReq(t, http.MethodDelete, fmt.Sprintf("%s/api/admin/members/%d", ts.URL, bOut.Member.ID), aOut.DeviceToken, nil)
	if crossDel.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner delete member want 403, got %d", crossDel.StatusCode)
	}
	crossReset := mustJSONReq(t, http.MethodPost, fmt.Sprintf("%s/api/admin/members/%d/reset-token", ts.URL, bOut.Member.ID), aOut.DeviceToken, map[string]any{})
	if crossReset.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner reset token want 403, got %d", crossReset.StatusCode)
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

	// 配置可信代理为 10.99.99.99（验证防 X-Forwarded-For 伪造！）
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

	// 2. 伪造 X-Forwarded-For / X-Real-IP / CF-Connecting-IP 试拼车码 5 次 -> 按真实 IP 封禁并返回 429 + Retry-After
	for i := 1; i <= 5; i++ {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/carpool/enter", bytes.NewReader([]byte(`{"code":"AGY-AAAA-BBBB-CCCC"}`)))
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
	req6, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/carpool/enter", bytes.NewReader([]byte(`{"code":"`+boot.DefaultCarpoolCode+`"}`)))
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
	if ownerCookie == nil || !ownerCookie.HttpOnly || !ownerCookie.Secure || ownerCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected HttpOnly+Secure+SameSite=Lax cookie behind HTTPS proxy, got %+v", ownerCookie)
	}

	// CSRF 测试：跨站 Origin 被拒 (403)
	rEvilOrigin := mustCookieReq(t, http.MethodPut, ts2.URL+"/api/carpool/settings", ownerCookie, "https://evil.attacker.com", "agy-quota", map[string]any{"strict_account_match": false})
	if rEvilOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin CSRF write want 403, got %d", rEvilOrigin.StatusCode)
	}
	// CSRF 测试：缺少 X-Requested-With 被拒 (403)
	rNoXRW := mustCookieReq(t, http.MethodPut, ts2.URL+"/api/carpool/settings", ownerCookie, ts2.URL, "", map[string]any{"strict_account_match": false})
	if rNoXRW.StatusCode != http.StatusForbidden {
		t.Fatalf("missing X-Requested-With CSRF write want 403, got %d", rNoXRW.StatusCode)
	}
	// CSRF 测试：同源 Origin + X-Requested-With: agy-quota 放行 (200)
	rGoodCSRF := mustCookieReq(t, http.MethodPut, ts2.URL+"/api/carpool/settings", ownerCookie, ts2.URL, "agy-quota", map[string]any{"strict_account_match": true})
	if rGoodCSRF.StatusCode != http.StatusOK {
		t.Fatalf("same-origin CSRF write want 200, got %d", rGoodCSRF.StatusCode)
	}

	// 超大 Body 截断保护：普通 JSON 接口 > 64 KiB 返回 413
	hugePayload := `{"code":"` + strings.Repeat("A", 70*1024) + `"}`
	rHuge, err := http.Post(ts2.URL+"/api/carpool/enter", "application/json", strings.NewReader(hugePayload))
	if err != nil {
		t.Fatal(err)
	}
	rHuge.Body.Close()
	if rHuge.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON body want 413, got %d", rHuge.StatusCode)
	}

	// 采集器单批超过 500 条记录 -> 413
	jMem := mustJSONReq(t, http.MethodPost, ts2.URL+"/api/carpool/join", "", map[string]any{"code": boot.DefaultCarpoolCode, "email": "batch@gmail.com", "name": "大批量测试", "client": "agent"})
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

func TestStaticAssetsNoCacheHeadersAndVersionedAssetQueries(t *testing.T) {
	store, err := storage.OpenServerStore(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.EnsureBootstrap(""); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(store))
	defer ts.Close()

	v := version.Version
	paths := []string{
		"/",
		"/static/js/server.js",
		"/static/js/server.js?v=" + v,
		"/static/js/utils.js?v=" + v,
		"/static/css/style.css?v=" + v,
	}
	for _, p := range paths {
		resp, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s failed: %v", p, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s want 200, got %d", p, resp.StatusCode)
		}
		cc := resp.Header.Get("Cache-Control")
		if cc != noCacheControlHeader {
			t.Fatalf("GET %s Cache-Control want %q, got %q", p, noCacheControlHeader, cc)
		}
		if strings.Contains(strings.ToLower(cc), "max-age") {
			t.Fatalf("GET %s Cache-Control must not contain max-age: %q", p, cc)
		}
		if resp.Header.Get("Pragma") != "no-cache" {
			t.Fatalf("GET %s Pragma want no-cache, got %q", p, resp.Header.Get("Pragma"))
		}
		if resp.Header.Get("Expires") != "0" {
			t.Fatalf("GET %s Expires want 0, got %q", p, resp.Header.Get("Expires"))
		}

		text := string(body)
		extractAssetVer := func(src, prefix, quote string) string {
			idx := strings.Index(src, prefix)
			if idx < 0 {
				return ""
			}
			rest := src[idx+len(prefix):]
			end := strings.Index(rest, quote)
			if end < 0 {
				return ""
			}
			return rest[:end]
		}
		isValidAssetVer := func(got string) bool {
			return got == v || strings.HasPrefix(got, v+"-")
		}
		switch p {
		case "/":
			cssVer := extractAssetVer(text, `href="/static/css/style.css?v=`, `"`)
			jsVer := extractAssetVer(text, `src="/static/js/server.js?v=`, `"`)
			if !isValidAssetVer(cssVer) {
				t.Fatalf("index.html missing versioned CSS ref starting with %s, got %q", v, cssVer)
			}
			if !isValidAssetVer(jsVer) || jsVer != cssVer {
				t.Fatalf("index.html JS ref version mismatch: css=%q js=%q", cssVer, jsVer)
			}
			if !strings.Contains(text, `id="boot-view"`) {
				t.Fatalf("index.html missing anti-blank boot-view fallback")
			}
		case "/static/js/server.js":
			utilsVer := extractAssetVer(text, `'/static/js/utils.js?v=`, `'`)
			if !isValidAssetVer(utilsVer) {
				t.Fatalf("server.js missing versioned utils.js import starting with %s, got %q", v, utilsVer)
			}
		}
	}
}
