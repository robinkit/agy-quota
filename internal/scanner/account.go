package scanner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AccountWindow 表示某个时刻起本机登录或切换到的 Google 账号记录。
type AccountWindow struct {
	At    time.Time `json:"at"`
	Email string    `json:"email"`
}

// DetectedAccountInfo 表示当前本机识别到的最新 AGY 登录账号信息。
type DetectedAccountInfo struct {
	Email  string `json:"email"`
	Masked string `json:"masked"`
	Source string `json:"source"`
}

type cachedAuthLog struct {
	size    int64
	modTime time.Time
	windows []AccountWindow
}

// AccountResolver 负责纯只读解析本机 AGY / Orca 明文日志与 app_storage.json，
// 构建各目录独立的账号登录时间线；绝不触碰任何 token / refresh_token / keyring / 对话正文。
type AccountResolver struct {
	mu             sync.Mutex
	loc            *time.Location
	appStoragePath string

	fileCache       map[string]cachedAuthLog
	rootTimelines   map[string][]AccountWindow
	cliTimeline     []AccountWindow
	globalTimeline  []AccountWindow
	desktopHistory  []AccountWindow
	desktopEmail    string
	desktopModTime  time.Time
	desktopFileSize int64
	currentAccount  DetectedAccountInfo
	lastRefreshAt   time.Time
}

// AccountResolverOptions 允许测试注入自定义时区或 app_storage.json 路径。
type AccountResolverOptions struct {
	Location       *time.Location
	AppStoragePath string
}

// NewAccountResolver 创建只读本地账号解析器。
func NewAccountResolver(opts AccountResolverOptions) *AccountResolver {
	loc := opts.Location
	if loc == nil {
		loc = time.Local
	}
	appPath := strings.TrimSpace(opts.AppStoragePath)
	if appPath == "" {
		appPath = DefaultAppStoragePath()
	}
	return &AccountResolver{
		loc:            loc,
		appStoragePath: appPath,
		fileCache:      make(map[string]cachedAuthLog),
		rootTimelines:  make(map[string][]AccountWindow),
	}
}

// DefaultAppStoragePath 返回跨平台 Antigravity 桌面端 app_storage.json 默认路径。
func DefaultAppStoragePath() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" && home != "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		if appData == "" {
			return ""
		}
		return filepath.Join(appData, "Antigravity", "app_storage.json")
	case "darwin":
		if home == "" {
			return ""
		}
		return filepath.Join(home, "Library", "Application Support", "Antigravity", "app_storage.json")
	default:
		xdgConfig := os.Getenv("XDG_CONFIG_HOME")
		if xdgConfig == "" && home != "" {
			xdgConfig = filepath.Join(home, ".config")
		}
		if xdgConfig == "" {
			return ""
		}
		return filepath.Join(xdgConfig, "Antigravity", "app_storage.json")
	}
}

// NormalizeEmail 统一将邮箱转为小写并去除首尾空白。
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// IsValidEmail 校验邮箱格式是否合法（含单一 @、有效域名且无空白或危险字符）。
func IsValidEmail(raw string) bool {
	e := NormalizeEmail(raw)
	if len(e) < 5 || len(e) > 254 {
		return false
	}
	if strings.Count(e, "@") != 1 {
		return false
	}
	at := strings.IndexByte(e, '@')
	if at <= 0 || at >= len(e)-3 {
		return false
	}
	local := e[:at]
	domain := e[at+1:]
	if strings.ContainsAny(e, " \t\r\n<>\"'\\") {
		return false
	}
	if strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") {
		return false
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.HasPrefix(domain, "-") || strings.HasSuffix(domain, "-") {
		return false
	}
	parts := strings.Split(domain, ".")
	if len(parts) < 2 || len(parts[len(parts)-1]) < 2 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
	}
	return true
}

// DefaultNicknameFromEmail 从邮箱提取 @ 前缀作为默认显示昵称（最多 32 个字符）。
func DefaultNicknameFromEmail(raw string) string {
	e := NormalizeEmail(raw)
	if at := strings.IndexByte(e, '@'); at > 0 {
		e = e[:at]
	}
	runes := []rune(strings.TrimSpace(e))
	if len(runes) > 32 {
		runes = runes[:32]
	}
	if len(runes) == 0 {
		return "成员"
	}
	return string(runes)
}

