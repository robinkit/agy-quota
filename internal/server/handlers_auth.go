package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type carpoolCodeRequest struct {
	Code string `json:"code"`
}

type carpoolJoinRequest struct {
	ClientType   string `json:"client_type"`
	AgentOS      string `json:"agent_os"`
	AgentVersion string `json:"agent_version"`
	Label        string `json:"label"`
	Code         string `json:"code"`
	Email        string `json:"email"`
	Name         string `json:"name"`                // 可选显示昵称备注；兼容旧客户端仅传 name
	Client       string `json:"client"`              // "web" 或 "agent"
	DeviceID     string `json:"device_id,omitempty"` // 匿名 16 位机器指纹（SHA-256 前 16 位）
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
	rawEmail := strings.TrimSpace(req.Email)
	nickname := strings.TrimSpace(req.Name)
	// 向下兼容：若旧版客户端仅传了 name 未传 email，且 name 本身是合法邮箱则自动识别为邮箱；否则提示升级并填写邮箱。
	if rawEmail == "" {
		if scanner.IsValidEmail(nickname) {
			rawEmail = nickname
			nickname = ""
		} else {
			writeError(w, http.StatusBadRequest, "请填写你的成员邮箱（如使用旧版客户端，请升级至 v0.4.0 并在客户端填写邮箱）")
			return
		}
	}
	email := scanner.NormalizeEmail(rawEmail)
	if !scanner.IsValidEmail(email) {
		writeError(w, http.StatusBadRequest, storage.ErrInvalidEmail.Error())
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

	clientLabel := strings.ToLower(strings.TrimSpace(req.Client))
	label := req.Label
	if label == "" {
		label = clientLabel
	}
	ct := req.ClientType
	if ct == "" {
		ct = clientLabel
	}
	ct = storage.NormalizeClientType(ct)
	member, deviceToken, created, err := s.store.JoinWithDevice(cp.ID, email, nickname, label, req.DeviceID, ct, req.AgentOS, req.AgentVersion)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrEmailTaken), errors.Is(err, storage.ErrNicknameTaken):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, storage.ErrCarpoolLockedOrFull), errors.Is(err, storage.ErrMemberDisabled):
			writeError(w, http.StatusForbidden, err.Error())
		default:
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	s.limiter.Clear(ip)

	// 若来自 Web 浏览器端上车/认领座位，同时签发当前成员身份的 HttpOnly Session Cookie（SameSite=Strict）。
	if created {
		go s.engine.NotifyMemberJoined(cp.ID, *member, ct)
	} else {
		go s.engine.NotifyMemberDeviceBound(cp.ID, *member, ct)
	}
	if strings.EqualFold(clientLabel, "web") {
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

	statusCode := http.StatusCreated
	if !created {
		statusCode = http.StatusOK
	}

	writeJSON(w, statusCode, map[string]any{
		"carpool": map[string]any{
			"id":                   updatedCP.ID,
			"name":                 updatedCP.Name,
			"code_hint":            updatedCP.CodeHint,
			"max_seats":            updatedCP.MaxSeats,
			"used_seats":           updatedCP.UsedSeats,
			"remaining_seats":      updatedCP.RemainingSeats,
			"strict_account_match": updatedCP.StrictAccountMatch,
		},
		"member":       publicMember(member),
		"device_token": deviceToken,
		"token":        deviceToken,
		"is_captain":   member.Role == storage.RoleCaptain,
		"reclaimed":    !created,
	})
}

// handleCarpoolBindSelf 允许已通过拼车码进入车队主页（viewer 或已登录成员）的浏览器，
// 直接在主页顶部输入自己的家庭组 Google 邮箱（+ 可选昵称备注）绑定或认领成员身份，无需再次输入拼车码。
func (s *Server) handleCarpoolBindSelf(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	if auth.IsOwner {
		writeError(w, http.StatusBadRequest, "站长会话无需绑定个人成员邮箱")
		return
	}
	var req struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	email := scanner.NormalizeEmail(req.Email)
	if !scanner.IsValidEmail(email) {
		writeError(w, http.StatusBadRequest, storage.ErrInvalidEmail.Error())
		return
	}

	member, _, created, err := s.store.JoinCarpoolByEmail(auth.CarpoolID, email, strings.TrimSpace(req.Name), "web")
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrEmailTaken), errors.Is(err, storage.ErrNicknameTaken):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, storage.ErrCarpoolLockedOrFull), errors.Is(err, storage.ErrMemberDisabled):
			writeError(w, http.StatusForbidden, err.Error())
		default:
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}

	// 升级当前浏览器会话为成员身份（HttpOnly + SameSite=Strict）并清理旧会话。
	sessToken, exp, sessErr := s.store.CreateSession(storage.SessionTypeMember, auth.CarpoolID, member.ID, sessionTTL)
	if sessErr != nil {
		writeError(w, http.StatusInternalServerError, "签发登录会话失败")
		return
	}
	if auth.SessionToken != "" {
		_ = s.store.DeleteSession(auth.SessionToken)
	}
	s.setSessionCookie(w, r, sessToken, exp)

	updatedCP, _ := s.store.GetCarpoolByID(auth.CarpoolID)
	statusCode := http.StatusCreated
	if !created {
		statusCode = http.StatusOK
	}
	writeJSON(w, statusCode, map[string]any{
		"ok":         true,
		"carpool":    updatedCP,
		"member":     publicMember(member),
		"is_captain": member.Role == storage.RoleCaptain,
		"reclaimed":  !created,
	})
}

