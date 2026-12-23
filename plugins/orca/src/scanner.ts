// 跨平台只读 AGY / Orca 日志增量扫描器与隐私脱敏器（与 Go 版 internal/scanner/scanner.go 100% 互通）。
import crypto from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import type { RateLimitRecordWire, SourceStatus, UsageRecordWire } from './protocol'

export const POOL_ALL = 'all'
export const POOL_GEMINI = 'gemini'
export const POOL_CLAUDE_GPT = 'claude_gpt'
export const POOL_UNKNOWN = 'unknown'

export interface SourceRoot {
  kind: 'agy_desktop' | 'agy_cli' | 'orca_sessions' | 'extra_dir'
  label: string
  path: string
}

export interface DiscoveredFile {
  sourceKind: SourceRoot['kind']
  path: string
  size: number
  mtimeMs: number
}

/** 本机扫描结果中的用量记录（附带仅限本地过滤使用的 accountEmail，上传前必须剥离）。 */
export interface LocalUsageRecord extends UsageRecordWire {
  accountEmail: string
}

/** 本机扫描结果中的限流记录（附带仅限本地过滤使用的 accountEmail，上传前必须剥离）。 */
export interface LocalRateLimitRecord extends RateLimitRecordWire {
  accountEmail: string
}

export interface ScanFileResult {
  newOffset: number
  truncated: boolean
  lastModel: string
  usageRecords: UsageRecordWire[]
  rateLimits: RateLimitRecordWire[]
  linesProcessed: number
}

/**
 * 对 conversation_id 做本机 SHA-256 并截断为前 16 位小写十六进制字符串。
 * 与 Go 版 scanner.HashSessionID 逐字节一致，保证切换 Go 客户端与 Orca 插件时不重复计费。
 */
export function hashSessionId(conversationId: string): string {
  return crypto
    .createHash('sha256')
    .update(String(conversationId ?? '').trim(), 'utf8')
    .digest('hex')
    .slice(0, 16)
}

/** 从文件路径中提取会话 ID（优先取 .system_generated 的上一级目录名，与 Go 版一致）。 */
export function extractConversationId(filePath: string): string {
  const clean = path.normalize(filePath)
  const parts = clean.split(/[\\/]+/).filter(Boolean)
  for (let i = parts.length - 1; i >= 1; i--) {
    if (parts[i] === '.system_generated' && parts[i - 1]) {
      return parts[i - 1]
    }
  }
  return path.basename(path.dirname(clean))
}

/** 返回跨平台默认 3 个 AGY / Orca 日志根目录（Windows / macOS / Linux）。 */
export function defaultSourceRoots(options?: {
  platform?: string
  homeDir?: string
  env?: Record<string, string | undefined>
}): SourceRoot[] {
  const platform = options?.platform ?? process.platform
  const env = options?.env ?? process.env
  const home = options?.homeDir ?? safeHomeDir()
  const roots: SourceRoot[] = []

  if (home) {
    roots.push(
      {
        kind: 'agy_desktop',
        label: 'Antigravity 桌面端',
        path: path.join(home, '.gemini', 'antigravity', 'brain')
      },
      {
        kind: 'agy_cli',
        label: 'Antigravity CLI',
        path: path.join(home, '.gemini', 'antigravity-cli', 'brain')
      }
    )
  }

  let orcaPath = ''
  if (platform === 'win32') {
    const appData = env.APPDATA?.trim() || (home ? path.join(home, 'AppData', 'Roaming') : '')
    if (appData) {
      orcaPath = path.join(appData, 'orca', 'agy-sessions')
    }
  } else if (platform === 'darwin') {
    if (home) {
      orcaPath = path.join(home, 'Library', 'Application Support', 'orca', 'agy-sessions')
    }
  } else {
    const xdgConfig = env.XDG_CONFIG_HOME?.trim() || (home ? path.join(home, '.config') : '')
    if (xdgConfig) {
      orcaPath = path.join(xdgConfig, 'orca', 'agy-sessions')
    }
  }

  if (orcaPath) {
    roots.push({
      kind: 'orca_sessions',
      label: 'Orca 托管会话',
      path: orcaPath
    })
  }
  return roots
}

function safeHomeDir(): string {
  try {
    return os.homedir()
  } catch {
    return ''
  }
}

