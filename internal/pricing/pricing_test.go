package pricing

import (
	"math"
	"strings"
	"testing"
)

func TestCatalogResolveAndCost(t *testing.T) {
	defaults := DefaultPrices()
	cat := NewCatalog(defaults)

	cases := []struct {
		model        string
		wantPool     string
		wantIn       float64
		wantCache    float64
		wantOut      float64
		unconfigured bool
	}{
		{"gemini-4-carbon", PoolGemini, 12.00, 0.60, 60.00, false},
		{"gemini-4-carbon-high", PoolGemini, 12.00, 0.60, 60.00, false},
		{"gemini-4-carbon-medium", PoolGemini, 12.00, 0.60, 60.00, false},
		{"gemini-4-carbon-low", PoolGemini, 12.00, 0.60, 60.00, false},
		{"gemini-4-neon-medium", PoolGemini, 3.00, 0.15, 15.00, false},
		{"gemini-4-hydrogen-tiered-high", PoolGemini, 1.50, 0.075, 7.50, false},
		{"gemini-helium-low", PoolGemini, 1.50, 0.075, 7.50, false},
		{"gemini-4-helix", PoolGemini, 0.30, 0.03, 1.50, false},
		{"gemini-3.5-flash-lite", PoolGemini, 0.25, 0.025, 1.50, false},
		{"gemini-3.5-flash-lite-preview", PoolGemini, 0.25, 0.025, 1.50, false},
		{"claude-opus-5-5-medium", PoolClaudeGPT, 4.00, 0.20, 20.00, false},
		{"claude-sonnet-5-5-medium", PoolClaudeGPT, 2.00, 0.10, 10.00, false},
		{"gpt-6-preview", PoolClaudeGPT, 2.00, 0.10, 10.00, true},
		{"unknown-future-model", PoolGemini, 2.00, 0.10, 10.00, true},
	}

	for _, tc := range cases {
		rp := cat.Resolve(tc.model)
		if rp.Pool != tc.wantPool || rp.Unconfigured != tc.unconfigured {
			t.Fatalf("model=%s got pool=%s unconfigured=%v, want pool=%s unconfigured=%v",
				tc.model, rp.Pool, rp.Unconfigured, tc.wantPool, tc.unconfigured)
		}
		if rp.InputPrice != tc.wantIn || rp.CacheReadPrice != tc.wantCache || rp.OutputPrice != tc.wantOut {
			t.Fatalf("model=%s got prices=(%v,%v,%v), want (%v,%v,%v)",
				tc.model, rp.InputPrice, rp.CacheReadPrice, rp.OutputPrice, tc.wantIn, tc.wantCache, tc.wantOut)
		}
	}

	foundCarbonNote := false
	for _, p := range defaults {
		if p.ModelPattern == "gemini-4-carbon" {
			foundCarbonNote = true
			if !strings.Contains(p.Note, "Antigravity 3×") || !strings.Contains(p.Note, "-high/-medium/-low") {
				t.Fatalf("gemini-4-carbon note missing 3x weight / prefix info: %q", p.Note)
			}
		}
	}
	if !foundCarbonNote {
		t.Fatal("gemini-4-carbon missing from DefaultPrices")
	}

	// 验证计费公式：(1M * 12.0 + 2M * 0.60 + 0.5M * 60.0) / 1M = 12 + 1.2 + 30 = 43.2
	rp := cat.Resolve("gemini-4-carbon-high")
	cost := CalcCostUSD(1_000_000, 2_000_000, 500_000, rp)
	if math.Abs(cost-43.2) > 1e-9 {
		t.Fatalf("got cost=%v, want 43.2", cost)
	}
}
