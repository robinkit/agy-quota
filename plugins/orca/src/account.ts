// 纯只读本机 AGY / Orca 账号登录时间线识别器（与 Go 版 internal/scanner/account.go 100% 一致）。
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { maskEmail, normalizeEmail } from './protocol'
import type { SourceRoot } from './scanner'

export interface AccountWindow {
  atMs: number
  email: string
}

export interface DetectedAccountInfo {
  email: string
  masked: string
  source: string
}

interface CachedAuthLog {
  size: number
  mtimeMs: number
  windows: AccountWindow[]
}

export interface AccountResolverOptions {
  /** 可选自定义固定时区偏移（分钟，如东八区 +480），用于单元测试确定性解析 glog 本地时间戳。 */
  tzOffsetMinutes?: number
  /** 可选覆盖 Antigravity 桌面端 app_storage.json 路径。 */
  appStoragePath?: string
  /** 可选自定义当前时间函数（便于测试）。 */
  nowMs?: () => number
}

const RE_FILENAME_DATE = /(20\d{2})(\d{2})(\d{2})/
const RE_GLOG_PREFIX = /^[IWEF](\d{2})(\d{2})\s+(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?\s+/
const RE_APPLY_AUTH = /applyAuthResult:\s*email=([^\s,;]+)/
const RE_OAUTH_SUCCESS = /authenticated successfully as\s+([^\s,;)\]]+)/

const MARKER_APPLY_AUTH = 'applyAuthResult:'
const MARKER_OAUTH_SUCCESS = 'authenticated successfully as '

/** 返回跨平台 Antigravity 桌面端 app_storage.json 默认路径。 */
export function defaultAppStoragePath(options?: {
  platform?: string
  homeDir?: string
  env?: Record<string, string | undefined>
}): string {
  const platform = options?.platform ?? process.platform
  const env = options?.env ?? process.env
  const home = options?.homeDir ?? safeHomeDir()

  if (platform === 'win32') {
    const appData = env.APPDATA?.trim() || (home ? path.join(home, 'AppData', 'Roaming') : '')
    return appData ? path.join(appData, 'Antigravity', 'app_storage.json') : ''
  }
  if (platform === 'darwin') {
    return home ? path.join(home, 'Library', 'Application Support', 'Antigravity', 'app_storage.json') : ''
  }
  const xdgConfig = env.XDG_CONFIG_HOME?.trim() || (home ? path.join(home, '.config') : '')
  return xdgConfig ? path.join(xdgConfig, 'Antigravity', 'app_storage.json') : ''
}

function safeHomeDir(): string {
  try {
    return os.homedir()
  } catch {
    return ''
  }
}

