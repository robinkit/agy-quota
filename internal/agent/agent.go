package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/agy-quota/agy-quota/internal/config"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/internal/version"
)

// DefaultOfficialQuotaInterval 为显式开启 sync_official_quota 时的默认最低轮询间隔（至少 30 分钟，且仅在有新用量时触发）。
const DefaultOfficialQuotaInterval = 30 * time.Minute

// OfficialSyncResult 描述手动执行一次 `agy-quota sync-official` 的只读采集与上报结果。
type OfficialSyncResult struct {
	AgyCLIPath    string
	Records       []scanner.OfficialQuotaRecord
	ServerUpdated int
}

// Options 用于自定义纯后台采集器运行参数。
type Options struct {
	ConfigPath     string
	StatePath      string
	DBPath         string
	DefaultRoots   []scanner.SourceRoot
	AppStoragePath string
	LogLocation    *time.Location
	Logger         *log.Logger

	// 可选官方共享池采集注入（用于测试或定制频率）
	OfficialQuotaRunner   scanner.OfficialQuotaRunner
	OfficialQuotaInterval time.Duration
	NowFunc               func() time.Time
	DeviceID              string

	// 可选 CLI 覆盖项（热加载配置文件时保持这些显式命令行参数优先生效）
	OverrideServerURL   string
	OverrideCarpoolCode string
	OverrideEmail       string
	OverrideToken       string
	OverridePaused      bool
	OverrideExtraDirs   []string
}

// Agent 封装只读增量扫描、本地 SQLite 缓存、独立凭据状态管理与远端断点续传上报。
// v0.5.0 起彻底移除本机 HTTP 服务，零端口占用，纯后台静默运行。
type Agent struct {
	cfgPath         string
	statePath       string
	store           *storage.AgentStore
	defaultRoots    []scanner.SourceRoot
	accountResolver *scanner.AccountResolver
	httpClient            *http.Client
	logger                *log.Logger
	overrides             cliOverrides
	officialQuotaRunner   scanner.OfficialQuotaRunner
	officialQuotaInterval time.Duration
	nowFunc               func() time.Time
	deviceID              string

	mu                     sync.RWMutex
	cfg                    *config.AgentConfig
	state                  *config.AgentState
	cfgModTime             time.Time
	cfgContentHash         string
	legacyNoticeSent       bool
	sourceStatuses         []scanner.SourceStatus
	lastScanAt             string
	lastSyncAt             string
	lastSyncError          string
	remoteConnected        bool
	lastOfficialAttemptAt  time.Time
	lastOfficialLogKey     string
	pendingOfficialQuotas  []scanner.OfficialQuotaRecord
	officialLoopRunning    bool
	officialCollectRunning bool
	officialHasNewUsage    bool
}

type cliOverrides struct {
	serverURL   string
	carpoolCode string
	email       string
	token       string
	paused      bool
	extraDirs   []string
}

// JoinResult 表示采集器通过拼车码 + 邮箱自动上车后的结果（不含拼车码明文）。
type JoinResult struct {
	CarpoolName       string `json:"carpool_name"`
	MemberName        string `json:"member_name"`
	MemberEmail       string `json:"member_email"`
	MemberRole        string `json:"member_role"`
	DeviceTokenPrefix string `json:"device_token_prefix"`
	Reclaimed         bool   `json:"reclaimed"`
}

// ScanSummary 返回单次扫描的统计结果。
type ScanSummary struct {
	FilesDiscovered int `json:"files_discovered"`
	FilesUpdated    int `json:"files_updated"`
	UsageAdded      int `json:"usage_added"`
	UsageIncluded   int `json:"usage_included"`
	UsageFiltered   int `json:"usage_filtered"`
}

// StatusReport 汇总只读诊断状态（供 `agy-quota status` CLI 展示）。
type StatusReport struct {
	ConfigPath         string
	ConfigExists       bool
	ConfigSource       string
	StatePath          string
	DBPath             string
	Mode               string // three_param | legacy_token | local_only | template_unfilled
	ServerURL          string
	CarpoolCodeMasked  string
	ConfigEmail        string
	TokenMasked        string
	Paused             bool
	BindingStatus      string // bound | needs_rebind | unbound | legacy_token
	CarpoolName        string
	MemberName         string
	BoundAt            string
	DetectedEmail      string
	DetectedSource     string
	EffectiveBound     []string
	EffectiveStrict    bool
	AccountMatchStatus       string // matched | mismatched | unknown | unfiltered
	SyncOfficialQuotaEnabled bool
	AgyCLIPath               string
	LastOfficialQuotaAt      string
	LastOfficialQuotaStatus  string
	LastOfficialQuotaDetail  string
	LastOfficialQuotaBuckets int
	SyncStats                storage.LocalSyncStats
	Sources                  []scanner.SourceStatus
}

