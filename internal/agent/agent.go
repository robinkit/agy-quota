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
	ConfigPath     string
	DBPath         string
	DefaultRoots   []scanner.SourceRoot
	AppStoragePath string
	LogLocation    *time.Location
}

// Agent 封装只读增量扫描、本地 SQLite 缓存、远端断点续传上报与本机 Web 界面。
type Agent struct {
	cfgPath         string
	store           *storage.AgentStore
	defaultRoots    []scanner.SourceRoot
	accountResolver *scanner.AccountResolver
	httpClient      *http.Client
	catalog         *pricing.Catalog
	loc             *time.Location
	mux             *http.ServeMux
	staticFS        http.FileSystem

	mu                    sync.RWMutex
	cfg                   *config.AgentConfig
	sourceStatuses        []scanner.SourceStatus
	lastScanAt            string
	lastSyncAt            string
	lastSyncError         string
	remoteConnected       bool
	remoteMemberName      string
	remoteMemberEmail     string
	remoteCarpoolName     string
	remoteBoundConfigured bool
}

// JoinResult 表示采集器通过拼车码 + 邮箱一键上车后的结果（不含拼车码明文）。
type JoinResult struct {
	CarpoolName       string `json:"carpool_name"`
	MemberName        string `json:"member_name"`
	MemberEmail       string `json:"member_email"`
	MemberRole        string `json:"member_role"`
	DeviceTokenPrefix string `json:"device_token_prefix"`
	Reclaimed         bool   `json:"reclaimed"`
}

const (
	agentStrictCSPHeader      = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
	agentNoCacheControlHeader = "no-store, no-cache, must-revalidate"
)

func setAgentNoCacheHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", agentNoCacheControlHeader)
	h.Set("Pragma", "no-cache")
	h.Set("Expires", "0")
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
		accountResolver: scanner.NewAccountResolver(scanner.AccountResolverOptions{
			Location:       opts.LogLocation,
			AppStoragePath: opts.AppStoragePath,
		}),
		httpClient: &http.Client{Timeout: 15 * time.Second},
		catalog:    pricing.NewCatalog(pricing.DefaultPrices()),
		loc:        loc,
		mux:               http.NewServeMux(),
		staticFS:          http.FS(sub),
		cfg:               cfg,
		remoteCarpoolName: cfg.CarpoolName,
		remoteMemberName:  cfg.MemberName,
		remoteMemberEmail: cfg.MemberEmail,
	}
	a.registerRoutes()
	return a
}

// ServeHTTP 实现 http.Handler 接口并附加严格安全响应头。
func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", agentStrictCSPHeader)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	a.mux.ServeHTTP(w, r)
}

// StartBackground 启动后台定时扫描与批量上报协程。
func (a *Agent) StartBackground(ctx context.Context) {
	// 启动时先拉一次远端绑定规则（若已连接），再做首次扫描与同步，避免未同步规则前误标状态。
	_ = a.pullRemoteConfigIfConfigured()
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
	UsageIncluded   int `json:"usage_included"`
	UsageFiltered   int `json:"usage_filtered"`
}

// ScanOnce 只读增量扫描所有默认与自定义目录下的 transcript.jsonl，并完成账号归属识别与本地过滤。
func (a *Agent) ScanOnce() (ScanSummary, error) {
	return a.scanInternal(false)
}

// RescanAll 清空本机偏移量与认证日志缓存，按最新账号绑定规则对全部历史日志重新归属与评估过滤状态。
func (a *Agent) RescanAll() (ScanSummary, error) {
	a.accountResolver.ClearCache()
	if err := a.store.ResetAllScanOffsets(); err != nil {
		return ScanSummary{}, err
	}
	sum, err := a.scanInternal(true)
	if err != nil {
		return sum, err
	}
	a.mu.RLock()
	boundAccounts, strict, _ := a.cfg.EffectiveAccountFilter()
	a.mu.RUnlock()
	_, _, _ = a.store.ReevaluateAccountFilter(boundAccounts, strict)
	return sum, nil
}