// ParseBoundAccounts 将逗号/分号/换行分隔的绑定账号列表规范化为去重小写切片。
func ParseBoundAccounts(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	})
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		e := NormalizeEmail(p)
		if e == "" {
			continue
		}
		if _, ok := seen[e]; ok {
			continue
		}
		seen[e] = struct{}{}
		out = append(out, e)
	}
	return out
}

// FormatBoundAccounts 将绑定账号切片格式化为逗号分隔字符串。
func FormatBoundAccounts(accounts []string) string {
	if len(accounts) == 0 {
		return ""
	}
	clean := make([]string, 0, len(accounts))
	seen := make(map[string]struct{}, len(accounts))
	for _, a := range accounts {
		e := NormalizeEmail(a)
		if e == "" {
			continue
		}
		if _, ok := seen[e]; ok {
			continue
		}
		seen[e] = struct{}{}
		clean = append(clean, e)
	}
	return strings.Join(clean, ",")
}

// MaskEmail 将邮箱脱敏为如 ad***@example.com 格式，避免在非必要场景暴露完整邮箱。
func MaskEmail(email string) string {
	e := NormalizeEmail(email)
	if e == "" {
		return ""
	}
	idx := strings.IndexByte(e, '@')
	if idx <= 0 {
		if len(e) <= 2 {
			return e + "***"
		}
		return e[:2] + "***"
	}
	local := e[:idx]
	domain := e[idx:]
	switch {
	case len(local) <= 1:
		return local + "***" + domain
	case len(local) <= 3:
		return local[:1] + "***" + domain
	default:
		return local[:2] + "***" + domain
	}
}

// MatchesBoundAccounts 判断某条记录归属邮箱是否匹配当前绑定账号策略。
// 当 boundAccounts 为空时表示不过滤，全部放行。
// 当 strict=true 时，未识别出邮箱（空字符串）的记录会被跳过；strict=false 时仅跳过明确属于其他邮箱的记录。
func MatchesBoundAccounts(accountEmail string, boundAccounts []string, strict bool) bool {
	if len(boundAccounts) == 0 {
		return true
	}
	email := NormalizeEmail(accountEmail)
	if email == "" {
		return !strict
	}
	for _, b := range boundAccounts {
		if email == NormalizeEmail(b) {
			return true
		}
	}
	return false
}

// ClearCache 清空文件解析缓存（用于手动全量重扫）。
func (r *AccountResolver) ClearCache() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fileCache = make(map[string]cachedAuthLog)
	r.desktopModTime = time.Time{}
	r.desktopFileSize = -1
}

