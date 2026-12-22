package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/agy-quota/agy-quota/internal/config"
	"github.com/agy-quota/agy-quota/internal/pricing"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/internal/version"
	"github.com/agy-quota/agy-quota/web"
)

// Options 用于自定义采集器运行参数。
type Options struct {
	ConfigPath   string
	DBPath       string
	DefaultRoots []scanner.SourceRoot
}

// Agent 封装只读增量扫描、本地 SQLite 缓存、远端断点续传上报与本机 Web 界面。
type Agent struct {
	cfgPath      string
	store        *storage.AgentStore
	defaultRoots []scanner.SourceRoot
	httpClient   *http.Client
	catalog      *pricing.Catalog
	loc          *time.Location
	mux          *http.ServeMux
	staticFS     http.FileSystem

	mu               sync.RWMutex
	cfg              *config.AgentConfig
	sourceStatuses   []scanner.SourceStatus
	lastScanAt       string
	lastSyncAt       string
	lastSyncError    string
	remoteConnected  bool
	remoteMemberName string
}

// New 创建采集器实例。
func New(cfg *config.AgentConfig, store *storage.AgentStore, opts Options) *Agent {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	roots := opts.DefaultRoots
	if roots == nil {
		roots = scanner.DefaultSourceRoots()
	}
	sub, _ := fs.Sub(web.StaticFiles, "static")

	a := &Agent{
		cfgPath:      opts.ConfigPath,
		store:        store,
		defaultRoots: roots,
		httpClient:   &http.Client{Timeout: 15 * time.Second},
		catalog:      pricing.NewCatalog(pricing.DefaultPrices()),
		loc:          loc,
		mux:          http.NewServeMux(),
		staticFS:     http.FS(sub),
		cfg:          cfg,
	}
	a.registerRoutes()
	return a
}

// ServeHTTP 实现 http.Handler 接口。
func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mux.ServeHTTP(w, r)
}

// StartBackground 启动后台定时扫描与批量上报协程。
func (a *Agent) StartBackground(ctx context.Context) {
	_, _ = a.ScanOnce()
	_ = a.SyncOnce()

	a.mu.RLock()
	scanSec := a.cfg.ScanIntervalSec
	syncSec := a.cfg.SyncIntervalSec
	a.mu.RUnlock()
	if scanSec < 3 {
		scanSec = 10
	}
	if syncSec < 5 {
		syncSec = 15
	}

	scanTicker := time.NewTicker(time.Duration(scanSec) * time.Second)
	syncTicker := time.NewTicker(time.Duration(syncSec) * time.Second)

	go func() {
		defer scanTicker.Stop()
		defer syncTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-scanTicker.C:
				_, _ = a.ScanOnce()
			case <-syncTicker.C:
				_ = a.SyncOnce()
			}
		}
	}()
}

// ScanSummary 返回单次扫描的统计结果。
type ScanSummary struct {
	FilesDiscovered int `json:"files_discovered"`
	FilesUpdated    int `json:"files_updated"`
	UsageAdded      int `json:"usage_added"`
	RateLimitsAdded int `json:"rate_limits_added"`
}

// ScanOnce 只读增量扫描所有默认与自定义目录下的 transcript.jsonl。
func (a *Agent) ScanOnce() (ScanSummary, error) {
	a.mu.RLock()
	extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
	paused := a.cfg.Paused
	a.mu.RUnlock()

	files, statuses := scanner.DiscoverTranscripts(a.defaultRoots, extraDirs)
	summary := ScanSummary{FilesDiscovered: len(files)}

	for _, f := range files {
		fo, err := a.store.GetFileOffset(f.Path)
		if err != nil {
			continue
		}
		// 文件大小未变化且未截断，直接跳过以降低 I/O。
		if f.Size == fo.Offset {
			continue
		}
		res, err := scanner.ScanFileIncremental(f.Path, fo.Offset, fo.LastModel)
		if err != nil {
			continue
		}
		summary.FilesUpdated++
		uAdded, lAdded, err := a.store.SaveScannedRecords(res.UsageRecords, res.RateLimits, paused)
		if err != nil {
			continue
		}
		summary.UsageAdded += uAdded
		summary.RateLimitsAdded += lAdded
		_ = a.store.SaveFileOffset(f.Path, res.NewOffset, res.LastModel)
	}

	a.mu.Lock()
	a.sourceStatuses = statuses
	a.lastScanAt = time.Now().UTC().Format(time.RFC3339)
	a.mu.Unlock()
	return summary, nil
}