func cloneBoolPtr(src *bool) *bool {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

func cloneAgentConfig(src *config.AgentConfig) *config.AgentConfig {
	if src == nil {
		return config.DefaultAgentConfig()
	}
	cp := *src
	if src.ExtraDirs != nil {
		cp.ExtraDirs = append([]string(nil), src.ExtraDirs...)
	}
	if src.LocalBoundAccounts != nil {
		cp.LocalBoundAccounts = append([]string(nil), src.LocalBoundAccounts...)
	}
	cp.LocalStrictAccountMatch = cloneBoolPtr(src.LocalStrictAccountMatch)
	if src.RemoteBoundAccounts != nil {
		cp.RemoteBoundAccounts = append([]string(nil), src.RemoteBoundAccounts...)
	}
	cp.RemoteStrictAccountMatch = cloneBoolPtr(src.RemoteStrictAccountMatch)
	return &cp
}

func cloneAgentState(src *config.AgentState) *config.AgentState {
	if src == nil {
		return &config.AgentState{}
	}
	cp := *src
	if src.RemoteBoundAccounts != nil {
		cp.RemoteBoundAccounts = append([]string(nil), src.RemoteBoundAccounts...)
	}
	cp.RemoteStrictAccountMatch = cloneBoolPtr(src.RemoteStrictAccountMatch)
	return &cp
}

// New 创建纯后台采集器实例（不绑定、不监听任何本地网络端口）。
func New(cfg *config.AgentConfig, store *storage.AgentStore, opts Options) *Agent {
	// 深拷贝调用方配置，避免与外部并发读取/Normalize 发生数据竞态。
	cfg = cloneAgentConfig(cfg)
	cfg.Normalize()

	roots := opts.DefaultRoots
	if roots == nil {
		roots = scanner.DefaultSourceRoots()
	}
	logger := opts.Logger
	if logger == nil {
		logger = log.Default()
	}

	st, err := config.LoadAgentState(opts.StatePath)
	if err != nil {
		logger.Printf("[警告] 读取内部状态文件失败（%s）: %v，将在下次同步时自动重建", opts.StatePath, err)
		st = &config.AgentState{}
	}

	officialInterval := opts.OfficialQuotaInterval
	if officialInterval <= 0 {
		officialInterval = DefaultOfficialQuotaInterval
	}
	nowFunc := opts.NowFunc
	if nowFunc == nil {
		nowFunc = func() time.Time { return time.Now().UTC() }
	}

	deviceID := strings.TrimSpace(opts.DeviceID)
	if deviceID == "" {
		deviceID = ComputeDeviceID()
	}

	a := &Agent{
		cfgPath:      strings.TrimSpace(opts.ConfigPath),
		statePath:    strings.TrimSpace(opts.StatePath),
		store:        store,
		defaultRoots: roots,
		accountResolver: scanner.NewAccountResolver(scanner.AccountResolverOptions{
			Location:       opts.LogLocation,
			AppStoragePath: opts.AppStoragePath,
		}),
		httpClient:            &http.Client{Timeout: 15 * time.Second},
		logger:                logger,
		officialQuotaRunner:   opts.OfficialQuotaRunner,
		officialQuotaInterval: officialInterval,
		nowFunc:               nowFunc,
		deviceID:              deviceID,
		overrides: cliOverrides{
			serverURL:   strings.TrimSpace(opts.OverrideServerURL),
			carpoolCode: strings.TrimSpace(opts.OverrideCarpoolCode),
			email:       strings.TrimSpace(opts.OverrideEmail),
			token:       strings.TrimSpace(opts.OverrideToken),
			paused:      opts.OverridePaused,
			extraDirs:   append([]string(nil), opts.OverrideExtraDirs...),
		},
		cfg:   cfg,
		state: st,
	}

	a.applyOverridesLocked(a.cfg)
	a.snapshotConfigFileMeta()
	if a.cfg.IsLegacyTokenMode() {
		a.legacyNoticeSent = true
		a.logf("检测到旧版 config.json（含 token），已平滑兼容运行；建议简化为 3 参数配置（server_url / carpool_code / email）。")
	}
	return a
}

func (a *Agent) logf(format string, args ...any) {
	if a.logger != nil {
		a.logger.Printf(format, args...)
	}
}

func (a *Agent) applyOverridesLocked(cfg *config.AgentConfig) {
	if a.overrides.serverURL != "" {
		cfg.ServerURL = a.overrides.serverURL
	}
	if a.overrides.carpoolCode != "" {
		cfg.CarpoolCode = a.overrides.carpoolCode
	}
	if a.overrides.email != "" {
		cfg.Email = a.overrides.email
	}
	if a.overrides.token != "" {
		cfg.Token = a.overrides.token
	}
	if a.overrides.paused {
		cfg.Paused = true
	}
	if len(a.overrides.extraDirs) > 0 {
		cfg.ExtraDirs = append(cfg.ExtraDirs, a.overrides.extraDirs...)
	}
	cfg.Normalize()
}

func (a *Agent) snapshotConfigFileMeta() {
	if a.cfgPath == "" {
		return
	}
	info, err := os.Stat(a.cfgPath)
	if err != nil {
		return
	}
	raw, err := os.ReadFile(a.cfgPath)
	if err != nil {
		return
	}
	sum := sha256.Sum256(raw)
	a.mu.Lock()
	a.cfgModTime = info.ModTime()
	a.cfgContentHash = hex.EncodeToString(sum[:])
	a.mu.Unlock()
}

// StartBackground 启动后台定时扫描与批量上报循环（纯后台协程，不开启任何 HTTP 监听）。
// 默认彻底关闭自动调用 `agy` CLI（对 Google 服务器 0 次额外请求）；仅在显式配置 sync_official_quota=true 时才启动低频异步采集。
func (a *Agent) StartBackground(ctx context.Context) {
	// 启动时先核对配置并自动完成绑定，再做首次扫描与同步。
	_, _ = a.ReloadConfigIfChanged()
	if err := a.EnsureBound(); err != nil {
		a.logf("首次自动绑定暂未成功（将在后续周期自动重试）: %v", err)
	}
	_ = a.pullRemoteConfigIfConfigured()
	_, _ = a.ScanOnce()
	if err := a.SyncOnce(); err != nil {
		a.logf("首次同步暂未成功（将在后续周期自动重试）: %v", err)
	}

	a.mu.RLock()
	syncOfficial := a.cfg.SyncOfficialQuota
	scanSec := a.cfg.ScanIntervalSec
	syncSec := a.cfg.SyncIntervalSec
	a.mu.RUnlock()

	if syncOfficial {
		a.mu.Lock()
		a.officialLoopRunning = true
		a.mu.Unlock()
		// 仅在用户显式开启 sync_official_quota=true 时启动独立低频异步协程，避免阻塞 15s 常规同步循环。
		go a.runOfficialQuotaLoop(ctx)
	}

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
				if err := a.SyncOnce(); err != nil {
					a.logf("同步暂未成功: %v", err)
				}
			}
		}
	}()
}

