import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { assert, mockHost, mountWorker, test } from 'orca/testing'
import {
  getAgyFallbackCandidates,
  isAllowedOfficialBucket,
  parseOfficialQuotaJson,
  resolveAgyBinaryPath
} from './official-quota'
import { createWorkerActivation, deactivate } from './worker'

const SAMPLE_AGY_USAGE = JSON.stringify({
  status: 'SUCCESS',
  command: {
    name: 'usage',
    data: {
      groups: [
        {
          name: 'Gemini Models',
          buckets: [
            {
              id: 'gemini-weekly',
              window: 'weekly',
              remaining_fraction: 0.8834972381591797,
              reset_time: '2026-12-30T10:51:49Z'
            },
            {
              id: 'gemini-5h',
              window: '5h',
              remaining_fraction: 0.9271538257598877,
              reset_time: '2026-12-23T20:51:49Z'
            }
          ]
        },
        {
          name: 'Claude and GPT models',
          buckets: [
            { id: '3p-weekly', window: 'weekly', remaining_fraction: 1 },
            { id: '3p-5h', window: '5h', remaining_fraction: 1 },
            { id: 'unknown-bucket', window: 'daily', remaining_fraction: 0.5 }
          ]
        }
      ]
    }
  }
})

test('parseOfficialQuotaJson 仅提取白名单桶并校验比例与时间', () => {
  assert.equal(isAllowedOfficialBucket('gemini-weekly'), true)
  assert.equal(isAllowedOfficialBucket('3p-5h'), true)
  assert.equal(isAllowedOfficialBucket('unknown-bucket'), false)

  const observedMs = Date.parse('2026-12-23T16:00:00Z')
  const parsed = parseOfficialQuotaJson(SAMPLE_AGY_USAGE, observedMs)
  assert.equal(parsed.length, 4)
  assert.equal(parsed[0].bucket_id, 'gemini-weekly')
  assert.equal(parsed[0].reset_time, '2026-12-30T10:51:49Z')
  assert.equal(parsed[0].observed_at, '2026-12-23T16:00:00Z')
  assert.equal(parsed[2].bucket_id, '3p-weekly')
  assert.equal(parsed[2].remaining_fraction, 1)
  assert.equal(parsed[2].reset_time, undefined)

  assert.deepEqual(parseOfficialQuotaJson('{"status":"ERROR"}', observedMs), [])
  assert.deepEqual(parseOfficialQuotaJson('not-json', observedMs), [])
})

test('resolveAgyBinaryPath 在 PATH 缺失时自动回退至跨平台常见安装路径', () => {
  const winHit = 'C:\\Users\\Tester\\AppData\\Local\\agy\\bin\\agy.exe'
  const winResolved = resolveAgyBinaryPath({
    platform: 'win32',
    homeDir: 'C:\\Users\\Tester',
    env: { PATH: '', LOCALAPPDATA: 'C:\\Users\\Tester\\AppData\\Local' },
    existsSync: (p) => p.toLowerCase() === winHit.toLowerCase()
  })
  assert.equal(winResolved.toLowerCase(), winHit.toLowerCase())

  const macCands = getAgyFallbackCandidates({
    platform: 'darwin',
    homeDir: '/Users/tester',
    env: {}
  })
  assert.equal(macCands.includes('/Users/tester/.local/bin/agy'), true)
  assert.equal(macCands.includes('/opt/homebrew/bin/agy'), true)

  const macResolved = resolveAgyBinaryPath({
    platform: 'darwin',
    homeDir: '/Users/tester',
    env: { PATH: '' },
    existsSync: (p) => p === '/opt/homebrew/bin/agy'
  })
  assert.equal(macResolved, '/opt/homebrew/bin/agy')
})

