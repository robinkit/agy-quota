package scanner

import (
	"context"
	"encoding/json"
	"math"
	"os/exec"
	"strings"
	"time"
)

// OfficialQuotaRecord 表示通过只读命令 `agy usage --json` 采集到的单条白名单官方配额快照。
type OfficialQuotaRecord struct {
	BucketID          string  `json:"bucket_id"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time,omitempty"`
	ObservedAt        string  `json:"observed_at"`
}

// OfficialQuotaRunner 定义执行 `agy usage --json` 的函数签名（便于测试注入）。
type OfficialQuotaRunner func(ctx context.Context) ([]byte, error)

// DefaultOfficialQuotaRunner 以纯只读、短超时方式执行 `agy usage --json`。
func DefaultOfficialQuotaRunner(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "agy", "usage", "--json")
	return cmd.Output()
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

// CollectOfficialQuotas 以 10 秒超时执行只读命令并解析结果；失败时静默返回 nil，绝不阻塞或影响主流程。
func CollectOfficialQuotas(runner OfficialQuotaRunner, nowUTC time.Time) []OfficialQuotaRecord {
	if runner == nil {
		runner = DefaultOfficialQuotaRunner
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	raw, err := runner(ctx)
	if err != nil || len(raw) == 0 {
		return nil
	}
	return ParseOfficialQuotaJSON(raw, nowUTC)
}