export function looksLikeEmail(raw: string): boolean {
  const s = normalizeEmail(raw)
  if (s.length < 5 || s.length > 254) return false
  const at = s.indexOf('@')
  if (at <= 0 || at >= s.length - 3) return false
  const domain = s.slice(at + 1)
  return domain.includes('.') && !/[\s<>"'\\]/.test(s)
}

/**
 * 判断某条记录归属邮箱是否匹配当前绑定账号白名单（与 Go scanner.MatchesBoundAccounts 一致）。
 * - boundAccounts 为空时全部放行；
 * - strict=true 时，空邮箱（未识别归属）被跳过；
 * - strict=false 时，仅跳过明确属于其他邮箱的记录。
 */
export function matchesBoundAccounts(
  accountEmail: string,
  boundAccounts: readonly string[],
  strict: boolean
): boolean {
  if (!boundAccounts || boundAccounts.length === 0) return true
  const email = normalizeEmail(accountEmail)
  if (!email) return !strict
  for (const b of boundAccounts) {
    if (email === normalizeEmail(b)) return true
  }
  return false
}

/** 只读解析 Antigravity 桌面端 app_storage.json 中的 agy.onboarding.lastLoginUsername。 */
export function readDesktopAppStorageEmail(filePath: string): string {
  try {
    const raw = fs.readFileSync(filePath, 'utf8')
    const parsed = JSON.parse(raw) as Record<string, unknown>
    if (!parsed || typeof parsed !== 'object') return ''
    const val = parsed['agy.onboarding.lastLoginUsername']
    if (typeof val !== 'string') return ''
    const email = normalizeEmail(val)
    return looksLikeEmail(email) ? email : ''
  } catch {
    return ''
  }
}

export function isTargetAuthLogName(name: string): boolean {
  const lower = name.toLowerCase()
  if (!lower.endsWith('.log')) return false
  return (
    lower.startsWith('acp-server-') ||
    lower.startsWith('acp-login-') ||
    lower.startsWith('cli-') ||
    lower === 'cli.log'
  )
}

function inferYearFromFilenameOrModTime(
  baseName: string,
  modTimeMs: number,
  tzOffsetMinutes?: number
): number {
  const m = RE_FILENAME_DATE.exec(baseName)
  if (m) {
    const y = Number(m[1])
    if (y >= 2020 && y <= 2100) return y
  }
  const refMs = modTimeMs > 0 ? modTimeMs : Date.now()
  if (typeof tzOffsetMinutes === 'number') {
    return new Date(refMs + tzOffsetMinutes * 60_000).getUTCFullYear()
  }
  return new Date(refMs).getFullYear()
}

function buildLocalTimestampMs(
  year: number,
  month: number,
  day: number,
  hour: number,
  minute: number,
  second: number,
  ms: number,
  tzOffsetMinutes?: number
): number {
  if (typeof tzOffsetMinutes === 'number') {
    return Date.UTC(year, month - 1, day, hour, minute, second, ms) - tzOffsetMinutes * 60_000
  }
  return new Date(year, month - 1, day, hour, minute, second, ms).getTime()
}

export function parseAuthLogLine(
  line: string,
  baseYear: number,
  modTimeMs: number,
  tzOffsetMinutes?: number
): AccountWindow | null {
  let email = ''
  const m1 = RE_APPLY_AUTH.exec(line)
  if (m1 && m1[1]) {
    email = normalizeEmail(m1[1])
  } else {
    const m2 = RE_OAUTH_SUCCESS.exec(line)
    if (m2 && m2[1]) {
      email = normalizeEmail(m2[1])
    }
  }
  if (!looksLikeEmail(email)) return null

  const gm = RE_GLOG_PREFIX.exec(line)
  if (!gm) {
    if (modTimeMs > 0) {
      return { atMs: modTimeMs, email }
    }
    return null
  }

  const month = Number(gm[1])
  const day = Number(gm[2])
  const hour = Number(gm[3])
  const minute = Number(gm[4])
  const second = Number(gm[5])
  let ms = 0
  if (gm[6]) {
    const frac = gm[6].slice(0, 3).padEnd(3, '0')
    ms = Number(frac) || 0
  }

  let tsMs = buildLocalTimestampMs(baseYear, month, day, hour, minute, second, ms, tzOffsetMinutes)
  // 处理跨年日志（例如 12 月 31 日的日志在次年 1 月 1 日写入结束）
  if (modTimeMs > 0 && tsMs - modTimeMs > 48 * 3600 * 1000) {
    tsMs = buildLocalTimestampMs(baseYear - 1, month, day, hour, minute, second, ms, tzOffsetMinutes)
  }
  return { atMs: tsMs, email }
}

/** 只读扫描单个 glog 认证日志文件，提取带时间戳的 Google 账号切换时间线。 */
export function parseAuthLogFile(
  filePath: string,
  modTimeMs: number,
  tzOffsetMinutes?: number
): AccountWindow[] {
  let content: string
  try {
    content = fs.readFileSync(filePath, 'utf8')
  } catch {
    return []
  }

  const baseYear = inferYearFromFilenameOrModTime(path.basename(filePath), modTimeMs, tzOffsetMinutes)
  const windows: AccountWindow[] = []
  const lines = content.split('\n')
  for (const line of lines) {
    if (!line.includes(MARKER_APPLY_AUTH) && !line.includes(MARKER_OAUTH_SUCCESS)) {
      continue
    }
    const win = parseAuthLogLine(line, baseYear, modTimeMs, tzOffsetMinutes)
    if (win) windows.push(win)
  }
  return sortAndCompactWindows(windows)
}

export function sortAndCompactWindows(input: readonly AccountWindow[]): AccountWindow[] {
  if (input.length === 0) return []
  const cp = [...input].sort((a, b) => {
    if (a.atMs !== b.atMs) return a.atMs - b.atMs
    return a.email < b.email ? -1 : a.email > b.email ? 1 : 0
  })
  const out: AccountWindow[] = []
  for (const w of cp) {
    if (out.length > 0) {
      const prev = out[out.length - 1]
      // 同一时刻（2 秒内）由 applyAuthResult 与 OAuth 成功日志重复产生的相同邮箱去重
      if (prev.email === w.email && w.atMs - prev.atMs <= 2000) {
        continue
      }
    }
    out.push(w)
  }
  return out
}

function findLatestWindowAtOrBefore(
  timeline: readonly AccountWindow[],
  targetMs: number
): AccountWindow | null {
  if (timeline.length === 0) return null
  let lo = 0
  let hi = timeline.length
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    if (timeline[mid].atMs > targetMs) {
      hi = mid
    } else {
      lo = mid + 1
    }
  }
  if (lo === 0) return null
  return timeline[lo - 1]
}

