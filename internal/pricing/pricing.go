package pricing

import (
	"math"
	"sort"
	"strings"
)

// 配额池标识符常量。
const (
	PoolAll       = "all"
	PoolGemini    = "gemini"
	PoolClaudeGPT = "claude_gpt"
	PoolUnknown   = "unknown"
)

// ModelPrice 描述模型单价配置（单位：USD / 1M tokens）。
type ModelPrice struct {
	ID             int64   `json:"id"`
	ModelPattern   string  `json:"model_pattern"`
	Pool           string  `json:"pool"`
	InputPrice     float64 `json:"input_price"`
	CacheReadPrice float64 `json:"cache_read_price"`
	OutputPrice    float64 `json:"output_price"`
	Note           string  `json:"note"`
	UpdatedAt      string  `json:"updated_at"`
}

// ResolvedPrice 表示匹配某一模型后的最终计费参数。
type ResolvedPrice struct {
	ModelPattern   string  `json:"model_pattern"`
	Pool           string  `json:"pool"`
	InputPrice     float64 `json:"input_price"`
	CacheReadPrice float64 `json:"cache_read_price"`
	OutputPrice    float64 `json:"output_price"`
	Unconfigured   bool    `json:"unconfigured"`
}

// DefaultPrices 返回内置的社区共识默认等值单价表（MIT 独立实现，单位：USD / 1M tokens）。
func DefaultPrices() []ModelPrice {
	return []ModelPrice{
		{
			ModelPattern:   "gemini-4-carbon",
			Pool:           PoolGemini,
			InputPrice:     12.00,
			CacheReadPrice: 0.60,
			OutputPrice:    60.00,
			Note:           "Gemini 旗舰高档，按 Antigravity 3× 权重计价（前缀匹配 -high/-medium/-low）",
		},
		{
			ModelPattern:   "gemini-4-neon",
			Pool:           PoolGemini,
			InputPrice:     3.00,
			CacheReadPrice: 0.15,
			OutputPrice:    15.00,
			Note:           "Gemini 主力均衡档",
		},
		{
			ModelPattern:   "gemini-4-hydrogen",
			Pool:           PoolGemini,
			InputPrice:     1.50,
			CacheReadPrice: 0.075,
			OutputPrice:    7.50,
			Note:           "Gemini 轻量档（Hydrogen）",
		},
		{
			ModelPattern:   "gemini-4-helium",
			Pool:           PoolGemini,
			InputPrice:     1.50,
			CacheReadPrice: 0.075,
			OutputPrice:    7.50,
			Note:           "Gemini 轻量档（4-Helium）",
		},
		{
			ModelPattern:   "gemini-helium",
			Pool:           PoolGemini,
			InputPrice:     1.50,
			CacheReadPrice: 0.075,
			OutputPrice:    7.50,
			Note:           "Gemini 轻量档（Helium）",
		},
		{
			ModelPattern:   "gemini-4-helix",
			Pool:           PoolGemini,
			InputPrice:     0.30,
			CacheReadPrice: 0.03,
			OutputPrice:    1.50,
			Note:           "Gemini 极速低价档（Helix）",
		},
		{
			ModelPattern:   "gemini-3.5-flash-lite",
			Pool:           PoolGemini,
			InputPrice:     0.25,
			CacheReadPrice: 0.025,
			OutputPrice:    1.50,
			Note:           "Gemini 极速轻量档（3.5 Flash Lite）",
		},
		{
			ModelPattern:   "gemini-pro-orchestrator-neon",
			Pool:           PoolGemini,
			InputPrice:     3.00,
			CacheReadPrice: 0.15,
			OutputPrice:    15.00,
			Note:           "Orchestrator (Neon) 规划端（底层同 gemini-4-neon）",
		},
		{
			ModelPattern:   "gemini-flash-worker-agy",
			Pool:           PoolGemini,
			InputPrice:     1.50,
			CacheReadPrice: 0.075,
			OutputPrice:    7.50,
			Note:           "Orchestrator 执行端 Worker（M669，底层同 gemini-4-hydrogen / gemini-helium）",
		},
		{
			ModelPattern:   "gemini-pro-orchestrator",
			Pool:           PoolGemini,
			InputPrice:     12.00,
			CacheReadPrice: 0.60,
			OutputPrice:    60.00,
			Note:           "Orchestrator (Carbon) 规划端，按 Antigravity 3× 权重计价（底层同 gemini-4-carbon）",
		},
		{
			ModelPattern:   "claude-opus-5-5",
			Pool:           PoolClaudeGPT,
			InputPrice:     4.00,
			CacheReadPrice: 0.20,
			OutputPrice:    20.00,
			Note:           "Claude Opus 档",
		},
		{
			ModelPattern:   "claude-sonnet-5-5",
			Pool:           PoolClaudeGPT,
			InputPrice:     2.00,
			CacheReadPrice: 0.10,
			OutputPrice:    10.00,
			Note:           "Claude Sonnet 档",
		},
	}
}

