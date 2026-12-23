import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { Collector } from '../src/collector.mjs';
import {
  getAgyFallbackCandidates,
  isAllowedOfficialBucket,
  parseOfficialQuotaJson,
  resolveAgyBinaryPath,
} from '../src/official-quota.mjs';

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
              reset_time: '2026-12-30T10:51:49Z',
            },
            {
              id: 'gemini-5h',
              window: '5h',
              remaining_fraction: 0.9271538257598877,
              reset_time: '2026-12-23T20:51:49Z',
            },
          ],
        },
        {
          name: 'Claude and GPT models',
          buckets: [
            { id: '3p-weekly', window: 'weekly', remaining_fraction: 1 },
            { id: '3p-5h', window: '5h', remaining_fraction: 1 },
            { id: 'invalid-bucket', window: 'weekly', remaining_fraction: 0.5 },
          ],
        },
      ],
    },
  },
});

test('Magpie parseOfficialQuotaJson 白名单提取与异常过滤', () => {
  assert.equal(isAllowedOfficialBucket('gemini-weekly'), true);
  assert.equal(isAllowedOfficialBucket('3p-weekly'), true);
  assert.equal(isAllowedOfficialBucket('invalid-bucket'), false);

  const nowMs = Date.parse('2026-12-23T16:00:00Z');
  const res = parseOfficialQuotaJson(SAMPLE_AGY_USAGE, nowMs);
  assert.equal(res.length, 4);
  assert.equal(res[0].bucket_id, 'gemini-weekly');
  assert.equal(res[0].reset_time, '2026-12-30T10:51:49Z');
  assert.equal(res[2].bucket_id, '3p-weekly');
  assert.equal(res[2].remaining_fraction, 1);
  assert.equal(res[2].reset_time, undefined);

  assert.deepEqual(parseOfficialQuotaJson('{"status":"FAILED"}', nowMs), []);
  assert.deepEqual(parseOfficialQuotaJson('{bad', nowMs), []);
});

test('Magpie resolveAgyBinaryPath 跨平台路径兜底（无 PATH 场景）', () => {
  const winHit = 'C:\\Users\\Tester\\AppData\\Local\\agy\\bin\\agy.exe';
  const resolvedWin = resolveAgyBinaryPath({
    platform: 'win32',
    homeDir: 'C:\\Users\\Tester',
    env: { PATH: '', LOCALAPPDATA: 'C:\\Users\\Tester\\AppData\\Local' },
    existsSync: (p) => p.toLowerCase() === winHit.toLowerCase(),
  });
  assert.equal(resolvedWin.toLowerCase(), winHit.toLowerCase());

  const linuxCands = getAgyFallbackCandidates({
    platform: 'linux',
    homeDir: '/home/tester',
    env: {},
  });
  assert.equal(linuxCands.includes('/home/tester/.local/bin/agy'), true);
  assert.equal(linuxCands.includes('/usr/local/bin/agy'), true);

  const resolvedLinux = resolveAgyBinaryPath({
    platform: 'linux',
    homeDir: '/home/tester',
    env: { PATH: '' },
    existsSync: (p) => p === '/home/tester/.local/bin/agy',
  });
  assert.equal(resolvedLinux, '/home/tester/.local/bin/agy');
});

