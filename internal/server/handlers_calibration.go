package server

import (
	"net/http"
	"strconv"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type createCalibrationRequest struct {
	Pool            string  `json:"pool"`
	WindowType      string  `json:"window_type"`
	Note            string  `json:"note"`
	Adopt           bool    `json:"adopt"`
	OverrideCostUSD float64 `json:"override_cost_usd"`
}

func (s *Server) handleCreateCalibration(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	var req createCalibrationRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if req.WindowType != "5h" && req.WindowType != "7d" {
		writeError(w, http.StatusBadRequest, "窗口类型仅支持 5h 或 7d")
		return
	}
	pool := pricing.NormalizePool(req.Pool)
	now := s.nowFunc()

	source := "manual_button"
	var totalCost float64

	if req.OverrideCostUSD > 0 {
		if !auth.CanManageCarpool {
			writeError(w, http.StatusForbidden, "仅车主或站长可手动覆盖指定金额")
			return
		}
		source = "manual_override"
		totalCost = req.OverrideCostUSD
	} else {
		prices, err := s.store.ListPricing(auth.CarpoolID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "加载模型单价失败")
			return
		}
		catalog := pricing.NewCatalog(prices)
		start := now.Add(-5 * time.Hour)
		if req.WindowType == "7d" {
			start = now.Add(-7 * 24 * time.Hour)
		}
		totalCost = s.computePoolWindowCost(auth.CarpoolID, catalog, pool, start, now)
		if totalCost <= 0 {
			writeError(w, http.StatusBadRequest, "该池子在当前窗口内暂无消耗数据，无法自动抓取容量快照")
			return
		}
	}

	actorID := int64(0)
	actorName := "站长"
	if auth.Member != nil {
		actorID = auth.Member.ID
		actorName = auth.Member.Name
	}

	cal, err := s.store.AddCalibration(auth.CarpoolID, storage.PoolCalibration{
		Pool:           pool,
		WindowType:     req.WindowType,
		TotalCostUSD:   round2(totalCost),
		Source:         source,
		ReportedBy:     actorID,
		ReportedByName: actorName,
		Note:           req.Note,
		Adopted:        req.Adopt,
		CreatedAt:      now.Format(time.RFC3339),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"calibration": cal,
	})
}

type adoptRateLimitRequest struct {
	WindowType string `json:"window_type"`
	Pool       string `json:"pool"`
}

func (s *Server) handleAdoptRateLimit(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "限流事件 ID 无效")
		return
	}
	var req adoptRateLimitRequest
	if status, msg := decodeJSONWithLimit(w, r, maxJSONBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if req.WindowType != "5h" && req.WindowType != "7d" {
		writeError(w, http.StatusBadRequest, "窗口类型仅支持 5h 或 7d")
		return
	}

	ev, err := s.store.GetRateLimitEventByID(auth.CarpoolID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询限流事件失败")
		return
	}
	if ev == nil {
		writeError(w, http.StatusNotFound, "限流事件不存在或不属于当前车队")
		return
	}

	pool := req.Pool
	if pool == "" || pool == pricing.PoolUnknown {
		pool = ev.Pool
	}
	pool = pricing.NormalizePool(pool)

	cost := ev.TotalCost5hUSD
	if req.WindowType == "7d" {
		cost = ev.TotalCost7dUSD
	}
	if cost <= 0 {
		prices, _ := s.store.ListPricing(auth.CarpoolID)
		catalog := pricing.NewCatalog(prices)
		at, err := time.Parse(time.RFC3339, ev.CreatedAt)
		if err != nil {
			at = s.nowFunc()
		}
		start := at.Add(-5 * time.Hour)
		if req.WindowType == "7d" {
			start = at.Add(-7 * 24 * time.Hour)
		}
		cost = s.computePoolWindowCost(auth.CarpoolID, catalog, pool, start, at)
	}
	if cost <= 0 {
		writeError(w, http.StatusBadRequest, "该限流时刻对应窗口消耗为 0，无法采纳为容量基准")
		return
	}

	actorID := int64(0)
	actorName := "站长"
	if auth.Member != nil {
		actorID = auth.Member.ID
		actorName = auth.Member.Name
	}

	cal, err := s.store.AddCalibration(auth.CarpoolID, storage.PoolCalibration{
		Pool:           pool,
		WindowType:     req.WindowType,
		TotalCostUSD:   round2(cost),
		Source:         "auto_429",
		ReportedBy:     actorID,
		ReportedByName: actorName,
		Note:           "采纳自成员 " + ev.MemberName + " 触发的自动 429 事件",
		Adopted:        true,
		CreatedAt:      s.nowFunc().Format(time.RFC3339),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.store.MarkRateLimitAdopted(auth.CarpoolID, id, req.WindowType)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"calibration": cal,
	})
}
