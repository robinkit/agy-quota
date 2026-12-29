// 面板状态纯函数、自动刷新控制器与样式契约单元测试。
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { assert, mockHost, mountWorker, test } from 'orca/testing'
import type { HttpRequestSpec, HttpResponseData, HttpTransport } from './api-client'
import {
  clampProgressPct,
  createPanelAutoRefreshController,
  formatAccountMatchBanner,
  formatConnectionBadge,
  formatHeartbeatLabel,
  formatPercent,
  formatPoolFootLine,
  formatRelativeTime,
  formatSelfFocusTitle,
  formatTokensCompact,
  formatUsd,
  formatUsdCompact,
  isPanelDashboardRefreshEligible,
  PANEL_POLL_INTERVAL_MS,
  PANEL_VISIBILITY_THROTTLE_MS,
  POOL_OPTIONS,
  resolveMemberDisplayState,
  resolveMemberEffectiveQuota,
  resolvePoolDisplayState,
  resolveProgressTone,
  shouldAutoExpandConfig,
  validateCoreConfigForm
} from './panel-state'
import { PANEL_CSS } from './panel-styles'
import { renderMemberTelegramCard } from './panel'
import {
  DEFAULT_SETTINGS,
  formatOfficialQuotaSummary,
  STORAGE_AUTH_KEY,
  STORAGE_PANEL_PREFS_KEY,
  type MemberCard,
  type WorkerStatusSnapshot
} from './protocol'
import { createWorkerActivation, deactivate } from './worker'

test('validateCoreConfigForm 正确校验并规范化 3 参数表单', () => {
  const ok = validateCoreConfigForm({
    serverUrl: 'quota.example.com/',
    carpoolCode: 'agy abcd 2345 wxyz',
    email: '  Alice@Gmail.COM '
  })
  assert.equal(ok.valid, true)
  assert.equal(ok.normalized.serverUrl, 'https://quota.example.com')
  assert.equal(ok.normalized.carpoolCode, 'AGY-ABCD-2345-WXYZ')
  assert.equal(ok.normalized.email, 'alice@gmail.com')

  const badEmail = validateCoreConfigForm({
    serverUrl: 'quota.example.com',
    carpoolCode: 'AGY-ABCD-2345-WXYZ',
    email: 'not-an-email'
  })
  assert.equal(badEmail.valid, false)
  assert.match(badEmail.error, /邮箱/)

  const missingCode = validateCoreConfigForm({
    serverUrl: 'quota.example.com',
    carpoolCode: '',
    email: 'alice@gmail.com'
  })
  assert.equal(missingCode.valid, false)
  assert.match(missingCode.error, /拼车码/)
})

test('格式化函数与进度条色调边界正确', () => {
  assert.equal(formatUsd(0), '$0.00')
  assert.equal(formatUsd(0.0034), '$0.0034')
  assert.equal(formatUsd(12.345), '$12.35')
  assert.equal(formatPercent(25.67), '25.7%')
  assert.equal(formatTokensCompact(850), '850')
  assert.equal(formatTokensCompact(12_500), '12.5K')
  assert.equal(formatTokensCompact(3_400_000), '3.4M')
  assert.equal(clampProgressPct(-5), 0)
  assert.equal(clampProgressPct(135), 100)
  assert.equal(resolveProgressTone(50), 'ok')
  assert.equal(resolveProgressTone(74.9), 'ok')
  assert.equal(resolveProgressTone(75), 'warn')
  assert.equal(resolveProgressTone(85), 'warn')
  assert.equal(resolveProgressTone(94.9), 'warn')
  assert.equal(resolveProgressTone(95), 'over')
  assert.equal(resolveProgressTone(105), 'over')
  assert.equal(formatUsdCompact(1526.5), '$1,527')
  assert.equal(formatUsdCompact(381.63), '$382')
  assert.equal(formatUsdCompact(50), '$50')
  assert.equal(formatUsdCompact(12.5), '$12.50')
  assert.equal(formatSelfFocusTitle('7d'), '我的本周配额')
  assert.equal(formatSelfFocusTitle('5h'), '我的 5h 配额')
  assert.deepEqual(
    POOL_OPTIONS.map((o) => o.label),
    ['全部', 'Gemini', 'Claude']
  )
})

