package server

import (
	"encoding/json"
	"errors"
	"github.com/agy-quota/agy-quota/internal/guard"
	"github.com/agy-quota/agy-quota/internal/notify"
	"io"
	"math"
	"net/http"
	"sort"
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
	PlanName           *string `json:"plan_name"`
	StrictAccountMatch *bool   `json:"strict_account_match"`
	Name               string  `json:"name,omitempty"`
	MaxSeats           *int    `json:"max_seats,omitempty"`
	Locked             *bool   `json:"locked,omitempty"`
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

	if req.PlanName != nil {
		if err := s.store.SetPlanName(auth.CarpoolID, *req.PlanName); err != nil {
			writeError(w, 400, err.Error())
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
	storage.MemberDetails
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
	m, plainToken, err := s.store.CreateMemberWithDetails(auth.CarpoolID, req.Email, req.Name, req.Role, req.ShareWeight, req.MemberDetails)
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
	storage.MemberDetails
	Email       string  `json:"email"`
	Name        string  `json:"name"`
	Role        string  `json:"role"`
	ShareWeight float64 `json:"share_weight"`
	Enabled     *bool   `json:"enabled"`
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
	m, err := s.store.UpdateMemberWithDetails(auth.CarpoolID, id, req.Email, req.Name, req.ShareWeight, req.Enabled, req.Role, req.MemberDetails)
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
	overrides, _ := s.store.ListMemberQuotaOverrides(auth.CarpoolID, 0)
	writeJSON(w, http.StatusOK, map[string]any{
		"pool_settings": pools,
		"overrides":     overrides,
	})
}

type updatePoolRequest struct {
	Cap30dUSD          *float64 `json:"cap_30d_usd"`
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
	if req.Cap30dUSD == nil && req.Cap5hUSD == nil && req.Cap7dUSD == nil && req.CycleStartOverride == nil {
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

	if req.Cap30dUSD != nil {
		if math.IsNaN(*req.Cap30dUSD) || math.IsInf(*req.Cap30dUSD, 0) || *req.Cap30dUSD < 0 {
			writeError(w, http.StatusBadRequest, "30 天额度不能为负")
			return
		}
		existing.Cap30dUSD = *req.Cap30dUSD
	}
	if overridePtr != nil {
		existing.CycleStartOverride = *overridePtr
	}
	if _, err := s.store.UpsertPoolSetting(auth.CarpoolID, storage.PoolSetting{Pool: pool, Cap5hUSD: cap5h, Cap7dUSD: cap7d, Cap30dUSD: existing.Cap30dUSD, CycleStartOverride: existing.CycleStartOverride}); err != nil {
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
	s.engine.RetireCarpool(id)
	if s.notifier != nil {
		go s.notifier.Reload()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func parsePathInt64(r *http.Request, key string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(r.PathValue(key)), 10, 64)
	return v, err == nil && v > 0
}

func (s *Server) handleCarpoolRevealCode(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	code, cp, err := s.store.RevealCarpoolCode(auth.CarpoolID)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrCarpoolNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, storage.ErrCarpoolCodeUnavailable):
			writeError(w, http.StatusConflict, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "获取拼车码失败")
		}
		return
	}
	if cp == nil {
		writeError(w, http.StatusNotFound, storage.ErrCarpoolNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"carpool_id":   cp.ID,
		"code_hint":    cp.CodeHint,
		"carpool_code": code,
	})
}

func (s *Server) handleAdminListMemberDevices(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的成员 ID")
		return
	}
	m, err := s.store.GetMemberByIDInCarpool(auth.CarpoolID, id)
	if err != nil || m == nil {
		writeError(w, http.StatusNotFound, "成员不存在")
		return
	}
	devs, err := s.store.ListMemberDevices(auth.CarpoolID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取设备列表失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}

func (s *Server) handleAdminDeleteMemberDevice(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok1 := parsePathInt64(r, "id")
	tokID, ok2 := parsePathInt64(r, "tokenId")
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "无效的成员或设备 ID")
		return
	}
	if err := s.store.DeleteMemberDevice(auth.CarpoolID, id, tokID); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminClearPoolCalibratedCap(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	pool := strings.ToLower(strings.TrimSpace(r.PathValue("pool")))
	if pool != pricing.PoolGemini && pool != pricing.PoolClaudeGPT {
		writeError(w, http.StatusBadRequest, "无效的配额池")
		return
	}
	ps, err := s.store.ClearPoolCalibratedCap(auth.CarpoolID, pool)
	if err != nil {
		if errors.Is(err, storage.ErrInvalidPool) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "清除学习值失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pool": ps})
}

