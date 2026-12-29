package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/agy-quota/agy-quota/internal/storage"
)

var reValidBotUsername = regexp.MustCompile(`^[A-Za-z0-9_]{3,64}$`)

func maskTGUserID(uid string) string {
	s := strings.TrimSpace(uid)
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return s[:1] + "***"
	}
	return s[:2] + "***" + s[len(s)-2:]
}

func (s *Server) buildMemberTGStatusPayload(ctx context.Context, cpID int64, m *storage.Member) map[string]any {
	cfg, _ := s.store.GetTelegramConfigRawContext(ctx, cpID)
	botEnabled := false
	allowCodeBind := true
	if cfg != nil {
		tok := strings.TrimSpace(cfg.BotToken)
		if tok == "" {
			tok = strings.TrimSpace(os.Getenv("AGY_QUOTA_TG_BOT_TOKEN"))
		}
		botEnabled = cfg.Enabled && tok != ""
		allowCodeBind = cfg.MemberCodeBindAllowed()
	}
	bound := m != nil && strings.TrimSpace(m.TGUserID) != ""
	mask := ""
	notifyAlerts, notifyDigest, notifyPoolLow := true, true, true
	mutedUntil := ""
	if m != nil {
		mask = maskTGUserID(m.TGUserID)
		notifyAlerts = m.TGNotifyAlerts
		notifyDigest = m.TGNotifyDigest
		notifyPoolLow = m.TGNotifyPoolLow
		mutedUntil = m.TGMutedUntil
	}
	return map[string]any{
		"bot_enabled":     botEnabled,
		"allow_code_bind": allowCodeBind,
		"bound":           bound,
		"tg_user_id_mask": mask,
		"prefs": map[string]any{
			"notify_alerts":   notifyAlerts,
			"notify_digest":   notifyDigest,
			"notify_pool_low": notifyPoolLow,
			"muted_until":     mutedUntil,
		},
	}
}

func (s *Server) issueMemberTGBindToken(ctx context.Context, cpID, memberID int64) (map[string]any, error) {
	tok, exp, err := s.store.CreateTGBindTokenContext(ctx, cpID, memberID, storage.DefaultTGBindTTL)
	if err != nil {
		return nil, err
	}
	botUsername := ""
	if s.notifier != nil {
		if u, uErr := s.notifier.GetBotUsername(ctx, cpID); uErr == nil {
			cand := strings.TrimPrefix(strings.TrimSpace(u), "@")
			if reValidBotUsername.MatchString(cand) {
				botUsername = cand
			}
		}
	}
	deepLink := ""
	if botUsername != "" {
		deepLink = "https://t.me/" + botUsername + "?start=bind_" + tok
	}
	return map[string]any{
		"ok":             true,
		"bind_token":     tok,
		"expires_at":     exp.UTC().Format(time.RFC3339),
		"bot_username":   botUsername,
		"deep_link":      deepLink,
		"manual_command": "/bind " + tok,
	}, nil
}

// GET /api/member/telegram
func (s *Server) handleMemberGetTelegram(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool, _ int64) {
	writeJSON(w, http.StatusOK, s.buildMemberTGStatusPayload(r.Context(), cp.ID, member))
}

// POST /api/member/telegram/bind-token
func (s *Server) handleMemberCreateTGBindToken(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool, _ int64) {
	payload, err := s.issueMemberTGBindToken(r.Context(), cp.ID, member.ID)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrMemberNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, payload)
}

type memberTGPrefsRequest struct {
	NotifyAlerts  *bool  `json:"notify_alerts"`
	NotifyDigest  *bool  `json:"notify_digest"`
	NotifyPoolLow *bool  `json:"notify_pool_low"`
	MuteDuration  string `json:"mute_duration"`
}

