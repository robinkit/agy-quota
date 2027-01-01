package guard

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/storage"
)

const (
	// 动态池容量估计与历史校准融合参数。
	MinCalibratedSampleFraction    = 0.05
	MinEarlyEstimateSampleFraction = 0.01
	FullLiveWeightSampleFraction   = 0.15
	BlendHalfWeightK               = 0.05
	PlanJumpRatio                  = 2.5
	MinSensibleCapUSD              = 1.0
	MaxSensibleCapUSD              = 1_000_000.0
	MinCalibratedCapRefRatio       = 0.25
	Max5hSensibleCapFloorUSD       = 10.0
	Max7dSensibleCapFloorUSD       = 30.0
	capThresholdEps                = 1e-9
)

// MinSensiblePoolCapUSD 返回某窗口下动态反推/历史学习池容的合理下限（美元）：
// 按参考上限的 25% 计算，同时对 7d 封顶于 $30、5h 封顶于 $10，
// 既能拦截部分漏报或截断污染导致的极小脏值（如 $50 参考池被压至 $5.97），
// 又兼容默认 Ultra 参考上限下实际运行 Google AI Pro 套餐（7d 约 $40–$250）的合法场景。
func MinSensiblePoolCapUSD(windowKey string, refCap float64) float64 {
	floor := MinSensibleCapUSD
	if refCap > 0 && !math.IsNaN(refCap) && !math.IsInf(refCap, 0) {
		ratioFloor := refCap * MinCalibratedCapRefRatio
		ceiling := Max7dSensibleCapFloorUSD
		if strings.EqualFold(strings.TrimSpace(windowKey), "5h") {
			ceiling = Max5hSensibleCapFloorUSD
		}
		if ratioFloor > ceiling {
			ratioFloor = ceiling
		}
		if ratioFloor > floor {
			floor = ratioFloor
		}
	}
	return floor
}

func blendWeight(delta float64) float64 {
	if math.IsNaN(delta) || math.IsInf(delta, 0) || delta <= 0 {
		return 0
	}
	if delta < MinCalibratedSampleFraction {
		return delta / (delta + BlendHalfWeightK)
	}
	if delta < FullLiveWeightSampleFraction {
		return 0.50 + 0.50*((delta-MinCalibratedSampleFraction)/(FullLiveWeightSampleFraction-MinCalibratedSampleFraction))
	}
	return 1.0
}

func poolCycleKey(bounds WindowBounds) string {
	rt := strings.TrimSpace(bounds.ResetTime)
	if rt == "" {
		return ""
	}
	if cra := strings.TrimSpace(bounds.CycleResetAt); cra != "" {
		return rt + "|r:" + cra
	}
	return rt
}

// DefaultLocation 返回服务端默认时区（Asia/Shanghai）。
func DefaultLocation() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

// WindowBounds 描述一个统计时间窗口的起止时间。
type WindowBounds struct {
	Key                  string    `json:"key"`
	Start                time.Time `json:"start"`
	End                  time.Time `json:"end"`
	ResetTime            string    `json:"reset_time,omitempty"`
	NaturalStart         time.Time `json:"-"`
	CycleStartIsOverride bool      `json:"-"`
	CycleResetAt         string    `json:"cycle_reset_at,omitempty"`
	ResetReason          string    `json:"reset_reason,omitempty"`
}

// PoolSummary 描述某个配额池在当前窗口的容量、消耗与官方剩余状态。
type PoolSummary struct {
	Pool                 string  `json:"pool"`
	WindowKey            string  `json:"window_key"`
	ReferenceCapUSD      float64 `json:"reference_cap_usd"`
	EffectiveCapUSD      float64 `json:"effective_cap_usd"`
	rawEffectiveCapUSD   float64
	CapSource            string  `json:"cap_source"`               // calibrated | estimated | reference
	CapConfidence        string  `json:"cap_confidence,omitempty"` // live | blended | early | historical | reference
	CalibratedSamplePct  float64 `json:"calibrated_sample_pct,omitempty"`
	LearnedCapUSD        float64 `json:"learned_cap_usd,omitempty"`
	persistCycleKey      string
	persistLiveCapUSD    float64
	persistSampleFrac    float64
	SpentUSD             float64 `json:"spent_usd"`
	ManualAdjustmentUSD  float64 `json:"manual_adjustment_usd,omitempty"`
	UsedPct              float64 `json:"used_pct"`
	RemainingPct         float64 `json:"remaining_pct"`
	OfficialRemainingPct float64 `json:"official_remaining_pct"`
	HasOfficialSnapshot  bool    `json:"has_official_snapshot"`
	OfficialSource       string  `json:"official_source,omitempty"`
	OfficialObservedAt   string  `json:"official_observed_at,omitempty"`
	ResetTime            string  `json:"reset_time,omitempty"`
	WindowStart          string  `json:"window_start"`
	WindowEnd            string  `json:"window_end"`
	CycleStartOverride   string  `json:"cycle_start_override,omitempty"`
	UnreportedGapPct     float64 `json:"unreported_gap_pct"`
	EffectiveCycleStart  string  `json:"effective_cycle_start,omitempty"`
	CycleStartIsOverride bool    `json:"cycle_start_is_override,omitempty"`
	CycleResetAt         string  `json:"cycle_reset_at,omitempty"`
	CycleResetReason     string  `json:"cycle_reset_reason,omitempty"`
}

// ModelBreakdown 描述某模型在统计窗口内的消费占比。
type ModelBreakdown struct {
	Model           string  `json:"model"`
	Pool            string  `json:"pool,omitempty"`
	SpentUSD        float64 `json:"spent_usd"`
	SharePct        float64 `json:"share_pct"`
	InputTokens     int64   `json:"input_tokens,omitempty"`
	CacheReadTokens int64   `json:"cache_read_tokens,omitempty"`
	OutputTokens    int64   `json:"output_tokens,omitempty"`
	EventCount      int     `json:"event_count,omitempty"`
}

