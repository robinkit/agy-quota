// AGY Quota 右侧栏 HTML 面板（零外部 CDN，通过 window.orca 与后台 Worker 通信）。
import type {} from 'orca/frame'
import {
  clampProgressPct,
  createPanelAutoRefreshController,
  DISPLAY_MODE_OPTIONS,
  formatAccountMatchBanner,
  formatConnectionBadge,
  formatHeartbeatLabel,
  formatPercent,
  formatPoolFootLine,
  formatRelativeTime,
  formatResetShort,
  formatSelfFocusTitle,
  formatUsd,
  formatUsdCompact,
  isPanelDashboardRefreshEligible,
  PANEL_POLL_INTERVAL_MS,
  PANEL_VISIBILITY_THROTTLE_MS,
  POOL_OPTIONS,
  resolveMemberDisplayState,
  resolvePoolDisplayState,
  shouldAutoExpandConfig,
  validateCoreConfigForm,
  WINDOW_OPTIONS,
  type PanelAutoRefreshController
} from './panel-state.ts'
import { PANEL_CSS } from './panel-styles.ts'
import {
  DEFAULT_SETTINGS,
  normalizeDisplayMode,
  normalizeEmail,
  type DashboardPool,
  type DashboardWindow,
  type DisplayMode,
  type MemberCard,
  type MemberTelegramBindToken,
  type MemberTelegramStatus,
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
  snapshot: null as WorkerStatusSnapshot | null,
  tgStatus: null as MemberTelegramStatus | null,
  tgBindToken: null as MemberTelegramBindToken | null,
  tgBusy: false,
  tgLoadedIdentity: ''
}

const TG_DEEP_LINK_RE = /^https:\/\/t\.me\/[A-Za-z0-9_]{3,64}\?start=bind_[A-Za-z0-9_-]{8,64}$/

export function renderMemberTelegramCard(
  tgStatus: MemberTelegramStatus | null,
  tgBindToken: MemberTelegramBindToken | null,
  tgBusy: boolean
): string {
  const botEnabled = tgStatus ? Boolean(tgStatus.bot_enabled) : true
  const bound = Boolean(tgStatus?.bound)
  const badgeText = !botEnabled
    ? '服务端未启用 Bot'
    : bound
      ? `已绑定 · ${tgStatus?.tg_user_id_mask || 'TG'}`
      : '未绑定'
  const badgeTone = !botEnabled ? 'tone-muted' : bound ? 'tone-ok' : 'tone-warn'
  const prefs = tgStatus?.prefs ?? {
    notify_alerts: true,
    notify_digest: true,
    notify_pool_low: true,
    muted_until: ''
  }
  const safeDeepLink =
    tgBindToken?.deep_link && TG_DEEP_LINK_RE.test(tgBindToken.deep_link)
      ? tgBindToken.deep_link
      : ''
  const bindBtnLabel = bound ? '换绑 TG' : '生成绑定链接'
  return `
    <div class="aq-tg-card">
      <div class="aq-tg-head">
        <span class="aq-tg-title">个人 Telegram 推送</span>
        <span class="aq-mini-pill ${badgeTone}">${esc(badgeText)}</span>
      </div>
      <div class="aq-tg-toggles">
        <label class="aq-check-label">
          <input type="checkbox" data-tg-pref="notify_alerts" ${prefs.notify_alerts ? 'checked' : ''} ${tgBusy ? 'disabled' : ''} />
          <span>个人告警</span>
        </label>
        <label class="aq-check-label">
          <input type="checkbox" data-tg-pref="notify_digest" ${prefs.notify_digest ? 'checked' : ''} ${tgBusy ? 'disabled' : ''} />
          <span>个人日报</span>
        </label>
        <label class="aq-check-label">
          <input type="checkbox" data-tg-pref="notify_pool_low" ${prefs.notify_pool_low ? 'checked' : ''} ${tgBusy ? 'disabled' : ''} />
          <span>共享池低水位</span>
        </label>
      </div>
      <div class="aq-tg-actions">
        <button type="button" class="aq-btn-ghost aq-btn-xs" data-action="tg-create-bind" ${tgBusy ? 'disabled' : ''}>${esc(bindBtnLabel)}</button>
        <button type="button" class="aq-btn-ghost aq-btn-xs" data-action="tg-refresh" ${tgBusy ? 'disabled' : ''}>刷新状态</button>
        ${bound ? `<button type="button" class="aq-btn-ghost aq-btn-xs" data-action="tg-unbind" ${tgBusy ? 'disabled' : ''}>解绑</button>` : ''}
      </div>
      ${
        tgBindToken
          ? `<div class="aq-tg-token-box">
              <div class="aq-field-hint">一次性绑定指令（10 分钟有效，仅内存展示）：</div>
              <code class="aq-tg-cmd">${esc(tgBindToken.manual_command || `/bind ${tgBindToken.bind_token}`)}</code>
              ${safeDeepLink ? `<a class="aq-tg-link" href="${esc(safeDeepLink)}" target="_blank" rel="noopener noreferrer">${esc(safeDeepLink)}</a>` : ''}
            </div>`
          : ''
      }
    </div>
  `
}

