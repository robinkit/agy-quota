// AGY Quota 右侧栏 HTML 面板（零外部 CDN，通过 window.orca 与后台 Worker 通信）。
import type {} from 'orca/frame'
import {
  clampProgressPct,
  formatAccountMatchBanner,
  formatConnectionBadge,
  formatHeartbeatLabel,
  formatPercent,
  formatRelativeTime,
  formatResetShort,
  formatTokensCompact,
  formatUsd,
  POOL_OPTIONS,
  resolveProgressTone,
  shouldAutoExpandConfig,
  validateCoreConfigForm,
  WINDOW_OPTIONS
} from './panel-state.ts'
import { PANEL_CSS } from './panel-styles.ts'
import {
  DEFAULT_SETTINGS,
  type DashboardPool,
  type DashboardWindow,
  type MemberCard,
  type PluginSettings,
  type PoolSummary,
  type SyncOfficialQuotaResult,
  type WorkerStatusSnapshot
} from './protocol.ts'

const SVG = {
  refresh:
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><polyline points="21 3 21 9 15 9"/></svg>',
  gauge:
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 14l4-4"/><path d="M3.34 19a10 10 0 1 1 17.32 0"/></svg>',
  settings:
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.01a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.01a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.01a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/></svg>',
  external:
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/><polyline points="15 3 21 3 21 9"/><line x1="10" y1="14" x2="21" y2="3"/></svg>',
  pause:
    '<svg viewBox="0 0 24 24" fill="currentColor"><rect x="6" y="4" width="4.5" height="16" rx="1.2"/><rect x="13.5" y="4" width="4.5" height="16" rx="1.2"/></svg>',
  play:
    '<svg viewBox="0 0 24 24" fill="currentColor"><polygon points="6 4 20 12 6 20 6 4"/></svg>'
}

function esc(value: unknown): string {
  return String(value ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

const uiState = {
  loading: true,
  syncing: false,
  syncingOfficial: false,
  saving: false,
  fetchingDashboard: false,
  autoFetchedDashboardKey: '',
  configOpen: false,
  configTouchedByUser: false,
  draftDirty: false,
  draft: { ...DEFAULT_SETTINGS } as PluginSettings,
  notice: null as { text: string; tone: 'ok' | 'err' } | null,
  snapshot: null as WorkerStatusSnapshot | null
}

let rootEl: HTMLDivElement | null = null
let noticeTimer: ReturnType<typeof setTimeout> | null = null
let domAbortController: AbortController | null = null
let orcaDisposables: Array<{ dispose(): void }> = []

function showNotice(text: string, tone: 'ok' | 'err'): void {
  uiState.notice = { text, tone }
  if (noticeTimer) clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => {
    uiState.notice = null
    render()
  }, 4000)
  render()
}

function applySnapshot(next: WorkerStatusSnapshot): void {
  uiState.snapshot = next
  uiState.loading = false
  if (!uiState.draftDirty) {
    uiState.draft = { ...next.settings }
  }
  if (!uiState.configTouchedByUser) {
    uiState.configOpen = shouldAutoExpandConfig(next.settings, next.connection.status)
  }
  // 兜底：若已自动连上车队但首屏尚无看板数据，自动拉取一次，无需手动点击「同步」
  if (
    next.connection.status === 'connected' &&
    !next.dashboard &&
    !next.dashboardError &&
    !uiState.fetchingDashboard
  ) {
    const key = `${next.connection.serverUrl}|${next.connection.memberEmail}|${next.dashboardWindow}|${next.dashboardPool}`
    if (uiState.autoFetchedDashboardKey !== key) {
      uiState.autoFetchedDashboardKey = key
      void handleFilterChange(next.dashboardWindow, next.dashboardPool)
    }
  }
}

async function loadInitialState(): Promise<void> {
  try {
    const snap = (await window.orca.plugin.request('quota.getState')) as unknown as WorkerStatusSnapshot
    applySnapshot(snap)
  } catch (err) {
    uiState.loading = false
    uiState.notice = {
      text: err instanceof Error ? err.message : '读取插件状态失败',
      tone: 'err'
    }
  }
  render()
}

async function handleSyncNow(): Promise<void> {
  if (uiState.syncing) return
  uiState.syncing = true
  render()
  try {
    const snap = (await window.orca.plugin.request('quota.syncNow')) as unknown as WorkerStatusSnapshot
    applySnapshot(snap)
    if (snap.connection.status === 'connected') {
      showNotice('已完成本机日志扫描与全队看板同步', 'ok')
    } else if (snap.connection.error) {
      showNotice(snap.connection.error, 'err')
    }
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '同步失败', 'err')
  } finally {
    uiState.syncing = false
    render()
  }
}