test('Magpie Collector 默认 0 次调用 agy CLI；显式开启 syncOfficialQuota 后按防串号与 ≥30 分钟新用量门控同步', async () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'magpie-official-quota-'));
  try {
    const cliRoot = path.join(tmp, 'antigravity-cli');
    const cliBrain = path.join(cliRoot, 'brain');
    const cliLogDir = path.join(cliRoot, 'log');
    fs.mkdirSync(cliBrain, { recursive: true });
    fs.mkdirSync(cliLogDir, { recursive: true });
    const logPath = path.join(cliLogDir, 'cli-20261223_160000.log');

    const ingestBodies = [];
    const fetchImpl = async (url, init = {}) => {
      const makeResp = (status, obj) => ({
        ok: status >= 200 && status < 300,
        status,
        text: async () => JSON.stringify(obj),
      });
      if (url.endsWith('/api/carpool/join')) {
        return makeResp(201, {
          carpool: { id: 1, name: '家庭组', strict_account_match: true },
          member: { id: 1, email: 'alice@gmail.com', name: 'Alice', role: 'member' },
          device_token: 'agy_dev_magpie_token_1234',
          reclaimed: false,
        });
      }
      if (url.endsWith('/api/agent/config')) {
        return makeResp(200, {
          carpool_name: '家庭组',
          member_name: 'Alice',
          member_email: 'alice@gmail.com',
          strict_account_match: true,
        });
      }
      if (url.endsWith('/api/ingest')) {
        ingestBodies.push(JSON.parse(init.body || '{}'));
        return makeResp(200, { ok: true, carpool_name: '家庭组', member_name: 'Alice' });
      }
      return makeResp(404, { error: 'not found' });
    };

    let nowMs = Date.parse('2026-12-23T16:00:00Z');
    let runnerCalls = 0;

    // 0. 默认配置（syncOfficialQuota 未开启）-> 即使 CLI 邮箱匹配也绝不调用 agy CLI
    fs.writeFileSync(
      logPath,
      'I1223 15:59:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n',
      'utf8',
    );
    const defaultCollector = new Collector({
      configPath: path.join(tmp, 'config-default.json'),
      statePath: path.join(tmp, 'state-default.json'),
      options: {
        serverUrl: 'https://quota.example.com',
        carpoolCode: 'AGY-2345-6789-ABCD',
        email: 'alice@gmail.com',
      },
      defaultRoots: [{ kind: 'agy_cli', label: 'AGY CLI', path: cliBrain }],
      appStoragePath: path.join(tmp, 'missing-app-storage.json'),
      useUTCLogs: true,
      fetchImpl,
      nowFn: () => nowMs,
      officialQuotaIntervalMs: 30 * 60 * 1000,
      officialQuotaRunner: async () => {
        runnerCalls += 1;
        return SAMPLE_AGY_USAGE;
      },
    });
    await defaultCollector.syncOnce();
    assert.equal(runnerCalls, 0, '默认模式不得调用 agy CLI');
    assert.equal(ingestBodies[0].official_quotas, undefined);

    // 1. 显式开启 syncOfficialQuota=true，写入不匹配小号日志 -> 直接跳过不拉起 runner
    fs.writeFileSync(
      logPath,
      'I1223 16:05:00.000000 100 auth.go:1] applyAuthResult: email=other@gmail.com\n',
      'utf8',
    );
    const collector = new Collector({
      configPath: path.join(tmp, 'config.json'),
      statePath: path.join(tmp, 'state.json'),
      options: {
        serverUrl: 'https://quota.example.com',
        carpoolCode: 'AGY-2345-6789-ABCD',
        email: 'alice@gmail.com',
        syncOfficialQuota: true,
      },
      defaultRoots: [{ kind: 'agy_cli', label: 'AGY CLI', path: cliBrain }],
      appStoragePath: path.join(tmp, 'missing-app-storage.json'),
      useUTCLogs: true,
      fetchImpl,
      nowFn: () => nowMs,
      officialQuotaIntervalMs: 30 * 60 * 1000,
      officialQuotaRunner: async () => {
        runnerCalls += 1;
        return SAMPLE_AGY_USAGE;
      },
    });

    await collector.syncOnce();
    assert.equal(runnerCalls, 0);
    assert.equal(ingestBodies[1].official_quotas, undefined);

    // 2. 超过 30 分钟但无新增本地用量 -> 不空转轮询
    nowMs += 35 * 60 * 1000;
    fs.writeFileSync(
      logPath,
      'I1223 16:35:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n',
      'utf8',
    );
    await collector.syncOnce();
    assert.equal(runnerCalls, 0);

    // 3. 扫描到新增本地用量且已超过 30 分钟 -> 正常上报 4 条官方快照
    const convDir = path.join(cliBrain, 'conv-magpie-new', '.system_generated', 'logs');
    fs.mkdirSync(convDir, { recursive: true });
    fs.writeFileSync(
      path.join(convDir, 'transcript.jsonl'),
      JSON.stringify({
        step_index: 1,
        type: 'PLANNER_RESPONSE',
        created_at: '2026-12-23T16:36:00Z',
        model: 'gemini-4-neon-high',
        input_tokens: 1000,
        cache_read_tokens: 0,
        output_tokens: 200,
      }) + '\n',
      'utf8',
    );
    await collector.scanOnce();
    nowMs += 31 * 60 * 1000;
    await collector.syncOnce();
    assert.equal(runnerCalls, 1);
    const latest = ingestBodies[ingestBodies.length - 1];
    assert.equal(Array.isArray(latest.official_quotas), true);
    assert.equal(latest.official_quotas.length, 4);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
