package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/agy-quota/agy-quota/internal/storage"
)

type carpoolCodeRequest struct {
	Code string `json:"code"`
}

type carpoolJoinRequest struct {
	Code   string `json:"code"`
	Name   string `json:"name"`
	Client string `json:"client"` // "web" 或 "agent"
}

type ownerLoginRequest struct {
	OwnerKey  string `json:"owner_key"`
	CarpoolID int64  `json:"carpool_id"`
}

func (s *Server) handleCarpoolPeek(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	now := s.nowFunc()
	if ok, retry := s.limiter.Check(ip, now); !ok {
		writeRateLimited(w, retry)
		return
	}

	var req carpoolCodeRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	norm := storage.NormalizeCarpoolCode(req.Code)
	if norm == "" {
		writeError(w, http.StatusBadRequest, "请输入拼车码")
		return
	}

	cp, err := s.store.GetCarpoolByCode(norm)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "拼车码校验异常")
		return
	}
	if cp == nil {
		if blocked, retry := s.limiter.RecordFailure(ip, now); blocked {
			writeRateLimited(w, retry)
			return
		}
		writeError(w, http.StatusUnauthorized, "拼车码无效，请核对后重试")
		return
	}
	s.limiter.Clear(ip)

	seats, err := s.store.ListPublicSeatsByCarpool(cp.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取座位状态失败")
		return
	}

	// 严格返回最小公开上车信息（绝不泄露邮箱、用量或 Token）
	writeJSON(w, http.StatusOK, map[string]any{
		"carpool": map[string]any{
			"name":            cp.Name,
			"code_hint":       cp.CodeHint,
			"max_seats":       cp.MaxSeats,
			"used_seats":      cp.UsedSeats,
			"remaining_seats": cp.RemainingSeats,
			"seats_remaining": cp.RemainingSeats,
			"locked":          cp.Locked,
			"is_full":         false,
			"can_join":        !cp.Locked,
			"seats":           seats,
		},
	})
}

func (s *Server) handleCarpoolJoin(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	now := s.nowFunc()
	if ok, retry := s.limiter.Check(ip, now); !ok {
		writeRateLimited(w, retry)
		return
	}

	var req carpoolJoinRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	norm := storage.NormalizeCarpoolCode(req.Code)
	if norm == "" {
		writeError(w, http.StatusBadRequest, "请输入拼车码")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "请输入你的昵称")
		return
	}

	cp, err := s.store.GetCarpoolByCode(norm)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "拼车码校验异常")
		return
	}
	if cp == nil {
		if blocked, retry := s.limiter.RecordFailure(ip, now); blocked {
			writeRateLimited(w, retry)
			return
		}
		writeError(w, http.StatusUnauthorized, "拼车码无效，请核对后重试")
		return
	}

	member, deviceToken, err := s.store.JoinCarpool(cp.ID, name)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrNicknameTaken):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, storage.ErrCarpoolLockedOrFull):
			writeError(w, http.StatusForbidden, err.Error())
		default:
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	s.limiter.Clear(ip)

	// 若来自 Web 浏览器端上车，同时签发 HttpOnly Session Cookie（SameSite=Strict）。
	if strings.EqualFold(strings.TrimSpace(req.Client), "web") {
		sessToken, exp, sessErr := s.store.CreateSession(storage.SessionTypeMember, cp.ID, member.ID, sessionTTL)
		if sessErr != nil {
			writeError(w, http.StatusInternalServerError, "签发登录会话失败")
			return
		}
		s.setSessionCookie(w, r, sessToken, exp)
	}

	updatedCP, _ := s.store.GetCarpoolByID(cp.ID)
	if updatedCP == nil {
		updatedCP = cp
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"carpool": map[string]any{
			"id":                        updatedCP.ID,
			"name":                      updatedCP.Name,
			"code_hint":                 updatedCP.CodeHint,
			"max_seats":                 updatedCP.MaxSeats,
			"used_seats":                updatedCP.UsedSeats,
			"remaining_seats":           updatedCP.RemainingSeats,
			"bound_accounts_configured": updatedCP.BoundAccountsConfigured,
		},
		"member":       member,
		"device_token": deviceToken,
		"is_captain":   member.Role == storage.RoleCaptain,
	})
}

