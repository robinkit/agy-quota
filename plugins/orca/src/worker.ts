// AGY Quota 后台常驻 Trusted Worker：
// 只要 Orca 运行即按定时器静默扫描本地 AGY/Orca 日志、按个人邮箱严格过滤、自动换取 Token 并幂等上报。
import crypto from 'node:crypto'
import type { JsonValue, OrcaWorkerApi } from 'orca/worker'
import { AccountResolver, matchesBoundAccounts } from './account'
import { ApiError, defaultHttpTransport, QuotaApiClient, type HttpTransport } from './api-client'
import { computeDeviceID } from './device-id'
import {
  collectOfficialQuotas,
  defaultOfficialQuotaRunner,
  resolveAgyBinaryPath,
  type OfficialQuotaRunner
} from './official-quota'
import {
  DEFAULT_SETTINGS,
  formatOfficialQuotaSummary,
  isValidEmail,
  maskEmail,
  maskToken,
  normalizeCarpoolCode,
  normalizeDashboardPool,
  normalizeDashboardWindow,
  normalizeDisplayMode,
  normalizeEmail,
  normalizeServerUrl,
  normalizeSettings,
  PLUGIN_VERSION,
  STATUS_BAR_ITEM_ID,
  STORAGE_AUTH_KEY,
  STORAGE_PANEL_PREFS_KEY,
  type AccountMatchState,
  type ConnectionState,
  type DashboardPool,
  type DashboardResponse,
  type DashboardWindow,
  type DisplayMode,
  type FetchDashboardInput,
  type MemberTelegramPrefsInput,
  type OfficialQuotaWire,
  type PluginSettings,
  type SaveSettingsInput,
  type SetDisplayModeInput,
  type SyncOfficialQuotaResult,
  type WorkerStatusSnapshot
} from './protocol'
import {
  defaultSourceRoots,
  discoverTranscripts,
  sanitizeUsageForUpload,
  scanFileIncremental,
  type LocalUsageRecord,
  type SourceRoot
} from './scanner'
import { LocalStateStore } from './state-store'

/** Orca panels.post 单条上限 256 KiB，预留安全余量避免丢包警告。 */
export const MAX_BROADCAST_SNAPSHOT_BYTES = 240 * 1024
const USAGE_BATCH_LIMIT = 200
const DASHBOARD_CACHE_TTL_MS = 5_000
const STATUS_BAR_DASHBOARD_TTL_MS = 45_000
const DEFAULT_OFFICIAL_QUOTA_INTERVAL_MS = 30 * 60 * 1000

/** 缓存在 storage:own 中的设备凭据与车队绑定信息（绝不保存明文拼车码，仅存哈希指纹）。 */
export interface CachedAuthRecord {
  serverUrl: string
  email: string
  carpoolCodeHash: string
  deviceToken: string
  tokenPrefix: string
  carpoolName: string
  memberName: string
  memberEmail: string
  memberRole: string
  strictAccountMatch: boolean
  boundAccounts: string[]
  remoteConfigSyncedAt: string
}

export interface WorkerDependencies {
  transport?: HttpTransport
  sourceRoots?: SourceRoot[]
  appStoragePath?: string
  stateFilePath?: string
  tzOffsetMinutes?: number
  nowMs?: () => number
  deviceId?: string
  officialQuotaRunner?: OfficialQuotaRunner
  officialQuotaIntervalMs?: number
  /** 测试环境可设为 false 以手动驱动同步周期。 */
  autoStartBackground?: boolean
  /** 测试环境可覆写后台轮询毫秒间隔（未传则按 settings.syncIntervalSec * 1000）。 */
  pollIntervalMsOverride?: number
}

let activeCleanup: (() => void) | null = null

export function hashCarpoolCodeFingerprint(code: string): string {
  const norm = normalizeCarpoolCode(code)
  if (!norm) return ''
  return crypto.createHash('sha256').update(norm, 'utf8').digest('hex')
}

function emptyAuthRecord(): CachedAuthRecord {
  return {
    serverUrl: '',
    email: '',
    carpoolCodeHash: '',
    deviceToken: '',
    tokenPrefix: '',
    carpoolName: '',
    memberName: '',
    memberEmail: '',
    memberRole: '',
    strictAccountMatch: true,
    boundAccounts: [],
    remoteConfigSyncedAt: ''
  }
}

function parseCachedAuth(raw: unknown): CachedAuthRecord {
  const base = emptyAuthRecord()
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return base
  const obj = raw as Record<string, unknown>
  return {
    serverUrl: typeof obj.serverUrl === 'string' ? normalizeServerUrl(obj.serverUrl) : '',
    email: typeof obj.email === 'string' ? normalizeEmail(obj.email) : '',
    carpoolCodeHash: typeof obj.carpoolCodeHash === 'string' ? obj.carpoolCodeHash : '',
    deviceToken: typeof obj.deviceToken === 'string' ? obj.deviceToken.trim() : '',
    tokenPrefix: typeof obj.tokenPrefix === 'string' ? obj.tokenPrefix : '',
    carpoolName: typeof obj.carpoolName === 'string' ? obj.carpoolName : '',
    memberName: typeof obj.memberName === 'string' ? obj.memberName : '',
    memberEmail: typeof obj.memberEmail === 'string' ? normalizeEmail(obj.memberEmail) : '',
    memberRole: typeof obj.memberRole === 'string' ? obj.memberRole : '',
    strictAccountMatch:
      typeof obj.strictAccountMatch === 'boolean' ? obj.strictAccountMatch : true,
    boundAccounts: Array.isArray(obj.boundAccounts)
      ? obj.boundAccounts.filter((x): x is string => typeof x === 'string').map(normalizeEmail)
      : [],
    remoteConfigSyncedAt:
      typeof obj.remoteConfigSyncedAt === 'string' ? obj.remoteConfigSyncedAt : ''
  }
}

/** 构造严格小于 240 KiB 的广播快照，确保永不触发 Orca panels.post 256 KiB 限制。 */
export function buildBroadcastSnapshot(snapshot: WorkerStatusSnapshot): WorkerStatusSnapshot {
  const serialized = JSON.stringify(snapshot)
  if (Buffer.byteLength(serialized, 'utf8') <= MAX_BROADCAST_SNAPSHOT_BYTES) {
    return snapshot
  }
  if (!snapshot.dashboard) return snapshot
  const compactDashboard: DashboardResponse = {
    ...snapshot.dashboard,
    models: snapshot.dashboard.models?.slice(0, 12),
    members: snapshot.dashboard.members.map((m) => ({
      ...m,
      models: m.models?.slice(0, 4)
    }))
  }
  const compact: WorkerStatusSnapshot = {
    ...snapshot,
    dashboard: compactDashboard
  }
  if (Buffer.byteLength(JSON.stringify(compact), 'utf8') <= MAX_BROADCAST_SNAPSHOT_BYTES) {
    return compact
  }
  return {
    ...compact,
    dashboard: {
      ...compactDashboard,
      models: [],
      members: compactDashboard.members.map((m) => ({ ...m, models: [] }))
    }
  }
}

