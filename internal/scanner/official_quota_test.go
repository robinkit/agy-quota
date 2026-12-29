package scanner

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseOfficialQuotaJSONWhitelistAndValidation(t *testing.T) {
	raw := []byte(`{
		"status": "SUCCESS",
		"command": {
			"name": "usage",
			"data": {
				"groups": [
					{
						"name": "Gemini Models",
						"buckets": [
							{"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.8834972381591797, "reset_time": "2026-12-30T10:51:49Z"},
							{"id": "gemini-5h", "window": "5h", "remaining_fraction": 0.9271538257598877, "reset_time": "2026-12-23T20:51:49Z"}
						]
					},
					{
						"name": "Claude and GPT models",
						"buckets": [
							{"id": "3p-weekly", "window": "weekly", "remaining_fraction": 1},
							{"id": "3p-5h", "window": "5h", "remaining_fraction": 1},
							{"id": "malicious-bucket", "window": "weekly", "remaining_fraction": 0.5}
						]
					}
				]
			}
		}
	}`)
	obs := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
	got := ParseOfficialQuotaJSON(raw, obs)
	if len(got) != 4 {
		t.Fatalf("want 4 whitelisted buckets, got %d: %+v", len(got), got)
	}
	if got[0].BucketID != "gemini-weekly" || got[0].ResetTime != "2026-12-30T10:51:49Z" || got[0].ObservedAt != "2026-12-23T16:00:00Z" {
		t.Fatalf("unexpected first bucket: %+v", got[0])
	}
	if got[2].BucketID != "3p-weekly" || got[2].RemainingFraction != 1 || got[2].ResetTime != "" {
		t.Fatalf("unexpected 3p-weekly bucket: %+v", got[2])
	}

	if bad := ParseOfficialQuotaJSON([]byte(`{"status":"ERROR"}`), obs); len(bad) != 0 {
		t.Fatalf("non-SUCCESS status should return empty, got %+v", bad)
	}
	if bad := ParseOfficialQuotaJSON([]byte(`not json`), obs); len(bad) != 0 {
		t.Fatalf("invalid json should return empty, got %+v", bad)
	}
}

func TestAgyFallbackCandidatesCrossPlatform(t *testing.T) {
	winEnv := func(k string) string {
		switch k {
		case "LOCALAPPDATA":
			return `C:\Users\Tester\AppData\Local`
		case "USERPROFILE":
			return `C:\Users\Tester`
		default:
			return ""
		}
	}
	winCands := AgyFallbackCandidates("windows", `C:\Users\Tester`, winEnv)
	if len(winCands) != 2 {
		t.Fatalf("expected 2 deduplicated windows fallback candidates, got %v", winCands)
	}
	winFirstSlash := strings.ToLower(strings.ReplaceAll(winCands[0], `\`, "/"))
	if !strings.HasSuffix(winFirstSlash, "/appdata/local/agy/bin/agy.exe") {
		t.Fatalf("expected LOCALAPPDATA agy.exe first on windows, got %v", winCands)
	}
	if strings.Contains(winCands[0], "/") {
		t.Fatalf("expected windows fallback candidate to use backslashes consistently, got %v", winCands[0])
	}

	macCands := AgyFallbackCandidates("darwin", "/Users/tester", func(string) string { return "" })
	joined := strings.Join(func() []string {
		out := make([]string, len(macCands))
		for i, c := range macCands {
			out[i] = filepath.ToSlash(c)
		}
		return out
	}(), ",")
	for _, want := range []string{"/Users/tester/.local/bin/agy", "/usr/local/bin/agy", "/opt/homebrew/bin/agy"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %s in darwin/linux candidates, got %v", want, macCands)
		}
	}
}

func TestCollectOfficialQuotasWithErrorReporting(t *testing.T) {
	obs := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

	_, err := CollectOfficialQuotasWithError(context.Background(), func(ctx context.Context) ([]byte, error) {
		return nil, ErrAgyNotFound
	}, obs)
	if !errors.Is(err, ErrAgyNotFound) {
		t.Fatalf("expected ErrAgyNotFound, got %v", err)
	}

	_, err = CollectOfficialQuotasWithError(context.Background(), func(ctx context.Context) ([]byte, error) {
		return []byte("   "), nil
	}, obs)
	if err == nil || !strings.Contains(err.Error(), "空输出") {
		t.Fatalf("expected empty output error, got %v", err)
	}

	_, err = CollectOfficialQuotasWithError(context.Background(), func(ctx context.Context) ([]byte, error) {
		return []byte(`{"status":"SUCCESS","command":{"data":{"groups":[]}}}`), nil
	}, obs)
	if err == nil || !strings.Contains(err.Error(), "白名单") {
		t.Fatalf("expected no valid bucket error, got %v", err)
	}
}