let rootEl: HTMLDivElement | null = null
let noticeTimer: ReturnType<typeof setTimeout> | null = null
let domAbortController: AbortController | null = null
let autoRefreshController: PanelAutoRefreshController | null = null
let pendingFilterRequest: { win: DashboardWindow; pool: DashboardPool } | null = null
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
  const prevDashboardAt = uiState.snapshot?.connection.lastDashboardAt ?? ''
  const hadDashboard = Boolean(uiState.snapshot?.dashboard)
  const prevIdKey = uiState.snapshot
    ? `${uiState.snapshot.connection.serverUrl}|${uiState.snapshot.connection.memberEmail}|${uiState.snapshot.connection.tokenPrefix}`
    : ''
  const nextIdKey = `${next.connection.serverUrl}|${next.connection.memberEmail}|${next.connection.tokenPrefix}`
  if ((prevIdKey && prevIdKey !== nextIdKey) || next.connection.status === 'unconfigured') {
    uiState.tgStatus = null
    uiState.tgBindToken = null
    uiState.tgLoadedIdentity = ''
  }
  uiState.snapshot = next
  uiState.loading = false
  if (!uiState.draftDirty) {
    uiState.draft = { ...next.settings }
  }
  if (!uiState.configTouchedByUser) {
    uiState.configOpen = shouldAutoExpandConfig(next.settings, next.connection.status)
  }
  if (
    next.dashboard &&
    !next.dashboardError &&
    (!hadDashboard || next.connection.lastDashboardAt !== prevDashboardAt)
  ) {
    autoRefreshController?.markDashboardSynced()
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
    showNotice(res?.message || (res?.ok ? '已上传官方余量' : '上传官方余量失败'), res?.ok ? 'ok' : 'err')
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '上传官方余量失败', 'err')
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

async function requestDashboard(
  win: DashboardWindow,
  pool: DashboardPool,
  options: { silent: boolean }
): Promise<boolean> {
  if (uiState.fetchingDashboard) {
    if (!options.silent) {
      pendingFilterRequest = { win, pool }
    }
    return false
  }
  uiState.fetchingDashboard = true
  if (!options.silent) {
    if (uiState.snapshot) {
      uiState.snapshot = { ...uiState.snapshot, dashboardWindow: win, dashboardPool: pool }
    }
    render()
  }
  let ok = false
  try {
    const snap = (await window.orca.plugin.request('quota.fetchDashboard', {
      window: win,
      pool
    })) as unknown as WorkerStatusSnapshot
    applySnapshot(snap)
    ok = Boolean(snap.dashboard && !snap.dashboardError)
    if (ok) {
      autoRefreshController?.markDashboardSynced()
    }
  } catch (err) {
    if (!options.silent) {
      showNotice(err instanceof Error ? err.message : '刷新看板失败', 'err')
    }
  } finally {
    uiState.fetchingDashboard = false
    // 若静默轮询期间用户打开了配置表单，延后到收起配置后再渲染，避免打断表单输入焦点
    if (!options.silent || !uiState.configOpen) {
      render()
    }
    const nextFilter = pendingFilterRequest
    pendingFilterRequest = null
    if (
      nextFilter &&
      uiState.snapshot &&
      (nextFilter.win !== uiState.snapshot.dashboardWindow ||
        nextFilter.pool !== uiState.snapshot.dashboardPool)
    ) {
      void requestDashboard(nextFilter.win, nextFilter.pool, { silent: false })
    }
  }
  return ok
}

async function handleFilterChange(win: DashboardWindow, pool: DashboardPool): Promise<void> {
  await requestDashboard(win, pool, { silent: false })
}

async function handleDisplayModeChange(mode: DisplayMode): Promise<void> {
  const nextMode = normalizeDisplayMode(mode)
  if (uiState.snapshot?.displayMode === nextMode) return
  if (uiState.snapshot) {
    uiState.snapshot = { ...uiState.snapshot, displayMode: nextMode }
    render()
  }
  try {
    const snap = (await window.orca.plugin.request('quota.setDisplayMode', {
      displayMode: nextMode
    })) as unknown as WorkerStatusSnapshot
    applySnapshot(snap)
    render()
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '切换展示模式失败', 'err')
  }
}