// runOfficialQuotaLoop 在用户显式开启 sync_official_quota=true 时，按 ≥30 分钟周期且仅在首次启动或有新增本地用量时异步只读采集官方共享池配额。
func (a *Agent) runOfficialQuotaLoop(ctx context.Context) {
	defer func() {
		a.mu.Lock()
		a.officialLoopRunning = false
		a.mu.Unlock()
	}()

	interval := a.officialQuotaInterval
	if interval <= 0 {
		interval = DefaultOfficialQuotaInterval
	}

	collectAndPush := func(isInitial bool) {
		a.mu.RLock()
		paused := a.cfg.Paused
		enabled := a.cfg.SyncOfficialQuota
		hasNewUsage := a.officialHasNewUsage
		extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
		boundAccounts, _, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
		a.mu.RUnlock()
		if paused || !enabled {
			return
		}
		if !isInitial && !hasNewUsage {
			// 本周期内无任何新增本地用量，绝不空转轮询 agy CLI
			return
		}
		serverURL, token := a.activeCredentials()
		if serverURL == "" || token == "" || len(boundAccounts) == 0 {
			return
		}
		records := a.collectOfficialQuotasIfDue(ctx, extraDirs, boundAccounts, isInitial)
		if len(records) == 0 {
			return
		}
		a.mu.Lock()
		a.pendingOfficialQuotas = records
		a.mu.Unlock()
		if err := a.SyncOnce(); err != nil {
			a.logf("官方共享池配额暂存待重传（下次同步周期自动补传）: %v", err)
		}
	}

	// 显式开启后，启动时允许执行一次异步采集
	collectAndPush(true)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			collectAndPush(false)
		}
	}
}

// ReloadConfigIfChanged 检测用户配置文件变更（mtime 与内容摘要），变更时自动热加载并重评本地过滤队列。
func (a *Agent) ReloadConfigIfChanged() (bool, error) {
	if a.cfgPath == "" {
		return false, nil
	}
	info, err := os.Stat(a.cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	raw, err := os.ReadFile(a.cfgPath)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(raw)
	contentHash := hex.EncodeToString(sum[:])

	a.mu.RLock()
	sameMeta := contentHash == a.cfgContentHash && info.ModTime().Equal(a.cfgModTime)
	sameContent := contentHash == a.cfgContentHash
	a.mu.RUnlock()
	if sameMeta || sameContent {
		if !sameMeta {
			a.mu.Lock()
			a.cfgModTime = info.ModTime()
			a.mu.Unlock()
		}
		return false, nil
	}

	newCfg := config.DefaultAgentConfig()
	if err := json.Unmarshal(raw, newCfg); err != nil {
		a.logf("[警告] 配置文件 %s 解析失败（可能正在编辑保存），暂沿用旧配置: %v", a.cfgPath, err)
		return false, err
	}

	a.mu.Lock()
	a.applyOverridesLocked(newCfg)
	oldBound, oldStrict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	oldServer := a.cfg.ServerURL
	oldEmail := a.cfg.Email
	oldCodeHash := config.HashCarpoolCode(a.cfg.CarpoolCode)

	a.cfg = newCfg
	a.cfgModTime = info.ModTime()
	a.cfgContentHash = contentHash
	if newCfg.IsLegacyTokenMode() && !a.legacyNoticeSent {
		a.legacyNoticeSent = true
		a.logf("检测到旧版 config.json（含 token），已平滑兼容运行；建议简化为 3 参数配置（server_url / carpool_code / email）。")
	}
	newBound, newStrict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	filterChanged := !stringSlicesEqual(oldBound, newBound) || oldStrict != newStrict
	bindingParamChanged := oldServer != newCfg.ServerURL ||
		oldEmail != newCfg.Email ||
		oldCodeHash != config.HashCarpoolCode(newCfg.CarpoolCode)
	a.mu.Unlock()

	if filterChanged {
		_, _, _ = a.store.ReevaluateAccountFilter(newBound, newStrict)
	}
	if bindingParamChanged {
		a.logf("检测到配置文件变更（%s），准备按最新配置重新校验绑定状态...", a.cfgPath)
	}
	return true, nil
}

// EnsureBound 确保当前 3 参数配置已完成服务端上车绑定且 state.json 中的设备凭据与最新配置一致。
// 若配置中的 server_url / carpool_code / email 任一项与 state.json 不一致，则自动重新调用 /api/carpool/join 换取新凭据，
// 并自动重评 local.db 过滤队列；全过程绝不修改用户的 3 参数配置文件。
func (a *Agent) EnsureBound() error {
	a.mu.RLock()
	cfg := *a.cfg
	st := *a.state
	a.mu.RUnlock()

	if cfg.IsLegacyTokenMode() {
		return nil
	}
	if !cfg.IsThreeParamMode() {
		return nil
	}
	if cfg.IsPlaceholderTemplate() {
		return fmt.Errorf("配置文件仍为默认占位模板，请先填写实际的 server_url、carpool_code 与 email")
	}
	if st.MatchesBinding(cfg.ServerURL, cfg.CarpoolCode, cfg.Email) {
		return nil
	}

	// 立即按最新邮箱收紧本地过滤规则，避免重新绑定完成前误上传旧邮箱记录。
	_, _, _ = a.store.ReevaluateAccountFilter([]string{cfg.Email}, true)

	prevEmail := st.Email
	prevServer := st.ServerURL
	prevCodeHash := st.CarpoolCodeHash

	res, _, err := a.JoinCarpool(cfg.ServerURL, cfg.CarpoolCode, cfg.Email, "")
	if err != nil {
		a.mu.Lock()
		a.remoteConnected = false
		a.lastSyncError = err.Error()
		a.mu.Unlock()
		return err
	}

	switch {
	case prevEmail != "" && prevEmail != res.MemberEmail:
		a.logf("已切换到新邮箱 %s 并重新绑定成功（车队：%s）", res.MemberEmail, res.CarpoolName)
	case prevServer != "" || prevCodeHash != "":
		a.logf("检测到配置变更，已重新绑定邮箱 %s 并生效（车队：%s）", res.MemberEmail, res.CarpoolName)
	default:
		a.logf("已自动绑定邮箱 %s 到车队「%s」（设备凭据已独立存至 state.json）", res.MemberEmail, res.CarpoolName)
	}
	return nil
}

// JoinCarpool 使用拼车码 + 成员 Google 邮箱向服务端换取独立 device_token，
// 仅持久化到内部 state.json（权限 0600），绝不修改用户 3 参数配置文件，也不落盘拼车码明文。
func (a *Agent) JoinCarpool(serverURL, carpoolCode, email, nickname string) (*JoinResult, int, error) {
	serverURL = config.NormalizeServerURL(serverURL)
	carpoolCode = config.NormalizeCarpoolCode(carpoolCode)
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
		"code":      carpoolCode,
		"email":     email,
		"name":      nickname,
		"client":    "agent",
		"device_id": a.deviceID,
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
	strictVal := joinResp.Carpool.StrictAccountMatch
	newState := &config.AgentState{
		ServerURL:                serverURL,
		CarpoolCodeHash:          config.HashCarpoolCode(carpoolCode),
		Email:                    boundEmail,
		DeviceToken:              strings.TrimSpace(joinResp.DeviceToken),
		CarpoolName:              joinResp.Carpool.Name,
		MemberName:               joinResp.Member.Name,
		RemoteBoundAccounts:      []string{boundEmail},
		RemoteStrictAccountMatch: &strictVal,
		BoundAt:                  time.Now().UTC().Format(time.RFC3339),
	}

	a.mu.Lock()
	a.state = newState
	a.remoteConnected = true
	a.lastSyncError = ""
	stateCopy := cloneAgentState(a.state)
	newBound, newStrict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	a.mu.Unlock()

	if a.statePath != "" {
		if err := config.SaveAgentState(a.statePath, stateCopy); err != nil {
			return nil, http.StatusInternalServerError, fmt.Errorf("保存内部凭据文件 state.json 失败: %w", err)
		}
	}

	// 立即重评本地过滤队列，确保旧邮箱记录绝不进入待上传队列。
	_, _, _ = a.store.ReevaluateAccountFilter(newBound, newStrict)

	// 顺带拉取一次远端严格过滤配置（写入 state.json，不碰用户配置文件）。
	_ = a.pullRemoteConfig(serverURL, joinResp.DeviceToken)

	return &JoinResult{
		CarpoolName:       joinResp.Carpool.Name,
		MemberName:        joinResp.Member.Name,
		MemberEmail:       boundEmail,
		MemberRole:        joinResp.Member.Role,
		DeviceTokenPrefix: config.MaskToken(joinResp.DeviceToken),
		Reclaimed:         joinResp.Reclaimed,
	}, resp.StatusCode, nil
}

// activeCredentials 返回当前有效且与配置匹配的服务端地址与设备凭据。
// 在 3 参数模式下，仅当 state.json 指纹与当前配置完全一致时才返回凭据，防止配置变更后误用旧 Token。
func (a *Agent) activeCredentials() (serverURL, token string) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.cfg.IsLegacyTokenMode() {
		return strings.TrimRight(a.cfg.ServerURL, "/"), strings.TrimSpace(a.cfg.Token)
	}
	if a.cfg.IsThreeParamMode() && a.state != nil && a.state.MatchesBinding(a.cfg.ServerURL, a.cfg.CarpoolCode, a.cfg.Email) {
		return strings.TrimRight(a.state.ServerURL, "/"), strings.TrimSpace(a.state.DeviceToken)
	}
	return "", ""
}

