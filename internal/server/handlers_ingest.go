package server

import (
	"net/http"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type ingestRequest struct {
	AgentVersion         string                    `json:"agent_version"`
	AgentOS              string                    `json:"agent_os"`
	Usage                []scanner.UsageRecord     `json:"usage"`
	RateLimits           []scanner.RateLimitRecord `json:"rate_limits"`
	DetectedAccountMatch *bool                     `json:"detected_account_match,omitempty"`
	MatchedAccountMask   string                    `json:"matched_account_mask,omitempty"`
	FilteredCount        int                       `json:"filtered_count,omitempty"`
	Paused               bool                      `json:"paused,omitempty"`
}

func (s *Server) handleAgentConfig(w http.ResponseWriter, r *http.Request, member *storage.Member) {
	settings, err := s.store.GetAccountFilterSettings()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取账号绑定配置失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bound_accounts":       settings.BoundAccounts,
		"bound_accounts_raw":   settings.BoundAccountsRaw,
		"strict_account_match": settings.StrictAccountMatch,
		"updated_at":           settings.UpdatedAt,
		"member_name":          member.Name,
	})
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request, member *storage.Member) {
	var req ingestRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "上报数据格式无效")
		return
	}

	accSettings, _ := s.store.GetAccountFilterSettings()
	matchStatus := ""
	switch {
	case req.Paused:
		matchStatus = "paused"
	case len(accSettings.BoundAccounts) == 0:
		matchStatus = "unfiltered"
	case req.DetectedAccountMatch != nil && *req.DetectedAccountMatch:
		matchStatus = "matched"
	case req.DetectedAccountMatch != nil && !*req.DetectedAccountMatch:
		matchStatus = "mismatched"
	}
	matchedMask := ""
	if matchStatus == "matched" {
		matchedMask = req.MatchedAccountMask
	}
	_ = s.store.UpdateHeartbeatWithAccountStatus(member.ID, req.AgentVersion, req.AgentOS, matchStatus, matchedMask, req.FilteredCount)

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
		"agent_config": map[string]any{
			"bound_accounts":       accSettings.BoundAccounts,
			"bound_accounts_raw":   accSettings.BoundAccountsRaw,
			"strict_account_match": accSettings.StrictAccountMatch,
			"updated_at":           accSettings.UpdatedAt,
		},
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
