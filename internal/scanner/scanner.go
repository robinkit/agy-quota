package scanner

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/agy-quota/agy-quota/internal/pricing"
)

// UsageRecord 仅保留脱敏后的 Token 计费元数据，绝不包含对话正文、思维链、工具参数或文件路径。
type UsageRecord struct {
	SessionHash     string `json:"session_hash"`
	StepIndex       int    `json:"step_index"`
	CreatedAt       string `json:"created_at"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	// AccountEmail 仅用于采集器本机账号过滤归属，标记 json:"-" 绝不序列化上传至服务端。
	AccountEmail string `json:"-"`
}

// RateLimitRecord 仅保留脱敏后的限流事件元数据，绝不包含原始错误正文。
type RateLimitRecord struct {
	SessionHash   string `json:"session_hash"`
	StepIndex     int    `json:"step_index"`
	CreatedAt     string `json:"created_at"`
	Pool          string `json:"pool"`
	ErrorCategory string `json:"error_category"`
	// AccountEmail 仅用于采集器本机账号过滤归属，标记 json:"-" 绝不序列化上传至服务端。
	AccountEmail string `json:"-"`
}

// SourceRoot 描述一个待扫描目录及其来源类型。
type SourceRoot struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Path  string `json:"path"`
}

// SourceStatus 用于本机页面展示各目录的发现状态。
type SourceStatus struct {
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	Path       string `json:"path"`
	Exists     bool   `json:"exists"`
	FileCount  int    `json:"file_count"`
}

// DiscoveredFile 表示扫描到的一个 transcript.jsonl 文件。
type DiscoveredFile struct {
	SourceKind string
	Path       string
	Size       int64
	ModTime    time.Time
}

// ScanResult 表示对单个 transcript.jsonl 执行增量读取的结果。
type ScanResult struct {
	NewOffset      int64
	Truncated      bool
	LastModel      string
	UsageRecords   []UsageRecord
	RateLimits     []RateLimitRecord
	LinesProcessed int
}

// rawLine 仅用于反序列化单行 JSONL；其中 Error/ErrorCode/Content 仅在函数内部用于限流关键词分类后立刻丢弃。
type rawLine struct {
	Type            string `json:"type"`
	StepIndex       int    `json:"step_index"`
	CreatedAt       string `json:"created_at"`
	ConversationID  string `json:"conversation_id"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	ErrorCode       any    `json:"error_code"`
	Error           any    `json:"error"`
	Content         string `json:"content"`
}

// DefaultSourceRoots 返回跨平台默认 AGY / Orca 日志根目录。
func DefaultSourceRoots() []SourceRoot {
	home, _ := os.UserHomeDir()
	var roots []SourceRoot
	if home != "" {
		roots = append(roots,
			SourceRoot{
				Kind:  "agy_desktop",
				Label: "Antigravity 桌面端",
				Path:  filepath.Join(home, ".gemini", "antigravity", "brain"),
			},
			SourceRoot{
				Kind:  "agy_cli",
				Label: "Antigravity CLI",
				Path:  filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
			},
		)
	}

	var orcaPath string
	switch runtime.GOOS {
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" && home != "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		if appData != "" {
			orcaPath = filepath.Join(appData, "orca", "agy-sessions")
		}
	case "darwin":
		if home != "" {
			orcaPath = filepath.Join(home, "Library", "Application Support", "orca", "agy-sessions")
		}
	default:
		xdgConfig := os.Getenv("XDG_CONFIG_HOME")
		if xdgConfig == "" && home != "" {
			xdgConfig = filepath.Join(home, ".config")
		}
		if xdgConfig != "" {
			orcaPath = filepath.Join(xdgConfig, "orca", "agy-sessions")
		}
	}
	if orcaPath != "" {
		roots = append(roots, SourceRoot{
			Kind:  "orca_sessions",
			Label: "Orca 托管会话",
			Path:  orcaPath,
		})
	}
	return roots
}

