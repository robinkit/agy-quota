// 扫描器、Go 一致性哈希、跨平台路径发现、增量偏移与零隐私泄露单元测试。
import crypto from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { assert, test } from 'orca/testing'
import {
  classifyRateLimit,
  defaultSourceRoots,
  discoverTranscripts,
  extractConversationId,
  hashSessionId,
  inferPool,
  POOL_CLAUDE_GPT,
  POOL_GEMINI,
  POOL_UNKNOWN,
  sanitizeRateLimitForUpload,
  sanitizeUsageForUpload,
  scanFileIncremental
} from './scanner'

function makeTempDir(prefix: string): string {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

test('hashSessionId 与 Go 版 sha256 前 16 位小写 hex 100% 一致', () => {
  const convId = 'secret-conv-uuid-1234567890'
  const expected = crypto.createHash('sha256').update(convId, 'utf8').digest('hex').slice(0, 16)
  assert.equal(hashSessionId(convId), expected)
  assert.equal(hashSessionId(`  ${convId}\n`), expected)
  assert.equal(hashSessionId(convId).length, 16)
  assert.match(hashSessionId(convId), /^[0-9a-f]{16}$/)
})

test('defaultSourceRoots 跨平台返回 3 个标准 AGY / Orca 目录', () => {
  const winRoots = defaultSourceRoots({
    platform: 'win32',
    homeDir: 'C:\\Users\\Alice',
    env: { APPDATA: 'C:\\Users\\Alice\\AppData\\Roaming' }
  })
  assert.equal(winRoots.length, 3)
  assert.equal(winRoots[0].kind, 'agy_desktop')
  assert.equal(winRoots[1].kind, 'agy_cli')
  assert.equal(winRoots[2].kind, 'orca_sessions')
  assert.ok(winRoots[2].path.includes('agy-sessions'))

  const macRoots = defaultSourceRoots({
    platform: 'darwin',
    homeDir: '/Users/alice',
    env: {}
  })
  assert.equal(macRoots.length, 3)
  assert.ok(macRoots[2].path.includes('Library') && macRoots[2].path.includes('agy-sessions'))

  const linuxRoots = defaultSourceRoots({
    platform: 'linux',
    homeDir: '/home/alice',
    env: { XDG_CONFIG_HOME: '/home/alice/.xdg' }
  })
  assert.equal(linuxRoots.length, 3)
  assert.ok(linuxRoots[2].path.includes('.xdg') && linuxRoots[2].path.includes('agy-sessions'))
})

test('scanFileIncremental 增量读取、多字节 UTF-8 偏移、残行等待、截断归零与严格隐私脱敏', () => {
  const dir = makeTempDir('agy-quota-scan-')
  try {
    const convId = 'secret-conv-uuid-1234567890'
    const logDir = path.join(dir, convId, '.system_generated', 'logs')
    fs.mkdirSync(logDir, { recursive: true })
    const fp = path.join(logDir, 'transcript.jsonl')

    const secretPrompt = 'TOP_SECRET_中文密码_PASSWORD_999'
    const secretThinking = 'PRIVATE_THOUGHT_思维链_XYZ'
    const secretErrDetail = 'SENSITIVE_INTERNAL_STACKTRACE_ABC'

    const lines = [
      JSON.stringify({
        step_index: 1,
        type: 'USER_INPUT',
        created_at: '2026-12-20T10:00:00Z',
        content: secretPrompt
      }),
      JSON.stringify({
        step_index: 2,
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-12-20T10:00:05.123Z',
        model: 'gemini-4-carbon-high',
        input_tokens: 12000,
        cache_read_tokens: 30000,
        output_tokens: 800,
        thinking: secretThinking,
        content: secretPrompt,
        tool_calls: [{ name: 'read_file', args: { path: '/secret/project' } }]
      }),
      JSON.stringify({
        step_index: 3,
        type: 'ERROR_MESSAGE',
        created_at: '2026-12-20T10:00:10Z',
        error_code: 500,
        error: `internal failure ${secretErrDetail}`
      }),
      JSON.stringify({
        step_index: 4,
        type: 'ERROR_MESSAGE',
        created_at: '2026-12-20T10:00:20Z',
        error_code: 429,
        error: `RESOURCE_EXHAUSTED ${secretErrDetail}`,
        content: 'quota exceeded for request'
      })
    ]
    fs.writeFileSync(fp, `${lines.join('\n')}\n`, 'utf8')

    const res1 = scanFileIncremental(fp, 0, '')
    assert.equal(res1.usageRecords.length, 1)
    assert.equal(res1.rateLimits.length, 1)
    assert.equal(res1.usageRecords[0].session_hash, hashSessionId(convId))
    assert.equal(res1.usageRecords[0].created_at, '2026-12-20T10:00:05Z')
    assert.equal(res1.rateLimits[0].pool, POOL_GEMINI)
    assert.equal(res1.rateLimits[0].error_category, 'resource_exhausted')

    // 严格验证序列化输出零隐私泄露
    const sanitizedUsage = res1.usageRecords.map((r) =>
      sanitizeUsageForUpload({ ...r, accountEmail: 'private@gmail.com' } as typeof r)
    )
    const sanitizedLimits = res1.rateLimits.map((r) =>
      sanitizeRateLimitForUpload({ ...r, accountEmail: 'private@gmail.com' } as typeof r)
    )
    const combined = JSON.stringify({ sanitizedUsage, sanitizedLimits })
    for (const forbidden of [
      secretPrompt,
      secretThinking,
      secretErrDetail,
      convId,
      '/secret/project',
      'read_file',
      'private@gmail.com'
    ]) {
      assert.equal(combined.includes(forbidden), false, `检测到隐私泄露字段: ${forbidden}`)
    }

    // 追加未写完的尾部残行（无换行符且 JSON 不完整），不应推进偏移
    fs.appendFileSync(fp, '{"step_index":5,"type":"PLANNER_RESPONSE","model":"claude-sonnet-5-5', 'utf8')
    const resPartial = scanFileIncremental(fp, res1.newOffset, res1.lastModel)
    assert.equal(resPartial.newOffset, res1.newOffset)
    assert.equal(resPartial.usageRecords.length, 0)

    // 补全该行后应精确增量读出 1 条新记录
    fs.appendFileSync(
      fp,
      '-medium","created_at":"2026-12-20T10:01:00Z","input_tokens":500,"cache_read_tokens":1000,"output_tokens":200}\n',
      'utf8'
    )
    const res2 = scanFileIncremental(fp, res1.newOffset, res1.lastModel)
    assert.equal(res2.usageRecords.length, 1)
    assert.equal(res2.usageRecords[0].step_index, 5)
    assert.equal(res2.usageRecords[0].model, 'claude-sonnet-5-5-medium')

    // 模拟文件截断/轮转（size < offset），自动归零重扫
    fs.writeFileSync(
      fp,
      '{"step_index":9,"type":"PLANNER_RESPONSE","created_at":"2026-12-20T11:00:00Z","model":"gemini-4-helix","input_tokens":100,"cache_read_tokens":0,"output_tokens":50}\n',
      'utf8'
    )
    const resTrunc = scanFileIncremental(fp, res2.newOffset, res2.lastModel)
    assert.equal(resTrunc.truncated, true)
    assert.equal(resTrunc.usageRecords.length, 1)
    assert.equal(resTrunc.usageRecords[0].step_index, 9)
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('discoverTranscripts 与 extractConversationId 正确发现 3 类目录', () => {
  const dir = makeTempDir('agy-quota-disc-')
  try {
    const desktopFile = path.join(dir, 'desktop', 'conv-a', '.system_generated', 'logs', 'transcript.jsonl')
    const cliFile = path.join(dir, 'cli', 'conv-b', '.system_generated', 'logs', 'transcript.jsonl')
    const orcaFile = path.join(dir, 'orca', 'sess-1', 'brain', 'conv-c', '.system_generated', 'logs', 'transcript.jsonl')
    for (const f of [desktopFile, cliFile, orcaFile]) {
      fs.mkdirSync(path.dirname(f), { recursive: true })
      fs.writeFileSync(f, '\n', 'utf8')
    }

    const { files, statuses } = discoverTranscripts([
      { kind: 'agy_desktop', label: '桌面端', path: path.join(dir, 'desktop') },
      { kind: 'agy_cli', label: 'CLI', path: path.join(dir, 'cli') },
      { kind: 'orca_sessions', label: 'Orca', path: path.join(dir, 'orca') }
    ])
    assert.equal(files.length, 3)
    assert.equal(statuses.every((s) => s.exists && s.fileCount === 1), true)
    assert.equal(extractConversationId(orcaFile), 'conv-c')
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test('classifyRateLimit 与 inferPool 规则与 Go 版一致', () => {
  assert.equal(inferPool('claude-opus-5-5'), POOL_CLAUDE_GPT)
  assert.equal(inferPool('gemini-4-neon-high'), POOL_GEMINI)
  assert.equal(inferPool('mystery-model'), POOL_UNKNOWN)

  const rl429 = classifyRateLimit(429, 'Too Many Requests for claude', '')
  assert.equal(rl429.matched, true)
  assert.equal(rl429.category, 'http_429')
  assert.equal(rl429.inferredPool, POOL_CLAUDE_GPT)

  const rlRate = classifyRateLimit(null, 'rate_limit reached', '')
  assert.equal(rlRate.matched, true)
  assert.equal(rlRate.category, 'rate_limit')

  const normalErr = classifyRateLimit(500, 'connection reset by peer', '')
  assert.equal(normalErr.matched, false)
})
