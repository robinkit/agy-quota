import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import {
  classifyRateLimit,
  defaultSourceRoots,
  discoverTranscripts,
  extractConversationId,
  hashSessionId,
  scanFileIncremental,
} from '../src/scanner.mjs';

test('hashSessionId 与 Go 版 scanner.HashSessionID 精确一致', () => {
  // 对照 Go: sha256.Sum256([]byte(strings.TrimSpace(id))) -> hex[:16]
  const id = '  3a61d7d7-9534-4efb-9630-3fc156942660  ';
  const expected = crypto
    .createHash('sha256')
    .update('3a61d7d7-9534-4efb-9630-3fc156942660', 'utf8')
    .digest('hex')
    .slice(0, 16);

  assert.equal(hashSessionId(id), expected);
  assert.equal(hashSessionId('conv-abc-123'), 'cd67f91c10aeeb62');
  assert.equal(hashSessionId('conv-abc-123').length, 16);
});

test('extractConversationId 优先取 .system_generated 上一级目录名', () => {
  const p = path.join('C:', 'Users', 'dev', '.gemini', 'antigravity', 'brain', 'conv-xyz-99', '.system_generated', 'logs', 'transcript.jsonl');
  assert.equal(extractConversationId(p), 'conv-xyz-99');
});

test('defaultSourceRoots 跨平台覆盖 3 个标准目录', () => {
  const winRoots = defaultSourceRoots({
    platform: 'win32',
    homeDir: 'C:\\Users\\alice',
    env: { APPDATA: 'C:\\Users\\alice\\AppData\\Roaming' },
  });
  assert.deepEqual(
    winRoots.map((r) => r.kind),
    ['agy_desktop', 'agy_cli', 'orca_sessions'],
  );
  assert.ok(winRoots[2].path.includes('orca'));

  const macRoots = defaultSourceRoots({
    platform: 'darwin',
    homeDir: '/Users/alice',
    env: {},
  });
  assert.ok(macRoots[2].path.endsWith(path.join('Library', 'Application Support', 'orca', 'agy-sessions')));

  const linuxRoots = defaultSourceRoots({
    platform: 'linux',
    homeDir: '/home/alice',
    env: { XDG_CONFIG_HOME: '/home/alice/.xdg' },
  });
  assert.ok(linuxRoots[2].path.endsWith(path.join('.xdg', 'orca', 'agy-sessions')));
});