async function handleSyncOfficialQuota(): Promise<void> {
  if (uiState.syncingOfficial) return
  uiState.syncingOfficial = true
  render()
  try {
    const res = (await window.orca.plugin.request(
      'quota.syncOfficialQuota'
    )) as unknown as SyncOfficialQuotaResult
    if (res?.snapshot) {
      applySnapshot(res.snapshot)
    }
    showNotice(res?.message || (res?.ok ? '已同步官方余量' : '查询官方余量失败'), res?.ok ? 'ok' : 'err')
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '查询官方余量失败', 'err')
  } finally {
    uiState.syncingOfficial = false
    render()
  }
}

async function handleSaveConfig(): Promise<void> {
  if (uiState.saving) return
  const check = validateCoreConfigForm(uiState.draft)
  if (!check.valid) {
    showNotice(check.error, 'err')
    return
  }
  uiState.saving = true
  render()
  try {
    const snap = (await window.orca.plugin.request('quota.saveSettings', {
      serverUrl: check.normalized.serverUrl,
      carpoolCode: check.normalized.carpoolCode,
      email: check.normalized.email,
      syncIntervalSec: uiState.draft.syncIntervalSec,
      paused: uiState.draft.paused,
      statusBarEnabled: uiState.draft.statusBarEnabled,
      syncOfficialQuota: uiState.draft.syncOfficialQuota
    })) as unknown as WorkerStatusSnapshot
    uiState.draftDirty = false
    applySnapshot(snap)
    if (snap.connection.status === 'connected') {
      uiState.configOpen = false
      uiState.configTouchedByUser = true
      showNotice('已保存配置并自动上车，后台将持续静默同步', 'ok')
    } else if (snap.connection.error) {
      showNotice(snap.connection.error, 'err')
    }
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '保存配置失败', 'err')
  } finally {
    uiState.saving = false
    render()
  }
}

async function handleRescanAll(): Promise<void> {
  if (uiState.syncing) return
  uiState.syncing = true
  render()
  try {
    const snap = (await window.orca.plugin.request('quota.rescanAll')) as unknown as WorkerStatusSnapshot
    applySnapshot(snap)
    showNotice('已全量重扫本机日志并重新匹配绑定邮箱', 'ok')
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '全量重扫失败', 'err')
  } finally {
    uiState.syncing = false
    render()
  }
}

async function handleTogglePaused(): Promise<void> {
  const currentPaused = uiState.snapshot?.connection.paused ?? false
  try {
    const snap = (await window.orca.plugin.request('quota.togglePaused', {
      paused: !currentPaused
    })) as unknown as WorkerStatusSnapshot
    uiState.draftDirty = false
    applySnapshot(snap)
    showNotice(snap.connection.paused ? '已暂停上报（仅保持心跳）' : '已恢复后台自动上报', 'ok')
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '切换暂停状态失败', 'err')
  }
}