// ScanOnce 只读增量扫描所有默认与自定义目录下的 transcript.jsonl，并完成账号归属识别与本地过滤。
func (a *Agent) ScanOnce() (ScanSummary, error) {
	if changed, _ := a.ReloadConfigIfChanged(); changed {
		if err := a.EnsureBound(); err != nil {
			a.logf("配置变更后自动重新绑定暂未成功（将在同步周期重试）: %v", err)
		}
	}
	return a.scanInternal(false)
}

// RescanAll 清空本机偏移量与认证日志缓存，按最新账号绑定规则对全部历史日志重新归属与评估过滤状态。
func (a *Agent) RescanAll() (ScanSummary, error) {
	_, _ = a.ReloadConfigIfChanged()
	a.accountResolver.ClearCache()
	if err := a.store.ResetAllScanOffsets(); err != nil {
		return ScanSummary{}, err
	}
	sum, err := a.scanInternal(true)
	if err != nil {
		return sum, err
	}
	a.mu.RLock()
	boundAccounts, strict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	a.mu.RUnlock()
	_, _, _ = a.store.ReevaluateAccountFilter(boundAccounts, strict)
	return sum, nil
}

func (a *Agent) scanInternal(backfillAccount bool) (ScanSummary, error) {
	a.mu.RLock()
	extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
	paused := a.cfg.Paused
	boundAccounts, strict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	a.mu.RUnlock()

	a.accountResolver.Refresh(a.defaultRoots, extraDirs)

	files, statuses := scanner.DiscoverTranscripts(a.defaultRoots, extraDirs)
	summary := ScanSummary{FilesDiscovered: len(files)}

	for _, f := range files {
		fo, err := a.store.GetFileOffset(f.Path)
		if err != nil {
			continue
		}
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
		uAdded, err := a.store.SaveScannedRecordsWithFilter(
			res.UsageRecords, paused, boundAccounts, strict, backfillAccount,
		)
		if err != nil {
			continue
		}
		summary.UsageAdded += uAdded
		_ = a.store.SaveFileOffset(f.Path, res.NewOffset, res.LastModel)
	}

	a.mu.Lock()
	a.sourceStatuses = statuses
	a.lastScanAt = time.Now().UTC().Format(time.RFC3339)
	if summary.UsageIncluded > 0 || summary.UsageAdded > 0 {
		a.officialHasNewUsage = true
	}
	a.mu.Unlock()
	return summary, nil
}