// DiscoverTranscripts 扫描默认目录与自定义扩展目录，返回发现的所有 transcript.jsonl 与目录状态。
func DiscoverTranscripts(defaultRoots []SourceRoot, extraDirs []string) ([]DiscoveredFile, []SourceStatus) {
	allRoots := make([]SourceRoot, 0, len(defaultRoots)+len(extraDirs))
	allRoots = append(allRoots, defaultRoots...)
	for _, dir := range extraDirs {
		d := expandHome(strings.TrimSpace(dir))
		if d == "" {
			continue
		}
		allRoots = append(allRoots, SourceRoot{
			Kind:  "extra_dir",
			Label: "自定义目录",
			Path:  d,
		})
	}

	seenFiles := make(map[string]struct{})
	files := make([]DiscoveredFile, 0)
	statuses := make([]SourceStatus, 0, len(allRoots))

	for _, root := range allRoots {
		st := SourceStatus{
			Kind:  root.Kind,
			Label: root.Label,
			Path:  root.Path,
		}
		info, err := os.Stat(root.Path)
		if err != nil {
			statuses = append(statuses, st)
			continue
		}
		st.Exists = true

		// 若用户直接配置了 transcript.jsonl 文件路径，同样支持。
		if !info.IsDir() {
			if strings.EqualFold(filepath.Base(root.Path), "transcript.jsonl") {
				clean := filepath.Clean(root.Path)
				if _, ok := seenFiles[clean]; !ok {
					seenFiles[clean] = struct{}{}
					files = append(files, DiscoveredFile{
						SourceKind: root.Kind,
						Path:       clean,
						Size:       info.Size(),
						ModTime:    info.ModTime(),
					})
					st.FileCount = 1
				}
			}
			statuses = append(statuses, st)
			continue
		}

		found := scanRootForTranscripts(root)
		for _, f := range found {
			clean := filepath.Clean(f.Path)
			if _, ok := seenFiles[clean]; ok {
				continue
			}
			seenFiles[clean] = struct{}{}
			f.Path = clean
			files = append(files, f)
			st.FileCount++
		}
		statuses = append(statuses, st)
	}

	return files, statuses
}

func scanRootForTranscripts(root SourceRoot) []DiscoveredFile {
	var found []DiscoveredFile
	switch root.Kind {
	case "agy_desktop", "agy_cli":
		// 优先按标准结构 <brain>/<conv_id>/.system_generated/logs/transcript.jsonl 快速探测。
		entries, err := os.ReadDir(root.Path)
		if err != nil {
			return nil
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			candidate := filepath.Join(root.Path, e.Name(), ".system_generated", "logs", "transcript.jsonl")
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				found = append(found, DiscoveredFile{
					SourceKind: root.Kind,
					Path:       candidate,
					Size:       info.Size(),
					ModTime:    info.ModTime(),
				})
			}
		}
	case "orca_sessions":
		// 标准结构：<orca>/agy-sessions/<session>/brain/<conv_id>/.system_generated/logs/transcript.jsonl
		sessions, err := os.ReadDir(root.Path)
		if err != nil {
			return nil
		}
		for _, s := range sessions {
			if !s.IsDir() {
				continue
			}
			brainDir := filepath.Join(root.Path, s.Name(), "brain")
			convs, err := os.ReadDir(brainDir)
			if err != nil {
				continue
			}
			for _, c := range convs {
				if !c.IsDir() {
					continue
				}
				candidate := filepath.Join(brainDir, c.Name(), ".system_generated", "logs", "transcript.jsonl")
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
					found = append(found, DiscoveredFile{
						SourceKind: root.Kind,
						Path:       candidate,
						Size:       info.Size(),
						ModTime:    info.ModTime(),
					})
				}
			}
		}
	default:
		// 自定义目录递归查找（限制深度与跳过明显无关的大目录）。
		_ = filepath.WalkDir(root.Path, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" || name == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.EqualFold(d.Name(), "transcript.jsonl") {
				if info, err := d.Info(); err == nil {
					found = append(found, DiscoveredFile{
						SourceKind: root.Kind,
						Path:       path,
						Size:       info.Size(),
						ModTime:    info.ModTime(),
					})
				}
			}
			return nil
		})
	}
	return found
}

// HashSessionID 对 conversation_id 做本机 SHA-256 并截断为 16 位小写十六进制字符串，避免上传原 ID。
func HashSessionID(conversationID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(conversationID)))
	return hex.EncodeToString(sum[:])[:16]
}

// ExtractConversationID 从文件路径中提取会话 ID（优先取 .system_generated 的上一级目录名）。
func ExtractConversationID(filePath string) string {
	clean := filepath.Clean(filePath)
	parts := strings.Split(clean, string(os.PathSeparator))
	for i := len(parts) - 1; i >= 1; i-- {
		if parts[i] == ".system_generated" && parts[i-1] != "" {
			return parts[i-1]
		}
	}
	return filepath.Base(filepath.Dir(clean))
}