function formatIsoNow(nowMs: () => number): string {
  return new Date(nowMs()).toISOString().replace(/\.\d{3}Z$/, 'Z')
}

function resolveAgentOs(): string {
  const goOs =
    process.platform === 'win32'
      ? 'windows'
      : process.platform === 'darwin'
        ? 'darwin'
        : process.platform
  const goArch = process.arch === 'x64' ? 'amd64' : process.arch
  return `${goOs}/${goArch}`
}

/** 根据 7 天看板与连接状态构造底部状态栏更新载荷。 */
export function buildStatusBarUpdate(params: {
  enabled: boolean
  connectionStatus: ConnectionState
  paused: boolean
  memberEmail: string
  dashboard7d: DashboardResponse | null
}): {
  id: string
  visible: boolean
  text?: string
  icon?: 'gauge'
  tone?: 'neutral' | 'accent' | 'success' | 'warning' | 'danger'
  tooltip?: string
} {
  if (!params.enabled) {
    return { id: STATUS_BAR_ITEM_ID, visible: false }
  }
  if (params.connectionStatus === 'unconfigured') {
    return {
      id: STATUS_BAR_ITEM_ID,
      visible: true,
      icon: 'gauge',
      text: 'AGY 未配置',
      tone: 'neutral',
      tooltip: 'AGY Quota：点击打开面板，填写服务端地址、拼车码与邮箱即可自动上车'
    }
  }
  if (params.paused) {
    return {
      id: STATUS_BAR_ITEM_ID,
      visible: true,
      icon: 'gauge',
      text: 'AGY 已暂停',
      tone: 'warning',
      tooltip: 'AGY Quota：当前已暂停上报，仅维持状态心跳'
    }
  }
  if (params.connectionStatus === 'error') {
    return {
      id: STATUS_BAR_ITEM_ID,
      visible: true,
      icon: 'gauge',
      text: 'AGY 异常',
      tone: 'danger',
      tooltip: 'AGY Quota：连接或同步异常，点击打开面板查看详情'
    }
  }

  const members = params.dashboard7d?.members ?? []
  const selfCard =
    members.find((m) => m.is_self) ??
    (params.memberEmail
      ? members.find((m) => normalizeEmail(m.email ?? '') === normalizeEmail(params.memberEmail))
      : undefined)

  if (!selfCard) {
    return {
      id: STATUS_BAR_ITEM_ID,
      visible: true,
      icon: 'gauge',
      text: 'AGY 7d --',
      tone: 'neutral',
      tooltip: 'AGY Quota：已连接，正在等待 7 天配额数据同步'
    }
  }

  const pct =
    typeof selfCard.effective_used_pct === 'number' && Number.isFinite(selfCard.effective_used_pct)
      ? selfCard.effective_used_pct
      : Number.isFinite(selfCard.quota_usage_pct)
        ? selfCard.quota_usage_pct
        : 0
  const cap =
    typeof selfCard.effective_cap_usd === 'number' &&
    Number.isFinite(selfCard.effective_cap_usd) &&
    selfCard.effective_cap_usd > 0
      ? selfCard.effective_cap_usd
      : selfCard.quota_cap_usd
  const teamPct = Number.isFinite(selfCard.team_share_pct) ? selfCard.team_share_pct : 0
  const tone: 'neutral' | 'warning' | 'danger' =
    selfCard.quota_status === 'over' || pct >= 95
      ? 'danger'
      : selfCard.quota_status === 'warn' || pct >= 75
        ? 'warning'
        : 'neutral'

  return {
    id: STATUS_BAR_ITEM_ID,
    visible: true,
    icon: 'gauge',
    text: `AGY 7d ${pct.toFixed(0)}%`,
    tone,
    tooltip: `AGY Quota (7d)：个人配额进度 ${pct.toFixed(1)}% ($${selfCard.cost_usd.toFixed(2)}/$${cap.toFixed(2)}) · 占全队 ${teamPct.toFixed(1)}%`
  }
}