func (s *Server) handleCarpoolEnter(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	now := s.nowFunc()
	if ok, retry := s.limiter.Check(ip, now); !ok {
		writeRateLimited(w, retry)
		return
	}

	var req carpoolCodeRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	norm := storage.NormalizeCarpoolCode(req.Code)
	if norm == "" {
		writeError(w, http.StatusBadRequest, "请输入拼车码")
		return
	}

	cp, err := s.store.GetCarpoolByCode(norm)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "拼车码校验异常")
		return
	}
	if cp == nil {
		if blocked, retry := s.limiter.RecordFailure(ip, now); blocked {
			writeRateLimited(w, retry)
			return
		}
		writeError(w, http.StatusUnauthorized, "拼车码无效，请核对后重试")
		return
	}
	s.limiter.Clear(ip)

	sessToken, exp, err := s.store.CreateSession(storage.SessionTypeViewer, cp.ID, 0, sessionTTL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "签发只读会话失败")
		return
	}
	s.setSessionCookie(w, r, sessToken, exp)

	writeJSON(w, http.StatusOK, map[string]any{
		"role":    storage.SessionTypeViewer,
		"carpool": sanitizeCarpoolForRole(cp, false),
	})
}

func (s *Server) handleOwnerLogin(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	now := s.nowFunc()
	if ok, retry := s.limiter.Check(ip, now); !ok {
		writeRateLimited(w, retry)
		return
	}

	var req ownerLoginRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	key := strings.TrimSpace(req.OwnerKey)
	if key == "" {
		writeError(w, http.StatusBadRequest, "请输入站长口令")
		return
	}

	valid, err := s.store.VerifyOwnerKey(key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "站长口令校验异常")
		return
	}
	if !valid {
		if blocked, retry := s.limiter.RecordFailure(ip, now); blocked {
			writeRateLimited(w, retry)
			return
		}
		writeError(w, http.StatusUnauthorized, "站长口令无效")
		return
	}
	s.limiter.Clear(ip)

	carpools, err := s.store.ListCarpools()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "加载车队列表失败")
		return
	}
	var activeCP *storage.Carpool
	if req.CarpoolID > 0 {
		for i := range carpools {
			if carpools[i].ID == req.CarpoolID {
				activeCP = &carpools[i]
				break
			}
		}
	}
	if activeCP == nil && len(carpools) > 0 {
		activeCP = &carpools[0]
	}
	var activeID int64
	if activeCP != nil {
		activeID = activeCP.ID
	}

	sessToken, exp, err := s.store.CreateSession(storage.SessionTypeOwner, activeID, 0, sessionTTL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "签发站长会话失败")
		return
	}
	s.setSessionCookie(w, r, sessToken, exp)

	writeJSON(w, http.StatusOK, map[string]any{
		"role":     storage.SessionTypeOwner,
		"is_owner": true,
		"carpool":  activeCP,
		"carpools": carpools,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		if !verifyCSRF(r) {
			writeError(w, http.StatusForbidden, "跨站请求校验失败")
			return
		}
		_ = s.store.DeleteSession(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.isHTTPS(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	auth, err := s.authenticateRequest(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "认证校验异常")
		return
	}
	if auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
		})
		return
	}
	resp := map[string]any{
		"authenticated":      true,
		"role":               auth.Role,
		"is_owner":           auth.IsOwner,
		"is_captain":         auth.IsCaptain,
		"can_manage_carpool": auth.CanManageCarpool,
		"member":             auth.Member,
		"carpool":            sanitizeCarpoolForRole(auth.Carpool, auth.CanManageCarpool),
	}
	if auth.IsOwner {
		if carpools, listErr := s.store.ListCarpools(); listErr == nil {
			resp["carpools"] = carpools
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func sanitizeCarpoolForRole(cp *storage.Carpool, canManage bool) *storage.Carpool {
	if cp == nil {
		return nil
	}
	cpCopy := *cp
	if !canManage {
		// 非车主/站长不返回明文 bound_accounts（看板另行展示脱敏掩码）。
		cpCopy.BoundAccounts = nil
		cpCopy.BoundAccountsRaw = ""
	}
	return &cpCopy
}