type httpStatusError struct {
	StatusCode int
	Message    string
}

func (e *httpStatusError) Error() string {
	return e.Message
}

func (a *Agent) pullRemoteConfigIfConfigured() error {
	serverURL, token := a.activeCredentials()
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
		msg := fmt.Sprintf("拉取远端配置返回状态码 %d", resp.StatusCode)
		if errObj.Error != "" {
			msg = fmt.Sprintf("拉取远端配置被拒绝 (%d): %s", resp.StatusCode, errObj.Error)
		}
		return &httpStatusError{StatusCode: resp.StatusCode, Message: msg}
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
	if a.state == nil {
		a.state = &config.AgentState{}
	}
	oldBound, oldStrict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	remoteStrict := cfgResp.StrictAccountMatch
	memberEmail := scanner.NormalizeEmail(cfgResp.MemberEmail)
	var normalizedRemote []string
	if memberEmail != "" {
		normalizedRemote = []string{memberEmail}
	} else {
		normalizedRemote = scanner.ParseBoundAccounts(strings.Join(cfgResp.BoundAccounts, ","))
	}

	remoteChanged := !stringSlicesEqual(a.state.RemoteBoundAccounts, normalizedRemote) ||
		a.state.RemoteStrictAccountMatch == nil ||
		*a.state.RemoteStrictAccountMatch != remoteStrict ||
		a.state.RemoteConfigSyncedAt == "" ||
		(cfgResp.CarpoolName != "" && a.state.CarpoolName != cfgResp.CarpoolName) ||
		(cfgResp.MemberName != "" && a.state.MemberName != cfgResp.MemberName)

	if a.state.ServerURL == "" {
		a.state.ServerURL = serverURL
	}
	if memberEmail != "" && a.state.Email == "" {
		a.state.Email = memberEmail
	}
	a.state.RemoteBoundAccounts = normalizedRemote
	a.state.RemoteStrictAccountMatch = &remoteStrict
	a.state.RemoteConfigSyncedAt = time.Now().UTC().Format(time.RFC3339)
	if cfgResp.CarpoolName != "" {
		a.state.CarpoolName = cfgResp.CarpoolName
	}
	if cfgResp.MemberName != "" {
		a.state.MemberName = cfgResp.MemberName
	}
	newBound, newStrict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	effectiveChanged := !stringSlicesEqual(oldBound, newBound) || oldStrict != newStrict

	var stateToSave *config.AgentState
	if remoteChanged && a.statePath != "" {
		stateToSave = cloneAgentState(a.state)
	}
	a.mu.Unlock()

	if stateToSave != nil {
		_ = config.SaveAgentState(a.statePath, stateToSave)
	}
	if effectiveChanged {
		_, _, _ = a.store.ReevaluateAccountFilter(newBound, newStrict)
	}
	return nil
}

// SyncOnce 检测配置热更新与自动绑定，拉取最新严格过滤规则，再将匹配当前邮箱的脱敏记录幂等上报。
func (a *Agent) SyncOnce() error {
	_, _ = a.ReloadConfigIfChanged()
	if err := a.EnsureBound(); err != nil {
		return err
	}

	serverURL, token := a.activeCredentials()
	if serverURL == "" || token == "" {
		a.mu.Lock()
		a.remoteConnected = false
		a.lastSyncError = ""
		a.mu.Unlock()
		return nil
	}

	// 1. 拉取服务端最新严格过滤开关；若 3 参数模式下收到 401（如管理员重置过凭据），自动尝试重新上车一次。
	if err := a.pullRemoteConfig(serverURL, token); err != nil {
		var statusErr *httpStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusUnauthorized && a.canAutoRebind() {
			a.invalidateDeviceToken()
			if rebindErr := a.EnsureBound(); rebindErr == nil {
				serverURL, token = a.activeCredentials()
				err = a.pullRemoteConfig(serverURL, token)
			}
		}
		if err != nil {
			a.mu.Lock()
			a.remoteConnected = false
			a.lastSyncError = err.Error()
			a.mu.Unlock()
			return err
		}
	}

	// 2. 刷新当前识别到的 AGY 登录账号并生成脱敏心跳状态（绝不上传非目标账号邮箱）。
	a.mu.RLock()
	extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
	boundAccounts, strict, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	paused := a.cfg.Paused
	a.mu.RUnlock()

	a.accountResolver.Refresh(a.defaultRoots, extraDirs)
	detected := a.accountResolver.CurrentAccount()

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
		ingestRes, err := a.postIngest(serverURL, token, nil, hbMeta)
		if err != nil {
			a.mu.Lock()
			a.remoteConnected = false
			a.lastSyncError = err.Error()
			a.mu.Unlock()
			return err
		}
		a.mu.Lock()
		a.remoteConnected = true
		if ingestRes.MemberName != "" && a.state != nil {
			a.state.MemberName = ingestRes.MemberName
		}
		a.lastSyncAt = time.Now().UTC().Format(time.RFC3339)
		a.lastSyncError = ""
		a.mu.Unlock()
		return nil
	}

	// 3. 取出待上传的官方共享池配额快照。
	// 默认彻底关闭自动调用 agy CLI（0 次请求）；仅当用户显式开启 sync_official_quota=true 时才按 ≥30 分钟且仅首次/有新用量时采集。
	a.mu.RLock()
	syncOfficial := a.cfg.SyncOfficialQuota
	loopRunning := a.officialLoopRunning
	officialQuotas := append([]scanner.OfficialQuotaRecord(nil), a.pendingOfficialQuotas...)
	a.mu.RUnlock()
	if syncOfficial && !loopRunning && len(officialQuotas) == 0 {
		officialQuotas = a.collectOfficialQuotasIfDue(context.Background(), extraDirs, boundAccounts, false)
	}

	sentAny := false
	for {
		usageRows, err := a.store.GetPendingUsage(200)
		if err != nil {
			return err
		}
		if len(usageRows) == 0 && sentAny {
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
			if latestStats, sErr := a.store.GetSyncStats(); sErr == nil {
				hbMeta.FilteredCount = latestStats.AccountFilteredUsage
			}
		}

		sendingOfficial := !sentAny && len(officialQuotas) > 0
		if sendingOfficial {
			hbMeta.OfficialQuotas = officialQuotas
		} else {
			hbMeta.OfficialQuotas = nil
		}

		ingestRes, err := a.postIngest(serverURL, token, usagePayload, hbMeta)
		if err != nil {
			a.mu.Lock()
			a.remoteConnected = false
			a.lastSyncError = err.Error()
			a.mu.Unlock()
			return err
		}

		_ = a.store.MarkUsageSynced(usageIDs)

		if sendingOfficial {
			a.mu.Lock()
			a.pendingOfficialQuotas = nil
			a.mu.Unlock()
			detail := fmt.Sprintf("已上报 %d 个配额桶（服务端更新 %d 个）", len(officialQuotas), ingestRes.OfficialQuotasUpdated)
			a.recordOfficialQuotaOutcome("ok", detail, len(officialQuotas), true)
		}

		a.mu.Lock()
		a.remoteConnected = true
		if ingestRes.MemberName != "" && a.state != nil {
			a.state.MemberName = ingestRes.MemberName
		}
		a.lastSyncAt = time.Now().UTC().Format(time.RFC3339)
		a.lastSyncError = ""
		a.mu.Unlock()

		sentAny = true
		if len(usageRows) < 200 {
			break
		}
	}
	return nil
}