/** 扫描所有默认目录，返回发现的 transcript.jsonl 文件清单与各目录状态。 */
export function discoverTranscripts(roots: readonly SourceRoot[]): {
  files: DiscoveredFile[]
  statuses: SourceStatus[]
} {
  const seenFiles = new Set<string>()
  const files: DiscoveredFile[] = []
  const statuses: SourceStatus[] = []

  for (const root of roots) {
    const status: SourceStatus = {
      kind: root.kind,
      label: root.label,
      path: root.path,
      exists: false,
      fileCount: 0
    }
    let rootStat: fs.Stats
    try {
      rootStat = fs.statSync(root.path)
    } catch {
      statuses.push(status)
      continue
    }
    status.exists = true

    if (!rootStat.isDirectory()) {
      if (path.basename(root.path).toLowerCase() === 'transcript.jsonl') {
        const clean = path.normalize(root.path)
        const dedupKey = normalizePathKey(clean)
        if (!seenFiles.has(dedupKey)) {
          seenFiles.add(dedupKey)
          files.push({
            sourceKind: root.kind,
            path: clean,
            size: rootStat.size,
            mtimeMs: rootStat.mtimeMs
          })
          status.fileCount = 1
        }
      }
      statuses.push(status)
      continue
    }

    const found = scanRootForTranscripts(root)
    for (const f of found) {
      const clean = path.normalize(f.path)
      const dedupKey = normalizePathKey(clean)
      if (seenFiles.has(dedupKey)) continue
      seenFiles.add(dedupKey)
      files.push({ ...f, path: clean })
      status.fileCount += 1
    }
    statuses.push(status)
  }

  return { files, statuses }
}

function normalizePathKey(p: string): string {
  return process.platform === 'win32' ? p.toLowerCase() : p
}

function scanRootForTranscripts(root: SourceRoot): DiscoveredFile[] {
  const found: DiscoveredFile[] = []
  if (root.kind === 'agy_desktop' || root.kind === 'agy_cli') {
    let entries: fs.Dirent[]
    try {
      entries = fs.readdirSync(root.path, { withFileTypes: true })
    } catch {
      return found
    }
    for (const e of entries) {
      if (!e.isDirectory()) continue
      const candidate = path.join(root.path, e.name, '.system_generated', 'logs', 'transcript.jsonl')
      try {
        const st = fs.statSync(candidate)
        if (st.isFile()) {
          found.push({
            sourceKind: root.kind,
            path: candidate,
            size: st.size,
            mtimeMs: st.mtimeMs
          })
        }
      } catch {
        // 文件不存在或无权限则静默跳过
      }
    }
    return found
  }

  if (root.kind === 'orca_sessions') {
    let sessions: fs.Dirent[]
    try {
      sessions = fs.readdirSync(root.path, { withFileTypes: true })
    } catch {
      return found
    }
    for (const s of sessions) {
      if (!s.isDirectory()) continue
      const brainDir = path.join(root.path, s.name, 'brain')
      let convs: fs.Dirent[]
      try {
        convs = fs.readdirSync(brainDir, { withFileTypes: true })
      } catch {
        continue
      }
      for (const c of convs) {
        if (!c.isDirectory()) continue
        const candidate = path.join(brainDir, c.name, '.system_generated', 'logs', 'transcript.jsonl')
        try {
          const st = fs.statSync(candidate)
          if (st.isFile()) {
            found.push({
              sourceKind: root.kind,
              path: candidate,
              size: st.size,
              mtimeMs: st.mtimeMs
            })
          }
        } catch {
          // 跳过
        }
      }
    }
    return found
  }

  // extra_dir：递归查找 transcript.jsonl（跳过明显无关大目录）
  walkForTranscripts(root.path, root.kind, found, 0)
  return found
}

function walkForTranscripts(
  dir: string,
  sourceKind: SourceRoot['kind'],
  out: DiscoveredFile[],
  depth: number
): void {
  if (depth > 8) return
  let entries: fs.Dirent[]
  try {
    entries = fs.readdirSync(dir, { withFileTypes: true })
  } catch {
    return
  }
  for (const e of entries) {
    if (e.isDirectory()) {
      if (e.name === '.git' || e.name === 'node_modules' || e.name === 'vendor') continue
      walkForTranscripts(path.join(dir, e.name), sourceKind, out, depth + 1)
    } else if (e.isFile() && e.name.toLowerCase() === 'transcript.jsonl') {
      const fullPath = path.join(dir, e.name)
      try {
        const st = fs.statSync(fullPath)
        out.push({
          sourceKind,
          path: fullPath,
          size: st.size,
          mtimeMs: st.mtimeMs
        })
      } catch {
        // 跳过
      }
    }
  }
}

