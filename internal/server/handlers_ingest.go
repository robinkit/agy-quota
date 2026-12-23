package server

import (
	"net/http"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

type ingestRequest struct {
	AgentVersion         string                          `json:"agent_version"`
	AgentOS              string                          `json:"agent_os"`
	Usage                []scanner.UsageRecord           `json:"usage"`
	RateLimits           []scanner.RateLimitRecord       `json:"rate_limits"`
	OfficialQuotas       []storage.OfficialQuotaSnapshot `json:"official_quotas,omitempty"`
	DetectedAccountMatch *bool                           `json:"detected_account_match,omitempty"`
	MatchedAccountMask   string                          `json:"matched_account_mask,omitempty"`
	FilteredCount        int                             `json:"filtered_count,omitempty"`
	Paused               bool                            `json:"paused,omitempty"`
}

// resolveMemberFilterAccounts 纯家庭组模式：每个成员的采集器自动以自己的 member.Email 作为本地 AGY 过滤白名单。
func resolveMemberFilterAccounts(member *storage.Member) []string {
	if member != nil {
		if email := scanner.NormalizeEmail(member.Email); email != "" {
			return []string{email}
		}
	}
	return []string{}
}

func (s *Server) handleAgentConfig(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool) {
	settings, err := s.store.GetCarpoolAccountFilter(cp.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取车队配置失败")
		return
	}
	effectiveAccounts := resolveMemberFilterAccounts(member)
	effectiveRaw := scanner.FormatBoundAccounts(effectiveAccounts)

	writeJSON(w, http.StatusOK, map[string]any{
		"carpool_id":                cp.ID,
		"carpool_name":              cp.Name,
		"member_name":               member.Name,
		"member_email":              member.Email,
		"member_role":               member.Role,
		"bound_accounts":            effectiveAccounts,
		"bound_accounts_raw":        effectiveRaw,
		"bound_accounts_configured": len(effectiveAccounts) > 0,
		"strict_account_match":      settings.StrictAccountMatch,
		"updated_at":                settings.UpdatedAt,
	})
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool) {
	var req ingestRequest
	if status, msg := decodeJSONWithLimit(w, r, maxIngestBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if len(req.Usage) > maxIngestBatchItems || len(req.RateLimits) > maxIngestBatchItems {
		writeError(w, http.StatusRequestEntityTooLarge, "单批上报记录数超过上限（最多 500 条）")
		return
	}
	if len(req.OfficialQuotas) > 16 {
		writeError(w, http.StatusRequestEntityTooLarge, "单批官方配额快照数超过上限")
		return
	}

	accSettings, _ := s.store.GetCarpoolAccountFilter(cp.ID)
	effectiveAccounts := resolveMemberFilterAccounts(member)
	effectiveRaw := scanner.FormatBoundAccounts(effectiveAccounts)

	matchStatus := ""
	switch {
	case req.Paused:
		matchStatus = "paused"
	case len(effectiveAccounts) == 0:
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
	_ = s.store.UpdateHeartbeatWithAccountStatus(cp.ID, member.ID, req.AgentVersion, req.AgentOS, matchStatus, matchedMask, req.FilteredCount)

	usageInserted, err := s.store.IngestUsageEvents(cp.ID, member.ID, req.Usage)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "写入用量记录失败")
		return
	}

	var rlInserted int
	if len(req.RateLimits) > 0 {
		prices, _ := s.store.ListPricing(cp.ID)
		catalog := pricing.NewCatalog(prices)
		rlInserted, err = s.store.IngestRateLimitEvents(cp.ID, member.ID, req.RateLimits, func(pool string, at time.Time) (float64, float64) {
			return s.computePoolWindowCost(cp.ID, catalog, pool, at.Add(-5*time.Hour), at),
				s.computePoolWindowCost(cp.ID, catalog, pool, at.Add(-7*24*time.Hour), at)
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "写入限流事件失败")
			return
		}
	}

	officialUpdated := 0
	if len(req.OfficialQuotas) > 0 {
		if n, qErr := s.store.UpsertOfficialQuotaSnapshots(cp.ID, member.ID, req.OfficialQuotas, s.nowFunc()); qErr == nil {
			officialUpdated = n
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"carpool_name":           cp.Name,
		"member_name":            member.Name,
		"member_email":           member.Email,
		"usage_inserted":         usageInserted,
		"rate_limits_inserted":   rlInserted,
		"official_quotas_updated": officialUpdated,
		"agent_config": map[string]any{
			"member_email":              member.Email,
			"bound_accounts":            effectiveAccounts,
			"bound_accounts_raw":        effectiveRaw,
			"bound_accounts_configured": len(effectiveAccounts) > 0,
			"strict_account_match":      accSettings.StrictAccountMatch,
			"updated_at":                accSettings.UpdatedAt,
		},
	})
}

func (s *Server) computePoolWindowCost(carpoolID int64, catalog *pricing.Catalog, pool string, startUTC, endUTC time.Time) float64 {
	events, err := s.store.QueryUsageEventsSince(carpoolID, startUTC, endUTC)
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