func (s *Server) handleAdminResetPoolCycle(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	pool := strings.ToLower(strings.TrimSpace(r.PathValue("pool")))
	if pool != pricing.PoolGemini && pool != pricing.PoolClaudeGPT {
		writeError(w, http.StatusBadRequest, "无效的配额池")
		return
	}
	var req struct {
		Window string `json:"window"`
	}
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes))
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "请求参数格式无效")
			return
		}
	}
	win := strings.ToLower(strings.TrimSpace(req.Window))
	if win == "" {
		win = "7d"
	}
	if win == "30d" {
		ps, err := s.store.SetPool30dCycleResetContext(r.Context(), auth.CarpoolID, pool, s.nowFunc().UTC(), storage.QuotaResetReasonManual)
		if err != nil {
			if errors.Is(err, storage.ErrInvalidPool) {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "重置 30d 统计失败")
			return
		}
		s.triggerAsyncCheck(auth.CarpoolID)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                true,
			"bucket_id":         pool + "-30d",
			"detected_reset_at": ps.Reset30dAt,
			"reset_reason":      ps.Reset30dReason,
		})
		return
	}
	bucket := guard.SnapshotBucketForPoolWindow(pool, win)
	if bucket == "" {
		writeError(w, http.StatusBadRequest, "无效的窗口标识")
		return
	}
	if s.engine != nil {
		s.engine.SnapshotCalibratedCapsBeforeReset(auth.CarpoolID)
	}
	snap, err := s.store.SetQuotaSnapshotCycleResetContext(r.Context(), auth.CarpoolID, bucket, s.nowFunc().UTC(), storage.QuotaResetReasonManual)
	if err != nil {
		if errors.Is(err, storage.ErrQuotaSnapshotNotFound) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "重置本周期统计失败")
		return
	}
	s.triggerAsyncCheck(auth.CarpoolID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"bucket_id":         bucket,
		"detected_reset_at": snap.DetectedResetAt,
		"reset_reason":      snap.ResetReason,
	})
}

func (s *Server) handleAdminClearPoolCycleReset(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	pool := strings.ToLower(strings.TrimSpace(r.PathValue("pool")))
	if pool != pricing.PoolGemini && pool != pricing.PoolClaudeGPT {
		writeError(w, http.StatusBadRequest, "无效的配额池")
		return
	}
	win := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("window")))
	if win == "" {
		win = "7d"
	}
	if win == "30d" {
		if _, err := s.store.ClearPool30dCycleResetContext(r.Context(), auth.CarpoolID, pool); err != nil {
			if errors.Is(err, storage.ErrInvalidPool) {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeError(w, http.StatusInternalServerError, "撤销 30d 归零失败")
			return
		}
		s.triggerAsyncCheck(auth.CarpoolID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bucket_id": pool + "-30d"})
		return
	}
	bucket := guard.SnapshotBucketForPoolWindow(pool, win)
	if bucket == "" {
		writeError(w, http.StatusBadRequest, "无效的窗口标识")
		return
	}
	if _, err := s.store.ClearQuotaSnapshotCycleResetContext(r.Context(), auth.CarpoolID, bucket); err != nil {
		if errors.Is(err, storage.ErrQuotaSnapshotNotFound) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "撤销归零失败")
		return
	}
	s.triggerAsyncCheck(auth.CarpoolID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bucket_id": bucket})
}

func (s *Server) handleAdminGetMemberQuotas(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的成员 ID")
		return
	}
	m, err := s.store.GetMemberByIDInCarpool(auth.CarpoolID, id)
	if err != nil || m == nil {
		writeError(w, http.StatusNotFound, "成员不存在")
		return
	}
	overrides, err := s.store.ListMemberQuotaOverrides(auth.CarpoolID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取配额覆写失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"overrides": overrides})
}

