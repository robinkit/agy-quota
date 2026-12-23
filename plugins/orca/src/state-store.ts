// 插件本地私有状态持久化（默认 ~/.agy-quota/orca-plugin-state.json）：
// 维护文件字节偏移量、已同步 (session_hash, step_index) 去重集合与断网待补传队列。
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { matchesBoundAccounts } from './account'
import type { LocalRateLimitRecord, LocalUsageRecord } from './scanner'

const MAX_TRACKED_KEYS = 50_000

export interface FileOffsetState {
  offset: number
  lastModel: string
}

export interface PersistedScanState {
  version: 1
  fileOffsets: Record<string, FileOffsetState>
  syncedUsageKeys: string[]
  syncedRateLimitKeys: string[]
  filteredUsageKeys: string[]
  pendingUsage: LocalUsageRecord[]
  pendingRateLimits: LocalRateLimitRecord[]
  syncedUsageTotal: number
}

export function defaultStateFilePath(homeDir?: string): string {
  const home = homeDir ?? safeHomeDir()
  const base = home ? path.join(home, '.agy-quota') : '.agy-quota'
  return path.join(base, 'orca-plugin-state.json')
}

function safeHomeDir(): string {
  try {
    return os.homedir()
  } catch {
    return ''
  }
}

export function usageDedupKey(sessionHash: string, stepIndex: number): string {
  return `${sessionHash}:${stepIndex}`
}

export function rateLimitDedupKey(
  sessionHash: string,
  stepIndex: number,
  errorCategory: string
): string {
  return `${sessionHash}:${stepIndex}:${errorCategory}`
}

export function createEmptyScanState(): PersistedScanState {
  return {
    version: 1,
    fileOffsets: {},
    syncedUsageKeys: [],
    syncedRateLimitKeys: [],
    filteredUsageKeys: [],
    pendingUsage: [],
    pendingRateLimits: [],
    syncedUsageTotal: 0
  }
}

/** 封装本机断点续传、去重集合与断网补传队列的原子读写管理。 */
export class LocalStateStore {
  private readonly filePath: string
  private fileOffsets = new Map<string, FileOffsetState>()
  private syncedUsageSet = new Set<string>()
  private syncedRateLimitSet = new Set<string>()
  private filteredUsageSet = new Set<string>()
  private pendingUsageMap = new Map<string, LocalUsageRecord>()
  private pendingRateLimitMap = new Map<string, LocalRateLimitRecord>()
  private syncedUsageTotal = 0
  private dirty = false

  constructor(filePath?: string) {
    this.filePath = filePath || defaultStateFilePath()
    this.load()
  }

  getPath(): string {
    return this.filePath
  }

  getFileOffset(filePath: string): FileOffsetState {
    return this.fileOffsets.get(filePath) ?? { offset: 0, lastModel: '' }
  }

  setFileOffset(filePath: string, offset: number, lastModel: string): void {
    const prev = this.fileOffsets.get(filePath)
    if (prev && prev.offset === offset && prev.lastModel === lastModel) return
    this.fileOffsets.set(filePath, { offset, lastModel })
    this.dirty = true
  }

