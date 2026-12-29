// 面板与后台 Worker 共享的协议类型、配置默认值与规范化工具函数（纯跨环境实现，无 Node 依赖）。

export const PLUGIN_VERSION = '0.7.0'
export const PANEL_ID = 'agy-quota'
export const STATUS_BAR_ITEM_ID = 'agy-quota-status'

export const STORAGE_AUTH_KEY = 'agyQuota.auth.v1'
export const STORAGE_PANEL_PREFS_KEY = 'agyQuota.panelPrefs.v1'

export type DashboardWindow = '5h' | '7d' | 'today' | '30d'
export type DashboardPool = 'all' | 'gemini' | 'claude_gpt'
export type DisplayMode = 'remaining' | 'used'

/** 插件设置项（与 orca-plugin.json contributes.settings 严格对齐）。 */
export interface PluginSettings {
  serverUrl: string
  carpoolCode: string
  email: string
  syncIntervalSec: number
  paused: boolean
  statusBarEnabled: boolean
  syncOfficialQuota: boolean
}

export const DEFAULT_SETTINGS: PluginSettings = {
  serverUrl: '',
  carpoolCode: '',
  email: '',
  syncIntervalSec: 15,
  paused: false,
  statusBarEnabled: false,
  syncOfficialQuota: false
}

/** 仅包含脱敏后的用量统计字段，绝不含对话正文、思维链、工具参数或文件路径。 */
export interface UsageRecordWire {
  session_hash: string
  step_index: number
  created_at: string
  model: string
  input_tokens: number
  cache_read_tokens: number
  output_tokens: number
}

/** 仅包含 `agy usage --json` 白名单官方配额桶数值。 */
export interface OfficialQuotaWire {
  bucket_id: string
  remaining_fraction: number
  reset_time?: string
  observed_at: string
}

/** 本机目录发现状态。 */
export interface SourceStatus {
  kind: 'agy_desktop' | 'agy_cli' | 'orca_sessions' | 'extra_dir'
  label: string
  path: string
  exists: boolean
  fileCount: number
}

/** 服务端看板模型统计。 */
export interface ModelBreakdown {
  model: string
  pool: string
  cost_usd: number
  input_tokens: number
  cache_read_tokens: number
  output_tokens: number
  event_count: number
  unconfigured: boolean
}

export interface RuleStatusWire {
  rule_id: number
  name: string
  pool: string
  window_type: string
  window_seconds: number
  basis: string
  reference_window: string
  spent_usd: number
  base_usd: number
  used_pct: number
  warn_pct: number
  limit_pct: number
  status: 'ok' | 'warn' | 'critical' | string
}

export interface MemberTelegramPrefs {
  notify_alerts: boolean
  notify_digest: boolean
  notify_pool_low: boolean
  muted_until?: string
}

export interface MemberTelegramStatus {
  bot_enabled: boolean
  allow_code_bind: boolean
  bound: boolean
  tg_user_id_mask: string
  prefs: MemberTelegramPrefs
}

export interface MemberTelegramBindToken {
  ok?: boolean
  bind_token: string
  expires_at: string
  bot_username?: string
  deep_link?: string
  manual_command?: string
}

export interface MemberTelegramPrefsInput {
  notify_alerts?: boolean
  notify_digest?: boolean
  notify_pool_low?: boolean
  mute_duration?: string
}

/** 服务端看板单个成员进度卡片。 */
export interface MemberCard {
  id: number
  name: string
  email?: string
  email_mask?: string
  device_count: number
  is_self: boolean
  role: string
  enabled: boolean
  share_weight: number
  share_pct: number
  quota_cap_usd: number
  effective_cap_usd?: number
  effective_cap_source?: 'calibrated' | 'reference' | string
  effective_used_pct?: number
  reference_cap_usd?: number
  cost_usd: number
  team_share_pct: number
  quota_usage_pct: number
  quota_status: 'ok' | 'warn' | 'over' | string
  input_tokens: number
  cache_read_tokens: number
  output_tokens: number
  cache_hit_rate: number
  event_count: number
  heartbeat_status: 'online' | 'recent' | 'offline_warn' | 'never' | string
  last_heartbeat_at: string
  agent_version: string
  agent_os: string
  account_match_status: string
  account_masked: string
  filtered_count: number
  models?: ModelBreakdown[]
  note?: string
  tg_bound?: boolean
  manual_adjustment_usd?: number
  rule_statuses?: RuleStatusWire[]
}

