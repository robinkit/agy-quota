package server

import (
	"math"
	"net/http"
	"sort"
	"strconv"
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
	ID                 int64            `json:"id"`
	Name               string           `json:"name"`
	Email              string           `json:"email,omitempty"`
	EmailMask          string           `json:"email_mask,omitempty"`
	DeviceCount        int              `json:"device_count"`
	IsSelf             bool             `json:"is_self"`
	Role               string           `json:"role"`
	Enabled            bool             `json:"enabled"`
	ShareWeight        float64          `json:"share_weight"`
	SharePct           float64          `json:"share_pct"`
	QuotaCapUSD        float64          `json:"quota_cap_usd"`
	CostUSD            float64          `json:"cost_usd"`
	TeamSharePct       float64          `json:"team_share_pct"`
	QuotaUsagePct      float64          `json:"quota_usage_pct"`
	QuotaStatus        string           `json:"quota_status"`
	InputTokens        int64            `json:"input_tokens"`
	CacheReadTokens    int64            `json:"cache_read_tokens"`
	OutputTokens       int64            `json:"output_tokens"`
	CacheHitRate       float64          `json:"cache_hit_rate"`
	EventCount         int              `json:"event_count"`
	HeartbeatStatus    string           `json:"heartbeat_status"`
	LastHeartbeatAt    string           `json:"last_heartbeat_at"`
	AgentVersion       string           `json:"agent_version"`
	AgentOS            string           `json:"agent_os"`
	AccountMatchStatus string           `json:"account_match_status"`
	AccountMasked      string           `json:"account_masked"`
	FilteredCount      int              `json:"filtered_count"`
	Models             []ModelBreakdown `json:"models"`
}

// PoolSummary 描述单个配额池的窗口消耗与容量基准。
type PoolSummary struct {
	Pool            string  `json:"pool"`
	Label           string  `json:"label"`
	CostUSD         float64 `json:"cost_usd"`
	CapUSD          float64 `json:"cap_usd"`
	CapCalibrated   bool    `json:"cap_calibrated"`
	UsagePctOfCap   float64 `json:"usage_pct_of_cap"`
	EventCount      int     `json:"event_count"`
	Cap5hUSD        float64 `json:"cap_5h_usd"`
	Cap7dUSD        float64 `json:"cap_7d_usd"`
	Cap5hCalibrated bool    `json:"cap_5h_calibrated"`
	Cap7dCalibrated bool    `json:"cap_7d_calibrated"`
}

// TrendBucket 描述趋势图单个时间桶（按小时或按自然日）。
type TrendBucket struct {
	Label           string             `json:"label"`
	TotalCostUSD    float64            `json:"total_cost_usd"`
	GeminiCostUSD   float64            `json:"gemini_cost_usd"`
	ClaudeGPTCostUS float64            `json:"claude_gpt_cost_usd"`
	ByMember        map[string]float64 `json:"by_member"`
}

