package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/storage"
)

func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	settings, err := s.store.GetAccountFilterSettings()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取全局设置失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": settings,
	})
}

type updateAdminSettingsRequest struct {
	BoundAccounts      any   `json:"bound_accounts"`
	StrictAccountMatch *bool `json:"strict_account_match"`
}

func (s *Server) handleAdminUpdateSettings(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	var req updateAdminSettingsRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "参数格式无效")
		return
	}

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
		rawAccounts = ""
	default:
		writeError(w, http.StatusBadRequest, "bound_accounts 必须为逗号分隔字符串或字符串数组")
		return
	}

	strict := true
	if req.StrictAccountMatch != nil {
		strict = *req.StrictAccountMatch
	}

	saved, err := s.store.SaveAccountFilterSettings(rawAccounts, strict)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存全局设置失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"settings": saved,
	})
}

func (s *Server) handleAdminListMembers(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	members, err := s.store.ListMembers()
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

func (s *Server) handleAdminCreateMember(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	var req createMemberRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "参数格式无效")
		return
	}
	m, plainToken, err := s.store.CreateMember(req.Name, req.Role, req.ShareWeight)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"member": m,
		"token":  plainToken,
	})
}

type updateMemberRequest struct {
	Name        string  `json:"name"`
	Role        string  `json:"role"`
	ShareWeight float64 `json:"share_weight"`
	Enabled     bool    `json:"enabled"`
}

func (s *Server) handleAdminUpdateMember(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "成员 ID 无效")
		return
	}
	var req updateMemberRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "参数格式无效")
		return
	}
	m, err := s.store.UpdateMember(id, req.Name, req.ShareWeight, req.Enabled, req.Role)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (s *Server) handleAdminDeleteMember(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "成员 ID 无效")
		return
	}
	if err := s.store.DeleteMember(id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminResetToken(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "成员 ID 无效")
		return
	}
	m, plainToken, err := s.store.ResetMemberToken(id)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"member": m,
		"token":  plainToken,
	})
}

func (s *Server) handleAdminListPricing(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	prices, err := s.store.ListPricing()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取单价表失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pricing": prices})
}

func (s *Server) handleAdminUpsertPricing(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	var req pricing.ModelPrice
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "参数格式无效")
		return
	}
	saved, err := s.store.UpsertPricing(req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"price": saved})
}

func (s *Server) handleAdminDeletePricing(w http.ResponseWriter, r *http.Request, _ *storage.Member) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "单价记录 ID 无效")
		return
	}
	if err := s.store.DeletePricing(id); err != nil {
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

func (s *Server) handleAdminUpdatePool(w http.ResponseWriter, r *http.Request, admin *storage.Member) {
	pool := pricing.NormalizePool(r.PathValue("pool"))
	var req updatePoolRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "参数格式无效")
		return
	}
	if err := s.store.UpdatePoolSetting(pool, req.Cap5hUSD, req.Cap7dUSD); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	note := req.Note
	if note == "" {
		note = "管理员手动设定 20x 池子容量基准"
	}
	_, _ = s.store.AddCalibration(storage.PoolCalibration{
		Pool:           pool,
		WindowType:     "7d",
		TotalCostUSD:   round2(req.Cap7dUSD),
		Source:         "manual_override",
		ReportedBy:     admin.ID,
		ReportedByName: admin.Name,
		Note:           note,
		Adopted:        false,
		CreatedAt:      s.nowFunc().Format(time.RFC3339),
	})
	pools, _ := s.store.ListPoolSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"pool_settings": pools,
	})
}
