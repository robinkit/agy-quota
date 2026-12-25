// 面板展示纯函数：金额/Token 格式化、进度条比例、表单校验与状态标签映射（无 DOM 依赖，便于单测）。
import {
  isValidEmail,
  normalizeCarpoolCode,
  normalizeEmail,
  normalizeServerUrl,
  type AccountMatchState,
  type ConnectionState,
  type DashboardPool,
  type DashboardWindow,
  type MemberCard,
  type PluginSettings,
  type PoolSummary
} from './protocol.ts'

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

export interface ResolvedMemberQuota {
  effectiveCapUsd: number
  referenceCapUsd: number
  effectiveUsedPct: number
  isCalibrated: boolean
  tone: 'ok' | 'warn' | 'over'
  personalLabel: string
  teamSharePct: number
  benchmarkPct: number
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
  const teamSharePct = Number.isFinite(member.team_share_pct) ? member.team_share_pct : 0
  const sharePct = Number.isFinite(member.share_pct) && member.share_pct > 0 ? member.share_pct : 25
  const benchmarkPct = Math.min(96, Math.max(4, sharePct))

  return {
    effectiveCapUsd,
    referenceCapUsd,
    effectiveUsedPct,
    isCalibrated,
    tone,
    personalLabel: isCalibrated ? '个人实测额度' : '个人参考额度',
    teamSharePct,
    benchmarkPct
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
  refCapUsd: number
): string {
  const cycleShort =
    pool?.cycle_start_is_override && pool.effective_cycle_start
      ? formatResetShort(pool.effective_cycle_start)
      : ''
  const cycleTag = cycleShort ? `自 ${cycleShort} 起算` : ''
  const isLowSample = Boolean(pool?.implied_pool_low_sample)

  if (hasOfficial) {
    if (isLowSample) {
      return [cycleTag, '已用不足 5%，暂按参考池均摊', `已报 ${formatUsd(costUsd)}`]
        .filter(Boolean)
        .join(' · ')
    }
    return [
      cycleTag,
      `全车已报 ${formatUsd(costUsd)}（已用 ${formatPercent(usedPct)}）`,
      `参考 ${formatUsdCompact(refCapUsd)}`
    ]
      .filter(Boolean)
      .join(' · ')
  }

  if (cycleTag) {
    return `${cycleTag} · 未校准官方余量`
  }
  return '未校准官方余量 · 点击「上传官方余量」获取真实满池与重置倒计时'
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