async function handleFilterChange(win: DashboardWindow, pool: DashboardPool): Promise<void> {
  if (uiState.fetchingDashboard) return
  uiState.fetchingDashboard = true
  if (uiState.snapshot) {
    uiState.snapshot = { ...uiState.snapshot, dashboardWindow: win, dashboardPool: pool }
  }
  render()
  try {
    const snap = (await window.orca.plugin.request('quota.fetchDashboard', {
      window: win,
      pool
    })) as unknown as WorkerStatusSnapshot
    applySnapshot(snap)
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '刷新看板失败', 'err')
  } finally {
    uiState.fetchingDashboard = false
    render()
  }
}

async function handleOpenWebDashboard(): Promise<void> {
  const url = uiState.snapshot?.connection.serverUrl || uiState.draft.serverUrl
  if (!url) return
  if (window.orca.shell?.openExternal) {
    try {
      await window.orca.shell.openExternal(url)
    } catch (err) {
      showNotice(err instanceof Error ? err.message : '打开浏览器失败', 'err')
    }
  }
}

function renderStatusCard(snap: WorkerStatusSnapshot): string {
  const conn = snap.connection
  const badge = formatConnectionBadge(conn.status, conn.paused)
  const matchBanner = formatAccountMatchBanner(
    snap.detectedAccount.matchStatus,
    snap.detectedAccount.masked,
    snap.detectedAccount.source
  )
  const carpoolDisplay = conn.carpoolName || (conn.status === 'connected' ? '已接入车队' : '尚未接入车队')
  const memberDisplay = conn.memberEmail
    ? conn.memberName && conn.memberName !== conn.memberEmail
      ? `${conn.memberName} · ${conn.memberEmail}`
      : conn.memberEmail
    : '未绑定个人 Google 邮箱'

  return `
    <section class="aq-card">
      <div class="aq-header">
        <div class="aq-brand-wrap">
          <span class="aq-brand">AGY Quota</span>
          <span class="aq-pill tone-${badge.tone}">
            <span class="aq-pill-dot"></span>
            ${esc(badge.label)}
          </span>
        </div>
        <div class="aq-header-actions">
          ${
            conn.status !== 'unconfigured'
              ? `<button
                  type="button"
                  class="aq-btn-icon"
                  data-action="sync-official"
                  title="单次只读执行 agy usage --json 对账官方剩余百分比"
                  ${uiState.syncingOfficial ? 'disabled' : ''}
                >
                  <span class="${uiState.syncingOfficial ? 'aq-spin' : ''}">${SVG.gauge}</span>
                  <span>${uiState.syncingOfficial ? '查询中' : '查官方余量'}</span>
                </button>`
              : ''
          }
          <button
            type="button"
            class="aq-btn-icon"
            data-action="sync-now"
            title="立即扫描并同步"
            ${uiState.syncing ? 'disabled' : ''}
          >
            <span class="${uiState.syncing ? 'aq-spin' : ''}">${SVG.refresh}</span>
            <span>同步</span>
          </button>
          <button
            type="button"
            class="aq-btn-icon ${uiState.configOpen ? 'is-active' : ''}"
            data-action="toggle-config"
            title="展开或收起 3 参数配置"
          >
            ${SVG.settings}
            <span>配置</span>
          </button>
        </div>
      </div>

      <div class="aq-identity-row">
        <div class="aq-identity-main">
          <div class="aq-carpool-line">
            <span class="aq-carpool-name" title="${esc(carpoolDisplay)}">${esc(carpoolDisplay)}</span>
            ${conn.memberRole === 'captain' ? '<span class="aq-tag aq-tag-captain">车主</span>' : ''}
          </div>
          <div class="aq-member-line" title="${esc(memberDisplay)}">${esc(memberDisplay)}</div>
        </div>
        ${
          conn.status !== 'unconfigured'
            ? `<button
                type="button"
                class="aq-btn-icon"
                data-action="toggle-paused"
                title="${conn.paused ? '恢复后台自动上报' : '暂停后台上报'}"
              >
                ${conn.paused ? SVG.play : SVG.pause}
                <span>${conn.paused ? '恢复' : '暂停'}</span>
              </button>`
            : ''
        }
      </div>

      <div class="aq-match-strip tone-${matchBanner.tone}" title="${esc(matchBanner.label)}">
        <span class="aq-match-text">${esc(matchBanner.label)}</span>
      </div>

      <div class="aq-sync-meta">
        <span>已同步 ${snap.stats.syncedUsageTotal} · 待传 ${snap.stats.pendingUsage} · 已跳过 ${snap.stats.filteredCount}</span>
        <span>${esc(formatRelativeTime(conn.lastSyncAt || conn.lastScanAt))}</span>
      </div>

      ${conn.error ? `<div class="aq-alert-err">${esc(conn.error)}</div>` : ''}
    </section>
  `
}