/** 服务端看板单配额池摘要（含官方实时快照与参考/反推双额度）。 */
export interface PoolSummary {
  pool: string
  label: string
  cost_usd: number
  cap_usd: number
  reference_cap_usd?: number
  effective_cap_usd?: number
  cap_source?: 'calibrated' | 'reference' | string
  usage_pct_of_cap: number
  event_count: number
  cap_5h_usd: number
  cap_7d_usd: number
  official_available?: boolean
  official_remaining_pct?: number
  official_used_pct?: number
  official_reset_at?: string
  official_observed_at?: string
  implied_pool_usd?: number
  quota_source?: 'official_agy_usage' | 'manual_official' | 'static_reference' | string
  window_start?: string
  window_end?: string
  cycle_start_override?: string
  effective_cycle_start?: string
  cycle_start_is_override?: boolean
  implied_pool_low_sample?: boolean
  cap_confidence?: string
  learned_cap_usd?: number
  manual_adjustment_usd?: number
  unreported_gap_pct?: number
  cycle_reset_at?: string
  cycle_reset_reason?: string
}

/** 服务端看板全队汇总。 */
export interface TeamSummary {
  total_cost_usd: number
  pool_cap_usd: number
  effective_pool_cap_usd?: number
  effective_cap_source?: 'calibrated' | 'reference' | string
  cap_label: string
  usage_pct_of_cap: number
  official_available?: boolean
  official_remaining_pct?: number
  official_used_pct?: number
  official_reset_at?: string
  official_observed_at?: string
  implied_pool_usd?: number
  quota_source?: 'official_agy_usage' | 'manual_official' | 'static_reference' | string
  input_tokens: number
  cache_read_tokens: number
  output_tokens: number
  cache_hit_rate: number
  event_count: number
  enabled_members: number
  pools: Record<string, PoolSummary>
}

export interface DashboardCarpool {
  id: number
  name: string
  code_hint: string
  max_seats: number
  used_seats: number
  remaining_seats: number
  locked: boolean
  strict_account_match: boolean
}

export interface DashboardCurrentMember {
  id: number
  email: string
  name: string
  role: string
}

/** GET /api/dashboard 完整响应结构（兼容 agy-quota v0.4.1+）。 */
export interface DashboardResponse {
  window: DashboardWindow | string
  pool: DashboardPool | string
  window_start: string
  window_end: string
  timezone: string
  role: string
  is_owner: boolean
  can_manage_carpool: boolean
  carpool?: DashboardCarpool | null
  current_member?: DashboardCurrentMember | null
  account_filter?: {
    strict_account_match: boolean
    updated_at: string
  }
  team: TeamSummary
  members: MemberCard[]
  models?: ModelBreakdown[]
  unconfigured_models?: string[]
  plan_name?: string
  plan_source?: string
}

export type ConnectionState = 'unconfigured' | 'connecting' | 'connected' | 'error'
export type AccountMatchState = 'matched' | 'mismatched' | 'unidentified' | 'unconfigured'