// FallbackPrice 返回未知模型的兜底单价，避免计费中断并提示管理员补充配置。
func FallbackPrice(model string) ResolvedPrice {
	pool := InferPool(model)
	if pool == PoolUnknown {
		pool = PoolGemini
	}
	return ResolvedPrice{
		ModelPattern:   "",
		Pool:           pool,
		InputPrice:     2.00,
		CacheReadPrice: 0.10,
		OutputPrice:    10.00,
		Unconfigured:   true,
	}
}

// Catalog 持有当前生效的单价表，支持精确匹配与最长前缀匹配。
type Catalog struct {
	exact    map[string]ModelPrice
	prefixes []ModelPrice
}

// NewCatalog 根据模型单价列表构建检索目录。
func NewCatalog(prices []ModelPrice) *Catalog {
	c := &Catalog{
		exact:    make(map[string]ModelPrice, len(prices)),
		prefixes: make([]ModelPrice, 0, len(prices)),
	}
	for _, p := range prices {
		key := strings.ToLower(strings.TrimSpace(p.ModelPattern))
		if key == "" {
			continue
		}
		p.ModelPattern = key
		p.Pool = NormalizePool(p.Pool)
		c.exact[key] = p
		c.prefixes = append(c.prefixes, p)
	}
	// 按模式长度从长到短排序，确保最长前缀优先命中。
	sort.Slice(c.prefixes, func(i, j int) bool {
		if len(c.prefixes[i].ModelPattern) != len(c.prefixes[j].ModelPattern) {
			return len(c.prefixes[i].ModelPattern) > len(c.prefixes[j].ModelPattern)
		}
		return c.prefixes[i].ModelPattern < c.prefixes[j].ModelPattern
	})
	return c
}

// Resolve 按“精确匹配 -> 最长前缀匹配 -> 兜底单价”顺序解析模型单价。
func (c *Catalog) Resolve(model string) ResolvedPrice {
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return FallbackPrice("")
	}
	if c != nil {
		if p, ok := c.exact[key]; ok {
			return ResolvedPrice{
				ModelPattern:   p.ModelPattern,
				Pool:           p.Pool,
				InputPrice:     p.InputPrice,
				CacheReadPrice: p.CacheReadPrice,
				OutputPrice:    p.OutputPrice,
				Unconfigured:   false,
			}
		}
		for _, p := range c.prefixes {
			if strings.HasPrefix(key, p.ModelPattern) {
				return ResolvedPrice{
					ModelPattern:   p.ModelPattern,
					Pool:           p.Pool,
					InputPrice:     p.InputPrice,
					CacheReadPrice: p.CacheReadPrice,
					OutputPrice:    p.OutputPrice,
					Unconfigured:   false,
				}
			}
		}
	}
	return FallbackPrice(key)
}

// CalcCostUSD 根据 Token 用量与单价计算等值美元费用。
func CalcCostUSD(inputTokens, cacheReadTokens, outputTokens int64, p ResolvedPrice) float64 {
	if inputTokens < 0 {
		inputTokens = 0
	}
	if cacheReadTokens < 0 {
		cacheReadTokens = 0
	}
	if outputTokens < 0 {
		outputTokens = 0
	}
	cost := (float64(inputTokens)*p.InputPrice +
		float64(cacheReadTokens)*p.CacheReadPrice +
		float64(outputTokens)*p.OutputPrice) / 1_000_000.0
	if math.IsNaN(cost) || math.IsInf(cost, 0) {
		return 0
	}
	return cost
}

// InferPool 根据模型名称或错误关键词推断所属配额池。
func InferPool(hint string) string {
	s := strings.ToLower(strings.TrimSpace(hint))
	if s == "" {
		return PoolUnknown
	}
	claudeGPTKeywords := []string{"claude", "opus", "sonnet", "haiku", "gpt", "openai", "o1-", "o3-", "o4-", "codex"}
	for _, kw := range claudeGPTKeywords {
		if strings.Contains(s, kw) {
			return PoolClaudeGPT
		}
	}
	geminiKeywords := []string{"gemini", "carbon", "neon", "hydrogen", "helium", "helix", "google"}
	for _, kw := range geminiKeywords {
		if strings.Contains(s, kw) {
			return PoolGemini
		}
	}
	return PoolUnknown
}

// NormalizePool 将池子标识归一化为合法值。
func NormalizePool(pool string) string {
	switch strings.ToLower(strings.TrimSpace(pool)) {
	case PoolGemini:
		return PoolGemini
	case PoolClaudeGPT, "claude", "gpt", "claude-gpt":
		return PoolClaudeGPT
	default:
		return PoolGemini
	}
}

// PoolDisplayName 返回配额池的中文显示名称。
func PoolDisplayName(pool string) string {
	switch pool {
	case PoolGemini:
		return "Gemini 池"
	case PoolClaudeGPT:
		return "Claude & GPT 池"
	case PoolAll:
		return "全部池子"
	default:
		return "未识别池子"
	}
}