// SyncOnce 将本地未同步的脱敏记录批量幂等上报到远端服务端，并附带心跳。
func (a *Agent) SyncOnce() error {
	a.mu.RLock()
	serverURL := strings.TrimRight(a.cfg.ServerURL, "/")
	token := strings.TrimSpace(a.cfg.Token)
	paused := a.cfg.Paused
	a.mu.RUnlock()

	if serverURL == "" || token == "" {
		a.mu.Lock()
		a.remoteConnected = false
		a.lastSyncError = ""
		a.mu.Unlock()
		return nil
	}

	// 暂停上报（个人号模式）时跳过上传，不向拼车账本同步任何新数据。
	if paused {
		return nil
	}

	sentAny := false
	for {
		usageRows, err := a.store.GetPendingUsage(200)
		if err != nil {
			return err
		}
		rlRows, err := a.store.GetPendingRateLimits(50)
		if err != nil {
			return err
		}
		if len(usageRows) == 0 && len(rlRows) == 0 && sentAny {
			break
		}

		usagePayload := make([]scanner.UsageRecord, 0, len(usageRows))
		usageIDs := make([]int64, 0, len(usageRows))
		for _, r := range usageRows {
			usagePayload = append(usagePayload, scanner.UsageRecord{
				SessionHash:     r.SessionHash,
				StepIndex:       r.StepIndex,
				CreatedAt:       r.CreatedAt,
				Model:           r.Model,
				InputTokens:     r.InputTokens,
				CacheReadTokens: r.CacheReadTokens,
				OutputTokens:    r.OutputTokens,
			})
			usageIDs = append(usageIDs, r.ID)
		}

		rlPayload := make([]scanner.RateLimitRecord, 0, len(rlRows))
		rlIDs := make([]int64, 0, len(rlRows))
		for _, r := range rlRows {
			rlPayload = append(rlPayload, scanner.RateLimitRecord{
				SessionHash:   r.SessionHash,
				StepIndex:     r.StepIndex,
				CreatedAt:     r.CreatedAt,
				Pool:          r.Pool,
				ErrorCategory: r.ErrorCategory,
			})
			rlIDs = append(rlIDs, r.ID)
		}

		memberName, err := a.postIngest(serverURL, token, usagePayload, rlPayload)
		if err != nil {
			a.mu.Lock()
			a.remoteConnected = false
			a.lastSyncError = err.Error()
			a.mu.Unlock()
			return err
		}

		_ = a.store.MarkUsageSynced(usageIDs)
		_ = a.store.MarkRateLimitsSynced(rlIDs)

		a.mu.Lock()
		a.remoteConnected = true
		a.remoteMemberName = memberName
		a.lastSyncAt = time.Now().UTC().Format(time.RFC3339)
		a.lastSyncError = ""
		a.mu.Unlock()

		sentAny = true
		if len(usageRows) < 200 && len(rlRows) < 50 {
			break
		}
	}
	return nil
}

