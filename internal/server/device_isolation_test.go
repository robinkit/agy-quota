package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type testClock struct {
	mu sync.RWMutex
	t  time.Time
}

func newTestClock(t time.Time) *testClock {
	return &testClock{t: t.UTC()}
}

func (c *testClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.t
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t.UTC()
	c.mu.Unlock()
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestDeviceDeduplicationSecondaryIsolationZombieExpiryAndBackfill(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "device-iso.db")
	store, err := storage.OpenServerStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	clock := newTestClock(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	store.SetNowFunc(clock.Now)

	boot, err := store.EnsureBootstrap("agy_own_device_iso_key")
	if err != nil {
		t.Fatal(err)
	}
	cpID := boot.DefaultCarpool.ID
	code := boot.DefaultCarpoolCode

	srv := New(store)
	srv.nowFunc = clock.Now
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 站长登录以便查询看板与成员列表
	ownerResp := mustJSONReq(t, http.MethodPost, ts.URL+"/api/owner/login", "", map[string]any{
		"owner_key": "agy_own_device_iso_key",
	})
	if ownerResp.StatusCode != http.StatusOK {
		t.Fatalf("owner login want 200, got %d", ownerResp.StatusCode)
	}
	var ownerCookie *http.Cookie
	for _, c := range ownerResp.Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
			break
		}
	}
	if ownerCookie == nil {
		t.Fatalf("missing session cookie on owner login")
	}

	joinWithDevice := func(email, client, devID string) string {
		payload := map[string]any{
			"code":   code,
			"email":  email,
			"client": client,
		}
		if devID != "" {
			payload["device_id"] = devID
		}
		r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/carpool/join", "", payload)
		if r.StatusCode != http.StatusCreated && r.StatusCode != http.StatusOK {
			t.Fatalf("join (%s/%s) failed: status=%d", email, client, r.StatusCode)
		}
		var out struct {
			DeviceToken string `json:"device_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&out)
		if out.DeviceToken == "" {
			t.Fatalf("empty device_token on join")
		}
		return out.DeviceToken
	}

	ingest := func(tok string, body map[string]any) {
		r := mustJSONReq(t, http.MethodPost, ts.URL+"/api/ingest", tok, body)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("ingest failed: status=%d", r.StatusCode)
		}
	}

	// 1. 同一台物理机（device_id = e658b4d8bb58e0cf）上同时上车 Go exe + Orca + Magpie 三个客户端
	const primaryDevID = "e658b4d8bb58e0cf"
	tokGo := joinWithDevice("alice@gmail.com", "agent", primaryDevID)
	tokOrca := joinWithDevice("alice@gmail.com", "orca-plugin", primaryDevID)
	tokMagpie := joinWithDevice("alice@gmail.com", "magpie-plugin", primaryDevID)

	ingest(tokGo, map[string]any{
		"agent_version":          "0.6.2",
		"agent_os":               "windows/amd64",
		"device_id":              primaryDevID,
		"detected_account_match": true,
		"matched_account_mask":   "al***@gmail.com",
		"usage": []scanner.UsageRecord{
			{
				SessionHash:  "sess-primary-001",
				StepIndex:    1,
				CreatedAt:    clock.Now().Add(-5 * time.Minute).Format(time.RFC3339),
				Model:        "gemini-4-neon-high",
				OutputTokens: 100_000,
			},
		},
	})
	ingest(tokOrca, map[string]any{
		"agent_version":          "orca-plugin/0.6.2",
		"agent_os":               "windows/amd64",
		"device_id":              primaryDevID,
		"detected_account_match": true,
		"matched_account_mask":   "al***@gmail.com",
		"usage":                  []scanner.UsageRecord{},
	})
	ingest(tokMagpie, map[string]any{
		"agent_version":          "magpie-plugin/0.6.2",
		"agent_os":               "win32/x64",
		"device_id":              primaryDevID,
		"detected_account_match": true,
		"matched_account_mask":   "al***@gmail.com",
		"usage":                  []scanner.UsageRecord{},
	})

	dash1 := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	if len(dash1.Members) != 1 {
		t.Fatalf("expected 1 member, got %d", len(dash1.Members))
	}
	alice := dash1.Members[0]
	if alice.DeviceCount != 1 {
		t.Fatalf("same physical machine (Go + Orca + Magpie) must deduplicate to 1 device, got %d", alice.DeviceCount)
	}
	if alice.AccountMatchStatus != "matched" || alice.AgentOS != "windows/amd64" {
		t.Fatalf("expected primary matched status & normalized windows/amd64, got status=%q os=%q", alice.AccountMatchStatus, alice.AgentOS)
	}

	// 2. 两台同步了 Magpie 但未登录反重力账号的副机（account_match=false, usage=[]）上报心跳：
	//    - 不得计入 device_count（仍为 1）；
	//    - 近 10 分钟内有已匹配主设备时，不得把主设备状态覆盖为 mismatched 或把 agent_os 覆盖为 darwin/arm64！
	const subDev1 = "6f92918c1cf9ee23"
	const subDev2 = "53b8ab06f63f58e9"
	tokSub1 := joinWithDevice("alice@gmail.com", "magpie-plugin", subDev1)
	tokSub2 := joinWithDevice("alice@gmail.com", "magpie-plugin", subDev2)

	clock.Advance(2 * time.Minute)
	ingest(tokSub1, map[string]any{
		"agent_version":          "magpie-plugin/0.6.2",
		"agent_os":               "darwin/arm64",
		"device_id":              subDev1,
		"detected_account_match": false,
		"usage":                  []scanner.UsageRecord{},
	})
	ingest(tokSub2, map[string]any{
		"agent_version":          "magpie-plugin/0.6.2",
		"agent_os":               "linux/amd64",
		"device_id":              subDev2,
		"detected_account_match": false,
		"usage":                  []scanner.UsageRecord{},
	})

	dash2 := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	alice2 := dash2.Members[0]
	if alice2.DeviceCount != 1 {
		t.Fatalf("unmatched secondary machines without usage must NOT be counted, want 1, got %d", alice2.DeviceCount)
	}
	if alice2.AccountMatchStatus != "matched" || alice2.AccountMasked != "al***@gmail.com" || alice2.AgentOS != "windows/amd64" {
		t.Fatalf("secondary machines polluted primary status! got status=%q mask=%q os=%q",
			alice2.AccountMatchStatus, alice2.AccountMasked, alice2.AgentOS)
	}

	// 3. 老客户端升级后经 /api/ingest 自动回填 device_id：
	//    先模拟老版本客户端 join（不带 device_id）并心跳（此时视为第 2 台设备）；
	//    随后升级带上主机相同 primaryDevID 再次 /api/ingest -> 自动回填并合并为 1 台设备！
	tokLegacyClient := joinWithDevice("alice@gmail.com", "agent", "")
	ingest(tokLegacyClient, map[string]any{
		"agent_version": "0.5.1",
		"agent_os":      "windows/amd64",
		"usage":         []scanner.UsageRecord{},
	})
	dashBeforeBackfill := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	if dashBeforeBackfill.Members[0].DeviceCount != 2 {
		t.Fatalf("old active client without device_id should temporarily count as separate device (want 2), got %d", dashBeforeBackfill.Members[0].DeviceCount)
	}

	ingest(tokLegacyClient, map[string]any{
		"agent_version":          "0.6.2",
		"agent_os":               "windows/amd64",
		"device_id":              primaryDevID,
		"detected_account_match": true,
		"matched_account_mask":   "al***@gmail.com",
		"usage":                  []scanner.UsageRecord{},
	})
	dashAfterBackfill := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	if dashAfterBackfill.Members[0].DeviceCount != 1 {
		t.Fatalf("upgraded client backfilling primary device_id must merge back to 1 device, got %d", dashAfterBackfill.Members[0].DeviceCount)
	}

	// 核验 member_tokens 表中确实完成了 device_id 回填
	tokens, err := store.ListMemberTokens(cpID, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	backfilledCount := 0
	for _, tk := range tokens {
		if tk.DeviceID == primaryDevID {
			backfilledCount++
		}
	}
	if backfilledCount != 4 {
		t.Fatalf("expected 4 tokens with primary device_id after backfill, got %d (%+v)", backfilledCount, tokens)
	}

	// 4. 第二台真正匹配的主力电脑上线 -> device_count 变为 2
	const secondWorkstation = "1122334455667788"
	tokSecondPC := joinWithDevice("alice@gmail.com", "orca-plugin", secondWorkstation)
	ingest(tokSecondPC, map[string]any{
		"agent_version":          "orca-plugin/0.6.2",
		"agent_os":               "darwin/arm64",
		"device_id":              secondWorkstation,
		"detected_account_match": true,
		"matched_account_mask":   "al***@gmail.com",
		"usage":                  []scanner.UsageRecord{},
	})
	dashTwoPCs := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	if dashTwoPCs.Members[0].DeviceCount != 2 {
		t.Fatalf("two distinct matched machines should count as 2 devices, got %d", dashTwoPCs.Members[0].DeviceCount)
	}

	// 5. 时间推进 8 天（> 7 天）：停用的旧主力机成为僵尸 Token 不再计入；仅当 secondWorkstation 发送新心跳后 device_count=1；
	//    在 secondWorkstation 发心跳前所有 Token 都超过 7 天，device_count 如实返回 0。
	clock.Advance(8 * 24 * time.Hour)
	dashExpired := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	if dashExpired.Members[0].DeviceCount != 0 {
		t.Fatalf("all tokens inactive > 7d should yield device_count=0, got %d", dashExpired.Members[0].DeviceCount)
	}

	ingest(tokSecondPC, map[string]any{
		"agent_version":          "orca-plugin/0.6.2",
		"agent_os":               "darwin/arm64",
		"device_id":              secondWorkstation,
		"detected_account_match": true,
		"matched_account_mask":   "al***@gmail.com",
		"usage":                  []scanner.UsageRecord{},
	})
	dashOneActive := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	if dashOneActive.Members[0].DeviceCount != 1 {
		t.Fatalf("only 1 machine active within 7d should yield device_count=1, got %d", dashOneActive.Members[0].DeviceCount)
	}

	// 6. 超过 10 分钟无已匹配主设备活跃后，未匹配副机再上报时允许如实反映当前不匹配状态
	clock.Advance(15 * time.Minute)
	ingest(tokSub1, map[string]any{
		"agent_version":          "magpie-plugin/0.6.2",
		"agent_os":               "darwin/arm64",
		"device_id":              subDev1,
		"detected_account_match": false,
		"usage":                  []scanner.UsageRecord{},
	})
	dashAfter15m := fetchDashboardWithCookie(t, ts.URL+"/api/dashboard?window=7d&pool=all", ownerCookie)
	if dashAfter15m.Members[0].AccountMatchStatus != "mismatched" {
		t.Fatalf("after >10m without active matched primary, secondary status should be reflected, got %q", dashAfter15m.Members[0].AccountMatchStatus)
	}
	// 但副机无流水仍不计入 device_count（仍只有 secondWorkstation 1 台）
	if dashAfter15m.Members[0].DeviceCount != 1 {
		t.Fatalf("unmatched secondary without usage still must not increase device_count, want 1, got %d", dashAfter15m.Members[0].DeviceCount)
	}
}
