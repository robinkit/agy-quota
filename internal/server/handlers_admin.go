package server

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	cp, err := s.store.GetCarpoolByID(auth.CarpoolID)
	if err != nil || cp == nil {
		writeError(w, http.StatusInternalServerError, "读取车队配置失败")
		return
	}
	settings, err := s.store.GetCarpoolAccountFilter(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取账号绑定配置失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"carpool":  cp,
		"settings": settings,
	})
}

type updateAdminSettingsRequest struct {
	StrictAccountMatch *bool  `json:"strict_account_match"`
	Name               string `json:"name,omitempty"`
	MaxSeats           *int   `json:"max_seats,omitempty"`
	Locked             *bool  `json:"locked,omitempty"`
}

func (s *Server) handleAdminUpdateSettings(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req updateAdminSettingsRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}

	if strings.TrimSpace(req.Name) != "" || req.MaxSeats != nil {
		maxSeats := 0
		if req.MaxSeats != nil {
			maxSeats = *req.MaxSeats
		} else if auth.Carpool != nil {
			maxSeats = auth.Carpool.MaxSeats
		}
		if _, err := s.store.UpdateCarpoolMeta(auth.CarpoolID, req.Name, maxSeats); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.Locked != nil {
		if _, err := s.store.SetCarpoolLocked(auth.CarpoolID, *req.Locked); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	var saved storage.AccountFilterSettings
	var err error
	if req.StrictAccountMatch != nil {
		saved, err = s.store.SaveCarpoolStrictMatch(auth.CarpoolID, *req.StrictAccountMatch)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		saved, _ = s.store.GetCarpoolAccountFilter(auth.CarpoolID)
	}

	cp, _ := s.store.GetCarpoolByID(auth.CarpoolID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"carpool":  cp,
		"settings": saved,
	})
}