  /**
   * 写入新扫描到的记录：
   * - 已在 synced 集合或 pending 队列中的记录幂等跳过；
   * - 按当前绑定邮箱与严格模式分类为待上传（pending）或本地已跳过（filtered）。
   */
  enqueueScannedRecords(
    usageRecords: readonly LocalUsageRecord[],
    rateLimits: readonly LocalRateLimitRecord[],
    boundAccounts: readonly string[],
    strict: boolean
  ): { usageEnqueued: number; usageFiltered: number; rateLimitsEnqueued: number } {
    let usageEnqueued = 0
    let usageFiltered = 0
    let rateLimitsEnqueued = 0

    for (const rec of usageRecords) {
      const key = usageDedupKey(rec.session_hash, rec.step_index)
      if (this.syncedUsageSet.has(key) || this.pendingUsageMap.has(key)) {
        continue
      }
      if (matchesBoundAccounts(rec.accountEmail, boundAccounts, strict)) {
        this.filteredUsageSet.delete(key)
        this.pendingUsageMap.set(key, { ...rec })
        usageEnqueued += 1
        this.dirty = true
      } else {
        if (!this.filteredUsageSet.has(key)) {
          this.filteredUsageSet.add(key)
          this.dirty = true
        }
        usageFiltered += 1
      }
    }

    for (const rec of rateLimits) {
      const key = rateLimitDedupKey(rec.session_hash, rec.step_index, rec.error_category)
      if (this.syncedRateLimitSet.has(key) || this.pendingRateLimitMap.has(key)) {
        continue
      }
      if (matchesBoundAccounts(rec.accountEmail, boundAccounts, strict)) {
        this.pendingRateLimitMap.set(key, { ...rec })
        rateLimitsEnqueued += 1
        this.dirty = true
      }
    }

    return { usageEnqueued, usageFiltered, rateLimitsEnqueued }
  }

  /** 上传前再次按实时过滤规则筛除不匹配的待传记录（防御性二次校验）。 */
  prunePendingByAccountFilter(boundAccounts: readonly string[], strict: boolean): number {
    let removed = 0
    for (const [key, rec] of this.pendingUsageMap.entries()) {
      if (!matchesBoundAccounts(rec.accountEmail, boundAccounts, strict)) {
        this.pendingUsageMap.delete(key)
        this.filteredUsageSet.add(key)
        removed += 1
        this.dirty = true
      }
    }
    for (const [key, rec] of this.pendingRateLimitMap.entries()) {
      if (!matchesBoundAccounts(rec.accountEmail, boundAccounts, strict)) {
        this.pendingRateLimitMap.delete(key)
        this.dirty = true
      }
    }
    return removed
  }

  peekPendingBatch(maxUsage: number, maxRateLimits: number): {
    usage: Array<{ key: string; record: LocalUsageRecord }>
    rateLimits: Array<{ key: string; record: LocalRateLimitRecord }>
  } {
    const usage: Array<{ key: string; record: LocalUsageRecord }> = []
    for (const [key, record] of this.pendingUsageMap.entries()) {
      usage.push({ key, record })
      if (usage.length >= maxUsage) break
    }
    const rateLimits: Array<{ key: string; record: LocalRateLimitRecord }> = []
    for (const [key, record] of this.pendingRateLimitMap.entries()) {
      rateLimits.push({ key, record })
      if (rateLimits.length >= maxRateLimits) break
    }
    return { usage, rateLimits }
  }

  markBatchSynced(usageKeys: readonly string[], rateLimitKeys: readonly string[]): void {
    for (const key of usageKeys) {
      if (this.pendingUsageMap.delete(key)) {
        if (!this.syncedUsageSet.has(key)) {
          this.syncedUsageSet.add(key)
          this.syncedUsageTotal += 1
        }
        this.dirty = true
      }
    }
    for (const key of rateLimitKeys) {
      if (this.pendingRateLimitMap.delete(key)) {
        this.syncedRateLimitSet.add(key)
        this.dirty = true
      }
    }
    this.trimKeySet(this.syncedUsageSet)
    this.trimKeySet(this.syncedRateLimitSet)
    this.trimKeySet(this.filteredUsageSet)
  }

  /** 重置扫描偏移与过滤集合；当更换服务端或邮箱时同时清空已同步集合以便重新归属同步。 */
  resetForRescan(clearSyncedHistory: boolean): void {
    this.fileOffsets.clear()
    this.filteredUsageSet.clear()
    this.pendingUsageMap.clear()
    this.pendingRateLimitMap.clear()
    if (clearSyncedHistory) {
      this.syncedUsageSet.clear()
      this.syncedRateLimitSet.clear()
      this.syncedUsageTotal = 0
    }
    this.dirty = true
  }

  getStats(): {
    pendingUsage: number
    pendingRateLimits: number
    syncedUsageTotal: number
    filteredCount: number
  } {
    return {
      pendingUsage: this.pendingUsageMap.size,
      pendingRateLimits: this.pendingRateLimitMap.size,
      syncedUsageTotal: this.syncedUsageTotal,
      filteredCount: this.filteredUsageSet.size
    }
  }