// Refresh 只读刷新所有 Orca / CLI 认证日志时间线与桌面端 app_storage.json 状态。
func (r *AccountResolver) Refresh(defaultRoots []SourceRoot, extraDirs []string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.refreshDesktopStorageLocked()

	rootTimelines := make(map[string][]AccountWindow)
	var cliTimeline []AccountWindow
	var globalTimeline []AccountWindow

	var latestLogWin AccountWindow
	var latestLogSource string

	// 1. 扫描默认目录中的 Orca 会话与 CLI 日志目录。
	for _, root := range defaultRoots {
		switch root.Kind {
		case "orca_sessions":
			entries, err := os.ReadDir(root.Path)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				sessDir := filepath.Clean(filepath.Join(root.Path, e.Name()))
				wins := r.scanAuthLogsInRootLocked(sessDir)
				if len(wins) > 0 {
					rootTimelines[sessDir] = wins
					globalTimeline = append(globalTimeline, wins...)
					last := wins[len(wins)-1]
					if last.At.After(latestLogWin.At) {
						latestLogWin = last
						latestLogSource = "orca_log"
					}
				}
			}
		case "agy_cli":
			cliRoot := root.Path
			if strings.EqualFold(filepath.Base(cliRoot), "brain") {
				cliRoot = filepath.Dir(cliRoot)
			}
			cliRoot = filepath.Clean(cliRoot)
			wins := r.scanAuthLogsInRootLocked(cliRoot)
			if len(wins) > 0 {
				rootTimelines[cliRoot] = wins
				cliTimeline = append(cliTimeline, wins...)
				globalTimeline = append(globalTimeline, wins...)
				last := wins[len(wins)-1]
				if last.At.After(latestLogWin.At) {
					latestLogWin = last
					latestLogSource = "cli_log"
				}
			}
		}
	}

	// 2. 扫描自定义扩展目录（若目录下直接含 log/cli.log 或其一级子目录含 log/cli.log）。
	for _, rawDir := range extraDirs {
		d := expandHome(strings.TrimSpace(rawDir))
		if d == "" {
			continue
		}
		cleanDir := filepath.Clean(d)
		if wins := r.scanAuthLogsInRootLocked(cleanDir); len(wins) > 0 {
			rootTimelines[cleanDir] = wins
			globalTimeline = append(globalTimeline, wins...)
			last := wins[len(wins)-1]
			if last.At.After(latestLogWin.At) {
				latestLogWin = last
				latestLogSource = "extra_log"
			}
		}
		if entries, err := os.ReadDir(cleanDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				sub := filepath.Clean(filepath.Join(cleanDir, e.Name()))
				if wins := r.scanAuthLogsInRootLocked(sub); len(wins) > 0 {
					rootTimelines[sub] = wins
					globalTimeline = append(globalTimeline, wins...)
					last := wins[len(wins)-1]
					if last.At.After(latestLogWin.At) {
						latestLogWin = last
						latestLogSource = "extra_log"
					}
				}
			}
		}
	}

	cliTimeline = sortAndCompactWindows(cliTimeline)
	globalTimeline = sortAndCompactWindows(globalTimeline)

	r.rootTimelines = rootTimelines
	r.cliTimeline = cliTimeline
	r.globalTimeline = globalTimeline
	r.lastRefreshAt = time.Now().UTC()

	// 计算当前识别到的最新 AGY 登录账号（在桌面 app_storage.json 与最新认证日志之间取更新者）。
	r.currentAccount = r.computeCurrentAccountLocked(latestLogWin, latestLogSource)
}

func (r *AccountResolver) computeCurrentAccountLocked(latestLog AccountWindow, latestLogSource string) DetectedAccountInfo {
	hasDesktop := r.desktopEmail != ""
	hasLog := latestLog.Email != ""

	switch {
	case hasDesktop && hasLog:
		// 若 app_storage.json 修改时间不早于最新认证日志，优先以桌面端为准；
		// 若日志更晚且邮箱不同（如仅 CLI/Orca 切号），取最新认证日志。
		if !r.desktopModTime.Before(latestLog.At) || r.desktopEmail == latestLog.Email {
			return DetectedAccountInfo{
				Email:  r.desktopEmail,
				Masked: MaskEmail(r.desktopEmail),
				Source: "desktop_app_storage",
			}
		}
		return DetectedAccountInfo{
			Email:  latestLog.Email,
			Masked: MaskEmail(latestLog.Email),
			Source: latestLogSource,
		}
	case hasDesktop:
		return DetectedAccountInfo{
			Email:  r.desktopEmail,
			Masked: MaskEmail(r.desktopEmail),
			Source: "desktop_app_storage",
		}
	case hasLog:
		return DetectedAccountInfo{
			Email:  latestLog.Email,
			Masked: MaskEmail(latestLog.Email),
			Source: latestLogSource,
		}
	default:
		return DetectedAccountInfo{Source: "none"}
	}
}

// CurrentAccount 返回当前本机识别到的最新 AGY 登录账号信息。
func (r *AccountResolver) CurrentAccount() DetectedAccountInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.currentAccount
}

// CLIAccountEmail 返回从 AGY CLI 日志时间线识别到的最新活跃 CLI 登录邮箱（用于防串号保护）。
// 若未在 antigravity-cli 日志中识别到有效账号，返回空字符串。
func (r *AccountResolver) CLIAccountEmail() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cliTimeline) == 0 {
		return ""
	}
	return r.cliTimeline[len(r.cliTimeline)-1].Email
}

