package scanner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agy-quota/agy-quota/internal/pricing"
)

func TestScanFileIncrementalPrivacyAndTruncation(t *testing.T) {
	dir := t.TempDir()
	convID := "secret-conv-uuid-1234567890"
	logDir := filepath.Join(dir, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fp := filepath.Join(logDir, "transcript.jsonl")

	// 写入包含敏感隐私正文、思维链、工具参数、普通错误及 429 限流错误的模拟日志。
	secretPrompt := "TOP_SECRET_CUSTOMER_PASSWORD_999"
	secretThinking := "PRIVATE_THOUGHT_CHAIN_XYZ"
	secretErrDetail := "SENSITIVE_INTERNAL_STACKTRACE_ABC"

	lines := []string{
		`{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-20T10:00:00Z","content":"` + secretPrompt + `"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T10:00:05Z","model":"gemini-4-carbon-high","input_tokens":12000,"cache_read_tokens":30000,"output_tokens":800,"thinking":"` + secretThinking + `","content":"` + secretPrompt + `","tool_calls":[{"name":"read_file","args":{"path":"/secret/project"}}]}`,
		`{"step_index":3,"type":"ERROR_MESSAGE","created_at":"2026-12-20T10:00:10Z","error_code":500,"error":"internal failure ` + secretErrDetail + `"}`,
		`{"step_index":4,"type":"ERROR_MESSAGE","created_at":"2026-12-20T10:00:20Z","error_code":429,"error":"RESOURCE_EXHAUSTED ` + secretErrDetail + `","content":"quota exceeded for request"}`,
	}
	if err := os.WriteFile(fp, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res1, err := ScanFileIncremental(fp, 0, "")
	if err != nil {
		t.Fatalf("ScanFileIncremental failed: %v", err)
	}
	if len(res1.UsageRecords) != 1 {
		t.Fatalf("want 1 usage record, got %d", len(res1.UsageRecords))
	}
	if len(res1.RateLimits) != 1 {
		t.Fatalf("want 1 rate limit record, got %d", len(res1.RateLimits))
	}

	// 验证会话 ID 已被本机 SHA-256 截断 16 位 hex 脱敏。
	wantHash := HashSessionID(convID)
	if len(wantHash) != 16 || res1.UsageRecords[0].SessionHash != wantHash {
		t.Fatalf("unexpected session hash: %q (want %q)", res1.UsageRecords[0].SessionHash, wantHash)
	}
	if res1.RateLimits[0].Pool != pricing.PoolGemini {
		t.Fatalf("expected pool inferred from last model to be gemini, got %s", res1.RateLimits[0].Pool)
	}
	if res1.RateLimits[0].ErrorCategory != "resource_exhausted" {
		t.Fatalf("expected resource_exhausted category, got %s", res1.RateLimits[0].ErrorCategory)
	}

	// 严格验证：序列化输出中绝不含任何隐私正文、思维链、原会话 ID、错误堆栈或文件路径。
	bUsage, _ := json.Marshal(res1.UsageRecords)
	bLimits, _ := json.Marshal(res1.RateLimits)
	combined := string(bUsage) + string(bLimits)
	for _, forbidden := range []string{secretPrompt, secretThinking, secretErrDetail, convID, "/secret/project", "read_file"} {
		if strings.Contains(combined, forbidden) {
			t.Fatalf("privacy leak detected! found %q in output: %s", forbidden, combined)
		}
	}

	// 追加一行不完整的残行（无换行符且 JSON 未闭合），不应推进偏移也不应报错。
	f, err := os.OpenFile(fp, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"step_index":5,"type":"PLANNER_RESPONSE","model":"claude-sonnet-5-5`)
	_ = f.Close()

	resPartial, err := ScanFileIncremental(fp, res1.NewOffset, res1.LastModel)
	if err != nil {
		t.Fatal(err)
	}
	if resPartial.NewOffset != res1.NewOffset || len(resPartial.UsageRecords) != 0 {
		t.Fatalf("partial line should not advance offset: old=%d new=%d", res1.NewOffset, resPartial.NewOffset)
	}

	// 补全该行并加换行符，应增量只读出这一条新记录。
	f, err = os.OpenFile(fp, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`-medium","created_at":"2026-12-20T10:01:00Z","input_tokens":500,"cache_read_tokens":1000,"output_tokens":200}` + "\n")
	_ = f.Close()

	res2, err := ScanFileIncremental(fp, res1.NewOffset, res1.LastModel)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.UsageRecords) != 1 || res2.UsageRecords[0].StepIndex != 5 || res2.UsageRecords[0].Model != "claude-sonnet-5-5-medium" {
		t.Fatalf("unexpected incremental record: %+v", res2.UsageRecords)
	}

	// 模拟文件截断/轮转（文件变小），应自动归零偏移重新扫描。
	shortLine := `{"step_index":9,"type":"PLANNER_RESPONSE","created_at":"2026-12-20T11:00:00Z","model":"gemini-4-helix","input_tokens":100,"cache_read_tokens":0,"output_tokens":50}` + "\n"
	if err := os.WriteFile(fp, []byte(shortLine), 0o644); err != nil {
		t.Fatal(err)
	}
	resTrunc, err := ScanFileIncremental(fp, res2.NewOffset, res2.LastModel)
	if err != nil {
		t.Fatal(err)
	}
	if !resTrunc.Truncated || len(resTrunc.UsageRecords) != 1 || resTrunc.UsageRecords[0].StepIndex != 9 {
		t.Fatalf("truncation reset failed: %+v", resTrunc)
	}
}