test('Orca Worker 默认 0 次调用 agy CLI；仅在显式开启 syncOfficialQuota 后执行防串号与低频节流', async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'orca-official-quota-'))
  try {
    const cliRoot = path.join(tmp, 'antigravity-cli')
    const cliBrain = path.join(cliRoot, 'brain')
    const cliLogDir = path.join(cliRoot, 'log')
    fs.mkdirSync(cliBrain, { recursive: true })
    fs.mkdirSync(cliLogDir, { recursive: true })
    const logPath = path.join(cliLogDir, 'cli-20261223_160000.log')

    const ingestedPayloads: Array<Record<string, unknown>> = []
    const transport = async (req: { method: string; url: string; body?: string }) => {
      if (req.url.endsWith('/api/carpool/join')) {
        return {
          status: 201,
          body: JSON.stringify({
            carpool: { id: 1, name: '家庭组', strict_account_match: true },
            member: { id: 1, email: 'alice@gmail.com', name: 'Alice', role: 'member' },
            device_token: 'agy_dev_test_token_123456',
            reclaimed: false
          })
        }
      }
      if (req.url.endsWith('/api/agent/config')) {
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
            updated_at: '2026-12-23T16:00:00Z'
          })
        }
      }
      if (req.url.endsWith('/api/ingest')) {
        ingestedPayloads.push(JSON.parse(req.body || '{}') as Record<string, unknown>)
        return {
          status: 200,
          body: JSON.stringify({
            ok: true,
            carpool_name: '家庭组',
            member_name: 'Alice',
            member_email: 'alice@gmail.com',
            usage_inserted: 0,
            rate_limits_inserted: 0
          })
        }
      }
      return {
        status: 200,
        body: JSON.stringify({
          window: '7d',
          pool: 'all',
          window_start: '2026-12-16T00:00:00Z',
          window_end: '2026-12-23T16:00:00Z',
          timezone: 'Asia/Shanghai (UTC+8)',
          role: 'member',
          is_owner: false,
          can_manage_carpool: false,
          team: {
            total_cost_usd: 0,
            pool_cap_usd: 2450,
            cap_label: '7 天',
            cap_calibrated: false,
            usage_pct_of_cap: 0,
            input_tokens: 0,
            cache_read_tokens: 0,
            output_tokens: 0,
            cache_hit_rate: 0,
            event_count: 0,
            enabled_members: 1,
            pools: {}
          },
          members: []
        })
      }
    }

    let currentNow = Date.parse('2026-12-23T16:00:00Z')
    let runnerCalls = 0

    // 0. 默认 syncOfficialQuota=false 时，即使 CLI 邮箱匹配也绝不调用 agy CLI（0 次请求）
    fs.writeFileSync(
      logPath,
      'I1223 15:59:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n',
      'utf8'
    )
    const defaultHost = mockHost({
      capabilities: ['storage:own', 'settings:own'],
      settings: {
        serverUrl: 'https://quota.example.com',
        carpoolCode: 'AGY-2345-6789-ABCD',
        email: 'alice@gmail.com',
        syncIntervalSec: 15,
        paused: false,
        statusBarEnabled: false
      }
    })
    const defaultWorker = await mountWorker(
      {
        default: createWorkerActivation({
          transport,
          sourceRoots: [{ kind: 'agy_cli', label: 'AGY CLI', path: cliBrain }],
          appStoragePath: path.join(tmp, 'missing-app-storage.json'),
          stateFilePath: path.join(tmp, 'state-default.json'),
          tzOffsetMinutes: 0,
          nowMs: () => currentNow,
          officialQuotaIntervalMs: 30 * 60 * 1000,
          officialQuotaRunner: async () => {
            runnerCalls += 1
            return SAMPLE_AGY_USAGE
          },
          autoStartBackground: false
        }),
        deactivate
      },
      { host: defaultHost }
    )
    try {
      await defaultWorker.request('quota.syncNow')
      assert.equal(runnerCalls, 0)
      assert.equal(ingestedPayloads[0].official_quotas, undefined)
    } finally {
      await defaultWorker.deactivate()
    }

    // 1. 显式开启 syncOfficialQuota=true，CLI 登录为私人小号 -> 绝不拉起或上报 official_quotas
    fs.writeFileSync(
      logPath,
      'I1223 15:59:00.000000 100 auth.go:1] applyAuthResult: email=personal-alt@gmail.com\n',
      'utf8'
    )

    const host = mockHost({
      capabilities: ['storage:own', 'settings:own'],
      settings: {
        serverUrl: 'https://quota.example.com',
        carpoolCode: 'AGY-2345-6789-ABCD',
        email: 'alice@gmail.com',
        syncIntervalSec: 15,
        paused: false,
        statusBarEnabled: false,
        syncOfficialQuota: true
      }
    })

    const worker = await mountWorker(
      {
        default: createWorkerActivation({
          transport,
          sourceRoots: [{ kind: 'agy_cli', label: 'AGY CLI', path: cliBrain }],
          appStoragePath: path.join(tmp, 'missing-app-storage.json'),
          stateFilePath: path.join(tmp, 'state.json'),
          tzOffsetMinutes: 0,
          nowMs: () => currentNow,
          officialQuotaIntervalMs: 30 * 60 * 1000,
          officialQuotaRunner: async () => {
            runnerCalls += 1
            return SAMPLE_AGY_USAGE
          },
          autoStartBackground: false
        }),
        deactivate
      },
      { host }
    )

    try {
      await worker.request('quota.syncNow')
      assert.equal(runnerCalls, 0)
      assert.equal(ingestedPayloads.length, 2)
      assert.equal(ingestedPayloads[1].official_quotas, undefined)

      // 2. 35 分钟后切回绑定邮箱且无新增本地用量 -> 不空转轮询
      currentNow += 35 * 60 * 1000
      fs.writeFileSync(
        logPath,
        'I1223 16:35:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n',
        'utf8'
      )
      await worker.request('quota.syncNow')
      assert.equal(runnerCalls, 0)

      // 3. 写入一条新增本地用量 -> 满足 ≥30 分钟 + 有新用量，正常采集并上报 4 条白名单快照
      const convDir = path.join(cliBrain, 'conv-new-usage', '.system_generated', 'logs')
      fs.mkdirSync(convDir, { recursive: true })
      fs.writeFileSync(
        path.join(convDir, 'transcript.jsonl'),
        JSON.stringify({
          step_index: 1,
          type: 'PLANNER_RESPONSE',
          created_at: '2026-12-23T16:36:00Z',
          model: 'gemini-4-neon-high',
          input_tokens: 1000,
          cache_read_tokens: 0,
          output_tokens: 200
        }) + '\n',
        'utf8'
      )
      currentNow += 31 * 60 * 1000
      await worker.request('quota.syncNow')
      assert.equal(runnerCalls, 1)
      const latest = ingestedPayloads[ingestedPayloads.length - 1]
      const quotas = latest.official_quotas as Array<{ bucket_id: string }>
      assert.equal(Array.isArray(quotas), true)
      assert.equal(quotas.length, 4)
      assert.equal(quotas[0].bucket_id, 'gemini-weekly')

      // 4. 30 分钟节流期内再次同步 -> 不重复拉起 agy 命令
      currentNow += 5 * 60 * 1000
      await worker.request('quota.syncNow')
      assert.equal(runnerCalls, 1)
      assert.equal(ingestedPayloads[ingestedPayloads.length - 1].official_quotas, undefined)

      // 5. 手动单次查询 RPC quota.syncOfficialQuota 不受 30 分钟节流限制，立即上报并刷新看板
      const manualRes = (await worker.request('quota.syncOfficialQuota')) as unknown as {
        ok: boolean
        message: string
        officialQuotas: Array<{ bucket_id: string }>
        snapshot: { settings: { syncOfficialQuota: boolean }; dashboard: { team: unknown } | null }
      }
      assert.equal(manualRes.ok, true)
      assert.equal(runnerCalls, 2)
      assert.equal(manualRes.officialQuotas.length, 4)
      assert.match(manualRes.message, /Gemini 剩 88%/)
      assert.match(manualRes.message, /Claude\/GPT 剩 100%/)
      assert.ok(manualRes.snapshot.dashboard)
      assert.equal(
        Array.isArray(ingestedPayloads[ingestedPayloads.length - 1].official_quotas),
        true
      )

      // 6. 通过 quota.saveSettings 关闭再打开 syncOfficialQuota 开关可持久化并写回设置
      const savedOff = (await worker.request('quota.saveSettings', {
        serverUrl: 'https://quota.example.com',
        carpoolCode: 'AGY-2345-6789-ABCD',
        email: 'alice@gmail.com',
        syncOfficialQuota: false
      })) as unknown as { settings: { syncOfficialQuota: boolean } }
      assert.equal(savedOff.settings.syncOfficialQuota, false)

      const savedOn = (await worker.request('quota.saveSettings', {
        serverUrl: 'https://quota.example.com',
        carpoolCode: 'AGY-2345-6789-ABCD',
        email: 'alice@gmail.com',
        syncOfficialQuota: true
      })) as unknown as { settings: { syncOfficialQuota: boolean } }
      assert.equal(savedOn.settings.syncOfficialQuota, true)

      // 7. 手动查询遇到本机 CLI 切号为非绑定邮箱 -> 防串号拦截，返回中文错误且绝不调用 runner
      fs.writeFileSync(
        logPath,
        'I1223 17:15:00.000000 100 auth.go:1] applyAuthResult: email=other-personal@gmail.com\n',
        'utf8'
      )
      const mismatchRes = (await worker.request('quota.syncOfficialQuota')) as unknown as {
        ok: boolean
        message: string
        officialQuotas: unknown[]
      }
      assert.equal(mismatchRes.ok, false)
      assert.match(mismatchRes.message, /防串号/)
      assert.equal(mismatchRes.officialQuotas.length, 0)
      assert.equal(runnerCalls, 2)
    } finally {
      await worker.deactivate()
    }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true })
  }
})
