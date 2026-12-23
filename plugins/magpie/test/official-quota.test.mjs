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

test('Magpie Collector 官方配额采集防串号与 5 分钟节流', async () => {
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

    // 1. 尚无任何 CLI 账号日志 -> 即使 agy 返回数据，因检测不到 CLI 邮箱也绝不上报
    const collector = new Collector({
      configPath: path.join(tmp, 'config.json'),
      statePath: path.join(tmp, 'state.json'),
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
      officialQuotaIntervalMs: 5 * 60 * 1000,
      officialQuotaRunner: async () => {
        runnerCalls += 1;
        return SAMPLE_AGY_USAGE;
      },
    });

    await collector.syncOnce();
    assert.equal(ingestBodies.length, 1);
    assert.equal(ingestBodies[0].official_quotas, undefined, '检测不到 CLI 邮箱时不得上报官方快照');

    // 2. 5 分钟后写入不匹配小号日志 -> 直接跳过不拉起 runner 也不上报
    nowMs += 6 * 60 * 1000;
    const prevCalls = runnerCalls;
    fs.writeFileSync(
      logPath,
      'I1223 16:05:00.000000 100 auth.go:1] applyAuthResult: email=other@gmail.com\n',
      'utf8',
    );
    await collector.syncOnce();
    assert.equal(runnerCalls, prevCalls);
    assert.equal(ingestBodies[1].official_quotas, undefined);

    // 3. 再过 5 分钟切回绑定邮箱 -> 正常上报 4 条官方快照
    nowMs += 6 * 60 * 1000;
    fs.writeFileSync(
      logPath,
      'I1223 16:11:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n',
      'utf8',
    );
    await collector.syncOnce();
    assert.equal(runnerCalls, prevCalls + 1);
    assert.equal(Array.isArray(ingestBodies[2].official_quotas), true);
    assert.equal(ingestBodies[2].official_quotas.length, 4);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