// TeamSummary 汇总全队 20x 总池子指标。
type TeamSummary struct {
	TotalCostUSD    float64                `json:"total_cost_usd"`
	PoolCapUSD      float64                `json:"pool_cap_usd"`
	CapLabel        string                 `json:"cap_label"`
	CapCalibrated   bool                   `json:"cap_calibrated"`
	UsagePctOfCap   float64                `json:"usage_pct_of_cap"`
	InputTokens     int64                  `json:"input_tokens"`
	CacheReadTokens int64                  `json:"cache_read_tokens"`
	OutputTokens    int64                  `json:"output_tokens"`
	CacheHitRate    float64                `json:"cache_hit_rate"`
	EventCount      int                    `json:"event_count"`
	EnabledMembers  int                    `json:"enabled_members"`
	Pools           map[string]PoolSummary `json:"pools"`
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
	AccountFilter      DashboardAccountFilter         `json:"account_filter"`
	Team               TeamSummary                    `json:"team"`
	Members            []MemberCard                   `json:"members"`
	Models             []ModelBreakdown               `json:"models"`
	UnconfiguredModels []string                       `json:"unconfigured_models"`
	Trend              []TrendBucket                  `json:"trend"`
	RecentRateLimits   []storage.RateLimitEventRow    `json:"recent_rate_limits"`
	RecentCalibrations []storage.PoolCalibration      `json:"recent_calibrations"`
	PoolSettings       map[string]storage.PoolSetting `json:"pool_settings"`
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

	nowUTC := s.nowFunc()
	startUTC, endUTC, capLabel := s.resolveWindowRange(window, nowUTC)

	members, err := s.store.ListMembersByCarpool(targetCarpoolID)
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
	events, err := s.store.QueryUsageEventsSince(targetCarpoolID, startUTC, endUTC)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询用量记录失败")
		return
	}

	// 计算启用成员总权重（按当前在车所有启用成员动态均摊，如 2 人各 50%、4 人各 25%、5 人各 20%）。
	var totalWeight float64
	enabledCount := 0
	memberByID := make(map[int64]storage.Member, len(members))
	for _, m := range members {
		memberByID[m.ID] = m
		if m.Enabled {
			wgt := m.ShareWeight
			if wgt <= 0 {
				wgt = 1.0
			}
			totalWeight += wgt
			enabledCount++
		}
	}
	if totalWeight <= 0 {
		totalWeight = 1.0
	}

	poolSummaries := make(map[string]PoolSummary, 2)
	for _, pKey := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		ps := poolSettings[pKey]
		capVal, calibrated := resolvePoolCapForWindow(ps, window)
		poolSummaries[pKey] = PoolSummary{
			Pool:            pKey,
			Label:           pricing.PoolDisplayName(pKey),
			CapUSD:          round2(capVal),
			CapCalibrated:   calibrated,
			Cap5hUSD:        ps.Cap5hUSD,
			Cap7dUSD:        ps.Cap7dUSD,
			Cap5hCalibrated: ps.Cap5hCalibrated,
			Cap7dCalibrated: ps.Cap7dCalibrated,
		}
	}

	type memberAcc struct {
		cost       float64
		inTok      int64
		cacheTok   int64
		outTok     int64
		events     int
		modelStats map[string]*ModelBreakdown
	}
	accByMember := make(map[int64]*memberAcc, len(members))
	for _, m := range members {
		accByMember[m.ID] = &memberAcc{
			modelStats: make(map[string]*ModelBreakdown),
		}
	}

	teamModelStats := make(map[string]*ModelBreakdown)
	unconfiguredSet := make(map[string]struct{})
	trendBuckets := s.initTrendBuckets(window, startUTC, endUTC)
	trendByKey := make(map[string]*TrendBucket, len(trendBuckets))
	for i := range trendBuckets {
		trendByKey[trendBuckets[i].Label] = &trendBuckets[i]
	}

	var teamCost float64
	var teamIn, teamCache, teamOut int64
	var teamEvents int

	for _, ev := range events {
		rp := catalog.Resolve(ev.Model)
		cost := pricing.CalcCostUSD(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, rp)

		if ps, ok := poolSummaries[rp.Pool]; ok {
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

		if t, parseErr := time.Parse(time.RFC3339, ev.CreatedAt); parseErr == nil {
			key := s.trendKeyForTime(window, t)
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

	for k, ps := range poolSummaries {
		ps.CostUSD = round4(ps.CostUSD)
		if ps.CapUSD > 0 {
			ps.UsagePctOfCap = round2(ps.CostUSD / ps.CapUSD * 100.0)
		}
		poolSummaries[k] = ps
	}

	var selectedCapUSD float64
	var selectedCalibrated bool
	switch poolFilter {
	case pricing.PoolGemini:
		selectedCapUSD = poolSummaries[pricing.PoolGemini].CapUSD
		selectedCalibrated = poolSummaries[pricing.PoolGemini].CapCalibrated
	case pricing.PoolClaudeGPT:
		selectedCapUSD = poolSummaries[pricing.PoolClaudeGPT].CapUSD
		selectedCalibrated = poolSummaries[pricing.PoolClaudeGPT].CapCalibrated
	default:
		selectedCapUSD = poolSummaries[pricing.PoolGemini].CapUSD + poolSummaries[pricing.PoolClaudeGPT].CapUSD
		selectedCalibrated = poolSummaries[pricing.PoolGemini].CapCalibrated && poolSummaries[pricing.PoolClaudeGPT].CapCalibrated
	}

	var teamCapPct float64
	if selectedCapUSD > 0 {
		teamCapPct = round2(teamCost / selectedCapUSD * 100.0)
	}

	cards := make([]MemberCard, 0, len(members))
	for _, m := range members {
		acc := accByMember[m.ID]
		if !m.Enabled && acc.events == 0 {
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
		quotaCap := selectedCapUSD * shareRatio
		var quotaPct float64
		if quotaCap > 0 {
			quotaPct = acc.cost / quotaCap * 100.0
		}
		status := "ok"
		if quotaPct > 100.0 {
			status = "over"
		} else if quotaPct >= 80.0 {
			status = "warn"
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
			if auth.CanManageCarpool || isSelf {
				visibleEmail = m.Email
			}
		}

		cards = append(cards, MemberCard{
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

	recentLimits, _ := s.store.ListRecentRateLimits(targetCarpoolID, 15)
	recentCals, _ := s.store.ListRecentCalibrations(targetCarpoolID, 15)
	accSettings, _ := s.store.GetCarpoolAccountFilter(targetCarpoolID)

	writeJSON(w, http.StatusOK, DashboardResponse{
		Window:           window,
		Pool:             poolFilter,
		WindowStart:      startUTC.UTC().Format(time.RFC3339),
		WindowEnd:        endUTC.UTC().Format(time.RFC3339),
		Timezone:         "Asia/Shanghai (UTC+8)",
		Role:             auth.Role,
		IsOwner:          auth.IsOwner,
		CanManageCarpool: auth.CanManageCarpool,
		Carpool:          sanitizeCarpoolForRole(targetCarpool, auth.CanManageCarpool),
		CurrentMember:    auth.Member,
		AccountFilter: DashboardAccountFilter{
			StrictAccountMatch: accSettings.StrictAccountMatch,
			UpdatedAt:          accSettings.UpdatedAt,
		},
		Team: TeamSummary{
			TotalCostUSD:    round4(teamCost),
			PoolCapUSD:      round2(selectedCapUSD),
			CapLabel:        capLabel,
			CapCalibrated:   selectedCalibrated,
			UsagePctOfCap:   teamCapPct,
			InputTokens:     teamIn,
			CacheReadTokens: teamCache,
			OutputTokens:    teamOut,
			CacheHitRate:    calcCacheHitRate(teamIn, teamCache),
			EventCount:      teamEvents,
			EnabledMembers:  enabledCount,
			Pools:           poolSummaries,
		},
		Members:            cards,
		Models:             sortModelBreakdown(teamModelStats),
		UnconfiguredModels: unconfiguredList,
		Trend:              trendBuckets,
		RecentRateLimits:   recentLimits,
		RecentCalibrations: recentCals,
		PoolSettings:       poolSettings,
	})
}

func (s *Server) resolveWindowRange(window string, nowUTC time.Time) (startUTC, endUTC time.Time, capLabel string) {
	endUTC = nowUTC
	switch window {
	case "5h":
		return nowUTC.Add(-5 * time.Hour), endUTC, "5 小时 20x 短窗容量"
	case "today":
		localNow := nowUTC.In(s.loc)
		dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, s.loc)
		return dayStart.UTC(), endUTC, "今日参考配额（周容量 ÷ 7）"
	case "30d":
		return nowUTC.Add(-30 * 24 * time.Hour), endUTC, "近 30 天参考容量（周容量 × 30/7）"
	default:
		return nowUTC.Add(-7 * 24 * time.Hour), endUTC, "7 天 20x 滚动总容量"
	}
}

func resolvePoolCapForWindow(ps storage.PoolSetting, window string) (float64, bool) {
	switch window {
	case "5h":
		return ps.Cap5hUSD, ps.Cap5hCalibrated
	case "today":
		return ps.Cap7dUSD / 7.0, ps.Cap7dCalibrated
	case "30d":
		return ps.Cap7dUSD * (30.0 / 7.0), ps.Cap7dCalibrated
	default:
		return ps.Cap7dUSD, ps.Cap7dCalibrated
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
