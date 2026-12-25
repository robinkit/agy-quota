// 面板状态纯函数与样式契约单元测试。
import { assert, test } from 'orca/testing'
import {
  clampProgressPct,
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
  POOL_OPTIONS,
  resolveMemberEffectiveQuota,
  resolveProgressTone,
  shouldAutoExpandConfig,
  validateCoreConfigForm
} from './panel-state'
import { PANEL_CSS } from './panel-styles'
import { DEFAULT_SETTINGS, formatOfficialQuotaSummary, type MemberCard } from './protocol'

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
    agent_version: '0.6.0',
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