function normalizeRootKey(dir: string): string {
  const clean = path.normalize(dir)
  return process.platform === 'win32' ? clean.toLowerCase() : clean
}

/**
 * 纯只读本地账号解析器：
 * 绝不读取任何 OAuth Token / Refresh Token / Keyring / 对话正文，仅解析明文日志邮箱时间线。
 */
export class AccountResolver {
  private readonly tzOffsetMinutes?: number
  private readonly appStoragePath: string
  private readonly nowMs: () => number

  private fileCache = new Map<string, CachedAuthLog>()
  private rootTimelines = new Map<string, AccountWindow[]>()
  private cliTimeline: AccountWindow[] = []
  private globalTimeline: AccountWindow[] = []
  private desktopHistory: AccountWindow[] = []
  private desktopEmail = ''
  private desktopMtimeMs = 0
  private desktopFileSize = -1
  private current: DetectedAccountInfo = { email: '', masked: '', source: 'none' }

  constructor(options?: AccountResolverOptions) {
    this.tzOffsetMinutes = options?.tzOffsetMinutes
    this.appStoragePath = options?.appStoragePath?.trim() || defaultAppStoragePath()
    this.nowMs = options?.nowMs ?? (() => Date.now())
  }

  clearCache(): void {
    this.fileCache.clear()
    this.desktopMtimeMs = 0
    this.desktopFileSize = -1
  }

