package server

import (
	"github.com/agy-quota/agy-quota/internal/guard"
	"net/http"

	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

// ingestRequest 通过标准 json.NewDecoder 解析（不开启 DisallowUnknownFields），
// 确保旧版 v0.4.x/v0.5.x 客户端附带已废弃的 rate_limits 字段时依然 200 OK 平滑同步用量。
type ingestRequest struct {
	AgentVersion         string                          `json:"agent_version"`
	AgentOS              string                          `json:"agent_os"`
	DeviceID             string                          `json:"device_id,omitempty"`
	Usage                []scanner.UsageRecord           `json:"usage"`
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

func (s *Server) handleAgentConfig(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool, _ int64) {
	var memberQuotas []guard.MemberQuotaSummary
	var ruleStatuses []guard.RuleStatus
	if s.engine != nil {
		if rep, err := s.engine.EvaluateCarpool(cp.ID, "7d"); err == nil {
			for _, me := range rep.Members {
				if me.Member.ID == member.ID {
					memberQuotas = me.Quotas
					ruleStatuses = me.RuleStatuses
					break
				}
			}
		}
	}
	settings, err := s.store.GetCarpoolAccountFilter(cp.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取车队配置失败")
		return
	}
	effectiveAccounts := resolveMemberFilterAccounts(member)
	effectiveRaw := scanner.FormatBoundAccounts(effectiveAccounts)

	writeJSON(w, http.StatusOK, map[string]any{
		"member_quotas": memberQuotas, "rule_statuses": ruleStatuses, "carpool_id": cp.ID,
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

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request, member *storage.Member, cp *storage.Carpool, tokenID int64) {
	var req ingestRequest
	if status, msg := decodeJSONWithLimit(w, r, maxIngestBodyBytes, &req); status != 0 {
		writeError(w, status, msg)
		return
	}
	if len(req.Usage) > maxIngestBatchItems {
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

	usageInserted, err := s.store.IngestUsageEvents(cp.ID, member.ID, req.Usage)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "写入用量记录失败")
		return
	}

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
	_ = s.store.RecordTokenHeartbeat(
		cp.ID,
		member.ID,
		tokenID,
		req.DeviceID,
		req.AgentVersion,
		req.AgentOS,
		matchStatus,
		matchedMask,
		req.DetectedAccountMatch,
		len(req.Usage) > 0,
		req.FilteredCount,
		s.nowFunc(),
	)

	officialUpdated := 0

	for _, q := range req.OfficialQuotas {
		q.Source = storage.QuotaSourceCLI
		res, err := s.store.UpsertOfficialQuotaSnapshotDetailed(cp.ID, member.ID, q, s.nowFunc(), storage.QuotaSnapshotUpsertOptions{})
		if err != nil {
			continue
		}
		officialUpdated++
		if res.AutoResetTriggered {
			go s.engine.NotifyPoolOfficialReset(cp.ID, q.BucketID, res.PrevRemainingFraction*100, res.NewRemainingFraction*100, res.DetectedResetAt)
		}
	}
	s.triggerAsyncCheck(cp.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                      true,
		"carpool_name":            cp.Name,
		"member_name":             member.Name,
		"member_email":            member.Email,
		"usage_inserted":          usageInserted,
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
