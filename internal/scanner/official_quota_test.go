package scanner

import (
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