export interface WorkerStatusSnapshot {
  settings: PluginSettings
  connection: {
    status: ConnectionState
    error: string
    serverUrl: string
    carpoolName: string
    memberName: string
    memberEmail: string
    memberRole: string
    tokenPrefix: string
    strictAccountMatch: boolean
    paused: boolean
    lastScanAt: string
    lastSyncAt: string
    lastDashboardAt: string
  }
  detectedAccount: {
    masked: string
    source: string
    matchStatus: AccountMatchState
  }
  stats: {
    filesDiscovered: number
    pendingUsage: number
    syncedUsageTotal: number
    filteredCount: number
  }
  dashboard: DashboardResponse | null
  dashboardWindow: DashboardWindow
  dashboardPool: DashboardPool
  displayMode: DisplayMode
  dashboardError: string
}

export interface SaveSettingsInput {
  serverUrl?: string
  carpoolCode?: string
  email?: string
  syncIntervalSec?: number
  paused?: boolean
  statusBarEnabled?: boolean
  syncOfficialQuota?: boolean
}

export interface SyncOfficialQuotaResult {
  ok: boolean
  message: string
  officialQuotas: OfficialQuotaWire[]
  snapshot: WorkerStatusSnapshot
}

/** 将官方配额桶快照格式化为简洁易读的中文提示（如「已上传官方余量：Gemini 剩 69% · Claude/GPT 剩 100%」）。 */
export function formatOfficialQuotaSummary(records: readonly OfficialQuotaWire[]): string {
  if (!Array.isArray(records) || records.length === 0) {
    return '已上传官方余量'
  }
  const byId = new Map<string, number>()
  for (const r of records) {
    if (!r || typeof r.bucket_id !== 'string') continue
    const rf = Number(r.remaining_fraction)
    if (!Number.isFinite(rf)) continue
    byId.set(r.bucket_id, Math.max(0, Math.min(100, Math.round(rf * 100))))
  }
  const parts: string[] = []
  const geminiPct = byId.has('gemini-weekly') ? byId.get('gemini-weekly') : byId.get('gemini-5h')
  if (geminiPct !== undefined) {
    parts.push(`Gemini 剩 ${geminiPct}%`)
  }
  const claudePct = byId.has('3p-weekly') ? byId.get('3p-weekly') : byId.get('3p-5h')
  if (claudePct !== undefined) {
    parts.push(`Claude/GPT 剩 ${claudePct}%`)
  }
  return parts.length > 0 ? `已上传官方余量：${parts.join(' · ')}` : `已上传 ${records.length} 项官方余量`
}

export interface FetchDashboardInput {
  window: DashboardWindow
  pool: DashboardPool
}

export interface SetDisplayModeInput {
  displayMode: DisplayMode
}

/**
 * 规范化拼车服务端地址：
 * - 去除首尾空白；
 * - 仅填写域名（如 quota.example.com）时自动补全 https://；
 * - 去除末尾多余斜杠 /。
 */
export function normalizeServerUrl(raw: string): string {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return ''
  const withScheme = /^https?:\/\//i.test(trimmed) ? trimmed : `https://${trimmed}`
  return withScheme.replace(/\/+$/, '')
}

/**
 * 归一化拼车码（与 Go 服务端 storage.NormalizeCarpoolCode 保持 100% 一致）：
 * 去空白、去连字符、转大写，12 位或 AGY+12 位自动格式化为 AGY-XXXX-XXXX-XXXX。
 */
export function normalizeCarpoolCode(raw: string): string {
  const trimmed = String(raw ?? '').trim().toUpperCase()
  if (!trimmed) return ''
  let clean = ''
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i]
    if ((ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')) {
      clean += ch
    }
  }
  if (clean.startsWith('AGY') && clean.length === 15) {
    const body = clean.slice(3)
    return `AGY-${body.slice(0, 4)}-${body.slice(4, 8)}-${body.slice(8, 12)}`
  }
  if (clean.length === 12) {
    return `AGY-${clean.slice(0, 4)}-${clean.slice(4, 8)}-${clean.slice(8, 12)}`
  }
  return trimmed
}

/** 统一将邮箱转为小写并去除首尾空白（与 Go scanner.NormalizeEmail 一致）。 */
export function normalizeEmail(raw: string): string {
  return String(raw ?? '').trim().toLowerCase()
}

