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

func parseAdjustmentEffectiveAt(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	return time.Parse(time.RFC3339, s)
}

func (s *Server) handleAdminListUsageAdjustments(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var memberID int64
	if raw := strings.TrimSpace(r.URL.Query().Get("member_id")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "无效的 member_id 参数")
			return
		}
		memberID = n
	}
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	list, err := s.store.ListUsageAdjustmentsContext(r.Context(), auth.CarpoolID, memberID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取用量校准记录失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"adjustments": list})
}

func (s *Server) handleAdminGetMemberUsageAdjustments(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的成员 ID")
		return
	}
	m, err := s.store.GetMemberByIDInCarpoolContext(r.Context(), auth.CarpoolID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询成员失败")
		return
	}
	if m == nil {
		writeError(w, http.StatusNotFound, "成员不存在")
		return
	}

	currentSpent := map[string]map[string]float64{
		pricing.PoolGemini:    {"5h": 0, "7d": 0, "30d": 0, "today": 0},
		pricing.PoolClaudeGPT: {"5h": 0, "7d": 0, "30d": 0, "today": 0},
	}
	defaultEff := map[string]map[string]string{
		pricing.PoolGemini:    {},
		pricing.PoolClaudeGPT: {},
	}

	if rep, err := s.engine.EvaluateCarpoolContext(r.Context(), auth.CarpoolID, "7d"); err == nil {
		for _, me := range rep.Members {
			if me.Member.ID == id {
				for _, q := range me.Quotas {
					if row, exists := currentSpent[q.Pool]; exists {
						row[q.WindowKey] = q.SpentUSD
					}
				}
				break
			}
		}
	}
	for _, pool := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		for _, wk := range []string{"7d", "5h", "today"} {
			anchor, aErr := s.engine.ResolveAdjustmentAnchorContext(r.Context(), auth.CarpoolID, id, pool, wk)
			if aErr == nil && anchor != nil {
				currentSpent[pool][wk] = anchor.CurrentSpentUSD
				defaultEff[pool][wk] = anchor.DefaultEffectiveAt.UTC().Format(time.RFC3339)
			}
		}
	}

	list, err := s.store.ListUsageAdjustmentsContext(r.Context(), auth.CarpoolID, id, 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取成员用量校准记录失败")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"member":               m,
		"current_spent":        currentSpent,
		"default_effective_at": defaultEff,
		"adjustments":          list,
	})
}