func (a *Agent) canAutoRebind() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg.IsThreeParamMode() && !a.cfg.IsPlaceholderTemplate()
}

func (a *Agent) invalidateDeviceToken() {
	a.mu.Lock()
	if a.state != nil {
		a.state.DeviceToken = ""
	}
	a.mu.Unlock()
}

// StateSnapshot 返回当前内部运行态的只读副本（供状态诊断与测试核验）。
func (a *Agent) StateSnapshot() config.AgentState {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.state == nil {
		return config.AgentState{}
	}
	return *cloneAgentState(a.state)
}

// InspectStatus 只读聚合当前配置文件、内部绑定状态、本机识别邮箱与本地数据库统计（供 `agy-quota status` 使用）。
func InspectStatus(res config.ResolveConfigResult, cfg *config.AgentConfig, st *config.AgentState, store *storage.AgentStore, opts Options) StatusReport {
	// 深拷贝输入配置与状态，保持 InspectStatus 严格只读且不与后台采集协程竞态。
	cfg = cloneAgentConfig(cfg)
	cfg.Normalize()
	st = cloneAgentState(st)
	st.Normalize()

	roots := opts.DefaultRoots
	if roots == nil {
		roots = scanner.DefaultSourceRoots()
	}
	resolver := scanner.NewAccountResolver(scanner.AccountResolverOptions{
		Location:       opts.LogLocation,
		AppStoragePath: opts.AppStoragePath,
	})
	resolver.Refresh(roots, cfg.ExtraDirs)
	detected := resolver.CurrentAccount()
	_, sources := scanner.DiscoverTranscripts(roots, cfg.ExtraDirs)

	var syncStats storage.LocalSyncStats
	if store != nil {
		syncStats, _ = store.GetSyncStats()
	}

	boundAccounts, strict, _ := cfg.EffectiveAccountFilterWithState(st)
	matchStatus := "unfiltered"
	if len(boundAccounts) > 0 {
		if detected.Email == "" {
			matchStatus = "unknown"
		} else if scanner.MatchesBoundAccounts(detected.Email, boundAccounts, strict) {
			matchStatus = "matched"
		} else {
			matchStatus = "mismatched"
		}
	}

	mode := "local_only"
	bindingStatus := "unbound"
	tokenMasked := ""
	switch {
	case cfg.IsPlaceholderTemplate():
		mode = "template_unfilled"
		bindingStatus = "unbound"
	case cfg.IsThreeParamMode():
		mode = "three_param"
		if st.MatchesBinding(cfg.ServerURL, cfg.CarpoolCode, cfg.Email) {
			bindingStatus = "bound"
			tokenMasked = config.MaskToken(st.DeviceToken)
		} else if st.DeviceToken != "" {
			bindingStatus = "needs_rebind"
			tokenMasked = config.MaskToken(st.DeviceToken)
		} else {
			bindingStatus = "unbound"
		}
	case cfg.IsLegacyTokenMode():
		mode = "legacy_token"
		bindingStatus = "legacy_token"
		tokenMasked = config.MaskToken(cfg.Token)
	}

	carpoolName := st.CarpoolName
	if carpoolName == "" {
		carpoolName = cfg.CarpoolName
	}
	memberName := st.MemberName
	if memberName == "" {
		memberName = cfg.MemberName
	}

	return StatusReport{
		ConfigPath:         res.Path,
		ConfigExists:       res.Exists,
		ConfigSource:       res.Source,
		StatePath:          opts.StatePath,
		DBPath:             opts.DBPath,
		Mode:               mode,
		ServerURL:          cfg.ServerURL,
		CarpoolCodeMasked:  config.MaskCarpoolCode(cfg.CarpoolCode),
		ConfigEmail:        cfg.Email,
		TokenMasked:        tokenMasked,
		Paused:             cfg.Paused,
		BindingStatus:      bindingStatus,
		CarpoolName:        carpoolName,
		MemberName:         memberName,
		BoundAt:            st.BoundAt,
		DetectedEmail:      detected.Email,
		DetectedSource:     detected.Source,
		EffectiveBound:           boundAccounts,
		EffectiveStrict:          strict,
		AccountMatchStatus:       matchStatus,
		SyncOfficialQuotaEnabled: cfg.SyncOfficialQuota,
		AgyCLIPath:               scanner.ResolveAgyBinaryPath(),
		LastOfficialQuotaAt:      st.LastOfficialQuotaAt,
		LastOfficialQuotaStatus:  st.LastOfficialQuotaStatus,
		LastOfficialQuotaDetail:  st.LastOfficialQuotaDetail,
		LastOfficialQuotaBuckets: st.LastOfficialQuotaBuckets,
		SyncStats:                syncStats,
		Sources:                  sources,
	}
}

