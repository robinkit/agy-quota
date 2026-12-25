// 面板展示纯函数：金额/Token 格式化、进度条比例、表单校验与状态标签映射（无 DOM 依赖，便于单测）。
import {
  isValidEmail,
  normalizeCarpoolCode,
  normalizeDisplayMode,
  normalizeEmail,
  normalizeServerUrl,
  type AccountMatchState,
  type ConnectionState,
  type DashboardPool,
  type DashboardWindow,
  type DisplayMode,
  type MemberCard,
  type PluginSettings,
  type PoolSummary,
  type WorkerStatusSnapshot
} from './protocol.ts'

export const PANEL_POLL_INTERVAL_MS = 20_000
export const PANEL_VISIBILITY_THROTTLE_MS = 5_000

export const WINDOW_OPTIONS: ReadonlyArray<{ value: DashboardWindow; label: string }> = [
  { value: '5h', label: '5h' },
  { value: '7d', label: '7d' },
  { value: 'today', label: '今日' },
  { value: '30d', label: '30d' }
]

export const POOL_OPTIONS: ReadonlyArray<{ value: DashboardPool; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'gemini', label: 'Gemini' },
  { value: 'claude_gpt', label: 'Claude' }
]

export const DISPLAY_MODE_OPTIONS: ReadonlyArray<{ value: DisplayMode; label: string }> = [
  { value: 'remaining', label: '剩余' },
  { value: 'used', label: '已用' }
]

export function formatUsd(amount: number): string {
  if (!Number.isFinite(amount) || amount <= 0) return '$0.00'
  if (amount < 0.01) return `$${amount.toFixed(4)}`
  return `$${amount.toFixed(2)}`
}

export function formatUsdCompact(amount: number): string {
  if (!Number.isFinite(amount) || amount <= 0) return '$0'
  if (amount >= 100) return `$${Math.round(amount).toLocaleString('en-US')}`
  if (Math.abs(amount - Math.round(amount)) < 0.005) return `$${Math.round(amount)}`
  return `$${amount.toFixed(2)}`
}

export function formatPercent(value: number): string {
  if (!Number.isFinite(value) || value < 0) return '0.0%'
  return `${value.toFixed(1)}%`
}

export function formatTokensCompact(count: number): string {
  if (!Number.isFinite(count) || count <= 0) return '0'
  if (count >= 1_000_000_000) return `${(count / 1_000_000_000).toFixed(2)}B`
  if (count >= 1_000_000) return `${(count / 1_000_000).toFixed(1)}M`
  if (count >= 1_000) return `${(count / 1_000).toFixed(1)}K`
  return String(Math.trunc(count))
}

export function clampProgressPct(pct: number): number {
  if (!Number.isFinite(pct) || pct <= 0) return 0
  if (pct >= 100) return 100
  return Math.round(pct * 10) / 10
}

export function resolveProgressTone(pct: number, status?: string): 'ok' | 'warn' | 'over' {
  if (status === 'over' || pct >= 95) return 'over'
  if (status === 'warn' || pct >= 75) return 'warn'
  return 'ok'
}

export function resolveRemainingTone(remPct: number, status?: string): 'ok' | 'warn' | 'over' {
  if (status === 'over' || remPct < 5) return 'over'
  if (status === 'warn' || remPct <= 25) return 'warn'
  return 'ok'
}

export interface ResolvedPoolDisplay {
  mode: DisplayMode
  isRemaining: boolean
  hasOfficial: boolean
  usedPct: number
  remainingPct: number
  barWidthPct: number
  tone: 'ok' | 'warn' | 'over'
  heroPctText: string
  heroLabelText: string
  subBadgePrefix: string
}

