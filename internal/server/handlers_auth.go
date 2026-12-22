package server

import (
	"net/http"
	"strings"
)

type loginRequest struct {
	Token string `json:"token"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	now := s.nowFunc()
	if !s.limiter.Allow(ip, now) {
		writeError(w, http.StatusTooManyRequests, "登录尝试过于频繁，请 5 分钟后再试")
		return
	}

	var req loginRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式无效")
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		writeError(w, http.StatusBadRequest, "请输入专属 Token")
		return
	}

	member, err := s.store.GetMemberByToken(token)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "认证校验异常")
		return
	}
	if member == nil {
		s.limiter.RecordFailure(ip, now)
		writeError(w, http.StatusUnauthorized, "Token 无效，请检查是否粘贴完整")
		return
	}
	if !member.Enabled {
		s.limiter.RecordFailure(ip, now)
		writeError(w, http.StatusForbidden, "该成员账号已被禁用，请联系管理员")
		return
	}

	sessToken, exp, err := s.store.CreateSession(member.ID, sessionTTL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "签发登录会话失败")
		return
	}
	s.limiter.Clear(ip)

	isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sessToken,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"member": member,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		_ = s.store.DeleteSession(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	member, err := s.authenticateRequest(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "认证校验异常")
		return
	}
	if member == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": false,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"member":        member,
	})
}
