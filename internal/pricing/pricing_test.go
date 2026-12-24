package pricing

import (
	"math"
	"testing"
)

func TestCatalogResolveAndCost(t *testing.T) {
	cat := NewCatalog(DefaultPrices())

	cases := []struct {
		model        string
		wantPool     string
		wantIn       float64
		wantCache    float64
		wantOut      float64
		unconfigured bool
	}{
		{"gemini-4-carbon-high", PoolGemini, 4.00, 0.20, 20.00, false},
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

	// 验证计费公式：(1M * 4.0 + 2M * 0.20 + 0.5M * 20.0) / 1M = 4 + 0.4 + 10 = 14.4
	rp := cat.Resolve("gemini-4-carbon-high")
	cost := CalcCostUSD(1_000_000, 2_000_000, 500_000, rp)
	if math.Abs(cost-14.4) > 1e-9 {
		t.Fatalf("got cost=%v, want 14.4", cost)
	}
}