function renderConfigCard(snap: WorkerStatusSnapshot): string {
  if (!uiState.configOpen) return ''
  const d = uiState.draft
  return `
    <section class="aq-card">
      <form class="aq-form" data-form="config">
        <div class="aq-form-title">
          <span>3 参数极简上车配置</span>
          ${
            snap.connection.tokenPrefix
              ? `<span class="aq-field-hint">凭据 ${esc(snap.connection.tokenPrefix)}</span>`
              : ''
          }
        </div>

        <div class="aq-field">
          <label for="aq-server-url">拼车服务端域名 / 地址</label>
          <input
            id="aq-server-url"
            class="aq-input"
            type="text"
            data-field="serverUrl"
            value="${esc(d.serverUrl)}"
            placeholder="quota.example.com"
            autocomplete="off"
          />
          <span class="aq-field-hint">仅填域名自动补 https:// 并去末尾 /</span>
        </div>

        <div class="aq-field">
          <label for="aq-carpool-code">拼车码</label>
          <input
            id="aq-carpool-code"
            class="aq-input aq-input-mono"
            type="text"
            data-field="carpoolCode"
            value="${esc(d.carpoolCode)}"
            placeholder="AGY-XXXX-XXXX-XXXX"
            autocomplete="off"
          />
        </div>

        <div class="aq-field">
          <label for="aq-email">我的 Google 邮箱</label>
          <input
            id="aq-email"
            class="aq-input"
            type="email"
            data-field="email"
            value="${esc(d.email)}"
            placeholder="alice@gmail.com"
            autocomplete="off"
          />
          <span class="aq-field-hint">用于车队身份合并，且作为本机 AGY 日志过滤白名单</span>
        </div>

        <div class="aq-form-row">
          <label class="aq-check-label">
            <input
              type="checkbox"
              data-field="statusBarEnabled"
              ${d.statusBarEnabled ? 'checked' : ''}
            />
            <span>底部状态栏显示 7d 占比</span>
          </label>
          <div class="aq-interval-wrap">
            <span>间隔</span>
            <input
              class="aq-input aq-input-sm"
              type="number"
              min="10"
              max="300"
              data-field="syncIntervalSec"
              value="${esc(d.syncIntervalSec)}"
            />
            <span>秒</span>
          </div>
        </div>

        <div class="aq-toggle-card">
          <div class="aq-toggle-card-head">
            <label class="aq-check-label aq-check-strong">
              <input
                type="checkbox"
                data-field="syncOfficialQuota"
                ${d.syncOfficialQuota ? 'checked' : ''}
              />
              <span>低频同步官方余量 (agy usage)</span>
            </label>
            <button
              type="button"
              class="aq-btn-ghost aq-btn-xs"
              data-action="sync-official"
              title="手动执行一次只读 agy usage --json 并上报官方余量"
              ${uiState.syncingOfficial ? 'disabled' : ''}
            >${uiState.syncingOfficial ? '查询中...' : '查官方余量'}</button>
          </div>
          <div class="aq-field-hint">全车 4 人只需 1 人开启，≥30 分钟且有新用量时低频只读同步（默认关闭）</div>
        </div>

        <div class="aq-form-actions">
          <button type="submit" class="aq-btn-primary" ${uiState.saving ? 'disabled' : ''}>
            ${uiState.saving ? '正在自动上车...' : '保存并自动上车'}
          </button>
          ${
            snap.connection.status !== 'unconfigured'
              ? `<button
                  type="button"
                  class="aq-btn-ghost"
                  data-action="rescan-all"
                  title="重置偏移并按当前邮箱重扫本地日志"
                  ${uiState.syncing ? 'disabled' : ''}
                >全量重扫</button>`
              : ''
          }
        </div>

        <div class="aq-privacy-note">
          纯只读扫描本地日志：仅上传脱敏 Token 计数与限流标签，绝不读取或上传对话正文、思维链、代码路径或非绑定账号信息。
        </div>
      </form>
    </section>
  `
}