  saveIfDirty(): void {
    if (!this.dirty) return
    this.save()
  }

  save(): void {
    const payload: PersistedScanState = {
      version: 1,
      fileOffsets: Object.fromEntries(this.fileOffsets.entries()),
      syncedUsageKeys: Array.from(this.syncedUsageSet),
      syncedRateLimitKeys: Array.from(this.syncedRateLimitSet),
      filteredUsageKeys: Array.from(this.filteredUsageSet),
      pendingUsage: Array.from(this.pendingUsageMap.values()),
      pendingRateLimits: Array.from(this.pendingRateLimitMap.values()),
      syncedUsageTotal: this.syncedUsageTotal
    }
    try {
      fs.mkdirSync(path.dirname(this.filePath), { recursive: true, mode: 0o700 })
      const tmpPath = `${this.filePath}.tmp`
      fs.writeFileSync(tmpPath, JSON.stringify(payload), { encoding: 'utf8', mode: 0o600 })
      fs.renameSync(tmpPath, this.filePath)
      this.dirty = false
    } catch {
      // 状态文件写失败时不阻断后台主流程，下次周期再尝试持久化
    }
  }

  private load(): void {
    try {
      const raw = fs.readFileSync(this.filePath, 'utf8')
      const parsed = JSON.parse(raw) as Partial<PersistedScanState>
      if (!parsed || typeof parsed !== 'object') return

      if (parsed.fileOffsets && typeof parsed.fileOffsets === 'object') {
        for (const [fp, info] of Object.entries(parsed.fileOffsets)) {
          if (info && typeof info.offset === 'number' && info.offset >= 0) {
            this.fileOffsets.set(fp, {
              offset: info.offset,
              lastModel: typeof info.lastModel === 'string' ? info.lastModel : ''
            })
          }
        }
      }
      if (Array.isArray(parsed.syncedUsageKeys)) {
        for (const k of parsed.syncedUsageKeys) {
          if (typeof k === 'string') this.syncedUsageSet.add(k)
        }
      }
      if (Array.isArray(parsed.syncedRateLimitKeys)) {
        for (const k of parsed.syncedRateLimitKeys) {
          if (typeof k === 'string') this.syncedRateLimitSet.add(k)
        }
      }
      if (Array.isArray(parsed.filteredUsageKeys)) {
        for (const k of parsed.filteredUsageKeys) {
          if (typeof k === 'string') this.filteredUsageSet.add(k)
        }
      }
      if (Array.isArray(parsed.pendingUsage)) {
        for (const rec of parsed.pendingUsage) {
          if (rec && typeof rec.session_hash === 'string' && typeof rec.step_index === 'number') {
            this.pendingUsageMap.set(usageDedupKey(rec.session_hash, rec.step_index), rec)
          }
        }
      }
      if (Array.isArray(parsed.pendingRateLimits)) {
        for (const rec of parsed.pendingRateLimits) {
          if (
            rec &&
            typeof rec.session_hash === 'string' &&
            typeof rec.step_index === 'number' &&
            typeof rec.error_category === 'string'
          ) {
            this.pendingRateLimitMap.set(
              rateLimitDedupKey(rec.session_hash, rec.step_index, rec.error_category),
              rec
            )
          }
        }
      }
      this.syncedUsageTotal =
        typeof parsed.syncedUsageTotal === 'number' && parsed.syncedUsageTotal >= 0
          ? parsed.syncedUsageTotal
          : this.syncedUsageSet.size
    } catch {
      // 首次启动文件不存在或损坏时从空状态启动
    }
  }

  private trimKeySet(set: Set<string>): void {
    if (set.size <= MAX_TRACKED_KEYS) return
    const excess = set.size - MAX_TRACKED_KEYS
    let count = 0
    for (const key of set) {
      set.delete(key)
      count += 1
      if (count >= excess) break
    }
  }
}