func (a *Agent) scanInternal(backfillAccount bool) (ScanSummary, error) {
	a.mu.RLock()
	extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
	paused := a.cfg.Paused
	boundAccounts, strict, _ := a.cfg.EffectiveAccountFilter()
	a.mu.RUnlock()

	a.accountResolver.Refresh(a.defaultRoots, extraDirs)

	files, statuses := scanner.DiscoverTranscripts(a.defaultRoots, extraDirs)
	summary := ScanSummary{FilesDiscovered: len(files)}

	for _, f := range files {
		fo, err := a.store.GetFileOffset(f.Path)
		if err != nil {
			continue
		}
		// 文件大小未变化且未截断，直接跳过以降低 I/O。
		if !backfillAccount && f.Size == fo.Offset {
			continue
		}
		startOffset := fo.Offset
		lastModel := fo.LastModel
		if backfillAccount {
			startOffset = 0
			lastModel = ""
		}
		res, err := scanner.ScanFileIncremental(f.Path, startOffset, lastModel)
		if err != nil {
			continue
		}
		summary.FilesUpdated++

		for i := range res.UsageRecords {
			email := a.accountResolver.ResolveAccountForTimeString(f.SourceKind, f.Path, res.UsageRecords[i].CreatedAt)
			res.UsageRecords[i].AccountEmail = email
			if scanner.MatchesBoundAccounts(email, boundAccounts, strict) {
				summary.UsageIncluded++
			} else {
				summary.UsageFiltered++
			}
		}
		for i := range res.RateLimits {
			email := a.accountResolver.ResolveAccountForTimeString(f.SourceKind, f.Path, res.RateLimits[i].CreatedAt)
			res.RateLimits[i].AccountEmail = email
		}

		uAdded, lAdded, err := a.store.SaveScannedRecordsWithFilter(
			res.UsageRecords, res.RateLimits, paused, boundAccounts, strict, backfillAccount,
		)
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

func (a *Agent) pullRemoteConfigIfConfigured() error {
	a.mu.RLock()
	serverURL := strings.TrimRight(a.cfg.ServerURL, "/")
	token := strings.TrimSpace(a.cfg.Token)
	a.mu.RUnlock()
	if serverURL == "" || token == "" {
		return nil
	}
	return a.pullRemoteConfig(serverURL, token)
}

func (a *Agent) pullRemoteConfig(serverURL, token string) error {
	req, err := http.NewRequest(http.MethodGet, serverURL+"/api/agent/config", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("拉取远端配置失败: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errObj)
		if errObj.Error != "" {
			return fmt.Errorf("拉取远端配置被拒绝 (%d): %s", resp.StatusCode, errObj.Error)
		}
		return fmt.Errorf("拉取远端配置返回状态码 %d", resp.StatusCode)
	}

	var cfgResp struct {
		CarpoolName             string   `json:"carpool_name"`
		BoundAccounts           []string `json:"bound_accounts"`
		BoundAccountsConfigured bool     `json:"bound_accounts_configured"`
		StrictAccountMatch      bool     `json:"strict_account_match"`
		UpdatedAt               string   `json:"updated_at"`
		MemberName              string   `json:"member_name"`
		MemberEmail             string   `json:"member_email"`
	}
	if err := json.Unmarshal(raw, &cfgResp); err != nil {
		return fmt.Errorf("解析远端配置失败: %w", err)
	}

	a.mu.Lock()
	oldBound, oldStrict, _ := a.cfg.EffectiveAccountFilter()
	remoteStrict := cfgResp.StrictAccountMatch
	memberEmail := scanner.NormalizeEmail(cfgResp.MemberEmail)
	var normalizedRemote []string
	if memberEmail != "" {
		normalizedRemote = []string{memberEmail}
	} else {
		normalizedRemote = scanner.ParseBoundAccounts(strings.Join(cfgResp.BoundAccounts, ","))
	}
	remoteChanged := !stringSlicesEqual(a.cfg.RemoteBoundAccounts, normalizedRemote) ||
		a.cfg.RemoteStrictAccountMatch == nil ||
		*a.cfg.RemoteStrictAccountMatch != remoteStrict ||
		a.cfg.RemoteConfigSyncedAt == "" ||
		(cfgResp.CarpoolName != "" && a.cfg.CarpoolName != cfgResp.CarpoolName) ||
		(cfgResp.MemberName != "" && a.cfg.MemberName != cfgResp.MemberName) ||
		(memberEmail != "" && a.cfg.MemberEmail != memberEmail)

	a.cfg.RemoteBoundAccounts = normalizedRemote
	a.cfg.RemoteStrictAccountMatch = &remoteStrict
	a.cfg.RemoteConfigSyncedAt = time.Now().UTC().Format(time.RFC3339)
	a.remoteBoundConfigured = len(normalizedRemote) > 0 || cfgResp.BoundAccountsConfigured
	if cfgResp.CarpoolName != "" {
		a.remoteCarpoolName = cfgResp.CarpoolName
		a.cfg.CarpoolName = cfgResp.CarpoolName
	}
	if cfgResp.MemberName != "" {
		a.remoteMemberName = cfgResp.MemberName
		a.cfg.MemberName = cfgResp.MemberName
	}
	if memberEmail != "" {
		a.remoteMemberEmail = memberEmail
		a.cfg.MemberEmail = memberEmail
	}
	newBound, newStrict, _ := a.cfg.EffectiveAccountFilter()
	effectiveChanged := !stringSlicesEqual(oldBound, newBound) || oldStrict != newStrict

	if remoteChanged && a.cfgPath != "" {
		_ = config.SaveAgentConfig(a.cfgPath, a.cfg)
	}
	a.mu.Unlock()

	if effectiveChanged {
		_, _, _ = a.store.ReevaluateAccountFilter(newBound, newStrict)
	}
	return nil
}

// JoinCarpool 使用拼车码 + 成员 Google 邮箱（+ 可选备注昵称）向远端服务端一键上车，
// 仅持久化返回的独立 device_token，绝不落盘拼车码明文。
func (a *Agent) JoinCarpool(serverURL, carpoolCode, email, nickname string) (*JoinResult, int, error) {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	carpoolCode = strings.TrimSpace(carpoolCode)
	email = scanner.NormalizeEmail(email)
	nickname = strings.TrimSpace(nickname)
	if serverURL == "" {
		return nil, http.StatusBadRequest, fmt.Errorf("请填写服务端地址")
	}
	if carpoolCode == "" {
		return nil, http.StatusBadRequest, fmt.Errorf("请填写拼车码")
	}
	if !scanner.IsValidEmail(email) {
		return nil, http.StatusBadRequest, fmt.Errorf("请填写有效的 Google 邮箱（例如 alice@gmail.com）")
	}

	reqBody, _ := json.Marshal(map[string]any{
		"code":   carpoolCode,
		"email":  email,
		"name":   nickname,
		"client": "agent",
	})
	req, err := http.NewRequest(http.MethodPost, serverURL+"/api/carpool/join", bytes.NewReader(reqBody))
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("服务端地址格式无效")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("连接远端服务端失败: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errObj)
		if errObj.Error != "" {
			return nil, resp.StatusCode, fmt.Errorf("%s", errObj.Error)
		}
		return nil, resp.StatusCode, fmt.Errorf("上车失败（状态码 %d）", resp.StatusCode)
	}

	var joinResp struct {
		Carpool struct {
			Name               string `json:"name"`
			StrictAccountMatch bool   `json:"strict_account_match"`
		} `json:"carpool"`
		Member struct {
			Email string `json:"email"`
			Name  string `json:"name"`
			Role  string `json:"role"`
		} `json:"member"`
		DeviceToken string `json:"device_token"`
		Reclaimed   bool   `json:"reclaimed"`
	}
	if err := json.Unmarshal(raw, &joinResp); err != nil || strings.TrimSpace(joinResp.DeviceToken) == "" {
		return nil, http.StatusBadGateway, fmt.Errorf("服务端返回的设备凭据格式异常")
	}

	boundEmail := scanner.NormalizeEmail(joinResp.Member.Email)
	if boundEmail == "" {
		boundEmail = email
	}

	a.mu.Lock()
	a.cfg.ServerURL = serverURL
	a.cfg.Token = strings.TrimSpace(joinResp.DeviceToken)
	a.cfg.CarpoolName = joinResp.Carpool.Name
	a.cfg.MemberEmail = boundEmail
	a.cfg.MemberName = joinResp.Member.Name
	a.cfg.RemoteBoundAccounts = []string{boundEmail}
	a.cfg.RemoteConfigSyncedAt = ""
	a.cfg.Normalize()
	a.remoteCarpoolName = joinResp.Carpool.Name
	a.remoteMemberEmail = boundEmail
	a.remoteMemberName = joinResp.Member.Name
	a.remoteBoundConfigured = boundEmail != ""
	a.remoteConnected = true
	a.lastSyncError = ""
	var saveErr error
	if a.cfgPath != "" {
		saveErr = config.SaveAgentConfig(a.cfgPath, a.cfg)
	}
	a.mu.Unlock()
	if saveErr != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("保存本地设备凭据失败: %w", saveErr)
	}

	// 立即拉取车队严格过滤规则并按本人邮箱触发首次扫描同步。
	_ = a.pullRemoteConfig(serverURL, joinResp.DeviceToken)
	_, _ = a.ScanOnce()
	_ = a.SyncOnce()

	return &JoinResult{
		CarpoolName:       joinResp.Carpool.Name,
		MemberName:        joinResp.Member.Name,
		MemberEmail:       boundEmail,
		MemberRole:        joinResp.Member.Role,
		DeviceTokenPrefix: maskToken(joinResp.DeviceToken),
		Reclaimed:         joinResp.Reclaimed,
	}, resp.StatusCode, nil
}

// SyncOnce 先从服务端同步最新账号绑定规则，再将匹配当前规则的脱敏记录批量幂等上报，绝不上传非目标账号记录或隐私邮箱。
func (a *Agent) SyncOnce() error {
	a.mu.RLock()
	serverURL := strings.TrimRight(a.cfg.ServerURL, "/")
	token := strings.TrimSpace(a.cfg.Token)
	paused := a.cfg.Paused
	extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
	a.mu.RUnlock()

	if serverURL == "" || token == "" {
		a.mu.Lock()
		a.remoteConnected = false
		a.lastSyncError = ""
		a.mu.Unlock()
		return nil
	}

	// 1. 每次同步先拉取服务端最新绑定账号与严格模式，确保队列在上传前已按最新规则过滤。
	if err := a.pullRemoteConfig(serverURL, token); err != nil {
		a.mu.Lock()
		a.remoteConnected = false
		a.lastSyncError = err.Error()
		a.mu.Unlock()
		return err
	}

	// 2. 刷新当前识别到的 AGY 登录账号并生成脱敏心跳状态（绝不上传非目标账号邮箱）。
	a.accountResolver.Refresh(a.defaultRoots, extraDirs)
	detected := a.accountResolver.CurrentAccount()

	a.mu.RLock()
	boundAccounts, strict, _ := a.cfg.EffectiveAccountFilter()
	paused = a.cfg.Paused
	a.mu.RUnlock()

	syncStats, _ := a.store.GetSyncStats()
	hbMeta := ingestHeartbeatMeta{
		Paused:        paused,
		FilteredCount: syncStats.AccountFilteredUsage,
	}
	if len(boundAccounts) > 0 {
		matched := scanner.MatchesBoundAccounts(detected.Email, boundAccounts, strict)
		hbMeta.DetectedAccountMatch = &matched
		if matched && detected.Email != "" {
			hbMeta.MatchedAccountMask = scanner.MaskEmail(detected.Email)
		}
	}

	// 暂停上报（个人号模式）时仅发送空心跳告知“已暂停”，绝不向拼车账本上传任何用量数据。
	if paused {
		memberName, err := a.postIngest(serverURL, token, nil, nil, hbMeta)
		if err != nil {
			a.mu.Lock()
			a.remoteConnected = false
			a.lastSyncError = err.Error()
			a.mu.Unlock()
			return err
		}
		a.mu.Lock()
		a.remoteConnected = true
		if memberName != "" {
			a.remoteMemberName = memberName
		}
		a.lastSyncAt = time.Now().UTC().Format(time.RFC3339)
		a.lastSyncError = ""
		a.mu.Unlock()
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

		// 二次防御性校验：上传前再次按实时生效规则过滤，确保非绑定账号零泄露。
		usagePayload := make([]scanner.UsageRecord, 0, len(usageRows))
		usageIDs := make([]int64, 0, len(usageRows))
		filteredUsageIDs := make([]int64, 0)
		for _, r := range usageRows {
			if !scanner.MatchesBoundAccounts(r.AccountEmail, boundAccounts, strict) {
				filteredUsageIDs = append(filteredUsageIDs, r.ID)
				continue
			}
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
		if len(filteredUsageIDs) > 0 {
			_ = a.store.MarkUsageAccountFiltered(filteredUsageIDs)
		}

		rlPayload := make([]scanner.RateLimitRecord, 0, len(rlRows))
		rlIDs := make([]int64, 0, len(rlRows))
		filteredRLIDs := make([]int64, 0)
		for _, r := range rlRows {
			if !scanner.MatchesBoundAccounts(r.AccountEmail, boundAccounts, strict) {
				filteredRLIDs = append(filteredRLIDs, r.ID)
				continue
			}
			rlPayload = append(rlPayload, scanner.RateLimitRecord{
				SessionHash:   r.SessionHash,
				StepIndex:     r.StepIndex,
				CreatedAt:     r.CreatedAt,
				Pool:          r.Pool,
				ErrorCategory: r.ErrorCategory,
			})
			rlIDs = append(rlIDs, r.ID)
		}
		if len(filteredRLIDs) > 0 {
			_ = a.store.MarkRateLimitsAccountFiltered(filteredRLIDs)
		}

		if len(filteredUsageIDs) > 0 || len(filteredRLIDs) > 0 {
			if latestStats, sErr := a.store.GetSyncStats(); sErr == nil {
				hbMeta.FilteredCount = latestStats.AccountFilteredUsage
			}
		}

		memberName, err := a.postIngest(serverURL, token, usagePayload, rlPayload, hbMeta)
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
		if memberName != "" {
			a.remoteMemberName = memberName
		}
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

type ingestHeartbeatMeta struct {
	DetectedAccountMatch *bool
	MatchedAccountMask   string
	FilteredCount        int
	Paused               bool
}

func (a *Agent) postIngest(
	serverURL, token string,
	usage []scanner.UsageRecord,
	limits []scanner.RateLimitRecord,
	meta ingestHeartbeatMeta,
) (string, error) {
	payload := map[string]any{
		"agent_version":  version.Version,
		"agent_os":       runtime.GOOS + "/" + runtime.GOARCH,
		"usage":          usage,
		"rate_limits":    limits,
		"filtered_count": meta.FilteredCount,
		"paused":         meta.Paused,
	}
	if meta.DetectedAccountMatch != nil {
		payload["detected_account_match"] = *meta.DetectedAccountMatch
	}
	if meta.MatchedAccountMask != "" {
		payload["matched_account_mask"] = meta.MatchedAccountMask
	}
	bodyBytes, err := json.Marshal(payload)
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
	a.mux.HandleFunc("POST /api/local/join", a.handleLocalJoin)
	a.mux.HandleFunc("POST /api/local/leave", a.handleLocalLeave)
	a.mux.HandleFunc("POST /api/local/config", a.handleUpdateConfig)
	a.mux.HandleFunc("POST /api/local/pause", a.handleTogglePause)
	a.mux.HandleFunc("POST /api/local/sync", a.handleManualSync)
	a.mux.HandleFunc("POST /api/local/rescan", a.handleRescan)
	a.mux.HandleFunc("POST /api/local/calibrate", a.handleLocalCalibrate)

	a.mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	fileServer := http.StripPrefix("/static/", http.FileServer(a.staticFS))
	a.mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		setAgentNoCacheHeaders(w)
		fileServer.ServeHTTP(w, r)
	})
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
		setAgentNoCacheHeaders(w)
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
	accountScope := r.URL.Query().Get("account_scope")
	if accountScope != "all" {
		accountScope = "bound"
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

	a.mu.RLock()
	extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
	boundAccounts, effectiveStrict, filterSource := a.cfg.EffectiveAccountFilter()
	localStrict := true
	if a.cfg.LocalStrictAccountMatch != nil {
		localStrict = *a.cfg.LocalStrictAccountMatch
	}
	remoteStrict := true
	if a.cfg.RemoteStrictAccountMatch != nil {
		remoteStrict = *a.cfg.RemoteStrictAccountMatch
	}
	cfgSnapshot := map[string]any{
		"server_url":                  a.cfg.ServerURL,
		"has_token":                   a.cfg.Token != "",
		"token_prefix":                maskToken(a.cfg.Token),
		"carpool_name":                a.cfg.CarpoolName,
		"member_email":                a.cfg.MemberEmail,
		"member_name":                 a.cfg.MemberName,
		"paused":                      a.cfg.Paused,
		"extra_dirs":                  a.cfg.ExtraDirs,
		"listen_addr":                 a.cfg.ListenAddr,
		"scan_interval_sec":           a.cfg.ScanIntervalSec,
		"sync_interval_sec":           a.cfg.SyncIntervalSec,
		"local_bound_accounts":        a.cfg.LocalBoundAccounts,
		"local_bound_accounts_raw":    scanner.FormatBoundAccounts(a.cfg.LocalBoundAccounts),
		"local_strict_account_match":  localStrict,
		"use_local_account_override":  a.cfg.UseLocalAccountOverride,
		"remote_bound_accounts":       a.cfg.RemoteBoundAccounts,
		"remote_bound_accounts_raw":   scanner.FormatBoundAccounts(a.cfg.RemoteBoundAccounts),
		"remote_strict_account_match": remoteStrict,
		"remote_config_synced_at":     a.cfg.RemoteConfigSyncedAt,
	}
	sources := append([]scanner.SourceStatus(nil), a.sourceStatuses...)
	lastScanAt := a.lastScanAt
	lastSyncAt := a.lastSyncAt
	lastSyncError := a.lastSyncError
	remoteConnected := a.remoteConnected
	remoteMemberName := a.remoteMemberName
	remoteMemberEmail := a.remoteMemberEmail
	remoteCarpoolName := a.remoteCarpoolName
	remoteBoundConfigured := a.remoteBoundConfigured || len(a.cfg.RemoteBoundAccounts) > 0
	a.mu.RUnlock()

	a.accountResolver.Refresh(a.defaultRoots, extraDirs)
	detected := a.accountResolver.CurrentAccount()

	filterActive := len(boundAccounts) > 0
	currentMatchStatus := "unfiltered"
	if filterActive {
		if scanner.MatchesBoundAccounts(detected.Email, boundAccounts, effectiveStrict) {
			currentMatchStatus = "matched"
		} else {
			currentMatchStatus = "mismatched"
		}
	}

	var totalCost, geminiCost, claudeCost float64
	var inTok, cacheTok, outTok int64
	var eventCount, windowIncludedCount, windowFilteredCount int
	byModel := make(map[string]*localModelStat)

	for _, row := range rows {
		if row.AccountFiltered {
			windowFilteredCount++
			if accountScope == "bound" {
				continue
			}
		} else {
			windowIncludedCount++
		}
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

	cacheHitRate := 0.0
	if inTok+cacheTok > 0 {
		cacheHitRate = math.Round(float64(cacheTok)/float64(inTok+cacheTok)*10000) / 100
	}

	writeAgentJSON(w, http.StatusOK, map[string]any{
		"version":       version.Version,
		"os":            runtime.GOOS + "/" + runtime.GOARCH,
		"window":        window,
		"pool":          poolFilter,
		"account_scope": accountScope,
		"config":        cfgSnapshot,
		"runtime": map[string]any{
			"last_scan_at":            lastScanAt,
			"last_sync_at":            lastSyncAt,
			"last_sync_error":         lastSyncError,
			"remote_connected":        remoteConnected,
			"remote_member_name":      remoteMemberName,
			"remote_member_email":     remoteMemberEmail,
			"remote_carpool_name":     remoteCarpoolName,
			"remote_bound_configured": remoteBoundConfigured,
		},
		"account_status": map[string]any{
			"detected_account":         detected.Email,
			"detected_account_mask":    detected.Masked,
			"detected_source":          detected.Source,
			"filter_active":            filterActive,
			"filter_source":            filterSource,
			"effective_bound_accounts": boundAccounts,
			"effective_bound_raw":      scanner.FormatBoundAccounts(boundAccounts),
			"effective_strict":         effectiveStrict,
			"current_match_status":     currentMatchStatus,
			"included_usage":           syncStats.IncludedUsage,
			"filtered_usage":           syncStats.AccountFilteredUsage,
			"window_included_count":    windowIncludedCount,
			"window_filtered_count":    windowFilteredCount,
			"account_scope":            accountScope,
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

func (a *Agent) handleLocalJoin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ServerURL   string `json:"server_url"`
		CarpoolCode string `json:"carpool_code"`
		Email       string `json:"email"`
		Name        string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "上车参数格式无效")
		return
	}
	res, status, err := a.JoinCarpool(req.ServerURL, req.CarpoolCode, req.Email, req.Name)
	if err != nil {
		writeAgentError(w, status, err.Error())
		return
	}
	if status == 0 {
		status = http.StatusCreated
	}
	writeAgentJSON(w, status, map[string]any{
		"ok":   true,
		"join": res,
	})
}

func (a *Agent) handleLocalLeave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClearServerURL bool `json:"clear_server_url"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req)

	a.mu.Lock()
	if req.ClearServerURL {
		a.cfg.ServerURL = ""
	}
	a.cfg.Token = ""
	a.cfg.CarpoolName = ""
	a.cfg.MemberEmail = ""
	a.cfg.MemberName = ""
	a.cfg.RemoteBoundAccounts = []string{}
	a.cfg.RemoteConfigSyncedAt = ""
	a.cfg.Normalize()
	a.remoteConnected = false
	a.remoteCarpoolName = ""
	a.remoteMemberEmail = ""
	a.remoteMemberName = ""
	a.remoteBoundConfigured = false
	a.lastSyncError = ""
	newBound, newStrict, _ := a.cfg.EffectiveAccountFilter()
	var saveErr error
	if a.cfgPath != "" {
		saveErr = config.SaveAgentConfig(a.cfgPath, a.cfg)
	}
	a.mu.Unlock()

	if saveErr != nil {
		writeAgentError(w, http.StatusInternalServerError, "保存本地配置失败")
		return
	}
	_, _, _ = a.store.ReevaluateAccountFilter(newBound, newStrict)
	writeAgentJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type updateConfigRequest struct {
	ServerURL               string   `json:"server_url"`
	Token                   string   `json:"token"`
	ClearToken              bool     `json:"clear_token"`
	Paused                  *bool    `json:"paused"`
	ExtraDirs               []string `json:"extra_dirs"`
	LocalBoundAccounts      *string  `json:"local_bound_accounts"`
	LocalStrictAccountMatch *bool    `json:"local_strict_account_match"`
	UseLocalAccountOverride *bool    `json:"use_local_account_override"`
}

func (a *Agent) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req updateConfigRequest
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&req); err != nil {
		writeAgentError(w, http.StatusBadRequest, "配置参数无效")
		return
	}

	a.mu.Lock()
	oldBound, oldStrict, _ := a.cfg.EffectiveAccountFilter()
	a.cfg.ServerURL = strings.TrimRight(strings.TrimSpace(req.ServerURL), "/")
	if req.ClearToken {
		a.cfg.Token = ""
		a.cfg.CarpoolName = ""
		a.cfg.MemberEmail = ""
		a.cfg.MemberName = ""
		a.cfg.RemoteBoundAccounts = []string{}
		a.cfg.RemoteConfigSyncedAt = ""
		a.remoteConnected = false
		a.remoteCarpoolName = ""
		a.remoteMemberEmail = ""
		a.remoteMemberName = ""
		a.remoteBoundConfigured = false
	} else if strings.TrimSpace(req.Token) != "" {
		a.cfg.Token = strings.TrimSpace(req.Token)
	}
	if req.Paused != nil {
		a.cfg.Paused = *req.Paused
	}
	if req.ExtraDirs != nil {
		a.cfg.ExtraDirs = req.ExtraDirs
	}
	if req.LocalBoundAccounts != nil {
		a.cfg.LocalBoundAccounts = scanner.ParseBoundAccounts(*req.LocalBoundAccounts)
	}
	if req.LocalStrictAccountMatch != nil {
		v := *req.LocalStrictAccountMatch
		a.cfg.LocalStrictAccountMatch = &v
	}
	if req.UseLocalAccountOverride != nil {
		a.cfg.UseLocalAccountOverride = *req.UseLocalAccountOverride
	}
	a.cfg.Normalize()
	newBound, newStrict, _ := a.cfg.EffectiveAccountFilter()
	filterChanged := !stringSlicesEqual(oldBound, newBound) || oldStrict != newStrict

	var saveErr error
	if a.cfgPath != "" {
		saveErr = config.SaveAgentConfig(a.cfgPath, a.cfg)
	}
	a.mu.Unlock()

	if saveErr != nil {
		writeAgentError(w, http.StatusInternalServerError, "保存本地配置失败: "+saveErr.Error())
		return
	}

	if filterChanged {
		_, _, _ = a.store.ReevaluateAccountFilter(newBound, newStrict)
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

	// 立即同步一次状态（若暂停则只发空心跳告知服务端“已暂停”）。
	_ = a.SyncOnce()

	writeAgentJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"paused": req.Paused,
	})
}

func (a *Agent) handleManualSync(w http.ResponseWriter, r *http.Request) {
	_ = a.pullRemoteConfigIfConfigured()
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

func (a *Agent) handleRescan(w http.ResponseWriter, r *http.Request) {
	_ = a.pullRemoteConfigIfConfigured()
	scanSummary, scanErr := a.RescanAll()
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

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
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
