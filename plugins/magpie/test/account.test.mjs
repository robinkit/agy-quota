import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import {
  AccountResolver,
  isValidEmail,
  maskEmail,
  matchesBoundAccounts,
  parseAuthLogFile,
  readDesktopAppStorageEmail,
} from '../src/account.mjs';

test('邮箱校验、脱敏与严格白名单过滤', () => {
  assert.equal(isValidEmail('Alice@Gmail.com'), true);
  assert.equal(isValidEmail('not-an-email'), false);
  assert.equal(maskEmail('alice@gmail.com'), 'al***@gmail.com');
  assert.equal(maskEmail('ab@gmail.com'), 'a***@gmail.com');

  assert.equal(matchesBoundAccounts('alice@gmail.com', ['alice@gmail.com'], true), true);
  assert.equal(matchesBoundAccounts('other@gmail.com', ['alice@gmail.com'], true), false);
  // 严格模式下空邮箱跳过；非严格模式下空邮箱放行
  assert.equal(matchesBoundAccounts('', ['alice@gmail.com'], true), false);
  assert.equal(matchesBoundAccounts('', ['alice@gmail.com'], false), true);
});

test('parseAuthLogFile 识别 glog 时间线与 2 秒内重复事件去重', () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-glog-test-'));
  try {
    const logPath = path.join(tmpDir, 'acp-server-20261220.log');
    const content = [
      'I1220 09:00:00.123456 1234 auth.go:10] random unrelated line',
      'I1220 09:05:10.000000 1234 auth.go:42] applyAuthResult: email=Alice@Gmail.com, ok=true',
      'I1220 09:05:11.000000 1234 auth.go:45] authenticated successfully as alice@gmail.com',
      'I1220 11:30:00.000000 1234 auth.go:42] applyAuthResult: email=private.alt@gmail.com',
    ].join('\n');
    fs.writeFileSync(logPath, content, 'utf8');

    const modTime = Date.UTC(2026, 11, 20, 12, 0, 0);
    const wins = parseAuthLogFile(logPath, modTime, { useUTC: true });
    assert.equal(wins.length, 2);
    assert.equal(wins[0].email, 'alice@gmail.com');
    assert.equal(wins[1].email, 'private.alt@gmail.com');
    assert.ok(wins[1].atMs > wins[0].atMs);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('AccountResolver 按 Orca 独立目录时间线与桌面 app_storage.json 准确归属账号', () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-resolver-test-'));
  try {
    const orcaRoot = path.join(tmpDir, 'orca-sessions');
    const sess1 = path.join(orcaRoot, 'sess-1');
    const sess2 = path.join(orcaRoot, 'sess-2');
    const deskBrain = path.join(tmpDir, 'desktop', 'brain');
    const appStoragePath = path.join(tmpDir, 'Antigravity', 'app_storage.json');

    fs.mkdirSync(path.join(sess1, 'log'), { recursive: true });
    fs.mkdirSync(path.join(sess1, 'brain', 'c1', '.system_generated', 'logs'), { recursive: true });
    fs.mkdirSync(path.join(sess2, 'log'), { recursive: true });
    fs.mkdirSync(path.join(sess2, 'brain', 'c2', '.system_generated', 'logs'), { recursive: true });
    fs.mkdirSync(path.join(deskBrain, 'c3', '.system_generated', 'logs'), { recursive: true });
    fs.mkdirSync(path.dirname(appStoragePath), { recursive: true });

    // sess-1 先登 alice，10:00 切小号 bob
    fs.writeFileSync(
      path.join(sess1, 'log', 'acp-server-20261220.log'),
      [
        'I1220 08:00:00.000 100 auth.go:1] applyAuthResult: email=alice@gmail.com',
        'I1220 10:00:00.000 100 auth.go:1] applyAuthResult: email=bob.private@gmail.com',
      ].join('\n'),
      'utf8',
    );
    // sess-2 独立会话一直登录 carol
    fs.writeFileSync(
      path.join(sess2, 'cli.log'),
      'I1220 08:30:00.000 100 auth.go:1] authenticated successfully as carol@gmail.com\n',
      'utf8',
    );
    // 桌面端 app_storage.json
    fs.writeFileSync(
      appStoragePath,
      JSON.stringify({ 'agy.onboarding.lastLoginUsername': 'DesktopUser@Gmail.com' }),
      'utf8',
    );

    assert.equal(readDesktopAppStorageEmail(appStoragePath), 'desktopuser@gmail.com');

    const resolver = new AccountResolver({ appStoragePath, useUTC: true });
    resolver.refresh([
      { kind: 'agy_desktop', label: '桌面端', path: deskBrain },
      { kind: 'orca_sessions', label: 'Orca', path: orcaRoot },
    ]);

    const t1 = path.join(sess1, 'brain', 'c1', '.system_generated', 'logs', 'transcript.jsonl');
    const t2 = path.join(sess2, 'brain', 'c2', '.system_generated', 'logs', 'transcript.jsonl');
    const tDesk = path.join(deskBrain, 'c3', '.system_generated', 'logs', 'transcript.jsonl');

    // sess-1 09:00 属于 alice，10:30 属于 bob.private
    assert.equal(resolver.resolveAccount('orca_sessions', t1, '2026-12-20T09:00:00Z'), 'alice@gmail.com');
    assert.equal(resolver.resolveAccount('orca_sessions', t1, '2026-12-20T10:30:00Z'), 'bob.private@gmail.com');
    // sess-2 独立隔离，10:30 仍属于 carol
    assert.equal(resolver.resolveAccount('orca_sessions', t2, '2026-12-20T10:30:00Z'), 'carol@gmail.com');
    // 桌面端在早于日志时间点回退 app_storage.json
    assert.equal(resolver.resolveAccount('agy_desktop', tDesk, '2026-12-19T00:00:00Z'), 'desktopuser@gmail.com');
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});
