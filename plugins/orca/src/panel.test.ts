// 面板状态纯函数与样式契约单元测试。
import { assert, test } from 'orca/testing'
import {
  clampProgressPct,
  formatAccountMatchBanner,
  formatConnectionBadge,
  formatHeartbeatLabel,
  formatPercent,
  formatRelativeTime,
  formatTokensCompact,
  formatUsd,
  resolveProgressTone,
  shouldAutoExpandConfig,
  validateCoreConfigForm
} from './panel-state'
import { PANEL_CSS } from './panel-styles'
import { DEFAULT_SETTINGS, formatOfficialQuotaSummary } from './protocol'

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
  assert.equal(resolveProgressTone(85), 'warn')
  assert.equal(resolveProgressTone(105), 'over')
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

test('PANEL_CSS 包含 Orca 双主题变量、单排筛选与双列成员卡响应式规则', () => {
  assert.ok(PANEL_CSS.includes('var(--orca-background'))
  assert.ok(PANEL_CSS.includes('html.dark'))
  assert.ok(PANEL_CSS.includes('overflow-x: hidden'))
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
    '已同步官方余量：Gemini 剩 69% · Claude/GPT 剩 48%'
  )
  assert.equal(
    formatOfficialQuotaSummary([
      { bucket_id: 'gemini-5h', remaining_fraction: 0.82, observed_at: '2026-12-24T00:00:00Z' }
    ]),
    '已同步官方余量：Gemini 剩 82%'
  )
})