/** 统一计算共享池在「剩余 / 已用」两种模式下的进度条宽度、色阶与主标文案。 */
export function resolvePoolDisplayState(
  pool: PoolSummary | undefined,
  displayMode: DisplayMode = 'remaining'
): ResolvedPoolDisplay {
  const mode = normalizeDisplayMode(displayMode)
  const isRemaining = mode === 'remaining'
  const hasOfficial = Boolean(
    pool?.official_available && pool.official_remaining_pct !== undefined
  )
  const usedPct = hasOfficial
    ? Number(pool?.official_used_pct ?? Math.max(0, 100 - Number(pool?.official_remaining_pct ?? 100)))
    : Number(pool?.usage_pct_of_cap ?? 0)
  const remainingPct = hasOfficial
    ? Number(pool?.official_remaining_pct ?? 100)
    : clampProgressPct(100 - usedPct)
  const barWidthPct = isRemaining ? clampProgressPct(remainingPct) : clampProgressPct(usedPct)
  const tone = isRemaining ? resolveRemainingTone(remainingPct) : resolveProgressTone(usedPct)
  const heroPctText = formatPercent(isRemaining ? remainingPct : usedPct)
  const heroLabelText = hasOfficial
    ? isRemaining
      ? '官方剩余'
      : '官方已用'
    : isRemaining
      ? '参考剩余'
      : '参考已用'
  const subBadgePrefix = isRemaining ? `剩余 ${formatPercent(remainingPct)}` : `已用 ${formatPercent(usedPct)}`
  return {
    mode,
    isRemaining,
    hasOfficial,
    usedPct,
    remainingPct,
    barWidthPct,
    tone,
    heroPctText,
    heroLabelText,
    subBadgePrefix
  }
}

export interface ResolvedMemberQuota {
  effectiveCapUsd: number
  referenceCapUsd: number
  effectiveUsedPct: number
  remainingPct: number
  remainingUsd: number
  isOver: boolean
  overPct: number
  isCalibrated: boolean
  tone: 'ok' | 'warn' | 'over'
  personalLabel: string
  teamSharePct: number
  benchmarkPct: number
}

export interface ResolvedMemberDisplay extends ResolvedMemberQuota {
  mode: DisplayMode
  isRemaining: boolean
  barWidthPct: number
  displayLabel: string
  displayValueText: string
  selfFocusValueText: string
  selfFocusLabelText: string
}

/** 统一解析成员真实可用额度与双比例（优先采用实测满池均摊，兼容旧版静态参考响应）。 */
export function resolveMemberEffectiveQuota(member: MemberCard): ResolvedMemberQuota {
  const hasEffectiveCap =
    typeof member.effective_cap_usd === 'number' &&
    Number.isFinite(member.effective_cap_usd) &&
    member.effective_cap_usd > 0
  const fallbackCap = Number.isFinite(member.quota_cap_usd) && member.quota_cap_usd > 0 ? member.quota_cap_usd : 0
  const effectiveCapUsd = hasEffectiveCap ? member.effective_cap_usd! : fallbackCap
  const referenceCapUsd =
    typeof member.reference_cap_usd === 'number' &&
    Number.isFinite(member.reference_cap_usd) &&
    member.reference_cap_usd > 0
      ? member.reference_cap_usd
      : fallbackCap
  const isCalibrated = member.effective_cap_source === 'calibrated' && hasEffectiveCap
  const effectiveUsedPct =
    typeof member.effective_used_pct === 'number' && Number.isFinite(member.effective_used_pct)
      ? member.effective_used_pct
      : effectiveCapUsd > 0
        ? (member.cost_usd / effectiveCapUsd) * 100
        : Number.isFinite(member.quota_usage_pct)
          ? member.quota_usage_pct
          : 0
  const tone = resolveProgressTone(effectiveUsedPct, member.quota_status)
  const isOver = effectiveUsedPct >= 100
  const overPct = Math.max(0, effectiveUsedPct - 100)
  const remainingPct = isOver ? 0 : clampProgressPct(100 - effectiveUsedPct)
  const remainingUsd = Math.max(0, effectiveCapUsd - member.cost_usd)
  const teamSharePct = Number.isFinite(member.team_share_pct) ? member.team_share_pct : 0
  const sharePct = Number.isFinite(member.share_pct) && member.share_pct > 0 ? member.share_pct : 25
  const benchmarkPct = Math.min(96, Math.max(4, sharePct))

  return {
    effectiveCapUsd,
    referenceCapUsd,
    effectiveUsedPct,
    remainingPct,
    remainingUsd,
    isOver,
    overPct,
    isCalibrated,
    tone,
    personalLabel: isCalibrated ? '个人实测额度' : '个人参考额度',
    teamSharePct,
    benchmarkPct
  }
}