/** 构造 Worker 激活函数（支持依赖注入用于单元测试）。 */
export function createWorkerActivation(deps: WorkerDependencies = {}) {
  return async function activate(orca: OrcaWorkerApi): Promise<void> {
    if (activeCleanup) {
      activeCleanup()
      activeCleanup = null
    }

    const nowMs = deps.nowMs ?? (() => Date.now())
    const deviceId =
      typeof deps.deviceId === 'string' && deps.deviceId.trim()
        ? deps.deviceId.trim().toLowerCase()
        : computeDeviceID()
    const apiClient = new QuotaApiClient(deps.transport ?? defaultHttpTransport)
    const officialQuotaRunner = deps.officialQuotaRunner ?? defaultOfficialQuotaRunner
    const officialQuotaIntervalMs =
      deps.officialQuotaIntervalMs && deps.officialQuotaIntervalMs > 0
        ? deps.officialQuotaIntervalMs
        : DEFAULT_OFFICIAL_QUOTA_INTERVAL_MS
    let lastOfficialQuotaAttemptMs = 0
    let officialHasNewUsage = false
    const sourceRoots = deps.sourceRoots ?? defaultSourceRoots()
    const accountResolver = new AccountResolver({
      appStoragePath: deps.appStoragePath,
      tzOffsetMinutes: deps.tzOffsetMinutes,
      nowMs
    })
    const stateStore = new LocalStateStore(deps.stateFilePath)

    let settings: PluginSettings = { ...DEFAULT_SETTINGS }
    let auth: CachedAuthRecord = emptyAuthRecord()
    let lastPersistedAuthJson = ''
    let lastPersistedPanelPrefsJson = ''
    let connectionStatus: ConnectionState = 'unconfigured'
    let lastError = ''
    let lastScanAt = ''
    let lastSyncAt = ''
    let lastDashboardAt = ''
    let lastDashboardFetchedAt: number | null = null
    let lastDashboardFetchedWindow: DashboardWindow | null = null
    let lastDashboardFetchedPool: DashboardPool | null = null
    let lastDashboard7dAtMs = 0
    let filesDiscovered = 0
    let dashboard: DashboardResponse | null = null
    let dashboard7d: DashboardResponse | null = null
    let dashboardWindow: DashboardWindow = '7d'
    let dashboardPool: DashboardPool = 'all'
    let dashboardDisplayMode: DisplayMode = 'remaining'
    let dashboardError = ''

    interface SyncCycleOptions {
      fetchDashboard?: boolean
      onlyIfMissingDashboard?: boolean
      forceRejoin?: boolean
      /** 已有同步周期在执行时，是否合并标记为需要立即补跑一轮完整同步。 */
      rerunIfInFlight?: boolean
    }

    let syncInFlight: Promise<void> | null = null
    let pendingFollowUpOptions: { fetchDashboard: boolean; forceRejoin: boolean } | null = null
    let pendingFollowUpPromise: Promise<void> | null = null
    let resolvePendingFollowUp: (() => void) | null = null
    let dashboardRefreshInFlight: { key: string; promise: Promise<void> } | null = null
    let pollTimer: ReturnType<typeof setInterval> | null = null
    let disposed = false
    let suppressSettingsEventCount = 0
    const disposables: Array<{ dispose(): void }> = []

    async function loadInitialFromHost(): Promise<void> {
      try {
        const rawSettings = await orca.settings.get()
        settings = normalizeSettings(rawSettings)
      } catch {
        settings = { ...DEFAULT_SETTINGS }
      }

      try {
        const storedAuth = await orca.storage.get(STORAGE_AUTH_KEY)
        auth = parseCachedAuth(storedAuth)
        if (storedAuth && typeof storedAuth === 'object' && !Array.isArray(storedAuth)) {
          lastPersistedAuthJson = JSON.stringify(auth)
        }
      } catch {
        auth = emptyAuthRecord()
      }

      try {
        const rawPrefs = await orca.storage.get(STORAGE_PANEL_PREFS_KEY)
        if (rawPrefs && typeof rawPrefs === 'object' && !Array.isArray(rawPrefs)) {
          const prefs = rawPrefs as Record<string, unknown>
          dashboardWindow = normalizeDashboardWindow(prefs.window)
          dashboardPool = normalizeDashboardPool(prefs.pool)
          dashboardDisplayMode = normalizeDisplayMode(prefs.displayMode)
        }
      } catch {
        // 使用默认 7d / all / remaining
      }
      // 无论本地是否曾落盘偏好，都将初始默认值记为已持久化基线，避免默认 7d/all/remaining 自动轮询产生多余刷盘
      lastPersistedPanelPrefsJson = JSON.stringify({
        window: dashboardWindow,
        pool: dashboardPool,
        displayMode: dashboardDisplayMode
      })

      if (hasCompleteCoreSettings(settings)) {
        connectionStatus = auth.deviceToken ? 'connected' : 'connecting'
      } else {
        connectionStatus = 'unconfigured'
      }
    }

    function hasCompleteCoreSettings(s: PluginSettings): boolean {
      return Boolean(s.serverUrl && s.carpoolCode && s.email && isValidEmail(s.email))
    }

    function getEffectiveBoundAccounts(): string[] {
      const configuredEmail = normalizeEmail(settings.email)
      if (configuredEmail) return [configuredEmail]
      if (auth.memberEmail) return [auth.memberEmail]
      return auth.boundAccounts
    }

    function computeAccountMatchState(): {
      masked: string
      source: string
      matchStatus: AccountMatchState
    } {
      const detected = accountResolver.currentAccount()
      const bound = getEffectiveBoundAccounts()
      if (bound.length === 0) {
        return {
          masked: detected.masked,
          source: detected.source,
          matchStatus: 'unconfigured'
        }
      }
      if (!detected.email) {
        return {
          masked: '',
          source: detected.source,
          matchStatus: 'unidentified'
        }
      }
      const matched = matchesBoundAccounts(detected.email, bound, auth.strictAccountMatch)
      return {
        // 隐私保护：仅在匹配当前绑定邮箱时展示脱敏邮箱，绝不向面板或服务端泄露其他私人邮箱
        masked: matched ? maskEmail(detected.email) : '',
        source: detected.source,
        matchStatus: matched ? 'matched' : 'mismatched'
      }
    }

    function buildSnapshot(): WorkerStatusSnapshot {
      const stats = stateStore.getStats()
      return {
        settings: { ...settings },
        connection: {
          status: connectionStatus,
          error: lastError,
          serverUrl: settings.serverUrl || auth.serverUrl,
          carpoolName: auth.carpoolName,
          memberName: auth.memberName,
          memberEmail: auth.memberEmail || settings.email,
          memberRole: auth.memberRole,
          tokenPrefix: auth.tokenPrefix,
          strictAccountMatch: auth.strictAccountMatch,
          paused: settings.paused,
          lastScanAt,
          lastSyncAt,
          lastDashboardAt
        },
        detectedAccount: computeAccountMatchState(),
        stats: {
          filesDiscovered,
          pendingUsage: stats.pendingUsage,
          syncedUsageTotal: stats.syncedUsageTotal,
          filteredCount: stats.filteredCount
        },
        dashboard,
        dashboardWindow,
        dashboardPool,
        displayMode: dashboardDisplayMode,
        dashboardError
      }
    }

    function broadcastState(): void {
      if (disposed) return
      try {
        const compact = buildBroadcastSnapshot(buildSnapshot())
        orca.panels.post('quota.state', compact as unknown as JsonValue)
      } catch {
        // 忽略广播异常，不影响后台同步
      }
    }

    async function persistAuth(): Promise<void> {
      const serialized = JSON.stringify(auth)
      if (serialized === lastPersistedAuthJson) {
        return
      }
      try {
        await orca.storage.set(STORAGE_AUTH_KEY, auth as unknown as JsonValue)
        lastPersistedAuthJson = serialized
      } catch {
        // 忽略临时存储错误
      }
    }

    async function persistPanelPrefs(
      win: DashboardWindow,
      pool: DashboardPool,
      displayMode: DisplayMode = dashboardDisplayMode
    ): Promise<void> {
      const payload = { window: win, pool, displayMode }
      const serialized = JSON.stringify(payload)
      if (serialized === lastPersistedPanelPrefsJson) {
        return
      }
      try {
        await orca.storage.set(STORAGE_PANEL_PREFS_KEY, payload)
        lastPersistedPanelPrefsJson = serialized
      } catch {
        // 忽略偏好持久化异常
      }
    }

    async function updateStatusBar(): Promise<void> {
      if (disposed) return
      if (!orca.host.has('statusBar.update')) return
      const payload = buildStatusBarUpdate({
        enabled: settings.statusBarEnabled,
        connectionStatus,
        paused: settings.paused,
        memberEmail: auth.memberEmail || settings.email,
        dashboard7d
      })
      try {
        await orca.host.call('statusBar.update', payload)
      } catch {
        // 状态栏更新失败不影响主同步链路
      }
    }

    /** 确保具备与当前 3 参数一致的有效 device_token；参数变更时自动重新 join。 */
    async function ensureJoined(forceRejoin = false): Promise<boolean> {
      const { serverUrl, carpoolCode, email } = settings
      if (!serverUrl || !carpoolCode || !email) {
        connectionStatus = 'unconfigured'
        lastError = ''
        return false
      }
      if (!isValidEmail(email)) {
        connectionStatus = 'error'
        lastError = '请输入有效的 Google 邮箱（例如 alice@gmail.com）'
        return false
      }

      const codeHash = hashCarpoolCodeFingerprint(carpoolCode)
      const identityChanged =
        auth.serverUrl !== serverUrl || auth.email !== email
      const needsJoin =
        forceRejoin ||
        !auth.deviceToken ||
        identityChanged ||
        auth.carpoolCodeHash !== codeHash

      if (!needsJoin) {
        return true
      }

      connectionStatus = 'connecting'
      lastError = ''
      broadcastState()

      const joinRes = await apiClient.joinCarpool(serverUrl, carpoolCode, email, deviceId)
      const resolvedEmail = normalizeEmail(joinRes.member.email || email)
      const prevServer = auth.serverUrl
      const prevEmail = auth.email

      auth = {
        serverUrl,
        email,
        carpoolCodeHash: codeHash,
        deviceToken: joinRes.device_token.trim(),
        tokenPrefix: maskToken(joinRes.device_token),
        carpoolName: joinRes.carpool.name || '',
        memberName: joinRes.member.name || '',
        memberEmail: resolvedEmail,
        memberRole: joinRes.member.role || 'member',
        strictAccountMatch:
          typeof joinRes.carpool.strict_account_match === 'boolean'
            ? joinRes.carpool.strict_account_match
            : true,
        boundAccounts: resolvedEmail ? [resolvedEmail] : [],
        remoteConfigSyncedAt: ''
      }
      await persistAuth()

      // 切换服务端或成员邮箱时，清空本地同步偏移以便按新身份重新扫描过滤
      if (prevServer && (prevServer !== serverUrl || prevEmail !== email)) {
        accountResolver.clearCache()
        stateStore.resetForRescan(true)
        stateStore.save()
        dashboard = null
        dashboard7d = null
        lastDashboardFetchedAt = null
        lastDashboardFetchedWindow = null
        lastDashboardFetchedPool = null
      }
      return true
    }

    /** 拉取服务端车队配置，同步严格过滤开关与成员备注。 */
    async function pullRemoteConfig(): Promise<void> {
      const cfg = await apiClient.fetchAgentConfig(auth.serverUrl, auth.deviceToken)
      const prevStrict = auth.strictAccountMatch
      const prevBound = auth.boundAccounts.join(',')
      const nextEmail = normalizeEmail(cfg.member_email || auth.memberEmail || settings.email)
      const nextBound = nextEmail
        ? [nextEmail]
        : (cfg.bound_accounts ?? []).map(normalizeEmail).filter(Boolean)

      const nextCarpoolName = cfg.carpool_name || auth.carpoolName
      const nextMemberName = cfg.member_name || auth.memberName
      const nextMemberRole = cfg.member_role || auth.memberRole
      const nextStrict = Boolean(cfg.strict_account_match)
      const authChanged =
        nextCarpoolName !== auth.carpoolName ||
        nextMemberName !== auth.memberName ||
        nextEmail !== auth.memberEmail ||
        nextMemberRole !== auth.memberRole ||
        nextStrict !== auth.strictAccountMatch ||
        nextBound.join(',') !== prevBound

      if (authChanged) {
        auth = {
          ...auth,
          carpoolName: nextCarpoolName,
          memberName: nextMemberName,
          memberEmail: nextEmail,
          memberRole: nextMemberRole,
          strictAccountMatch: nextStrict,
          boundAccounts: nextBound,
          remoteConfigSyncedAt: formatIsoNow(nowMs)
        }
      }
      await persistAuth()

      if (prevStrict !== nextStrict || prevBound !== nextBound.join(',')) {
        stateStore.resetForRescan(false)
        stateStore.save()
      }
    }

    /** 只读增量扫描 3 个默认 AGY / Orca 目录并按当前绑定邮箱过滤入队。 */
    function scanLocalLogs(): void {
      accountResolver.refresh(sourceRoots)
      const { files } = discoverTranscripts(sourceRoots)
      filesDiscovered = files.length

      const boundAccounts = getEffectiveBoundAccounts()
      const strict = auth.strictAccountMatch

      for (const file of files) {
        const prev = stateStore.getFileOffset(file.path)
        if (file.size === prev.offset) {
          continue
        }
        try {
          const scanned = scanFileIncremental(file.path, prev.offset, prev.lastModel)
          const usageWithAccount: LocalUsageRecord[] = scanned.usageRecords.map((rec) => ({
            ...rec,
            accountEmail: accountResolver.resolveAccountForTimeString(
              file.sourceKind,
              file.path,
              rec.created_at
            )
          }))
          stateStore.enqueueScannedRecords(usageWithAccount, boundAccounts, strict)
          if (usageWithAccount.length > 0) {
            officialHasNewUsage = true
          }
          stateStore.setFileOffset(file.path, scanned.newOffset, scanned.lastModel)
        } catch {
          // 单文件读取异常跳过，不影响其余日志文件扫描
        }
      }

      lastScanAt = formatIsoNow(nowMs)
      stateStore.saveIfDirty()
    }

    /** 仅在用户显式开启 syncOfficialQuota=true 时，按 ≥30 分钟且仅首次或有新增本地用量时只读采集 `agy usage --json`，并严格防串号校验。 */
    async function collectOfficialQuotasIfDue(
      boundAccounts: readonly string[]
    ): Promise<OfficialQuotaWire[]> {
      if (!settings.syncOfficialQuota) return []
      if (boundAccounts.length === 0) return []
      const now = nowMs()
      const isFirst = lastOfficialQuotaAttemptMs === 0
      if (!isFirst) {
        if (now - lastOfficialQuotaAttemptMs < officialQuotaIntervalMs) {
          return []
        }
        if (!officialHasNewUsage) {
          return []
        }
      }
      lastOfficialQuotaAttemptMs = now
      officialHasNewUsage = false

      const preCli = accountResolver.cliAccountEmail()
      if (preCli && !matchesBoundAccounts(preCli, boundAccounts, true)) {
        return []
      }

      const records = await collectOfficialQuotas(officialQuotaRunner, now)
      if (records.length === 0) return []

      accountResolver.refresh(sourceRoots)
      const postCli = accountResolver.cliAccountEmail()
      if (!postCli || !matchesBoundAccounts(postCli, boundAccounts, true)) {
        return []
      }
      return records
    }

    /** 批量幂等上报待传队列（或暂停状态心跳），返回本次成功上传的新 usage 条数。 */
    async function uploadPendingBatches(): Promise<number> {
      const boundAccounts = getEffectiveBoundAccounts()
      const strict = auth.strictAccountMatch
      const detected = accountResolver.currentAccount()
      const detectedMatch =
        boundAccounts.length > 0
          ? matchesBoundAccounts(detected.email, boundAccounts, strict)
          : undefined
      const matchedMask =
        detectedMatch && detected.email ? maskEmail(detected.email) : undefined

      const agentVersion = `orca-plugin/${PLUGIN_VERSION}`
      const agentOs = resolveAgentOs()

      if (settings.paused) {
        const stats = stateStore.getStats()
        const resp = await apiClient.postIngest(auth.serverUrl, auth.deviceToken, {
          agent_version: agentVersion,
          agent_os: agentOs,
          device_id: deviceId,
          usage: [],
          detected_account_match: detectedMatch,
          matched_account_mask: matchedMask,
          filtered_count: stats.filteredCount,
          paused: true
        })
        if (resp.member_name) auth.memberName = resp.member_name
        if (resp.carpool_name) auth.carpoolName = resp.carpool_name
        lastSyncAt = formatIsoNow(nowMs)
        return 0
      }

      const officialQuotas = await collectOfficialQuotasIfDue(boundAccounts)

      // 上传前二次防御性校验，确保绝不泄露任何非绑定账号记录
      stateStore.prunePendingByAccountFilter(boundAccounts, strict)
      let sentAtLeastOnce = false
      let uploaded = 0

      while (true) {
        const batch = stateStore.peekPendingBatch(USAGE_BATCH_LIMIT)
        if (batch.usage.length === 0 && sentAtLeastOnce) {
          break
        }
        const stats = stateStore.getStats()
        const usagePayload = batch.usage.map((item) => sanitizeUsageForUpload(item.record))

        const resp = await apiClient.postIngest(auth.serverUrl, auth.deviceToken, {
          agent_version: agentVersion,
          agent_os: agentOs,
          device_id: deviceId,
          usage: usagePayload,
          official_quotas: !sentAtLeastOnce && officialQuotas.length > 0 ? officialQuotas : undefined,
          detected_account_match: detectedMatch,
          matched_account_mask: matchedMask,
          filtered_count: stats.filteredCount,
          paused: false
        })

        stateStore.markBatchSynced(batch.usage.map((item) => item.key))
        stateStore.saveIfDirty()

        if (batch.usage.length > 0) {
          const inserted =
            typeof resp.usage_inserted === 'number' && Number.isFinite(resp.usage_inserted)
              ? Math.max(0, resp.usage_inserted)
              : batch.usage.length
          uploaded += inserted
        }

        if (resp.member_name) auth.memberName = resp.member_name
        if (resp.carpool_name) auth.carpoolName = resp.carpool_name
        lastSyncAt = formatIsoNow(nowMs)
        sentAtLeastOnce = true

        if (batch.usage.length < USAGE_BATCH_LIMIT) {
          break
        }
      }

      return uploaded
    }

    function isDashboardStale(win: DashboardWindow, pool: DashboardPool): boolean {
      if (!dashboard || lastDashboardFetchedAt === null) return true
      if (nowMs() - lastDashboardFetchedAt >= DASHBOARD_CACHE_TTL_MS) return true
      if (lastDashboardFetchedWindow !== win || lastDashboardFetchedPool !== pool) return true
      return false
    }

    async function refreshDashboardInternal(
      win: DashboardWindow,
      pool: DashboardPool
    ): Promise<void> {
      if (!auth.serverUrl || !auth.deviceToken || disposed) return
      const key = `${win}|${pool}`
      if (dashboardRefreshInFlight && dashboardRefreshInFlight.key === key) {
        await dashboardRefreshInFlight.promise
        return
      }

      const task = (async () => {
        try {
          const data = await apiClient.fetchDashboard(auth.serverUrl, auth.deviceToken, win, pool)
          if (disposed) return
          const fetchedAt = nowMs()
          if (win === '7d' && pool === 'all') {
            dashboard7d = data
            lastDashboard7dAtMs = fetchedAt
          }
          if (data.carpool?.name) auth.carpoolName = data.carpool.name
          if (data.current_member?.name) auth.memberName = data.current_member.name
          // 仅当结果仍匹配当前选中筛选时写回主看板，避免慢请求覆盖新切换的筛选
          if (win === dashboardWindow && pool === dashboardPool) {
            dashboard = data
            dashboardError = ''
            lastDashboardAt = formatIsoNow(() => fetchedAt)
            lastDashboardFetchedAt = fetchedAt
            lastDashboardFetchedWindow = win
            lastDashboardFetchedPool = pool
          }
        } catch (err) {
          if (disposed) return
          if (win === dashboardWindow && pool === dashboardPool) {
            dashboardError = err instanceof Error ? err.message : '加载全队看板失败'
          }
        }
      })()

      dashboardRefreshInFlight = { key, promise: task }
      try {
        await task
      } finally {
        if (dashboardRefreshInFlight?.promise === task) {
          dashboardRefreshInFlight = null
        }
      }
    }

    async function triggerBackgroundDashboardRefresh(
      win: DashboardWindow,
      pool: DashboardPool
    ): Promise<void> {
      await refreshDashboardInternal(win, pool)
      if (disposed) return
      await updateStatusBar()
      broadcastState()
    }

    async function refresh7dForStatusBarIfNeeded(): Promise<void> {
      if (!settings.statusBarEnabled || !auth.serverUrl || !auth.deviceToken) return
      if (nowMs() - lastDashboard7dAtMs < STATUS_BAR_DASHBOARD_TTL_MS && dashboard7d) return
      try {
        dashboard7d = await apiClient.fetchDashboard(auth.serverUrl, auth.deviceToken, '7d', 'all')
        const fetchedAt = nowMs()
        lastDashboard7dAtMs = fetchedAt
        if (dashboardWindow === '7d' && dashboardPool === 'all') {
          dashboard = dashboard7d
          lastDashboardAt = formatIsoNow(() => fetchedAt)
          lastDashboardFetchedAt = fetchedAt
          lastDashboardFetchedWindow = '7d'
          lastDashboardFetchedPool = 'all'
          dashboardError = ''
        }
      } catch {
        // 状态栏辅助刷新失败静默忽略
      }
    }

    async function executeSingleSyncCycle(options?: SyncCycleOptions): Promise<void> {
      try {
        const ready = await ensureJoined(Boolean(options?.forceRejoin))
        if (!ready) {
          // 未配置时仍刷新一次本机账号检测，方便面板展示状态
          accountResolver.refresh(sourceRoots)
          const { files } = discoverTranscripts(sourceRoots)
          filesDiscovered = files.length
          await updateStatusBar()
          broadcastState()
          return
        }

        try {
          await pullRemoteConfig()
        } catch (err) {
          // 若旧设备 Token 失效（401），尝试用当前拼车码自动重新上车一次
          if (err instanceof ApiError && err.status === 401 && settings.carpoolCode) {
            await ensureJoined(true)
            await pullRemoteConfig()
          } else {
            throw err
          }
        }

        scanLocalLogs()
        const uploaded = await uploadPendingBatches()

        connectionStatus = 'connected'
        lastError = ''

        // 首次自动上车、显式要求、尚无缓存，或本次成功上传新 usage 且距上次拉取超 5s 时顺带刷新看板
        const shouldRefreshForNewUpload =
          uploaded > 0 &&
          (lastDashboardFetchedAt === null ||
            nowMs() - lastDashboardFetchedAt >= DASHBOARD_CACHE_TTL_MS)

        if (options?.fetchDashboard || !dashboard || shouldRefreshForNewUpload) {
          await refreshDashboardInternal(dashboardWindow, dashboardPool)
        } else {
          await refresh7dForStatusBarIfNeeded()
        }
      } catch (err) {
        // 即使远端断网，也保证本机增量扫描照常入队缓存，待网络恢复后自动补传
        try {
          scanLocalLogs()
        } catch {
          // 忽略扫描异常
        }
        connectionStatus = hasCompleteCoreSettings(settings) ? 'error' : 'unconfigured'
        lastError = err instanceof Error ? err.message : String(err)
        orca.log(`同步失败: ${lastError}`)
      } finally {
        await updateStatusBar()
        broadcastState()
      }
    }

    async function runSyncCycle(options?: SyncCycleOptions): Promise<void> {
      if (disposed) return
      if (syncInFlight) {
        if (options?.rerunIfInFlight) {
          // 并发手动同步/配置变更不丢弃：合并为 1 次补跑，待当前周期结束后立即执行
          if (!pendingFollowUpOptions) {
            pendingFollowUpOptions = {
              fetchDashboard: Boolean(options.fetchDashboard),
              forceRejoin: Boolean(options.forceRejoin)
            }
            pendingFollowUpPromise = new Promise<void>((resolve) => {
              resolvePendingFollowUp = resolve
            })
          } else {
            pendingFollowUpOptions.fetchDashboard =
              pendingFollowUpOptions.fetchDashboard || Boolean(options.fetchDashboard)
            pendingFollowUpOptions.forceRejoin =
              pendingFollowUpOptions.forceRejoin || Boolean(options.forceRejoin)
          }
          await pendingFollowUpPromise
          return
        }

        await syncInFlight
        const shouldFetchAfter =
          !disposed &&
          auth.deviceToken &&
          (options?.onlyIfMissingDashboard ? !dashboard : Boolean(options?.fetchDashboard || !dashboard))
        if (shouldFetchAfter) {
          await refreshDashboardInternal(dashboardWindow, dashboardPool)
          await updateStatusBar()
          broadcastState()
        }
        return
      }

      const runLoop = async () => {
        let currentOpts: SyncCycleOptions = options ?? {}
        let currentResolveFollowUp: (() => void) | null = null

        while (!disposed) {
          try {
            await executeSingleSyncCycle(currentOpts)
          } finally {
            if (currentResolveFollowUp) {
              const done = currentResolveFollowUp
              currentResolveFollowUp = null
              done()
            }
          }

          if (!disposed && pendingFollowUpOptions) {
            const nextOpts = pendingFollowUpOptions
            const nextResolve = resolvePendingFollowUp
            pendingFollowUpOptions = null
            pendingFollowUpPromise = null
            resolvePendingFollowUp = null
            currentOpts = {
              fetchDashboard: nextOpts.fetchDashboard,
              forceRejoin: nextOpts.forceRejoin
            }
            currentResolveFollowUp = nextResolve
            continue
          }
          break
        }

        if (resolvePendingFollowUp) {
          const done = resolvePendingFollowUp
          pendingFollowUpOptions = null
          pendingFollowUpPromise = null
          resolvePendingFollowUp = null
          done()
        }
      }

      syncInFlight = runLoop()
      try {
        await syncInFlight
      } finally {
        syncInFlight = null
      }
    }

    function restartPollTimer(): void {
      if (pollTimer) {
        clearInterval(pollTimer)
        pollTimer = null
      }
      if (disposed || deps.autoStartBackground === false) return
      const intervalMs =
        typeof deps.pollIntervalMsOverride === 'number' && deps.pollIntervalMsOverride > 0
          ? deps.pollIntervalMsOverride
          : Math.max(10, Math.min(300, settings.syncIntervalSec)) * 1000
      pollTimer = setInterval(() => {
        void runSyncCycle({ fetchDashboard: false })
      }, intervalMs)
      const handle = pollTimer as unknown as { unref?: () => void }
      handle.unref?.()
    }

    async function applySettingsUpdate(patch: SaveSettingsInput): Promise<WorkerStatusSnapshot> {
      const next = normalizeSettings({
        ...settings,
        ...patch
      })

      const prevInterval = settings.syncIntervalSec
      const prevStatusBar = settings.statusBarEnabled
      const prevOfficial = settings.syncOfficialQuota
      const prevCore = `${settings.serverUrl}|${settings.carpoolCode}|${settings.email}`
      const nextCore = `${next.serverUrl}|${next.carpoolCode}|${next.email}`
      const prevPaused = settings.paused

      settings = next

      if (!prevOfficial && next.syncOfficialQuota) {
        lastOfficialQuotaAttemptMs = 0
      }

      // 同步回 Orca 原生插件设置，保持面板配置与 Orca Settings 双向一致
      const entries: Array<[keyof PluginSettings, JsonValue]> = [
        ['serverUrl', next.serverUrl],
        ['carpoolCode', next.carpoolCode],
        ['email', next.email],
        ['syncIntervalSec', next.syncIntervalSec],
        ['paused', next.paused],
        ['statusBarEnabled', next.statusBarEnabled],
        ['syncOfficialQuota', next.syncOfficialQuota]
      ]
      suppressSettingsEventCount += entries.length
      for (const [k, v] of entries) {
        try {
          await orca.settings.set(k, v)
        } catch {
          suppressSettingsEventCount = Math.max(0, suppressSettingsEventCount - 1)
        }
      }

      if (prevInterval !== next.syncIntervalSec) {
        restartPollTimer()
      }
      if (prevStatusBar !== next.statusBarEnabled) {
        await updateStatusBar()
      }

      if (prevCore !== nextCore || prevPaused !== next.paused || !auth.deviceToken) {
        await runSyncCycle({ fetchDashboard: true, rerunIfInFlight: true })
      } else {
        broadcastState()
      }
      return buildBroadcastSnapshot(buildSnapshot())
    }

    await loadInitialFromHost()
    await updateStatusBar()

    // 注册面板 RPC 处理器（立即返回内存快照避免首屏阻塞，缓存缺失/过期(>=5s)/筛选不匹配时立刻异步刷新并广播）
    disposables.push(
      orca.panels.handle('quota.getState', async () => {
        if (hasCompleteCoreSettings(settings)) {
          if (auth.serverUrl && auth.deviceToken) {
            if (isDashboardStale(dashboardWindow, dashboardPool)) {
              void triggerBackgroundDashboardRefresh(dashboardWindow, dashboardPool)
            }
          } else if (!dashboard) {
            void runSyncCycle({ fetchDashboard: true, onlyIfMissingDashboard: true })
          }
        } else if (!lastScanAt && deps.autoStartBackground !== false) {
          void runSyncCycle({ fetchDashboard: true, onlyIfMissingDashboard: true })
        }
        return buildBroadcastSnapshot(buildSnapshot()) as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.saveSettings', async (input) => {
        const patch =
          input && typeof input === 'object' && !Array.isArray(input)
            ? (input as unknown as SaveSettingsInput)
            : {}
        const snap = await applySettingsUpdate(patch)
        return snap as unknown as JsonValue
      })
    )

    /** 手动单次只读执行 `agy usage --json` 并携带 official_quotas 立即上报服务端（仍严格防串号校验）。 */
    async function runManualOfficialQuotaSync(): Promise<SyncOfficialQuotaResult> {
      const makeResult = (
        ok: boolean,
        message: string,
        officialQuotas: OfficialQuotaWire[] = []
      ): SyncOfficialQuotaResult => ({
        ok,
        message,
        officialQuotas,
        snapshot: buildBroadcastSnapshot(buildSnapshot())
      })

      try {
        const ready = await ensureJoined(false)
        if (!ready || !auth.serverUrl || !auth.deviceToken) {
          return makeResult(false, '请先完成服务端地址、拼车码与邮箱配置并成功上车')
        }

        accountResolver.refresh(sourceRoots)
        const boundAccounts = getEffectiveBoundAccounts()
        if (boundAccounts.length === 0) {
          return makeResult(false, '未绑定个人 Google 邮箱，无法校验本机 agy CLI 账号归属')
        }

        const preCli = accountResolver.cliAccountEmail()
        if (preCli && !matchesBoundAccounts(preCli, boundAccounts, true)) {
          return makeResult(
            false,
            `当前本机 agy CLI 登录账号与绑定邮箱（${boundAccounts[0]}）不一致，为防串号已取消同步`
          )
        }

        const now = nowMs()
        const usingDefaultRunner = officialQuotaRunner === defaultOfficialQuotaRunner
        if (usingDefaultRunner && !resolveAgyBinaryPath()) {
          return makeResult(false, '未在本机找到 agy CLI，请先安装并登录 agy 后重试')
        }

        const records = await collectOfficialQuotas(officialQuotaRunner, now)
        if (records.length === 0) {
          return makeResult(false, '未能获取到有效的官方余量数据，请确认本机 agy CLI 已登录且网络正常')
        }

        accountResolver.refresh(sourceRoots)
        const postCli = accountResolver.cliAccountEmail()
        if (!postCli || !matchesBoundAccounts(postCli, boundAccounts, true)) {
          return makeResult(
            false,
            `未检测到与绑定邮箱（${boundAccounts[0]}）一致的本机 agy CLI 登录账号，为防串号已取消上报`
          )
        }

        const detected = accountResolver.currentAccount()
        const strict = auth.strictAccountMatch
        const detectedMatch = matchesBoundAccounts(detected.email, boundAccounts, strict)
        const matchedMask = detectedMatch && detected.email ? maskEmail(detected.email) : undefined
        const stats = stateStore.getStats()
        const payload = {
          agent_version: `orca-plugin/${PLUGIN_VERSION}`,
          agent_os: resolveAgentOs(),
          device_id: deviceId,
          usage: [],
          official_quotas: records,
          detected_account_match: detectedMatch,
          matched_account_mask: matchedMask,
          filtered_count: stats.filteredCount,
          paused: settings.paused
        }

        let resp
        try {
          resp = await apiClient.postIngest(auth.serverUrl, auth.deviceToken, payload)
        } catch (err) {
          if (err instanceof ApiError && err.status === 401 && settings.carpoolCode) {
            await ensureJoined(true)
            resp = await apiClient.postIngest(auth.serverUrl, auth.deviceToken, payload)
          } else {
            throw err
          }
        }

        if (resp.member_name) auth.memberName = resp.member_name
        if (resp.carpool_name) auth.carpoolName = resp.carpool_name
        lastOfficialQuotaAttemptMs = now
        officialHasNewUsage = false
        lastSyncAt = formatIsoNow(nowMs)
        connectionStatus = 'connected'
        lastError = ''

        await refreshDashboardInternal(dashboardWindow, dashboardPool)
        await updateStatusBar()
        broadcastState()

        return makeResult(true, formatOfficialQuotaSummary(records), records)
      } catch (err) {
        const msg = err instanceof Error ? err.message : '上传官方余量失败'
        return makeResult(false, msg)
      }
    }

    disposables.push(
      orca.panels.handle('quota.syncNow', async () => {
        await runSyncCycle({ fetchDashboard: true, rerunIfInFlight: true })
        return buildBroadcastSnapshot(buildSnapshot()) as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.syncOfficialQuota', async () => {
        const res = await runManualOfficialQuotaSync()
        return res as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.fetchDashboard', async (input) => {
        const req =
          input && typeof input === 'object' && !Array.isArray(input)
            ? (input as unknown as Partial<FetchDashboardInput>)
            : {}
        const win = normalizeDashboardWindow(req.window ?? dashboardWindow)
        const pool = normalizeDashboardPool(req.pool ?? dashboardPool)
        dashboardWindow = win
        dashboardPool = pool
        await persistPanelPrefs(win, pool, dashboardDisplayMode)
        if (auth.serverUrl && auth.deviceToken) {
          await refreshDashboardInternal(win, pool)
        } else if (hasCompleteCoreSettings(settings)) {
          await runSyncCycle({ fetchDashboard: true, rerunIfInFlight: true })
        }
        await updateStatusBar()
        const snap = buildBroadcastSnapshot(buildSnapshot())
        broadcastState()
        return snap as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.setDisplayMode', async (input) => {
        const req =
          input && typeof input === 'object' && !Array.isArray(input)
            ? (input as unknown as Partial<SetDisplayModeInput>)
            : {}
        const nextMode = normalizeDisplayMode(req.displayMode)
        dashboardDisplayMode = nextMode
        await persistPanelPrefs(dashboardWindow, dashboardPool, nextMode)
        const snap = buildBroadcastSnapshot(buildSnapshot())
        broadcastState()
        return snap as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.rescanAll', async () => {
        accountResolver.clearCache()
        stateStore.resetForRescan(false)
        stateStore.save()
        await runSyncCycle({ fetchDashboard: true, rerunIfInFlight: true })
        return buildBroadcastSnapshot(buildSnapshot()) as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.togglePaused', async (input) => {
        const obj =
          input && typeof input === 'object' && !Array.isArray(input)
            ? (input as Record<string, unknown>)
            : {}
        const nextPaused = typeof obj.paused === 'boolean' ? obj.paused : !settings.paused
        const snap = await applySettingsUpdate({ paused: nextPaused })
        return snap as unknown as JsonValue
      })
    )

    // 个人 Telegram 监控推送 RPC（使用当前设备 Bearer Token）
    const requireConnectedAuth = () => {
      if (!auth.serverUrl || !auth.deviceToken) {
        throw new Error('尚未连接车队，请先完成 3 参数配置并自动上车')
      }
      return { serverUrl: auth.serverUrl, token: auth.deviceToken }
    }

    disposables.push(
      orca.panels.handle('quota.tgGetStatus', async () => {
        const { serverUrl, token } = requireConnectedAuth()
        const res = await apiClient.getMemberTelegram(serverUrl, token)
        return res as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.tgCreateBindToken', async () => {
        const { serverUrl, token } = requireConnectedAuth()
        const res = await apiClient.createMemberTelegramBindToken(serverUrl, token)
        return res as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.tgUpdatePrefs', async (input) => {
        const { serverUrl, token } = requireConnectedAuth()
        const prefs =
          input && typeof input === 'object' && !Array.isArray(input)
            ? (input as unknown as MemberTelegramPrefsInput)
            : {}
        const res = await apiClient.updateMemberTelegramPrefs(serverUrl, token, prefs)
        return res as unknown as JsonValue
      })
    )

    disposables.push(
      orca.panels.handle('quota.tgUnbind', async () => {
        const { serverUrl, token } = requireConnectedAuth()
        const res = await apiClient.unbindMemberTelegram(serverUrl, token)
        return res as unknown as JsonValue
      })
    )

    // 注册命令
    disposables.push(
      orca.commands.register('agy-quota.syncNow', async () => {
        await runSyncCycle({ fetchDashboard: true, rerunIfInFlight: true })
        const stats = stateStore.getStats()
        if (connectionStatus === 'connected') {
          return `AGY Quota 同步完成：已累计上报 ${stats.syncedUsageTotal} 条，本地跳过 ${stats.filteredCount} 条。`
        }
        if (connectionStatus === 'unconfigured') {
          return 'AGY Quota 尚未配置服务端地址、拼车码与邮箱，请在右侧栏面板或插件设置中填写。'
        }
        return `AGY Quota 同步异常：${lastError || '请检查网络连接'}`
      })
    )

    disposables.push(
      orca.commands.register('agy-quota.open', async () => {
        await runSyncCycle({ fetchDashboard: true, rerunIfInFlight: true })
        return '已在右侧栏刷新 AGY Quota 看板状态。'
      })
    )

    // 监听用户在 Orca 原生 Settings 中修改插件配置
    disposables.push(
      orca.settings.onDidChange(() => {
        if (suppressSettingsEventCount > 0) {
          suppressSettingsEventCount -= 1
          return
        }
        void (async () => {
          try {
            const raw = await orca.settings.get()
            const next = normalizeSettings(raw)
            const intervalChanged = next.syncIntervalSec !== settings.syncIntervalSec
            const coreChanged =
              next.serverUrl !== settings.serverUrl ||
              next.carpoolCode !== settings.carpoolCode ||
              next.email !== settings.email
            const pausedChanged = next.paused !== settings.paused
            const statusBarChanged = next.statusBarEnabled !== settings.statusBarEnabled
            settings = next

            if (intervalChanged) restartPollTimer()
            if (statusBarChanged) await updateStatusBar()
            if (coreChanged || pausedChanged) {
              await runSyncCycle({ fetchDashboard: true, rerunIfInFlight: true })
            } else {
              broadcastState()
            }
          } catch {
            // 忽略监听读取异常
          }
        })()
      })
    )

    // 只要 Orca 启动即刻在后台开始定时扫描与上报（完全不依赖右侧栏面板是否打开）
    if (deps.autoStartBackground !== false) {
      restartPollTimer()
      void runSyncCycle({ fetchDashboard: false })
    }

    activeCleanup = () => {
      disposed = true
      if (pollTimer) {
        clearInterval(pollTimer)
        pollTimer = null
      }
      for (const d of disposables) {
        try {
          d.dispose()
        } catch {
          // 忽略清理异常
        }
      }
      stateStore.saveIfDirty()
    }
  }
}

export default createWorkerActivation()

export function deactivate(): void {
  if (activeCleanup) {
    activeCleanup()
    activeCleanup = null
  }
}