/** 根据模型名或限流关键词推断所属配额池（与 Go pricing.InferPool 完全一致）。 */
export function inferPool(hint: string): string {
  const s = String(hint ?? '').trim().toLowerCase()
  if (!s) return POOL_UNKNOWN
  const claudeGptKeywords = [
    'claude',
    'opus',
    'sonnet',
    'haiku',
    'gpt',
    'openai',
    'o1-',
    'o3-',
    'o4-',
    'codex'
  ]
  for (const kw of claudeGptKeywords) {
    if (s.includes(kw)) return POOL_CLAUDE_GPT
  }
  const geminiKeywords = ['gemini', 'carbon', 'neon', 'hydrogen', 'helium', 'helix', 'google']
  for (const kw of geminiKeywords) {
    if (s.includes(kw)) return POOL_GEMINI
  }
  return POOL_UNKNOWN
}

/**
 * 仅在内存中将错误信息分类为固定脱敏标签，绝不返回或保留原始错误正文。
 * 与 Go 版 scanner.classifyRateLimit 完全一致。
 */
export function classifyRateLimit(
  errorCode: unknown,
  errField: unknown,
  content: unknown
): { matched: boolean; category: string; inferredPool: string } {
  const parts: string[] = []
  if (errorCode !== null && errorCode !== undefined) {
    parts.push(stringifyLimited(errorCode, 512))
  }
  if (errField !== null && errField !== undefined) {
    parts.push(stringifyLimited(errField, 1024))
  }
  if (typeof content === 'string' && content.length > 0) {
    parts.push(content.length > 2048 ? content.slice(0, 2048) : content)
  }
  const haystack = parts.join(' ').toLowerCase()
  if (!haystack) {
    return { matched: false, category: '', inferredPool: POOL_UNKNOWN }
  }

  let category = ''
  if (haystack.includes('resource_exhausted')) {
    category = 'resource_exhausted'
  } else if (haystack.includes('429')) {
    category = 'http_429'
  } else if (haystack.includes('limit exceeded')) {
    category = 'limit_exceeded'
  } else if (haystack.includes('rate limit') || haystack.includes('rate_limit')) {
    category = 'rate_limit'
  } else if (haystack.includes('quota')) {
    category = 'quota_exceeded'
  } else {
    return { matched: false, category: '', inferredPool: POOL_UNKNOWN }
  }

  return {
    matched: true,
    category,
    inferredPool: inferPool(haystack)
  }
}

function stringifyLimited(value: unknown, maxLen: number): string {
  if (typeof value === 'string') return value.slice(0, maxLen)
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  try {
    return JSON.stringify(value).slice(0, maxLen)
  } catch {
    return String(value).slice(0, maxLen)
  }
}

/** 将时间戳归一化为 UTC RFC3339（无小数秒，与 Go time.RFC3339 一致）。 */
export function normalizeTimestamp(raw: unknown, fallbackMs: number): string {
  if (typeof raw === 'string') {
    const s = raw.trim()
    if (s) {
      let candidate = s
      if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/.test(s)) {
        candidate = `${s.replace(' ', 'T')}Z`
      }
      const ms = Date.parse(candidate)
      if (!Number.isNaN(ms)) {
        return formatRfc3339Utc(ms)
      }
    }
  }
  if (Number.isFinite(fallbackMs) && fallbackMs > 0) {
    return formatRfc3339Utc(fallbackMs)
  }
  return formatRfc3339Utc(Date.now())
}

export function formatRfc3339Utc(ms: number): string {
  return new Date(ms).toISOString().replace(/\.\d{3}Z$/, 'Z')
}

function maxZeroInt(value: unknown): number {
  const n = typeof value === 'number' ? Math.trunc(value) : 0
  return Number.isFinite(n) && n > 0 ? n : 0
}

/**
 * 按字节偏移量只读增量扫描单个 transcript.jsonl 文件。
 * - 当检测到文件被截断（size < startOffset）时，自动归零偏移重扫。
 * - 按 UTF-8 原始字节精确推进偏移，避免多字节字符错位与写入一半的尾部残行丢失。
 * - 严格脱敏：绝不保留 content / thinking / tool_calls / 原始 conversation_id / 路径 / 错误正文。
 */