/** 校验邮箱格式是否合法（与 Go scanner.IsValidEmail 规则一致）。 */
export function isValidEmail(raw: string): boolean {
  const e = normalizeEmail(raw)
  if (e.length < 5 || e.length > 254) return false
  const at = e.indexOf('@')
  if (at <= 0 || at !== e.lastIndexOf('@') || at >= e.length - 3) return false
  if (/[\s<>"'\\]/.test(e)) return false
  const local = e.slice(0, at)
  const domain = e.slice(at + 1)
  if (local.startsWith('.') || local.endsWith('.')) return false
  if (
    !domain.includes('.') ||
    domain.startsWith('.') ||
    domain.endsWith('.') ||
    domain.startsWith('-') ||
    domain.endsWith('-')
  ) {
    return false
  }
  const parts = domain.split('.')
  if (parts.length < 2 || parts[parts.length - 1].length < 2) return false
  for (const part of parts) {
    if (!part) return false
  }
  return true
}

/** 将邮箱脱敏为如 ad***@example.com 格式（与 Go scanner.MaskEmail 一致）。 */
export function maskEmail(raw: string): string {
  const e = normalizeEmail(raw)
  if (!e) return ''
  const idx = e.indexOf('@')
  if (idx <= 0) {
    return e.length <= 2 ? `${e}***` : `${e.slice(0, 2)}***`
  }
  const local = e.slice(0, idx)
  const domain = e.slice(idx)
  if (local.length <= 1) return `${local}***${domain}`
  if (local.length <= 3) return `${local.slice(0, 1)}***${domain}`
  return `${local.slice(0, 2)}***${domain}`
}

/** 返回设备 Token 脱敏前缀（与 Go storage.TokenDisplayPrefix 一致）。 */
export function maskToken(token: string): string {
  const t = String(token ?? '').trim()
  if (!t) return ''
  if (t.length <= 12) return `${t}...`
  return `${t.slice(0, 12)}...`
}

/** 约束同步间隔到合法区间 [10, 300] 秒。 */
export function clampSyncIntervalSec(raw: unknown): number {
  const n = typeof raw === 'number' ? raw : Number(raw)
  if (!Number.isFinite(n)) return DEFAULT_SETTINGS.syncIntervalSec
  return Math.max(10, Math.min(300, Math.round(n)))
}

/** 规范化完整插件设置。 */
export function normalizeSettings(raw: Partial<PluginSettings> | Record<string, unknown>): PluginSettings {
  return {
    serverUrl: normalizeServerUrl(typeof raw.serverUrl === 'string' ? raw.serverUrl : ''),
    carpoolCode: normalizeCarpoolCode(typeof raw.carpoolCode === 'string' ? raw.carpoolCode : ''),
    email: normalizeEmail(typeof raw.email === 'string' ? raw.email : ''),
    syncIntervalSec: clampSyncIntervalSec(raw.syncIntervalSec),
    paused: typeof raw.paused === 'boolean' ? raw.paused : DEFAULT_SETTINGS.paused,
    statusBarEnabled:
      typeof raw.statusBarEnabled === 'boolean' ? raw.statusBarEnabled : DEFAULT_SETTINGS.statusBarEnabled,
    syncOfficialQuota:
      typeof raw.syncOfficialQuota === 'boolean' ? raw.syncOfficialQuota : DEFAULT_SETTINGS.syncOfficialQuota
  }
}

export function normalizeDashboardWindow(raw: unknown): DashboardWindow {
  if (raw === '5h' || raw === '7d' || raw === 'today' || raw === '30d') return raw
  return '7d'
}

export function normalizeDashboardPool(raw: unknown): DashboardPool {
  if (raw === 'all' || raw === 'gemini' || raw === 'claude_gpt') return raw
  return 'all'
}

export function normalizeDisplayMode(raw: unknown): DisplayMode {
  return raw === 'used' ? 'used' : 'remaining'
}