// PoolTelemetry 描述成员在单个配额池下的 Token 与调用次数汇总。
type PoolTelemetry struct {
	InputTokens     int64   `json:"input_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	CacheHitRate    float64 `json:"cache_hit_rate"`
	EventCount      int     `json:"event_count"`
}

// RuleStatus 描述单条自定义限制规则在某成员身上的实时评估结果。
type RuleStatus struct {
	RuleID          int64            `json:"rule_id"`
	Name            string           `json:"name"`
	Pool            string           `json:"pool"`
	WindowType      string           `json:"window_type"`
	WindowSeconds   int              `json:"window_seconds"`
	Basis           string           `json:"basis"`
	ReferenceWindow string           `json:"reference_window"`
	SpentUSD        float64          `json:"spent_usd"`
	BaseUSD         float64          `json:"base_usd"`
	UsedPct         float64          `json:"used_pct"`
	WarnPct         float64          `json:"warn_pct"`
	LimitPct        float64          `json:"limit_pct"`
	CooldownMinutes int              `json:"cooldown_minutes"`
	Status          string           `json:"status"` // ok | warn | critical
	TopModels       []ModelBreakdown `json:"top_models,omitempty"`
}

// MemberQuotaSummary 描述成员在某池子、某窗口下的个人限额与消费。
type MemberQuotaSummary struct {
	Pool        string  `json:"pool"`
	WindowKey   string  `json:"window_key"`
	QuotaPct    float64 `json:"quota_pct"`
	QuotaSource string  `json:"quota_source"` // override | share_pct | weight
	CapUSD      float64 `json:"cap_usd"`
	SpentUSD    float64 `json:"spent_usd"`
	rawSpentUSD float64
	UsedPct     float64 `json:"used_pct"`
	Status      string  `json:"status"` // ok | warn | critical
}

// MemberEvaluation 描述车队内单个成员的完整额度与规则评估结果。
type MemberEvaluation struct {
	Member              storage.Member           `json:"member"`
	Online              bool                     `json:"online"`
	HeartbeatStatus     string                   `json:"heartbeat_status"`
	ShareBenchmarkPct   float64                  `json:"share_benchmark_pct"`
	TeamSharePct        float64                  `json:"team_share_pct"`
	GeminiSpent         float64                  `json:"gemini_spent_usd"`
	ClaudeSpent         float64                  `json:"claude_spent_usd"`
	TotalSpent          float64                  `json:"total_spent_usd"`
	GeminiAdjustmentUSD float64                  `json:"gemini_adjustment_usd,omitempty"`
	ClaudeAdjustmentUSD float64                  `json:"claude_adjustment_usd,omitempty"`
	ManualAdjustmentUSD float64                  `json:"manual_adjustment_usd,omitempty"`
	InputTokens         int64                    `json:"input_tokens"`
	CacheReadTokens     int64                    `json:"cache_read_tokens"`
	OutputTokens        int64                    `json:"output_tokens"`
	CacheHitRate        float64                  `json:"cache_hit_rate"`
	EventCount          int                      `json:"event_count"`
	PoolTelemetry       map[string]PoolTelemetry `json:"pool_telemetry,omitempty"`
	rawGeminiSpent      float64
	rawClaudeSpent      float64
	rawTotalSpent       float64
	Quotas              []MemberQuotaSummary `json:"quotas"`
	RuleStatuses        []RuleStatus         `json:"rule_statuses"`
	TopModels           []ModelBreakdown     `json:"top_models"`
}

// EvaluationReport 聚合一个车队在指定时刻的完整风控与额度快照。
type EvaluationReport struct {
	Carpool            storage.Carpool                   `json:"carpool"`
	ResolvedPlanName   string                            `json:"plan_name,omitempty"`
	PlanSource         string                            `json:"plan_source,omitempty"`
	EvaluatedAt        string                            `json:"evaluated_at"`
	WindowKey          string                            `json:"window_key"`
	Pools              []PoolSummary                     `json:"pools"`
	AllPoolSummaries   map[string]map[string]PoolSummary `json:"-"`
	Members            []MemberEvaluation                `json:"members"`
	UnconfiguredModels []string                          `json:"unconfigured_models"`
}

// AdjustmentAnchor 描述站长针对某成员某池某窗口执行用量校准时的基准金额与默认生效时间戳。
type AdjustmentAnchor struct {
	Pool               string       `json:"pool"`
	WindowKey          string       `json:"window_key"`
	CurrentSpentUSD    float64      `json:"current_spent_usd"`
	RawCurrentSpentUSD float64      `json:"-"`
	DefaultEffectiveAt time.Time    `json:"-"`
	Bounds             WindowBounds `json:"-"`
}

type pricedEvent struct {
	memberID        int64
	at              time.Time
	pool            string
	model           string
	costUSD         float64
	inputTokens     int64
	cacheReadTokens int64
	outputTokens    int64
}

type pricedAdjustment struct {
	memberID  int64
	at        time.Time
	pool      string
	amountUSD float64
}

func sumWindowSpend(priced []pricedEvent, adjs []pricedAdjustment, pool string, start, end time.Time) (netTotal float64, adjTotal float64) {
	byMember := make(map[int64]float64)
	for _, pe := range priced {
		if pe.pool == pool && !pe.at.Before(start) && !pe.at.After(end) {
			byMember[pe.memberID] = safeAdd(byMember[pe.memberID], pe.costUSD)
		}
	}
	for _, a := range adjs {
		if a.pool == pool && !a.at.Before(start) && !a.at.After(end) {
			byMember[a.memberID] = byMember[a.memberID] + a.amountUSD
			adjTotal = adjTotal + a.amountUSD
		}
	}
	if math.IsNaN(adjTotal) || math.IsInf(adjTotal, 0) {
		adjTotal = 0
	}
	for _, v := range byMember {
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			netTotal = safeAdd(netTotal, v)
		}
	}
	return netTotal, adjTotal
}

func sumMemberWindowSpend(priced []pricedEvent, adjs []pricedAdjustment, memberID int64, pool string, start, end time.Time) (netSpent float64, adjSum float64) {
	rawEvents := 0.0
	for _, pe := range priced {
		if pe.memberID == memberID && pe.pool == pool && !pe.at.Before(start) && !pe.at.After(end) {
			rawEvents = safeAdd(rawEvents, pe.costUSD)
		}
	}
	for _, a := range adjs {
		if a.memberID == memberID && a.pool == pool && !a.at.Before(start) && !a.at.After(end) {
			adjSum = adjSum + a.amountUSD
		}
	}
	if math.IsNaN(adjSum) || math.IsInf(adjSum, 0) {
		adjSum = 0
	}
	net := rawEvents + adjSum
	if math.IsNaN(net) || math.IsInf(net, 0) || net < 0 {
		net = 0
	}
	return net, adjSum
}

// PendingAlert 表示评估器产出的待发送告警。
type PendingAlert struct {
	CarpoolID int64
	MemberID  int64
	RuleKey   string
	Severity  string // info | warn | critical
	Title     string
	Message   string
	Cooldown  time.Duration
}

// AlertDispatcher 是通知模块实现的告警投递接口（区分 sent / skipped / err）。
type AlertDispatcher interface {
	SendAlert(alert PendingAlert) (sent bool, skipped bool, err error)
}

// ReceiptAlertDispatcher 是可选扩展接口，返回实际投递成功的 chat_id 列表以便精确去重。
type ReceiptAlertDispatcher interface {
	SendAlertWithReceipts(alert PendingAlert) (sentChats []string, skipped bool, err error)
}

// PersonalAlertDispatcher 是可选扩展接口，用于向已绑定 Telegram 的成员独立投递个人 DM 告警。
type PersonalAlertDispatcher interface {
	SendPersonalAlert(member storage.Member, alert PendingAlert) (sent bool, skipped bool, err error)
}

type carpoolDispatchState struct {
	running     bool
	dirty       bool
	retired     bool
	activeCount int
	drainedCh   chan struct{}
}

// Engine 封装多车队额度计算与 6 类风控告警评估逻辑。
type Engine struct {
	store      *storage.ServerStore
	loc        *time.Location
	nowFunc    func() time.Time
	dispatcher AlertDispatcher

	retiredMap   map[int64]bool
	locksMu      sync.Mutex
	carpoolLocks map[int64]*sync.Mutex
	asyncState   map[int64]*carpoolDispatchState

	// 测试钩子（生产环境为 nil）
	asyncOnStart func(carpoolID int64)
	asyncOnExit  func(carpoolID int64)
}

// New 创建额度与风控评估引擎。
func New(store *storage.ServerStore, loc *time.Location, dispatcher AlertDispatcher) *Engine {
	if loc == nil {
		loc = DefaultLocation()
	}
	return &Engine{
		store:        store,
		loc:          loc,
		nowFunc:      func() time.Time { return time.Now().UTC() },
		dispatcher:   dispatcher,
		retiredMap:   make(map[int64]bool),
		carpoolLocks: make(map[int64]*sync.Mutex),
		asyncState:   make(map[int64]*carpoolDispatchState),
	}
}

func (e *Engine) isRetired(carpoolID int64) bool {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	return e.retiredMap[carpoolID]
}

// TriggerAsyncCheck 按 carpool_id 合并异步评估（同一车队最多 1 个运行中 + 1 个待重跑；已退休车队直接忽略）。
func (e *Engine) TriggerAsyncCheck(carpoolID int64) {
	if e == nil || carpoolID <= 0 {
		return
	}
	e.locksMu.Lock()
	if e.retiredMap[carpoolID] {
		e.locksMu.Unlock()
		return
	}
	st, ok := e.asyncState[carpoolID]
	if !ok {
		st = &carpoolDispatchState{}
		e.asyncState[carpoolID] = st
	}
	if st.retired {
		e.locksMu.Unlock()
		return
	}
	if st.running {
		st.dirty = true
		e.locksMu.Unlock()
		return
	}
	st.running = true
	st.dirty = false
	e.locksMu.Unlock()

	go func() {
		if e.asyncOnStart != nil {
			e.asyncOnStart(carpoolID)
		}
		for {
			if e.isRetired(carpoolID) {
				e.locksMu.Lock()
				if cur, ok := e.asyncState[carpoolID]; ok {
					cur.running = false
					cur.dirty = false
					if cur.activeCount == 0 {
						if cur.drainedCh != nil {
							close(cur.drainedCh)
							cur.drainedCh = nil
						}
						delete(e.asyncState, carpoolID)
						delete(e.carpoolLocks, carpoolID)
					}
				} else {
					delete(e.carpoolLocks, carpoolID)
				}
				e.locksMu.Unlock()
				if e.asyncOnExit != nil {
					e.asyncOnExit(carpoolID)
				}
				return
			}
			_, _ = e.CheckAndAlert(carpoolID)
			e.locksMu.Lock()
			cur, ok := e.asyncState[carpoolID]
			if e.retiredMap[carpoolID] || !ok || cur.retired || !cur.dirty {
				if e.retiredMap[carpoolID] || (ok && cur.retired) {
					if ok {
						cur.running = false
						cur.dirty = false
						if cur.activeCount == 0 {
							if cur.drainedCh != nil {
								close(cur.drainedCh)
								cur.drainedCh = nil
							}
							delete(e.asyncState, carpoolID)
							delete(e.carpoolLocks, carpoolID)
						}
					} else {
						delete(e.carpoolLocks, carpoolID)
					}
				} else if ok {
					cur.running = false
					cur.dirty = false
				}
				e.locksMu.Unlock()
				return
			}
			cur.dirty = false
			e.locksMu.Unlock()
		}
	}()
}

// acquireActiveCarpool 原子检查退休状态、递增 activeCount 并返回车队锁；已退休则返回 (nil, false)。
func (e *Engine) acquireActiveCarpool(carpoolID int64) (*sync.Mutex, bool) {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	if e.retiredMap[carpoolID] {
		return nil, false
	}
	st, ok := e.asyncState[carpoolID]
	if !ok {
		st = &carpoolDispatchState{}
		e.asyncState[carpoolID] = st
	}
	if st.retired {
		return nil, false
	}
	st.activeCount++
	m, ok := e.carpoolLocks[carpoolID]
	if !ok {
		m = &sync.Mutex{}
		e.carpoolLocks[carpoolID] = m
	}
	return m, true
}

func (e *Engine) releaseActiveCarpool(carpoolID int64) {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	st, ok := e.asyncState[carpoolID]
	if !ok {
		return
	}
	if st.activeCount > 0 {
		st.activeCount--
	}
	if st.retired && st.activeCount == 0 && !st.running {
		if st.drainedCh != nil {
			close(st.drainedCh)
			st.drainedCh = nil
		}
		delete(e.asyncState, carpoolID)
		delete(e.carpoolLocks, carpoolID)
	}
}

// RetireCarpool 永久标记车队已退休，等待活跃 sync/async 评估排空后清理锁与状态。
func (e *Engine) RetireCarpool(carpoolID int64) {
	if e == nil || carpoolID <= 0 {
		return
	}
	e.locksMu.Lock()
	e.retiredMap[carpoolID] = true
	st, ok := e.asyncState[carpoolID]
	if !ok {
		delete(e.carpoolLocks, carpoolID)
		e.locksMu.Unlock()
		return
	}
	st.retired = true
	st.dirty = false
	if !st.running && st.activeCount == 0 {
		delete(e.asyncState, carpoolID)
		delete(e.carpoolLocks, carpoolID)
		e.locksMu.Unlock()
		return
	}
	if st.drainedCh == nil {
		st.drainedCh = make(chan struct{})
	}
	waitCh := st.drainedCh
	e.locksMu.Unlock()
	<-waitCh
}

func (e *Engine) lockCarpool(carpoolID int64) *sync.Mutex {
	e.locksMu.Lock()
	defer e.locksMu.Unlock()
	m, ok := e.carpoolLocks[carpoolID]
	if !ok {
		m = &sync.Mutex{}
		e.carpoolLocks[carpoolID] = m
	}
	return m
}

func (e *Engine) SetDispatcher(d AlertDispatcher) {
	e.dispatcher = d
}

func (e *Engine) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		e.nowFunc = fn
	}
}

func SnapshotBucketForPoolWindow(pool, windowKey string) string {
	switch pool {
	case pricing.PoolGemini:
		if windowKey == "5h" {
			return "gemini-5h"
		}
		if windowKey == "7d" {
			return "gemini-weekly"
		}
	case pricing.PoolClaudeGPT:
		if windowKey == "5h" {
			return "3p-5h"
		}
		if windowKey == "7d" {
			return "3p-weekly"
		}
	}
	return ""
}

// isActiveFreshSnapshot 统一校验快照未过期、时间非未来（0 <= age <= maxAge）、未跨重置周期且 reset 不超过桶周期上限。
func isActiveFreshSnapshot(snap *storage.QuotaSnapshot, nowUTC time.Time, maxAge time.Duration) bool {
	if snap == nil || strings.TrimSpace(snap.ObservedAt) == "" {
		return false
	}
	obs, err := parseRFC3339(snap.ObservedAt)
	if err != nil {
		return false
	}
	age := nowUTC.Sub(obs)
	if age < 0 || age > maxAge {
		return false
	}
	if strings.TrimSpace(snap.ResetTime) != "" {
		rt, err := parseRFC3339(snap.ResetTime)
		if err != nil || !rt.After(nowUTC) {
			return false
		}
		dur := 7 * 24 * time.Hour
		if strings.HasSuffix(snap.BucketID, "-5h") {
			dur = 5 * time.Hour
		}
		if rt.After(obs.Add(dur + storage.MaxSnapshotSkew)) {
			return false
		}
		if obs.Before(rt.Add(-dur)) {
			return false
		}
	}
	return true
}

// isSnapshotValidForCycle 在基础活跃/新鲜校验之上，额外校验快照与所选周期 [NaturalStart, End] 对齐；
// 无 reset_time 的手动或满额待启快照走 freshness-only 分支。
func isSnapshotValidForCycle(snap *storage.QuotaSnapshot, nowUTC time.Time, maxAge time.Duration, bounds WindowBounds, windowKey string) bool {
	if !isActiveFreshSnapshot(snap, nowUTC, maxAge) {
		return false
	}
	if strings.TrimSpace(snap.ResetTime) == "" {
		return true
	}
	obs, err := parseRFC3339(snap.ObservedAt)
	if err != nil {
		return false
	}
	// 以未被手动起算覆盖或重置锚点截断的自然周期起点校验快照，避免手动起算/归零后把刚采集的官方快照判为过期。
	cycleLower := bounds.NaturalStart
	if cycleLower.IsZero() {
		cycleLower = bounds.Start
	}
	if obs.Before(cycleLower) || obs.After(bounds.End) {
		return false
	}
	if windowKey == "5h" || windowKey == "7d" {
		rt, err := parseRFC3339(snap.ResetTime)
		if err != nil {
			return false
		}
		diff := rt.Sub(bounds.End)
		if diff < 0 {
			diff = -diff
		}
		if diff > 10*time.Minute {
			return false
		}
	}
	return true
}

func IsSnapshotFresh(snap *storage.QuotaSnapshot, nowUTC time.Time) bool {
	return isActiveFreshSnapshot(snap, nowUTC, 24*time.Hour)
}

// recentPassedResetTime 在旧官方快照尚未收到新周期上报、但原 reset_time 刚过去且距今不足一个窗口时，
// 返回该已到达的官方重置时刻，避免轮询间隙回退到滚动窗口并把旧周期消费重新拉入统计与告警。
func recentPassedResetTime(snap *storage.QuotaSnapshot, nowUTC time.Time, winDur time.Duration) (time.Time, bool) {
	if snap == nil || strings.TrimSpace(snap.ObservedAt) == "" || strings.TrimSpace(snap.ResetTime) == "" {
		return time.Time{}, false
	}
	obs, err := parseRFC3339(snap.ObservedAt)
	if err != nil {
		return time.Time{}, false
	}
	age := nowUTC.Sub(obs)
	if age < 0 || age > 24*time.Hour {
		return time.Time{}, false
	}
	rt, err := parseRFC3339(snap.ResetTime)
	if err != nil {
		return time.Time{}, false
	}
	rtUTC := rt.UTC()
	if rtUTC.After(nowUTC) {
		return time.Time{}, false
	}
	if nowUTC.Sub(rtUTC) >= winDur {
		return time.Time{}, false
	}
	if obs.After(rtUTC) || rtUTC.After(obs.Add(winDur+storage.MaxSnapshotSkew)) {
		return time.Time{}, false
	}
	return rtUTC, true
}

// activeOfficialRolloverAnchor 当自然跨周期轮转后快照处于满额待启状态（reset_time 为空、
// reset_reason == official_rollover 且 detected_reset_at 在一个窗口期内）时，
// 返回该官方自然重置时刻作为新周期自然起点，防止旧 cycle_start_override 再次被激活。
func activeOfficialRolloverAnchor(snap *storage.QuotaSnapshot, nowUTC time.Time, winDur time.Duration) (time.Time, bool) {
	if snap == nil || strings.TrimSpace(snap.ResetTime) != "" ||
		strings.TrimSpace(snap.DetectedResetAt) == "" ||
		snap.ResetReason != storage.QuotaResetReasonOfficialRollover {
		return time.Time{}, false
	}
	detT, err := parseRFC3339(snap.DetectedResetAt)
	if err != nil {
		return time.Time{}, false
	}
	detUTC := detT.UTC()
	if detUTC.After(nowUTC) || nowUTC.Sub(detUTC) > winDur {
		return time.Time{}, false
	}
	return detUTC, true
}

// bucketDurationForWindow 返回统计窗口对应的自然周期长度。
func bucketDurationForWindow(wk string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(wk)) {
	case "5h":
		return 5 * time.Hour
	case "30d":
		return 30 * 24 * time.Hour
	case "today":
		return 24 * time.Hour
	default:
		return 7 * 24 * time.Hour
	}
}

// resolveActiveCycleStartOverride 校验手动 7d 周期起算覆盖是否在当前自然周期内仍有效：
// 必须满足 naturalStart < override <= nowUTC（且未满 7 天）；存在官方 reset_time 时还必须早于 cycleEnd。
// 当官方进入更新的自然周期（naturalStart >= override）时自动无痕失效。
func resolveActiveCycleStartOverride(raw string, naturalStart, cycleEnd time.Time, hasOfficialReset bool, nowUTC time.Time) (time.Time, bool) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, false
	}
	cs, err := parseRFC3339(raw)
	if err != nil || cs.IsZero() {
		return time.Time{}, false
	}
	cu := cs.UTC()
	if !cu.After(naturalStart) || cu.After(nowUTC) {
		return time.Time{}, false
	}
	if hasOfficialReset && !cu.Before(cycleEnd) {
		return time.Time{}, false
	}
	if !cu.Add(7 * 24 * time.Hour).After(nowUTC) {
		return time.Time{}, false
	}
	return cu, true
}

func ComputeWindowBounds(windowKey string, ps storage.PoolSetting, snap *storage.QuotaSnapshot, nowUTC time.Time, loc *time.Location) WindowBounds {
	if loc == nil {
		loc = DefaultLocation()
	}
	wk := strings.ToLower(strings.TrimSpace(windowKey))
	var bounds WindowBounds
	switch wk {
	case "5h":
		b := WindowBounds{Key: "5h", Start: nowUTC.Add(-5 * time.Hour), End: nowUTC}
		if IsSnapshotFresh(snap, nowUTC) && strings.TrimSpace(snap.ResetTime) != "" {
			if rt, err := parseRFC3339(snap.ResetTime); err == nil && rt.After(nowUTC) {
				b = WindowBounds{
					Key:       "5h",
					Start:     rt.Add(-5 * time.Hour),
					End:       rt,
					ResetTime: rt.UTC().Format(time.RFC3339),
				}
			}
		} else if passedRT, ok := recentPassedResetTime(snap, nowUTC, 5*time.Hour); ok {
			b = WindowBounds{
				Key:   "5h",
				Start: passedRT,
				End:   nowUTC,
			}
		} else if rolloverAt, ok := activeOfficialRolloverAnchor(snap, nowUTC, 5*time.Hour); ok {
			b = WindowBounds{
				Key:          "5h",
				Start:        rolloverAt,
				End:          nowUTC,
				CycleResetAt: rolloverAt.Format(time.RFC3339),
				ResetReason:  snap.ResetReason,
			}
		}
		b.NaturalStart = b.Start
		bounds = b

	case "7d":
		b := WindowBounds{Key: "7d", Start: nowUTC.Add(-7 * 24 * time.Hour), End: nowUTC}
		hasOfficialReset := false
		if IsSnapshotFresh(snap, nowUTC) && strings.TrimSpace(snap.ResetTime) != "" {
			if rt, err := parseRFC3339(snap.ResetTime); err == nil && rt.After(nowUTC) {
				b = WindowBounds{
					Key:       "7d",
					Start:     rt.Add(-7 * 24 * time.Hour),
					End:       rt,
					ResetTime: rt.UTC().Format(time.RFC3339),
				}
				hasOfficialReset = true
			}
		} else if passedRT, ok := recentPassedResetTime(snap, nowUTC, 7*24*time.Hour); ok {
			b = WindowBounds{
				Key:   "7d",
				Start: passedRT,
				End:   nowUTC,
			}
		} else if rolloverAt, ok := activeOfficialRolloverAnchor(snap, nowUTC, 7*24*time.Hour); ok {
			b = WindowBounds{
				Key:          "7d",
				Start:        rolloverAt,
				End:          nowUTC,
				CycleResetAt: rolloverAt.Format(time.RFC3339),
				ResetReason:  snap.ResetReason,
			}
		}
		b.NaturalStart = b.Start
		if ov, active := resolveActiveCycleStartOverride(ps.CycleStartOverride, b.NaturalStart, b.End, hasOfficialReset, nowUTC); active {
			b.Start = ov
			b.CycleStartIsOverride = true
			b.CycleResetAt = ""
			b.ResetReason = ""
		}
		bounds = b

	case "30d":
		start := nowUTC.Add(-30 * 24 * time.Hour)
		b := WindowBounds{Key: "30d", Start: start, End: nowUTC, NaturalStart: start}
		if strings.TrimSpace(ps.Reset30dAt) != "" {
			if detT, err := parseRFC3339(ps.Reset30dAt); err == nil &&
				detT.After(b.Start) && !detT.After(nowUTC) && !detT.After(b.End) {
				b.Start = detT.UTC()
				b.CycleResetAt = detT.UTC().Format(time.RFC3339)
				b.ResetReason = ps.Reset30dReason
			}
		}
		return b

	case "today":
		localNow := nowUTC.In(loc)
		startLocal := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
		return WindowBounds{Key: "today", Start: startLocal.UTC(), End: nowUTC, NaturalStart: startLocal.UTC()}

	default:
		return ComputeWindowBounds("7d", ps, snap, nowUTC, loc)
	}

	// 官方中途回满 / 手动归零锚点：仅允许落在本周期自然起点之后、不早于当前起点（含等于，确保覆盖旧 cycle_start_override）、
	// 非未来且不晚于重置末尾的时刻截断起点。
	if snap != nil && strings.TrimSpace(snap.DetectedResetAt) != "" && snap.ResetReason != storage.QuotaResetReasonOfficialRollover {
		if detT, err := parseRFC3339(snap.DetectedResetAt); err == nil &&
			detT.After(bounds.NaturalStart) && !detT.Before(bounds.Start) && !detT.After(nowUTC) && !detT.After(bounds.End) {
			if strings.TrimSpace(snap.ResetTime) == "" && nowUTC.Sub(detT) > bucketDurationForWindow(wk) {
				return bounds
			}
			bounds.Start = detT.UTC()
			bounds.CycleResetAt = detT.UTC().Format(time.RFC3339)
			bounds.ResetReason = snap.ResetReason
			bounds.CycleStartIsOverride = false
		}
	}
	return bounds
}

func clampRuleWindowSeconds(sec int) int {
	if sec < storage.MinRuleWindowSeconds {
		return storage.MinRuleWindowSeconds
	}
	if sec > storage.MaxRuleWindowSeconds {
		return storage.MaxRuleWindowSeconds
	}
	return sec
}

// EvaluateCarpool 计算车队在指定窗口（5h/7d/30d/today）下的完整额度、成员占比与自定义规则状态。
func (e *Engine) EvaluateCarpool(carpoolID int64, windowKey string) (*EvaluationReport, error) {
	return e.EvaluateCarpoolContext(context.Background(), carpoolID, windowKey)
}

func (e *Engine) EvaluateCarpoolContext(ctx context.Context, carpoolID int64, windowKey string) (*EvaluationReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	nowUTC := e.nowFunc().UTC()
	cp, err := e.store.GetCarpoolByIDContext(ctx, carpoolID)
	if err != nil {
		return nil, err
	}
	if cp == nil {
		return nil, storage.ErrCarpoolNotFound
	}
	members, err := e.store.ListMembersContext(ctx, carpoolID)
	if err != nil {
		return nil, err
	}
	prices, err := e.store.ListPricingContext(ctx, carpoolID)
	if err != nil {
		return nil, err
	}
	catalog := pricing.NewCatalog(prices)

	poolSettingRows, err := e.store.ListPoolSettingsContext(ctx, carpoolID)
	if err != nil {
		return nil, err
	}
	psMap := map[string]storage.PoolSetting{
		pricing.PoolGemini: {
			CarpoolID: carpoolID, Pool: pricing.PoolGemini,
			Cap5hUSD: storage.DefaultGeminiCap5hUSD, Cap7dUSD: storage.DefaultGeminiCap7dUSD, Cap30dUSD: storage.DefaultGeminiCap30dUSD,
		},
		pricing.PoolClaudeGPT: {
			CarpoolID: carpoolID, Pool: pricing.PoolClaudeGPT,
			Cap5hUSD: storage.DefaultClaudeGPTCap5hUSD, Cap7dUSD: storage.DefaultClaudeGPTCap7dUSD, Cap30dUSD: storage.DefaultClaudeGPTCap30dUSD,
		},
	}
	for _, ps := range poolSettingRows {
		psMap[ps.Pool] = ps
	}

	snapRows, err := e.store.ListQuotaSnapshotsContext(ctx, carpoolID)
	if err != nil {
		return nil, err
	}
	snapMap := make(map[string]*storage.QuotaSnapshot, len(snapRows))
	for i := range snapRows {
		snapMap[snapRows[i].BucketID] = &snapRows[i]
	}

	overrides, err := e.store.ListMemberQuotaOverridesContext(ctx, carpoolID, 0)
	if err != nil {
		return nil, err
	}
	overrideMap := make(map[string]float64, len(overrides))
	for _, o := range overrides {
		k := fmt.Sprintf("%d|%s|%s", o.MemberID, o.Pool, o.WindowKey)
		overrideMap[k] = o.QuotaPct
	}

	rules, err := e.store.ListLimitRulesContext(ctx, carpoolID)
	if err != nil {
		return nil, err
	}

	// 查询从最早活跃窗口或启用规则起点开始的全部用量
	maxStart := nowUTC.Add(-32 * 24 * time.Hour)
	for _, ps := range psMap {
		if strings.TrimSpace(ps.CycleStartOverride) != "" {
			if cs, err := parseRFC3339(ps.CycleStartOverride); err == nil && cs.Add(7*24*time.Hour).After(nowUTC) && cs.Before(maxStart) {
				maxStart = cs.UTC()
			}
		}
	}
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if r.WindowType == "rolling" {
			sec := clampRuleWindowSeconds(r.WindowSeconds)
			rs := nowUTC.Add(-time.Duration(sec) * time.Second)
			if rs.Before(maxStart) {
				maxStart = rs
			}
		}
	}
	events, err := e.store.QueryUsageEventsContext(ctx, carpoolID, maxStart, nowUTC.Add(24*time.Hour))
	if err != nil {
		return nil, err
	}
	adjRows, err := e.store.QueryUsageAdjustmentsContext(ctx, carpoolID, maxStart, nowUTC.Add(24*time.Hour))
	if err != nil {
		return nil, err
	}

	priced := make([]pricedEvent, 0, len(events))
	unconfiguredSet := make(map[string]struct{})
	for _, ev := range events {
		t, err := parseRFC3339(ev.CreatedAt)
		if err != nil {
			continue
		}
		rp := catalog.Resolve(ev.Model)
		if rp.Unconfigured {
			unconfiguredSet[ev.Model] = struct{}{}
		}
		inTok := clampNonNegInt64(ev.InputTokens)
		cacheTok := clampNonNegInt64(ev.CacheReadTokens)
		outTok := clampNonNegInt64(ev.OutputTokens)
		cost := pricing.CalculateCostUSD(inTok, cacheTok, outTok, rp)
		if math.IsNaN(cost) || math.IsInf(cost, 0) || cost < 0 {
			cost = 0
		}
		priced = append(priced, pricedEvent{
			memberID:        ev.MemberID,
			at:              t,
			pool:            rp.Pool,
			model:           ev.Model,
			costUSD:         cost,
			inputTokens:     inTok,
			cacheReadTokens: cacheTok,
			outputTokens:    outTok,
		})
	}
	unconfigured := make([]string, 0, len(unconfiguredSet))
	for m := range unconfiguredSet {
		unconfigured = append(unconfigured, m)
	}
	sort.Strings(unconfigured)

	adjs := make([]pricedAdjustment, 0, len(adjRows))
	for _, a := range adjRows {
		t, err := parseRFC3339(a.EffectiveAt)
		if err != nil {
			continue
		}
		if math.IsNaN(a.AmountUSD) || math.IsInf(a.AmountUSD, 0) {
			continue
		}
		pool := strings.ToLower(strings.TrimSpace(a.Pool))
		if pool != pricing.PoolGemini && pool != pricing.PoolClaudeGPT {
			continue
		}
		adjs = append(adjs, pricedAdjustment{
			memberID:  a.MemberID,
			at:        t,
			pool:      pool,
			amountUSD: a.AmountUSD,
		})
	}

	maxWeight := 0.0
	for _, m := range members {
		if m.Enabled && m.ShareWeight > 0 && !math.IsNaN(m.ShareWeight) && !math.IsInf(m.ShareWeight, 0) {
			w := m.ShareWeight
			if w > 1e6 {
				w = 1e6
			}
			if w > maxWeight {
				maxWeight = w
			}
		}
	}
	totalWeight := 0.0
	if maxWeight > 0 {
		for _, m := range members {
			if m.Enabled && m.ShareWeight > 0 && !math.IsNaN(m.ShareWeight) && !math.IsInf(m.ShareWeight, 0) {
				w := m.ShareWeight
				if w > 1e6 {
					w = 1e6
				}
				totalWeight = safeAdd(totalWeight, w/maxWeight)
			}
		}
	}

	poolList := []string{pricing.PoolGemini, pricing.PoolClaudeGPT}
	windowList := []string{"5h", "7d", "30d", "today"}
	allPoolSummaries := make(map[string]map[string]PoolSummary, 2)
	for _, pool := range poolList {
		allPoolSummaries[pool] = make(map[string]PoolSummary, 4)
		ps := psMap[pool]
		for _, wk := range windowList {
			bucket := SnapshotBucketForPoolWindow(pool, wk)
			var snap *storage.QuotaSnapshot
			if bucket != "" {
				snap = snapMap[bucket]
			}
			bounds := ComputeWindowBounds(wk, ps, snap, nowUTC, e.loc)
			spent, poolAdj := sumWindowSpend(priced, adjs, pool, bounds.Start, bounds.End)

			refCap := ps.Cap7dUSD
			effCap := refCap
			capSource := "reference"
			capConfidence := "reference"
			calibratedSamplePct := 0.0
			learnedCapUSD := 0.0
			persistCycleKey := ""
			persistLiveCapUSD := 0.0
			persistSampleFrac := 0.0
			switch wk {
			case "5h":
				refCap = ps.Cap5hUSD
				effCap = refCap
			case "30d":
				// 30d 仅作纯月度消费统计（与 today 保持同一纯统计语义），不再以 7d × 30/7 或 7d × 4 伪造默认限额。
				refCap = 0
				effCap = 0
				capSource = "reference"
				capConfidence = "reference"
			case "today":
				refCap = ps.Cap7dUSD
				effCap = refCap
				if weekSum, ok := allPoolSummaries[pool]["7d"]; ok &&
					(weekSum.CapSource == "calibrated" || weekSum.CapSource == "estimated") &&
					weekSum.rawEffectiveCapUSD > 0 {
					effCap = weekSum.rawEffectiveCapUSD
					capSource = weekSum.CapSource
					capConfidence = weekSum.CapConfidence
					calibratedSamplePct = weekSum.CalibratedSamplePct
					if weekSum.LearnedCapUSD > 0 {
						learnedCapUSD = weekSum.LearnedCapUSD
					}
				}
			}

			var curCal, curPrev float64
			var curCycle string
			if wk == "5h" {
				curCal = ps.Cap5hCalibrated
				curPrev = ps.Cap5hPrevCalibrated
				curCycle = strings.TrimSpace(ps.Cap5hCalibratedCycle)
			} else if wk == "7d" {
				curCal = ps.Cap7dCalibrated
				curPrev = ps.Cap7dPrevCalibrated
				curCycle = strings.TrimSpace(ps.Cap7dCalibratedCycle)
			}
			cycleKey := poolCycleKey(bounds)
			minPoolCap := MinSensiblePoolCapUSD(wk, refCap)
			isValidLearnedCap := func(v float64) bool {
				return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= minPoolCap && v <= MaxSensibleCapUSD
			}
			historicalCap := 0.0
			if wk == "5h" || wk == "7d" {
				if cycleKey == "" || curCycle != cycleKey {
					if isValidLearnedCap(curCal) {
						historicalCap = curCal
					} else if isValidLearnedCap(curPrev) {
						historicalCap = curPrev
					}
				} else if isValidLearnedCap(curPrev) {
					// Same cycle: use previous cycle baseline only so current cycle's live estimate never double-counts itself.
					historicalCap = curPrev
				}
				if isValidLearnedCap(curCal) {
					learnedCapUSD = curCal
				} else if isValidLearnedCap(curPrev) {
					learnedCapUSD = curPrev
				}
			}

			hasSnap := false
			offRemPct := 100.0
			offSrc := ""
			offObs := ""
			gapPct := 0.0
			resetStr := bounds.ResetTime
			hasLiveSample := false
			calOffUsed := 0.0
			liveCap := 0.0

			if snap != nil && isSnapshotValidForCycle(snap, nowUTC, 24*time.Hour, bounds, wk) {
				hasSnap = true
				offRemPct = clampPct(snap.RemainingFraction * 100.0)
				offSrc = snap.Source
				offObs = snap.ObservedAt
				if strings.TrimSpace(snap.ResetTime) != "" {
					resetStr = snap.ResetTime
				}
				offUsed := 1.0 - snap.RemainingFraction
				calOffUsed = offUsed
				if bounds.CycleResetAt != "" &&
					!math.IsNaN(snap.DetectedResetRemainingFraction) &&
					!math.IsInf(snap.DetectedResetRemainingFraction, 0) &&
					snap.DetectedResetRemainingFraction >= 0 &&
					snap.DetectedResetRemainingFraction <= 1.0 {
					calOffUsed = snap.DetectedResetRemainingFraction - snap.RemainingFraction
				}

				// Round-2 P1-8: 校准严格要求当前时刻与观测时刻均落在所选周期 [Start, End] 内，cutoff = min(now, obs, End)。
				// 若周期起点已被 cycle_start_override 截断（Start > NaturalStart），缺少 override 时刻的官方剩余基线，
				// 绝不可用截断后的部分消费除以整周期官方已用比例来反推或持久化池容。
				overrideTruncatedCycle := bounds.CycleStartIsOverride && bounds.Start.After(bounds.NaturalStart)
				if !overrideTruncatedCycle && (wk == "5h" || wk == "7d") && calOffUsed > 0 && strings.TrimSpace(snap.ResetTime) != "" &&
					!nowUTC.Before(bounds.Start) && nowUTC.Before(bounds.End) {
					if snapRT, rErr := parseRFC3339(snap.ResetTime); rErr == nil && snapRT.After(nowUTC) {
						if obsT, oErr := parseRFC3339(snap.ObservedAt); oErr == nil &&
							!obsT.Before(bounds.Start) && !obsT.After(bounds.End) {
							cutoff := nowUTC
							if obsT.Before(cutoff) {
								cutoff = obsT
							}
							if bounds.End.Before(cutoff) {
								cutoff = bounds.End
							}
							calSpent, _ := sumWindowSpend(priced, adjs, pool, bounds.Start, cutoff)
							if calSpent > 0 {
								calibrated := calSpent / calOffUsed
								if !math.IsNaN(calibrated) && !math.IsInf(calibrated, 0) &&
									calibrated >= minPoolCap && calibrated <= MaxSensibleCapUSD {
									hasLiveSample = true
									liveCap = calibrated
								}
							}
						}
					}
				}
			}

			if wk == "5h" || wk == "7d" {
				if hasLiveSample && calOffUsed+capThresholdEps >= MinCalibratedSampleFraction {
					capSource = "calibrated"
					calibratedSamplePct = round2(calOffUsed * 100.0)
					if cycleKey != "" {
						persistCycleKey = cycleKey
						persistLiveCapUSD = liveCap
						persistSampleFrac = calOffUsed
					}
					if historicalCap > 0 && calOffUsed+capThresholdEps < FullLiveWeightSampleFraction {
						if liveCap/historicalCap >= PlanJumpRatio || historicalCap/liveCap >= PlanJumpRatio {
							effCap = liveCap
							capConfidence = "live"
						} else {
							w := blendWeight(calOffUsed)
							effCap = (1-w)*historicalCap + w*liveCap
							capConfidence = "blended"
						}
					} else {
						effCap = liveCap
						capConfidence = "live"
					}
				} else if hasLiveSample && calOffUsed+capThresholdEps >= MinEarlyEstimateSampleFraction {
					capSource = "estimated"
					calibratedSamplePct = round2(calOffUsed * 100.0)
					if historicalCap > 0 {
						w := blendWeight(calOffUsed)
						clampedLive := liveCap
						lowClamp := historicalCap * 0.2
						highClamp := historicalCap * 5.0
						if clampedLive < lowClamp {
							clampedLive = lowClamp
						} else if clampedLive > highClamp {
							clampedLive = highClamp
						}
						effCap = (1-w)*historicalCap + w*clampedLive
						capConfidence = "blended"
					} else {
						effCap = liveCap
						capConfidence = "early"
					}
				} else if historicalCap > 0 {
					effCap = historicalCap
					capSource = "estimated"
					capConfidence = "historical"
				} else {
					effCap = refCap
					capSource = "reference"
					capConfidence = "reference"
				}
			}

			if hasSnap && snap != nil && snap.PrevRemainingFraction >= 0 && snap.PrevRemainingFraction > snap.RemainingFraction && snap.PrevObservedAt != "" && effCap > 0 {
				if prevT, err := parseRFC3339(snap.PrevObservedAt); err == nil {
					if curT, err2 := parseRFC3339(snap.ObservedAt); err2 == nil && curT.After(prevT) {
						segSpent := 0.0
						for _, pe := range priced {
							if pe.pool == pool && !pe.at.Before(prevT) && !pe.at.After(curT) {
								segSpent = safeAdd(segSpent, pe.costUSD)
							}
						}
						offDeltaPct := (snap.PrevRemainingFraction - snap.RemainingFraction) * 100.0
						repDeltaPct := safePct(segSpent, effCap)
						gapPct = offDeltaPct - repDeltaPct
					}
				}
			}

			usedPct := safePct(spent, effCap)
			remPct := clampPct(100.0 - usedPct)
			if hasSnap {
				remPct = offRemPct
			}

			allPoolSummaries[pool][wk] = PoolSummary{
				Pool:                 pool,
				WindowKey:            wk,
				ReferenceCapUSD:      round2(refCap),
				EffectiveCapUSD:      round2(effCap),
				rawEffectiveCapUSD:   effCap,
				CapSource:            capSource,
				CapConfidence:        capConfidence,
				CalibratedSamplePct:  calibratedSamplePct,
				LearnedCapUSD:        round2(learnedCapUSD),
				persistCycleKey:      persistCycleKey,
				persistLiveCapUSD:    persistLiveCapUSD,
				persistSampleFrac:    persistSampleFrac,
				SpentUSD:             round2(spent),
				ManualAdjustmentUSD:  round2(poolAdj),
				UsedPct:              round2(usedPct),
				RemainingPct:         round2(remPct),
				OfficialRemainingPct: round2(offRemPct),
				HasOfficialSnapshot:  hasSnap,
				OfficialSource:       offSrc,
				OfficialObservedAt:   offObs,
				ResetTime:            resetStr,
				WindowStart:          bounds.Start.UTC().Format(time.RFC3339),
				WindowEnd:            bounds.End.UTC().Format(time.RFC3339),
				CycleStartOverride:   ps.CycleStartOverride,
				UnreportedGapPct:     round2(gapPct),
				EffectiveCycleStart:  bounds.Start.UTC().Format(time.RFC3339),
				CycleStartIsOverride: wk == "7d" && bounds.CycleStartIsOverride,
				CycleResetAt:         bounds.CycleResetAt,
				CycleResetReason:     bounds.ResetReason,
			}
		}
	}

	resolveMemberQuota := func(m storage.Member, pool, wk string) (pct float64, source string, capUSD float64) {
		ovWK := wk
		if ovWK == "today" {
			ovWK = "7d"
		}
		k := fmt.Sprintf("%d|%s|%s", m.ID, pool, ovWK)
		if ov, ok := overrideMap[k]; ok {
			pct = ov
			source = "override"
		} else if pool == pricing.PoolGemini && m.ShareGeminiPct >= 0 {
			pct = m.ShareGeminiPct
			source = "share_pct"
		} else if pool == pricing.PoolClaudeGPT && m.Share3PPct >= 0 {
			pct = m.Share3PPct
			source = "share_pct"
		} else if totalWeight > 0 && m.Enabled && m.ShareWeight > 0 {
			pct = ((math.Min(m.ShareWeight, 1e6) / maxWeight) / totalWeight) * 100.0
			source = "weight"
		} else {
			pct = 0
			source = "weight"
		}
		rawCap := allPoolSummaries[pool][wk].rawEffectiveCapUSD
		capUSD = rawCap * (pct / 100.0)
		if math.IsNaN(capUSD) || math.IsInf(capUSD, 0) || capUSD < 0 {
			capUSD = 0
		}
		return pct, source, capUSD
	}

	resolveRulePoolCap := func(pool, refWK string) float64 {
		if refWK != "30d" {
			return allPoolSummaries[pool][refWK].rawEffectiveCapUSD
		}
		if psMap[pool].Cap30dUSD > 0 {
			return psMap[pool].Cap30dUSD
		}
		if weekCap := allPoolSummaries[pool]["7d"].rawEffectiveCapUSD; weekCap > 0 {
			return weekCap * (30.0 / 7.0)
		}
		return psMap[pool].Cap7dUSD * (30.0 / 7.0)
	}

	selectedWK := strings.ToLower(strings.TrimSpace(windowKey))
	if selectedWK != "5h" && selectedWK != "7d" && selectedWK != "30d" && selectedWK != "today" {
		selectedWK = "7d"
	}

	memberEvals := make([]MemberEvaluation, 0, len(members))
	for _, m := range members {
		hbStatus := "never"
		if strings.TrimSpace(m.LastHeartbeatAt) != "" {
			if hb, err := parseRFC3339(m.LastHeartbeatAt); err == nil {
				diff := nowUTC.Sub(hb)
				if diff <= 10*time.Minute {
					hbStatus = "online"
				} else if diff <= 60*time.Minute {
					hbStatus = "recent"
				} else {
					hbStatus = "offline_warn"
				}
			}
		}
		online := hbStatus == "online"

		benchPct := 0.0
		if totalWeight > 0 && m.Enabled && m.ShareWeight > 0 && !math.IsNaN(m.ShareWeight) && !math.IsInf(m.ShareWeight, 0) {
			w := m.ShareWeight
			if w > 1e6 {
				w = 1e6
			}
			benchPct = round2(((w / maxWeight) / totalWeight) * 100.0)
		}

		gemSpent := 0.0
		claSpent := 0.0
		gemAdj := 0.0
		claAdj := 0.0
		var totalIn, totalCache, totalOut int64
		totalEvents := 0
		poolTele := make(map[string]PoolTelemetry, 2)
		modelAggs := make(map[string]*modelAgg)
		for _, pool := range poolList {
			sum := allPoolSummaries[pool][selectedWK]
			ws, _ := parseRFC3339(sum.WindowStart)
			we, _ := parseRFC3339(sum.WindowEnd)
			var pIn, pCache, pOut int64
			pEvents := 0
			for _, pe := range priced {
				if pe.memberID != m.ID || pe.pool != pool {
					continue
				}
				if !pe.at.Before(ws) && !pe.at.After(we) {
					pIn = safeAddInt64(pIn, pe.inputTokens)
					pCache = safeAddInt64(pCache, pe.cacheReadTokens)
					pOut = safeAddInt64(pOut, pe.outputTokens)
					pEvents++
					totalIn = safeAddInt64(totalIn, pe.inputTokens)
					totalCache = safeAddInt64(totalCache, pe.cacheReadTokens)
					totalOut = safeAddInt64(totalOut, pe.outputTokens)
					totalEvents++

					aggKey := pe.pool + "\x00" + pe.model
					agg, ok := modelAggs[aggKey]
					if !ok {
						agg = &modelAgg{model: pe.model, pool: pe.pool}
						modelAggs[aggKey] = agg
					}
					agg.rawSpent = safeAdd(agg.rawSpent, pe.costUSD)
					agg.inputTokens = safeAddInt64(agg.inputTokens, pe.inputTokens)
					agg.cacheReadTokens = safeAddInt64(agg.cacheReadTokens, pe.cacheReadTokens)
					agg.outputTokens = safeAddInt64(agg.outputTokens, pe.outputTokens)
					agg.eventCount++
				}
			}
			netPoolSpent, pAdj := sumMemberWindowSpend(priced, adjs, m.ID, pool, ws, we)
			if pool == pricing.PoolGemini {
				gemSpent = netPoolSpent
				gemAdj = pAdj
			} else {
				claSpent = netPoolSpent
				claAdj = pAdj
			}
			poolTele[pool] = PoolTelemetry{
				InputTokens:     pIn,
				CacheReadTokens: pCache,
				OutputTokens:    pOut,
				CacheHitRate:    computeCacheHitRate(pIn, pCache),
				EventCount:      pEvents,
			}
		}

		quotas := make([]MemberQuotaSummary, 0, 8)
		for _, pool := range poolList {
			for _, wk := range []string{"5h", "7d", "30d", "today"} {
				sum := allPoolSummaries[pool][wk]
				ws, _ := parseRFC3339(sum.WindowStart)
				we, _ := parseRFC3339(sum.WindowEnd)
				mSpent, _ := sumMemberWindowSpend(priced, adjs, m.ID, pool, ws, we)
				pct, src, capUSD := resolveMemberQuota(m, pool, wk)
				usedPct := safePct(mSpent, capUSD)
				status := "ok"
				if wk != "today" && wk != "30d" {
					if capUSD > 0 && usedPct >= 100 {
						status = "critical"
					} else if capUSD > 0 && usedPct >= 80 {
						status = "warn"
					}
				}
				quotas = append(quotas, MemberQuotaSummary{
					Pool:        pool,
					WindowKey:   wk,
					QuotaPct:    round2(pct),
					QuotaSource: src,
					CapUSD:      round2(capUSD),
					SpentUSD:    round2(mSpent),
					rawSpentUSD: mSpent,
					UsedPct:     round2(usedPct),
					Status:      status,
				})
			}
		}

		ruleStatuses := make([]RuleStatus, 0)
		for _, r := range rules {
			if !r.Enabled {
				continue
			}
			if r.MemberID > 0 && r.MemberID != m.ID {
				continue
			}
			var rStart time.Time
			sec := clampRuleWindowSeconds(r.WindowSeconds)
			if r.WindowType == "calendar_day" {
				localNow := nowUTC.In(e.loc)
				rStart = time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, e.loc).UTC()
			} else {
				rStart = nowUTC.Add(-time.Duration(sec) * time.Second)
			}

			rSpent := 0.0
			rModels := make(map[string]*modelAgg)
			for _, pe := range priced {
				if pe.memberID != m.ID {
					continue
				}
				if r.Pool != pricing.PoolAll && pe.pool != r.Pool {
					continue
				}
				if !pe.at.Before(rStart) && !pe.at.After(nowUTC) {
					rSpent = safeAdd(rSpent, pe.costUSD)
					aggKey := pe.pool + "\x00" + pe.model
					agg, ok := rModels[aggKey]
					if !ok {
						agg = &modelAgg{model: pe.model, pool: pe.pool}
						rModels[aggKey] = agg
					}
					agg.rawSpent = safeAdd(agg.rawSpent, pe.costUSD)
					agg.inputTokens = safeAddInt64(agg.inputTokens, pe.inputTokens)
					agg.cacheReadTokens = safeAddInt64(agg.cacheReadTokens, pe.cacheReadTokens)
					agg.outputTokens = safeAddInt64(agg.outputTokens, pe.outputTokens)
					agg.eventCount++
				}
			}
			for _, a := range adjs {
				if a.memberID != m.ID {
					continue
				}
				if r.Pool != pricing.PoolAll && a.pool != r.Pool {
					continue
				}
				if !a.at.Before(rStart) && !a.at.After(nowUTC) {
					rSpent = rSpent + a.amountUSD
				}
			}
			if math.IsNaN(rSpent) || math.IsInf(rSpent, 0) || rSpent < 0 {
				rSpent = 0
			}

			baseUSD := 0.0
			refWK := r.ReferenceWindow
			if refWK != "5h" && refWK != "7d" && refWK != "30d" {
				refWK = "7d"
			}
			if r.Basis == "pool" {
				if r.Pool == pricing.PoolAll {
					baseUSD = safeAdd(resolveRulePoolCap(pricing.PoolGemini, refWK), resolveRulePoolCap(pricing.PoolClaudeGPT, refWK))
				} else {
					baseUSD = resolveRulePoolCap(r.Pool, refWK)
				}
			} else {
				resolveRuleMemberCap := func(pool string) float64 {
					pct, _, capUSD := resolveMemberQuota(m, pool, refWK)
					if refWK != "30d" {
						return capUSD
					}
					v := resolveRulePoolCap(pool, refWK) * (pct / 100.0)
					if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
						return 0
					}
					return v
				}
				if r.Pool == pricing.PoolAll {
					baseUSD = safeAdd(resolveRuleMemberCap(pricing.PoolGemini), resolveRuleMemberCap(pricing.PoolClaudeGPT))
				} else {
					baseUSD = resolveRuleMemberCap(r.Pool)
				}
			}

			usedPct := safePct(rSpent, baseUSD)
			status := "ok"
			if baseUSD > 0 {
				if r.LimitPct > 0 && usedPct >= r.LimitPct {
					status = "critical"
				} else if r.WarnPct > 0 && usedPct >= r.WarnPct {
					status = "warn"
				}
			}

			ruleStatuses = append(ruleStatuses, RuleStatus{
				RuleID:          r.ID,
				Name:            r.Name,
				Pool:            r.Pool,
				WindowType:      r.WindowType,
				WindowSeconds:   sec,
				Basis:           r.Basis,
				ReferenceWindow: refWK,
				SpentUSD:        round2(rSpent),
				BaseUSD:         round2(baseUSD),
				UsedPct:         round2(usedPct),
				WarnPct:         r.WarnPct,
				LimitPct:        r.LimitPct,
				CooldownMinutes: r.CooldownMinutes,
				Status:          status,
				TopModels:       topModels(rModels, rSpent, 3),
			})
		}

		total := safeAdd(gemSpent, claSpent)
		memberEvals = append(memberEvals, MemberEvaluation{
			Member:              m,
			Online:              online,
			HeartbeatStatus:     hbStatus,
			ShareBenchmarkPct:   benchPct,
			GeminiSpent:         round2(gemSpent),
			ClaudeSpent:         round2(claSpent),
			TotalSpent:          round2(total),
			GeminiAdjustmentUSD: round2(gemAdj),
			ClaudeAdjustmentUSD: round2(claAdj),
			ManualAdjustmentUSD: round2(gemAdj + claAdj),
			InputTokens:         totalIn,
			CacheReadTokens:     totalCache,
			OutputTokens:        totalOut,
			CacheHitRate:        computeCacheHitRate(totalIn, totalCache),
			EventCount:          totalEvents,
			PoolTelemetry:       poolTele,
			rawGeminiSpent:      gemSpent,
			rawClaudeSpent:      claSpent,
			rawTotalSpent:       total,
			Quotas:              quotas,
			RuleStatuses:        ruleStatuses,
			TopModels:           topModels(modelAggs, total, 6),
		})
	}

	teamRawTotal := 0.0
	for _, me := range memberEvals {
		teamRawTotal = safeAdd(teamRawTotal, me.rawTotalSpent)
	}
	for i := range memberEvals {
		memberEvals[i].TeamSharePct = round2(safePct(memberEvals[i].rawTotalSpent, teamRawTotal))
	}

	// 按未舍入的 rawTotalSpent 排序，确保 $0.001 vs $0.002 等亚美分消费排序精准
	sort.Slice(memberEvals, func(i, j int) bool {
		if memberEvals[i].rawTotalSpent != memberEvals[j].rawTotalSpent {
			return memberEvals[i].rawTotalSpent > memberEvals[j].rawTotalSpent
		}
		return memberEvals[i].Member.ID < memberEvals[j].Member.ID
	})

	selectedPools := []PoolSummary{
		allPoolSummaries[pricing.PoolGemini][selectedWK],
		allPoolSummaries[pricing.PoolClaudeGPT][selectedWK],
	}

	resolvedPlanName := strings.TrimSpace(cp.PlanName)
	planSource := ""
	if resolvedPlanName != "" {
		planSource = "configured"
	} else if gem7d, ok := allPoolSummaries[pricing.PoolGemini]["7d"]; ok &&
		(gem7d.CapSource == "calibrated" || (gem7d.CapSource == "estimated" && gem7d.CapConfidence != "early")) &&
		gem7d.rawEffectiveCapUSD > 0 {
		if gem7d.rawEffectiveCapUSD >= 250 {
			resolvedPlanName = "Google AI Ultra（推算）"
			planSource = "inferred"
		} else if gem7d.rawEffectiveCapUSD >= 40 {
			resolvedPlanName = "Google AI Pro（推算）"
			planSource = "inferred"
		}
	}

	return &EvaluationReport{
		Carpool:            *cp,
		ResolvedPlanName:   resolvedPlanName,
		PlanSource:         planSource,
		EvaluatedAt:        nowUTC.Format(time.RFC3339),
		WindowKey:          selectedWK,
		Pools:              selectedPools,
		AllPoolSummaries:   allPoolSummaries,
		Members:            memberEvals,
		UnconfiguredModels: unconfigured,
	}, nil
}

// ResolveAdjustmentAnchorContext 解析指定成员在某池某窗口下的当前净消耗、窗口边界与默认校准生效时间戳。
func (e *Engine) ResolveAdjustmentAnchorContext(ctx context.Context, carpoolID, memberID int64, pool, windowKey string) (*AdjustmentAnchor, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p := strings.ToLower(strings.TrimSpace(pool))
	if p != pricing.PoolGemini && p != pricing.PoolClaudeGPT {
		return nil, storage.ErrInvalidPool
	}
	wk := strings.ToLower(strings.TrimSpace(windowKey))
	if wk == "" {
		wk = "7d"
	}
	if wk != "7d" && wk != "5h" && wk != "today" {
		return nil, storage.ErrInvalidWindowKey
	}
	rep, err := e.EvaluateCarpoolContext(ctx, carpoolID, wk)
	if err != nil {
		return nil, err
	}
	var target *MemberEvaluation
	for i := range rep.Members {
		if rep.Members[i].Member.ID == memberID {
			target = &rep.Members[i]
			break
		}
	}
	if target == nil {
		return nil, storage.ErrMemberNotFound
	}
	rawSpent := 0.0
	for _, q := range target.Quotas {
		if q.Pool == p && q.WindowKey == wk {
			rawSpent = q.rawSpentUSD
			break
		}
	}
	ps := rep.AllPoolSummaries[p][wk]
	ws, err := parseRFC3339(ps.WindowStart)
	if err != nil {
		return nil, err
	}
	we, err := parseRFC3339(ps.WindowEnd)
	if err != nil {
		return nil, err
	}
	nowUTC, err := parseRFC3339(rep.EvaluatedAt)
	if err != nil {
		nowUTC = e.nowFunc().UTC()
	}

	cutoff := nowUTC
	if ps.HasOfficialSnapshot && strings.TrimSpace(ps.OfficialObservedAt) != "" {
		if obsT, oErr := parseRFC3339(ps.OfficialObservedAt); oErr == nil && !obsT.Before(ws) && obsT.Before(cutoff) {
			cutoff = obsT
		}
	}
	if we.Before(cutoff) {
		cutoff = we
	}

	var cand time.Time
	switch wk {
	case "7d":
		if strings.TrimSpace(ps.ResetTime) != "" {
			cand = ws.Add(10 * time.Minute)
			if cand.After(cutoff) {
				cand = cutoff
			}
			if cand.Before(ws) {
				cand = ws
			}
		} else {
			localNow := nowUTC.In(e.loc)
			todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, e.loc).UTC()
			cand = todayStart.Add(-1 * time.Second)
			if nowUTC.Sub(cand) < 6*time.Hour {
				cand = nowUTC.Add(-6 * time.Hour)
			}
			if cand.Before(ws.Add(time.Minute)) {
				cand = ws.Add(time.Minute)
			}
			if cand.After(nowUTC) {
				cand = nowUTC
			}
		}
	case "5h":
		if strings.TrimSpace(ps.ResetTime) != "" {
			cand = ws.Add(2 * time.Minute)
			if cand.After(cutoff) {
				cand = cutoff
			}
			if cand.Before(ws) {
				cand = ws
			}
		} else {
			cand = cutoff
			if cand.Before(ws) {
				cand = ws
			}
		}
	case "today":
		cand = nowUTC
		if cand.Before(ws) {
			cand = ws
		}
	}

	return &AdjustmentAnchor{
		Pool:               p,
		WindowKey:          wk,
		CurrentSpentUSD:    round2(rawSpent),
		RawCurrentSpentUSD: rawSpent,
		DefaultEffectiveAt: cand.UTC(),
		Bounds: WindowBounds{
			Key:          wk,
			Start:        ws,
			End:          we,
			ResetTime:    ps.ResetTime,
			NaturalStart: ws,
		},
	}, nil
}

func isMemberMuted(m storage.Member, severity string, cfg *storage.TelegramConfig, nowUTC time.Time, loc *time.Location) bool {
	if strings.TrimSpace(m.TGMutedUntil) != "" {
		if until, err := parseRFC3339(m.TGMutedUntil); err == nil && until.After(nowUTC) {
			return true
		}
	}
	if severity == "critical" {
		return false
	}
	if cfg == nil {
		return false
	}
	s := cfg.SilentStartHour
	end := cfg.SilentEndHour
	if s == end {
		return false
	}
	hour := nowUTC.In(loc).Hour()
	if s < end {
		return hour >= s && hour < end
	}
	return hour >= s || hour < end
}

func eligiblePersonalRecipients(a PendingAlert, members []storage.Member) []storage.Member {
	if len(members) == 0 {
		return nil
	}
	rk := a.RuleKey
	switch {
	case strings.HasPrefix(rk, "member_window_quota:"),
		strings.HasPrefix(rk, "custom_limit_rule:"),
		strings.HasPrefix(rk, "member_offline_during_drain:"):
		if a.MemberID <= 0 {
			return nil
		}
		for _, m := range members {
			if m.ID == a.MemberID && m.Enabled && strings.TrimSpace(m.TGUserID) != "" && m.TGNotifyAlerts {
				return []storage.Member{m}
			}
		}
		return nil

	case strings.HasPrefix(rk, "pool_low_watermark:"):
		var out []storage.Member
		for _, m := range members {
			if m.Enabled && strings.TrimSpace(m.TGUserID) != "" && m.TGNotifyPoolLow {
				out = append(out, m)
			}
		}
		return out

	default:
		return nil
	}
}

func (e *Engine) dispatchWithPolicy(carpoolID int64, tgCfg *storage.TelegramConfig, a PendingAlert, members []storage.Member, nowUTC time.Time) bool {
	if e.dispatcher == nil || e.isRetired(carpoolID) {
		return false
	}

	// Lane A: Team channel
	laneASent := false
	deliveredChats := map[string]bool{}
	if !isMuted(tgCfg, a.Severity, nowUTC, e.loc) {
		id, claimed, err := e.store.TryClaimAlertEvent(storage.AlertEvent{
			CarpoolID: carpoolID,
			MemberID:  a.MemberID,
			RuleKey:   a.RuleKey,
			Severity:  a.Severity,
			Title:     a.Title,
			Message:   a.Message,
			SentAt:    nowUTC.Format(time.RFC3339Nano),
		}, nowUTC.Add(-a.Cooldown))
		if err == nil && claimed {
			if rDisp, hasReceipts := e.dispatcher.(ReceiptAlertDispatcher); hasReceipts {
				sentChats, skipped, sendErr := rDisp.SendAlertWithReceipts(a)
				if sendErr != nil || skipped || len(sentChats) == 0 {
					_ = e.store.DeleteAlertEvent(carpoolID, id)
				} else {
					laneASent = true
					for _, cid := range sentChats {
						cTrim := strings.TrimSpace(cid)
						if cTrim != "" {
							deliveredChats[cTrim] = true
						}
					}
				}
			} else {
				sent, skipped, sendErr := e.dispatcher.SendAlert(a)
				if sendErr != nil || skipped || !sent {
					_ = e.store.DeleteAlertEvent(carpoolID, id)
				} else {
					laneASent = true
					// Legacy stub without per-chat receipts: only assume AdminChatID succeeded when target == "admin"
					if tgCfg != nil {
						target := tgCfg.NotifyWarnTarget
						if a.Severity == "critical" {
							target = tgCfg.NotifyCriticalTarget
						}
						if target == "admin" && strings.TrimSpace(tgCfg.AdminChatID) != "" {
							deliveredChats[strings.TrimSpace(tgCfg.AdminChatID)] = true
						}
					}
				}
			}
		}
	}

	// Lane B: Personal Member DMs (independent of team mute / group_chat_id / warn target)
	laneBSent := false
	if pDisp, ok := e.dispatcher.(PersonalAlertDispatcher); ok && tgCfg != nil && tgCfg.Enabled {
		recipients := eligiblePersonalRecipients(a, members)
		for _, m := range recipients {
			uid := strings.TrimSpace(m.TGUserID)
			dmKey := fmt.Sprintf("dm:%d:%s", m.ID, a.RuleKey)
			if deliveredChats[uid] {
				// ALWAYS record suppression receipt row so latest sent_at advances to nowUTC
				// even if an earlier dmKey row within cooldown exists.
				_, _ = e.store.RecordAlertEvent(storage.AlertEvent{
					CarpoolID:  carpoolID,
					MemberID:   m.ID,
					RuleKey:    dmKey,
					Severity:   a.Severity,
					Title:      a.Title,
					Message:    a.Message,
					TargetChat: "dedup:" + uid,
					SentAt:     nowUTC.Format(time.RFC3339Nano),
				})
				continue
			}
			if isMemberMuted(m, a.Severity, tgCfg, nowUTC, e.loc) {
				continue
			}
			dmID, claimed, err := e.store.TryClaimAlertEvent(storage.AlertEvent{
				CarpoolID:  carpoolID,
				MemberID:   m.ID,
				RuleKey:    dmKey,
				Severity:   a.Severity,
				Title:      a.Title,
				Message:    a.Message,
				TargetChat: "dm:" + uid,
				SentAt:     nowUTC.Format(time.RFC3339Nano),
			}, nowUTC.Add(-a.Cooldown))
			if err != nil || !claimed {
				continue
			}
			sent, skipped, sendErr := pDisp.SendPersonalAlert(m, a)
			if sendErr != nil || skipped || !sent {
				_ = e.store.DeleteAlertEvent(carpoolID, dmID)
				continue
			}
			laneBSent = true
		}
	}

	return laneASent || laneBSent
}

func (e *Engine) persistCalibratedCaps(carpoolID int64, report *EvaluationReport) {
	if e == nil || e.store == nil || report == nil || report.AllPoolSummaries == nil {
		return
	}
	for _, pool := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		for _, wk := range []string{"5h", "7d"} {
			ps, ok := report.AllPoolSummaries[pool][wk]
			if !ok || ps.persistCycleKey == "" || ps.persistSampleFrac+capThresholdEps < MinCalibratedSampleFraction {
				continue
			}
			_ = e.store.RecordCalibratedPoolCap(carpoolID, pool, wk, ps.persistCycleKey, ps.persistLiveCapUSD, ps.persistSampleFrac)
		}
	}
}

// SnapshotCalibratedCapsBeforeReset 在手动重置/强制重置锚点写入前快照当前周期已达 >=5% 的实测容量学习值。
func (e *Engine) SnapshotCalibratedCapsBeforeReset(carpoolID int64) {
	if e == nil || carpoolID <= 0 {
		return
	}
	mu, ok := e.acquireActiveCarpool(carpoolID)
	if !ok {
		return
	}
	defer e.releaseActiveCarpool(carpoolID)
	mu.Lock()
	defer mu.Unlock()
	if e.isRetired(carpoolID) {
		return
	}
	report, err := e.EvaluateCarpool(carpoolID, "7d")
	if err != nil {
		return
	}
	e.persistCalibratedCaps(carpoolID, report)
}

// CheckAndAlert 执行单车队全部 6 类风控告警规则检查（按 carpool_id 串行 + 退休门控 + 原子冷却占位）。
func (e *Engine) CheckAndAlert(carpoolID int64) ([]PendingAlert, error) {
	mu, ok := e.acquireActiveCarpool(carpoolID)
	if !ok {
		return nil, nil
	}
	defer e.releaseActiveCarpool(carpoolID)
	mu.Lock()
	defer mu.Unlock()
	if e.isRetired(carpoolID) {
		return nil, nil
	}

	nowUTC := e.nowFunc().UTC()
	report, err := e.EvaluateCarpool(carpoolID, "7d")
	if err != nil {
		return nil, err
	}
	e.persistCalibratedCaps(carpoolID, report)
	tgCfg, err := e.store.GetTelegramConfigRaw(carpoolID)
	if err != nil {
		return nil, err
	}
	thresholds := parseThresholds(tgCfg.PoolLowThresholds)
	gapThreshold := tgCfg.GapAlertPct
	if gapThreshold <= 0 {
		gapThreshold = 15
	}

	var alerts []PendingAlert

	// 1. 成员窗口配额告警（member_window_quota）
	for _, me := range report.Members {
		if !me.Member.Enabled {
			continue
		}
		for _, q := range me.Quotas {
			if q.WindowKey == "today" || q.WindowKey == "30d" {
				continue
			}
			if ps, ok := report.AllPoolSummaries[q.Pool][q.WindowKey]; ok && ps.CapConfidence == "early" {
				continue
			}
			if q.Status == "ok" {
				continue
			}
			sev := q.Status
			ruleKey := fmt.Sprintf("member_window_quota:%d:%s:%s:%s", me.Member.ID, q.Pool, q.WindowKey, sev)
			alerts = append(alerts, PendingAlert{
				CarpoolID: carpoolID,
				MemberID:  me.Member.ID,
				RuleKey:   ruleKey,
				Severity:  sev,
				Title:     fmt.Sprintf("[%s] %s %s %s 配额%s", report.Carpool.Name, me.Member.Name, pricing.PoolDisplayName(q.Pool), q.WindowKey, sevLabel(sev)),
				Message:   fmt.Sprintf("成员 %s 在 %s (%s) 已用 $%.2f / $%.2f (%.1f%%)", me.Member.Name, pricing.PoolDisplayName(q.Pool), q.WindowKey, q.SpentUSD, q.CapUSD, q.UsedPct),
				Cooldown:  60 * time.Minute,
			})
		}

		// 2. 自定义限制规则告警（custom_limit_rule）
		for _, rs := range me.RuleStatuses {
			if rs.Status == "ok" {
				continue
			}
			cdMin := rs.CooldownMinutes
			if cdMin <= 0 {
				cdMin = 30
			}
			if cdMin > storage.MaxCooldownMinutes {
				cdMin = storage.MaxCooldownMinutes
			}
			cd := time.Duration(cdMin) * time.Minute
			ruleKey := fmt.Sprintf("custom_limit_rule:%d:%d:%s", rs.RuleID, me.Member.ID, rs.Status)
			modelLine := formatTopModels(rs.TopModels)
			alerts = append(alerts, PendingAlert{
				CarpoolID: carpoolID,
				MemberID:  me.Member.ID,
				RuleKey:   ruleKey,
				Severity:  rs.Status,
				Title:     fmt.Sprintf("[%s] 规则「%s」%s", report.Carpool.Name, rs.Name, sevLabel(rs.Status)),
				Message:   fmt.Sprintf("成员 %s 已用 $%.2f / $%.2f (%.1f%%)%s", me.Member.Name, rs.SpentUSD, rs.BaseUSD, rs.UsedPct, modelLine),
				Cooldown:  cd,
			})
		}
	}

	// 3. 池子低水位 & 4. 未上报差额告警（pool_low_watermark & unreported_gap）
	for _, pool := range []string{pricing.PoolGemini, pricing.PoolClaudeGPT} {
		for _, wk := range []string{"5h", "7d"} {
			ps := report.AllPoolSummaries[pool][wk]
			if !ps.HasOfficialSnapshot {
				continue
			}
			for _, th := range thresholds {
				if ps.OfficialRemainingPct <= th {
					sev := "warn"
					if th <= 15 {
						sev = "critical"
					}
					topMembers := formatTopMembersForWindow(report.Members, pool, wk, 3)
					ruleKey := fmt.Sprintf("pool_low_watermark:%s:%s:%.0f", pool, wk, th)
					alerts = append(alerts, PendingAlert{
						CarpoolID: carpoolID,
						RuleKey:   ruleKey,
						Severity:  sev,
						Title:     fmt.Sprintf("[%s] %s (%s) 官方剩余 ≤ %.0f%%", report.Carpool.Name, pricing.PoolDisplayName(pool), wk, th),
						Message:   fmt.Sprintf("当前剩余 %.1f%%，重置时间: %s%s", ps.OfficialRemainingPct, formatResetCountdown(ps.ResetTime, nowUTC), topMembers),
						Cooldown:  6 * time.Hour,
					})
					break
				}
			}

			if ps.UnreportedGapPct > gapThreshold {
				ruleKey := fmt.Sprintf("unreported_gap:%s:%s", pool, wk)
				alerts = append(alerts, PendingAlert{
					CarpoolID: carpoolID,
					RuleKey:   ruleKey,
					Severity:  "warn",
					Title:     fmt.Sprintf("[%s] %s (%s) 检测到未上报差额", report.Carpool.Name, pricing.PoolDisplayName(pool), wk),
					Message:   fmt.Sprintf("官方新增已用与全队上报占比差额达 %.1f%%（阈值 %.1f%%），请检查是否有成员客户端离线。", ps.UnreportedGapPct, gapThreshold),
					Cooldown:  2 * time.Hour,
				})
			}
		}
	}

	// 5. 未知模型告警（unknown_model）
	if len(report.UnconfiguredModels) > 0 {
		ruleKey := "unknown_model:" + strings.Join(report.UnconfiguredModels, ",")
		alerts = append(alerts, PendingAlert{
			CarpoolID: carpoolID,
			RuleKey:   ruleKey,
			Severity:  "info",
			Title:     fmt.Sprintf("[%s] 发现 %d 个未配置定价模型", report.Carpool.Name, len(report.UnconfiguredModels)),
			Message:   fmt.Sprintf("请前往 Web 主控台「模型与定价」补录：%s", strings.Join(report.UnconfiguredModels, ", ")),
			Cooldown:  12 * time.Hour,
		})
	}

	// 6. 官方明显掉量时成员离线提醒（使用统一周期对齐检查 + 0 <= age <= 2h 且 prevObs < obs）
	snaps, _ := e.store.ListQuotaSnapshots(carpoolID)
	poolSettingRows, _ := e.store.ListPoolSettings(carpoolID)
	psByPool := make(map[string]storage.PoolSetting, len(poolSettingRows))
	for _, r := range poolSettingRows {
		psByPool[r.Pool] = r
	}
	drainDetected := false
	for _, sn := range snaps {
		poolKey := pricing.PoolClaudeGPT
		if strings.HasPrefix(sn.BucketID, "gemini-") {
			poolKey = pricing.PoolGemini
		}
		wk := "7d"
		if strings.HasSuffix(sn.BucketID, "-5h") {
			wk = "5h"
		}
		ps := psByPool[poolKey]
		bounds := ComputeWindowBounds(wk, ps, &sn, nowUTC, e.loc)
		if !isSnapshotValidForCycle(&sn, nowUTC, 2*time.Hour, bounds, wk) {
			continue
		}
		if sn.PrevRemainingFraction >= 0 && (sn.PrevRemainingFraction-sn.RemainingFraction) >= 0.03 {
			obsT, err1 := parseRFC3339(sn.ObservedAt)
			prevT, err2 := parseRFC3339(sn.PrevObservedAt)
			if err1 == nil && err2 == nil && prevT.Before(obsT) {
				obsAge := nowUTC.Sub(obsT)
				prevAge := nowUTC.Sub(prevT)
				if obsAge >= 0 && obsAge <= 2*time.Hour && prevAge >= 0 && prevAge <= 2*time.Hour {
					drainDetected = true
					break
				}
			}
		}
	}
	if drainDetected {
		for _, me := range report.Members {
			if !me.Member.Enabled {
				continue
			}
			offline := true
			if strings.TrimSpace(me.Member.LastHeartbeatAt) != "" {
				if hb, err := parseRFC3339(me.Member.LastHeartbeatAt); err == nil && nowUTC.Sub(hb) <= 2*time.Hour {
					offline = false
				}
			}
			if offline {
				ruleKey := fmt.Sprintf("member_offline_during_drain:%d", me.Member.ID)
				alerts = append(alerts, PendingAlert{
					CarpoolID: carpoolID,
					MemberID:  me.Member.ID,
					RuleKey:   ruleKey,
					Severity:  "warn",
					Title:     fmt.Sprintf("[%s] 掉量期间成员 %s 客户端离线", report.Carpool.Name, me.Member.Name),
					Message:   fmt.Sprintf("近 2 小时官方余额下降明显，成员 %s 已超过 2 小时未上报心跳。", me.Member.Name),
					Cooldown:  3 * time.Hour,
				})
			}
		}
	}

	members := make([]storage.Member, 0, len(report.Members))
	for _, me := range report.Members {
		members = append(members, me.Member)
	}
	var dispatched []PendingAlert
	for _, a := range alerts {
		if e.dispatchWithPolicy(carpoolID, tgCfg, a, members, nowUTC) {
			dispatched = append(dispatched, a)
		}
	}
	return dispatched, nil
}

// NotifyMemberJoined 发送新成员上车通知（统一走静音/静音时段/冷却链路）。
func (e *Engine) NotifyMemberJoined(carpoolID int64, member storage.Member, clientType string) {
	e.notifyMemberEvent(carpoolID, member, fmt.Sprintf("member_joined:%d", member.ID), "新成员上车",
		fmt.Sprintf("成员 %s (%s) 已通过 %s 客户端自动加入车队。", member.Name, member.Email, clientType), time.Minute)
}

// NotifyMemberDeviceBound 发送已有成员绑定新设备通知（统一走静音/静音时段/冷却链路）。
func (e *Engine) NotifyMemberDeviceBound(carpoolID int64, member storage.Member, clientType string) {
	e.notifyMemberEvent(carpoolID, member, fmt.Sprintf("member_device_bound:%d:%s", member.ID, clientType), "成员绑定新设备",
		fmt.Sprintf("成员 %s (%s) 通过 %s 客户端绑定/更新了设备。", member.Name, member.Email, clientType), 5*time.Minute)
}

// officialResetBucketLabel 返回用于通知的配额桶友好名称。
func officialResetBucketLabel(bucketID string) string {
	switch strings.TrimSpace(bucketID) {
	case "gemini-weekly":
		return "Gemini 7d 周池"
	case "gemini-5h":
		return "Gemini 5h 池"
	case "3p-weekly":
		return "Claude/GPT 7d 周池"
	case "3p-5h":
		return "Claude/GPT 5h 池"
	default:
		return bucketID
	}
}

// NotifyPoolOfficialReset 在检测到同周期官方配额回升后，向团队频道发送轻量重置提示（仅 Lane A）。
func (e *Engine) NotifyPoolOfficialReset(carpoolID int64, bucketID string, prevRemPct, newRemPct float64, detectedResetAt string) {
	if e == nil || carpoolID <= 0 {
		return
	}
	// 与 CheckAndAlert 相同的活跃租约协议：通知期间阻止车队被回收，退役后不再发送。
	mu, ok := e.acquireActiveCarpool(carpoolID)
	if !ok {
		return
	}
	defer e.releaseActiveCarpool(carpoolID)
	mu.Lock()
	defer mu.Unlock()
	if e.isRetired(carpoolID) {
		return
	}
	cp, err := e.store.GetCarpoolByID(carpoolID)
	if err != nil || cp == nil {
		return
	}
	tgCfg, err := e.store.GetTelegramConfigRaw(carpoolID)
	if err != nil || tgCfg == nil {
		return
	}
	bucketID = strings.TrimSpace(bucketID)
	bucketLabel := officialResetBucketLabel(bucketID)
	resetDisplay := detectedResetAt
	if t, pErr := parseRFC3339(detectedResetAt); pErr == nil {
		resetDisplay = t.In(e.loc).Format("2006-01-02 15:04")
	}
	msg := fmt.Sprintf("官方剩余从 %.1f%% 回升至 %.1f%%，已自动将本周期统计起点对齐至 %s（7d/30d/今日历史账单不受影响）。",
		prevRemPct, newRemPct, resetDisplay)
	if strings.HasSuffix(bucketID, "-weekly") {
		msg = fmt.Sprintf("官方剩余从 %.1f%% 回升至 %.1f%%，已自动将 7d 与 30d 统计起点对齐至 %s（今日历史账单完整保留）。",
			prevRemPct, newRemPct, resetDisplay)
	}
	e.dispatchWithPolicy(carpoolID, tgCfg, PendingAlert{
		CarpoolID: carpoolID,
		RuleKey:   "pool_official_reset:" + bucketID,
		Severity:  "info",
		Title:     fmt.Sprintf("[%s] %s检测到官方重置", cp.Name, bucketLabel),
		Message:   msg,
		Cooldown:  30 * time.Minute,
	}, nil, e.nowFunc().UTC())
}

func (e *Engine) notifyMemberEvent(carpoolID int64, member storage.Member, ruleKey, titleSuffix, msg string, cooldown time.Duration) {
	cp, err := e.store.GetCarpoolByID(carpoolID)
	if err != nil || cp == nil {
		return
	}
	tgCfg, err := e.store.GetTelegramConfigRaw(carpoolID)
	if err != nil {
		return
	}
	e.dispatchWithPolicy(carpoolID, tgCfg, PendingAlert{
		CarpoolID: carpoolID,
		MemberID:  member.ID,
		RuleKey:   ruleKey,
		Severity:  "info",
		Title:     fmt.Sprintf("[%s] %s", cp.Name, titleSuffix),
		Message:   msg,
		Cooldown:  cooldown,
	}, nil, e.nowFunc().UTC())
}

func (e *Engine) CheckAllCarpools() {
	cps, err := e.store.ListCarpools()
	if err != nil {
		return
	}
	for _, cp := range cps {
		_, _ = e.CheckAndAlert(cp.ID)
	}
}

func isMuted(cfg *storage.TelegramConfig, severity string, nowUTC time.Time, loc *time.Location) bool {
	if cfg == nil {
		return false
	}
	if strings.TrimSpace(cfg.MutedUntil) != "" {
		if until, err := parseRFC3339(cfg.MutedUntil); err == nil && until.After(nowUTC) {
			return true
		}
	}
	if severity == "critical" {
		return false
	}
	s := cfg.SilentStartHour
	end := cfg.SilentEndHour
	if s == end {
		return false
	}
	hour := nowUTC.In(loc).Hour()
	if s < end {
		return hour >= s && hour < end
	}
	return hour >= s || hour < end
}

func parseThresholds(raw string) []float64 {
	parts := strings.Split(raw, ",")
	out := make([]float64, 0, len(parts))
	for _, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err == nil && v > 0 && v <= 100 {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		out = []float64{50, 20, 10}
	}
	sort.Float64s(out)
	return out
}

type modelAgg struct {
	model           string
	pool            string
	rawSpent        float64
	inputTokens     int64
	cacheReadTokens int64
	outputTokens    int64
	eventCount      int
}

func topModels(aggs map[string]*modelAgg, total float64, limit int) []ModelBreakdown {
	if len(aggs) == 0 || limit <= 0 {
		return nil
	}
	rawList := make([]*modelAgg, 0, len(aggs))
	for _, a := range aggs {
		if a == nil || (a.rawSpent <= 0 && a.eventCount <= 0) {
			continue
		}
		rawList = append(rawList, a)
	}
	if len(rawList) == 0 {
		return nil
	}
	sort.Slice(rawList, func(i, j int) bool {
		if rawList[i].rawSpent != rawList[j].rawSpent {
			return rawList[i].rawSpent > rawList[j].rawSpent
		}
		if rawList[i].eventCount != rawList[j].eventCount {
			return rawList[i].eventCount > rawList[j].eventCount
		}
		if rawList[i].model != rawList[j].model {
			return rawList[i].model < rawList[j].model
		}
		return rawList[i].pool < rawList[j].pool
	})
	if len(rawList) > limit {
		rawList = rawList[:limit]
	}
	list := make([]ModelBreakdown, 0, len(rawList))
	for _, rm := range rawList {
		list = append(list, ModelBreakdown{
			Model:           rm.model,
			Pool:            rm.pool,
			SpentUSD:        round2(rm.rawSpent),
			SharePct:        round2(safePct(rm.rawSpent, total)),
			InputTokens:     rm.inputTokens,
			CacheReadTokens: rm.cacheReadTokens,
			OutputTokens:    rm.outputTokens,
			EventCount:      rm.eventCount,
		})
	}
	return list
}

func clampNonNegInt64(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func safeAddInt64(a, b int64) int64 {
	if a < 0 {
		a = 0
	}
	if b < 0 {
		b = 0
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func computeCacheHitRate(inputTokens, cacheReadTokens int64) float64 {
	in := clampNonNegInt64(inputTokens)
	cache := clampNonNegInt64(cacheReadTokens)
	if cache == 0 {
		return 0
	}
	denom := float64(in) + float64(cache)
	if denom <= 0 {
		return 0
	}
	return round2(safePct(float64(cache), denom))
}

func formatTopModels(list []ModelBreakdown) string {
	if len(list) == 0 {
		return ""
	}
	parts := make([]string, 0, len(list))
	for _, m := range list {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", m.Model, m.SharePct))
	}
	return "\nTop 模型: " + strings.Join(parts, " / ")
}

func formatTopMembersForWindow(members []MemberEvaluation, pool, wk string, limit int) string {
	type item struct {
		name  string
		spent float64
	}
	list := make([]item, 0, len(members))
	for _, m := range members {
		s := 0.0
		for _, q := range m.Quotas {
			if q.Pool == pool && q.WindowKey == wk {
				s = q.rawSpentUSD
				break
			}
		}
		if s > 0 {
			list = append(list, item{name: m.Member.Name, spent: s})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].spent > list[j].spent })
	if len(list) == 0 {
		return ""
	}
	if len(list) > limit {
		list = list[:limit]
	}
	parts := make([]string, 0, len(list))
	for _, it := range list {
		parts = append(parts, fmt.Sprintf("%s($%.2f)", it.name, it.spent))
	}
	return "\nTop 成员: " + strings.Join(parts, " / ")
}

func formatResetCountdown(resetISO string, nowUTC time.Time) string {
	if strings.TrimSpace(resetISO) == "" {
		return "未知"
	}
	rt, err := parseRFC3339(resetISO)
	if err != nil {
		return resetISO
	}
	diff := rt.Sub(nowUTC)
	if diff <= 0 {
		return "即将重置"
	}
	if diff < time.Minute {
		return "不足1分钟后"
	}
	totalMins := int(diff / time.Minute)
	days := totalMins / 1440
	hours := (totalMins % 1440) / 60
	mins := totalMins % 60
	if days >= 1 {
		if hours > 0 {
			return fmt.Sprintf("%d天 %d小时后", days, hours)
		}
		return fmt.Sprintf("%d天后", days)
	}
	if hours >= 1 {
		if mins > 0 {
			return fmt.Sprintf("%d小时 %d分钟后", hours, mins)
		}
		return fmt.Sprintf("%d小时后", hours)
	}
	return fmt.Sprintf("%d分钟后", mins)
}

func sevLabel(sev string) string {
	switch sev {
	case "critical":
		return "触达上限"
	case "warn":
		return "接近预警"
	default:
		return "通知"
	}
}

func safeAdd(a, b float64) float64 {
	sum := a + b
	if math.IsNaN(sum) || math.IsInf(sum, 0) {
		if a > 0 || b > 0 {
			return math.MaxFloat64 / 4
		}
		return 0
	}
	return sum
}

func safePct(numerator, denominator float64) float64 {
	if denominator <= 0 || math.IsNaN(denominator) || math.IsInf(denominator, 0) {
		return 0
	}
	if numerator <= 0 || math.IsNaN(numerator) || math.IsInf(numerator, 0) {
		return 0
	}
	v := (numerator / denominator) * 100.0
	if math.IsNaN(v) {
		return 0
	}
	if math.IsInf(v, 1) || v > 999999.99 {
		return 999999.99
	}
	if v < 0 {
		return 0
	}
	return v
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	r := math.Round(v*100) / 100
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}

func parseRFC3339(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	return time.Parse(time.RFC3339, s)
}