export function scanFileIncremental(
  filePath: string,
  startOffset: number,
  lastModelHint: string
): ScanFileResult {
  const result: ScanFileResult = {
    newOffset: startOffset,
    truncated: false,
    lastModel: lastModelHint,
    usageRecords: [],
    rateLimits: [],
    linesProcessed: 0
  }

  const stat = fs.statSync(filePath)
  const size = stat.size
  let offset = startOffset
  if (offset < 0 || size < offset) {
    offset = 0
    result.newOffset = 0
    result.truncated = true
  }
  if (size === offset) {
    return result
  }

  const bytesToRead = size - offset
  const rawBuf = Buffer.alloc(bytesToRead)
  const fd = fs.openSync(filePath, 'r')
  let totalRead = 0
  try {
    while (totalRead < bytesToRead) {
      const n = fs.readSync(fd, rawBuf, totalRead, bytesToRead - totalRead, offset + totalRead)
      if (n <= 0) break
      totalRead += n
    }
  } finally {
    fs.closeSync(fd)
  }

  const slice = totalRead === bytesToRead ? rawBuf : rawBuf.subarray(0, totalRead)
  const defaultConvId = extractConversationId(filePath)
  const defaultSessionHash = hashSessionId(defaultConvId)

  let pos = 0
  let lastModel = lastModelHint

  while (pos < slice.length) {
    const nlIndex = slice.indexOf(0x0a, pos)
    const hasNewline = nlIndex !== -1
    const lineEnd = hasNewline ? nlIndex + 1 : slice.length
    const lineBuf = slice.subarray(pos, lineEnd)
    const lineStr = lineBuf.toString('utf8')
    const trimmed = lineStr.trim()

    let parsed: Record<string, unknown> | null = null
    if (!hasNewline) {
      // 文件尾部无换行符时，仅当本身是完整合法 JSON 对象才消费，否则等待下次写入补齐
      if (!trimmed) {
        break
      }
      try {
        const obj = JSON.parse(trimmed)
        if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
          parsed = obj as Record<string, unknown>
        } else {
          break
        }
      } catch {
        break
      }
    } else if (trimmed) {
      try {
        const obj = JSON.parse(trimmed)
        if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
          parsed = obj as Record<string, unknown>
        }
      } catch {
        // 损坏单行跳过，继续推进偏移
      }
    }

    offset += lineBuf.length
    pos = lineEnd
    result.linesProcessed += 1

    if (!parsed) continue

    const rawConvId = typeof parsed.conversation_id === 'string' ? parsed.conversation_id.trim() : ''
    const sessionHash = rawConvId ? hashSessionId(rawConvId) : defaultSessionHash
    const ts = normalizeTimestamp(parsed.created_at, stat.mtimeMs)
    const stepIndex = typeof parsed.step_index === 'number' && Number.isFinite(parsed.step_index)
      ? Math.trunc(parsed.step_index)
      : 0
    const rowType = typeof parsed.type === 'string' ? parsed.type : ''

    if (rowType === 'PLANNER_RESPONSE') {
      const model = typeof parsed.model === 'string' ? parsed.model.trim() : ''
      if (model) {
        lastModel = model
      }
      const inputTokens = maxZeroInt(parsed.input_tokens)
      const cacheReadTokens = maxZeroInt(parsed.cache_read_tokens)
      const outputTokens = maxZeroInt(parsed.output_tokens)
      if (model && (inputTokens > 0 || cacheReadTokens > 0 || outputTokens > 0)) {
        result.usageRecords.push({
          session_hash: sessionHash,
          step_index: stepIndex,
          created_at: ts,
          model,
          input_tokens: inputTokens,
          cache_read_tokens: cacheReadTokens,
          output_tokens: outputTokens
        })
      }
    } else if (
      rowType === 'ERROR_MESSAGE' ||
      (parsed.error !== undefined && parsed.error !== null) ||
      (parsed.error_code !== undefined && parsed.error_code !== null)
    ) {
      const classified = classifyRateLimit(parsed.error_code, parsed.error, parsed.content)
      if (classified.matched) {
        let pool = classified.inferredPool
        if (pool === POOL_UNKNOWN && lastModel) {
          pool = inferPool(lastModel)
        }
        if (!pool) {
          pool = POOL_UNKNOWN
        }
        result.rateLimits.push({
          session_hash: sessionHash,
          step_index: stepIndex,
          created_at: ts,
          pool,
          error_category: classified.category
        })
      }
    }
  }

  result.newOffset = offset
  result.lastModel = lastModel
  return result
}

/** 构造严格脱敏的线上传输对象，彻底杜绝附带本机临时字段。 */
export function sanitizeUsageForUpload(record: UsageRecordWire): UsageRecordWire {
  return {
    session_hash: String(record.session_hash),
    step_index: Math.trunc(record.step_index),
    created_at: String(record.created_at),
    model: String(record.model),
    input_tokens: maxZeroInt(record.input_tokens),
    cache_read_tokens: maxZeroInt(record.cache_read_tokens),
    output_tokens: maxZeroInt(record.output_tokens)
  }
}

/** 构造严格脱敏的限流事件线上传输对象。 */
export function sanitizeRateLimitForUpload(record: RateLimitRecordWire): RateLimitRecordWire {
  return {
    session_hash: String(record.session_hash),
    step_index: Math.trunc(record.step_index),
    created_at: String(record.created_at),
    pool: String(record.pool || POOL_UNKNOWN),
    error_category: String(record.error_category)
  }
}