/** 按「剩余 / 已用」模式解析成员个人配额条的宽度、文案与聚焦指标（占全队比例始终不受影响）。 */
export function resolveMemberDisplayState(
  member: MemberCard,
  displayMode: DisplayMode = 'remaining'
): ResolvedMemberDisplay {
  const mode = normalizeDisplayMode(displayMode)
  const isRemaining = mode === 'remaining'
  const base = resolveMemberEffectiveQuota(member)
  const barWidthPct = isRemaining
    ? base.isOver
      ? 0
      : clampProgressPct(base.remainingPct)
    : clampProgressPct(base.effectiveUsedPct)
  const displayLabel = isRemaining
    ? base.isCalibrated
      ? '个人实测剩余'
      : '个人参考剩余'
    : base.isCalibrated
      ? '个人实测已用'
      : '个人参考已用'
  const displayValueText = isRemaining
    ? base.isOver
      ? `已超额 +${formatPercent(base.overPct)}`
      : `剩 ${formatPercent(base.remainingPct)}`
    : formatPercent(base.effectiveUsedPct)
  const selfFocusValueText = isRemaining
    ? base.isOver
      ? `+${formatPercent(base.overPct)}`
      : formatPercent(base.remainingPct)
    : formatPercent(base.effectiveUsedPct)
  const selfFocusLabelText = isRemaining
    ? base.isOver
      ? '个人超额'
      : '个人剩余'
    : '个人已用'

  return {
    ...base,
    mode,
    isRemaining,
    barWidthPct,
    displayLabel,
    displayValueText,
    selfFocusValueText,
    selfFocusLabelText
  }
}

export function formatSelfFocusTitle(win: DashboardWindow): string {
  switch (win) {
    case '5h':
      return '我的 5h 配额'
    case 'today':
      return '我的今日配额'
    case '30d':
      return '我的 30d 配额'
    default:
      return '我的本周配额'
  }
}

export function formatConnectionBadge(
  status: ConnectionState,
  paused: boolean
): { label: string; tone: 'ok' | 'warn' | 'err' | 'muted' | 'info' } {
  if (status === 'unconfigured') return { label: '未配置', tone: 'muted' }
  if (status === 'connecting') return { label: '连接中', tone: 'info' }
  if (status === 'error') return { label: '连接异常', tone: 'err' }
  if (paused) return { label: '已暂停', tone: 'warn' }
  return { label: '已连接', tone: 'ok' }
}

export function formatAccountSourceLabel(source: string): string {
  switch (source) {
    case 'orca_log':
      return 'Orca 日志'
    case 'cli_log':
      return 'AGY CLI 日志'
    case 'desktop_app_storage':
      return 'AGY 桌面端'
    default:
      return '本机日志'
  }
}

export function formatAccountMatchBanner(
  matchStatus: AccountMatchState,
  masked: string,
  source: string
): { label: string; tone: 'ok' | 'warn' | 'muted' } {
  const srcLabel = formatAccountSourceLabel(source)
  if (matchStatus === 'matched') {
    return {
      label: masked ? `本机账号匹配 · ${masked} (${srcLabel})` : `本机账号匹配 (${srcLabel})`,
      tone: 'ok'
    }
  }
  if (matchStatus === 'mismatched') {
    return {
      label: `本机当前登录非绑定账号 · 本地已跳过 (${srcLabel})`,
      tone: 'warn'
    }
  }
  if (matchStatus === 'unidentified') {
    return {
      label: '暂未识别到本机 AGY 登录记录',
      tone: 'muted'
    }
  }
  return {
    label: '配置绑定邮箱后自动启用本地严格过滤',
    tone: 'muted'
  }
}

export function formatHeartbeatLabel(status: string): { label: string; tone: 'ok' | 'warn' | 'muted' } {
  switch (status) {
    case 'online':
      return { label: '在线', tone: 'ok' }
    case 'recent':
      return { label: '近期活跃', tone: 'muted' }
    case 'offline_warn':
      return { label: '离线', tone: 'warn' }
    default:
      return { label: '未上报', tone: 'muted' }
  }
}

export function formatRelativeTime(isoString: string, nowMs = Date.now()): string {
  if (!isoString) return '尚未同步'
  const ts = Date.parse(isoString)
  if (Number.isNaN(ts)) return '尚未同步'
  const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000))
  if (diffSec < 10) return '刚刚'
  if (diffSec < 60) return `${diffSec} 秒前`
  const diffMin = Math.floor(diffSec / 60)
  if (diffMin < 60) return `${diffMin} 分钟前`
  const diffHour = Math.floor(diffMin / 60)
  if (diffHour < 24) return `${diffHour} 小时前`
  return `${Math.floor(diffHour / 24)} 天前`
}

