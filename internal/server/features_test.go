package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agy-quota/agy-quota/internal/guard"
	"github.com/agy-quota/agy-quota/internal/notify"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func doJSONReq(srv http.Handler, method, path string, body any, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "http://quota.local"+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://quota.local")
	req.Header.Set("X-Requested-With", "agy-quota")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestAdminTelegramMutePreservation(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	if _, err := store.EnsureBootstrap("agy_own_mute_test"); err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	srv := New(store)

	rLogin := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "agy_own_mute_test"}, nil, "")
	if rLogin.Code != http.StatusOK {
		t.Fatalf("owner login expected 200, got %d", rLogin.Code)
	}
	var ownerCookie *http.Cookie
	for _, c := range rLogin.Result().Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}
	if ownerCookie == nil {
		t.Fatalf("expected owner session cookie")
	}

	// 1. Set mute preset to 2h via dedicated endpoint (requires explicit carpool_id)
	rMissingID := doJSONReq(srv, http.MethodPost, "/api/admin/telegram/mute", map[string]any{"duration": "2h"}, ownerCookie, "")
	if rMissingID.Code != http.StatusBadRequest {
		t.Fatalf("mute without carpool_id expected 400, got %d body=%s", rMissingID.Code, rMissingID.Body.String())
	}
	rMute := doJSONReq(srv, http.MethodPost, "/api/admin/telegram/mute", map[string]any{"carpool_id": 1, "duration": "2h"}, ownerCookie, "")
	if rMute.Code != http.StatusOK {
		t.Fatalf("mute 2h expected 200, got %d body=%s", rMute.Code, rMute.Body.String())
	}
	var muteResp struct {
		OK         bool   `json:"ok"`
		MutedUntil string `json:"muted_until"`
	}
	if err := json.Unmarshal(rMute.Body.Bytes(), &muteResp); err != nil {
		t.Fatalf("decode mute resp: %v", err)
	}
	if !muteResp.OK || muteResp.MutedUntil == "" {
		t.Fatalf("expected non-empty muted_until, got %+v", muteResp)
	}

	// 2. Save unrelated Telegram config -> muted_until must remain preserved
	rPut := doJSONReq(srv, http.MethodPut, "/api/admin/telegram", map[string]any{
		"enabled":              false,
		"group_chat_id":        "-100123456",
		"admin_chat_id":        "123456",
		"notify_digest_target": "admin",
	}, ownerCookie, "")
	if rPut.Code != http.StatusOK {
		t.Fatalf("put telegram expected 200, got %d body=%s", rPut.Code, rPut.Body.String())
	}
	rGet := doJSONReq(srv, http.MethodGet, "/api/admin/telegram", nil, ownerCookie, "")
	if rGet.Code != http.StatusOK {
		t.Fatalf("get telegram expected 200, got %d", rGet.Code)
	}
	var tgResp struct {
		Config struct {
			MutedUntil  string `json:"muted_until"`
			GroupChatID string `json:"group_chat_id"`
		} `json:"telegram"`
	}
	if err := json.Unmarshal(rGet.Body.Bytes(), &tgResp); err != nil {
		t.Fatalf("decode get telegram resp: %v", err)
	}
	if tgResp.Config.MutedUntil != muteResp.MutedUntil {
		t.Fatalf("expected muted_until %q preserved after PUT /api/admin/telegram, got %q", muteResp.MutedUntil, tgResp.Config.MutedUntil)
	}

	// 3. Clear mute via duration="off"
	rOff := doJSONReq(srv, http.MethodPost, "/api/admin/telegram/mute", map[string]any{"carpool_id": 1, "duration": "off"}, ownerCookie, "")
	if rOff.Code != http.StatusOK {
		t.Fatalf("mute off expected 200, got %d body=%s", rOff.Code, rOff.Body.String())
	}
	var offResp struct {
		MutedUntil string `json:"muted_until"`
	}
	_ = json.Unmarshal(rOff.Body.Bytes(), &offResp)
	if offResp.MutedUntil != "" {
		t.Fatalf("expected empty muted_until after off, got %q", offResp.MutedUntil)
	}
}