async function refreshDashboardSilently(): Promise<boolean> {
  const snap = uiState.snapshot
  if (!snap) return false
  return requestDashboard(snap.dashboardWindow, snap.dashboardPool, { silent: true })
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

/** 极简 1 行顶栏：仅保留品牌 + 绿点车队胶囊 + 3 个紧凑操作按钮。 */
function renderTopBar(snap: WorkerStatusSnapshot): string {
  const conn = snap.connection
  const badge = formatConnectionBadge(conn.status, conn.paused)
  const pillLabel =
    conn.status === 'connected' && !conn.paused && conn.carpoolName ? conn.carpoolName : badge.label
  const pillTitle =
    conn.status === 'connected' && conn.memberEmail
      ? `${pillLabel} · ${conn.memberEmail}`
      : pillLabel
  const planName = String(snap.dashboard?.plan_name || '').trim()

  return `
    <header class="aq-topbar">
      <div class="aq-brand-wrap">
        <span class="aq-brand">AGY Quota</span>
        <span class="aq-pill tone-${badge.tone}" title="${esc(pillTitle)}">
          <span class="aq-pill-dot"></span>
          <span class="aq-pill-text">${esc(pillLabel)}</span>
        </span>
        ${planName ? `<span class="aq-mini-pill tone-muted" title="当前车队套餐">${esc(planName)}</span>` : ''}
      </div>
      <div class="aq-header-actions">
        ${
          conn.status !== 'unconfigured'
            ? `<button
                type="button"
                class="aq-btn-icon"
                data-action="sync-official"
                title="单次只读采集 agy usage --json 并上传官方剩余百分比与重置时间"
                ${uiState.syncingOfficial ? 'disabled' : ''}
              >
                <span class="${uiState.syncingOfficial ? 'aq-spin' : ''}">${SVG.gauge}</span>
                <span>${uiState.syncingOfficial ? '上传中…' : '上传官方余量'}</span>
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
          title="展开或收起配置与本机同步详情"
        >
          ${SVG.settings}
          <span>配置</span>
        </button>
      </div>
    </header>
  `
}

/** 仅当存在同步错误、暂停上报或本机账号不匹配时浮出一条紧凑提示条；正常态零噪音。 */
function renderAlertStrip(snap: WorkerStatusSnapshot): string {
  const conn = snap.connection
  if (conn.error) {
    return `<div class="aq-alert-strip tone-err" title="${esc(conn.error)}"><span class="aq-alert-strip-text">${esc(conn.error)}</span></div>`
  }
  if (conn.status !== 'unconfigured' && conn.paused) {
    return `
      <div class="aq-alert-strip tone-warn">
        <span class="aq-alert-strip-text">已暂停上报（个人号模式 · 仅保持心跳）</span>
        <button type="button" class="aq-btn-ghost aq-btn-xs" data-action="toggle-paused">恢复</button>
      </div>
    `
  }
  if (conn.status === 'connected' && snap.detectedAccount.matchStatus === 'mismatched') {
    return `
      <div class="aq-alert-strip tone-warn" title="当前本机 AGY 登录账号与绑定邮箱不一致，非绑定账号调用已自动跳过">
        <span class="aq-alert-strip-text">本机登录非绑定账号 · 非拼车调用已自动跳过</span>
      </div>
    `
  }
  return ''
}

function renderConfigCard(snap: WorkerStatusSnapshot): string {
  if (!uiState.configOpen) return ''
  const d = uiState.draft
  const conn = snap.connection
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
      ${
        conn.status !== 'unconfigured'
          ? `
        <div class="aq-ops-box">
          <div class="aq-identity-row">
            <div class="aq-identity-main">
              <div class="aq-carpool-line">
                <span class="aq-carpool-name" title="${esc(carpoolDisplay)}">${esc(carpoolDisplay)}</span>
                ${conn.memberRole === 'captain' ? '<span class="aq-tag aq-tag-captain">车主</span>' : ''}
              </div>
              <div class="aq-member-line" title="${esc(memberDisplay)}">${esc(memberDisplay)}</div>
            </div>
            <button
              type="button"
              class="aq-btn-icon"
              data-action="toggle-paused"
              title="${conn.paused ? '恢复后台自动上报' : '暂停后台上报'}"
            >
              ${conn.paused ? SVG.play : SVG.pause}
              <span>${conn.paused ? '恢复' : '暂停'}</span>
            </button>
          </div>
          <div class="aq-match-strip tone-${matchBanner.tone}" title="${esc(matchBanner.label)}">
            <span class="aq-match-text">${esc(matchBanner.label)}</span>
          </div>
          <div class="aq-sync-meta">
            <span>已同步 ${snap.stats.syncedUsageTotal} · 待传 ${snap.stats.pendingUsage} · 已跳过 ${snap.stats.filteredCount}</span>
            <span>${esc(formatRelativeTime(conn.lastSyncAt || conn.lastScanAt))}</span>
          </div>
        </div>
      `
          : ''
      }

      <form class="aq-form" data-form="config">
        <div class="aq-form-title">
          <span>3 参数极简上车配置</span>
          ${
            conn.tokenPrefix
              ? `<span class="aq-field-hint">凭据 ${esc(conn.tokenPrefix)}</span>`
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
              <span>自动低频上传官方余量 (agy usage)</span>
            </label>
            <button
              type="button"
              class="aq-btn-ghost aq-btn-xs"
              data-action="sync-official"
              title="手动执行一次只读 agy usage --json 并上传官方余量"
              ${uiState.syncingOfficial ? 'disabled' : ''}
            >${uiState.syncingOfficial ? '上传中…' : '上传官方余量'}</button>
          </div>
          <div class="aq-field-hint">全车 4 人只需 1 人开启，默认关闭，≥30 分钟且有新用量时低频只读采集并上传官方剩余百分比与重置时间</div>
        </div>

        <div class="aq-form-actions">
          <button type="submit" class="aq-btn-primary" ${uiState.saving ? 'disabled' : ''}>
            ${uiState.saving ? '正在自动上车...' : '保存并自动上车'}
          </button>
          ${
            conn.status !== 'unconfigured'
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
          纯只读扫描本地日志：仅上传脱敏 Token 计数，绝不读取或上传对话正文、思维链、代码路径或非绑定账号信息。
        </div>
      </form>
      ${conn.status === 'connected' ? renderMemberTelegramCard(uiState.tgStatus, uiState.tgBindToken, uiState.tgBusy) : ''}
    </section>
  `
}

/** 渲染共享池真实水位主卡（Gemini 主池高亮，Claude 池以独立紧凑副条收于底部，支持剩余/已用双模式联动）。 */
function renderSharedPoolHero(
  pool: DashboardPool,
  geminiPool: PoolSummary | undefined,
  claudePool: PoolSummary | undefined,
  enabledMembers: number,
  displayMode: DisplayMode
): string {
  const memberDivisor = Math.max(1, enabledMembers)
  const isClaudeOnly = pool === 'claude_gpt'
  const primaryPool = isClaudeOnly ? claudePool : geminiPool
  const primaryLabel = isClaudeOnly ? 'Claude & GPT 共享池' : 'Gemini 共享池'
  const primaryDotTone = isClaudeOnly ? 'tone-claude' : 'tone-gemini'

  const costUsd = primaryPool?.cost_usd ?? 0
  const refCapUsd = primaryPool?.cap_usd ?? 0
  const disp = resolvePoolDisplayState(primaryPool, displayMode)
  const hasOfficial = disp.hasOfficial
  const isLowSample = Boolean(primaryPool?.implied_pool_low_sample)
  const impliedUsd =
    !isLowSample &&
    typeof primaryPool?.implied_pool_usd === 'number' &&
    primaryPool.implied_pool_usd > 0
      ? primaryPool.implied_pool_usd
      : 0
  const effectivePoolUsd = impliedUsd > 0 ? impliedUsd : refCapUsd
  const perMemberUsd = effectivePoolUsd > 0 ? effectivePoolUsd / memberDivisor : 0
  const resetShort = hasOfficial ? formatResetShort(primaryPool?.official_reset_at) : ''
  const sourceLabel =
    primaryPool?.quota_source === 'manual_official' ? '手填校准' : 'CLI 校准'
  const heroFootText = formatPoolFootLine(
    primaryPool,
    hasOfficial,
    costUsd,
    disp.usedPct,
    refCapUsd,
    displayMode
  )
  const heroFillCls =
    disp.tone === 'ok' ? (isClaudeOnly ? 'tone-claude' : 'tone-accent') : `tone-${disp.tone}`

  const renderClaudeSubBar = (): string => {
    if (pool !== 'all' || !claudePool) return ''
    const cDisp = resolvePoolDisplayState(claudePool, displayMode)
    const cFillCls = cDisp.tone === 'ok' ? 'tone-claude' : `tone-${cDisp.tone}`
    const cLowSample = Boolean(claudePool.implied_pool_low_sample)
    const cImplied =
      !cLowSample &&
      typeof claudePool.implied_pool_usd === 'number' &&
      claudePool.implied_pool_usd > 0
        ? claudePool.implied_pool_usd
        : 0
    const cCycleShort =
      claudePool.cycle_start_is_override && claudePool.effective_cycle_start
        ? formatResetShort(claudePool.effective_cycle_start)
        : ''
    const cCapPart = cImplied > 0 ? `算 ${formatUsdCompact(cImplied)}` : `参 ${formatUsdCompact(claudePool.cap_usd)}`
    const rightText = `${cDisp.subBadgePrefix} · ${formatUsd(claudePool.cost_usd)} / ${cCapPart}`
    const subTitleParts = [
      'Claude & GPT 独立配额池',
      cCycleShort ? `自 ${cCycleShort} 起算` : '',
      cLowSample ? '已用不足 5%，暂按参考池均摊' : ''
    ].filter(Boolean)

    return `
      <div class="aq-subpool-row">
        <span class="aq-subpool-name">
          <span class="aq-pool-dot tone-claude"></span>
          Claude 池
        </span>
        <div class="aq-subpool-bar-wrap">
          <div class="aq-bar-track aq-bar-thin">
            <div class="aq-bar-fill ${cFillCls}" style="width: ${cDisp.barWidthPct}%"></div>
          </div>
        </div>
        <span class="aq-subpool-val aq-num" title="${esc(subTitleParts.join(' · '))}">${esc(rightText)}</span>
      </div>
    `
  }

  return `
    <section class="aq-card aq-hero-card">
      <div class="aq-hero-head">
        <div class="aq-hero-title-wrap">
          <span class="aq-pool-dot ${primaryDotTone}"></span>
          <span class="aq-hero-title">${esc(primaryLabel)}</span>
          <span class="aq-mini-pill ${hasOfficial ? 'tone-ok' : 'tone-muted'}">
            ${esc(hasOfficial ? sourceLabel : '静态参考')}
          </span>
        </div>
        ${
          hasOfficial
            ? `<span class="aq-hero-reset aq-num">${esc(resetShort ? `${resetShort} 重置` : '实时校准')}</span>`
            : `<button
                type="button"
                class="aq-btn-ghost aq-btn-xs"
                data-action="sync-official"
                ${uiState.syncingOfficial ? 'disabled' : ''}
              >${uiState.syncingOfficial ? '上传中…' : '上传官方余量'}</button>`
        }
      </div>

      <div class="aq-hero-body">
        <div class="aq-hero-primary">
          <span class="aq-hero-big tone-${disp.tone} aq-num">${esc(disp.heroPctText)}</span>
          <span class="aq-hero-big-label">${esc(disp.heroLabelText)}</span>
        </div>
        <div class="aq-hero-caps">
          ${
            hasOfficial
              ? `
            <div class="aq-hero-cap-item" title="${esc(isLowSample ? '官方已用不足 5%，暂按参考池均摊' : '实时计算满池 = 全车已报 ÷ 官方已用%')}">
              <span class="aq-hero-cap-label">实测满池</span>
              <span class="aq-hero-cap-val aq-num">${esc(impliedUsd > 0 ? `≈ ${formatUsdCompact(impliedUsd)}` : isLowSample ? '暂按参考' : '待≥5%')}</span>
            </div>
            <div class="aq-hero-cap-item" title="按当前 ${memberDivisor} 位在车成员均摊">
              <span class="aq-hero-cap-label">${impliedUsd > 0 ? '人均可用' : '人均参考'}</span>
              <span class="aq-hero-cap-val aq-num">${esc(impliedUsd > 0 ? `≈ ${formatUsdCompact(perMemberUsd)}` : formatUsdCompact(perMemberUsd))}</span>
            </div>
          `
              : `
            <div class="aq-hero-cap-item">
              <span class="aq-hero-cap-label">全车已报</span>
              <span class="aq-hero-cap-val aq-num">${esc(formatUsd(costUsd))}</span>
            </div>
            <div class="aq-hero-cap-item">
              <span class="aq-hero-cap-label">人均参考</span>
              <span class="aq-hero-cap-val aq-num">${esc(formatUsdCompact(perMemberUsd))}</span>
            </div>
          `
          }
        </div>
      </div>

      <div class="aq-bar-track">
        <div class="aq-bar-fill ${heroFillCls}" style="width: ${disp.barWidthPct}%"></div>
      </div>

      <div class="aq-hero-foot aq-num">
        <span class="aq-hero-foot-text" title="${esc(heroFootText)}">${esc(heroFootText)}</span>
      </div>

      ${renderClaudeSubBar()}
    </section>
  `
}

/** 紧贴共享池主卡下方的「我的本周配额」聚焦高亮条（个人指标随剩余/已用联动，占全队保持不变）。 */
function renderSelfFocusStrip(
  win: DashboardWindow,
  members: MemberCard[],
  memberEmail: string,
  displayMode: DisplayMode
): string {
  const normEmail = normalizeEmail(memberEmail)
  const selfCard =
    members.find((m) => m.is_self) ??
    (normEmail ? members.find((m) => normalizeEmail(m.email ?? '') === normEmail) : undefined)
  if (!selfCard) return ''

  const q = resolveMemberDisplayState(selfCard, displayMode)
  const capText = q.isCalibrated
    ? `/ 个人可用 ≈ ${formatUsdCompact(q.effectiveCapUsd)}`
    : `/ 个人参考 ${formatUsdCompact(q.effectiveCapUsd)}`
  const capTitle = q.isCalibrated
    ? `实测满池均摊 ${formatUsd(q.effectiveCapUsd)}（静态参考均摊 ${formatUsd(q.referenceCapUsd)}）`
    : `静态参考均摊 ${formatUsd(q.effectiveCapUsd)}`
  const personalTitle = q.isRemaining
    ? q.isOver
      ? `个人已超出均摊额度 ${formatPercent(q.overPct)}`
      : `个人剩余约 ${formatUsd(q.remainingUsd)}（已用 ${formatPercent(q.effectiveUsedPct)}）`
    : `${q.personalLabel}：本人已用 ÷ 个人可用额度`

  return `
    <section class="aq-self-focus" aria-label="我的配额聚焦">
      <div class="aq-self-left">
        <div class="aq-self-kicker-row">
          <span class="aq-self-kicker">${esc(formatSelfFocusTitle(win))}</span>
          <span class="aq-self-name" title="${esc(selfCard.name)}">· ${esc(selfCard.name)}</span>
        </div>
        <div class="aq-self-money">
          <span class="aq-self-cost aq-num">${esc(formatUsd(selfCard.cost_usd))}</span>
          <span class="aq-self-cap aq-num" title="${esc(capTitle)}">${esc(capText)}</span>
        </div>
      </div>

      <div class="aq-self-ratios">
        <div class="aq-self-metric" title="${esc(personalTitle)}">
          <span class="aq-self-pct tone-${q.tone} aq-num">${esc(q.selfFocusValueText)}</span>
          <span class="aq-self-pct-label">${esc(q.selfFocusLabelText)}</span>
        </div>
        <span class="aq-self-sep" aria-hidden="true"></span>
        <div class="aq-self-metric" title="占全队比例：本人已用 ÷ 全车已报总和（均摊基准 ${esc(formatPercent(selfCard.share_pct))}）">
          <span class="aq-self-pct tone-accent aq-num">${esc(formatPercent(q.teamSharePct))}</span>
          <span class="aq-self-pct-label">占全队</span>
        </div>
      </div>
    </section>
  `
}

/** 清爽双列成员卡片：个人额度条联动剩余/已用，占全队已用（带均摊竖线）不受切换影响。 */
function renderMemberCard(member: MemberCard, displayMode: DisplayMode): string {
  const q = resolveMemberDisplayState(member, displayMode)
  const hb = formatHeartbeatLabel(member.heartbeat_status)
  const teamBarW = clampProgressPct(q.teamSharePct)
  const capShort = q.isRemaining
    ? q.isOver
      ? `超 ${formatUsd(member.cost_usd - q.effectiveCapUsd)}`
      : `剩 ${formatUsdCompact(q.remainingUsd)}`
    : q.isCalibrated
      ? `均摊 ≈ ${formatUsdCompact(q.effectiveCapUsd)}`
      : `均摊 ${formatUsdCompact(q.effectiveCapUsd)}`
  const footTitle = q.isCalibrated
    ? `实测满池均摊 ${formatUsd(q.effectiveCapUsd)} · 静态参考均摊 ${formatUsd(q.referenceCapUsd)}`
    : `静态参考均摊 ${formatUsd(q.effectiveCapUsd)}`

  const alertRules = Array.isArray(member.rule_statuses)
    ? member.rule_statuses.filter((r) => r.status === 'warn' || r.status === 'critical')
    : []
  const rulePillsHtml =
    alertRules.length > 0
      ? `<div class="aq-rule-pills">${alertRules
          .slice(0, 2)
          .map(
            (r) =>
              `<span class="aq-rule-pill ${r.status === 'critical' ? 'tone-over' : 'tone-warn'}" title="${esc(`${r.name}: ${formatUsd(r.spent_usd)} / ${formatUsd(r.base_usd)}`)}">${esc(r.name)} ${esc(formatPercent(r.used_pct))}</span>`
          )
          .join('')}</div>`
      : ''

  return `
    <article class="aq-member-card ${member.is_self ? 'is-self' : ''}">
      <div class="aq-member-top">
        <div class="aq-member-name-wrap">
          <span class="aq-hb-dot tone-${hb.tone}" title="${esc(hb.label)}"></span>
          <span class="aq-member-name" title="${esc(member.name)}">${esc(member.name)}</span>
          ${member.is_self ? '<span class="aq-tag aq-tag-self">我</span>' : ''}
        </div>
        <span class="aq-member-cost aq-num">${esc(formatUsd(member.cost_usd))}</span>
      </div>

      ${rulePillsHtml}

      <div class="aq-ratio-block">
        <div class="aq-ratio-meta">
          <span>${esc(q.displayLabel)}</span>
          <strong class="aq-ratio-val tone-${q.tone} aq-num">${esc(q.displayValueText)}</strong>
        </div>
        <div class="aq-bar-track aq-bar-thin">
          <div class="aq-bar-fill tone-${q.tone}" style="width: ${q.barWidthPct}%"></div>
        </div>
      </div>

      <div class="aq-ratio-block">
        <div class="aq-ratio-meta">
          <span>占全队已用</span>
          <strong class="aq-ratio-val tone-accent aq-num">${esc(formatPercent(q.teamSharePct))}</strong>
        </div>
        <div class="aq-bar-track aq-bar-thin has-benchmark">
          <div class="aq-bar-fill tone-accent" style="width: ${teamBarW}%"></div>
          <span class="aq-benchmark" style="left: ${q.benchmarkPct}%" title="均摊基准 ${esc(formatPercent(member.share_pct))}"></span>
        </div>
      </div>

      <div class="aq-member-foot aq-num">
        <span class="aq-member-foot-item" title="${esc(footTitle)}">${esc(capShort)}</span>
        <span class="aq-member-foot-item">${member.event_count} 次</span>
      </div>
    </article>
  `
}

function renderDashboardArea(snap: WorkerStatusSnapshot): string {
  if (snap.connection.status === 'unconfigured') {
    return ''
  }

  const win = snap.dashboardWindow
  const pool = snap.dashboardPool
  const displayMode = normalizeDisplayMode(snap.displayMode)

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
      <div class="aq-filters-right">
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
        <div class="aq-seg aq-seg-2" role="tablist" aria-label="配额显示方式">
          ${DISPLAY_MODE_OPTIONS.map(
            (opt) => `
            <button
              type="button"
              class="aq-seg-btn ${displayMode === opt.value ? 'is-active' : ''}"
              role="tab"
              aria-selected="${displayMode === opt.value ? 'true' : 'false'}"
              data-display-mode="${opt.value}"
            >${esc(opt.label)}</button>
          `
          ).join('')}
        </div>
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
  const members = snap.dashboard.members ?? []
  const geminiPool = team.pools?.gemini
  const claudePool = team.pools?.claude_gpt
  const enabledMembers = team.enabled_members || members.length || 1

  return `
    ${filtersHtml}
    ${snap.dashboardError ? `<div class="aq-alert-err">${esc(snap.dashboardError)}</div>` : ''}

    ${renderSharedPoolHero(pool, geminiPool, claudePool, enabledMembers, displayMode)}
    ${renderSelfFocusStrip(win, members, snap.connection.memberEmail, displayMode)}

    <div class="aq-section-head">
      <span class="aq-section-title">全队成员（${members.length}）</span>
      <span class="aq-field-hint aq-num">${team.event_count} 次 · 缓存 ${esc(formatPercent(team.cache_hit_rate))}</span>
    </div>

    <div class="aq-member-list">
      ${
        members.length > 0
          ? members.map((m) => renderMemberCard(m, displayMode)).join('')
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
      ${renderTopBar(snap)}
      ${renderAlertStrip(snap)}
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
        '[data-action], [data-window], [data-pool], [data-display-mode]'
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
        if (uiState.configOpen && uiState.snapshot?.connection.status === 'connected') {
          const idKey = `${uiState.snapshot.connection.serverUrl}|${uiState.snapshot.connection.memberEmail}|${uiState.snapshot.connection.tokenPrefix}`
          if (uiState.tgLoadedIdentity !== idKey) {
            uiState.tgLoadedIdentity = idKey
            void handleTgRefresh(true)
          }
        }
        return
      }
      if (action === 'tg-refresh') {
        void handleTgRefresh(false)
        return
      }
      if (action === 'tg-create-bind') {
        void handleTgCreateBindToken()
        return
      }
      if (action === 'tg-unbind') {
        void handleTgUnbind()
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
        return
      }

      const mode = target.dataset.displayMode as DisplayMode | undefined
      if (mode && uiState.snapshot) {
        void handleDisplayModeChange(mode)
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
      if (!el) return
      if (el.dataset.tgPref) {
        void handleTgPrefToggle(el.dataset.tgPref, el.checked)
        return
      }
      if (!el.dataset.field) return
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

async function handleTgRefresh(silent: boolean): Promise<void> {
  if (uiState.tgBusy) return
  uiState.tgBusy = true
  render()
  try {
    const res = (await window.orca.plugin.request('quota.tgGetStatus')) as unknown as MemberTelegramStatus
    uiState.tgStatus = res
    if (!silent) showNotice('Telegram 推送状态已刷新', 'ok')
  } catch (err) {
    if (!silent) showNotice(err instanceof Error ? err.message : '读取 Telegram 状态失败', 'err')
  } finally {
    uiState.tgBusy = false
    render()
  }
}

async function handleTgCreateBindToken(): Promise<void> {
  if (uiState.tgBusy) return
  uiState.tgBusy = true
  render()
  try {
    const res = (await window.orca.plugin.request(
      'quota.tgCreateBindToken'
    )) as unknown as MemberTelegramBindToken
    uiState.tgBindToken = res
    showNotice('已生成 10 分钟一次性绑定码', 'ok')
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '生成绑定码失败', 'err')
  } finally {
    uiState.tgBusy = false
    render()
  }
}

async function handleTgPrefToggle(prefKey: string, value: boolean): Promise<void> {
  if (uiState.tgBusy) return
  uiState.tgBusy = true
  render()
  try {
    const payload: Record<string, boolean> = {}
    if (prefKey === 'notify_alerts' || prefKey === 'notify_digest' || prefKey === 'notify_pool_low') {
      payload[prefKey] = value
    }
    const res = (await window.orca.plugin.request(
      'quota.tgUpdatePrefs',
      payload
    )) as unknown as MemberTelegramStatus
    uiState.tgStatus = res
    showNotice('个人 Telegram 推送偏好已保存', 'ok')
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '保存推送偏好失败', 'err')
  } finally {
    uiState.tgBusy = false
    render()
  }
}

async function handleTgUnbind(): Promise<void> {
  if (uiState.tgBusy) return
  uiState.tgBusy = true
  render()
  try {
    await window.orca.plugin.request('quota.tgUnbind')
    uiState.tgBindToken = null
    if (uiState.tgStatus) {
      uiState.tgStatus = { ...uiState.tgStatus, bound: false, tg_user_id_mask: '' }
    }
    showNotice('已解除个人 Telegram 推送绑定', 'ok')
  } catch (err) {
    showNotice(err instanceof Error ? err.message : '解绑失败', 'err')
  } finally {
    uiState.tgBusy = false
    render()
  }
}

function cleanup(): void {
  autoRefreshController?.dispose()
  autoRefreshController = null
  pendingFilterRequest = null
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

  autoRefreshController = createPanelAutoRefreshController({
    intervalMs: PANEL_POLL_INTERVAL_MS,
    visibilityThrottleMs: PANEL_VISIBILITY_THROTTLE_MS,
    isHidden: () => document.hidden,
    canRefresh: () =>
      isPanelDashboardRefreshEligible({
        snapshot: uiState.snapshot,
        configOpen: uiState.configOpen,
        saving: uiState.saving,
        syncing: uiState.syncing,
        fetchingDashboard: uiState.fetchingDashboard
      }),
    onRefresh: refreshDashboardSilently
  })

  document.addEventListener(
    'visibilitychange',
    () => {
      autoRefreshController?.handleVisibilityChange()
    },
    { signal }
  )
  window.addEventListener(
    'focus',
    () => {
      autoRefreshController?.handleFocus()
    },
    { signal }
  )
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
  autoRefreshController.start()
  void loadInitialState()
}

if (typeof document !== 'undefined' && typeof window !== 'undefined' && typeof window.orca !== 'undefined') {
  bootstrap()
}