// DesktopEmail 返回从桌面端 app_storage.json 读取的明文登录邮箱。
func (r *AccountResolver) DesktopEmail() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.desktopEmail
}

// ResolveAccount 根据日志来源类型、transcript.jsonl 路径和记录时间戳，推断该条调用的归属 Google 邮箱。
func (r *AccountResolver) ResolveAccount(sourceKind, transcriptPath string, recordTime time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()

	tUTC := recordTime.UTC()

	// 1. 优先查所属根目录独立时间线（每个 Orca agy-sessions/<hash> 独立、antigravity-cli 独立）。
	if rootDir := inferAuthRootForTranscript(sourceKind, transcriptPath, r.rootTimelines); rootDir != "" {
		if tl := r.rootTimelines[rootDir]; len(tl) > 0 {
			if email := findLatestAccountAtOrBefore(tl, tUTC); email != "" {
				return email
			}
		}
	}

	// 2. 桌面端目录 ~/.gemini/antigravity/brain/*：
	// 若同时间段有 CLI/Orca 认证时间线或运行时观测到的桌面端切号记录匹配则优先按时间线匹配，
	// 否则回退使用 app_storage.json 中的 lastLoginUsername。
	if sourceKind == "agy_desktop" {
		bestWin, hasBest := findLatestWindowAtOrBefore(r.globalTimeline, tUTC)
		if dWin, ok := findLatestWindowAtOrBefore(r.desktopHistory, tUTC); ok {
			if !hasBest || !dWin.At.Before(bestWin.At) {
				bestWin = dWin
				hasBest = true
			}
		}
		if hasBest && bestWin.Email != "" {
			return bestWin.Email
		}
		return r.desktopEmail
	}

	// 3. 非桌面端若所属根目录未匹配到（例如早期日志文件已被清理），回退全局时间线（At <= T）。
	if email := findLatestAccountAtOrBefore(r.globalTimeline, tUTC); email != "" {
		return email
	}

	// 4. 实时新产生记录（最近 30 分钟内）若尚无对应日志行，可参考桌面端当前登录邮箱。
	if r.desktopEmail != "" && !tUTC.IsZero() && time.Since(tUTC) <= 30*time.Minute && time.Since(tUTC) >= -5*time.Minute {
		return r.desktopEmail
	}

	return ""
}

// ResolveAccountForTimeString 便捷包装：接受 RFC3339 时间字符串。
func (r *AccountResolver) ResolveAccountForTimeString(sourceKind, transcriptPath, createdAt string) string {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(createdAt))
	if err != nil {
		t, err = time.Parse(time.RFC3339, strings.TrimSpace(createdAt))
		if err != nil {
			t = time.Now().UTC()
		}
	}
	return r.ResolveAccount(sourceKind, transcriptPath, t)
}

func inferAuthRootForTranscript(sourceKind, transcriptPath string, rootTimelines map[string][]AccountWindow) string {
	clean := filepath.Clean(transcriptPath)
	// 标准结构：<root>/brain/<conv_id>/.system_generated/logs/transcript.jsonl
	// 向上寻找 "brain" 目录的上一级作为归属 root。
	cur := filepath.Dir(clean)
	for i := 0; i < 8; i++ {
		if strings.EqualFold(filepath.Base(cur), "brain") {
			parent := filepath.Clean(filepath.Dir(cur))
			if _, ok := rootTimelines[parent]; ok {
				return parent
			}
			break
		}
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}

	// 兜底：逐级向上匹配已登记的 rootTimelines（覆盖自定义 extra_dir 结构）。
	cur = filepath.Dir(clean)
	for i := 0; i < 8; i++ {
		if _, ok := rootTimelines[cur]; ok {
			return cur
		}
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	_ = sourceKind
	return ""
}

func (r *AccountResolver) refreshDesktopStorageLocked() {
	if r.appStoragePath == "" {
		return
	}
	info, err := os.Stat(r.appStoragePath)
	if err != nil {
		return
	}
	if info.ModTime().Equal(r.desktopModTime) && info.Size() == r.desktopFileSize {
		return
	}
	email, err := ReadDesktopAppStorageEmail(r.appStoragePath)
	if err != nil {
		return
	}
	r.desktopModTime = info.ModTime()
	r.desktopFileSize = info.Size()
	if email != "" {
		changed := r.desktopEmail != email
		r.desktopEmail = email
		if changed {
			r.desktopHistory = append(r.desktopHistory, AccountWindow{
				At:    info.ModTime().UTC(),
				Email: email,
			})
			r.desktopHistory = sortAndCompactWindows(r.desktopHistory)
		}
	}
}

// ReadDesktopAppStorageEmail 只读解析 Antigravity 桌面端 app_storage.json 中的明文字段 agy.onboarding.lastLoginUsername。
func ReadDesktopAppStorageEmail(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return "", err
	}
	raw, ok := obj["agy.onboarding.lastLoginUsername"]
	if !ok || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", nil
	}
	email := NormalizeEmail(s)
	if !looksLikeEmail(email) {
		return "", nil
	}
	return email, nil
}

