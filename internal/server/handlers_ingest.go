package server

import (
	"net/http"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type ingestRequest struct {
	AgentVersion string                    `json:"agent_version"`
	AgentOS      string                    `json:"agent_os"`
	Usage        []scanner.UsageRecord     `json:"usage"`
	RateLimits   []scanner.RateLimitRecord `json:"rate_limits"`
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request, member *storage.Member) {
	var req ingestRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "上报数据格式无效")
		return
	}

	_ = s.store.UpdateHeartbeat(member.ID, req.AgentVersion, req.AgentOS)

	usageInserted, err := s.store.IngestUsageEvents(member.ID, req.Usage)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "写入用量记录失败")
		return
	}

	// 计算自动 429 事件发生时刻的全队 5h / 7d 消耗快照。
	var rlInserted int
	if len(req.RateLimits) > 0 {
		prices, _ := s.store.ListPricing()
		catalog := pricing.NewCatalog(prices)
		rlInserted, err = s.store.IngestRateLimitEvents(member.ID, req.RateLimits, func(pool string, at time.Time) (float64, float64) {
			return s.computePoolWindowCost(catalog, pool, at.Add(-5*time.Hour), at),
				s.computePoolWindowCost(catalog, pool, at.Add(-7*24*time.Hour), at)
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "写入限流事件失败")
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                   true,
		"member_name":          member.Name,
		"usage_inserted":       usageInserted,
		"rate_limits_inserted": rlInserted,
	})
}

func (s *Server) computePoolWindowCost(catalog *pricing.Catalog, pool string, startUTC, endUTC time.Time) float64 {
	events, err := s.store.QueryUsageEventsSince(startUTC, endUTC)
	if err != nil {
		return 0
	}
	var total float64
	for _, ev := range events {
		rp := catalog.Resolve(ev.Model)
		if pool != "" && pool != pricing.PoolUnknown && pool != pricing.PoolAll && rp.Pool != pool {
			continue
		}
		total += pricing.CalcCostUSD(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, rp)
	}
	return round4(total)
}