func (a *Agent) postIngest(serverURL, token string, usage []scanner.UsageRecord, limits []scanner.RateLimitRecord) (string, error) {
	bodyBytes, err := json.Marshal(map[string]any{
		"agent_version": version.Version,
		"agent_os":      runtime.GOOS + "/" + runtime.GOARCH,
		"usage":         usage,
		"rate_limits":   limits,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, serverURL+"/api/ingest", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("连接服务端失败: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBytes, &errObj)
		if errObj.Error != "" {
			return "", fmt.Errorf("服务端拒绝 (%d): %s", resp.StatusCode, errObj.Error)
		}
		return "", fmt.Errorf("服务端返回异常状态码 %d", resp.StatusCode)
	}

	var okObj struct {
		MemberName string `json:"member_name"`
	}
	_ = json.Unmarshal(respBytes, &okObj)
	return okObj.MemberName, nil
}

func (a *Agent) registerRoutes() {
	a.mux.HandleFunc("GET /api/local/status", a.handleLocalStatus)
	a.mux.HandleFunc("GET /api/local/team", a.handleLocalTeam)
	a.mux.HandleFunc("POST /api/local/config", a.handleUpdateConfig)
	a.mux.HandleFunc("POST /api/local/pause", a.handleTogglePause)
	a.mux.HandleFunc("POST /api/local/sync", a.handleManualSync)
	a.mux.HandleFunc("POST /api/local/calibrate", a.handleLocalCalibrate)

	a.mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	fileServer := http.StripPrefix("/static/", http.FileServer(a.staticFS))
	a.mux.Handle("GET /static/", fileServer)
	a.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := web.StaticFiles.ReadFile("static/agent.html")
		if err != nil {
			http.Error(w, "客户端页面缺失", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}

type localModelStat struct {
	Model           string  `json:"model"`
	Pool            string  `json:"pool"`
	CostUSD         float64 `json:"cost_usd"`
	InputTokens     int64   `json:"input_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	EventCount      int     `json:"event_count"`
	Unconfigured    bool    `json:"unconfigured"`
}

func (a *Agent) handleLocalStatus(w http.ResponseWriter, r *http.Request) {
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

	nowUTC := time.Now().UTC()
	var startUTC time.Time
	switch window {
	case "5h":
		startUTC = nowUTC.Add(-5 * time.Hour)
	case "today":
		ln := nowUTC.In(a.loc)
		startUTC = time.Date(ln.Year(), ln.Month(), ln.Day(), 0, 0, 0, 0, a.loc).UTC()
	case "30d":
		startUTC = nowUTC.Add(-30 * 24 * time.Hour)
	default:
		startUTC = nowUTC.Add(-7 * 24 * time.Hour)
	}

	rows, err := a.store.QueryLocalUsageSince(startUTC, nowUTC)
	if err != nil {
		writeAgentError(w, http.StatusInternalServerError, "读取本地缓存失败")
		return
	}
	syncStats, _ := a.store.GetSyncStats()

	var totalCost, geminiCost, claudeCost float64
	var inTok, cacheTok, outTok int64
	var eventCount int
	byModel := make(map[string]*localModelStat)

	for _, row := range rows {
		rp := a.catalog.Resolve(row.Model)
		cost := pricing.CalcCostUSD(row.InputTokens, row.CacheReadTokens, row.OutputTokens, rp)
		if rp.Pool == pricing.PoolClaudeGPT {
			claudeCost += cost
		} else {
			geminiCost += cost
		}
		if poolFilter != pricing.PoolAll && rp.Pool != poolFilter {
			continue
		}
		totalCost += cost
		inTok += row.InputTokens
		cacheTok += row.CacheReadTokens
		outTok += row.OutputTokens
		eventCount++

		ms, ok := byModel[row.Model]
		if !ok {
			ms = &localModelStat{Model: row.Model, Pool: rp.Pool, Unconfigured: rp.Unconfigured}
			byModel[row.Model] = ms
		}
		ms.CostUSD += cost
		ms.InputTokens += row.InputTokens
		ms.CacheReadTokens += row.CacheReadTokens
		ms.OutputTokens += row.OutputTokens
		ms.EventCount++
	}

	models := make([]localModelStat, 0, len(byModel))
	for _, m := range byModel {
		cp := *m
		cp.CostUSD = math.Round(cp.CostUSD*10000) / 10000
		models = append(models, cp)
	}
	sort.Slice(models, func(i, j int) bool {
		if models[i].CostUSD != models[j].CostUSD {
			return models[i].CostUSD > models[j].CostUSD
		}
		return models[i].Model < models[j].Model
	})

	a.mu.RLock()
	cfgSnapshot := map[string]any{
		"server_url":        a.cfg.ServerURL,
		"has_token":         a.cfg.Token != "",
		"token_prefix":      maskToken(a.cfg.Token),
		"paused":            a.cfg.Paused,
		"extra_dirs":        a.cfg.ExtraDirs,
		"listen_addr":       a.cfg.ListenAddr,
		"scan_interval_sec": a.cfg.ScanIntervalSec,
		"sync_interval_sec": a.cfg.SyncIntervalSec,
	}
	sources := append([]scanner.SourceStatus(nil), a.sourceStatuses...)
	lastScanAt := a.lastScanAt
	lastSyncAt := a.lastSyncAt
	lastSyncError := a.lastSyncError
	remoteConnected := a.remoteConnected
	remoteMemberName := a.remoteMemberName
	a.mu.RUnlock()

	cacheHitRate := 0.0
	if inTok+cacheTok > 0 {
		cacheHitRate = math.Round(float64(cacheTok)/float64(inTok+cacheTok)*10000) / 100
	}

	writeAgentJSON(w, http.StatusOK, map[string]any{
		"version": version.Version,
		"os":      runtime.GOOS + "/" + runtime.GOARCH,
		"window":  window,
		"pool":    poolFilter,
		"config":  cfgSnapshot,
		"runtime": map[string]any{
			"last_scan_at":       lastScanAt,
			"last_sync_at":       lastSyncAt,
			"last_sync_error":    lastSyncError,
			"remote_connected":   remoteConnected,
			"remote_member_name": remoteMemberName,
		},
		"sources":    sources,
		"sync_stats": syncStats,
		"local_summary": map[string]any{
			"total_cost_usd":      math.Round(totalCost*10000) / 10000,
			"gemini_cost_usd":     math.Round(geminiCost*10000) / 10000,
			"claude_gpt_cost_usd": math.Round(claudeCost*10000) / 10000,
			"input_tokens":        inTok,
			"cache_read_tokens":   cacheTok,
			"output_tokens":       outTok,
			"cache_hit_rate":      cacheHitRate,
			"event_count":         eventCount,
			"models":              models,
		},
	})
}

func (a *Agent) handleLocalTeam(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	serverURL := strings.TrimRight(a.cfg.ServerURL, "/")
	token := strings.TrimSpace(a.cfg.Token)
	a.mu.RUnlock()

	if serverURL == "" || token == "" {
		writeAgentJSON(w, http.StatusOK, map[string]any{
			"configured": false,
		})
		return
	}

	q := url.Values{}
	if wParam := r.URL.Query().Get("window"); wParam != "" {
		q.Set("window", wParam)
	}
	if pParam := r.URL.Query().Get("pool"); pParam != "" {
		q.Set("pool", pParam)
	}

	req, err := http.NewRequest(http.MethodGet, serverURL+"/api/dashboard?"+q.Encode(), nil)
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, "服务端地址格式无效")
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		writeAgentError(w, http.StatusBadGateway, "无法连接远端服务端: "+err.Error())
		return
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
		return
	}

	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		writeAgentError(w, http.StatusBadGateway, "远端返回数据解析失败")
		return
	}
	writeAgentJSON(w, http.StatusOK, map[string]any{
		"configured": true,
		"dashboard":  parsed,
	})
}

type updateConfigRequest struct {
	ServerURL  string   `json:"server_url"`
	Token      string   `json:"token"`
	ClearToken bool     `json:"clear_token"`
	Paused     *bool    `json:"paused"`
	ExtraDirs  []string `json:"extra_dirs"`
}

func (a *Agent) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req updateConfigRequest
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "配置参数无效")
		return
	}

	a.mu.Lock()
	a.cfg.ServerURL = strings.TrimRight(strings.TrimSpace(req.ServerURL), "/")
	if req.ClearToken {
		a.cfg.Token = ""
	} else if strings.TrimSpace(req.Token) != "" {
		a.cfg.Token = strings.TrimSpace(req.Token)
	}
	if req.Paused != nil {
		a.cfg.Paused = *req.Paused
	}
	if req.ExtraDirs != nil {
		a.cfg.ExtraDirs = req.ExtraDirs
	}
	a.cfg.Normalize()
	var saveErr error
	if a.cfgPath != "" {
		saveErr = config.SaveAgentConfig(a.cfgPath, a.cfg)
	}
	a.mu.Unlock()

	if saveErr != nil {
		writeAgentError(w, http.StatusInternalServerError, "保存本地配置失败: "+saveErr.Error())
		return
	}

	_, _ = a.ScanOnce()
	syncErr := a.SyncOnce()
	resp := map[string]any{"ok": true}
	if syncErr != nil {
		resp["sync_warning"] = syncErr.Error()
	}
	writeAgentJSON(w, http.StatusOK, resp)
}

func (a *Agent) handleTogglePause(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "参数无效")
		return
	}
	a.mu.Lock()
	a.cfg.Paused = req.Paused
	if a.cfgPath != "" {
		_ = config.SaveAgentConfig(a.cfgPath, a.cfg)
	}
	a.mu.Unlock()

	writeAgentJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"paused": req.Paused,
	})
}

func (a *Agent) handleManualSync(w http.ResponseWriter, r *http.Request) {
	scanSummary, scanErr := a.ScanOnce()
	syncErr := a.SyncOnce()
	resp := map[string]any{
		"ok":           scanErr == nil && syncErr == nil,
		"scan_summary": scanSummary,
	}
	if scanErr != nil {
		resp["scan_error"] = scanErr.Error()
	}
	if syncErr != nil {
		resp["sync_error"] = syncErr.Error()
	}
	writeAgentJSON(w, http.StatusOK, resp)
}

func (a *Agent) handleLocalCalibrate(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	serverURL := strings.TrimRight(a.cfg.ServerURL, "/")
	token := strings.TrimSpace(a.cfg.Token)
	a.mu.RUnlock()

	if serverURL == "" || token == "" {
		writeAgentError(w, http.StatusBadRequest, "请先绑定远端服务端与专属 Token 再提交全队限流校准")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, "读取请求失败")
		return
	}

	req, err := http.NewRequest(http.MethodPost, serverURL+"/api/calibrations", bytes.NewReader(body))
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, "服务端地址无效")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		writeAgentError(w, http.StatusBadGateway, "连接远端服务端失败: "+err.Error())
		return
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

func maskToken(tok string) string {
	t := strings.TrimSpace(tok)
	if t == "" {
		return ""
	}
	if len(t) <= 12 {
		return t + "..."
	}
	return t[:12] + "..."
}

func writeAgentJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAgentError(w http.ResponseWriter, status int, msg string) {
	writeAgentJSON(w, status, map[string]any{"error": msg})
}