func (r *AccountResolver) scanAuthLogsInRootLocked(rootDir string) []AccountWindow {
	var all []AccountWindow

	// 1. 根目录下的 cli.log
	cliLog := filepath.Join(rootDir, "cli.log")
	if wins := r.parseLogFileCachedLocked(cliLog); len(wins) > 0 {
		all = append(all, wins...)
	}

	// 2. <root>/log/ 下的 acp-server-*.log、acp-login-*.log、cli-*.log、cli.log
	logDir := filepath.Join(rootDir, "log")
	entries, err := os.ReadDir(logDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !isTargetAuthLogName(name) {
				continue
			}
			fp := filepath.Join(logDir, name)
			if wins := r.parseLogFileCachedLocked(fp); len(wins) > 0 {
				all = append(all, wins...)
			}
		}
	}

	return sortAndCompactWindows(all)
}

func isTargetAuthLogName(name string) bool {
	lower := strings.ToLower(name)
	if !strings.HasSuffix(lower, ".log") {
		return false
	}
	return strings.HasPrefix(lower, "acp-server-") ||
		strings.HasPrefix(lower, "acp-login-") ||
		strings.HasPrefix(lower, "cli-") ||
		lower == "cli.log"
}

func (r *AccountResolver) parseLogFileCachedLocked(filePath string) []AccountWindow {
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return nil
	}
	if cached, ok := r.fileCache[filePath]; ok {
		if cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
			return cached.windows
		}
	}
	wins, err := ParseAuthLogFile(filePath, info.ModTime(), r.loc)
	if err != nil {
		return nil
	}
	r.fileCache[filePath] = cachedAuthLog{
		size:    info.Size(),
		modTime: info.ModTime(),
		windows: wins,
	}
	return wins
}

var (
	reFilenameDate = regexp.MustCompile(`(20\d{2})(\d{2})(\d{2})`)
	reGlogPrefix   = regexp.MustCompile(`^[IWEF](\d{2})(\d{2})\s+(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?\s+`)
	reApplyAuth    = regexp.MustCompile(`applyAuthResult:\s*email=([^\s,;]+)`)
	reOAuthSuccess = regexp.MustCompile(`authenticated successfully as\s+([^\s,;)\]]+)`)

	markerApplyAuth    = []byte("applyAuthResult:")
	markerOAuthSuccess = []byte("authenticated successfully as ")
)

