package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DefaultOfficialQuotaTimeout 为执行只读命令 `agy usage --json` 的默认超时。
// 实测 Windows 下由 Go 后台进程拉起 `agy.exe` 冷启动可达 ~36s，设为 60s 以避免误杀。
const DefaultOfficialQuotaTimeout = 60 * time.Second

// ErrAgyNotFound 表示在 PATH 与常见安装目录中均未找到 agy CLI 可执行文件。
var ErrAgyNotFound = errors.New("未找到 agy CLI 可执行文件")

// OfficialQuotaRecord 表示通过只读命令 `agy usage --json` 采集到的单条白名单官方配额快照。
type OfficialQuotaRecord struct {
	BucketID          string  `json:"bucket_id"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time,omitempty"`
	ObservedAt        string  `json:"observed_at"`
}

// OfficialQuotaRunner 定义执行 `agy usage --json` 的函数签名（便于测试注入）。
type OfficialQuotaRunner func(ctx context.Context) ([]byte, error)

func joinOSPath(goos string, elems ...string) string {
	if goos == "windows" {
		parts := make([]string, 0, len(elems))
		for _, el := range elems {
			s := strings.TrimSpace(el)
			if s == "" {
				continue
			}
			s = strings.ReplaceAll(s, "/", `\`)
			if len(parts) > 0 {
				s = strings.TrimLeft(s, `\`)
			}
			s = strings.TrimRight(s, `\`)
			if s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, `\`)
	}
	return filepath.Join(elems...)
}

func cleanOSPath(goos, p string) string {
	if goos == "windows" {
		s := strings.ReplaceAll(strings.TrimSpace(p), "/", `\`)
		if strings.HasPrefix(s, `\\`) {
			rest := s[2:]
			for strings.Contains(rest, `\\`) {
				rest = strings.ReplaceAll(rest, `\\`, `\`)
			}
			return `\\` + strings.TrimRight(rest, `\`)
		}
		for strings.Contains(s, `\\`) {
			s = strings.ReplaceAll(s, `\\`, `\`)
		}
		return strings.TrimRight(s, `\`)
	}
	return filepath.Clean(p)
}

// AgyFallbackCandidates 返回不同操作系统下 agy CLI 的常见安装路径（用于开机自启等缺少用户 PATH 的场景兜底）。
func AgyFallbackCandidates(goos, homeDir string, getenv func(string) string) []string {
	if getenv == nil {
		getenv = os.Getenv
	}
	var cands []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" {
			cands = append(cands, p)
		}
	}

	if goos == "windows" {
		if localAppData := strings.TrimSpace(getenv("LOCALAPPDATA")); localAppData != "" {
			add(joinOSPath(goos, localAppData, "agy", "bin", "agy.exe"))
		}
		if homeDir != "" {
			add(joinOSPath(goos, homeDir, "AppData", "Local", "agy", "bin", "agy.exe"))
			add(joinOSPath(goos, homeDir, ".local", "bin", "agy.exe"))
		}
		if userProfile := strings.TrimSpace(getenv("USERPROFILE")); userProfile != "" && !strings.EqualFold(userProfile, homeDir) {
			add(joinOSPath(goos, userProfile, "AppData", "Local", "agy", "bin", "agy.exe"))
		}
	} else {
		if homeDir != "" {
			add(joinOSPath(goos, homeDir, ".local", "bin", "agy"))
		}
		add("/usr/local/bin/agy")
		add("/opt/homebrew/bin/agy")
		add("/usr/bin/agy")
	}

	// 去重
	out := make([]string, 0, len(cands))
	seen := make(map[string]struct{}, len(cands))
	for _, p := range cands {
		cleaned := cleanOSPath(goos, p)
		key := cleaned
		if goos == "windows" {
			key = strings.ToLower(key)
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

// ResolveAgyBinaryPath 优先从 PATH 查找 agy，未命中时回退至跨平台常见安装目录。
func ResolveAgyBinaryPath() string {
	if p, err := exec.LookPath("agy"); err == nil && strings.TrimSpace(p) != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, cand := range AgyFallbackCandidates(runtime.GOOS, home, os.Getenv) {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}

// DefaultOfficialQuotaRunner 以纯只读、隐藏窗口方式执行 `agy usage --json`。
func DefaultOfficialQuotaRunner(ctx context.Context) ([]byte, error) {
	binPath := ResolveAgyBinaryPath()
	if binPath == "" {
		return nil, ErrAgyNotFound
	}
	cmd := exec.CommandContext(ctx, binPath, "usage", "--json")
	configureHiddenProcess(cmd)
	cmd.Env = append(os.Environ(), "AGY_CLI_DISABLE_AUTO_UPDATE=1")
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("执行 agy usage --json 超时: %w", ctx.Err())
		}
		return nil, err
	}
	return out, nil
}

// IsAllowedOfficialBucket 判断 bucket_id 是否在严格白名单内。
func IsAllowedOfficialBucket(bucketID string) bool {
	switch strings.TrimSpace(bucketID) {
	case "gemini-weekly", "gemini-5h", "3p-weekly", "3p-5h":
		return true
	default:
		return false
	}
}

type agyUsageOutput struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string   `json:"id"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// ParseOfficialQuotaJSON 解析 `agy usage --json` 的标准输出，严格仅提取白名单桶数值字段。
func ParseOfficialQuotaJSON(raw []byte, observedAt time.Time) []OfficialQuotaRecord {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	var parsed agyUsageOutput
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(parsed.Status), "SUCCESS") {
		return nil
	}
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	} else {
		observedAt = observedAt.UTC()
	}
	obsStr := observedAt.Format(time.RFC3339)

	out := make([]OfficialQuotaRecord, 0, 4)
	seen := make(map[string]struct{}, 4)
	for _, g := range parsed.Command.Data.Groups {
		for _, b := range g.Buckets {
			id := strings.TrimSpace(b.ID)
			if !IsAllowedOfficialBucket(id) {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			if b.RemainingFraction == nil {
				continue
			}
			rf := *b.RemainingFraction
			if math.IsNaN(rf) || math.IsInf(rf, 0) || rf < 0 || rf > 1 {
				continue
			}
			resetStr := ""
			if rawReset := strings.TrimSpace(b.ResetTime); rawReset != "" {
				if t, err := time.Parse(time.RFC3339Nano, rawReset); err == nil {
					resetStr = t.UTC().Format(time.RFC3339)
				} else if t, err := time.Parse(time.RFC3339, rawReset); err == nil {
					resetStr = t.UTC().Format(time.RFC3339)
				} else {
					continue
				}
			}
			seen[id] = struct{}{}
			out = append(out, OfficialQuotaRecord{
				BucketID:          id,
				RemainingFraction: rf,
				ResetTime:         resetStr,
				ObservedAt:        obsStr,
			})
		}
	}
	return out
}

// CollectOfficialQuotasWithError 以受控超时执行只读命令并解析结果，返回详细错误便于记录精简诊断日志。
func CollectOfficialQuotasWithError(parentCtx context.Context, runner OfficialQuotaRunner, nowUTC time.Time) ([]OfficialQuotaRecord, error) {
	if runner == nil {
		runner = DefaultOfficialQuotaRunner
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, DefaultOfficialQuotaTimeout)
	defer cancel()

	raw, err := runner(ctx)
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, errors.New("agy usage --json 返回空输出")
	}
	records := ParseOfficialQuotaJSON(raw, nowUTC)
	if len(records) == 0 {
		return nil, errors.New("agy usage --json 未包含有效的白名单配额桶")
	}
	return records, nil
}

// CollectOfficialQuotas 执行只读官方配额采集；失败时静默返回 nil，绝不阻塞或影响主流程。
func CollectOfficialQuotas(runner OfficialQuotaRunner, nowUTC time.Time) []OfficialQuotaRecord {
	records, err := CollectOfficialQuotasWithError(context.Background(), runner, nowUTC)
	if err != nil {
		return nil
	}
	return records
}