// ScanFileIncremental 按字节偏移量只读增量扫描单个 transcript.jsonl 文件。
// 当检测到文件体积小于上次偏移（文件被截断或轮转）时，自动归零重扫。
// 仅在读到完整换行符时推进偏移，避免读取到写入一半的尾部残行。
func ScanFileIncremental(filePath string, startOffset int64, lastModelHint string) (ScanResult, error) {
	res := ScanResult{
		NewOffset: startOffset,
		LastModel: lastModelHint,
	}

	f, err := os.Open(filePath)
	if err != nil {
		return res, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return res, err
	}
	size := info.Size()
	if startOffset < 0 || size < startOffset {
		startOffset = 0
		res.NewOffset = 0
		res.Truncated = true
	}
	if size == startOffset {
		return res, nil
	}

	if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
		return res, err
	}

	defaultConvID := ExtractConversationID(filePath)
	defaultSessionHash := HashSessionID(defaultConvID)

	reader := bufio.NewReaderSize(f, 64*1024)
	offset := startOffset
	lastModel := lastModelHint

	for {
		lineBytes, err := reader.ReadBytes('\n')
		if len(lineBytes) > 0 {
			// 若未以换行符结束且已达 EOF，先不推进偏移，等待下次写入完整行。
			hasNewline := lineBytes[len(lineBytes)-1] == '\n'
			if !hasNewline && err == io.EOF {
				// 兜底：若文件最后一行长期无换行符但本身是合法完整 JSON，则仍可解析并推进偏移。
				trimmed := strings.TrimSpace(string(lineBytes))
				if trimmed == "" || !json.Valid([]byte(trimmed)) {
					break
				}
			}

			offset += int64(len(lineBytes))
			res.LinesProcessed++

			trimmed := strings.TrimSpace(string(lineBytes))
			if trimmed != "" {
				var raw rawLine
				if jsonErr := json.Unmarshal([]byte(trimmed), &raw); jsonErr == nil {
					sessionHash := defaultSessionHash
					if strings.TrimSpace(raw.ConversationID) != "" {
						sessionHash = HashSessionID(raw.ConversationID)
					}
					ts := normalizeTimestamp(raw.CreatedAt, info.ModTime())

					switch raw.Type {
					case "PLANNER_RESPONSE":
						model := strings.TrimSpace(raw.Model)
						if model != "" {
							lastModel = model
						}
						if model != "" && (raw.InputTokens > 0 || raw.CacheReadTokens > 0 || raw.OutputTokens > 0) {
							res.UsageRecords = append(res.UsageRecords, UsageRecord{
								SessionHash:     sessionHash,
								StepIndex:       raw.StepIndex,
								CreatedAt:       ts,
								Model:           model,
								InputTokens:     maxZero(raw.InputTokens),
								CacheReadTokens: maxZero(raw.CacheReadTokens),
								OutputTokens:    maxZero(raw.OutputTokens),
							})
						}
					default:
						// 检测 ERROR_MESSAGE 或携带 error / error_code 字段的限流记录。
						if raw.Type == "ERROR_MESSAGE" || raw.Error != nil || raw.ErrorCode != nil {
							if cat, hintPool, matched := classifyRateLimit(raw.ErrorCode, raw.Error, raw.Content); matched {
								pool := hintPool
								if pool == pricing.PoolUnknown && lastModel != "" {
									pool = pricing.InferPool(lastModel)
								}
								if pool == "" {
									pool = pricing.PoolUnknown
								}
								res.RateLimits = append(res.RateLimits, RateLimitRecord{
									SessionHash:   sessionHash,
									StepIndex:     raw.StepIndex,
									CreatedAt:     ts,
									Pool:          pool,
									ErrorCategory: cat,
								})
							}
						}
					}
				}
			}
		}

		if err != nil {
			if err == io.EOF {
				break
			}
			return res, err
		}
	}

	res.NewOffset = offset
	res.LastModel = lastModel
	return res, nil
}

// classifyRateLimit 仅在内存中将错误信息分类为固定脱敏标签，绝不返回或保留原始错误正文。
func classifyRateLimit(errorCode any, errField any, content string) (category string, inferredPool string, matched bool) {
	var parts []string
	if errorCode != nil {
		parts = append(parts, fmt.Sprint(errorCode))
	}
	if errField != nil {
		parts = append(parts, fmt.Sprint(errField))
	}
	if content != "" {
		// 仅检查前 2048 字节即可完成关键词分类，避免大文本扫描开销。
		if len(content) > 2048 {
			content = content[:2048]
		}
		parts = append(parts, content)
	}
	haystack := strings.ToLower(strings.Join(parts, " "))
	if haystack == "" {
		return "", pricing.PoolUnknown, false
	}

	switch {
	case strings.Contains(haystack, "resource_exhausted"):
		category = "resource_exhausted"
		matched = true
	case strings.Contains(haystack, "429"):
		category = "http_429"
		matched = true
	case strings.Contains(haystack, "limit exceeded"):
		category = "limit_exceeded"
		matched = true
	case strings.Contains(haystack, "rate limit") || strings.Contains(haystack, "rate_limit"):
		category = "rate_limit"
		matched = true
	case strings.Contains(haystack, "quota"):
		category = "quota_exceeded"
		matched = true
	default:
		return "", pricing.PoolUnknown, false
	}

	inferredPool = pricing.InferPool(haystack)
	return category, inferredPool, true
}

func normalizeTimestamp(raw string, fallback time.Time) string {
	s := strings.TrimSpace(raw)
	if s != "" {
		layouts := []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05",
		}
		for _, layout := range layouts {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC().Format(time.RFC3339)
			}
		}
	}
	if !fallback.IsZero() {
		return fallback.UTC().Format(time.RFC3339)
	}
	return time.Now().UTC().Format(time.RFC3339)
}

func maxZero(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
