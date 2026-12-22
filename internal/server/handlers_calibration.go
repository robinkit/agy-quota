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

func (s *Server) handleCreateCalibration(w http.ResponseWriter, r *http.Request, member *storage.Member) {
	var req createCalibrationRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "校准参数格式无效")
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
		if member.Role != "admin" {
			writeError(w, http.StatusForbidden, "仅管理员可手动覆盖指定金额")
			return
		}
		source = "manual_override"
		totalCost = req.OverrideCostUSD
	} else {
		prices, err := s.store.ListPricing()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "加载模型单价失败")
			return
		}
		catalog := pricing.NewCatalog(prices)
		start := now.Add(-5 * time.Hour)
		if req.WindowType == "7d" {
			start = now.Add(-7 * 24 * time.Hour)
		}
		totalCost = s.computePoolWindowCost(catalog, pool, start, now)
		if totalCost <= 0 {
			writeError(w, http.StatusBadRequest, "该池子在当前窗口内暂无消耗数据，无法自动抓取容量快照")
			return
		}
	}

	cal, err := s.store.AddCalibration(storage.PoolCalibration{
		Pool:           pool,
		WindowType:     req.WindowType,
		TotalCostUSD:   round2(totalCost),
		Source:         source,
		ReportedBy:     member.ID,
		ReportedByName: member.Name,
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

func (s *Server) handleAdoptRateLimit(w http.ResponseWriter, r *http.Request, member *storage.Member) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "限流事件 ID 无效")
		return
	}
	var req adoptRateLimitRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "参数格式无效")
		return
	}
	if req.WindowType != "5h" && req.WindowType != "7d" {
		writeError(w, http.StatusBadRequest, "窗口类型仅支持 5h 或 7d")
		return
	}

	ev, err := s.store.GetRateLimitEventByID(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询限流事件失败")
		return
	}
	if ev == nil {
		writeError(w, http.StatusNotFound, "限流事件不存在")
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
	// 如果当时快照是 unknown 池子导致为 0，则按事件发生时间重算目标池子的窗口总消耗。
	if cost <= 0 {
		prices, _ := s.store.ListPricing()
		catalog := pricing.NewCatalog(prices)
		at, err := time.Parse(time.RFC3339, ev.CreatedAt)
		if err != nil {
			at = s.nowFunc()
		}
		start := at.Add(-5 * time.Hour)
		if req.WindowType == "7d" {
			start = at.Add(-7 * 24 * time.Hour)
		}
		cost = s.computePoolWindowCost(catalog, pool, start, at)
	}
	if cost <= 0 {
		writeError(w, http.StatusBadRequest, "该限流时刻对应窗口消耗为 0，无法采纳为容量基准")
		return
	}

	cal, err := s.store.AddCalibration(storage.PoolCalibration{
		Pool:           pool,
		WindowType:     req.WindowType,
		TotalCostUSD:   round2(cost),
		Source:         "auto_429",
		ReportedBy:     member.ID,
		ReportedByName: member.Name,
		Note:           "采纳自成员 " + ev.MemberName + " 触发的自动 429 事件",
		Adopted:        true,
		CreatedAt:      s.nowFunc().Format(time.RFC3339),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.store.MarkRateLimitAdopted(id, req.WindowType)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"calibration": cal,
	})
}
