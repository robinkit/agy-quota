// 低频只读采集官方 `agy usage --json` 共享池配额快照（严格白名单字段，绝不触碰凭据文件）。
import { execFile } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import type { OfficialQuotaWire } from './protocol'

const ALLOWED_BUCKETS = new Set(['gemini-weekly', 'gemini-5h', '3p-weekly', '3p-5h'])
/** 兼容 Windows 后台拉起 agy.exe 冷启动耗时（~36s），避免 10s 过早超时误杀。 */
const DEFAULT_TIMEOUT_MS = 60_000

export type OfficialQuotaRunner = () => Promise<string | null>

export function isAllowedOfficialBucket(bucketId: string): boolean {
  return ALLOWED_BUCKETS.has(String(bucketId ?? '').trim())
}

/** 返回跨平台 agy CLI 常见安装路径兜底列表（避免自启环境缺少用户 PATH 时找不到 agy）。 */
export function getAgyFallbackCandidates(options?: {
  platform?: string
  homeDir?: string
  env?: Record<string, string | undefined>
}): string[] {
  const platform = options?.platform ?? process.platform
  const pathMod = platform === 'win32' ? path.win32 : path.posix
  const env = options?.env ?? process.env
  let home = options?.homeDir
  if (home === undefined) {
    try {
      home = os.homedir()
    } catch {
      home = ''
    }
  }

  const raw: string[] = []
  if (platform === 'win32') {
    const localAppData = env.LOCALAPPDATA?.trim()
    if (localAppData) raw.push(pathMod.join(localAppData, 'agy', 'bin', 'agy.exe'))
    if (home) {
      raw.push(pathMod.join(home, 'AppData', 'Local', 'agy', 'bin', 'agy.exe'))
      raw.push(pathMod.join(home, '.local', 'bin', 'agy.exe'))
    }
    const userProfile = env.USERPROFILE?.trim()
    if (userProfile) raw.push(pathMod.join(userProfile, 'AppData', 'Local', 'agy', 'bin', 'agy.exe'))
  } else {
    if (home) raw.push(pathMod.join(home, '.local', 'bin', 'agy'))
    raw.push('/usr/local/bin/agy', '/opt/homebrew/bin/agy', '/usr/bin/agy')
  }

  const out: string[] = []
  const seen = new Set<string>()
  for (const p of raw) {
    const clean = pathMod.normalize(p)
    const key = platform === 'win32' ? clean.toLowerCase() : clean
    if (seen.has(key)) continue
    seen.add(key)
    out.push(clean)
  }
  return out
}

/** 优先从 PATH 查找 agy，未命中时按常见安装路径兜底。 */
export function resolveAgyBinaryPath(options?: {
  platform?: string
  homeDir?: string
  env?: Record<string, string | undefined>
  existsSync?: (p: string) => boolean
}): string {
  const platform = options?.platform ?? process.platform
  const pathMod = platform === 'win32' ? path.win32 : path.posix
  const env = options?.env ?? process.env
  const checkExists =
    options?.existsSync ??
    ((p: string) => {
      try {
        return fs.statSync(p).isFile()
      } catch {
        return false
      }
    })

  const pathVar = env.PATH || env.Path || ''
  const sep = platform === 'win32' ? ';' : ':'
  const names = platform === 'win32' ? ['agy.exe', 'agy.cmd', 'agy.bat', 'agy'] : ['agy']
  for (const dir of pathVar.split(sep)) {
    const trimmed = dir.trim().replace(/^"|"$/g, '')
    if (!trimmed) continue
    for (const name of names) {
      const cand = pathMod.join(trimmed, name)
      if (checkExists(cand)) return cand
    }
  }

  for (const cand of getAgyFallbackCandidates({ platform, homeDir: options?.homeDir, env })) {
    if (checkExists(cand)) return cand
  }
  return ''
}

/** 非阻塞只读执行 `agy usage --json`（60 秒超时；命令缺失或执行失败静默返回 null）。 */
export const defaultOfficialQuotaRunner: OfficialQuotaRunner = () => {
  return new Promise<string | null>((resolve) => {
    const binPath = resolveAgyBinaryPath()
    if (!binPath) {
      resolve(null)
      return
    }
    try {
      execFile(
        binPath,
        ['usage', '--json'],
        {
          timeout: DEFAULT_TIMEOUT_MS,
          maxBuffer: 512 * 1024,
          windowsHide: true,
          env: {
            ...process.env,
            AGY_CLI_DISABLE_AUTO_UPDATE: '1'
          }
        },
        (err, stdout) => {
          if (err || !stdout) {
            resolve(null)
            return
          }
          resolve(String(stdout))
        }
      )
    } catch {
      resolve(null)
    }
  })
}

/** 解析 `agy usage --json` 标准输出，严格仅提取白名单桶数值与重置时间。 */
export function parseOfficialQuotaJson(raw: string, observedAtMs = Date.now()): OfficialQuotaWire[] {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return []

  let parsed: unknown
  try {
    parsed = JSON.parse(trimmed)
  } catch {
    return []
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return []

  const root = parsed as Record<string, unknown>
  if (String(root.status ?? '').trim().toUpperCase() !== 'SUCCESS') return []

  const cmd = root.command as Record<string, unknown> | undefined
  const data = cmd?.data as Record<string, unknown> | undefined
  const groups = data?.groups
  if (!Array.isArray(groups)) return []

  const obsIso = new Date(Number.isFinite(observedAtMs) ? observedAtMs : Date.now())
    .toISOString()
    .replace(/\.\d{3}Z$/, 'Z')

  const out: OfficialQuotaWire[] = []
  const seen = new Set<string>()

  for (const g of groups) {
    if (!g || typeof g !== 'object') continue
    const buckets = (g as Record<string, unknown>).buckets
    if (!Array.isArray(buckets)) continue
    for (const rawBucket of buckets) {
      if (!rawBucket || typeof rawBucket !== 'object') continue
      const b = rawBucket as Record<string, unknown>
      const id = String(b.id ?? '').trim()
      if (!isAllowedOfficialBucket(id) || seen.has(id)) continue

      const rf = Number(b.remaining_fraction)
      if (!Number.isFinite(rf) || rf < 0 || rf > 1) continue

      let resetTime = ''
      if (b.reset_time !== undefined && b.reset_time !== null && String(b.reset_time).trim() !== '') {
        const ts = Date.parse(String(b.reset_time).trim())
        if (!Number.isFinite(ts)) continue
        resetTime = new Date(ts).toISOString().replace(/\.\d{3}Z$/, 'Z')
      }

      seen.add(id)
      const item: OfficialQuotaWire = {
        bucket_id: id,
        remaining_fraction: rf,
        observed_at: obsIso
      }
      if (resetTime) {
        item.reset_time = resetTime
      }
      out.push(item)
    }
  }
  return out
}

export async function collectOfficialQuotas(
  runner: OfficialQuotaRunner = defaultOfficialQuotaRunner,
  nowMs = Date.now()
): Promise<OfficialQuotaWire[]> {
  try {
    const raw = await runner()
    if (!raw) return []
    return parseOfficialQuotaJson(raw, nowMs)
  } catch {
    return []
  }
}