func (a *Agent) recordOfficialQuotaOutcome(status, detail string, buckets int, alwaysLog bool) {
	nowStr := a.nowFunc().UTC().Format(time.RFC3339)
	logKey := status + "|" + detail

	a.mu.Lock()
	shouldLog := alwaysLog || a.lastOfficialLogKey != logKey
	a.lastOfficialLogKey = logKey
	var stateToSave *config.AgentState
	if a.state != nil {
		a.state.LastOfficialQuotaAt = nowStr
		a.state.LastOfficialQuotaStatus = status
		a.state.LastOfficialQuotaDetail = detail
		a.state.LastOfficialQuotaBuckets = buckets
		if a.statePath != "" {
			stateToSave = cloneAgentState(a.state)
		}
	}
	a.mu.Unlock()

	if stateToSave != nil {
		_ = config.SaveAgentState(a.statePath, stateToSave)
	}
	if shouldLog {
		if status == "ok" {
			a.logf("官方共享池配额同步成功：%s", detail)
		} else {
			a.logf("官方共享池配额未上报（%s）：%s", status, detail)
		}
	}
}

// SyncOfficialOnce 手动执行一次只读 `agy usage --json` 并立刻上报至服务端（供 `agy-quota sync-official` 单次命令使用，采完即退、绝不常驻轮询）。
func (a *Agent) SyncOfficialOnce(ctx context.Context) (OfficialSyncResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := a.EnsureBound(); err != nil {
		return OfficialSyncResult{}, err
	}
	_ = a.pullRemoteConfigIfConfigured()

	serverURL, token := a.activeCredentials()
	if serverURL == "" || token == "" {
		return OfficialSyncResult{}, errors.New("客户端尚未完成服务端绑定，请先配置 server_url / carpool_code / email")
	}

	a.mu.RLock()
	extraDirs := append([]string(nil), a.cfg.ExtraDirs...)
	boundAccounts, _, _ := a.cfg.EffectiveAccountFilterWithState(a.state)
	a.mu.RUnlock()
	if len(boundAccounts) == 0 {
		return OfficialSyncResult{}, errors.New("未配置绑定邮箱，无法执行防串号校验")
	}

	binPath := scanner.ResolveAgyBinaryPath()
	// 预检：若已明确识别到 CLI 登录的是其他账号，直接拒绝以免污染共享池
	a.accountResolver.Refresh(a.defaultRoots, extraDirs)
	preCLI := a.accountResolver.CLIAccountEmail()
	if preCLI != "" && !scanner.MatchesBoundAccounts(preCLI, boundAccounts, true) {
		a.recordOfficialQuotaOutcome("skipped_account_mismatch", "本机 AGY CLI 活跃账号与绑定邮箱不一致（防串号跳过）", 0, true)
		return OfficialSyncResult{AgyCLIPath: binPath}, errors.New("本机 AGY CLI 当前登录账号与配置绑定邮箱不一致，为防串号已拒绝上报")
	}

	nowUTC := a.nowFunc().UTC()
	records, err := scanner.CollectOfficialQuotasWithError(ctx, a.officialQuotaRunner, nowUTC)
	if err != nil {
		if errors.Is(err, scanner.ErrAgyNotFound) {
			a.recordOfficialQuotaOutcome("skipped_not_found", "未找到 agy CLI 可执行文件", 0, true)
			return OfficialSyncResult{}, scanner.ErrAgyNotFound
		}
		a.recordOfficialQuotaOutcome("failed", fmt.Sprintf("执行 agy usage --json 失败: %v", err), 0, true)
		return OfficialSyncResult{AgyCLIPath: binPath}, err
	}

	// 执行后刷新 CLI 认证日志，严格要求检测到的 CLI 账号与绑定邮箱一致
	a.accountResolver.Refresh(a.defaultRoots, extraDirs)
	postCLI := a.accountResolver.CLIAccountEmail()
	if postCLI == "" {
		a.recordOfficialQuotaOutcome("skipped_account_unknown", "未从本机 AGY CLI 日志识别到活跃邮箱（防串号跳过）", 0, true)
		return OfficialSyncResult{AgyCLIPath: binPath}, errors.New("未从本机 AGY CLI 日志识别到活跃账号邮箱，为防串号已拒绝上报")
	}
	if !scanner.MatchesBoundAccounts(postCLI, boundAccounts, true) {
		a.recordOfficialQuotaOutcome("skipped_account_mismatch", "本机 AGY CLI 活跃账号与绑定邮箱不一致（防串号跳过）", 0, true)
		return OfficialSyncResult{AgyCLIPath: binPath}, errors.New("本机 AGY CLI 当前登录账号与配置绑定邮箱不一致，为防串号已拒绝上报")
	}

	matchTrue := true
	ingestRes, err := a.postIngest(serverURL, token, []scanner.UsageRecord{}, ingestHeartbeatMeta{
		DetectedAccountMatch: &matchTrue,
		MatchedAccountMask:   scanner.MaskEmail(postCLI),
		OfficialQuotas:       records,
	})
	if err != nil {
		a.recordOfficialQuotaOutcome("failed", fmt.Sprintf("上报官方配额失败: %v", err), 0, true)
		return OfficialSyncResult{AgyCLIPath: binPath, Records: records}, err
	}

	detail := fmt.Sprintf("手动单次上报 %d 个配额桶（服务端更新 %d 个）", len(records), ingestRes.OfficialQuotasUpdated)
	a.recordOfficialQuotaOutcome("ok", detail, len(records), true)
	return OfficialSyncResult{
		AgyCLIPath:    binPath,
		Records:       records,
		ServerUpdated: ingestRes.OfficialQuotasUpdated,
	}, nil
}

