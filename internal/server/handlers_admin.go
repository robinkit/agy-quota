package server

import (
	"errors"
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
	BoundAccounts      any    `json:"bound_accounts"`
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
	if req.BoundAccounts != nil || req.StrictAccountMatch != nil {
		var rawAccounts string
		switch v := req.BoundAccounts.(type) {
		case string:
			rawAccounts = v
		case []any:
			parts := make([]string, 0, len(v))
			for _, item := range v {
				if str, ok := item.(string); ok && strings.TrimSpace(str) != "" {
					parts = append(parts, str)
				}
			}
			rawAccounts = strings.Join(parts, ",")
		case nil:
			cur, _ := s.store.GetCarpoolAccountFilter(auth.CarpoolID)
			rawAccounts = cur.BoundAccountsRaw
		default:
			writeError(w, http.StatusBadRequest, "bound_accounts 必须为逗号分隔字符串或字符串数组")
			return
		}
		strict := true
		if req.StrictAccountMatch != nil {
			strict = *req.StrictAccountMatch
		}
		saved, err = s.store.SaveCarpoolAccountFilter(auth.CarpoolID, rawAccounts, strict)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "保存账号绑定配置失败")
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
	members, err := s.store.ListMembersByCarpool(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取成员失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

type createMemberRequest struct {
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
	m, plainToken, err := s.store.CreateMemberInCarpool(auth.CarpoolID, req.Name, req.Role, req.ShareWeight)
	if err != nil {
		if errors.Is(err, storage.ErrNicknameTaken) {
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
	m, err := s.store.UpdateMemberInCarpool(auth.CarpoolID, id, req.Name, req.ShareWeight, req.Enabled, req.Role)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "成员不存在或不属于当前车队")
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

type updatePoolRequest struct {
	Cap5hUSD float64 `json:"cap_5h_usd"`
	Cap7dUSD float64 `json:"cap_7d_usd"`
	Note     string  `json:"note"`
}

func (s *Server) handleAdminUpdatePool(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	pool := pricing.NormalizePool(r.PathValue("pool"))
	var req updatePoolRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if err := s.store.UpdatePoolSetting(auth.CarpoolID, pool, req.Cap5hUSD, req.Cap7dUSD); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	note := strings.TrimSpace(req.Note)
	if note == "" {
		note = "手动设定 20x 池子容量基准"
	}
	actorID := int64(0)
	actorName := "站长"
	if auth.Member != nil {
		actorID = auth.Member.ID
		actorName = auth.Member.Name
	}
	_, _ = s.store.AddCalibration(auth.CarpoolID, storage.PoolCalibration{
		Pool:           pool,
		WindowType:     "7d",
		TotalCostUSD:   round2(req.Cap7dUSD),
		Source:         "manual_override",
		ReportedBy:     actorID,
		ReportedByName: actorName,
		Note:           note,
		Adopted:        false,
		CreatedAt:      s.nowFunc().Format(time.RFC3339),
	})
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