export function formatResetShort(isoString?: string): string {
  if (!isoString) return ''
  const d = new Date(isoString)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** 格式化池子卡片单行底部说明（兼容手动起算时间与 <5% 低样本保护，保持单行不撑高面板）。 */
export function formatPoolFootLine(
  pool: PoolSummary | undefined,
  hasOfficial: boolean,
  costUsd: number,
  usedPct: number,
  refCapUsd: number,
  displayMode: DisplayMode = 'remaining'
): string {
  const mode = normalizeDisplayMode(displayMode)
  const cycleShort =
    pool?.cycle_start_is_override && pool.effective_cycle_start
      ? formatResetShort(pool.effective_cycle_start)
      : ''
  const cycleTag = cycleShort ? `自 ${cycleShort} 起算` : ''
  const isLowSample = Boolean(pool?.implied_pool_low_sample)
  const remPct =
    hasOfficial && pool?.official_remaining_pct !== undefined
      ? Number(pool.official_remaining_pct)
      : clampProgressPct(100 - usedPct)
  const auxPctTxt = mode === 'used' ? `剩余 ${formatPercent(remPct)}` : `已用 ${formatPercent(usedPct)}`

  if (hasOfficial) {
    if (isLowSample) {
      return [cycleTag, '已用不足 5%，暂按参考池均摊', `已报 ${formatUsd(costUsd)}`]
        .filter(Boolean)
        .join(' · ')
    }
    return [
      cycleTag,
      `全车已报 ${formatUsd(costUsd)}（${auxPctTxt}）`,
      `参考 ${formatUsdCompact(refCapUsd)}`
    ]
      .filter(Boolean)
      .join(' · ')
  }

  if (cycleTag) {
    return `${cycleTag} · 已报 ${formatUsd(costUsd)}（${auxPctTxt}）`
  }
  return `已报 ${formatUsd(costUsd)}（${auxPctTxt}） · 参考 ${formatUsdCompact(refCapUsd)}`
}

export interface ConfigValidationResult {
  valid: boolean
  error: string
  normalized: {
    serverUrl: string
    carpoolCode: string
    email: string
  }
}

/** 校验并归一化 3 参数配置表单。 */
export function validateCoreConfigForm(input: {
  serverUrl: string
  carpoolCode: string
  email: string
}): ConfigValidationResult {
  const serverUrl = normalizeServerUrl(input.serverUrl)
  const carpoolCode = normalizeCarpoolCode(input.carpoolCode)
  const email = normalizeEmail(input.email)

  if (!serverUrl) {
    return {
      valid: false,
      error: '请填写拼车服务端域名或地址（如 quota.example.com）',
      normalized: { serverUrl, carpoolCode, email }
    }
  }
  try {
    const parsed = new URL(serverUrl)
    if (!parsed.hostname) {
      return {
        valid: false,
        error: '服务端地址格式无效，请检查域名或端口',
        normalized: { serverUrl, carpoolCode, email }
      }
    }
  } catch {
    return {
      valid: false,
      error: '服务端地址格式无效，请检查域名或端口',
      normalized: { serverUrl, carpoolCode, email }
    }
  }
  if (!carpoolCode) {
    return {
      valid: false,
      error: '请填写拼车码（如 AGY-XXXX-XXXX-XXXX）',
      normalized: { serverUrl, carpoolCode, email }
    }
  }
  if (!email || !isValidEmail(email)) {
    return {
      valid: false,
      error: '请填写有效的 Google 邮箱（例如 alice@gmail.com）',
      normalized: { serverUrl, carpoolCode, email }
    }
  }
  return {
    valid: true,
    error: '',
    normalized: { serverUrl, carpoolCode, email }
  }
}

export function shouldAutoExpandConfig(settings: PluginSettings, status: ConnectionState): boolean {
  return status === 'unconfigured' || !settings.serverUrl || !settings.carpoolCode || !settings.email
}

export interface PanelPollEligibilityInput {
  snapshot: WorkerStatusSnapshot | null
  configOpen: boolean
  saving: boolean
  syncing: boolean
  fetchingDashboard: boolean
}

/**
 * 判断面板当前是否满足轻量自动刷新条件：
 * - 已连接（或曾持有凭据短暂异常），未配置或初次连接中不空转；
 * - 处于看板视图（不在配置编辑表单中，避免打断输入）；
 * - 当前无保存/同步/看板请求进行中。
 */
export function isPanelDashboardRefreshEligible(input: PanelPollEligibilityInput): boolean {
  const { snapshot, configOpen, saving, syncing, fetchingDashboard } = input
  if (!snapshot || configOpen || saving || syncing || fetchingDashboard) {
    return false
  }
  const status = snapshot.connection.status
  if (status === 'connected') return true
  if (status === 'error' && Boolean(snapshot.connection.tokenPrefix)) return true
  return false
}

export interface PanelAutoRefreshOptions {
  intervalMs?: number
  visibilityThrottleMs?: number
  nowMs?: () => number
  isHidden: () => boolean
  canRefresh: () => boolean
  onRefresh: () => Promise<boolean>
  setIntervalFn?: (cb: () => void, ms: number) => ReturnType<typeof setInterval>
  clearIntervalFn?: (id: ReturnType<typeof setInterval>) => void
}

export interface PanelAutoRefreshController {
  start(): void
  dispose(): void
  markDashboardSynced(timestampMs?: number): void
  handleVisibilityChange(): void
  handleFocus(): void
  isTimerRunning(): boolean
}

/**
 * 面板可见态自动刷新控制器（对齐 Magpie 20s 轮询，隐藏零空转，切回/聚焦 5s 节流即时刷新）。
 */
export function createPanelAutoRefreshController(
  options: PanelAutoRefreshOptions
): PanelAutoRefreshController {
  const intervalMs = options.intervalMs ?? PANEL_POLL_INTERVAL_MS
  const visibilityThrottleMs = options.visibilityThrottleMs ?? PANEL_VISIBILITY_THROTTLE_MS
  const nowMs = options.nowMs ?? (() => Date.now())
  const setIntervalFn = options.setIntervalFn ?? ((cb, ms) => setInterval(cb, ms))
  const clearIntervalFn = options.clearIntervalFn ?? ((id) => clearInterval(id))

  let timer: ReturnType<typeof setInterval> | null = null
  let disposed = false
  let inFlight = false
  let lastSuccessAtMs: number | null = null
  let lastTriggerAtMs: number | null = null

  function stopTimer(): void {
    if (timer !== null) {
      clearIntervalFn(timer)
      timer = null
    }
  }

  function startTimer(): void {
    if (disposed || options.isHidden()) return
    if (timer !== null) return
    timer = setIntervalFn(() => {
      if (disposed || options.isHidden()) return
      void triggerRefresh('poll')
    }, intervalMs)
  }

  async function triggerRefresh(reason: 'poll' | 'visibility' | 'focus'): Promise<void> {
    if (disposed || inFlight || options.isHidden() || !options.canRefresh()) {
      return
    }
    const now = nowMs()
    if (reason === 'visibility' || reason === 'focus') {
      const lastRef =
        lastSuccessAtMs !== null && lastTriggerAtMs !== null
          ? Math.max(lastSuccessAtMs, lastTriggerAtMs)
          : (lastSuccessAtMs ?? lastTriggerAtMs)
      if (lastRef !== null && now - lastRef < visibilityThrottleMs) {
        return
      }
    } else if (lastSuccessAtMs !== null && now - lastSuccessAtMs < visibilityThrottleMs) {
      // 刚完成一次看板刷新（如切换筛选或刚切回可见）5 秒内不重复打满轮询
      return
    }

    inFlight = true
    lastTriggerAtMs = now
    try {
      const ok = await options.onRefresh()
      if (!disposed && ok) {
        lastSuccessAtMs = nowMs()
      }
    } catch {
      // 后台自动刷新异常静默忽略，等待下次周期
    } finally {
      inFlight = false
    }
  }

  return {
    start() {
      if (disposed) return
      if (options.isHidden()) {
        stopTimer()
      } else {
        startTimer()
      }
    },
    dispose() {
      disposed = true
      stopTimer()
    },
    markDashboardSynced(timestampMs?: number) {
      const ts =
        typeof timestampMs === 'number' && Number.isFinite(timestampMs) ? timestampMs : nowMs()
      if (lastSuccessAtMs === null || ts >= lastSuccessAtMs) {
        lastSuccessAtMs = ts
      }
    },
    handleVisibilityChange() {
      if (disposed) return
      if (options.isHidden()) {
        stopTimer()
        return
      }
      startTimer()
      void triggerRefresh('visibility')
    },
    handleFocus() {
      if (disposed || options.isHidden()) return
      startTimer()
      void triggerRefresh('focus')
    },
    isTimerRunning() {
      return timer !== null
    }
  }
}