function renderMemberCard(member: MemberCard): string {
  const tone = resolveProgressTone(member.quota_usage_pct, member.quota_status)
  const barWidth = clampProgressPct(member.quota_usage_pct)
  const hb = formatHeartbeatLabel(member.heartbeat_status)

  return `
    <div class="aq-member-card ${member.is_self ? 'is-self' : ''}">
      <div class="aq-member-top">
        <div class="aq-member-name-wrap">
          <span class="aq-member-name" title="${esc(member.name)}">${esc(member.name)}</span>
          ${member.is_self ? '<span class="aq-tag aq-tag-self">我</span>' : ''}
          ${member.role === 'captain' ? '<span class="aq-tag aq-tag-captain">车主</span>' : ''}
        </div>
        <span class="aq-hb tone-${hb.tone}">
          <span class="aq-hb-dot"></span>
          ${esc(hb.label)}
        </span>
      </div>

      <div class="aq-member-metrics">
        <div class="aq-member-money">
          <span class="aq-member-cost">${esc(formatUsd(member.cost_usd))}</span>
          <span class="aq-member-cap">/ ${esc(formatUsd(member.quota_cap_usd))}</span>
        </div>
        <span class="aq-member-pct tone-${tone}">${esc(formatPercent(member.quota_usage_pct))}</span>
      </div>

      <div class="aq-bar-track aq-bar-track-sm">
        <div class="aq-bar-fill tone-${tone}" style="width: ${barWidth}%"></div>
      </div>

      <div class="aq-member-sub">
        <span class="aq-member-sub-item">占全队 ${esc(formatPercent(member.team_share_pct))} · 均摊 ${esc(formatPercent(member.share_pct))}</span>
        <span class="aq-member-sub-item">${member.event_count} 次 · 缓存 ${esc(formatPercent(member.cache_hit_rate))}</span>
      </div>
    </div>
  `
}

