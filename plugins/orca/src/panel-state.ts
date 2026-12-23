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
  type PluginSettings
} from './protocol.ts'

export const WINDOW_OPTIONS: ReadonlyArray<{ value: DashboardWindow; label: string }> = [
  { value: '5h', label: '5h' },
  { value: '7d', label: '7d' },
  { value: 'today', label: '今日' },
  { value: '30d', label: '30d' }
]

export const POOL_OPTIONS: ReadonlyArray<{ value: DashboardPool; label: string }> = [
  { value: 'all', label: '全部池子' },
  { value: 'gemini', label: 'Gemini 池' },
  { value: 'claude_gpt', label: 'Claude & GPT' }
]

export function formatUsd(amount: number): string {
  if (!Number.isFinite(amount) || amount <= 0) return '$0.00'
  if (amount < 0.01) return `$${amount.toFixed(4)}`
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
  if (status === 'over' || pct > 100) return 'over'
  if (status === 'warn' || pct >= 80) return 'warn'
  return 'ok'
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