// collectOfficialQuotasIfDue 在显式开启 sync_official_quota=true 时，按 ≥30 分钟节流且仅首次启动或有新增本地用量时只读执行 `agy usage --json`，
// 并强制校验本机活跃 AGY CLI 账号邮箱与用户绑定邮箱严格一致后才返回快照（防串号污染拼车共享池）。
func (a *Agent) collectOfficialQuotasIfDue(ctx context.Context, extraDirs []string, boundAccounts []string, isInitial bool) []scanner.OfficialQuotaRecord {
	if len(boundAccounts) == 0 {
		return nil
	}
	nowUTC := a.nowFunc().UTC()

	a.mu.Lock()
	if !a.cfg.SyncOfficialQuota {
		a.mu.Unlock()
		return nil
	}
	if a.officialCollectRunning {
		a.mu.Unlock()
		return nil
	}
	isFirst := a.lastOfficialAttemptAt.IsZero()
	if !isFirst {
		if nowUTC.Sub(a.lastOfficialAttemptAt) < a.officialQuotaInterval {
			a.mu.Unlock()
			return nil
		}
		if !isInitial && !a.officialHasNewUsage {
			// 本周期内无新增本地用量，绝不空转轮询
			a.mu.Unlock()
			return nil
		}
	}
	a.lastOfficialAttemptAt = nowUTC
	a.officialHasNewUsage = false
	a.officialCollectRunning = true
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.officialCollectRunning = false
		a.mu.Unlock()
	}()

	// 执行前刷新并快检：若已明确识别到 CLI 登录的是其他账号，直接跳过不拉起进程。
	a.accountResolver.Refresh(a.defaultRoots, extraDirs)
	preCLI := a.accountResolver.CLIAccountEmail()
	if preCLI != "" && !scanner.MatchesBoundAccounts(preCLI, boundAccounts, true) {
		a.recordOfficialQuotaOutcome("skipped_account_mismatch", "本机 AGY CLI 活跃账号与绑定邮箱不一致（防串号跳过）", 0, false)
		return nil
	}

	records, err := scanner.CollectOfficialQuotasWithError(ctx, a.officialQuotaRunner, nowUTC)
	if err != nil {
		if errors.Is(err, scanner.ErrAgyNotFound) {
			a.recordOfficialQuotaOutcome("skipped_not_found", "未找到 agy CLI 可执行文件（已跳过，不影响正常上报）", 0, false)
		} else {
			a.recordOfficialQuotaOutcome("failed", fmt.Sprintf("执行 agy usage --json 失败（已跳过）: %v", err), 0, false)
		}
		return nil
	}

	// 执行后刷新 CLI 认证日志（`agy usage --json` 本身会写入当次认证账号），严格要求检测到的 CLI 账号与绑定邮箱一致。
	a.accountResolver.Refresh(a.defaultRoots, extraDirs)
	postCLI := a.accountResolver.CLIAccountEmail()
	if postCLI == "" {
		a.recordOfficialQuotaOutcome("skipped_account_unknown", "未从本机 AGY CLI 日志识别到活跃邮箱（防串号跳过）", 0, false)
		return nil
	}
	if !scanner.MatchesBoundAccounts(postCLI, boundAccounts, true) {
		a.recordOfficialQuotaOutcome("skipped_account_mismatch", "本机 AGY CLI 活跃账号与绑定邮箱不一致（防串号跳过）", 0, false)
		return nil
	}
	return records
}

type ingestResult struct {
	MemberName            string
	OfficialQuotasUpdated int
}

type ingestHeartbeatMeta struct {
	DetectedAccountMatch *bool
	MatchedAccountMask   string
	FilteredCount        int
	Paused               bool
	OfficialQuotas       []scanner.OfficialQuotaRecord
}

func (a *Agent) postIngest(
	serverURL, token string,
	usage []scanner.UsageRecord,
	meta ingestHeartbeatMeta,
) (ingestResult, error) {
	payload := map[string]any{
		"agent_version":  version.Version,
		"agent_os":       runtime.GOOS + "/" + runtime.GOARCH,
		"device_id":      a.deviceID,
		"usage":          usage,
		"filtered_count": meta.FilteredCount,
		"paused":         meta.Paused,
	}
	if len(meta.OfficialQuotas) > 0 {
		payload["official_quotas"] = meta.OfficialQuotas
	}
	if meta.DetectedAccountMatch != nil {
		payload["detected_account_match"] = *meta.DetectedAccountMatch
	}
	if meta.MatchedAccountMask != "" {
		payload["matched_account_mask"] = meta.MatchedAccountMask
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return ingestResult{}, err
	}
	req, err := http.NewRequest(http.MethodPost, serverURL+"/api/ingest", bytes.NewReader(bodyBytes))
	if err != nil {
		return ingestResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return ingestResult{}, fmt.Errorf("连接服务端失败: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var errObj struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBytes, &errObj)
		msg := fmt.Sprintf("服务端返回异常状态码 %d", resp.StatusCode)
		if errObj.Error != "" {
			msg = fmt.Sprintf("服务端拒绝 (%d): %s", resp.StatusCode, errObj.Error)
		}
		return ingestResult{}, &httpStatusError{StatusCode: resp.StatusCode, Message: msg}
	}

	var okObj struct {
		MemberName            string `json:"member_name"`
		OfficialQuotasUpdated int    `json:"official_quotas_updated"`
	}
	_ = json.Unmarshal(respBytes, &okObj)
	return ingestResult{
		MemberName:            okObj.MemberName,
		OfficialQuotasUpdated: okObj.OfficialQuotasUpdated,
	}, nil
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