function renderDashboardArea(snap: WorkerStatusSnapshot): string {
  if (snap.connection.status === 'unconfigured') {
    return ''
  }

  const win = snap.dashboardWindow
  const pool = snap.dashboardPool

  const filtersHtml = `
    <div class="aq-filters">
      <div class="aq-seg aq-seg-4" role="tablist" aria-label="统计时间窗">
        ${WINDOW_OPTIONS.map(
          (opt) => `
          <button
            type="button"
            class="aq-seg-btn ${win === opt.value ? 'is-active' : ''}"
            data-window="${opt.value}"
          >${esc(opt.label)}</button>
        `
        ).join('')}
      </div>
      <div class="aq-seg aq-seg-3" role="tablist" aria-label="配额池筛选">
        ${POOL_OPTIONS.map(
          (opt) => `
          <button
            type="button"
            class="aq-seg-btn ${pool === opt.value ? 'is-active' : ''}"
            data-pool="${opt.value}"
          >${esc(opt.label)}</button>
        `
        ).join('')}
      </div>
    </div>
  `

  if (!snap.dashboard) {
    return `
      ${filtersHtml}
      <section class="aq-card aq-empty">
        ${
          snap.dashboardError
            ? `<div class="aq-alert-err">${esc(snap.dashboardError)}</div>`
            : uiState.fetchingDashboard || snap.connection.status === 'connecting'
              ? '正在加载全队 20x 配额看板...'
              : '暂无看板数据，点击上方「同步」拉取最新全队统计。'
        }
      </section>
    `
  }

  const team = snap.dashboard.team
  const geminiPool = team.pools?.gemini
  const claudePool = team.pools?.claude_gpt
  const totalTokens = team.input_tokens + team.cache_read_tokens + team.output_tokens

  const renderOrcaPoolMini = (label: string, p: PoolSummary | undefined): string => {
    if (!p) return ''
    const hasOfficial = Boolean(p.official_available && p.official_remaining_pct !== undefined)
    const remPct = Number(p.official_remaining_pct ?? 100)
    const usedPct = Number(p.official_used_pct ?? 0)
    const barPct = hasOfficial ? clampProgressPct(usedPct) : clampProgressPct(p.usage_pct_of_cap)
    const tone = resolveProgressTone(hasOfficial ? usedPct : p.usage_pct_of_cap)
    const resetShort = hasOfficial ? formatResetShort(p.official_reset_at) : ''
    const impliedTxt =
      p.implied_pool_usd && p.implied_pool_usd > 0
        ? formatUsd(p.implied_pool_usd)
        : hasOfficial
          ? '待≥1%'
          : '待校准'
    const topRight = hasOfficial
      ? `剩余 ${formatPercent(remPct)}`
      : formatPercent(p.usage_pct_of_cap)
    const sourceTag = p.quota_source === 'manual_official' ? '手填' : 'CLI'
    const subLine = hasOfficial
      ? resetShort
        ? `已用 ${formatPercent(usedPct)} · 重置 ${resetShort} · ${sourceTag}`
        : `已用 ${formatPercent(usedPct)} · ${sourceTag}校准`
      : `已报 ${formatUsd(p.cost_usd)} · 静态参考`

    return `
      <div class="aq-pool-mini">
        <div class="aq-pool-mini-top">
          <span class="aq-pool-mini-name">${esc(label)}</span>
          <span class="aq-pool-mini-val">${esc(topRight)}</span>
        </div>
        <div class="aq-pool-mini-sub" title="${esc(subLine)}">${esc(subLine)}</div>
        <div class="aq-bar-track">
          <div class="aq-bar-fill tone-${tone}" style="width: ${barPct}%"></div>
        </div>
        <div class="aq-pool-mini-dual">
          <span title="全车已上报等效金额">报 ${esc(formatUsd(p.cost_usd))}</span>
          <span title="官方参考额度（站长可调）">参 ${esc(formatUsd(p.cap_usd))}</span>
          <span title="实时计算额度 = 全车已上报 ÷ 官方已用%">算 ${esc(impliedTxt)}</span>
        </div>
      </div>
    `
  }

  const singlePool = pool === 'gemini' ? geminiPool : pool === 'claude_gpt' ? claudePool : undefined
  const singleOfficial = Boolean(
    singlePool && singlePool.official_available && singlePool.official_remaining_pct !== undefined
  )
  const overviewPct = singleOfficial
    ? Number(singlePool?.official_used_pct ?? 0)
    : team.usage_pct_of_cap
  const teamTone = resolveProgressTone(overviewPct)
  const teamBarWidth = clampProgressPct(overviewPct)
  const anyOfficial = Boolean(geminiPool?.official_available || claudePool?.official_available)
  const anyManualOnly =
    anyOfficial &&
    geminiPool?.quota_source !== 'official_agy_usage' &&
    claudePool?.quota_source !== 'official_agy_usage'

  return `
    ${filtersHtml}
    ${snap.dashboardError ? `<div class="aq-alert-err">${esc(snap.dashboardError)}</div>` : ''}

    <section class="aq-card">
      <div class="aq-overview-top">
        <span class="aq-overview-title">${esc(pool === 'all' ? '全队已上报消耗（双池独立计额）' : (team.cap_label || '20x 池子概览'))}</span>
        <span class="aq-pct-badge tone-${singleOfficial ? teamTone : anyOfficial ? 'ok' : teamTone}">
          ${esc(singleOfficial ? `剩余 ${formatPercent(Number(singlePool?.official_remaining_pct ?? 100))}` : anyOfficial ? (anyManualOnly ? '手填校准' : '官方校准') : formatPercent(team.usage_pct_of_cap))}
        </span>
      </div>
      <div class="aq-cost-row">
        <div>
          <span class="aq-cost-big">${esc(formatUsd(team.total_cost_usd))}</span>
          <span class="aq-cost-cap">/ 参考 ${esc(formatUsd(team.pool_cap_usd))}</span>
        </div>
        <span class="aq-field-hint">
          ${esc(
            singleOfficial && singlePool?.implied_pool_usd
              ? `计算 ${formatUsd(singlePool.implied_pool_usd)}`
              : anyOfficial
                ? anyManualOnly
                  ? '网页手填校准'
                  : 'agy CLI 校准'
                : '静态参考值'
          )}
        </span>
      </div>
      ${
        pool !== 'all'
          ? `
        <div class="aq-bar-track">
          <div class="aq-bar-fill tone-${teamTone}" style="width: ${teamBarWidth}%"></div>
        </div>
      `
          : ''
      }

      <div class="aq-kpi-grid">
        <div class="aq-kpi-box">
          <div class="aq-kpi-label">调用 / Token</div>
          <div class="aq-kpi-val">${team.event_count} · ${esc(formatTokensCompact(totalTokens))}</div>
        </div>
        <div class="aq-kpi-box">
          <div class="aq-kpi-label">缓存命中率</div>
          <div class="aq-kpi-val">${esc(formatPercent(team.cache_hit_rate))}</div>
        </div>
        <div class="aq-kpi-box">
          <div class="aq-kpi-label">在车成员</div>
          <div class="aq-kpi-val">${team.enabled_members} 人</div>
        </div>
      </div>

      ${
        pool === 'all' && (geminiPool || claudePool)
          ? `
        <div class="aq-pool-split">
          ${renderOrcaPoolMini('Gemini 池', geminiPool)}
          ${renderOrcaPoolMini('Claude & GPT 池', claudePool)}
        </div>
      `
          : ''
      }
    </section>

    <div class="aq-section-head">
      <span class="aq-section-title">全队成员均摊进度（${snap.dashboard.members.length}）</span>
      <span class="aq-field-hint">${snap.connection.strictAccountMatch ? '严格邮箱过滤' : '宽松过滤'}</span>
    </div>

    <div class="aq-member-list">
      ${
        snap.dashboard.members.length > 0
          ? snap.dashboard.members.map(renderMemberCard).join('')
          : '<div class="aq-card aq-empty">当前时间窗口暂无成员用量记录</div>'
      }
    </div>

    ${
      snap.connection.serverUrl
        ? `
      <button type="button" class="aq-footer-link" data-action="open-web">
        <span>在浏览器打开完整网页看板</span>
        ${SVG.external}
      </button>
    `
        : ''
    }
  `
}