test('resolveMemberEffectiveQuota 在已校准与未校准状态下精确解析双比例口径', () => {
  const baseMember: MemberCard = {
    id: 1,
    name: 'Alice',
    device_count: 1,
    is_self: true,
    role: 'member',
    enabled: true,
    share_weight: 1,
    share_pct: 25,
    quota_cap_usd: 612.5,
    cost_usd: 169.13,
    team_share_pct: 34.8,
    quota_usage_pct: 27.61,
    quota_status: 'ok',
    input_tokens: 1000,
    cache_read_tokens: 2000,
    output_tokens: 500,
    cache_hit_rate: 66.7,
    event_count: 120,
    heartbeat_status: 'online',
    last_heartbeat_at: '2026-12-24T00:00:00Z',
    agent_version: '0.6.2',
    agent_os: 'windows/amd64',
    account_match_status: 'matched',
    account_masked: 'al***@gmail.com',
    filtered_count: 0
  }

  // 1. 已校准：优先采用实测均摊额度 $381.63 与 effective_used_pct=44.32%
  const calibrated = resolveMemberEffectiveQuota({
    ...baseMember,
    effective_cap_usd: 381.63,
    effective_cap_source: 'calibrated',
    effective_used_pct: 44.32,
    reference_cap_usd: 612.5
  })
  assert.equal(calibrated.isCalibrated, true)
  assert.equal(calibrated.effectiveCapUsd, 381.63)
  assert.equal(calibrated.referenceCapUsd, 612.5)
  assert.equal(calibrated.effectiveUsedPct, 44.32)
  assert.equal(calibrated.personalLabel, '个人实测额度')
  assert.equal(calibrated.tone, 'ok')
  assert.equal(calibrated.teamSharePct, 34.8)
  assert.equal(calibrated.benchmarkPct, 25)

  // 2. 未校准：回退静态参考均摊 $612.50
  const reference = resolveMemberEffectiveQuota({
    ...baseMember,
    effective_cap_usd: 612.5,
    effective_cap_source: 'reference',
    effective_used_pct: 27.61,
    reference_cap_usd: 612.5
  })
  assert.equal(reference.isCalibrated, false)
  assert.equal(reference.effectiveCapUsd, 612.5)
  assert.equal(reference.personalLabel, '个人参考额度')

  // 3. 兼容旧服务端（不含新字段）：自动回退 quota_cap_usd
  const legacy = resolveMemberEffectiveQuota(baseMember)
  assert.equal(legacy.isCalibrated, false)
  assert.equal(legacy.effectiveCapUsd, 612.5)
  assert.ok(Math.abs(legacy.effectiveUsedPct - 27.61) < 0.05)
})

test('连接状态、本机账号匹配横幅与相对时间展示正确', () => {
  assert.equal(formatConnectionBadge('connected', false).tone, 'ok')
  assert.equal(formatConnectionBadge('connected', true).tone, 'warn')
  assert.equal(formatConnectionBadge('error', false).tone, 'err')

  const matched = formatAccountMatchBanner('matched', 'al***@gmail.com', 'orca_log')
  assert.equal(matched.tone, 'ok')
  assert.ok(matched.label.includes('al***@gmail.com'))

  const mismatched = formatAccountMatchBanner('mismatched', '', 'cli_log')
  assert.equal(mismatched.tone, 'warn')
  assert.ok(mismatched.label.includes('已跳过'))

  assert.equal(formatHeartbeatLabel('online').tone, 'ok')
  assert.equal(formatRelativeTime('2026-12-23T00:00:00Z', Date.parse('2026-12-23T00:00:05Z')), '刚刚')
  assert.equal(formatRelativeTime('2026-12-23T00:00:00Z', Date.parse('2026-12-23T00:03:00Z')), '3 分钟前')
  assert.equal(shouldAutoExpandConfig(DEFAULT_SETTINGS, 'unconfigured'), true)
})

test('PANEL_CSS 包含 Orca 双主题变量、极简顶栏、共享池主卡、我的配额条与双列双比例成员卡规则', () => {
  assert.ok(PANEL_CSS.includes('var(--orca-background'))
  assert.ok(PANEL_CSS.includes('html.dark'))
  assert.ok(PANEL_CSS.includes('overflow-x: hidden'))
  assert.ok(PANEL_CSS.includes('.aq-topbar'))
  assert.ok(PANEL_CSS.includes('.aq-hero-card'))
  assert.ok(PANEL_CSS.includes('.aq-subpool-row'))
  assert.ok(PANEL_CSS.includes('.aq-self-focus'))
  assert.ok(PANEL_CSS.includes('.aq-benchmark'))
  assert.ok(PANEL_CSS.includes('justify-content: space-between'))
  assert.ok(PANEL_CSS.includes('repeat(2, minmax(0, 1fr))'))
  assert.ok(PANEL_CSS.includes('@media (min-width: 460px)'))
  assert.ok(PANEL_CSS.includes('.aq-toggle-card'))
  assert.ok(PANEL_CSS.includes('.aq-seg'))
  assert.ok(PANEL_CSS.includes('.aq-seg-btn'))
  assert.ok(PANEL_CSS.includes('.aq-seg-2'))
  assert.ok(!PANEL_CSS.includes('.aq-mode-pill'))
  assert.ok(!PANEL_CSS.includes('.aq-mode-btn'))
})