func (s *Server) handleCarpoolLock(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req struct {
		Locked bool `json:"locked"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	cp, err := s.store.SetCarpoolLocked(auth.CarpoolID, req.Locked)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"carpool": cp,
	})
}

func (s *Server) handleCarpoolRotateCode(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	cp, newCode, err := s.store.RotateCarpoolCode(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "重设拼车码失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"carpool":      cp,
		"carpool_code": newCode,
	})
}

func (s *Server) handleAdminListMembers(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	members, err := s.store.ListMembersByCarpoolAt(auth.CarpoolID, s.nowFunc())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取成员失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

type createMemberRequest struct {
	Email       string  `json:"email"`
	Name        string  `json:"name"`
	Role        string  `json:"role"`
	ShareWeight float64 `json:"share_weight"`
}

func (s *Server) handleAdminCreateMember(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req createMemberRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	m, plainToken, err := s.store.CreateMemberInCarpoolWithEmail(auth.CarpoolID, req.Email, req.Name, req.Role, req.ShareWeight)
	if err != nil {
		if errors.Is(err, storage.ErrEmailTaken) || errors.Is(err, storage.ErrNicknameTaken) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"member":       m,
		"device_token": plainToken,
		"token":        plainToken,
	})
}

type updateMemberRequest struct {
	Email       string  `json:"email"`
	Name        string  `json:"name"`
	Role        string  `json:"role"`
	ShareWeight float64 `json:"share_weight"`
	Enabled     bool    `json:"enabled"`
}

func (s *Server) handleAdminUpdateMember(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "成员 ID 无效")
		return
	}
	var req updateMemberRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	m, err := s.store.UpdateMemberInCarpool(auth.CarpoolID, id, req.Email, req.Name, req.ShareWeight, req.Enabled, req.Role)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "成员不存在或不属于当前车队")
			return
		}
		if errors.Is(err, storage.ErrEmailTaken) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (s *Server) handleAdminDeleteMember(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "成员 ID 无效")
		return
	}
	if err := s.store.DeleteMemberInCarpool(auth.CarpoolID, id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "成员不存在或不属于当前车队")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminResetToken(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "成员 ID 无效")
		return
	}
	m, plainToken, err := s.store.ResetMemberDeviceTokenInCarpool(auth.CarpoolID, id)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "成员不存在或不属于当前车队")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"member":       m,
		"device_token": plainToken,
		"token":        plainToken,
	})
}

func (s *Server) handleAdminListPricing(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	prices, err := s.store.ListPricing(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取单价表失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pricing": prices})
}

func (s *Server) handleAdminUpsertPricing(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req pricing.ModelPrice
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	saved, err := s.store.UpsertPricing(auth.CarpoolID, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"price": saved})
}

func (s *Server) handleAdminDeletePricing(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "单价记录 ID 无效")
		return
	}
	if err := s.store.DeletePricing(auth.CarpoolID, id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "单价记录不存在或不属于当前车队")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminListPools(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	pools, err := s.store.ListPoolSettings(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取池子配置失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pool_settings": pools,
	})
}

type updatePoolRequest struct {
	Cap5hUSD           *float64 `json:"cap_5h_usd,omitempty"`
	Cap7dUSD           *float64 `json:"cap_7d_usd,omitempty"`
	CycleStartOverride *string  `json:"cycle_start_override,omitempty"`
	Note               string   `json:"note,omitempty"`
}

func (s *Server) handleAdminUpdatePool(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	rawPool := strings.ToLower(strings.TrimSpace(r.PathValue("pool")))
	var pool string
	switch rawPool {
	case pricing.PoolGemini:
		pool = pricing.PoolGemini
	case pricing.PoolClaudeGPT:
		pool = pricing.PoolClaudeGPT
	default:
		writeError(w, http.StatusBadRequest, "无效的配额池标识（仅支持 gemini 或 claude_gpt）")
		return
	}

	var req updatePoolRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if req.Cap5hUSD == nil && req.Cap7dUSD == nil && req.CycleStartOverride == nil {
		writeError(w, http.StatusBadRequest, "请提供要更新的池子配置")
		return
	}

	existing, err := s.store.GetPoolSetting(auth.CarpoolID, pool)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取现有池子配置失败")
		return
	}
	if existing == nil {
		writeError(w, http.StatusNotFound, "目标配额池配置不存在")
		return
	}

	cap5h := existing.Cap5hUSD
	if req.Cap5hUSD != nil {
		if math.IsNaN(*req.Cap5hUSD) || math.IsInf(*req.Cap5hUSD, 0) || *req.Cap5hUSD <= 0 {
			writeError(w, http.StatusBadRequest, "官方参考额度必须大于 0")
			return
		}
		cap5h = *req.Cap5hUSD
	}
	cap7d := existing.Cap7dUSD
	if req.Cap7dUSD != nil {
		if math.IsNaN(*req.Cap7dUSD) || math.IsInf(*req.Cap7dUSD, 0) || *req.Cap7dUSD <= 0 {
			writeError(w, http.StatusBadRequest, "官方参考额度必须大于 0")
			return
		}
		cap7d = *req.Cap7dUSD
	}

	var overridePtr *string
	if req.CycleStartOverride != nil {
		rawOverride := strings.TrimSpace(*req.CycleStartOverride)
		if rawOverride == "" {
			empty := ""
			overridePtr = &empty
		} else {
			ovTime, parseErr := parseDashboardRFC3339(rawOverride)
			if parseErr != nil {
				writeError(w, http.StatusBadRequest, "本周期起算时间格式无效，请使用合法 RFC3339 时间戳")
				return
			}
			ovUTC := ovTime.UTC()
			if ovUTC.After(s.nowFunc().UTC().Add(5 * time.Minute)) {
				writeError(w, http.StatusBadRequest, "本周期起算时间不能晚于当前时间")
				return
			}
			norm := ovUTC.Format(time.RFC3339)
			overridePtr = &norm
		}
	}

	if err := s.store.UpdatePoolSetting(auth.CarpoolID, pool, cap5h, cap7d, overridePtr); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	pools, _ := s.store.ListPoolSettings(auth.CarpoolID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"pool_settings": pools,
	})
}

/* ===== 站长专属多车队管理接口 ===== */

func (s *Server) handleOwnerListCarpools(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	carpools, err := s.store.ListCarpools()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "加载车队列表失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"carpools":          carpools,
		"active_carpool_id": auth.CarpoolID,
	})
}

type createCarpoolRequest struct {
	Name     string `json:"name"`
	MaxSeats int    `json:"max_seats"`
}

func (s *Server) handleOwnerCreateCarpool(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req createCarpoolRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	cp, plainCode, err := s.store.CreateCarpool(req.Name, req.MaxSeats)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"carpool":      cp,
		"carpool_code": plainCode,
	})
}

func (s *Server) handleOwnerSwitchCarpool(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req struct {
		CarpoolID int64 `json:"carpool_id"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	cp, err := s.store.GetCarpoolByID(req.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "切换车队失败")
		return
	}
	if cp == nil {
		writeError(w, http.StatusNotFound, "目标车队不存在")
		return
	}
	if auth.SessionToken != "" {
		if err := s.store.UpdateSessionCarpool(auth.SessionToken, cp.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "更新会话状态失败")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"carpool": cp,
	})
}

func (s *Server) handleOwnerDeleteCarpool(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "车队 ID 无效")
		return
	}
	if err := s.store.DeleteCarpool(id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "车队不存在")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
