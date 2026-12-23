// 低频只读采集官方 `agy usage --json` 共享池配额快照（严格白名单字段，绝不触碰凭据文件）。
import { execFile } from 'node:child_process'
import type { OfficialQuotaWire } from './protocol'

const ALLOWED_BUCKETS = new Set(['gemini-weekly', 'gemini-5h', '3p-weekly', '3p-5h'])
const DEFAULT_TIMEOUT_MS = 10_000

export type OfficialQuotaRunner = () => Promise<string | null>

export function isAllowedOfficialBucket(bucketId: string): boolean {
  return ALLOWED_BUCKETS.has(String(bucketId ?? '').trim())
}

/** 非阻塞只读执行 `agy usage --json`（10 秒超时；命令缺失或执行失败静默返回 null）。 */
export const defaultOfficialQuotaRunner: OfficialQuotaRunner = () => {
  return new Promise<string | null>((resolve) => {
    try {
      execFile(
        'agy',
        ['usage', '--json'],
        {
          timeout: DEFAULT_TIMEOUT_MS,
          maxBuffer: 512 * 1024,
          windowsHide: true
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