test('formatOfficialQuotaSummary 正确格式化官方余量提示', () => {
  assert.equal(
    formatOfficialQuotaSummary([
      { bucket_id: 'gemini-weekly', remaining_fraction: 0.69, observed_at: '2026-12-24T00:00:00Z' },
      { bucket_id: '3p-weekly', remaining_fraction: 0.48, observed_at: '2026-12-24T00:00:00Z' }
    ]),
    '已上传官方余量：Gemini 剩 69% · Claude/GPT 剩 48%'
  )
  assert.equal(
    formatOfficialQuotaSummary([
      { bucket_id: 'gemini-5h', remaining_fraction: 0.82, observed_at: '2026-12-24T00:00:00Z' }
    ]),
    '已上传官方余量：Gemini 剩 82%'
  )
  assert.equal(formatOfficialQuotaSummary([]), '已上传官方余量')
})

test('formatPoolFootLine 兼容手动周期起算时间与 <5% 低样本防抖提示', () => {
  const lowSampleLine = formatPoolFootLine(
    {
      pool: 'gemini',
      label: 'Gemini 池',
      cost_usd: 18.5,
      cap_usd: 2400,
      usage_pct_of_cap: 0.77,
      event_count: 12,
      cap_5h_usd: 600,
      cap_7d_usd: 2400,
      official_available: true,
      official_remaining_pct: 98.4,
      official_used_pct: 1.6,
      cycle_start_override: '2026-12-25T00:00:00Z',
      effective_cycle_start: '2026-12-25T00:00:00Z',
      cycle_start_is_override: true,
      implied_pool_low_sample: true
    },
    true,
    18.5,
    1.6,
    2400
  )
  assert.ok(lowSampleLine.includes('起算'))
  assert.ok(lowSampleLine.includes('已用不足 5%，暂按参考池均摊'))
  assert.ok(lowSampleLine.includes('$18.50'))

  const normalLine = formatPoolFootLine(
    {
      pool: 'claude_gpt',
      label: 'Claude & GPT 池',
      cost_usd: 20,
      cap_usd: 50,
      usage_pct_of_cap: 40,
      event_count: 10,
      cap_5h_usd: 25,
      cap_7d_usd: 50,
      official_available: true,
      official_remaining_pct: 66.7,
      official_used_pct: 33.3,
      cycle_start_is_override: false,
      implied_pool_low_sample: false
    },
    true,
    20,
    33.3,
    50
  )
  assert.ok(!normalLine.includes('起算'))
  assert.ok(!normalLine.includes('已用不足 5%'))
  assert.ok(normalLine.includes('全车已报 $20.00'))
})

test('isPanelDashboardRefreshEligible 准确门控配置态、未连接态与进行中请求', () => {
  const baseSnap: WorkerStatusSnapshot = {
    settings: {
      ...DEFAULT_SETTINGS,
      serverUrl: 'https://quota.example.com',
      carpoolCode: 'AGY-ABCD-2345-WXYZ',
      email: 'alice@gmail.com'
    },
    connection: {
      status: 'connected',
      error: '',
      serverUrl: 'https://quota.example.com',
      carpoolName: '测试车队',
      memberName: 'Alice',
      memberEmail: 'alice@gmail.com',
      memberRole: 'member',
      tokenPrefix: 'agy_dev_1234...',
      strictAccountMatch: true,
      paused: false,
      lastScanAt: '',
      lastSyncAt: '',
      lastDashboardAt: ''
    },
    detectedAccount: { masked: 'al***@gmail.com', source: 'orca_log', matchStatus: 'matched' },
    stats: { filesDiscovered: 0, pendingUsage: 0, syncedUsageTotal: 0, filteredCount: 0 },
    dashboard: null,
    dashboardWindow: '7d',
    dashboardPool: 'all',
    dashboardError: ''
  }

  assert.equal(
    isPanelDashboardRefreshEligible({
      snapshot: baseSnap,
      configOpen: false,
      saving: false,
      syncing: false,
      fetchingDashboard: false
    }),
    true
  )
  assert.equal(
    isPanelDashboardRefreshEligible({
      snapshot: baseSnap,
      configOpen: true,
      saving: false,
      syncing: false,
      fetchingDashboard: false
    }),
    false
  )
  assert.equal(
    isPanelDashboardRefreshEligible({
      snapshot: baseSnap,
      configOpen: false,
      saving: false,
      syncing: false,
      fetchingDashboard: true
    }),
    false
  )
  assert.equal(
    isPanelDashboardRefreshEligible({
      snapshot: { ...baseSnap, connection: { ...baseSnap.connection, status: 'unconfigured' } },
      configOpen: false,
      saving: false,
      syncing: false,
      fetchingDashboard: false
    }),
    false
  )
  assert.equal(
    isPanelDashboardRefreshEligible({
      snapshot: { ...baseSnap, connection: { ...baseSnap.connection, status: 'error', tokenPrefix: '' } },
      configOpen: false,
      saving: false,
      syncing: false,
      fetchingDashboard: false
    }),
    false
  )
  assert.equal(
    isPanelDashboardRefreshEligible({
      snapshot: { ...baseSnap, connection: { ...baseSnap.connection, status: 'error' } },
      configOpen: false,
      saving: false,
      syncing: false,
      fetchingDashboard: false
    }),
    true
  )
})