  refresh(roots: readonly SourceRoot[]): void {
    this.refreshDesktopStorage()

    const nextRootTimelines = new Map<string, AccountWindow[]>()
    const cliAll: AccountWindow[] = []
    const allGlobal: AccountWindow[] = []
    let latestLog: AccountWindow | null = null
    let latestLogSource = ''

    for (const root of roots) {
      if (root.kind === 'orca_sessions') {
        let entries: fs.Dirent[]
        try {
          entries = fs.readdirSync(root.path, { withFileTypes: true })
        } catch {
          continue
        }
        for (const e of entries) {
          if (!e.isDirectory()) continue
          const sessDir = path.normalize(path.join(root.path, e.name))
          const wins = this.scanAuthLogsInRoot(sessDir)
          if (wins.length > 0) {
            nextRootTimelines.set(normalizeRootKey(sessDir), wins)
            allGlobal.push(...wins)
            const last = wins[wins.length - 1]
            if (!latestLog || last.atMs > latestLog.atMs) {
              latestLog = last
              latestLogSource = 'orca_log'
            }
          }
        }
      } else if (root.kind === 'agy_cli') {
        let cliRoot = root.path
        if (path.basename(cliRoot).toLowerCase() === 'brain') {
          cliRoot = path.dirname(cliRoot)
        }
        cliRoot = path.normalize(cliRoot)
        const wins = this.scanAuthLogsInRoot(cliRoot)
        if (wins.length > 0) {
          nextRootTimelines.set(normalizeRootKey(cliRoot), wins)
          cliAll.push(...wins)
          allGlobal.push(...wins)
          const last = wins[wins.length - 1]
          if (!latestLog || last.atMs > latestLog.atMs) {
            latestLog = last
            latestLogSource = 'cli_log'
          }
        }
      }
    }

    this.rootTimelines = nextRootTimelines
    this.cliTimeline = sortAndCompactWindows(cliAll)
    this.globalTimeline = sortAndCompactWindows(allGlobal)
    this.current = this.computeCurrentAccount(latestLog, latestLogSource)
  }

  currentAccount(): DetectedAccountInfo {
    return { ...this.current }
  }

  /** 返回从 AGY CLI 日志时间线识别到的最新活跃 CLI 登录邮箱（用于防串号保护）。 */
  cliAccountEmail(): string {
    if (this.cliTimeline.length === 0) return ''
    return this.cliTimeline[this.cliTimeline.length - 1].email
  }

  desktopCurrentEmail(): string {
    return this.desktopEmail
  }

  /** 根据日志来源类型、transcript.jsonl 路径和记录时间推断该条记录的归属 Google 邮箱。 */
  resolveAccount(
    sourceKind: SourceRoot['kind'],
    transcriptPath: string,
    recordTimeMs: number
  ): string {
    // 1. 优先查所属根目录独立时间线（每个 Orca 会话目录独立、antigravity-cli 独立）
    const rootKey = this.inferAuthRootKeyForTranscript(transcriptPath)
    if (rootKey) {
      const tl = this.rootTimelines.get(rootKey)
      if (tl && tl.length > 0) {
        const w = findLatestWindowAtOrBefore(tl, recordTimeMs)
        if (w?.email) return w.email
      }
    }

    // 2. 桌面端目录 ~/.gemini/antigravity/brain/*
    if (sourceKind === 'agy_desktop') {
      let best = findLatestWindowAtOrBefore(this.globalTimeline, recordTimeMs)
      const dWin = findLatestWindowAtOrBefore(this.desktopHistory, recordTimeMs)
      if (dWin && (!best || dWin.atMs >= best.atMs)) {
        best = dWin
      }
      if (best?.email) return best.email
      return this.desktopEmail
    }

    // 3. 非桌面端回退全局时间线（At <= T）
    const globalHit = findLatestWindowAtOrBefore(this.globalTimeline, recordTimeMs)
    if (globalHit?.email) return globalHit.email

    // 4. 实时新产生记录（最近 30 分钟内）若尚无对应日志行，可参考桌面端当前登录邮箱
    const ageMs = this.nowMs() - recordTimeMs
    if (this.desktopEmail && recordTimeMs > 0 && ageMs <= 30 * 60 * 1000 && ageMs >= -5 * 60 * 1000) {
      return this.desktopEmail
    }

    return ''
  }

  resolveAccountForTimeString(
    sourceKind: SourceRoot['kind'],
    transcriptPath: string,
    createdAt: string
  ): string {
    const parsed = Date.parse(String(createdAt ?? '').trim())
    const tsMs = Number.isNaN(parsed) ? this.nowMs() : parsed
    return this.resolveAccount(sourceKind, transcriptPath, tsMs)
  }