func (s *Server) handleAdminCreateMemberUsageAdjustment(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的成员 ID")
		return
	}
	var req struct {
		Pool        string   `json:"pool"`
		Mode        string   `json:"mode"`       // set_total | delta
		WindowKey   string   `json:"window_key"` // 7d | 5h | today
		TargetUSD   *float64 `json:"target_usd"`
		AmountUSD   *float64 `json:"amount_usd"`
		EffectiveAt string   `json:"effective_at"` // optional RFC3339
		Note        string   `json:"note"`
	}
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}

	pool := strings.ToLower(strings.TrimSpace(req.Pool))
	if pool != pricing.PoolGemini && pool != pricing.PoolClaudeGPT {
		writeError(w, http.StatusBadRequest, storage.ErrInvalidPool.Error())
		return
	}
	windowKey := strings.ToLower(strings.TrimSpace(req.WindowKey))
	if windowKey == "" {
		windowKey = "7d"
	}
	if windowKey != "7d" && windowKey != "5h" && windowKey != "today" {
		writeError(w, http.StatusBadRequest, "窗口标识无效，仅支持 7d / 5h / today")
		return
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if req.TargetUSD != nil {
			mode = "set_total"
		} else if req.AmountUSD != nil {
			mode = "delta"
		}
	}
	if mode != "set_total" && mode != "delta" {
		writeError(w, http.StatusBadRequest, "校准模式无效，仅支持 set_total 或 delta")
		return
	}

	anchor, err := s.engine.ResolveAdjustmentAnchorContext(r.Context(), auth.CarpoolID, id, pool, windowKey)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrMemberNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, storage.ErrInvalidPool), errors.Is(err, storage.ErrInvalidWindowKey):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "计算当前用量基准失败")
		}
		return
	}

	now := s.nowFunc().UTC()
	effTime := anchor.DefaultEffectiveAt
	if strings.TrimSpace(req.EffectiveAt) != "" {
		parsed, pErr := parseAdjustmentEffectiveAt(req.EffectiveAt)
		if pErr != nil {
			writeError(w, http.StatusBadRequest, storage.ErrInvalidTimestamp.Error())
			return
		}
		if parsed.Before(now.Add(-365*24*time.Hour)) || parsed.After(now.Add(24*time.Hour)) {
			writeError(w, http.StatusBadRequest, "生效时间超出允许范围（仅支持过去 365 天至未来 24 小时）")
			return
		}
		if mode == "set_total" && (parsed.Before(anchor.Bounds.Start) || parsed.After(anchor.Bounds.End)) {
			writeError(w, http.StatusBadRequest, "按目标总额校准时，自定义生效时间必须落在所选窗口内")
			return
		}
		effTime = parsed
	}

	var deltaUSD float64
	if mode == "set_total" {
		if req.TargetUSD == nil || math.IsNaN(*req.TargetUSD) || math.IsInf(*req.TargetUSD, 0) {
			writeError(w, http.StatusBadRequest, "请填写有效的目标总额 (target_usd)")
			return
		}
		if *req.TargetUSD < 0 || *req.TargetUSD > 1_000_000 {
			writeError(w, http.StatusBadRequest, "目标总额需在 $0 至 $1,000,000 之间")
			return
		}
		deltaUSD = *req.TargetUSD - anchor.RawCurrentSpentUSD
		if math.Abs(deltaUSD) < 0.005 {
			writeError(w, http.StatusBadRequest, "目标金额与当前已计金额一致，无需写入校准记录")
			return
		}
	} else {
		if req.AmountUSD == nil || math.IsNaN(*req.AmountUSD) || math.IsInf(*req.AmountUSD, 0) {
			writeError(w, http.StatusBadRequest, "请填写有效的增减金额 (amount_usd)")
			return
		}
		absAmt := math.Abs(*req.AmountUSD)
		if absAmt < 0.005 || absAmt > 1_000_000 {
			writeError(w, http.StatusBadRequest, "单笔增减金额绝对值需在 $0.005 至 $1,000,000 之间")
			return
		}
		deltaUSD = *req.AmountUSD
	}

	adj, err := s.store.CreateUsageAdjustmentContext(r.Context(), auth.CarpoolID, id, pool, deltaUSD, effTime, req.Note, now)
	if err != nil {
		if errors.Is(err, storage.ErrMemberNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
		} else {
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}

	s.triggerAsyncCheck(auth.CarpoolID)

	newSpent := anchor.RawCurrentSpentUSD + adj.AmountUSD
	if effTime.Before(anchor.Bounds.Start) || effTime.After(anchor.Bounds.End) {
		newSpent = anchor.RawCurrentSpentUSD
	}
	if newSpent < 0 {
		newSpent = 0
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":                 true,
		"adjustment":         adj,
		"previous_spent_usd": round2(anchor.RawCurrentSpentUSD),
		"new_spent_usd":      round2(newSpent),
	})
}

func (s *Server) handleAdminDeleteUsageAdjustment(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, ok := parsePathInt64(r, "id")
	if !ok {
		writeError(w, http.StatusBadRequest, "无效的校准记录 ID")
		return
	}
	if err := s.store.DeleteUsageAdjustmentContext(r.Context(), auth.CarpoolID, id); err != nil {
		if errors.Is(err, storage.ErrAdjustmentNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "删除用量校准记录失败")
		return
	}
	s.triggerAsyncCheck(auth.CarpoolID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
