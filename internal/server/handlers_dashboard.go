package server

import (
	"github.com/agy-quota/agy-quota/internal/guard"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
)

// ModelBreakdown 描述某个模型在当前窗口的统计指标。
type ModelBreakdown struct {
	Model           string  `json:"model"`
	Pool            string  `json:"pool"`
	CostUSD         float64 `json:"cost_usd"`
	InputTokens     int64   `json:"input_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	EventCount      int     `json:"event_count"`
	Unconfigured    bool    `json:"unconfigured"`
}

// MemberCard 描述看板中每位拼车成员的配额消耗进度、邮箱与设备状态。
type MemberCard struct {
	ID                  int64                      `json:"id"`
	Name                string                     `json:"name"`
	Email               string                     `json:"email,omitempty"`
	EmailMask           string                     `json:"email_mask,omitempty"`
	DeviceCount         int                        `json:"device_count"`
	IsSelf              bool                       `json:"is_self"`
	Role                string                     `json:"role"`
	Enabled             bool                       `json:"enabled"`
	ShareWeight         float64                    `json:"share_weight"`
	SharePct            float64                    `json:"share_pct"`
	QuotaCapUSD         float64                    `json:"quota_cap_usd"`
	EffectiveCapUSD     float64                    `json:"effective_cap_usd"`
	EffectiveCapSource  string                     `json:"effective_cap_source"`
	EffectiveUsedPct    float64                    `json:"effective_used_pct"`
	ReferenceCapUSD     float64                    `json:"reference_cap_usd"`
	CostUSD             float64                    `json:"cost_usd"`
	TeamSharePct        float64                    `json:"team_share_pct"`
	QuotaUsagePct       float64                    `json:"quota_usage_pct"`
	QuotaStatus         string                     `json:"quota_status"`
	InputTokens         int64                      `json:"input_tokens"`
	CacheReadTokens     int64                      `json:"cache_read_tokens"`
	OutputTokens        int64                      `json:"output_tokens"`
	CacheHitRate        float64                    `json:"cache_hit_rate"`
	EventCount          int                        `json:"event_count"`
	HeartbeatStatus     string                     `json:"heartbeat_status"`
	LastHeartbeatAt     string                     `json:"last_heartbeat_at"`
	AgentVersion        string                     `json:"agent_version"`
	AgentOS             string                     `json:"agent_os"`
	AccountMatchStatus  string                     `json:"account_match_status"`
	AccountMasked       string                     `json:"account_masked"`
	FilteredCount       int                        `json:"filtered_count"`
	Models              []ModelBreakdown           `json:"models"`
	Note                string                     `json:"note"`
	TGUserID            string                     `json:"tg_user_id,omitempty"`
	TGBound             bool                       `json:"tg_bound"`
	ShareGeminiPct      float64                    `json:"share_gemini_pct"`
	Share3PPct          float64                    `json:"share_3p_pct"`
	ManualAdjustmentUSD float64                    `json:"manual_adjustment_usd"`
	GeminiAdjustmentUSD float64                    `json:"gemini_adjustment_usd"`
	ClaudeAdjustmentUSD float64                    `json:"claude_adjustment_usd"`
	Quotas              []guard.MemberQuotaSummary `json:"quotas"`
	RuleStatuses        []guard.RuleStatus         `json:"rule_statuses"`
}

const (
	// minImpliedPoolUsedFrac 表示启用官方实测满池反推（implied_pool_usd -> effective_cap_usd）的最小已用比例门槛（5%）。
	// 低于 5% 时分母极小、波动失真严重，自动回退到静态参考池。
	minImpliedPoolUsedFrac = 0.05
)

// PoolSummary 描述单个配额池的窗口消耗、官方实时快照与参考/反推容量基准。
type PoolSummary struct {
	Pool                 string   `json:"pool"`
	Label                string   `json:"label"`
	CostUSD              float64  `json:"cost_usd"`
	CapUSD               float64  `json:"cap_usd"`
	ReferenceCapUSD      float64  `json:"reference_cap_usd"`
	EffectiveCapUSD      float64  `json:"effective_cap_usd"`
	CapSource            string   `json:"cap_source"`
	UsagePctOfCap        float64  `json:"usage_pct_of_cap"`
	EventCount           int      `json:"event_count"`
	Cap5hUSD             float64  `json:"cap_5h_usd"`
	Cap7dUSD             float64  `json:"cap_7d_usd"`
	OfficialAvailable    bool     `json:"official_available"`
	OfficialRemainingPct *float64 `json:"official_remaining_pct,omitempty"`
	OfficialUsedPct      *float64 `json:"official_used_pct,omitempty"`
	OfficialResetAt      string   `json:"official_reset_at,omitempty"`
	OfficialObservedAt   string   `json:"official_observed_at,omitempty"`
	ImpliedPoolUSD       *float64 `json:"implied_pool_usd,omitempty"`
	QuotaSource          string   `json:"quota_source"`
	WindowStart          string   `json:"window_start,omitempty"`
	WindowEnd            string   `json:"window_end,omitempty"`
	CycleStartOverride   string   `json:"cycle_start_override"`
	EffectiveCycleStart  string   `json:"effective_cycle_start"`
	CycleStartIsOverride bool     `json:"cycle_start_is_override"`
	ImpliedPoolLowSample bool     `json:"implied_pool_low_sample"`
	Cap30dUSD            float64  `json:"cap_30d_usd"`
	CapConfidence        string   `json:"cap_confidence"`
	CalibratedSamplePct  float64  `json:"calibrated_sample_pct"`
	LearnedCapUSD        float64  `json:"learned_cap_usd"`
	ManualAdjustmentUSD  float64  `json:"manual_adjustment_usd"`
	UnreportedGapPct     float64  `json:"unreported_gap_pct"`
	CycleResetAt         string   `json:"cycle_reset_at"`
	CycleResetReason     string   `json:"cycle_reset_reason"`
}

// CarpoolMemberOption 描述顶栏“我的身份”下拉菜单中的可选成员项。
type CarpoolMemberOption struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

// TrendBucket 描述趋势图单个时间桶（按小时或按自然日）。
type TrendBucket struct {
	Label           string             `json:"label"`
	TotalCostUSD    float64            `json:"total_cost_usd"`
	GeminiCostUSD   float64            `json:"gemini_cost_usd"`
	ClaudeGPTCostUS float64            `json:"claude_gpt_cost_usd"`
	ByMember        map[string]float64 `json:"by_member"`
}

// TeamSummary 汇总全队 20x 总池子指标（单池筛选时透出该池官方字段，全部合并视图中双池各自独立展示）。
type TeamSummary struct {
	TotalCostUSD         float64                `json:"total_cost_usd"`
	PoolCapUSD           float64                `json:"pool_cap_usd"`
	EffectivePoolCapUSD  float64                `json:"effective_pool_cap_usd"`
	EffectiveCapSource   string                 `json:"effective_cap_source"`
	CapLabel             string                 `json:"cap_label"`
	UsagePctOfCap        float64                `json:"usage_pct_of_cap"`
	OfficialAvailable    bool                   `json:"official_available"`
	OfficialRemainingPct *float64               `json:"official_remaining_pct,omitempty"`
	OfficialUsedPct      *float64               `json:"official_used_pct,omitempty"`
	OfficialResetAt      string                 `json:"official_reset_at,omitempty"`
	OfficialObservedAt   string                 `json:"official_observed_at,omitempty"`
	ImpliedPoolUSD       *float64               `json:"implied_pool_usd,omitempty"`
	QuotaSource          string                 `json:"quota_source"`
	InputTokens          int64                  `json:"input_tokens"`
	CacheReadTokens      int64                  `json:"cache_read_tokens"`
	OutputTokens         int64                  `json:"output_tokens"`
	CacheHitRate         float64                `json:"cache_hit_rate"`
	EventCount           int                    `json:"event_count"`
	EnabledMembers       int                    `json:"enabled_members"`
	Pools                map[string]PoolSummary `json:"pools"`
	WarnRules            int                    `json:"warn_rules"`
	CriticalRules        int                    `json:"critical_rules"`
	OnlineMembers        int                    `json:"online_members"`
	TotalDevices         int                    `json:"total_devices"`
}

// DashboardAccountFilter 描述展示在看板上的家庭组账号过滤策略（按各成员本人邮箱过滤 + 严格模式开关）。
type DashboardAccountFilter struct {
	StrictAccountMatch bool   `json:"strict_account_match"`
	UpdatedAt          string `json:"updated_at"`
}

// DashboardResponse 为主看板完整响应体。
type DashboardResponse struct {
	Window             string                         `json:"window"`
	Pool               string                         `json:"pool"`
	WindowStart        string                         `json:"window_start"`
	WindowEnd          string                         `json:"window_end"`
	Timezone           string                         `json:"timezone"`
	Role               string                         `json:"role"`
	IsOwner            bool                           `json:"is_owner"`
	CanManageCarpool   bool                           `json:"can_manage_carpool"`
	Carpool            *storage.Carpool               `json:"carpool"`
	CurrentMember      *storage.Member                `json:"current_member,omitempty"`
	CarpoolMembers     []CarpoolMemberOption          `json:"carpool_members"`
	AccountFilter      DashboardAccountFilter         `json:"account_filter"`
	Team               TeamSummary                    `json:"team"`
	Members            []MemberCard                   `json:"members"`
	Models             []ModelBreakdown               `json:"models"`
	UnconfiguredModels []string                       `json:"unconfigured_models"`
	Trend              []TrendBucket                  `json:"trend"`
	PoolSettings       map[string]storage.PoolSetting `json:"pool_settings"`
	PlanName           string                         `json:"plan_name"`
	PlanSource         string                         `json:"plan_source"`
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request, auth *AuthContext) {
	targetCarpoolID := auth.CarpoolID
	targetCarpool := auth.Carpool

	// 严格防跨车越权：非站长请求其他 carpool_id 一律 403。
	if qCP := r.URL.Query().Get("carpool_id"); qCP != "" {
		reqID, err := strconv.ParseInt(qCP, 10, 64)
		if err != nil || reqID <= 0 {
			writeError(w, http.StatusBadRequest, "车队 ID 无效")
			return
		}
		if reqID != auth.CarpoolID {
			if !auth.IsOwner {
				writeError(w, http.StatusForbidden, "无权访问其他车队的数据")
				return
			}
			cp, err := s.store.GetCarpoolByID(reqID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "读取目标车队失败")
				return
			}
			if cp == nil {
				writeError(w, http.StatusNotFound, "目标车队不存在")
				return
			}
			targetCarpoolID = cp.ID
			targetCarpool = cp
		}
	}

	window := r.URL.Query().Get("window")
	switch window {
	case "5h", "7d", "today", "30d":
	default:
		window = "7d"
	}
	poolFilter := r.URL.Query().Get("pool")
	switch poolFilter {
	case pricing.PoolAll, pricing.PoolGemini, pricing.PoolClaudeGPT:
	default:
		poolFilter = pricing.PoolAll
	}

	report, err := s.engine.EvaluateCarpool(targetCarpoolID, window)
	if err != nil {
		writeError(w, 500, "评估车队额度失败")
		return
	}
	evaluations := make(map[int64]guard.MemberEvaluation, len(report.Members))
	var online, devices, warns, critical int
	for _, me := range report.Members {
		evaluations[me.Member.ID] = me
		if me.Online {
			online++
		}
		for _, r := range me.RuleStatuses {
			if poolFilter != pricing.PoolAll && r.Pool != pricing.PoolAll && r.Pool != poolFilter {
				continue
			}
			switch r.Status {
			case "warn":
				warns++
			case "critical":
				critical++
			}
		}
	}
	nowUTC := s.nowFunc()
	startUTC, endUTC, capLabel := s.resolveWindowRange(window, nowUTC)

	members, err := s.store.ListMembersByCarpoolAt(targetCarpoolID, nowUTC)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "加载成员列表失败")
		return
	}
	prices, err := s.store.ListPricing(targetCarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "加载模型单价表失败")
		return
	}
	catalog := pricing.NewCatalog(prices)

	poolSettings, err := s.store.ListPoolSettings(targetCarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "加载池容量配置失败")
		return
	}
	officialSnapshots, err := s.store.ListOfficialQuotaSnapshots(targetCarpoolID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "加载官方配额快照失败")
		return
	}

	// 计算每个配额池的实际统计窗口与官方快照状态（有新鲜官方快照且 reset_time 有效时直接对齐官方周期；手填无 reset_time 时回退常规窗口但仍展示官方剩余与实时计算额度；7d 窗口支持站长按池独立手动校准起算时间）。
	type poolEffectiveWindow struct {
		start                time.Time
		end                  time.Time
		hasResetTime         bool
		resetTime            time.Time
		officialAvail        bool
		remainingFrac        float64
		usedFrac             float64
		officialResetAt      string
		officialObserved     string
		quotaSource          string
		aligned              bool
		cycleStartIsOverride bool
	}
	poolWindows := make(map[string]poolEffectiveWindow, 2)
	queryStart := startUTC
	queryEnd := endUTC

	for _, pKey := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		pw := poolEffectiveWindow{
			start:       startUTC,
			end:         endUTC,
			quotaSource: "static_reference",
		}
		if bucketID, winDur, ok := resolveOfficialBucketForPool(pKey, window); ok {
			if snap, exists := officialSnapshots[bucketID]; exists {
				if obsTime, parseErr := parseDashboardRFC3339(snap.ObservedAt); parseErr == nil {
					obsUTC := obsTime.UTC()
					age := nowUTC.Sub(obsUTC)
					if age <= 24*time.Hour && age >= -10*time.Minute {
						rf := snap.RemainingFraction
						if rf < 0 {
							rf = 0
						} else if rf > 1 {
							rf = 1
						}
						qSource := "official_agy_usage"
						if snap.Source == storage.QuotaSourceTG || strings.EqualFold(strings.TrimSpace(snap.Source), "manual") {
							qSource = "manual_official"
						}
						if snap.ResetTime != "" {
							if resetTime, rErr := parseDashboardRFC3339(snap.ResetTime); rErr == nil {
								resetUTC := resetTime.UTC()
								if resetUTC.After(nowUTC) {
									pw.officialAvail = true
									pw.remainingFrac = rf
									pw.usedFrac = 1.0 - rf
									pw.officialResetAt = resetUTC.Format(time.RFC3339)
									pw.officialObserved = obsUTC.Format(time.RFC3339)
									pw.quotaSource = qSource
									pw.start = resetUTC.Add(-winDur)
									pw.end = resetUTC
									pw.hasResetTime = true
									pw.resetTime = resetUTC
									pw.aligned = true
								} else if nowUTC.Sub(resetUTC) < winDur && !obsUTC.After(resetUTC) && !resetUTC.After(obsUTC.Add(winDur+storage.MaxSnapshotSkew)) {
									// 官方重置时刻刚过、等待下次快照同步期间，先以该 reset_time 为新周期起点，避免拉回旧周期消费。
									pw.start = resetUTC
									pw.aligned = true
								}
							}
						} else if rf >= 1.0-1e-9 || qSource == "manual_official" {
							// 尚未消耗（remaining_fraction == 1 且无 reset_time）或网页手填未指定重置时间：
							// 窗口回退常规 7d/5h，同时展示官方剩余百分比并在已用≥5%时反推实时计算额度。
							pw.officialAvail = true
							pw.remainingFrac = rf
							pw.usedFrac = 1.0 - rf
							pw.officialObserved = obsUTC.Format(time.RFC3339)
							pw.quotaSource = qSource
						}
					}
				}
			}
		}

		// 仅对 7d 窗口按池应用站长手动校准的起算时间（5h / today / 30d 保持完整历史不受影响）。
		// 仅当 baseStart < override <= now（且若有有效 reset_time 则 override < reset_time）时生效，进入下个自然周期自动失效。
		if window == "7d" {
			if rawOverride := strings.TrimSpace(poolSettings[pKey].CycleStartOverride); rawOverride != "" {
				if ovTime, ovErr := parseDashboardRFC3339(rawOverride); ovErr == nil {
					ovUTC := ovTime.UTC()
					baseStart := pw.start
					if ovUTC.After(baseStart) && !ovUTC.After(nowUTC) && (!pw.hasResetTime || ovUTC.Before(pw.resetTime)) {
						pw.start = ovUTC
						pw.cycleStartIsOverride = true
						pw.aligned = true
					}
				}
			}
		}

		gp := report.AllPoolSummaries[pKey][window]
		if at, e := parseDashboardRFC3339(gp.CycleResetAt); e == nil && !at.Before(pw.start) && !at.After(nowUTC) {
			pw.start = at
			pw.aligned = true
			pw.cycleStartIsOverride = false
		}
		poolWindows[pKey] = pw
		if pw.start.Before(queryStart) {
			queryStart = pw.start
		}
		if pw.end.After(queryEnd) {
			queryEnd = pw.end
		}
	}

	// 单池筛选时将响应的窗口起止与趋势图范围对齐到该池官方周期。
	displayStartUTC := startUTC
	displayEndUTC := endUTC
	if poolFilter == pricing.PoolGemini || poolFilter == pricing.PoolClaudeGPT {
		if pw, ok := poolWindows[poolFilter]; ok && pw.aligned {
			displayStartUTC = pw.start
			displayEndUTC = nowUTC
			if pw.end.Before(displayEndUTC) {
				displayEndUTC = pw.end
			}
		}
	}

	events, err := s.store.QueryUsageEventsSince(targetCarpoolID, queryStart, queryEnd)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询用量记录失败")
		return
	}

	// 计算启用成员总权重（按当前在车所有启用成员动态均摊，如 2 人各 50%、4 人各 25%、5 人各 20%）。
	var totalWeight float64
	enabledCount := 0
	memberByID := make(map[int64]storage.Member, len(members))
	carpoolMemberOpts := make([]CarpoolMemberOption, 0, len(members))
	for _, m := range members {
		devices += m.DeviceCount
		memberByID[m.ID] = m
		if m.Enabled {
			wgt := m.ShareWeight
			if wgt <= 0 {
				wgt = 1.0
			}
			totalWeight += wgt
			enabledCount++
			carpoolMemberOpts = append(carpoolMemberOpts, CarpoolMemberOption{
				ID:    m.ID,
				Name:  m.Name,
				Email: m.Email,
				Role:  m.Role,
			})
		}
	}
	if totalWeight <= 0 {
		totalWeight = 1.0
	}

	poolSummaries := make(map[string]PoolSummary, 2)
	for _, pKey := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		ps := poolSettings[pKey]
		capVal := resolvePoolCapForWindow(ps, window)
		pw := poolWindows[pKey]
		gp := report.AllPoolSummaries[pKey][window]
		summary := PoolSummary{
			Cap30dUSD: ps.Cap30dUSD, CapConfidence: gp.CapConfidence, CalibratedSamplePct: gp.CalibratedSamplePct, LearnedCapUSD: gp.LearnedCapUSD, ManualAdjustmentUSD: gp.ManualAdjustmentUSD, UnreportedGapPct: gp.UnreportedGapPct, CycleResetAt: gp.CycleResetAt, CycleResetReason: gp.CycleResetReason,
			Pool:                 pKey,
			Label:                pricing.PoolDisplayName(pKey),
			CapUSD:               round2(capVal),
			ReferenceCapUSD:      round2(capVal),
			Cap5hUSD:             ps.Cap5hUSD,
			Cap7dUSD:             ps.Cap7dUSD,
			QuotaSource:          "static_reference",
			WindowStart:          pw.start.UTC().Format(time.RFC3339),
			WindowEnd:            pw.end.UTC().Format(time.RFC3339),
			CycleStartOverride:   strings.TrimSpace(ps.CycleStartOverride),
			EffectiveCycleStart:  pw.start.UTC().Format(time.RFC3339),
			CycleStartIsOverride: pw.cycleStartIsOverride,
		}
		if pw.officialAvail {
			remPct := round2(pw.remainingFrac * 100.0)
			usedPct := round2(pw.usedFrac * 100.0)
			summary.OfficialAvailable = true
			summary.OfficialRemainingPct = &remPct
			summary.OfficialUsedPct = &usedPct
			summary.OfficialResetAt = pw.officialResetAt
			summary.OfficialObservedAt = pw.officialObserved
			if pw.quotaSource != "" {
				summary.QuotaSource = pw.quotaSource
			} else {
				summary.QuotaSource = "official_agy_usage"
			}
		}
		poolSummaries[pKey] = summary
	}

	type memberAcc struct {
		byPool     map[string]float64
		cost       float64
		inTok      int64
		cacheTok   int64
		outTok     int64
		events     int
		modelStats map[string]*ModelBreakdown
	}
	accByMember := make(map[int64]*memberAcc, len(members))
	for _, m := range members {
		accByMember[m.ID] = &memberAcc{byPool: map[string]float64{},
			modelStats: make(map[string]*ModelBreakdown),
		}
	}

	teamModelStats := make(map[string]*ModelBreakdown)
	unconfiguredSet := make(map[string]struct{})
	trendBuckets := s.initTrendBuckets(window, displayStartUTC, displayEndUTC)
	trendByKey := make(map[string]*TrendBucket, len(trendBuckets))
	for i := range trendBuckets {
		trendByKey[trendBuckets[i].Label] = &trendBuckets[i]
	}

	var teamCost float64
	var teamIn, teamCache, teamOut int64
	var teamEvents int

	for _, ev := range events {
		rp := catalog.Resolve(ev.Model)
		evTime, parseErr := parseDashboardRFC3339(ev.CreatedAt)
		if parseErr == nil {
			if pw, ok := poolWindows[rp.Pool]; ok {
				if evTime.Before(pw.start) || evTime.After(pw.end) {
					continue
				}
			}
		}

		cost := pricing.CalcCostUSD(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, rp)

		if ps, ok := poolSummaries[rp.Pool]; ok {
			if acc := accByMember[ev.MemberID]; acc != nil {
				acc.byPool[rp.Pool] += cost
			}
			ps.CostUSD += cost
			ps.EventCount++
			poolSummaries[rp.Pool] = ps
		}

		if poolFilter != pricing.PoolAll && rp.Pool != poolFilter {
			continue
		}

		teamCost += cost
		teamIn += ev.InputTokens
		teamCache += ev.CacheReadTokens
		teamOut += ev.OutputTokens
		teamEvents++

		if rp.Unconfigured {
			unconfiguredSet[ev.Model] = struct{}{}
		}

		acc, ok := accByMember[ev.MemberID]
		if !ok {
			acc = &memberAcc{modelStats: make(map[string]*ModelBreakdown)}
			accByMember[ev.MemberID] = acc
		}
		acc.cost += cost
		acc.inTok += ev.InputTokens
		acc.cacheTok += ev.CacheReadTokens
		acc.outTok += ev.OutputTokens
		acc.events++

		ms, ok := acc.modelStats[ev.Model]
		if !ok {
			ms = &ModelBreakdown{Model: ev.Model, Pool: rp.Pool, Unconfigured: rp.Unconfigured}
			acc.modelStats[ev.Model] = ms
		}
		ms.CostUSD += cost
		ms.InputTokens += ev.InputTokens
		ms.CacheReadTokens += ev.CacheReadTokens
		ms.OutputTokens += ev.OutputTokens
		ms.EventCount++

		tms, ok := teamModelStats[ev.Model]
		if !ok {
			tms = &ModelBreakdown{Model: ev.Model, Pool: rp.Pool, Unconfigured: rp.Unconfigured}
			teamModelStats[ev.Model] = tms
		}
		tms.CostUSD += cost
		tms.InputTokens += ev.InputTokens
		tms.CacheReadTokens += ev.CacheReadTokens
		tms.OutputTokens += ev.OutputTokens
		tms.EventCount++

		if parseErr == nil {
			key := s.trendKeyForTime(window, evTime)
			if tb, exists := trendByKey[key]; exists {
				tb.TotalCostUSD += cost
				if rp.Pool == pricing.PoolClaudeGPT {
					tb.ClaudeGPTCostUS += cost
				} else {
					tb.GeminiCostUSD += cost
				}
				if m, hasM := memberByID[ev.MemberID]; hasM {
					tb.ByMember[m.Name] += cost
				}
			}
		}
	}

	// 调整按成员和池分别归零，避免负调整抵消其他成员或另一个池的消费。
	for id, acc := range accByMember {
		me := evaluations[id]
		for pool, adj := range map[string]float64{pricing.PoolGemini: me.GeminiAdjustmentUSD, pricing.PoolClaudeGPT: me.ClaudeAdjustmentUSD} {
			delta := math.Max(-acc.byPool[pool], adj)
			ps := poolSummaries[pool]
			ps.CostUSD += delta
			poolSummaries[pool] = ps
			if poolFilter == pricing.PoolAll || poolFilter == pool {
				acc.cost += delta
				teamCost += delta
			}
		}
		acc.cost = math.Max(0, acc.cost)
	}
	teamCost = math.Max(0, teamCost)
	for k, ps := range poolSummaries {
		rawPoolCost := ps.CostUSD
		ps.CostUSD = round4(rawPoolCost)
		if ps.CapUSD > 0 {
			ps.UsagePctOfCap = round2(ps.CostUSD / ps.CapUSD * 100.0)
		}
		ps.EffectiveCapUSD = ps.CapUSD
		ps.CapSource = "reference"
		gp := report.AllPoolSummaries[k][window]
		if pw, ok := poolWindows[k]; ok && pw.officialAvail {
			// 1. cycle_start_override 截断了周期起点时，缺少 override 时刻的官方剩余基线，
			//    绝不可用截断后的部分消费除以整周期官方已用比例反推满池容量；
			// 2. 若周期内存在重置锚点（official_refill / manual_reset / official_rollover），
			//    必须采用 guard 基于重置后增量比例算出的口径；
			// 3. 常规整周期仅在已用 >= 5% 且反推结果不低于合理下限时启用实测满池。
			if pw.cycleStartIsOverride {
				if pw.usedFrac+1e-9 < minImpliedPoolUsedFrac {
					ps.ImpliedPoolLowSample = true
				}
			} else if gp.CycleResetAt != "" {
				if gp.CapSource == "calibrated" && gp.EffectiveCapUSD > 0 {
					implied := round2(gp.EffectiveCapUSD)
					ps.ImpliedPoolUSD = &implied
				} else if gp.CalibratedSamplePct+1e-9 < guard.MinCalibratedSampleFraction*100.0 {
					ps.ImpliedPoolLowSample = true
				}
			} else if pw.usedFrac+1e-9 < minImpliedPoolUsedFrac {
				ps.ImpliedPoolLowSample = true
			} else if rawPoolCost > 0 {
				implied := round2(rawPoolCost / pw.usedFrac)
				if implied >= guard.MinSensiblePoolCapUSD(window, ps.CapUSD) {
					ps.ImpliedPoolUSD = &implied
					ps.EffectiveCapUSD = implied
					ps.CapSource = "calibrated"
				}
			}
		}
		if gp.EffectiveCapUSD > 0 && (gp.CycleResetAt != "" || (gp.CapSource == "estimated" && gp.LearnedCapUSD > 0) || (window == "today" && (gp.CapSource == "calibrated" || gp.CapSource == "estimated"))) {
			ps.EffectiveCapUSD = gp.EffectiveCapUSD
			ps.CapSource = gp.CapSource
		}
		poolSummaries[k] = ps
	}

	var selectedCapUSD float64
	var selectedEffectiveCapUSD float64
	selectedEffectiveCapSource := "reference"
	var teamOfficialAvail bool
	var teamOfficialRemPct *float64
	var teamOfficialUsedPct *float64
	var teamOfficialResetAt string
	var teamOfficialObservedAt string
	var teamImpliedPoolUSD *float64
	teamQuotaSource := "static_reference"

	switch poolFilter {
	case pricing.PoolGemini:
		g := poolSummaries[pricing.PoolGemini]
		selectedCapUSD = g.CapUSD
		selectedEffectiveCapUSD = g.EffectiveCapUSD
		selectedEffectiveCapSource = g.CapSource
		teamOfficialAvail = g.OfficialAvailable
		teamOfficialRemPct = g.OfficialRemainingPct
		teamOfficialUsedPct = g.OfficialUsedPct
		teamOfficialResetAt = g.OfficialResetAt
		teamOfficialObservedAt = g.OfficialObservedAt
		teamImpliedPoolUSD = g.ImpliedPoolUSD
		teamQuotaSource = g.QuotaSource
	case pricing.PoolClaudeGPT:
		c := poolSummaries[pricing.PoolClaudeGPT]
		selectedCapUSD = c.CapUSD
		selectedEffectiveCapUSD = c.EffectiveCapUSD
		selectedEffectiveCapSource = c.CapSource
		teamOfficialAvail = c.OfficialAvailable
		teamOfficialRemPct = c.OfficialRemainingPct
		teamOfficialUsedPct = c.OfficialUsedPct
		teamOfficialResetAt = c.OfficialResetAt
		teamOfficialObservedAt = c.OfficialObservedAt
		teamImpliedPoolUSD = c.ImpliedPoolUSD
		teamQuotaSource = c.QuotaSource
	default:
		g := poolSummaries[pricing.PoolGemini]
		c := poolSummaries[pricing.PoolClaudeGPT]
		selectedCapUSD = g.CapUSD + c.CapUSD
		selectedEffectiveCapUSD = round2(g.EffectiveCapUSD + c.EffectiveCapUSD)
		if g.CapSource == "calibrated" || c.CapSource == "calibrated" {
			selectedEffectiveCapSource = "calibrated"
		} else if g.CapSource == "estimated" || c.CapSource == "estimated" {
			selectedEffectiveCapSource = "estimated"
		}
		teamOfficialAvail = g.OfficialAvailable || c.OfficialAvailable
		if teamOfficialAvail {
			if (g.OfficialAvailable && g.QuotaSource == "official_agy_usage") ||
				(c.OfficialAvailable && c.QuotaSource == "official_agy_usage") {
				teamQuotaSource = "official_agy_usage"
			} else {
				teamQuotaSource = "manual_official"
			}
		}
	}

	var teamCapPct float64
	if selectedCapUSD > 0 {
		teamCapPct = round2(teamCost / selectedCapUSD * 100.0)
	}

	cards := make([]MemberCard, 0, len(members))
	for _, m := range members {
		acc := accByMember[m.ID]
		if !m.Enabled && acc.events == 0 && acc.cost == 0 {
			continue
		}
		shareRatio := 0.0
		if m.Enabled {
			wgt := m.ShareWeight
			if wgt <= 0 {
				wgt = 1.0
			}
			shareRatio = wgt / totalWeight
		}
		me := evaluations[m.ID]
		quotaCap, effectiveCap := 0.0, 0.0
		for pool, ps := range poolSummaries {
			if poolFilter != pricing.PoolAll && pool != poolFilter {
				continue
			}
			ratio := shareRatio
			for _, q := range me.Quotas {
				if q.Pool == pool && q.WindowKey == window && q.QuotaSource != "weight" {
					ratio = q.QuotaPct / 100
					break
				}
			}
			quotaCap += ps.CapUSD * ratio
			effectiveCap += ps.EffectiveCapUSD * ratio
		}
		if selectedCapUSD > 0 {
			shareRatio = quotaCap / selectedCapUSD
		}
		var quotaPct float64
		if quotaCap > 0 {
			quotaPct = acc.cost / quotaCap * 100.0
		}

		var effectiveUsedPct float64
		if effectiveCap > 0 {
			effectiveUsedPct = acc.cost / effectiveCap * 100.0
		}
		status := "ok"
		if window != "today" {
			if effectiveUsedPct >= 95.0 {
				status = "over"
			} else if effectiveUsedPct >= 75.0 {
				status = "warn"
			}
		}

		teamSharePct := 0.0
		if teamCost > 0 {
			teamSharePct = acc.cost / teamCost * 100.0
		}

		isSelf := auth.Member != nil && auth.Member.ID == m.ID
		visibleEmail := ""
		emailMask := ""
		if m.Email != "" {
			emailMask = scanner.MaskEmail(m.Email)
			// 同车队已通过拼车码鉴权的成员可查看队友邮箱以在顶栏点选自己身份；未登录 /api/carpool/peek 仍严格脱敏。
			visibleEmail = m.Email
		}

		uid := ""
		if auth.IsOwner {
			uid = m.TGUserID
		}
		adj := me.ManualAdjustmentUSD
		if poolFilter == pricing.PoolGemini {
			adj = me.GeminiAdjustmentUSD
		} else if poolFilter == pricing.PoolClaudeGPT {
			adj = me.ClaudeAdjustmentUSD
		}
		cards = append(cards, MemberCard{
			Note: m.Note, TGUserID: uid, TGBound: m.TGUserID != "", ShareGeminiPct: m.ShareGeminiPct, Share3PPct: m.Share3PPct, ManualAdjustmentUSD: adj, GeminiAdjustmentUSD: me.GeminiAdjustmentUSD, ClaudeAdjustmentUSD: me.ClaudeAdjustmentUSD, Quotas: me.Quotas, RuleStatuses: me.RuleStatuses,
			ID:                 m.ID,
			Name:               m.Name,
			Email:              visibleEmail,
			EmailMask:          emailMask,
			DeviceCount:        m.DeviceCount,
			IsSelf:             isSelf,
			Role:               m.Role,
			Enabled:            m.Enabled,
			ShareWeight:        m.ShareWeight,
			SharePct:           round2(shareRatio * 100.0),
			QuotaCapUSD:        round2(quotaCap),
			EffectiveCapUSD:    round2(effectiveCap),
			EffectiveCapSource: selectedEffectiveCapSource,
			EffectiveUsedPct:   round2(effectiveUsedPct),
			ReferenceCapUSD:    round2(quotaCap),
			CostUSD:            round4(acc.cost),
			TeamSharePct:       round2(teamSharePct),
			QuotaUsagePct:      round2(quotaPct),
			QuotaStatus:        status,
			InputTokens:        acc.inTok,
			CacheReadTokens:    acc.cacheTok,
			OutputTokens:       acc.outTok,
			CacheHitRate:       calcCacheHitRate(acc.inTok, acc.cacheTok),
			EventCount:         acc.events,
			HeartbeatStatus:    resolveHeartbeatStatus(m.LastHeartbeatAt, nowUTC),
			LastHeartbeatAt:    m.LastHeartbeatAt,
			AgentVersion:       m.AgentVersion,
			AgentOS:            m.AgentOS,
			AccountMatchStatus: m.AccountMatchStatus,
			AccountMasked:      m.DetectedAccountMask,
			FilteredCount:      m.FilteredCount,
			Models:             sortModelBreakdown(acc.modelStats),
		})
	}
	sort.Slice(cards, func(i, j int) bool {
		if cards[i].CostUSD != cards[j].CostUSD {
			return cards[i].CostUSD > cards[j].CostUSD
		}
		return cards[i].ID < cards[j].ID
	})

	unconfiguredList := make([]string, 0, len(unconfiguredSet))
	for m := range unconfiguredSet {
		unconfiguredList = append(unconfiguredList, m)
	}
	sort.Strings(unconfiguredList)

	for i := range trendBuckets {
		trendBuckets[i].TotalCostUSD = round4(trendBuckets[i].TotalCostUSD)
		trendBuckets[i].GeminiCostUSD = round4(trendBuckets[i].GeminiCostUSD)
		trendBuckets[i].ClaudeGPTCostUS = round4(trendBuckets[i].ClaudeGPTCostUS)
		for name, val := range trendBuckets[i].ByMember {
			trendBuckets[i].ByMember[name] = round4(val)
		}
	}

	accSettings, _ := s.store.GetCarpoolAccountFilter(targetCarpoolID)

	writeJSON(w, http.StatusOK, DashboardResponse{
		Window:           window,
		Pool:             poolFilter,
		WindowStart:      displayStartUTC.UTC().Format(time.RFC3339),
		WindowEnd:        displayEndUTC.UTC().Format(time.RFC3339),
		Timezone:         "Asia/Shanghai (UTC+8)",
		Role:             auth.Role,
		IsOwner:          auth.IsOwner,
		CanManageCarpool: auth.CanManageCarpool,
		Carpool:          sanitizeCarpoolForRole(targetCarpool, auth.CanManageCarpool),
		CurrentMember:    publicMember(auth.Member), PlanName: report.ResolvedPlanName, PlanSource: report.PlanSource,
		CarpoolMembers: carpoolMemberOpts,
		AccountFilter: DashboardAccountFilter{
			StrictAccountMatch: accSettings.StrictAccountMatch,
			UpdatedAt:          accSettings.UpdatedAt,
		},
		Team: TeamSummary{OnlineMembers: online, TotalDevices: devices, WarnRules: warns, CriticalRules: critical,
			TotalCostUSD:         round4(teamCost),
			PoolCapUSD:           round2(selectedCapUSD),
			EffectivePoolCapUSD:  round2(selectedEffectiveCapUSD),
			EffectiveCapSource:   selectedEffectiveCapSource,
			CapLabel:             capLabel,
			UsagePctOfCap:        teamCapPct,
			OfficialAvailable:    teamOfficialAvail,
			OfficialRemainingPct: teamOfficialRemPct,
			OfficialUsedPct:      teamOfficialUsedPct,
			OfficialResetAt:      teamOfficialResetAt,
			OfficialObservedAt:   teamOfficialObservedAt,
			ImpliedPoolUSD:       teamImpliedPoolUSD,
			QuotaSource:          teamQuotaSource,
			InputTokens:          teamIn,
			CacheReadTokens:      teamCache,
			OutputTokens:         teamOut,
			CacheHitRate:         calcCacheHitRate(teamIn, teamCache),
			EventCount:           teamEvents,
			EnabledMembers:       enabledCount,
			Pools:                poolSummaries,
		},
		Members:            cards,
		Models:             sortModelBreakdown(teamModelStats),
		UnconfiguredModels: unconfiguredList,
		Trend:              trendBuckets,
		PoolSettings:       poolSettings,
	})
}

func resolveOfficialBucketForPool(pool, window string) (string, time.Duration, bool) {
	switch pool {
	case pricing.PoolGemini:
		switch window {
		case "7d":
			return "gemini-weekly", 7 * 24 * time.Hour, true
		case "5h":
			return "gemini-5h", 5 * time.Hour, true
		}
	case pricing.PoolClaudeGPT:
		switch window {
		case "7d":
			return "3p-weekly", 7 * 24 * time.Hour, true
		case "5h":
			return "3p-5h", 5 * time.Hour, true
		}
	}
	return "", 0, false
}

func parseDashboardRFC3339(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func (s *Server) resolveWindowRange(window string, nowUTC time.Time) (startUTC, endUTC time.Time, capLabel string) {
	endUTC = nowUTC
	switch window {
	case "5h":
		return nowUTC.Add(-5 * time.Hour), endUTC, "5 小时 20x 短窗容量"
	case "today":
		localNow := nowUTC.In(s.loc)
		dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, s.loc)
		return dayStart.UTC(), endUTC, "今日消费（对照 7d 周配额）"
	case "30d":
		return nowUTC.Add(-30 * 24 * time.Hour), endUTC, "近 30 天参考容量（周容量 × 30/7）"
	default:
		return nowUTC.Add(-7 * 24 * time.Hour), endUTC, "7 天 20x 滚动总容量"
	}
}

func resolvePoolCapForWindow(ps storage.PoolSetting, window string) float64 {
	switch window {
	case "5h":
		return ps.Cap5hUSD
	case "today":
		return ps.Cap7dUSD
	case "30d":
		if ps.Cap30dUSD > 0 {
			return ps.Cap30dUSD
		}
		return ps.Cap7dUSD * (30.0 / 7.0)
	default:
		return ps.Cap7dUSD
	}
}

func (s *Server) initTrendBuckets(window string, startUTC, endUTC time.Time) []TrendBucket {
	localStart := startUTC.In(s.loc)
	localEnd := endUTC.In(s.loc)
	buckets := make([]TrendBucket, 0)

	switch window {
	case "5h", "today":
		cur := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), localStart.Hour(), 0, 0, 0, s.loc)
		for !cur.After(localEnd) {
			buckets = append(buckets, TrendBucket{
				Label:    cur.Format("15:00"),
				ByMember: make(map[string]float64),
			})
			cur = cur.Add(time.Hour)
		}
	default:
		cur := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), 0, 0, 0, 0, s.loc)
		endDay := time.Date(localEnd.Year(), localEnd.Month(), localEnd.Day(), 0, 0, 0, 0, s.loc)
		for !cur.After(endDay) {
			buckets = append(buckets, TrendBucket{
				Label:    cur.Format("01-02"),
				ByMember: make(map[string]float64),
			})
			cur = cur.AddDate(0, 0, 1)
		}
	}
	return buckets
}

func (s *Server) trendKeyForTime(window string, t time.Time) string {
	lt := t.In(s.loc)
	if window == "5h" || window == "today" {
		return lt.Format("15:00")
	}
	return lt.Format("01-02")
}

func resolveHeartbeatStatus(lastHeartbeat string, nowUTC time.Time) string {
	if lastHeartbeat == "" {
		return "never"
	}
	t, err := time.Parse(time.RFC3339, lastHeartbeat)
	if err != nil {
		return "never"
	}
	diff := nowUTC.Sub(t)
	if diff <= 5*time.Minute {
		return "online"
	}
	if diff <= 24*time.Hour {
		return "recent"
	}
	return "offline_warn"
}

func calcCacheHitRate(inputTokens, cacheReadTokens int64) float64 {
	total := inputTokens + cacheReadTokens
	if total <= 0 {
		return 0
	}
	return round2(float64(cacheReadTokens) / float64(total) * 100.0)
}

func sortModelBreakdown(m map[string]*ModelBreakdown) []ModelBreakdown {
	out := make([]ModelBreakdown, 0, len(m))
	for _, v := range m {
		cp := *v
		cp.CostUSD = round4(cp.CostUSD)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CostUSD != out[j].CostUSD {
			return out[i].CostUSD > out[j].CostUSD
		}
		return out[i].Model < out[j].Model
	})
	return out
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