// handleSelectIdentity 允许通过拼车码进入车队主页的浏览器，在顶栏下拉点选或清除自己的成员身份。
// 严格校验目标 member_id 归属当前会话的 carpool_id，严防跨车队 IDOR 越权，且受 CSRF 与速率限制保护。
func (s *Server) handleSelectIdentity(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	ip := s.clientIP(r)
	now := s.nowFunc()
	if ok, retry := s.limiter.Check(ip, now); !ok {
		writeRateLimited(w, retry)
		return
	}
	if auth.IsOwner {
		writeError(w, http.StatusBadRequest, "站长会话无需选择成员身份")
		return
	}
	if !auth.ViaCookie || auth.SessionToken == "" {
		writeError(w, http.StatusBadRequest, "仅网页浏览器会话支持切换展示身份")
		return
	}

	var req struct {
		MemberID int64 `json:"member_id"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if req.MemberID < 0 {
		writeError(w, http.StatusBadRequest, "成员 ID 无效")
		return
	}

	if req.MemberID == 0 {
		if err := s.store.UpdateSessionIdentity(auth.SessionToken, auth.CarpoolID, 0); err != nil {
			writeError(w, http.StatusInternalServerError, "清空当前身份失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"role":   storage.SessionTypeViewer,
			"member": nil,
		})
		return
	}

	member, err := s.store.GetMemberByIDInCarpool(auth.CarpoolID, req.MemberID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询成员失败")
		return
	}
	if member == nil {
		if blocked, retry := s.limiter.RecordFailure(ip, now); blocked {
			writeRateLimited(w, retry)
			return
		}
		writeError(w, http.StatusForbidden, "目标成员不存在或不属于当前车队")
		return
	}
	if !member.Enabled {
		writeError(w, http.StatusForbidden, "该成员已被禁用，无法选择")
		return
	}

	if err := s.store.UpdateSessionIdentity(auth.SessionToken, auth.CarpoolID, member.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "保存当前身份失败")
		return
	}
	s.limiter.Clear(ip)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"role":   member.Role,
		"member": publicMember(member),
	})
}

func (s *Server) handleMemberUpdateProfile(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	if auth.Member == nil {
		writeError(w, http.StatusBadRequest, "当前会话未绑定成员身份")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	updated, err := s.store.UpdateMemberNickname(auth.CarpoolID, auth.Member.ID, req.Name)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "成员不存在")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"member": publicMember(updated),
	})
}

func (s *Server) handleCarpoolEnter(w http.ResponseWriter, r *http.Request) {
	if (len(r.Header.Values("Origin"))+len(r.Header.Values("Referer")) > 0) && !s.verifySameOrigin(r) {
		writeError(w, http.StatusForbidden, "请求来源不匹配")
		return
	}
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
	if (len(r.Header.Values("Origin"))+len(r.Header.Values("Referer")) > 0) && !s.verifySameOrigin(r) {
		writeError(w, http.StatusForbidden, "请求来源不匹配")
		return
	}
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
		if !s.verifyCSRF(r) {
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
		SameSite: http.SameSiteLaxMode,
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
		"member":             publicMember(auth.Member),
		"carpool":            sanitizeCarpoolForRole(auth.Carpool, auth.CanManageCarpool),
	}
	if members, listErr := s.store.ListMembersByCarpool(auth.CarpoolID); listErr == nil {
		options := make([]map[string]any, 0, len(members))
		for _, m := range members {
			if !m.Enabled {
				continue
			}
			options = append(options, map[string]any{
				"id":    m.ID,
				"name":  m.Name,
				"email": m.Email,
				"role":  m.Role,
			})
		}
		resp["carpool_members"] = options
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
	_ = canManage
	return &cpCopy
}

func publicMember(m *storage.Member) *storage.Member {
	if m == nil {
		return nil
	}
	out := *m
	out.TGUserID = ""
	return &out
}