  private inferAuthRootKeyForTranscript(transcriptPath: string): string {
    const clean = path.normalize(transcriptPath)
    let cur = path.dirname(clean)
    for (let i = 0; i < 8; i++) {
      if (path.basename(cur).toLowerCase() === 'brain') {
        const parentKey = normalizeRootKey(path.dirname(cur))
        if (this.rootTimelines.has(parentKey)) return parentKey
        break
      }
      const next = path.dirname(cur)
      if (next === cur) break
      cur = next
    }

    cur = path.dirname(clean)
    for (let i = 0; i < 8; i++) {
      const key = normalizeRootKey(cur)
      if (this.rootTimelines.has(key)) return key
      const next = path.dirname(cur)
      if (next === cur) break
      cur = next
    }
    return ''
  }

  private refreshDesktopStorage(): void {
    if (!this.appStoragePath) return
    let stat: fs.Stats
    try {
      stat = fs.statSync(this.appStoragePath)
    } catch {
      return
    }
    if (stat.mtimeMs === this.desktopMtimeMs && stat.size === this.desktopFileSize) {
      return
    }
    const email = readDesktopAppStorageEmail(this.appStoragePath)
    this.desktopMtimeMs = stat.mtimeMs
    this.desktopFileSize = stat.size
    if (email) {
      const changed = this.desktopEmail !== email
      this.desktopEmail = email
      if (changed) {
        this.desktopHistory = sortAndCompactWindows([
          ...this.desktopHistory,
          { atMs: stat.mtimeMs, email }
        ])
      }
    }
  }

  private scanAuthLogsInRoot(rootDir: string): AccountWindow[] {
    const all: AccountWindow[] = []
    const cliLog = path.join(rootDir, 'cli.log')
    const cliWins = this.parseLogFileCached(cliLog)
    if (cliWins.length > 0) all.push(...cliWins)

    const logDir = path.join(rootDir, 'log')
    let entries: fs.Dirent[]
    try {
      entries = fs.readdirSync(logDir, { withFileTypes: true })
    } catch {
      return sortAndCompactWindows(all)
    }
    for (const e of entries) {
      if (!e.isFile() || !isTargetAuthLogName(e.name)) continue
      const wins = this.parseLogFileCached(path.join(logDir, e.name))
      if (wins.length > 0) all.push(...wins)
    }
    return sortAndCompactWindows(all)
  }

  private parseLogFileCached(filePath: string): AccountWindow[] {
    let stat: fs.Stats
    try {
      stat = fs.statSync(filePath)
    } catch {
      return []
    }
    if (!stat.isFile() || stat.size === 0) return []
    const cached = this.fileCache.get(filePath)
    if (cached && cached.size === stat.size && cached.mtimeMs === stat.mtimeMs) {
      return cached.windows
    }
    const windows = parseAuthLogFile(filePath, stat.mtimeMs, this.tzOffsetMinutes)
    this.fileCache.set(filePath, {
      size: stat.size,
      mtimeMs: stat.mtimeMs,
      windows
    })
    return windows
  }

  private computeCurrentAccount(
    latestLog: AccountWindow | null,
    latestLogSource: string
  ): DetectedAccountInfo {
    const hasDesktop = Boolean(this.desktopEmail)
    const hasLog = Boolean(latestLog?.email)

    if (hasDesktop && hasLog && latestLog) {
      if (this.desktopMtimeMs >= latestLog.atMs || this.desktopEmail === latestLog.email) {
        return {
          email: this.desktopEmail,
          masked: maskEmail(this.desktopEmail),
          source: 'desktop_app_storage'
        }
      }
      return {
        email: latestLog.email,
        masked: maskEmail(latestLog.email),
        source: latestLogSource
      }
    }
    if (hasDesktop) {
      return {
        email: this.desktopEmail,
        masked: maskEmail(this.desktopEmail),
        source: 'desktop_app_storage'
      }
    }
    if (hasLog && latestLog) {
      return {
        email: latestLog.email,
        masked: maskEmail(latestLog.email),
        source: latestLogSource
      }
    }
    return { email: '', masked: '', source: 'none' }
  }
}