test('面板可见时按 20s 轻量轮询、隐藏停止跳过、切回可见超 5s 即时刷新且零多余 storage.set', async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-quota-panel-poll-'))
  try {
    let dashboardCalls = 0
    let ingestCalls = 0
    let currentNow = Date.UTC(2026, 11, 25, 2, 0, 0)

    const transport: HttpTransport = async (req: HttpRequestSpec): Promise<HttpResponseData> => {
      const urlObj = new URL(req.url)
      if (urlObj.pathname === '/api/carpool/join') {
        return {
          status: 201,
          body: JSON.stringify({
            carpool: { id: 1, name: '家庭组', strict_account_match: true },
            member: { id: 1, email: 'alice@gmail.com', name: 'Alice', role: 'member' },
            device_token: 'agy_dev_panel_poll_token',
            reclaimed: false
          })
        }
      }
      if (urlObj.pathname === '/api/agent/config') {
        return {
          status: 200,
          body: JSON.stringify({
            carpool_id: 1,
            carpool_name: '家庭组',
            member_name: 'Alice',
            member_email: 'alice@gmail.com',
            member_role: 'member',
            bound_accounts: ['alice@gmail.com'],
            bound_accounts_raw: 'alice@gmail.com',
            bound_accounts_configured: true,
            strict_account_match: true,
            updated_at: '2026-12-25T02:00:00Z'
          })
        }
      }
      if (urlObj.pathname === '/api/ingest') {
        ingestCalls += 1
        return {
          status: 200,
          body: JSON.stringify({
            ok: true,
            carpool_name: '家庭组',
            member_name: 'Alice',
            member_email: 'alice@gmail.com',
            usage_inserted: 0
          })
        }
      }
      if (urlObj.pathname === '/api/dashboard') {
        dashboardCalls += 1
        return {
          status: 200,
          body: JSON.stringify({
            window: urlObj.searchParams.get('window') || '7d',
            pool: urlObj.searchParams.get('pool') || 'all',
            window_start: '2026-12-18T00:00:00Z',
            window_end: '2026-12-25T00:00:00Z',
            timezone: 'Asia/Shanghai (UTC+8)',
            role: 'member',
            is_owner: false,
            can_manage_carpool: false,
            carpool: {
              id: 1,
              name: '家庭组',
              code_hint: 'AGY-****-WXYZ',
              max_seats: 4,
              used_seats: 2,
              remaining_seats: 2,
              locked: false,
              strict_account_match: true
            },
            current_member: { id: 1, email: 'alice@gmail.com', name: 'Alice', role: 'member' },
            team: {
              total_cost_usd: 10 * dashboardCalls,
              pool_cap_usd: 200,
              cap_label: '7d',
              usage_pct_of_cap: 5 * dashboardCalls,
              input_tokens: 1000,
              cache_read_tokens: 0,
              output_tokens: 200,
              cache_hit_rate: 0,
              event_count: dashboardCalls,
              enabled_members: 2,
              pools: {}
            },
            members: []
          })
        }
      }
      return { status: 404, body: JSON.stringify({ error: 'not found' }) }
    }

    const host = mockHost({
      capabilities: ['storage:own', 'settings:own'],
      settings: {
        serverUrl: 'quota.example.com',
        carpoolCode: 'AGY-ABCD-2345-WXYZ',
        email: 'alice@gmail.com',
        syncIntervalSec: 15,
        paused: false,
        statusBarEnabled: false
      }
    })

    const storageSetCalls: Array<{ key: string; value: unknown }> = []
    const baseActivate = createWorkerActivation({
      transport,
      sourceRoots: [],
      appStoragePath: path.join(dir, 'missing-app-storage.json'),
      stateFilePath: path.join(dir, 'state.json'),
      tzOffsetMinutes: 0,
      nowMs: () => currentNow,
      autoStartBackground: false
    })

    const worker = await mountWorker(
      {
        default: async (orca) => {
          const origSet = orca.storage.set.bind(orca.storage)
          return baseActivate({
            ...orca,
            storage: {
              ...orca.storage,
              set: async (key, value) => {
                storageSetCalls.push({ key, value })
                return origSet(key, value)
              }
            }
          })
        },
        deactivate
      },
      { host }
    )

    try {
      // 1. 首次同步完成上车与首屏看板（join 写入 1 次 auth，panelPrefs 0 次写入）
      let latestSnap = (await worker.request('quota.syncNow')) as WorkerStatusSnapshot
      assert.equal(dashboardCalls, 1)
      assert.equal(ingestCalls, 1)
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_AUTH_KEY).length, 1)
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_PANEL_PREFS_KEY).length, 0)

      // 2. 用可控虚拟定时器与真实 Worker 联动测试面板自动刷新控制器
      let hidden = false
      let configOpen = false
      let fetchingDashboard = false
      let registeredIntervalMs = 0
      let intervalCb: (() => void) | null = null
      let fakeTimerSeq = 0
      const activeTimers = new Set<number>()

      const flushMicrotasks = async () => {
        for (let i = 0; i < 6; i++) {
          await new Promise((r) => setTimeout(r, 5))
        }
      }

      const controller = createPanelAutoRefreshController({
        intervalMs: PANEL_POLL_INTERVAL_MS,
        visibilityThrottleMs: PANEL_VISIBILITY_THROTTLE_MS,
        nowMs: () => currentNow,
        isHidden: () => hidden,
        canRefresh: () =>
          isPanelDashboardRefreshEligible({
            snapshot: latestSnap,
            configOpen,
            saving: false,
            syncing: false,
            fetchingDashboard
          }),
        onRefresh: async () => {
          fetchingDashboard = true
          try {
            latestSnap = (await worker.request('quota.fetchDashboard', {
              window: latestSnap.dashboardWindow,
              pool: latestSnap.dashboardPool
            })) as WorkerStatusSnapshot
            return Boolean(latestSnap.dashboard && !latestSnap.dashboardError)
          } finally {
            fetchingDashboard = false
          }
        },
        setIntervalFn: (cb, ms) => {
          registeredIntervalMs = ms
          intervalCb = cb
          fakeTimerSeq += 1
          activeTimers.add(fakeTimerSeq)
          return fakeTimerSeq as unknown as ReturnType<typeof setInterval>
        },
        clearIntervalFn: (id) => {
          activeTimers.delete(id as unknown as number)
          intervalCb = null
        }
      })

      controller.markDashboardSynced(currentNow)
      controller.start()
      assert.equal(registeredIntervalMs, 20_000)
      assert.equal(controller.isTimerRunning(), true)

      // 3. 面板可见且满 20s -> 轻量拉取 quota.fetchDashboard（不触发 syncNow / ingest）
      currentNow += 20_000
      intervalCb?.()
      await flushMicrotasks()
      assert.equal(dashboardCalls, 2)
      assert.equal(ingestCalls, 1)
      assert.equal(latestSnap.dashboard?.team.total_cost_usd, 20)

      // 4. 页面隐藏时停止定时器（零空转）
      hidden = true
      controller.handleVisibilityChange()
      assert.equal(controller.isTimerRunning(), false)
      assert.equal(activeTimers.size, 0)

      // 5. 距上次成功拉取仅 3 秒后切回可见（未超 5s 节流）-> 重启定时器，但不重复发请求
      currentNow += 3_000
      hidden = false
      controller.handleVisibilityChange()
      await flushMicrotasks()
      assert.equal(controller.isTimerRunning(), true)
      assert.equal(dashboardCalls, 2)

      // 6. 隐藏并超过 5s 后切回可见，且紧接 focus -> 仅触发 1 次即时刷新（5s 防抖防连发）
      hidden = true
      controller.handleVisibilityChange()
      currentNow += 6_000
      hidden = false
      controller.handleVisibilityChange()
      controller.handleFocus()
      await flushMicrotasks()
      assert.equal(dashboardCalls, 3)
      assert.equal(latestSnap.dashboard?.team.total_cost_usd, 30)

      // 7. 配置编辑表单展开时跳过 20s 轮询，不打断输入
      configOpen = true
      currentNow += 20_000
      intervalCb?.()
      await flushMicrotasks()
      assert.equal(dashboardCalls, 3)
      configOpen = false

      // 8. 卸载清理停止定时器且后续事件全部忽略
      controller.dispose()
      assert.equal(controller.isTimerRunning(), false)
      currentNow += 30_000
      controller.handleVisibilityChange()
      controller.handleFocus()
      await flushMicrotasks()
      assert.equal(dashboardCalls, 3)

      // 9. 全程 20s 轮询与切回刷新绝不产生多余 storage.set 写入，且绝不触发全量 syncNow
      assert.equal(ingestCalls, 1)
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_AUTH_KEY).length, 1)
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_PANEL_PREFS_KEY).length, 0)
    } finally {
      await worker.deactivate()
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('resolvePoolDisplayState 与 resolveMemberDisplayState 在剩余/已用双模式下精确联动且不影响占全队', () => {
  const pool = {
    pool: 'gemini',
    label: 'Gemini 池',
    cost_usd: 442.37,
    cap_usd: 2400,
    usage_pct_of_cap: 18.43,
    event_count: 88,
    cap_5h_usd: 600,
    cap_7d_usd: 2400,
    official_available: true,
    official_remaining_pct: 79.6,
    official_used_pct: 20.4
  }
  const remPool = resolvePoolDisplayState(pool, 'remaining')
  assert.equal(remPool.barWidthPct, 79.6)
  assert.equal(remPool.tone, 'ok')
  assert.equal(remPool.heroPctText, '79.6%')
  assert.equal(remPool.heroLabelText, '官方剩余')

  const usedPool = resolvePoolDisplayState(pool, 'used')
  assert.equal(usedPool.barWidthPct, 20.4)
  assert.equal(usedPool.tone, 'ok')
  assert.equal(usedPool.heroPctText, '20.4%')
  assert.equal(usedPool.heroLabelText, '官方已用')

  const warnPool = resolvePoolDisplayState({ ...pool, official_remaining_pct: 18, official_used_pct: 82 }, 'remaining')
  assert.equal(warnPool.tone, 'warn')
  const critPool = resolvePoolDisplayState({ ...pool, official_remaining_pct: 4.2, official_used_pct: 95.8 }, 'remaining')
  assert.equal(critPool.tone, 'over')

  const member: MemberCard = {
    id: 1,
    name: 'Alice',
    device_count: 1,
    is_self: true,
    role: 'member',
    enabled: true,
    share_weight: 1,
    share_pct: 25,
    quota_cap_usd: 600,
    effective_cap_usd: 500,
    effective_cap_source: 'calibrated',
    effective_used_pct: 21.8,
    reference_cap_usd: 600,
    cost_usd: 109,
    team_share_pct: 35.0,
    quota_usage_pct: 18.17,
    quota_status: 'ok',
    input_tokens: 1000,
    cache_read_tokens: 2000,
    output_tokens: 500,
    cache_hit_rate: 66.7,
    event_count: 42,
    heartbeat_status: 'online',
    last_heartbeat_at: '2026-12-25T00:00:00Z',
    agent_version: '0.6.2',
    agent_os: 'windows/amd64',
    account_match_status: 'matched',
    account_masked: 'al***@gmail.com',
    filtered_count: 0
  }

  const mRem = resolveMemberDisplayState(member, 'remaining')
  assert.equal(mRem.barWidthPct, 78.2)
  assert.equal(mRem.displayLabel, '个人实测剩余')
  assert.equal(mRem.displayValueText, '剩 78.2%')
  assert.equal(mRem.selfFocusValueText, '78.2%')
  assert.equal(mRem.selfFocusLabelText, '个人剩余')
  assert.equal(mRem.teamSharePct, 35.0)

  const mUsed = resolveMemberDisplayState(member, 'used')
  assert.equal(mUsed.barWidthPct, 21.8)
  assert.equal(mUsed.displayLabel, '个人实测已用')
  assert.equal(mUsed.displayValueText, '21.8%')
  assert.equal(mUsed.selfFocusValueText, '21.8%')
  assert.equal(mUsed.selfFocusLabelText, '个人已用')
  assert.equal(mUsed.teamSharePct, 35.0)

  const mOver = resolveMemberDisplayState({ ...member, cost_usd: 620, effective_used_pct: 124.0, quota_status: 'over' }, 'remaining')
  assert.equal(mOver.barWidthPct, 0)
  assert.equal(mOver.displayValueText, '已超额 +24.0%')
  assert.equal(mOver.selfFocusValueText, '+24.0%')
  assert.equal(mOver.selfFocusLabelText, '个人超额')
})

test('Orca Worker displayMode 切换按需持久化、重复点击零多余 storage.set 且重启自动恢复', async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-orca-display-mode-'))
  try {
    const storageSetCalls: Array<{ key: string; value: unknown }> = []
    const persistedStorage = new Map<string, unknown>()
    const host = mockHost({
      capabilities: ['storage:own', 'settings:own'],
      settings: {
        serverUrl: 'quota.example.com',
        carpoolCode: 'AGY-ABCD-2345-WXYZ',
        email: 'alice@gmail.com',
        syncIntervalSec: 15,
        paused: false,
        statusBarEnabled: false
      }
    })

    const transport: HttpTransport = async (req: HttpRequestSpec): Promise<HttpResponseData> => {
      const u = new URL(req.url)
      if (u.pathname === '/api/carpool/join') {
        return {
          status: 201,
          body: JSON.stringify({
            carpool: { id: 1, name: '家庭组', strict_account_match: true },
            member: { id: 1, email: 'alice@gmail.com', name: 'Alice', role: 'captain' },
            device_token: 'agy_dev_mode_tok',
            reclaimed: false
          })
        }
      }
      if (u.pathname === '/api/agent/config') {
        return {
          status: 200,
          body: JSON.stringify({
            carpool_id: 1,
            carpool_name: '家庭组',
            member_name: 'Alice',
            member_email: 'alice@gmail.com',
            member_role: 'captain',
            bound_accounts: ['alice@gmail.com'],
            bound_accounts_raw: 'alice@gmail.com',
            bound_accounts_configured: true,
            strict_account_match: true,
            updated_at: '2026-12-25T00:00:00Z'
          })
        }
      }
      return { status: 200, body: JSON.stringify({ ok: true, usage_inserted: 0 }) }
    }

    const mountWithSpy = async () => {
      const baseActivate = createWorkerActivation({
        transport,
        sourceRoots: [],
        appStoragePath: path.join(dir, 'missing.json'),
        stateFilePath: path.join(dir, 'state.json'),
        autoStartBackground: false
      })
      return mountWorker(
        {
          default: async (orca) =>
            baseActivate({
              ...orca,
              storage: {
                ...orca.storage,
                get: async (key) => (persistedStorage.has(key) ? (persistedStorage.get(key) as never) : undefined),
                set: async (key, value) => {
                  storageSetCalls.push({ key, value })
                  persistedStorage.set(key, value)
                }
              }
            }),
          deactivate
        },
        { host }
      )
    }

    const w1 = await mountWithSpy()
    try {
      const initSnap = (await w1.request('quota.getState')) as WorkerStatusSnapshot
      assert.equal(initSnap.displayMode, 'remaining')
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_PANEL_PREFS_KEY).length, 0)

      // 点击已处于激活态的 remaining -> 零写入
      await w1.request('quota.setDisplayMode', { displayMode: 'remaining' })
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_PANEL_PREFS_KEY).length, 0)

      // 切换为 used -> 持久化写入 1 次
      const usedSnap = (await w1.request('quota.setDisplayMode', { displayMode: 'used' })) as WorkerStatusSnapshot
      assert.equal(usedSnap.displayMode, 'used')
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_PANEL_PREFS_KEY).length, 1)

      // 再次点击 used 或同筛选拉取看板 -> 绝不重复写入 storage.set
      await w1.request('quota.setDisplayMode', { displayMode: 'used' })
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_PANEL_PREFS_KEY).length, 1)
    } finally {
      await w1.deactivate()
    }

    // 重启恢复：自动读出已持久化的 displayMode='used'
    const w2 = await mountWithSpy()
    try {
      const restored = (await w2.request('quota.getState')) as WorkerStatusSnapshot
      assert.equal(restored.displayMode, 'used')
      assert.equal(storageSetCalls.filter((c) => c.key === STORAGE_PANEL_PREFS_KEY).length, 1)
    } finally {
      await w2.deactivate()
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('renderMemberTelegramCard 与 Worker 个人 Telegram RPC 完整链路与 Deep Link 白名单校验', async () => {
  const safeHtml = renderMemberTelegramCard(
    {
      bot_enabled: true,
      allow_code_bind: true,
      bound: true,
      tg_user_id_mask: '12***89',
      prefs: { notify_alerts: true, notify_digest: false, notify_pool_low: true }
    },
    {
      bind_token: 'tgbind_1234567890',
      expires_at: '2026-12-30T00:00:00Z',
      deep_link: 'https://t.me/agy_quota_bot?start=bind_tgbind_1234567890',
      manual_command: '/bind tgbind_1234567890'
    },
    false
  )
  assert.ok(safeHtml.includes('已绑定 · 12***89'))
  assert.ok(safeHtml.includes('/bind tgbind_1234567890'))
  assert.ok(safeHtml.includes('https://t.me/agy_quota_bot?start=bind_tgbind_1234567890'))

  // 非法 deep_link 必须被严格拦截，绝不渲染为可点击链接
  const blockedHtml = renderMemberTelegramCard(
    null,
    {
      bind_token: 'tgbind_1234567890',
      expires_at: '2026-12-30T00:00:00Z',
      deep_link: 'javascript:alert(1)',
      manual_command: '/bind tgbind_1234567890'
    },
    false
  )
  assert.ok(!blockedHtml.includes('javascript:alert'))

  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-orca-tg-'))
  try {
    const host = mockHost({
      settings: {
        serverUrl: 'https://quota.example.com',
        carpoolCode: 'AGY-ABCD-2345-WXYZ',
        email: 'alice@gmail.com',
        syncIntervalSec: 30,
        paused: false,
        statusBarEnabled: false
      }
    })
    const called: string[] = []
    const transport: HttpTransport = async (req: HttpRequestSpec): Promise<HttpResponseData> => {
      const u = new URL(req.url)
      called.push(`${req.method} ${u.pathname}`)
      if (u.pathname === '/api/carpool/join') {
        return {
          status: 201,
          body: JSON.stringify({
            carpool: { id: 1, name: '家庭组', strict_account_match: true },
            member: { id: 1, email: 'alice@gmail.com', name: 'Alice', role: 'captain' },
            device_token: 'agy_dev_orca_tg_tok',
            reclaimed: false
          })
        }
      }
      if (u.pathname === '/api/agent/config') {
        return {
          status: 200,
          body: JSON.stringify({
            carpool_id: 1,
            carpool_name: '家庭组',
            member_name: 'Alice',
            member_email: 'alice@gmail.com',
            member_role: 'captain',
            bound_accounts: ['alice@gmail.com'],
            bound_accounts_raw: 'alice@gmail.com',
            bound_accounts_configured: true,
            strict_account_match: true,
            updated_at: '2026-12-25T00:00:00Z'
          })
        }
      }
      if (u.pathname === '/api/member/telegram' && req.method === 'GET') {
        return {
          status: 200,
          body: JSON.stringify({
            bot_enabled: true,
            allow_code_bind: true,
            bound: false,
            tg_user_id_mask: '',
            prefs: { notify_alerts: true, notify_digest: true, notify_pool_low: true }
          })
        }
      }
      if (u.pathname === '/api/member/telegram/bind-token') {
        return {
          status: 201,
          body: JSON.stringify({
            ok: true,
            bind_token: 'tgbind_orca_1234',
            expires_at: '2026-12-30T00:00:00Z',
            deep_link: 'https://t.me/agy_quota_bot?start=bind_tgbind_orca_1234',
            manual_command: '/bind tgbind_orca_1234'
          })
        }
      }
      if (u.pathname === '/api/member/telegram/prefs') {
        return {
          status: 200,
          body: JSON.stringify({
            bot_enabled: true,
            allow_code_bind: true,
            bound: true,
            tg_user_id_mask: '12***89',
            prefs: { notify_alerts: false, notify_digest: true, notify_pool_low: true }
          })
        }
      }
      if (u.pathname === '/api/member/telegram' && req.method === 'DELETE') {
        return { status: 200, body: JSON.stringify({ ok: true, bound: false }) }
      }
      return { status: 200, body: JSON.stringify({ ok: true }) }
    }

    const w = await mountWorker(
      {
        default: createWorkerActivation({
          transport,
          sourceRoots: [],
          appStoragePath: path.join(dir, 'missing.json'),
          stateFilePath: path.join(dir, 'state.json'),
          autoStartBackground: false
        }),
        deactivate
      },
      { host }
    )
    try {
      await w.request('quota.syncNow')
      const st = (await w.request('quota.tgGetStatus')) as { bot_enabled: boolean; bound: boolean }
      assert.equal(st.bot_enabled, true)
      assert.equal(st.bound, false)
      const tok = (await w.request('quota.tgCreateBindToken')) as { bind_token: string }
      assert.equal(tok.bind_token, 'tgbind_orca_1234')
      const upd = (await w.request('quota.tgUpdatePrefs', { notify_alerts: false })) as {
        prefs: { notify_alerts: boolean }
      }
      assert.equal(upd.prefs.notify_alerts, false)
      const del = (await w.request('quota.tgUnbind')) as { ok: boolean; bound: boolean }
      assert.equal(del.ok, true)
      assert.ok(called.includes('GET /api/member/telegram'))
      assert.ok(called.includes('POST /api/member/telegram/bind-token'))
      assert.ok(called.includes('PUT /api/member/telegram/prefs'))
      assert.ok(called.includes('DELETE /api/member/telegram'))
    } finally {
      await w.deactivate()
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})