func (s *Server) applyMemberTGPrefsUpdate(w http.ResponseWriter, r *http.Request, cpID int64, member *storage.Member) (*storage.Member, bool) {
	var req memberTGPrefsRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return nil, false
	}
	alerts := member.TGNotifyAlerts
	if req.NotifyAlerts != nil {
		alerts = *req.NotifyAlerts
	}
	digest := member.TGNotifyDigest
	if req.NotifyDigest != nil {
		digest = *req.NotifyDigest
	}
	poolLow := member.TGNotifyPoolLow
	if req.NotifyPoolLow != nil {
		poolLow = *req.NotifyPoolLow
	}
	var mutePtr *string
	dur := strings.ToLower(strings.TrimSpace(req.MuteDuration))
	if dur != "" {
		nowUTC := s.nowFunc().UTC()
		switch dur {
		case "off":
			empty := ""
			mutePtr = &empty
		case "30m":
			v := nowUTC.Add(30 * time.Minute).Format(time.RFC3339)
			mutePtr = &v
		case "2h":
			v := nowUTC.Add(2 * time.Hour).Format(time.RFC3339)
			mutePtr = &v
		case "12h":
			v := nowUTC.Add(12 * time.Hour).Format(time.RFC3339)
			mutePtr = &v
		case "24h":
			v := nowUTC.Add(24 * time.Hour).Format(time.RFC3339)
			mutePtr = &v
		default:
			writeError(w, http.StatusBadRequest, "无效静音时长，仅支持：30m / 2h / 12h / 24h / off")
			return nil, false
		}
	}
	updated, err := s.store.UpdateMemberTGPrefsContext(r.Context(), cpID, member.ID, alerts, digest, poolLow, mutePtr)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrMemberNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return nil, false
	}
	return updated, true
}

// PUT /api/member/telegram/prefs
func (s *Server) handleMemberUpdateTGPrefs(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool, _ int64) {
	updated, ok := s.applyMemberTGPrefsUpdate(w, r, cp.ID, member)
	if !ok {
		return
	}
	resp := s.buildMemberTGStatusPayload(r.Context(), cp.ID, updated)
	resp["ok"] = true
	writeJSON(w, http.StatusOK, resp)
}

// DELETE /api/member/telegram
func (s *Server) handleMemberUnbindTG(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool, _ int64) {
	if err := s.store.UnbindMemberTGContext(r.Context(), cp.ID, member.ID); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrMemberNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bound": false})
}

// POST /api/admin/members/{id}/tg-bind-token
func (s *Server) handleAdminCreateMemberTGBindToken(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的成员 ID")
		return
	}
	payload, err := s.issueMemberTGBindToken(r.Context(), auth.CarpoolID, id)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrMemberNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, payload)
}

// PUT /api/admin/carpools/{id}/members/{memberId}/telegram/prefs
func (s *Server) handleAdminUpdateMemberTGPrefs(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	cpID, ok1 := parsePathInt64(r, "id")
	memberID, ok2 := parsePathInt64(r, "memberId")
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "无效的车队或成员 ID")
		return
	}
	if cpID != auth.CarpoolID {
		writeError(w, http.StatusConflict, "当前车队已切换，请刷新页面后重试")
		return
	}
	member, err := s.store.GetMemberByIDInCarpoolContext(r.Context(), cpID, memberID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取成员信息失败")
		return
	}
	if member == nil {
		writeError(w, http.StatusNotFound, "成员不存在或不属于当前车队")
		return
	}
	updated, ok := s.applyMemberTGPrefsUpdate(w, r, cpID, member)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"member":          updated,
		"bound":           strings.TrimSpace(updated.TGUserID) != "",
		"tg_user_id_mask": maskTGUserID(updated.TGUserID),
		"prefs": map[string]any{
			"notify_alerts":   updated.TGNotifyAlerts,
			"notify_digest":   updated.TGNotifyDigest,
			"notify_pool_low": updated.TGNotifyPoolLow,
			"muted_until":     updated.TGMutedUntil,
		},
	})
}
