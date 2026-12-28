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
		{"gemini-pro-orchestrator-neon", PoolGemini, 3.00, 0.15, 15.00, false},
		{"gemini-pro-orchestrator-neon-high", PoolGemini, 3.00, 0.15, 15.00, false},
		{"gemini-flash-worker-agy", PoolGemini, 1.50, 0.075, 7.50, false},
		{"gemini-flash-worker-agy-preview", PoolGemini, 1.50, 0.075, 7.50, false},
		{"gemini-pro-orchestrator", PoolGemini, 12.00, 0.60, 60.00, false},
		{"gemini-pro-orchestrator-high", PoolGemini, 12.00, 0.60, 60.00, false},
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

func TestOrchestratorPricingPriorityAndCost(t *testing.T) {
	defaults := DefaultPrices()
	cat := NewCatalog(defaults)

	// 核验 3 条默认规则备注与存在性。
	wantNotes := map[string]string{
		"gemini-pro-orchestrator-neon": "Orchestrator (Neon) 规划端（底层同 gemini-4-neon）",
		"gemini-flash-worker-agy":      "Orchestrator 执行端 Worker（M669，底层同 gemini-4-hydrogen / gemini-helium）",
		"gemini-pro-orchestrator":      "Orchestrator (Carbon) 规划端，按 Antigravity 3× 权重计价（底层同 gemini-4-carbon）",
	}
	foundNotes := make(map[string]string, len(wantNotes))
	for _, p := range defaults {
		if _, ok := wantNotes[p.ModelPattern]; ok {
			foundNotes[p.ModelPattern] = p.Note
		}
	}
	for pattern, wantNote := range wantNotes {
		gotNote, ok := foundNotes[pattern]
		if !ok {
			t.Fatalf("%s missing from DefaultPrices", pattern)
		}
		if gotNote != wantNote {
			t.Fatalf("%s note mismatch: got %q, want %q", pattern, gotNote, wantNote)
		}
	}

	// 核验 3 个模型的精确与前缀匹配、命中的 ModelPattern 以及计费公式。
	cases := []struct {
		model       string
		wantPattern string
		wantIn      float64
		wantCache   float64
		wantOut     float64
		wantCost    float64 // 按 1M input + 2M cacheRead + 0.5M output 计算
	}{
		{"gemini-pro-orchestrator-neon", "gemini-pro-orchestrator-neon", 3.00, 0.15, 15.00, 10.8},
		{"gemini-pro-orchestrator-neon-high", "gemini-pro-orchestrator-neon", 3.00, 0.15, 15.00, 10.8},
		{"gemini-flash-worker-agy", "gemini-flash-worker-agy", 1.50, 0.075, 7.50, 5.4},
		{"gemini-flash-worker-agy-v2", "gemini-flash-worker-agy", 1.50, 0.075, 7.50, 5.4},
		{"gemini-pro-orchestrator", "gemini-pro-orchestrator", 12.00, 0.60, 60.00, 43.2},
		{"gemini-pro-orchestrator-high", "gemini-pro-orchestrator", 12.00, 0.60, 60.00, 43.2},
	}

	// 额外构造“短前缀在前、长前缀在后”的逆序目录，验证最长前缀优先与数组顺序无关。
	reversed := NewCatalog([]ModelPrice{
		{ModelPattern: "gemini-pro-orchestrator", Pool: PoolGemini, InputPrice: 12.00, CacheReadPrice: 0.60, OutputPrice: 60.00},
		{ModelPattern: "gemini-flash-worker-agy", Pool: PoolGemini, InputPrice: 1.50, CacheReadPrice: 0.075, OutputPrice: 7.50},
		{ModelPattern: "gemini-pro-orchestrator-neon", Pool: PoolGemini, InputPrice: 3.00, CacheReadPrice: 0.15, OutputPrice: 15.00},
	})

	for _, c := range []*Catalog{cat, reversed} {
		for _, tc := range cases {
			rp := c.Resolve(tc.model)
			if rp.Unconfigured || rp.Pool != PoolGemini || rp.ModelPattern != tc.wantPattern {
				t.Fatalf("model=%s got pattern=%q pool=%s unconfigured=%v, want pattern=%q pool=%s unconfigured=false",
					tc.model, rp.ModelPattern, rp.Pool, rp.Unconfigured, tc.wantPattern, PoolGemini)
			}
			if rp.InputPrice != tc.wantIn || rp.CacheReadPrice != tc.wantCache || rp.OutputPrice != tc.wantOut {
				t.Fatalf("model=%s got prices=(%v,%v,%v), want (%v,%v,%v)",
					tc.model, rp.InputPrice, rp.CacheReadPrice, rp.OutputPrice, tc.wantIn, tc.wantCache, tc.wantOut)
			}
			cost := CalcCostUSD(1_000_000, 2_000_000, 500_000, rp)
			if math.Abs(cost-tc.wantCost) > 1e-9 {
				t.Fatalf("model=%s got cost=%v, want %v", tc.model, cost, tc.wantCost)
			}
		}
	}
}
