/**
 * 模型单价与配额池推断（与 agy-quota Go 服务端 internal/pricing 保持一致）。
 */

export const POOL_ALL = 'all';
export const POOL_GEMINI = 'gemini';
export const POOL_CLAUDE_GPT = 'claude_gpt';
export const POOL_UNKNOWN = 'unknown';

export const DEFAULT_PRICES = [
  {
    modelPattern: 'gemini-4-carbon',
    pool: POOL_GEMINI,
    inputPrice: 12.0,
    cacheReadPrice: 0.6,
    outputPrice: 60.0,
    note: 'Gemini 旗舰高档，按 Antigravity 3× 权重计价（前缀匹配 -high/-medium/-low）',
  },
  { modelPattern: 'gemini-4-neon', pool: POOL_GEMINI, inputPrice: 3.0, cacheReadPrice: 0.15, outputPrice: 15.0 },
  { modelPattern: 'gemini-4-hydrogen', pool: POOL_GEMINI, inputPrice: 1.5, cacheReadPrice: 0.075, outputPrice: 7.5 },
  { modelPattern: 'gemini-4-helium', pool: POOL_GEMINI, inputPrice: 1.5, cacheReadPrice: 0.075, outputPrice: 7.5 },
  { modelPattern: 'gemini-helium', pool: POOL_GEMINI, inputPrice: 1.5, cacheReadPrice: 0.075, outputPrice: 7.5 },
  { modelPattern: 'gemini-4-helix', pool: POOL_GEMINI, inputPrice: 0.3, cacheReadPrice: 0.03, outputPrice: 1.5 },
  {
    modelPattern: 'gemini-3.5-flash-lite',
    pool: POOL_GEMINI,
    inputPrice: 0.25,
    cacheReadPrice: 0.025,
    outputPrice: 1.5,
    note: 'Gemini 极速轻量档（3.5 Flash Lite）',
  },
  {
    modelPattern: 'gemini-pro-orchestrator-neon',
    pool: POOL_GEMINI,
    inputPrice: 3.0,
    cacheReadPrice: 0.15,
    outputPrice: 15.0,
    note: 'Orchestrator (Neon) 规划端（底层同 gemini-4-neon）',
  },
  {
    modelPattern: 'gemini-flash-worker-agy',
    pool: POOL_GEMINI,
    inputPrice: 1.5,
    cacheReadPrice: 0.075,
    outputPrice: 7.5,
    note: 'Orchestrator 执行端 Worker（M669，底层同 gemini-4-hydrogen / gemini-helium）',
  },
  {
    modelPattern: 'gemini-pro-orchestrator',
    pool: POOL_GEMINI,
    inputPrice: 12.0,
    cacheReadPrice: 0.6,
    outputPrice: 60.0,
    note: 'Orchestrator (Carbon) 规划端，按 Antigravity 3× 权重计价（底层同 gemini-4-carbon）',
  },
  { modelPattern: 'claude-opus-5-5', pool: POOL_CLAUDE_GPT, inputPrice: 4.0, cacheReadPrice: 0.2, outputPrice: 20.0 },
  { modelPattern: 'claude-sonnet-5-5', pool: POOL_CLAUDE_GPT, inputPrice: 2.0, cacheReadPrice: 0.1, outputPrice: 10.0 },
];

const CLAUDE_GPT_KEYWORDS = ['claude', 'opus', 'sonnet', 'haiku', 'gpt', 'openai', 'o1-', 'o3-', 'o4-', 'codex'];
const GEMINI_KEYWORDS = ['gemini', 'carbon', 'neon', 'hydrogen', 'helium', 'helix', 'google'];

/**
 * 根据模型名或限流关键词推断所属配额池。
 * @param {string} hint
 * @returns {string}
 */
export function inferPool(hint) {
  const s = String(hint ?? '').trim().toLowerCase();
  if (!s) return POOL_UNKNOWN;
  for (const kw of CLAUDE_GPT_KEYWORDS) {
    if (s.includes(kw)) return POOL_CLAUDE_GPT;
  }
  for (const kw of GEMINI_KEYWORDS) {
    if (s.includes(kw)) return POOL_GEMINI;
  }
  return POOL_UNKNOWN;
}

const SORTED_PREFIXES = [...DEFAULT_PRICES].sort((a, b) => {
  if (b.modelPattern.length !== a.modelPattern.length) {
    return b.modelPattern.length - a.modelPattern.length;
  }
  return a.modelPattern.localeCompare(b.modelPattern);
});

const EXACT_MAP = new Map(DEFAULT_PRICES.map((p) => [p.modelPattern, p]));

/**
 * 按“精确匹配 -> 最长前缀匹配 -> 兜底单价”解析模型计费参数。
 * @param {string} model
 */
export function resolvePrice(model) {
  const key = String(model ?? '').trim().toLowerCase();
  if (key && EXACT_MAP.has(key)) {
    return { ...EXACT_MAP.get(key), unconfigured: false };
  }
  if (key) {
    for (const p of SORTED_PREFIXES) {
      if (key.startsWith(p.modelPattern)) {
        return { ...p, unconfigured: false };
      }
    }
  }
  const pool = inferPool(key);
  return {
    modelPattern: '',
    pool: pool === POOL_UNKNOWN ? POOL_GEMINI : pool,
    inputPrice: 2.0,
    cacheReadPrice: 0.1,
    outputPrice: 10.0,
    unconfigured: true,
  };
}

/**
 * 根据 Token 数量和单价计算等值美元费用。
 */
export function calcCostUSD(inputTokens, cacheReadTokens, outputTokens, price) {
  const inTok = Math.max(0, Number(inputTokens) || 0);
  const cacheTok = Math.max(0, Number(cacheReadTokens) || 0);
  const outTok = Math.max(0, Number(outputTokens) || 0);
  const cost = (inTok * price.inputPrice + cacheTok * price.cacheReadPrice + outTok * price.outputPrice) / 1_000_000;
  return Number.isFinite(cost) ? cost : 0;
}