// ParseAuthLogFile 只读扫描单个 glog 日志文件，仅提取带时间戳的账号认证记录。
func ParseAuthLogFile(filePath string, modTime time.Time, loc *time.Location) ([]AccountWindow, error) {
	if loc == nil {
		loc = time.Local
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	baseYear := inferYearFromFilenameOrModTime(filepath.Base(filePath), modTime, loc)

	var windows []AccountWindow
	reader := bufio.NewReaderSize(f, 32*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			// 快速字节过滤：跳过 99.9% 无关日志行，避免多余正则开销。
			if bytes.Contains(line, markerApplyAuth) || bytes.Contains(line, markerOAuthSuccess) {
				if win, ok := parseAuthLogLine(string(line), baseYear, modTime, loc); ok {
					windows = append(windows, win)
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return sortAndCompactWindows(windows), nil
}

func inferYearFromFilenameOrModTime(baseName string, modTime time.Time, loc *time.Location) int {
	if m := reFilenameDate.FindStringSubmatch(baseName); len(m) >= 2 {
		if y, err := strconv.Atoi(m[1]); err == nil && y >= 2020 && y <= 2100 {
			return y
		}
	}
	if !modTime.IsZero() {
		return modTime.In(loc).Year()
	}
	return time.Now().In(loc).Year()
}

func parseAuthLogLine(line string, baseYear int, modTime time.Time, loc *time.Location) (AccountWindow, bool) {
	var email string
	if m := reApplyAuth.FindStringSubmatch(line); len(m) >= 2 {
		email = NormalizeEmail(m[1])
	} else if m := reOAuthSuccess.FindStringSubmatch(line); len(m) >= 2 {
		email = NormalizeEmail(m[1])
	}
	if !looksLikeEmail(email) {
		return AccountWindow{}, false
	}

	gm := reGlogPrefix.FindStringSubmatch(line)
	if len(gm) < 6 {
		if !modTime.IsZero() {
			return AccountWindow{At: modTime.UTC(), Email: email}, true
		}
		return AccountWindow{}, false
	}

	month, _ := strconv.Atoi(gm[1])
	day, _ := strconv.Atoi(gm[2])
	hour, _ := strconv.Atoi(gm[3])
	minute, _ := strconv.Atoi(gm[4])
	second, _ := strconv.Atoi(gm[5])
	nsec := 0
	if len(gm) >= 7 && gm[6] != "" {
		frac := gm[6]
		if len(frac) > 9 {
			frac = frac[:9]
		}
		for len(frac) < 9 {
			frac += "0"
		}
		nsec, _ = strconv.Atoi(frac)
	}

	year := baseYear
	ts := time.Date(year, time.Month(month), day, hour, minute, second, nsec, loc)
	// 处理跨年日志（例如 12 月 31 日的日志在次年 1 月 1 日写入结束）。
	if !modTime.IsZero() && ts.Sub(modTime) > 48*time.Hour {
		ts = time.Date(year-1, time.Month(month), day, hour, minute, second, nsec, loc)
	}
	return AccountWindow{
		At:    ts.UTC(),
		Email: email,
	}, true
}

func looksLikeEmail(s string) bool {
	if len(s) < 5 || len(s) > 254 {
		return false
	}
	at := strings.IndexByte(s, '@')
	if at <= 0 || at >= len(s)-3 {
		return false
	}
	domain := s[at+1:]
	return strings.Contains(domain, ".") && !strings.ContainsAny(s, " \t\r\n<>\"'\\")
}

func sortAndCompactWindows(in []AccountWindow) []AccountWindow {
	if len(in) == 0 {
		return nil
	}
	cp := make([]AccountWindow, len(in))
	copy(cp, in)
	sort.Slice(cp, func(i, j int) bool {
		if !cp[i].At.Equal(cp[j].At) {
			return cp[i].At.Before(cp[j].At)
		}
		return cp[i].Email < cp[j].Email
	})
	out := make([]AccountWindow, 0, len(cp))
	for _, w := range cp {
		if len(out) > 0 {
			prev := out[len(out)-1]
			// 同一时刻（2 秒内）由 applyAuthResult 与 OAuth 成功日志重复产生的相同邮箱去重。
			if prev.Email == w.Email && w.At.Sub(prev.At) <= 2*time.Second {
				continue
			}
		}
		out = append(out, w)
	}
	return out
}

func findLatestAccountAtOrBefore(timeline []AccountWindow, target time.Time) string {
	w, ok := findLatestWindowAtOrBefore(timeline, target)
	if !ok {
		return ""
	}
	return w.Email
}

func findLatestWindowAtOrBefore(timeline []AccountWindow, target time.Time) (AccountWindow, bool) {
	if len(timeline) == 0 {
		return AccountWindow{}, false
	}
	// 二分查找第一个 At > target 的下标，其前一个即 At <= target 的最近一条。
	idx := sort.Search(len(timeline), func(i int) bool {
		return timeline[i].At.After(target)
	})
	if idx == 0 {
		return AccountWindow{}, false
	}
	return timeline[idx-1], true
}