func TestCarpoolRevealCodeEndpoint(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "reveal.db")
	store, err := storage.OpenServerStore(dbPath)
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("agy_own_reveal_test")
	if err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	srv := New(store)

	// 1. Unauthenticated -> 401
	rUnauth := doJSONReq(srv, http.MethodPost, "/api/carpool/reveal-code", nil, nil, "")
	if rUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated reveal-code expected 401, got %d", rUnauth.Code)
	}

	// 2. Viewer session -> 403
	rEnter := doJSONReq(srv, http.MethodPost, "/api/carpool/enter", map[string]any{"code": boot.DefaultCarpoolCode}, nil, "")
	var viewerCookie *http.Cookie
	for _, c := range rEnter.Result().Cookies() {
		if c.Name == sessionCookieName {
			viewerCookie = c
		}
	}
	if viewerCookie == nil {
		t.Fatalf("expected viewer cookie")
	}
	rViewer := doJSONReq(srv, http.MethodPost, "/api/carpool/reveal-code", nil, viewerCookie, "")
	if rViewer.Code != http.StatusForbidden {
		t.Fatalf("viewer reveal-code expected 403, got %d", rViewer.Code)
	}

	// 3. Owner login
	rOwner := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "agy_own_reveal_test"}, nil, "")
	var ownerCookie *http.Cookie
	for _, c := range rOwner.Result().Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}
	if ownerCookie == nil {
		t.Fatalf("expected owner cookie")
	}

	// 4. Cross-origin owner request -> 403
	crossReq := httptest.NewRequest(http.MethodPost, "http://quota.local/api/carpool/reveal-code", nil)
	crossReq.Header.Set("Origin", "https://evil.example")
	crossReq.Header.Set("X-Requested-With", "agy-quota")
	crossReq.AddCookie(ownerCookie)
	crossRec := httptest.NewRecorder()
	srv.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin owner reveal-code expected 403, got %d", crossRec.Code)
	}

	// 5. Same-origin owner request -> 200, no-store, exact code & AGY-****-XXXX hint
	rReveal1 := doJSONReq(srv, http.MethodPost, "/api/carpool/reveal-code", nil, ownerCookie, "")
	if rReveal1.Code != http.StatusOK {
		t.Fatalf("owner reveal-code expected 200, got %d body=%s", rReveal1.Code, rReveal1.Body.String())
	}
	if !strings.Contains(rReveal1.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected no-store header on reveal-code")
	}
	var rev1 struct {
		OK          bool   `json:"ok"`
		CarpoolID   int64  `json:"carpool_id"`
		CodeHint    string `json:"code_hint"`
		CarpoolCode string `json:"carpool_code"`
	}
	if err := json.Unmarshal(rReveal1.Body.Bytes(), &rev1); err != nil {
		t.Fatalf("decode reveal resp: %v", err)
	}
	if !rev1.OK || rev1.CarpoolCode != boot.DefaultCarpoolCode || rev1.CodeHint != storage.CarpoolCodeHint(rev1.CarpoolCode) {
		t.Fatalf("unexpected reveal response: %+v", rev1)
	}

	// 6. /api/owner/carpools and /api/dashboard must not leak plaintext carpool_code or code_enc
	rList := doJSONReq(srv, http.MethodGet, "/api/owner/carpools", nil, ownerCookie, "")
	if strings.Contains(rList.Body.String(), boot.DefaultCarpoolCode) || strings.Contains(rList.Body.String(), "code_enc") {
		t.Fatalf("owner/carpools leaked carpool_code or code_enc")
	}
	rDash := doJSONReq(srv, http.MethodGet, "/api/dashboard?window=7d&pool=all", nil, ownerCookie, "")
	if strings.Contains(rDash.Body.String(), boot.DefaultCarpoolCode) || strings.Contains(rDash.Body.String(), "code_enc") {
		t.Fatalf("dashboard leaked carpool_code or code_enc")
	}

	// 7. Create second carpool, switch -> reveals carpool 2's code (tenant isolation)
	rCp2 := doJSONReq(srv, http.MethodPost, "/api/owner/carpools", map[string]any{"name": "第二车队"}, ownerCookie, "")
	var cp2Resp struct {
		Carpool     storage.Carpool `json:"carpool"`
		CarpoolCode string          `json:"carpool_code"`
	}
	if err := json.Unmarshal(rCp2.Body.Bytes(), &cp2Resp); err != nil {
		t.Fatalf("decode create carpool 2: %v", err)
	}
	_ = doJSONReq(srv, http.MethodPost, "/api/owner/switch-carpool", map[string]any{"carpool_id": cp2Resp.Carpool.ID}, ownerCookie, "")
	rReveal2 := doJSONReq(srv, http.MethodPost, "/api/carpool/reveal-code", nil, ownerCookie, "")
	if rReveal2.Code != http.StatusOK {
		t.Fatalf("carpool 2 reveal-code expected 200, got %d", rReveal2.Code)
	}
	var rev2 struct {
		CarpoolID   int64  `json:"carpool_id"`
		CarpoolCode string `json:"carpool_code"`
	}
	_ = json.Unmarshal(rReveal2.Body.Bytes(), &rev2)
	if rev2.CarpoolID != cp2Resp.Carpool.ID || rev2.CarpoolCode != cp2Resp.CarpoolCode {
		t.Fatalf("expected carpool 2 code %q, got %+v", cp2Resp.CarpoolCode, rev2)
	}

	// 8. Legacy carpool (code_enc='') -> 409 Conflict
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE carpools SET code_enc='' WHERE id=?`, cp2Resp.Carpool.ID); err != nil {
		t.Fatalf("clear code_enc: %v", err)
	}
	rLegacy := doJSONReq(srv, http.MethodPost, "/api/carpool/reveal-code", nil, ownerCookie, "")
	if rLegacy.Code != http.StatusConflict {
		t.Fatalf("legacy carpool reveal-code expected 409, got %d body=%s", rLegacy.Code, rLegacy.Body.String())
	}
}

func TestMemberTelegramEndpointsAndOwnerIssuance(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("owner-tg-secret")
	if err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	cp := boot.DefaultCarpool
	m1, tok1, err := store.CreateMember(cp.ID, "alice@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	srv := New(store)

	// 1. Auth boundary: unauthenticated /api/member/telegram -> 401
	if r := doJSONReq(srv, http.MethodGet, "/api/member/telegram", nil, nil, ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer, got %d", r.Code)
	}

	// 2. Owner logs in and updates telegram config with allow_member_code_bind=false
	rLogin := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "owner-tg-secret"}, nil, "")
	if rLogin.Code != http.StatusOK {
		t.Fatalf("owner login failed: %d", rLogin.Code)
	}
	ownerCookie := rLogin.Result().Cookies()[0]

	rTG := doJSONReq(srv, http.MethodPut, "/api/admin/telegram", map[string]any{
		"enabled":                true,
		"allow_member_code_bind": false,
		"notify_warn_target":     "admin",
		"notify_critical_target": "both",
		"notify_digest_target":   "group",
	}, ownerCookie, "")
	if rTG.Code != http.StatusOK {
		t.Fatalf("PUT /api/admin/telegram failed: %d body=%s", rTG.Code, rTG.Body.String())
	}
	// Omitting allow_member_code_bind preserves false
	rTG2 := doJSONReq(srv, http.MethodPut, "/api/admin/telegram", map[string]any{
		"enabled":                true,
		"notify_warn_target":     "admin",
		"notify_critical_target": "both",
		"notify_digest_target":   "group",
	}, ownerCookie, "")
	if rTG2.Code != http.StatusOK {
		t.Fatalf("PUT /api/admin/telegram omit failed: %d", rTG2.Code)
	}
	rawCfg, _ := store.GetTelegramConfigRaw(cp.ID)
	if rawCfg.MemberCodeBindAllowed() {
		t.Fatalf("expected allow_member_code_bind preserved as false")
	}

	// 3. Member GET /api/member/telegram
	rStatus := doJSONReq(srv, http.MethodGet, "/api/member/telegram", nil, nil, tok1)
	if rStatus.Code != http.StatusOK {
		t.Fatalf("GET /api/member/telegram failed: %d body=%s", rStatus.Code, rStatus.Body.String())
	}
	var stPayload struct {
		AllowCodeBind bool `json:"allow_code_bind"`
		Bound         bool `json:"bound"`
	}
	if err := json.Unmarshal(rStatus.Body.Bytes(), &stPayload); err != nil {
		t.Fatalf("decode member tg status: %v", err)
	}
	if stPayload.AllowCodeBind || stPayload.Bound {
		t.Fatalf("unexpected initial status: %+v", stPayload)
	}

	// 4. Member POST /api/member/telegram/bind-token
	rBind := doJSONReq(srv, http.MethodPost, "/api/member/telegram/bind-token", nil, nil, tok1)
	if rBind.Code != http.StatusCreated {
		t.Fatalf("POST /api/member/telegram/bind-token failed: %d body=%s", rBind.Code, rBind.Body.String())
	}
	var bt struct {
		BindToken     string `json:"bind_token"`
		ManualCommand string `json:"manual_command"`
	}
	if err := json.Unmarshal(rBind.Body.Bytes(), &bt); err != nil {
		t.Fatalf("decode bind token: %v", err)
	}
	if !strings.HasPrefix(bt.BindToken, "TGB_") || bt.ManualCommand != "/bind "+bt.BindToken {
		t.Fatalf("unexpected bind token response: %+v", bt)
	}

	// Simulate binding via storage (use context.Background, never ResponseRecorder.Result().Request)
	if _, _, err := store.ConsumeTGBindTokenContext(context.Background(), bt.BindToken, []int64{cp.ID}, "12345678"); err != nil {
		t.Fatalf("ConsumeTGBindTokenContext: %v", err)
	}

	// 5. Member PUT /api/member/telegram/prefs
	f := false
	rPrefs := doJSONReq(srv, http.MethodPut, "/api/member/telegram/prefs", map[string]any{
		"notify_alerts": f,
		"mute_duration": "2h",
	}, nil, tok1)
	if rPrefs.Code != http.StatusOK {
		t.Fatalf("PUT /api/member/telegram/prefs failed: %d body=%s", rPrefs.Code, rPrefs.Body.String())
	}
	mAfter, _ := store.GetMemberByIDInCarpool(cp.ID, m1.ID)
	if mAfter.TGNotifyAlerts || !mAfter.TGNotifyDigest || mAfter.TGMutedUntil == "" {
		t.Fatalf("unexpected member prefs after PUT: %+v", mAfter)
	}

	// 6. Member DELETE /api/member/telegram
	rUnbind := doJSONReq(srv, http.MethodDelete, "/api/member/telegram", nil, nil, tok1)
	if rUnbind.Code != http.StatusOK {
		t.Fatalf("DELETE /api/member/telegram failed: %d body=%s", rUnbind.Code, rUnbind.Body.String())
	}
	mUnbound, _ := store.GetMemberByIDInCarpool(cp.ID, m1.ID)
	if mUnbound.TGUserID != "" || mUnbound.TGMutedUntil != "" {
		t.Fatalf("expected unbound member, got %+v", mUnbound)
	}

	// 7. Owner POST /api/admin/members/{id}/tg-bind-token
	memberIDStr := strconv.FormatInt(m1.ID, 10)
	rOwnerBT := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+memberIDStr+"/tg-bind-token", nil, ownerCookie, "")
	if rOwnerBT.Code != http.StatusCreated {
		t.Fatalf("owner tg-bind-token failed: %d body=%s", rOwnerBT.Code, rOwnerBT.Body.String())
	}
	// Member bearer must NOT call owner endpoint
	rForbidden := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+memberIDStr+"/tg-bind-token", nil, nil, tok1)
	if rForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member calling owner tg-bind-token, got %d", rForbidden.Code)
	}

	// 8. Tenant isolation: carpool 1 owner cannot issue bind token for carpool 2 member
	cp2, _, err := store.CreateCarpool("二号车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool cp2: %v", err)
	}
	m2, _, err := store.CreateMember(cp2.ID, "bob@example.com", "Bob", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m2: %v", err)
	}
	rCross := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+strconv.FormatInt(m2.ID, 10)+"/tg-bind-token", nil, ownerCookie, "")
	if rCross.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-carpool owner tg-bind-token, got %d body=%s", rCross.Code, rCross.Body.String())
	}

	// 9. getMe failure fallback: still returns bind_token & manual_command with empty bot_username & deep_link
	failTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "telegram unavailable", http.StatusBadGateway)
	}))
	defer failTG.Close()
	eng := guard.New(store, guard.DefaultLocation(), nil)
	n := notify.New(store, eng, guard.DefaultLocation())
	n.SetAPIBase(failTG.URL)
	srvWithFailTG := NewWithOptions(store, Options{Engine: eng, Notifier: n})
	_, _ = store.UpdateTelegramConfig(cp.ID, storage.TelegramConfig{
		Enabled:  true,
		BotToken: "123:FAILTOK",
	})
	rFallback := doJSONReq(srvWithFailTG, http.MethodPost, "/api/member/telegram/bind-token", nil, nil, tok1)
	if rFallback.Code != http.StatusCreated {
		t.Fatalf("bind-token getMe fallback expected 201, got %d body=%s", rFallback.Code, rFallback.Body.String())
	}
	var fb struct {
		BindToken     string `json:"bind_token"`
		BotUsername   string `json:"bot_username"`
		DeepLink      string `json:"deep_link"`
		ManualCommand string `json:"manual_command"`
	}
	if err := json.Unmarshal(rFallback.Body.Bytes(), &fb); err != nil {
		t.Fatalf("decode fallback bind-token: %v", err)
	}
	if !strings.HasPrefix(fb.BindToken, "TGB_") || fb.ManualCommand != "/bind "+fb.BindToken || fb.BotUsername != "" || fb.DeepLink != "" {
		t.Fatalf("unexpected getMe fallback response: %+v", fb)
	}
}

func TestAdminUpdateMemberTGPrefsAndListFields(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("owner-member-tg-prefs")
	if err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	cp1 := boot.DefaultCarpool
	m1, tok1, err := store.CreateMember(cp1.ID, "alice@example.com", "Alice", "", "1630085924", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m1: %v", err)
	}
	cp2, _, err := store.CreateCarpool("二号车队", 0)
	if err != nil {
		t.Fatalf("CreateCarpool cp2: %v", err)
	}
	m2, _, err := store.CreateMember(cp2.ID, "bob@example.com", "Bob", "", "99887766", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember m2: %v", err)
	}

	srv := New(store)
	pathM1 := "/api/admin/carpools/" + strconv.FormatInt(cp1.ID, 10) + "/members/" + strconv.FormatInt(m1.ID, 10) + "/telegram/prefs"

	// 1. 未认证 -> 401
	if r := doJSONReq(srv, http.MethodPut, pathM1, map[string]any{"notify_alerts": false}, nil, ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", r.Code)
	}

	// 2. 普通成员 Bearer -> 403
	if r := doJSONReq(srv, http.MethodPut, pathM1, map[string]any{"notify_alerts": false}, nil, tok1); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member bearer, got %d", r.Code)
	}

	// 3. 站长登录
	rLogin := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "owner-member-tg-prefs"}, nil, "")
	if rLogin.Code != http.StatusOK {
		t.Fatalf("owner login failed: %d", rLogin.Code)
	}
	var ownerCookie *http.Cookie
	for _, c := range rLogin.Result().Cookies() {
		if c.Name == sessionCookieName {
			ownerCookie = c
		}
	}
	if ownerCookie == nil {
		t.Fatalf("expected owner session cookie")
	}

	// 4. 跨站 Origin -> 403
	crossReq := httptest.NewRequest(http.MethodPut, "http://quota.local"+pathM1, strings.NewReader(`{"notify_alerts":false}`))
	crossReq.Header.Set("Content-Type", "application/json")
	crossReq.Header.Set("Origin", "https://evil.example")
	crossReq.Header.Set("X-Requested-With", "agy-quota")
	crossReq.AddCookie(ownerCookie)
	crossRec := httptest.NewRecorder()
	srv.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 cross-origin, got %d", crossRec.Code)
	}

	// 5. 跨车队隔离：active=cp1 时修改 cp2 路径 -> 409；使用 cp1 路径修改 m2 -> 404
	pathCp2M2 := "/api/admin/carpools/" + strconv.FormatInt(cp2.ID, 10) + "/members/" + strconv.FormatInt(m2.ID, 10) + "/telegram/prefs"
	if r := doJSONReq(srv, http.MethodPut, pathCp2M2, map[string]any{"notify_alerts": false}, ownerCookie, ""); r.Code != http.StatusConflict {
		t.Fatalf("expected 409 mismatched active carpool, got %d body=%s", r.Code, r.Body.String())
	}
	pathCp1M2 := "/api/admin/carpools/" + strconv.FormatInt(cp1.ID, 10) + "/members/" + strconv.FormatInt(m2.ID, 10) + "/telegram/prefs"
	if r := doJSONReq(srv, http.MethodPut, pathCp1M2, map[string]any{"notify_alerts": false}, ownerCookie, ""); r.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-carpool member, got %d body=%s", r.Code, r.Body.String())
	}

	// 6. 非法静音时长 -> 400
	if r := doJSONReq(srv, http.MethodPut, pathM1, map[string]any{"mute_duration": "99h"}, ownerCookie, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid mute_duration, got %d", r.Code)
	}

	// 7. 站长更新成员个人推送偏好与静音 -> 200 并持久化
	rUpdate := doJSONReq(srv, http.MethodPut, pathM1, map[string]any{
		"notify_alerts":   false,
		"notify_digest":   false,
		"notify_pool_low": false,
		"mute_duration":   "2h",
	}, ownerCookie, "")
	if rUpdate.Code != http.StatusOK {
		t.Fatalf("expected 200 update member tg prefs, got %d body=%s", rUpdate.Code, rUpdate.Body.String())
	}
	var updResp struct {
		OK           bool           `json:"ok"`
		Bound        bool           `json:"bound"`
		TGUserIDMask string         `json:"tg_user_id_mask"`
		Member       storage.Member `json:"member"`
	}
	if err := json.Unmarshal(rUpdate.Body.Bytes(), &updResp); err != nil {
		t.Fatalf("decode update resp: %v", err)
	}
	if !updResp.OK || !updResp.Bound || updResp.TGUserIDMask != "16***24" {
		t.Fatalf("unexpected update resp meta: %+v", updResp)
	}
	if updResp.Member.TGNotifyAlerts || updResp.Member.TGNotifyDigest || updResp.Member.TGNotifyPoolLow || updResp.Member.TGMutedUntil == "" {
		t.Fatalf("expected all 3 notify flags false and muted_until set, got %+v", updResp.Member)
	}

	// 8. 局部更新（仅打开 notify_digest）保留其他字段与静音状态
	rPartial := doJSONReq(srv, http.MethodPut, pathM1, map[string]any{
		"notify_digest": true,
	}, ownerCookie, "")
	if rPartial.Code != http.StatusOK {
		t.Fatalf("expected 200 partial update, got %d body=%s", rPartial.Code, rPartial.Body.String())
	}

	// 9. 验证 GET /api/admin/members 返回全部 5 个 tg_* 字段且值与持久化一致
	rList := doJSONReq(srv, http.MethodGet, "/api/admin/members", nil, ownerCookie, "")
	if rList.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/members expected 200, got %d", rList.Code)
	}
	var listResp struct {
		Members []storage.Member `json:"members"`
	}
	if err := json.Unmarshal(rList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode admin members: %v", err)
	}
	if len(listResp.Members) != 1 {
		t.Fatalf("expected 1 member in cp1, got %d", len(listResp.Members))
	}
	got := listResp.Members[0]
	if got.TGUserID != "1630085924" || got.TGNotifyAlerts || !got.TGNotifyDigest || got.TGNotifyPoolLow || got.TGMutedUntil == "" {
		t.Fatalf("GET /api/admin/members tg_* mismatch: %+v", got)
	}

	// 10. 解除成员个人静音
	rUnmute := doJSONReq(srv, http.MethodPut, pathM1, map[string]any{"mute_duration": "off"}, ownerCookie, "")
	if rUnmute.Code != http.StatusOK {
		t.Fatalf("expected 200 unmute, got %d body=%s", rUnmute.Code, rUnmute.Body.String())
	}
	mFinal, _ := store.GetMemberByIDInCarpool(cp1.ID, m1.ID)
	if mFinal.TGMutedUntil != "" || mFinal.TGNotifyAlerts || !mFinal.TGNotifyDigest || mFinal.TGNotifyPoolLow {
		t.Fatalf("unexpected final member state after unmute: %+v", mFinal)
	}
}

func TestAdminUsageAdjustmentEndpointsAndDashboard(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("owner-adj-secret")
	if err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	cp := boot.DefaultCarpool
	alice, tokAlice, err := store.CreateMember(cp.ID, "alice@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember alice: %v", err)
	}
	aliceIDStr := strconv.FormatInt(alice.ID, 10)
	srv := New(store)

	// Login as viewer and owner
	rEnter := doJSONReq(srv, http.MethodPost, "/api/carpool/enter", map[string]any{"code": boot.DefaultCarpoolCode}, nil, "")
	if rEnter.Code != http.StatusOK {
		t.Fatalf("viewer enter failed: %d", rEnter.Code)
	}
	viewerCookie := rEnter.Result().Cookies()[0]

	rLogin := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "owner-adj-secret"}, nil, "")
	if rLogin.Code != http.StatusOK {
		t.Fatalf("owner login failed: %d", rLogin.Code)
	}
	ownerCookie := rLogin.Result().Cookies()[0]

	// 1. Auth & CSRF boundaries
	if r := doJSONReq(srv, http.MethodGet, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", nil, nil, ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth GET adjustments, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodGet, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", nil, viewerCookie, ""); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 viewer GET adjustments, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "delta", "window_key": "7d", "amount_usd": 10,
	}, nil, tokAlice); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 bearer POST adjustment, got %d", r.Code)
	}
	reqNoCSRF := httptest.NewRequest(http.MethodPost, "http://quota.local/api/admin/members/"+aliceIDStr+"/usage-adjustments", bytes.NewBufferString(`{"pool":"gemini","mode":"delta","amount_usd":10}`))
	reqNoCSRF.Header.Set("Content-Type", "application/json")
	reqNoCSRF.Header.Set("Origin", "http://quota.local")
	reqNoCSRF.AddCookie(ownerCookie)
	recNoCSRF := httptest.NewRecorder()
	srv.ServeHTTP(recNoCSRF, reqNoCSRF)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 missing CSRF header POST, got %d", recNoCSRF.Code)
	}
	reqDelNoCSRF := httptest.NewRequest(http.MethodDelete, "http://quota.local/api/admin/usage-adjustments/1", nil)
	reqDelNoCSRF.Header.Set("Origin", "http://quota.local")
	reqDelNoCSRF.AddCookie(ownerCookie)
	recDelNoCSRF := httptest.NewRecorder()
	srv.ServeHTTP(recDelNoCSRF, reqDelNoCSRF)
	if recDelNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 missing CSRF header DELETE, got %d", recDelNoCSRF.Code)
	}

	// 2. Ingest initial usage event ($100) for Alice via custom price gemini-adj-100
	now := time.Now().UTC().Truncate(time.Second)
	rPrice := doJSONReq(srv, http.MethodPost, "/api/admin/pricing", map[string]any{
		"model_pattern": "gemini-adj-100", "match_type": "exact", "pool": "gemini",
		"input_price": 0, "cache_read_price": 0, "output_price": 100, "enabled": true,
	}, ownerCookie, "")
	if rPrice.Code != http.StatusOK {
		t.Fatalf("upsert pricing failed: %d body=%s", rPrice.Code, rPrice.Body.String())
	}
	rIng1 := doJSONReq(srv, http.MethodPost, "/api/ingest", map[string]any{
		"usage": []map[string]any{
			{
				"session_hash": "srvadj0000000001", "step_index": 1,
				"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339),
				"model":      "gemini-adj-100", "output_tokens": 1_000_000, // $100
			},
		},
	}, nil, tokAlice)
	if rIng1.Code != http.StatusOK {
		t.Fatalf("ingest1 failed: %d body=%s", rIng1.Code, rIng1.Body.String())
	}

	// 3. Owner GET /api/admin/members/{id}/usage-adjustments
	rGet := doJSONReq(srv, http.MethodGet, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", nil, ownerCookie, "")
	if rGet.Code != http.StatusOK {
		t.Fatalf("GET member adjustments failed: %d body=%s", rGet.Code, rGet.Body.String())
	}
	var getPayload struct {
		CurrentSpent       map[string]map[string]float64 `json:"current_spent"`
		DefaultEffectiveAt map[string]map[string]string  `json:"default_effective_at"`
		Adjustments        []storage.UsageAdjustment     `json:"adjustments"`
	}
	if err := json.Unmarshal(rGet.Body.Bytes(), &getPayload); err != nil {
		t.Fatalf("decode getPayload: %v", err)
	}
	if math.Abs(getPayload.CurrentSpent["gemini"]["7d"]-100) > 0.01 || getPayload.DefaultEffectiveAt["gemini"]["7d"] == "" {
		t.Fatalf("unexpected initial getPayload: %+v", getPayload)
	}

	// 4. POST set_total -> $500 on gemini 7d
	rSet := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "set_total", "window_key": "7d", "target_usd": 500, "note": "补录旧数据",
	}, ownerCookie, "")
	if rSet.Code != http.StatusCreated {
		t.Fatalf("POST set_total failed: %d body=%s", rSet.Code, rSet.Body.String())
	}
	var setResp struct {
		Adjustment       storage.UsageAdjustment `json:"adjustment"`
		PreviousSpentUSD float64                 `json:"previous_spent_usd"`
		NewSpentUSD      float64                 `json:"new_spent_usd"`
	}
	if err := json.Unmarshal(rSet.Body.Bytes(), &setResp); err != nil {
		t.Fatalf("decode setResp: %v", err)
	}
	if math.Abs(setResp.PreviousSpentUSD-100) > 0.01 || math.Abs(setResp.NewSpentUSD-500) > 0.01 || math.Abs(setResp.Adjustment.AmountUSD-400) > 0.01 {
		t.Fatalf("unexpected setResp: %+v", setResp)
	}

	// Check dashboard pool=all, pool=gemini, pool=claude_gpt
	checkDashMember := func(pool string) (total, gem, adj float64) {
		t.Helper()
		r := doJSONReq(srv, http.MethodGet, "/api/dashboard?window=7d&pool="+pool, nil, ownerCookie, "")
		if r.Code != http.StatusOK {
			t.Fatalf("dashboard pool=%s failed: %d body=%s", pool, r.Code, r.Body.String())
		}
		var d DashboardResponse
		if err := json.Unmarshal(r.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode dashboard pool=%s: %v", pool, err)
		}
		if len(d.Members) != 1 {
			t.Fatalf("expected 1 member, got %d", len(d.Members))
		}
		return d.Members[0].CostUSD, d.Members[0].CostUSD, d.Members[0].ManualAdjustmentUSD
	}
	if tot, _, adj := checkDashMember("all"); math.Abs(tot-500) > 0.01 || math.Abs(adj-400) > 0.01 {
		t.Fatalf("pool=all expected tot=500 adj=400, got tot=%.2f adj=%.2f", tot, adj)
	}
	if _, gem, adj := checkDashMember("gemini"); math.Abs(gem-500) > 0.01 || math.Abs(adj-400) > 0.01 {
		t.Fatalf("pool=gemini expected gem=500 adj=400, got gem=%.2f adj=%.2f", gem, adj)
	}
	if _, _, adj := checkDashMember("claude_gpt"); adj != 0 {
		t.Fatalf("pool=claude_gpt expected adj=0, got %.2f", adj)
	}

	// 5. Subsequent real usage (+$25) continues billing on top of $500 -> $525
	rIng2 := doJSONReq(srv, http.MethodPost, "/api/ingest", map[string]any{
		"usage": []map[string]any{
			{
				"session_hash": "srvadj0000000002", "step_index": 1,
				"created_at": now.Add(-1 * time.Minute).Format(time.RFC3339),
				"model":      "gemini-adj-100", "output_tokens": 250_000, // $25
			},
		},
	}, nil, tokAlice)
	if rIng2.Code != http.StatusOK {
		t.Fatalf("ingest2 failed: %d", rIng2.Code)
	}
	if tot, _, adj := checkDashMember("all"); math.Abs(tot-525) > 0.01 || math.Abs(adj-400) > 0.01 {
		t.Fatalf("after continuous billing expected tot=525 adj=400, got tot=%.2f adj=%.2f", tot, adj)
	}

	// 6. Delta mode (+10 and -15) & validation failures
	rDeltaPos := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "delta", "window_key": "7d", "amount_usd": 10,
	}, ownerCookie, "")
	if rDeltaPos.Code != http.StatusCreated {
		t.Fatalf("delta +10 failed: %d body=%s", rDeltaPos.Code, rDeltaPos.Body.String())
	}
	rDeltaNeg := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "delta", "window_key": "7d", "amount_usd": -15,
	}, ownerCookie, "")
	if rDeltaNeg.Code != http.StatusCreated {
		t.Fatalf("delta -15 failed: %d body=%s", rDeltaNeg.Code, rDeltaNeg.Body.String())
	}
	if tot, _, adj := checkDashMember("all"); math.Abs(tot-520) > 0.01 || math.Abs(adj-395) > 0.01 {
		t.Fatalf("after +10/-15 deltas expected tot=520 adj=395, got tot=%.2f adj=%.2f", tot, adj)
	}

	// Validation errors
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "delta", "window_key": "7d", "amount_usd": 0,
	}, ownerCookie, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 zero delta, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "set_total", "window_key": "7d", "target_usd": -5,
	}, ownerCookie, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 negative target, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "set_total", "window_key": "7d", "target_usd": 600,
		"effective_at": now.Add(-15 * 24 * time.Hour).Format(time.RFC3339),
	}, ownerCookie, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 out-of-window effective_at for set_total, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+aliceIDStr+"/usage-adjustments", map[string]any{
		"pool": "all", "mode": "delta", "window_key": "7d", "amount_usd": 10,
	}, ownerCookie, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid pool, got %d", r.Code)
	}

	// 7. Cross-carpool isolation
	cp2, _, err := store.CreateCarpool("二号隔离车队", 4)
	if err != nil {
		t.Fatalf("CreateCarpool cp2: %v", err)
	}
	bob, _, err := store.CreateMember(cp2.ID, "bob@example.com", "Bob", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember bob: %v", err)
	}
	bobAdj, err := store.CreateUsageAdjustment(cp2.ID, bob.ID, "gemini", 50, now, "cp2", now)
	if err != nil {
		t.Fatalf("CreateUsageAdjustment bob: %v", err)
	}
	if r := doJSONReq(srv, http.MethodGet, "/api/admin/members/"+strconv.FormatInt(bob.ID, 10)+"/usage-adjustments", nil, ownerCookie, ""); r.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-carpool GET, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/members/"+strconv.FormatInt(bob.ID, 10)+"/usage-adjustments", map[string]any{
		"pool": "gemini", "mode": "delta", "window_key": "7d", "amount_usd": 10,
	}, ownerCookie, ""); r.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-carpool POST, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodDelete, "/api/admin/usage-adjustments/"+strconv.FormatInt(bobAdj.ID, 10), nil, ownerCookie, ""); r.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-carpool DELETE, got %d", r.Code)
	}

	// 8. List & DELETE original set_total adjustment -> reverts cleanly by $400
	rList := doJSONReq(srv, http.MethodGet, "/api/admin/usage-adjustments?member_id="+aliceIDStr, nil, ownerCookie, "")
	if rList.Code != http.StatusOK {
		t.Fatalf("GET list adjustments failed: %d", rList.Code)
	}
	var listResp struct {
		Adjustments []storage.UsageAdjustment `json:"adjustments"`
	}
	if err := json.Unmarshal(rList.Body.Bytes(), &listResp); err != nil || len(listResp.Adjustments) != 3 {
		t.Fatalf("expected 3 adjustments, got %+v err=%v", listResp, err)
	}
	rDel := doJSONReq(srv, http.MethodDelete, "/api/admin/usage-adjustments/"+strconv.FormatInt(setResp.Adjustment.ID, 10), nil, ownerCookie, "")
	if rDel.Code != http.StatusOK {
		t.Fatalf("DELETE adjustment failed: %d body=%s", rDel.Code, rDel.Body.String())
	}
	if tot, _, adj := checkDashMember("all"); math.Abs(tot-120) > 0.01 || math.Abs(adj-(-5)) > 0.01 {
		t.Fatalf("after DELETE expected tot=120 adj=-5, got tot=%.2f adj=%.2f", tot, adj)
	}
}

func TestOfficialQuotaResetCycleEndpointsAndIngest(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("owner-reset-secret")
	if err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	cp := boot.DefaultCarpool
	alice, tokAlice, err := store.CreateMember(cp.ID, "reset-cycle@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	srv := New(store)

	rEnter := doJSONReq(srv, http.MethodPost, "/api/carpool/enter", map[string]any{"code": boot.DefaultCarpoolCode}, nil, "")
	if rEnter.Code != http.StatusOK {
		t.Fatalf("viewer enter failed: %d", rEnter.Code)
	}
	viewerCookie := rEnter.Result().Cookies()[0]
	rLogin := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "owner-reset-secret"}, nil, "")
	if rLogin.Code != http.StatusOK {
		t.Fatalf("owner login failed: %d", rLogin.Code)
	}
	ownerCookie := rLogin.Result().Cookies()[0]

	// Custom price: 1M output tokens = $100.
	rPrice := doJSONReq(srv, http.MethodPost, "/api/admin/pricing", map[string]any{
		"model_pattern": "gemini-reset-100", "match_type": "exact", "pool": "gemini",
		"input_price": 0, "cache_read_price": 0, "output_price": 100, "enabled": true,
	}, ownerCookie, "")
	if rPrice.Code != http.StatusOK {
		t.Fatalf("upsert pricing failed: %d body=%s", rPrice.Code, rPrice.Body.String())
	}
	now := time.Now().UTC().Truncate(time.Second)
	rIng := doJSONReq(srv, http.MethodPost, "/api/ingest", map[string]any{
		"usage": []map[string]any{
			{"session_hash": "resetcycle000001", "step_index": 1, "created_at": now.Add(-10 * time.Minute).Format(time.RFC3339), "model": "gemini-reset-100", "output_tokens": 1_000_000},
		},
	}, nil, tokAlice)
	if rIng.Code != http.StatusOK {
		t.Fatalf("ingest usage failed: %d body=%s", rIng.Code, rIng.Body.String())
	}

	resetAt := now.Add(5 * 24 * time.Hour)
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-weekly", RemainingFraction: 0.80, ResetTime: resetAt.Format(time.RFC3339), ObservedAt: now.Add(-20 * time.Second).Format(time.RFC3339),
	}, storage.QuotaSourceManual, alice.ID); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	dashPoolWin := func(pool, win string) (spent float64, hasSnap bool, cycleResetAt string) {
		t.Helper()
		r := doJSONReq(srv, http.MethodGet, "/api/dashboard?window="+win+"&pool="+pool, nil, ownerCookie, "")
		if r.Code != http.StatusOK {
			t.Fatalf("dashboard failed: %d body=%s", r.Code, r.Body.String())
		}
		var d DashboardResponse
		if err := json.Unmarshal(r.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		if p, ok := d.Team.Pools[pool]; ok && d.Window == win {
			return p.CostUSD, p.OfficialAvailable, p.CycleResetAt
		}
		return 0, false, ""
	}
	dashPool := func(pool string) (spent float64, hasSnap bool) {
		spent, hasSnap, _ = dashPoolWin(pool, "7d")
		return spent, hasSnap
	}

	if spent, hasSnap := dashPool("gemini"); math.Abs(spent-100) > 0.01 || !hasSnap {
		t.Fatalf("expected initial $100 spend with snapshot, got spent=%.2f hasSnap=%v", spent, hasSnap)
	}

	// 1. Non-owner manual reset_cycle => 403 without writing.
	rViewerManual := doJSONReq(srv, http.MethodPost, "/api/official-quotas/manual", map[string]any{
		"bucket_id": "gemini-weekly", "remaining_pct": 80, "reset_time": resetAt.Format(time.RFC3339), "reset_cycle": true,
	}, viewerCookie, "")
	if rViewerManual.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer reset_cycle, got %d body=%s", rViewerManual.Code, rViewerManual.Body.String())
	}

	// 2. Owner manual reset_cycle => 200 and zeroes both 7d and 30d spend.
	rOwnerManual := doJSONReq(srv, http.MethodPost, "/api/official-quotas/manual", map[string]any{
		"bucket_id": "gemini-weekly", "remaining_pct": 80, "reset_time": resetAt.Format(time.RFC3339), "reset_cycle": true,
	}, ownerCookie, "")
	if rOwnerManual.Code != http.StatusOK {
		t.Fatalf("owner manual reset_cycle failed: %d body=%s", rOwnerManual.Code, rOwnerManual.Body.String())
	}
	if spent, hasSnap := dashPool("gemini"); math.Abs(spent) > 0.01 || !hasSnap {
		t.Fatalf("expected owner reset to zero spend and keep snapshot, got spent=%.2f hasSnap=%v", spent, hasSnap)
	}
	if spent30, hasSnap30, reset30 := dashPoolWin("gemini", "30d"); math.Abs(spent30) > 0.01 || hasSnap30 || reset30 == "" {
		t.Fatalf("expected owner manual reset_cycle to zero 30d spend with cycle_reset_at, got spent=%.2f hasSnap=%v reset=%q", spent30, hasSnap30, reset30)
	}

	// 3. Admin reset-cycle auth + missing snapshot boundaries.
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/pools/gemini/reset-cycle", map[string]any{"window": "7d"}, viewerCookie, ""); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 viewer admin reset-cycle, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodDelete, "/api/admin/pools/gemini/reset-cycle?window=7d", nil, viewerCookie, ""); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 viewer admin clear, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/pools/gemini/reset-cycle", map[string]any{"window": "5h"}, ownerCookie, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 missing snapshot, got %d body=%s", r.Code, r.Body.String())
	}

	// 4. Owner reset (empty body defaults to 7d), then undo restores both 7d and 30d spend.
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/pools/gemini/reset-cycle", nil, ownerCookie, ""); r.Code != http.StatusOK {
		t.Fatalf("owner admin reset-cycle failed: %d body=%s", r.Code, r.Body.String())
	}
	if spent, hasSnap := dashPool("gemini"); math.Abs(spent) > 0.01 || !hasSnap {
		t.Fatalf("expected admin reset to zero spend, got spent=%.2f hasSnap=%v", spent, hasSnap)
	}
	if spent30, _, reset30 := dashPoolWin("gemini", "30d"); math.Abs(spent30) > 0.01 || reset30 == "" {
		t.Fatalf("expected admin 7d reset to zero 30d spend, got spent=%.2f reset=%q", spent30, reset30)
	}
	if r := doJSONReq(srv, http.MethodDelete, "/api/admin/pools/gemini/reset-cycle?window=7d", nil, ownerCookie, ""); r.Code != http.StatusOK {
		t.Fatalf("owner admin clear failed: %d body=%s", r.Code, r.Body.String())
	}
	if spent, _ := dashPool("gemini"); math.Abs(spent-100) > 0.01 {
		t.Fatalf("expected undo to restore $100 spend, got %.2f", spent)
	}
	if spent30, _, reset30 := dashPoolWin("gemini", "30d"); math.Abs(spent30-100) > 0.01 || reset30 != "" {
		t.Fatalf("expected 7d undo to restore 30d spend $100, got spent=%.2f reset=%q", spent30, reset30)
	}

	// 4b. Direct 30d reset & undo endpoints (without requiring official snapshot).
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/pools/gemini/reset-cycle", map[string]any{"window": "30d"}, viewerCookie, ""); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 viewer 30d reset-cycle, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/pools/gemini/reset-cycle", map[string]any{"window": "30d"}, ownerCookie, ""); r.Code != http.StatusOK {
		t.Fatalf("owner direct 30d reset-cycle failed: %d body=%s", r.Code, r.Body.String())
	}
	if spent30, _, reset30 := dashPoolWin("gemini", "30d"); math.Abs(spent30) > 0.01 || reset30 == "" {
		t.Fatalf("expected direct 30d reset to zero 30d spend, got spent=%.2f reset=%q", spent30, reset30)
	}
	if spent7, _ := dashPool("gemini"); math.Abs(spent7-100) > 0.01 {
		t.Fatalf("direct 30d reset must not alter 7d spend, got %.2f", spent7)
	}
	if r := doJSONReq(srv, http.MethodDelete, "/api/admin/pools/gemini/reset-cycle?window=30d", nil, ownerCookie, ""); r.Code != http.StatusOK {
		t.Fatalf("owner direct 30d clear failed: %d body=%s", r.Code, r.Body.String())
	}
	if spent30, _, reset30 := dashPoolWin("gemini", "30d"); math.Abs(spent30-100) > 0.01 || reset30 != "" {
		t.Fatalf("expected direct 30d undo to restore $100 spend, got spent=%.2f reset=%q", spent30, reset30)
	}

	// 5. Mid-cycle CLI refill via /api/ingest triggers auto reset and zeroes both 7d and 30d spend immediately.
	if _, err := store.InsertUsageEvents(cp.ID, alice.ID, []scanner.UsageRecord{
		{SessionHash: "resetclaude00001", StepIndex: 1, CreatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Model: "claude-opus-5-5", OutputTokens: 1_000_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents claude: %v", err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "3p-weekly", RemainingFraction: 0.80, ResetTime: resetAt.Format(time.RFC3339), ObservedAt: now.Add(-20 * time.Second).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, alice.ID); err != nil {
		t.Fatalf("seed 3p snapshot: %v", err)
	}
	rRefill := doJSONReq(srv, http.MethodPost, "/api/ingest", map[string]any{
		"official_quotas": []map[string]any{
			{"bucket_id": "3p-weekly", "remaining_fraction": 0.99, "reset_time": resetAt.Format(time.RFC3339), "observed_at": time.Now().UTC().Format(time.RFC3339)},
		},
	}, nil, tokAlice)
	if rRefill.Code != http.StatusOK {
		t.Fatalf("refill ingest failed: %d body=%s", rRefill.Code, rRefill.Body.String())
	}
	snaps, err := store.ListQuotaSnapshots(cp.ID)
	if err != nil {
		t.Fatalf("ListQuotaSnapshots: %v", err)
	}
	foundAnchor := false
	for _, s := range snaps {
		if s.BucketID == "3p-weekly" && s.ResetReason == storage.QuotaResetReasonOfficialRefill && s.DetectedResetAt != "" {
			foundAnchor = true
		}
	}
	if !foundAnchor {
		t.Fatalf("expected official_refill anchor after mid-cycle CLI refill, got %+v", snaps)
	}
	if spent, hasSnap := dashPool("claude_gpt"); math.Abs(spent) > 0.01 || !hasSnap {
		t.Fatalf("expected ingest refill to zero cycle spend, got spent=%.2f hasSnap=%v", spent, hasSnap)
	}
	if spent30, hasSnap30, reset30 := dashPoolWin("claude_gpt", "30d"); math.Abs(spent30) > 0.01 || hasSnap30 || reset30 == "" {
		t.Fatalf("expected ingest refill on 3p-weekly to zero 30d spend with cycle_reset_at, got spent=%.2f hasSnap=%v reset=%q", spent30, hasSnap30, reset30)
	}
}

func TestPoolCalibratedCapEndpointsPreservationAndSnapshotBeforeReset(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("owner-cal-secret")
	if err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	cp := boot.DefaultCarpool
	alice, _, err := store.CreateMember(cp.ID, "cal@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	srv := New(store)

	rEnter := doJSONReq(srv, http.MethodPost, "/api/carpool/enter", map[string]any{"code": boot.DefaultCarpoolCode}, nil, "")
	viewerCookie := rEnter.Result().Cookies()[0]
	rLogin := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "owner-cal-secret"}, nil, "")
	ownerCookie := rLogin.Result().Cookies()[0]

	// Seed a >=5% cycle so manual reset-cycle snapshots it beforehand.
	if rPrice := doJSONReq(srv, http.MethodPost, "/api/admin/pricing", map[string]any{
		"model_pattern": "gemini-cal-100", "match_type": "exact", "pool": "gemini",
		"input_price": 0, "cache_read_price": 0, "output_price": 100, "enabled": true,
	}, ownerCookie, ""); rPrice.Code != http.StatusOK {
		t.Fatalf("upsert pricing failed: %d body=%s", rPrice.Code, rPrice.Body.String())
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := store.InsertUsageEvents(cp.ID, alice.ID, []scanner.UsageRecord{
		{SessionHash: "calreset00000001", StepIndex: 1, CreatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Model: "gemini-cal-100", OutputTokens: 2_000_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents: %v", err)
	}
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-weekly", RemainingFraction: 0.90, ResetTime: now.Add(5 * 24 * time.Hour).Format(time.RFC3339), ObservedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, alice.ID); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	findPool := func(rows map[string]storage.PoolSetting, pool string) storage.PoolSetting {
		t.Helper()
		for _, row := range rows {
			if row.Pool == pool {
				return row
			}
		}
		t.Fatalf("pool %q not found in %+v", pool, rows)
		return storage.PoolSetting{}
	}
	assertCalibratedZero := func(ps storage.PoolSetting) {
		t.Helper()
		if ps.Cap5hCalibrated != 0 || ps.Cap7dCalibrated != 0 ||
			ps.Cap5hPrevCalibrated != 0 || ps.Cap7dPrevCalibrated != 0 ||
			ps.Cap5hCalibratedCycle != "" || ps.Cap7dCalibratedCycle != "" {
			t.Fatalf("expected pool %s calibrated fields zero/empty, got %+v", ps.Pool, ps)
		}
	}
	assertRefCapsEqual := func(got, want storage.PoolSetting) {
		t.Helper()
		if math.Abs(got.Cap5hUSD-want.Cap5hUSD) > 1e-6 ||
			math.Abs(got.Cap7dUSD-want.Cap7dUSD) > 1e-6 ||
			math.Abs(got.Cap30dUSD-want.Cap30dUSD) > 1e-6 {
			t.Fatalf("expected pool %s reference caps intact (want=%+v got=%+v)", got.Pool, want, got)
		}
	}

	preList, err := store.ListPoolSettings(cp.ID)
	if err != nil || len(preList) != 2 {
		t.Fatalf("expected 2 seeded pool settings rows, got len=%d err=%v rows=%+v", len(preList), err, preList)
	}
	origClaPS := findPool(preList, "claude_gpt")
	assertCalibratedZero(origClaPS)

	// Manual reset snapshots $200 / 0.10 = $2000 before setting the anchor.
	if r := doJSONReq(srv, http.MethodPost, "/api/admin/pools/gemini/reset-cycle", map[string]any{"window": "7d"}, ownerCookie, ""); r.Code != http.StatusOK {
		t.Fatalf("reset-cycle failed: %d body=%s", r.Code, r.Body.String())
	}
	psList, err := store.ListPoolSettings(cp.ID)
	if err != nil || len(psList) != 2 {
		t.Fatalf("expected 2 pool settings rows, got len=%d err=%v rows=%+v", len(psList), err, psList)
	}
	gemPS := findPool(psList, "gemini")
	if math.Abs(gemPS.Cap7dCalibrated-2000) > 0.05 {
		t.Fatalf("expected reset-cycle to snapshot gemini calibrated cap $2000, got %+v", gemPS)
	}
	claPS := findPool(psList, "claude_gpt")
	assertCalibratedZero(claPS)
	assertRefCapsEqual(claPS, origClaPS)

	// PUT /api/admin/pools/gemini preserves learned calibrated cap and leaves claude_gpt untouched.
	if r := doJSONReq(srv, http.MethodPut, "/api/admin/pools/gemini", map[string]any{
		"cap_5h_usd": 700, "cap_7d_usd": 2800, "cap_30d_usd": 11200, "cycle_start_override": "",
	}, ownerCookie, ""); r.Code != http.StatusOK {
		t.Fatalf("PUT pool failed: %d body=%s", r.Code, r.Body.String())
	}
	psList, err = store.ListPoolSettings(cp.ID)
	if err != nil {
		t.Fatalf("ListPoolSettings: %v", err)
	}
	gemPS = findPool(psList, "gemini")
	if math.Abs(gemPS.Cap7dCalibrated-2000) > 0.05 || math.Abs(gemPS.Cap7dUSD-2800) > 0.01 {
		t.Fatalf("expected PUT pool to preserve gemini calibrated cap $2000, got %+v", gemPS)
	}
	claPS = findPool(psList, "claude_gpt")
	assertCalibratedZero(claPS)
	assertRefCapsEqual(claPS, origClaPS)

	// Missing CSRF header returns 403, viewer forbidden, invalid pool 400, owner clears calibrated cap.
	reqNoCSRF := httptest.NewRequest(http.MethodDelete, "http://quota.local/api/admin/pools/gemini/calibrated-cap", nil)
	reqNoCSRF.Header.Set("Origin", "http://quota.local")
	reqNoCSRF.AddCookie(ownerCookie)
	recNoCSRF := httptest.NewRecorder()
	srv.ServeHTTP(recNoCSRF, reqNoCSRF)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing CSRF header on delete calibrated-cap, got %d body=%s", recNoCSRF.Code, recNoCSRF.Body.String())
	}
	if r := doJSONReq(srv, http.MethodDelete, "/api/admin/pools/gemini/calibrated-cap", nil, viewerCookie, ""); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 viewer delete calibrated-cap, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodDelete, "/api/admin/pools/invalid/calibrated-cap", nil, ownerCookie, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid pool delete calibrated-cap, got %d", r.Code)
	}
	if r := doJSONReq(srv, http.MethodDelete, "/api/admin/pools/gemini/calibrated-cap", nil, ownerCookie, ""); r.Code != http.StatusOK {
		t.Fatalf("owner delete calibrated-cap failed: %d body=%s", r.Code, r.Body.String())
	}
	psList, err = store.ListPoolSettings(cp.ID)
	if err != nil {
		t.Fatalf("ListPoolSettings: %v", err)
	}
	gemPS = findPool(psList, "gemini")
	assertCalibratedZero(gemPS)
	claPS = findPool(psList, "claude_gpt")
	assertCalibratedZero(claPS)
	assertRefCapsEqual(claPS, origClaPS)
}

func TestManualOfficialQuotaResetCycleSnapshotsGeminiCap(t *testing.T) {
	store, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatalf("OpenServerStore: %v", err)
	}
	defer store.Close()

	boot, err := store.EnsureBootstrap("owner-manual-cal-secret")
	if err != nil {
		t.Fatalf("EnsureBootstrap: %v", err)
	}
	cp := boot.DefaultCarpool
	alice, _, err := store.CreateMember(cp.ID, "manual-cal@example.com", "Alice", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	srv := New(store)

	rLogin := doJSONReq(srv, http.MethodPost, "/api/owner/login", map[string]any{"owner_key": "owner-manual-cal-secret"}, nil, "")
	if rLogin.Code != http.StatusOK {
		t.Fatalf("owner login failed: %d body=%s", rLogin.Code, rLogin.Body.String())
	}
	ownerCookie := rLogin.Result().Cookies()[0]

	findPool := func(rows map[string]storage.PoolSetting, pool string) storage.PoolSetting {
		t.Helper()
		for _, row := range rows {
			if row.Pool == pool {
				return row
			}
		}
		t.Fatalf("pool %q not found in %+v", pool, rows)
		return storage.PoolSetting{}
	}
	assertCalibratedZero := func(ps storage.PoolSetting) {
		t.Helper()
		if ps.Cap5hCalibrated != 0 || ps.Cap7dCalibrated != 0 ||
			ps.Cap5hPrevCalibrated != 0 || ps.Cap7dPrevCalibrated != 0 ||
			ps.Cap5hCalibratedCycle != "" || ps.Cap7dCalibratedCycle != "" {
			t.Fatalf("expected pool %s calibrated fields zero/empty, got %+v", ps.Pool, ps)
		}
	}

	if rPrice := doJSONReq(srv, http.MethodPost, "/api/admin/pricing", map[string]any{
		"model_pattern": "gemini-manual-100", "match_type": "exact", "pool": "gemini",
		"input_price": 0, "cache_read_price": 0, "output_price": 100, "enabled": true,
	}, ownerCookie, ""); rPrice.Code != http.StatusOK {
		t.Fatalf("upsert gemini pricing failed: %d body=%s", rPrice.Code, rPrice.Body.String())
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := store.InsertUsageEvents(cp.ID, alice.ID, []scanner.UsageRecord{
		{SessionHash: "manualgem0000001", StepIndex: 1, CreatedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Model: "gemini-manual-100", OutputTokens: 2_000_000},
	}, now); err != nil {
		t.Fatalf("InsertUsageEvents gemini: %v", err)
	}
	resetTime := now.Add(5 * 24 * time.Hour).Format(time.RFC3339)
	if err := store.UpsertQuotaSnapshotContext(context.Background(), cp.ID, scanner.OfficialQuotaRecord{
		BucketID: "gemini-weekly", RemainingFraction: 0.90, ResetTime: resetTime, ObservedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
	}, storage.QuotaSourceCLI, alice.ID); err != nil {
		t.Fatalf("seed gemini-weekly snapshot: %v", err)
	}

	preList, err := store.ListPoolSettings(cp.ID)
	if err != nil || len(preList) != 2 {
		t.Fatalf("expected 2 pool settings rows before manual reset_cycle, got len=%d err=%v rows=%+v", len(preList), err, preList)
	}
	assertCalibratedZero(findPool(preList, "gemini"))
	assertCalibratedZero(findPool(preList, "claude_gpt"))

	// Manual official quota with remaining_pct=100 and reset_cycle=true must synchronously snapshot $200 / 0.10 = $2000 first.
	if rManual := doJSONReq(srv, http.MethodPost, "/api/official-quotas/manual", map[string]any{
		"bucket_id": "gemini-weekly", "remaining_pct": 100, "reset_time": resetTime, "reset_cycle": true,
	}, ownerCookie, ""); rManual.Code != http.StatusOK {
		t.Fatalf("manual reset_cycle failed: %d body=%s", rManual.Code, rManual.Body.String())
	}
	postList, err := store.ListPoolSettings(cp.ID)
	if err != nil || len(postList) != 2 {
		t.Fatalf("expected 2 pool settings rows after manual reset_cycle, got len=%d err=%v rows=%+v", len(postList), err, postList)
	}
	gemPS := findPool(postList, "gemini")
	if math.Abs(gemPS.Cap7dCalibrated-2000.0) > 0.05 {
		t.Fatalf("expected manual reset_cycle to snapshot gemini calibrated cap $2000, got %+v", gemPS)
	}
	assertCalibratedZero(findPool(postList, "claude_gpt"))
}
func TestOwnerRulesQuotasDevicesAndIsolation(t *testing.T) {
	st, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	boot, err := st.EnsureBootstrap("owner-rules")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st)
	cp := boot.DefaultCarpool
	login := doJSONReq(srv, "POST", "/api/owner/login", map[string]string{"owner_key": "owner-rules"}, nil, "")
	if login.Code != 200 {
		t.Fatal(login.Code)
	}
	cookie := login.Result().Cookies()[0]
	call := func(method, path string, payload any, status int) []byte {
		t.Helper()
		r := doJSONReq(srv, method, path, payload, cookie, "")
		if r.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, r.Code, r.Body.String())
		}
		return r.Body.Bytes()
	}
	call("PUT", "/api/admin/settings", map[string]any{"plan_name": "家庭套餐"}, 200)
	var join struct {
		Member storage.Member `json:"member"`
		Token  string         `json:"device_token"`
	}
	body := map[string]string{"email": "member@example.com", "name": "一号", "code": boot.DefaultCarpoolCode, "agent_version": "2.1", "agent_os": "win32/x64", "device_id": "abcd1234", "client_type": "orca", "label": "主机"}
	if err := json.Unmarshal(call("POST", "/api/agent/join", body, 201), &join); err != nil {
		t.Fatal(err)
	}
	path := "/api/admin/members/" + strconv.FormatInt(join.Member.ID, 10)
	var list struct {
		Devices []storage.MemberToken `json:"devices"`
	}
	if err := json.Unmarshal(call("GET", path+"/devices", nil, 200), &list); err != nil || len(list.Devices) != 1 {
		t.Fatal(err, list)
	}
	d := list.Devices[0]
	if d.ClientType != "orca" || d.AgentOS != "windows/amd64" || d.AgentVersion != "2.1" || d.DeviceID != "abcd1234" || d.Label != "主机" {
		t.Fatal(d)
	}
	body["device_id"] = "abcd4567"
	call("POST", "/api/carpool/join", body, 200)
	call("PUT", path, map[string]any{"note": "备注", "tg_user_id": "913247", "share_weight": 3}, 200)
	if _, _, err := st.CreateMember(cp.ID, "other@example.com", "二号", "", "", storage.RoleMember, 1, -1, -1); err != nil {
		t.Fatal(err)
	}
	check := func(want float64) {
		t.Helper()
		var dash DashboardResponse
		if err := json.Unmarshal(call("GET", "/api/dashboard?pool=gemini&window=7d", nil, 200), &dash); err != nil {
			t.Fatal(err)
		}
		if len(dash.Members) != 2 || dash.PlanName != "家庭套餐" {
			t.Fatal(dash.PlanName, len(dash.Members))
		}
		m := dash.Members[0]
		if m.QuotaCapUSD != want || m.Note != "备注" || m.TGUserID != "913247" || !m.TGBound || m.CostUSD != 0 {
			t.Fatalf("个人额度或资料异常: %+v", m)
		}
	}
	check(1800)
	call("PUT", path, map[string]any{"share_gemini_pct": 35}, 200)
	check(840)
	quota := map[string]any{"overrides": []map[string]any{{"pool": "gemini", "window_key": "7d", "quota_pct": 10}}}
	call("PUT", path+"/quotas", quota, 200)
	call("GET", path+"/quotas", nil, 200)
	now := time.Now().UTC()
	if _, err := st.CreateUsageAdjustment(cp.ID, join.Member.ID, "gemini", -100, now.Add(-time.Minute), "调减", now); err != nil {
		t.Fatal(err)
	}
	check(240)
	r := doJSONReq(srv, "GET", "/api/dashboard", nil, nil, join.Token)
	if r.Code != 200 || strings.Contains(r.Body.String(), "913247") {
		t.Fatal("成员看板泄露 Telegram ID 或不可访问")
	}
	call("GET", "/api/member/telegram", nil, 401)
	var rules struct {
		Rules []storage.LimitRule `json:"rules"`
	}
	if err := json.Unmarshal(call("GET", "/api/admin/rules", nil, 200), &rules); err != nil || len(rules.Rules) != 2 {
		t.Fatal(rules, err)
	}
	rule := rules.Rules[0]
	rule.Name = "测试规则"
	rule.MemberID = join.Member.ID
	var created struct {
		Rule storage.LimitRule `json:"rule"`
	}
	if err := json.Unmarshal(call("POST", "/api/admin/rules", rule, 201), &created); err != nil {
		t.Fatal(err)
	}
	rp := "/api/admin/rules/" + strconv.FormatInt(created.Rule.ID, 10)
	rule.Name = "修改规则"
	call("PUT", rp, rule, 200)
	call("DELETE", rp, nil, 200)
	other, _, err := st.CreateCarpool("其他车队", 0)
	if err != nil {
		t.Fatal(err)
	}
	foreign, _, err := st.CreateMember(other.ID, "third@example.com", "三号", "", "", storage.RoleMember, 1, -1, -1)
	if err != nil {
		t.Fatal(err)
	}
	fp := "/api/admin/members/" + strconv.FormatInt(foreign.ID, 10)
	call("PUT", fp+"/quotas", quota, 404)
	call("GET", fp+"/devices", nil, 404)
	dev := "/devices/" + strconv.FormatInt(d.ID, 10)
	call("DELETE", fp+dev, nil, 404)
	call("DELETE", path+dev, nil, 200)
	if r := doJSONReq(srv, "GET", "/api/agent/config", nil, nil, join.Token); r.Code != 401 {
		t.Fatal("已删除的凭据仍然有效")
	}
}
func TestOriginSchemeAndOptionalLoginHeaders(t *testing.T) {
	st, err := storage.OpenServerStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	boot, err := st.EnsureBootstrap("owner-origin")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st)
	for path, body := range map[string]string{"/api/owner/login": `{"owner_key":"owner-origin"}`, "/api/carpool/enter": `{"code":"` + boot.DefaultCarpoolCode + `"}`} {
		for _, header := range []string{"", "Origin", "Referer"} {
			r := httptest.NewRequest("POST", "http://quota.local"+path, strings.NewReader(body))
			want := 200
			if header != "" {
				r.Header.Set(header, "https://quota.local")
				want = 403
			}
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatal(path, header, w.Code)
			}
		}
	}
}

func TestTelegramErrorRedaction(t *testing.T) {
	msg := sanitizeErrorMsg(errors.New("/bot[REDACTED]/getMe /bot123456:TEST_SECRET/sendMessage"))
	if strings.Contains(msg, "TEST_SECRET") || strings.Count(msg, "[REDACTED]") != 2 {
		t.Fatal("错误消息未正确脱敏")
	}
}