function render(): void {
  if (!rootEl) return
  if (uiState.loading || !uiState.snapshot) {
    rootEl.innerHTML = `
      <div class="aq-app">
        <section class="aq-card aq-empty">正在初始化 AGY Quota...</section>
      </div>
    `
    return
  }

  const snap = uiState.snapshot
  rootEl.innerHTML = `
    <div class="aq-app">
      ${renderStatusCard(snap)}
      ${
        uiState.notice
          ? `<div class="aq-notice tone-${uiState.notice.tone}">${esc(uiState.notice.text)}</div>`
          : ''
      }
      ${renderConfigCard(snap)}
      ${renderDashboardArea(snap)}
    </div>
  `
}

function bindEvents(signal: AbortSignal): void {
  document.addEventListener(
    'click',
    (event) => {
      const target = (event.target as HTMLElement | null)?.closest<HTMLElement>(
        '[data-action], [data-window], [data-pool]'
      )
      if (!target) return

      const action = target.dataset.action
      if (action === 'sync-now') {
        void handleSyncNow()
        return
      }
      if (action === 'sync-official') {
        void handleSyncOfficialQuota()
        return
      }
      if (action === 'toggle-config') {
        uiState.configOpen = !uiState.configOpen
        uiState.configTouchedByUser = true
        render()
        return
      }
      if (action === 'toggle-paused') {
        void handleTogglePaused()
        return
      }
      if (action === 'rescan-all') {
        void handleRescanAll()
        return
      }
      if (action === 'open-web') {
        void handleOpenWebDashboard()
        return
      }

      const win = target.dataset.window as DashboardWindow | undefined
      if (win && uiState.snapshot) {
        void handleFilterChange(win, uiState.snapshot.dashboardPool)
        return
      }

      const pool = target.dataset.pool as DashboardPool | undefined
      if (pool && uiState.snapshot) {
        void handleFilterChange(uiState.snapshot.dashboardWindow, pool)
      }
    },
    { signal }
  )

  document.addEventListener(
    'input',
    (event) => {
      const el = event.target as HTMLInputElement | null
      if (!el?.dataset.field) return
      const field = el.dataset.field
      uiState.draftDirty = true
      if (field === 'serverUrl') uiState.draft.serverUrl = el.value
      else if (field === 'carpoolCode') uiState.draft.carpoolCode = el.value
      else if (field === 'email') uiState.draft.email = el.value
      else if (field === 'syncIntervalSec') {
        const n = Number(el.value)
        if (Number.isFinite(n)) uiState.draft.syncIntervalSec = n
      }
    },
    { signal }
  )

  document.addEventListener(
    'change',
    (event) => {
      const el = event.target as HTMLInputElement | null
      if (!el?.dataset.field) return
      if (el.dataset.field === 'statusBarEnabled') {
        uiState.draftDirty = true
        uiState.draft.statusBarEnabled = el.checked
      } else if (el.dataset.field === 'syncOfficialQuota') {
        uiState.draftDirty = true
        uiState.draft.syncOfficialQuota = el.checked
      }
    },
    { signal }
  )

  document.addEventListener(
    'submit',
    (event) => {
      const form = event.target as HTMLFormElement | null
      if (form?.dataset.form === 'config') {
        event.preventDefault()
        void handleSaveConfig()
      }
    },
    { signal }
  )
}

function cleanup(): void {
  if (noticeTimer) {
    clearTimeout(noticeTimer)
    noticeTimer = null
  }
  domAbortController?.abort()
  domAbortController = null
  for (const d of orcaDisposables) {
    try {
      d.dispose()
    } catch {
      // 忽略清理异常
    }
  }
  orcaDisposables = []
}

function bootstrap(): void {
  const styleEl = document.createElement('style')
  styleEl.textContent = PANEL_CSS
  document.head.appendChild(styleEl)

  rootEl = document.createElement('div')
  document.body.innerHTML = ''
  document.body.appendChild(rootEl)

  domAbortController = new AbortController()
  const { signal } = domAbortController
  bindEvents(signal)
  window.addEventListener('pagehide', cleanup, { signal })
  window.addEventListener('beforeunload', cleanup, { signal })

  orcaDisposables = [
    window.orca.plugin.on('quota.state', (next) => {
      applySnapshot(next as unknown as WorkerStatusSnapshot)
      render()
    }),
    window.orca.on('theme', () => {
      render()
    })
  ]

  render()
  void loadInitialState()
}

bootstrap()
