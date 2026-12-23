// 本机 AGY / Orca 账号时间线识别、桌面端 app_storage.json 与严格过滤单元测试（对齐 Go 版 account_test.go）。
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { assert, test } from 'orca/testing'
import { AccountResolver, matchesBoundAccounts, parseAuthLogFile } from './account'
import { maskEmail } from './protocol'
import type { SourceRoot } from './scanner'

const CST_OFFSET_MIN = 8 * 60

function cstTimeMs(y: number, m: number, d: number, h: number, min: number, s = 0): number {
  return Date.UTC(y, m - 1, d, h, min, s) - CST_OFFSET_MIN * 60_000
}

function makeTempDir(prefix: string): string {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

test('同一 Orca 会话内切号与多会话独立时间线严格隔离', () => {
  const baseDir = makeTempDir('agy-quota-acc-')
  try {
    const orcaRoot = path.join(baseDir, 'agy-sessions')
    const sess1 = path.join(orcaRoot, 'sess-alpha')
    const sess1LogDir = path.join(sess1, 'log')
    const sess1ConvDir = path.join(sess1, 'brain', 'conv-1', '.system_generated', 'logs')
    fs.mkdirSync(sess1LogDir, { recursive: true })
    fs.mkdirSync(sess1ConvDir, { recursive: true })

    // 上午 09:00 登录 alice@gmail.com，下午 14:30 切换为 ultra@example.com
    fs.writeFileSync(
      path.join(sess1LogDir, 'acp-server-20261222_090000-1001.log'),
      [
        'I1222 09:00:01.123456      12 server_oauth.go:385] applyAuthResult: email=Alice@Gmail.com, authMethod=consumer, quotaProject=',
        'I1222 09:00:01.124000      12 server_oauth.go:403] OAuth: authenticated successfully as Alice@Gmail.com'
      ].join('\n') + '\n',
      'utf8'
    )
    fs.writeFileSync(
      path.join(sess1LogDir, 'acp-server-20261222_143000-2002.log'),
      [
        'I1222 14:30:05.500000      34 server_oauth.go:385] applyAuthResult: email=ultra@example.com, authMethod=consumer, quotaProject=',
        'I1222 14:30:05.501000      34 server_oauth.go:403] OAuth: authenticated successfully as ultra@example.com'
      ].join('\n') + '\n',
      'utf8'
    )

    // 第二个独立 Orca 会话目录上午 10:00 登录 bob@gmail.com，不能串味影响 sess-alpha
    const sess2 = path.join(orcaRoot, 'sess-beta')
    const sess2LogDir = path.join(sess2, 'log')
    const sess2ConvDir = path.join(sess2, 'brain', 'conv-2', '.system_generated', 'logs')
    fs.mkdirSync(sess2LogDir, { recursive: true })
    fs.mkdirSync(sess2ConvDir, { recursive: true })
    fs.writeFileSync(
      path.join(sess2LogDir, 'acp-server-20261222_100000-3003.log'),
      'I1222 10:00:00.000000      55 server_oauth.go:403] OAuth: authenticated successfully as bob@gmail.com\n',
      'utf8'
    )

    // CLI 根目录 cli.log（11:00 登录 cliuser@gmail.com）
    const cliBrain = path.join(baseDir, 'antigravity-cli', 'brain')
    fs.mkdirSync(cliBrain, { recursive: true })
    const cliLogPath = path.join(baseDir, 'antigravity-cli', 'cli.log')
    fs.writeFileSync(
      cliLogPath,
      'I1222 11:00:00.000000       1 browser.go:167] consumerOAuth: authenticated successfully as cliuser@gmail.com\n',
      'utf8'
    )
    const cliMod = new Date(cstTimeMs(2026, 12, 22, 11, 5, 0))
    fs.utimesSync(cliLogPath, cliMod, cliMod)

    const resolver = new AccountResolver({
      tzOffsetMinutes: CST_OFFSET_MIN,
      appStoragePath: path.join(baseDir, 'nonexistent-app_storage.json'),
      nowMs: () => cstTimeMs(2026, 12, 22, 16, 0, 0)
    })
    const roots: SourceRoot[] = [
      { kind: 'orca_sessions', label: 'Orca', path: orcaRoot },
      { kind: 'agy_cli', label: 'CLI', path: cliBrain }
    ]
    resolver.refresh(roots)

    const transcript1 = path.join(sess1ConvDir, 'transcript.jsonl')
    const transcript2 = path.join(sess2ConvDir, 'transcript.jsonl')

    assert.equal(
      resolver.resolveAccount('orca_sessions', transcript1, cstTimeMs(2026, 12, 22, 10, 30)),
      'alice@gmail.com'
    )
    assert.equal(
      resolver.resolveAccount('orca_sessions', transcript1, cstTimeMs(2026, 12, 22, 15, 0)),
      'ultra@example.com'
    )
    assert.equal(
      resolver.resolveAccount('orca_sessions', transcript2, cstTimeMs(2026, 12, 22, 10, 30)),
      'bob@gmail.com'
    )
    // 早于全部认证日志的孤儿记录返回空字符串
    assert.equal(
      resolver.resolveAccount('orca_sessions', transcript1, cstTimeMs(2026, 12, 22, 8, 0)),
      ''
    )
    assert.equal(resolver.currentAccount().email, 'ultra@example.com')
  } finally {
    fs.rmSync(baseDir, { recursive: true, force: true })
  }
})

test('桌面端 app_storage.json 读取、时间线优先与运行期切号感知', () => {
  const baseDir = makeTempDir('agy-quota-desktop-')
  try {
    const appStorage = path.join(baseDir, 'app_storage.json')
    fs.writeFileSync(
      appStorage,
      JSON.stringify({ 'agy.onboarding.lastLoginUsername': 'DesktopUser@Example.COM' }),
      'utf8'
    )
    const t1 = new Date(cstTimeMs(2026, 12, 22, 12, 0))
    fs.utimesSync(appStorage, t1, t1)

    const cliBrain = path.join(baseDir, 'antigravity-cli', 'brain')
    const cliLogDir = path.join(baseDir, 'antigravity-cli', 'log')
    fs.mkdirSync(cliBrain, { recursive: true })
    fs.mkdirSync(cliLogDir, { recursive: true })
    fs.writeFileSync(
      path.join(cliLogDir, 'acp-server-20261222_100000-111.log'),
      'I1222 10:00:00.000000 1 server_oauth.go:403] OAuth: authenticated successfully as cli@example.com\n',
      'utf8'
    )

    const resolver = new AccountResolver({
      tzOffsetMinutes: CST_OFFSET_MIN,
      appStoragePath: appStorage,
      nowMs: () => cstTimeMs(2026, 12, 22, 16, 30)
    })
    const roots: SourceRoot[] = [{ kind: 'agy_cli', label: 'CLI', path: cliBrain }]
    resolver.refresh(roots)

    const desktopTranscript = path.join(
      baseDir,
      'antigravity',
      'brain',
      'conv-d',
      '.system_generated',
      'logs',
      'transcript.jsonl'
    )

    assert.equal(
      resolver.resolveAccount('agy_desktop', desktopTranscript, cstTimeMs(2026, 12, 22, 9, 0)),
      'desktopuser@example.com'
    )
    assert.equal(
      resolver.resolveAccount('agy_desktop', desktopTranscript, cstTimeMs(2026, 12, 22, 10, 30)),
      'cli@example.com'
    )
    assert.equal(
      resolver.resolveAccount('agy_desktop', desktopTranscript, cstTimeMs(2026, 12, 22, 12, 30)),
      'desktopuser@example.com'
    )

    // 运行期桌面端切号
    fs.writeFileSync(
      appStorage,
      JSON.stringify({ 'agy.onboarding.lastLoginUsername': 'switched@example.com' }),
      'utf8'
    )
    const t2 = new Date(cstTimeMs(2026, 12, 22, 16, 0))
    fs.utimesSync(appStorage, t2, t2)
    resolver.refresh(roots)

    const cur = resolver.currentAccount()
    assert.equal(cur.email, 'switched@example.com')
    assert.equal(cur.source, 'desktop_app_storage')
  } finally {
    fs.rmSync(baseDir, { recursive: true, force: true })
  }
})

test('matchesBoundAccounts 严格/宽松模式与邮箱脱敏规则', () => {
  const bound = ['ultra@gmail.com', 'admin@example.com']
  assert.equal(matchesBoundAccounts('', [], true), true)
  assert.equal(matchesBoundAccounts('ADMIN@EXAMPLE.COM', bound, true), true)
  assert.equal(matchesBoundAccounts('personal@gmail.com', bound, true), false)
  assert.equal(matchesBoundAccounts('', bound, true), false)
  assert.equal(matchesBoundAccounts('personal@gmail.com', bound, false), false)
  assert.equal(matchesBoundAccounts('', bound, false), true)
  assert.equal(maskEmail('admin@example.com'), 'ad***@example.com')
})

test('parseAuthLogFile 正确处理跨年日志时间回滚', () => {
  const dir = makeTempDir('agy-quota-yr-')
  try {
    const fp = path.join(dir, 'cli.log')
    fs.writeFileSync(
      fp,
      'I1231 23:55:00.000000 1 browser.go:100] authenticated successfully as year@example.com\n',
      'utf8'
    )
    const modMs = cstTimeMs(2027, 1, 1, 0, 10)
    const wins = parseAuthLogFile(fp, modMs, CST_OFFSET_MIN)
    assert.equal(wins.length, 1)
    assert.equal(wins[0].atMs, cstTimeMs(2026, 12, 31, 23, 55))
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})