func (s *Server) handleAdminUpdateMemberQuotas(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的成员 ID")
		return
	}
	var req struct {
		Overrides []storage.MemberQuotaOverride `json:"overrides"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if err := s.store.SetMemberQuotaOverrides(auth.CarpoolID, id, req.Overrides); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, storage.ErrMemberNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	ovs, _ := s.store.ListMemberQuotaOverrides(auth.CarpoolID, id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "overrides": ovs})
}

func (s *Server) handleAdminListRules(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	rules, err := s.store.ListLimitRules(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取规则列表失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (s *Server) handleAdminCreateRule(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req storage.LimitRule
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	rule, err := s.store.CreateLimitRule(auth.CarpoolID, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "rule": rule})
}

func (s *Server) handleAdminUpdateRule(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的规则 ID")
		return
	}
	var req storage.LimitRule
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	rule, err := s.store.UpdateLimitRule(auth.CarpoolID, id, req)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, storage.ErrRuleNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rule": rule})
}

func (s *Server) handleAdminDeleteRule(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的规则 ID")
		return
	}
	if err := s.store.DeleteLimitRule(auth.CarpoolID, id); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, storage.ErrRuleNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminUpdatePricingByID(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的定价 ID")
		return
	}
	var req struct {
		ModelPattern   string  `json:"model_pattern"`
		MatchType      string  `json:"match_type"`
		Pool           string  `json:"pool"`
		InputPrice     float64 `json:"input_price"`
		CacheReadPrice float64 `json:"cache_read_price"`
		OutputPrice    float64 `json:"output_price"`
		Note           string  `json:"note"`
		Enabled        *bool   `json:"enabled"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	out, err := s.store.UpdatePricingByID(auth.CarpoolID, id, pricing.ModelPrice{
		ModelPattern:   req.ModelPattern,
		MatchType:      req.MatchType,
		Pool:           req.Pool,
		InputPrice:     req.InputPrice,
		CacheReadPrice: req.CacheReadPrice,
		OutputPrice:    req.OutputPrice,
		Note:           req.Note,
		Enabled:        &enabled,
	})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, storage.ErrPricingNotFound) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pricing": out})
}

func (s *Server) handleAdminUnconfiguredModels(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	models, err := s.store.ListDistinctModels(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "扫描模型失败")
		return
	}
	prices, err := s.store.ListPricing(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取定价表失败")
		return
	}
	cat := pricing.NewCatalog(prices)
	unconfigured := make([]string, 0)
	for _, m := range models {
		if cat.Resolve(m).Unconfigured {
			unconfigured = append(unconfigured, m)
		}
	}
	sort.Strings(unconfigured)
	writeJSON(w, http.StatusOK, map[string]any{"unconfigured_models": unconfigured})
}

func (s *Server) handleAdminGetTelegram(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	cfg, err := s.store.GetTelegramConfigMasked(auth.CarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取 Telegram 配置失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"telegram": cfg})
}

func (s *Server) handleAdminUpdateTelegram(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req storage.TelegramConfig
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	cfg, err := s.store.UpdateTelegramConfig(auth.CarpoolID, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.notifier != nil {
		go s.notifier.Reload()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "telegram": cfg})
}

func (s *Server) handleAdminMuteTelegram(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req struct {
		CarpoolID int64  `json:"carpool_id"`
		Duration  string `json:"duration"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if req.CarpoolID <= 0 {
		writeError(w, http.StatusBadRequest, "缺少有效的 carpool_id")
		return
	}
	if req.CarpoolID != auth.CarpoolID {
		writeError(w, http.StatusConflict, "当前车队已切换，请刷新页面后重试静音操作")
		return
	}
	durStr := strings.ToLower(strings.TrimSpace(req.Duration))
	var d time.Duration
	switch durStr {
	case "off":
		if err := s.store.UpdateTelegramMutedUntilContext(r.Context(), auth.CarpoolID, ""); err != nil {
			writeError(w, http.StatusInternalServerError, "解除静音失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "muted_until": ""})
		return
	case "30m":
		d = 30 * time.Minute
	case "2h":
		d = 2 * time.Hour
	case "12h":
		d = 12 * time.Hour
	case "24h":
		d = 24 * time.Hour
	default:
		writeError(w, http.StatusBadRequest, "无效静音时长，仅支持：30m / 2h / 12h / 24h / off")
		return
	}
	until := s.nowFunc().UTC().Add(d).Format(time.RFC3339)
	if err := s.store.UpdateTelegramMutedUntilContext(r.Context(), auth.CarpoolID, until); err != nil {
		writeError(w, http.StatusInternalServerError, "更新静音状态失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "muted_until": until})
}

func (s *Server) handleAdminTestTelegram(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	if s.notifier == nil {
		writeError(w, http.StatusServiceUnavailable, "Telegram 通知模块未启用")
		return
	}
	if err := s.notifier.SendTestMessage(r.Context(), auth.CarpoolID); err != nil {
		writeError(w, http.StatusBadRequest, sanitizeErrorMsg(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminSendDigest(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	if s.notifier == nil {
		writeError(w, http.StatusServiceUnavailable, "Telegram 通知模块未启用")
		return
	}
	if err := s.notifier.SendDigestNow(r.Context(), auth.CarpoolID, true); err != nil {
		writeError(w, http.StatusBadRequest, sanitizeErrorMsg(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func sanitizeErrorMsg(err error) string {
	if err == nil {
		return ""
	}
	return notify.RedactError(err).Error()
}

func (s *Server) handleAdminListAlerts(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	alerts, err := s.store.ListAlertEvents(auth.CarpoolID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取告警历史失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
}