test('scanFileIncremental 增量偏移、多字节 UTF-8、半行不推进、截断归零与严格隐私脱敏', () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-scan-test-'));
  try {
    const convDir = path.join(tmpDir, 'conv-privacy-01', '.system_generated', 'logs');
    fs.mkdirSync(convDir, { recursive: true });
    const fp = path.join(convDir, 'transcript.jsonl');

    const secretText = 'TOP_SECRET_USER_PROMPT_AND_PRIVATE_CODE_PATH_/secret/repo/key.pem';
    const line1 = JSON.stringify({
      type: 'PLANNER_RESPONSE',
      step_index: 1,
      created_at: '2026-12-20T10:00:00.500Z',
      model: 'gemini-4-neon-high',
      input_tokens: 1200,
      cache_read_tokens: 800,
      output_tokens: 300,
      content: secretText,
      thinking: 'PRIVATE_CHAIN_OF_THOUGHT',
      file_path: '/Users/alice/secret-project/main.ts',
    });
    const line2 = JSON.stringify({
      type: 'ERROR_MESSAGE',
      step_index: 2,
      created_at: '2026-12-20T10:01:00Z',
      error_code: 429,
      content: `RESOURCE_EXHAUSTED for ${secretText}`,
    });
    const incompleteTail = '{"type":"PLANNER_RESPONSE","step_index":3,"model":"claude-opus-5-5"';

    fs.writeFileSync(fp, `${line1}\n${line2}\n${incompleteTail}`, 'utf8');

    const res1 = scanFileIncremental(fp, 0, '');
    assert.equal(res1.usageRecords.length, 1);
    assert.equal(res1.rateLimits.length, 1);
    assert.equal(res1.lastModel, 'gemini-4-neon-high');

    // 验证严格隐私字段白名单：绝不包含正文、思维链、文件路径或原始错误内容
    const u1 = res1.usageRecords[0];
    assert.deepEqual(Object.keys(u1).sort(), [
      'cache_read_tokens',
      'created_at',
      'input_tokens',
      'model',
      'output_tokens',
      'session_hash',
      'step_index',
    ]);
    assert.equal(u1.session_hash, hashSessionId('conv-privacy-01'));
    assert.equal(u1.created_at, '2026-12-20T10:00:00Z');
    assert.equal(JSON.stringify(res1).includes('TOP_SECRET'), false);
    assert.equal(JSON.stringify(res1).includes('PRIVATE_CHAIN'), false);
    assert.equal(JSON.stringify(res1).includes('secret-project'), false);

    // 验证限流记录脱敏
    const rl1 = res1.rateLimits[0];
    assert.deepEqual(Object.keys(rl1).sort(), [
      'created_at',
      'error_category',
      'pool',
      'session_hash',
      'step_index',
    ]);
    assert.equal(rl1.error_category, 'resource_exhausted');
    assert.equal(rl1.pool, 'gemini');

    // 半行不推进偏移，补齐后再次增量扫描可完整读取
    const restOfLine3 = ',"created_at":"2026-12-20T10:02:00Z","input_tokens":500,"cache_read_tokens":0,"output_tokens":200}\n';
    fs.appendFileSync(fp, restOfLine3, 'utf8');

    const res2 = scanFileIncremental(fp, res1.newOffset, res1.lastModel);
    assert.equal(res2.usageRecords.length, 1);
    assert.equal(res2.usageRecords[0].step_index, 3);
    assert.equal(res2.usageRecords[0].model, 'claude-opus-5-5');
    assert.equal(res2.truncated, false);

    // 文件被截断（变小）时自动归零重扫
    const shortLine = JSON.stringify({
      type: 'PLANNER_RESPONSE',
      step_index: 1,
      created_at: '2026-12-20T11:00:00Z',
      model: 'gemini-4-helix',
      input_tokens: 100,
      cache_read_tokens: 0,
      output_tokens: 50,
    });
    fs.writeFileSync(fp, `${shortLine}\n`, 'utf8');
    const res3 = scanFileIncremental(fp, res2.newOffset, res2.lastModel);
    assert.equal(res3.truncated, true);
    assert.equal(res3.usageRecords.length, 1);
    assert.equal(res3.usageRecords[0].model, 'gemini-4-helix');
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('discoverTranscripts 发现桌面端、CLI 与 Orca 目录', () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-disc-test-'));
  try {
    const deskBrain = path.join(tmpDir, 'desktop-brain');
    const cliBrain = path.join(tmpDir, 'cli-brain');
    const orcaRoot = path.join(tmpDir, 'orca-sessions');

    const f1 = path.join(deskBrain, 'c1', '.system_generated', 'logs', 'transcript.jsonl');
    const f2 = path.join(cliBrain, 'c2', '.system_generated', 'logs', 'transcript.jsonl');
    const f3 = path.join(orcaRoot, 'sessA', 'brain', 'c3', '.system_generated', 'logs', 'transcript.jsonl');
    for (const f of [f1, f2, f3]) {
      fs.mkdirSync(path.dirname(f), { recursive: true });
      fs.writeFileSync(f, '', 'utf8');
    }

    const roots = [
      { kind: 'agy_desktop', label: '桌面端', path: deskBrain },
      { kind: 'agy_cli', label: 'CLI', path: cliBrain },
      { kind: 'orca_sessions', label: 'Orca', path: orcaRoot },
    ];
    const { files, statuses } = discoverTranscripts(roots);
    assert.equal(files.length, 3);
    assert.equal(statuses.every((s) => s.exists && s.file_count === 1), true);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('classifyRateLimit 正确分类且不泄露原文', () => {
  const r = classifyRateLimit(429, null, 'Claude quota exceeded for private-user@company.com');
  assert.equal(r.matched, true);
  assert.equal(r.category, 'http_429');
  assert.equal(r.inferredPool, 'claude_gpt');
});
