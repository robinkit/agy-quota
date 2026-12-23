import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import vm from 'node:vm';
import plugin from '../index.mjs';
import {
  loadAndMergeConfig,
  normalizeCarpoolCode,
  normalizeServerUrl,
  saveConfig,
} from '../src/config.mjs';
import { resolveAllowedOrigin } from '../src/http-server.mjs';
import { hashSessionId } from '../src/scanner.mjs';

/**
 * 启动一个轻量级模拟 agy-quota 远端服务端（v0.4.1+ 协议）用于集成测试。
 */
async function startMockRemoteServer() {
  const joins = [];
  const ingests = [];
  const dashboardCalls = [];
  let strictAccountMatch = true;
  let tokenSeq = 0;
  const tokenToMember = new Map();
  let failIngest = false;

  const server = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://127.0.0.1');
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => {
      const bodyText = Buffer.concat(chunks).toString('utf8');
      let body = {};
      try {
        body = bodyText ? JSON.parse(bodyText) : {};
      } catch {
        body = {};
      }

      const send = (status, obj) => {
        res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' });
        res.end(JSON.stringify(obj));
      };

      if (req.method === 'POST' && u.pathname === '/api/carpool/join') {
        joins.push(body);
        if (body.code !== 'AGY-TEST-2026') {
          send(401, { error: '拼车码无效，请核对后重试' });
          return;
        }
        tokenSeq += 1;
        const deviceToken = `agy_dev_mock_token_${tokenSeq}_${body.email}`;
        const member = {
          id: tokenSeq,
          email: body.email,
          name: body.email.split('@')[0],
          role: tokenSeq === 1 ? 'captain' : 'member',
        };
        tokenToMember.set(deviceToken, member);
        send(201, {
          carpool: {
            id: 1,
            name: '测试拼车队',
            code_hint: 'AGY-****-2026',
            max_seats: 5,
            used_seats: tokenToMember.size,
            remaining_seats: 5 - tokenToMember.size,
            strict_account_match: strictAccountMatch,
          },
          member,
          device_token: deviceToken,
          token: deviceToken,
          reclaimed: false,
        });
        return;
      }

      const authHeader = String(req.headers.authorization || '');
      const token = authHeader.toLowerCase().startsWith('bearer ') ? authHeader.slice(7).trim() : '';
      const member = tokenToMember.get(token);
      if (!member) {
        send(401, { error: '无效设备 Token' });
        return;
      }

      if (req.method === 'GET' && u.pathname === '/api/agent/config') {
        send(200, {
          carpool_id: 1,
          carpool_name: '测试拼车队',
          member_name: member.name,
          member_email: member.email,
          member_role: member.role,
          bound_accounts: [member.email],
          bound_accounts_configured: true,
          strict_account_match: strictAccountMatch,
          updated_at: new Date().toISOString(),
        });
        return;
      }

      if (req.method === 'POST' && u.pathname === '/api/ingest') {
        if (failIngest) {
          send(503, { error: '远端临时维护' });
          return;
        }
        ingests.push({ memberEmail: member.email, token, body });
        send(200, {
          ok: true,
          carpool_name: '测试拼车队',
          member_name: member.name,
          member_email: member.email,
          usage_inserted: Array.isArray(body.usage) ? body.usage.length : 0,
          rate_limits_inserted: Array.isArray(body.rate_limits) ? body.rate_limits.length : 0,
          agent_config: {
            member_email: member.email,
            bound_accounts: [member.email],
            strict_account_match: strictAccountMatch,
          },
        });
        return;
      }

      if (req.method === 'GET' && u.pathname === '/api/dashboard') {
        dashboardCalls.push({
          token,
          window: u.searchParams.get('window'),
          pool: u.searchParams.get('pool'),
        });
        send(200, {
          window: u.searchParams.get('window') || '7d',
          pool: u.searchParams.get('pool') || 'all',
          timezone: 'Asia/Shanghai (UTC+8)',
          carpool: { id: 1, name: '测试拼车队' },
          team: {
            total_cost_usd: 42.5,
            pool_cap_usd: 200,
            cap_label: '7 天 20x 滚动总容量',
            cap_calibrated: true,
            usage_pct_of_cap: 21.25,
            input_tokens: 1500000,
            cache_read_tokens: 4500000,
            output_tokens: 320000,
            cache_hit_rate: 75.0,
            event_count: 120,
            enabled_members: 2,
            pools: {
              gemini: { cost_usd: 30, cap_usd: 120, usage_pct_of_cap: 25 },
              claude_gpt: { cost_usd: 12.5, cap_usd: 80, usage_pct_of_cap: 15.63 },
            },
          },
          members: [
            {
              id: 1,
              name: member.name,
              email: member.email,
              email_mask: 'al***@gmail.com',
              device_count: 1,
              is_self: true,
              role: 'captain',
              enabled: true,
              share_pct: 50,
              quota_cap_usd: 100,
              cost_usd: 28.5,
              team_share_pct: 67.1,
              quota_usage_pct: 28.5,
              quota_status: 'ok',
              input_tokens: 900000,
              cache_read_tokens: 3100000,
              output_tokens: 210000,
              cache_hit_rate: 77.5,
              event_count: 82,
              heartbeat_status: 'online',
              account_match_status: 'matched',
              models: [{ model: 'gemini-4-neon-high', pool: 'gemini', cost_usd: 28.5 }],
            },
          ],
        });
        return;
      }

      send(404, { error: 'not found' });
    });
  });

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const { port } = server.address();
  return {
    url: `http://127.0.0.1:${port}`,
    joins,
    ingests,
    dashboardCalls,
    setFailIngest(v) {
      failIngest = v;
    },
    setStrict(v) {
      strictAccountMatch = v;
    },
    close: () => new Promise((r) => server.close(r)),
  };
}

test('normalizeServerUrl 与 normalizeCarpoolCode 正确清洗输入', () => {
  assert.equal(normalizeServerUrl('quota.example.com/'), 'https://quota.example.com');
  assert.equal(normalizeServerUrl('http://127.0.0.1:8080///'), 'http://127.0.0.1:8080');
  assert.equal(normalizeServerUrl(''), '');
  assert.equal(normalizeCarpoolCode('  agy-ab 12 - cd34  '), 'AGY-AB12-CD34');
});

test('config.json 与 Magpie options 双入口互通且互不误覆盖', () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-cfg-test-'));
  try {
    const cfgPath = path.join(tmpDir, 'config.json');

    // 1. 首次从 options 传入 3 参数
    const c1 = loadAndMergeConfig(cfgPath, {
      serverUrl: 'quota.example.com',
      carpoolCode: 'agy-1111',
      email: 'Alice@Gmail.com',
    });
    assert.equal(c1.serverUrl, 'https://quota.example.com');
    assert.equal(c1.carpoolCode, 'AGY-1111');
    assert.equal(c1.email, 'alice@gmail.com');

    // 2. 用户在插件页面里修改了 email
    saveConfig(cfgPath, { ...c1, email: 'bob@gmail.com' });

    // 3. Magpie 重启时仍传旧 options（未变化）-> 必须保留页面刚改的 bob@gmail.com
    const c2 = loadAndMergeConfig(cfgPath, {
      serverUrl: 'quota.example.com',
      carpoolCode: 'agy-1111',
      email: 'Alice@Gmail.com',
    });
    assert.equal(c2.email, 'bob@gmail.com');

    // 4. 用户通过 magpie plugin options 改成 carol@gmail.com -> 立即覆盖生效
    const c3 = loadAndMergeConfig(cfgPath, {
      serverUrl: 'quota.example.com',
      carpoolCode: 'agy-1111',
      email: 'carol@gmail.com',
    });
    assert.equal(c3.email, 'carol@gmail.com');
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('端到端：自动 join 换 Token、严格过滤、修改邮箱重绑重评、断网补传与本地代理看板', async () => {
  const remote = await startMockRemoteServer();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-e2e-test-'));

  try {
    // 准备模拟 Orca 日志与 transcript（含 alice 与 bob 两个账号的调用）
    const orcaRoot = path.join(tmpDir, 'orca-sessions');
    const sessDir = path.join(orcaRoot, 'sess-01');
    const logDir = path.join(sessDir, 'log');
    const transcriptPath = path.join(sessDir, 'brain', 'conv-e2e-1', '.system_generated', 'logs', 'transcript.jsonl');
    fs.mkdirSync(logDir, { recursive: true });
    fs.mkdirSync(path.dirname(transcriptPath), { recursive: true });

    fs.writeFileSync(
      path.join(logDir, 'acp-server-20261220.log'),
      [
        'I1220 08:00:00.000 100 auth.go:1] applyAuthResult: email=alice@gmail.com',
        'I1220 10:00:00.000 100 auth.go:1] applyAuthResult: email=bob@gmail.com',
      ].join('\n'),
      'utf8',
    );

    const recAlice = JSON.stringify({
      type: 'PLANNER_RESPONSE',
      step_index: 1,
      created_at: '2026-12-20T09:00:00Z',
      model: 'gemini-4-neon-high',
      input_tokens: 1000,
      cache_read_tokens: 500,
      output_tokens: 200,
      content: 'SECRET_ALICE_PROMPT',
    });
    const recBob = JSON.stringify({
      type: 'PLANNER_RESPONSE',
      step_index: 2,
      created_at: '2026-12-20T11:00:00Z',
      model: 'claude-opus-5-5',
      input_tokens: 2000,
      cache_read_tokens: 0,
      output_tokens: 400,
      content: 'SECRET_BOB_PROMPT',
    });
    fs.writeFileSync(transcriptPath, `${recAlice}\n${recBob}\n`, 'utf8');

    const roots = [{ kind: 'orca_sessions', label: 'Orca 托管会话', path: orcaRoot }];
    const pluginDataDir = path.join(tmpDir, 'plugin-work');

    const inst = await plugin.server(
      { directory: pluginDataDir },
      {
        port: 0,
        disableBackground: true,
        defaultRoots: roots,
        appStoragePath: path.join(tmpDir, 'nonexistent-app-storage.json'),
        useUTCLogs: true,
      },
    );

    try {
      // 1. 初始状态未配置
      const st0 = await fetch(`${inst.url}/api/status`).then((r) => r.json());
      assert.equal(st0.configured, false);
      assert.equal(st0.accountStatus.matchStatus, 'unconfigured');

      // 2. 通过本地 HTTP API 提交 3 参数 -> 自动 join 换 Token + 仅上传 alice 的调用，bob 被严格过滤且不泄露邮箱
      const saveRes = await fetch(`${inst.url}/api/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          serverUrl: remote.url,
          carpoolCode: 'agy-test-2026',
          email: 'Alice@Gmail.com',
        }),
      }).then((r) => r.json());

      assert.equal(saveRes.ok, true);
      assert.equal(saveRes.joined, true);
      assert.equal(remote.joins.length, 1);
      assert.equal(remote.joins[0].client, 'magpie-plugin');
      assert.equal(remote.joins[0].code, 'AGY-TEST-2026');
      assert.equal(remote.joins[0].email, 'alice@gmail.com');

      assert.equal(remote.ingests.length, 1);
      const firstIngest = remote.ingests[0].body;
      assert.equal(firstIngest.usage.length, 1);
      assert.equal(firstIngest.usage[0].session_hash, hashSessionId('conv-e2e-1'));
      assert.equal(firstIngest.usage[0].step_index, 1);
      assert.equal(firstIngest.usage[0].model, 'gemini-4-neon-high');
      // 严禁上传 account_email 或正文，且当前本机最新账号为 bob（非 alice），绝不泄露 bob 的脱敏邮箱
      assert.equal('account_email' in firstIngest.usage[0], false);
      assert.equal(firstIngest.detected_account_match, false);
      assert.equal(firstIngest.matched_account_mask, undefined);
      assert.equal(JSON.stringify(firstIngest).includes('bob'), false);
      assert.equal(JSON.stringify(firstIngest).includes('SECRET_'), false);

      // 3. 代理拉取远端全队看板（规避 CORS）
      const dashResp = await fetch(`${inst.url}/api/dashboard?window=5h&pool=gemini`).then((r) => r.json());
      assert.equal(dashResp.configured, true);
      assert.equal(dashResp.dashboard.window, '5h');
      assert.equal(dashResp.dashboard.pool, 'gemini');
      assert.equal(remote.dashboardCalls.length, 1);
      assert.equal(remote.dashboardCalls[0].window, '5h');
      assert.equal(remote.dashboardCalls[0].pool, 'gemini');

      // 4. 修改邮箱为 bob@gmail.com（拼车码留空自动沿用）-> 自动重绑换新 Token，且原被过滤的 bob 记录立即重评上传！
      const rebindRes = await fetch(`${inst.url}/api/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          serverUrl: remote.url,
          carpoolCode: '',
          email: 'bob@gmail.com',
        }),
      }).then((r) => r.json());

      assert.equal(rebindRes.ok, true);
      assert.equal(remote.joins.length, 2);
      assert.equal(remote.joins[1].email, 'bob@gmail.com');
      assert.equal(remote.ingests.length, 2);
      const secondIngest = remote.ingests[1].body;
      assert.equal(secondIngest.usage.length, 1);
      assert.equal(secondIngest.usage[0].step_index, 2);
      assert.equal(secondIngest.usage[0].model, 'claude-opus-5-5');
      // 当前本机最新登录账号为 bob，现已匹配 -> 允许上报脱敏后的 bob mask
      assert.equal(secondIngest.detected_account_match, true);
      assert.equal(secondIngest.matched_account_mask, 'b***@gmail.com');

      // 5. 断网缓存补传：模拟远端 503 后追加一条新调用，恢复后自动补传
      remote.setFailIngest(true);
      const recBob2 = JSON.stringify({
        type: 'PLANNER_RESPONSE',
        step_index: 3,
        created_at: '2026-12-20T11:10:00Z',
        model: 'claude-sonnet-5-5',
        input_tokens: 600,
        cache_read_tokens: 100,
        output_tokens: 150,
      });
      fs.appendFileSync(transcriptPath, `${recBob2}\n`, 'utf8');

      const offlineSync = await fetch(`${inst.url}/api/sync`, { method: 'POST', body: '{}' }).then((r) => r.json());
      assert.equal(offlineSync.ok, false);
      assert.equal(offlineSync.status.syncStats.pending_usage, 1);

      remote.setFailIngest(false);
      const onlineSync = await fetch(`${inst.url}/api/sync`, { method: 'POST', body: '{}' }).then((r) => r.json());
      assert.equal(onlineSync.ok, true);
      assert.equal(onlineSync.status.syncStats.pending_usage, 0);
      assert.equal(remote.ingests.length, 3);
      assert.equal(remote.ingests[2].body.usage[0].step_index, 3);

      // 6. 暂停上报仅发空心跳
      const pauseRes = await fetch(`${inst.url}/api/pause`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ paused: true }),
      }).then((r) => r.json());
      assert.equal(pauseRes.paused, true);
      assert.equal(remote.ingests[remote.ingests.length - 1].body.paused, true);
      assert.equal(remote.ingests[remote.ingests.length - 1].body.usage.length, 0);
    } finally {
      await inst.stop();
    }
  } finally {
    await remote.close();
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('EADDRINUSE 端口冲突退避重试与热重启无缝接管', async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-port-test-'));
  // 先占一个随机本地端口，200ms 后主动释放，验证插件服务自动退避重连并成功绑定
  const blocker = http.createServer((_req, res) => res.end('old'));
  await new Promise((r) => blocker.listen(0, '127.0.0.1', r));
  const { port } = blocker.address();

  setTimeout(() => {
    blocker.close();
  }, 200);

  try {
    const inst = await plugin.server(
      { directory: tmpDir },
      {
        port,
        disableBackground: true,
        maxBindRetries: 10,
        retryBaseMs: 80,
        defaultRoots: [],
      },
    );
    try {
      assert.equal(inst.port, port);
      const health = await fetch(`${inst.url}/api/health`).then((r) => r.json());
      assert.equal(health.ok, true);
      assert.equal(health.id, 'agy-quota');
    } finally {
      await inst.stop();
    }
  } finally {
    blocker.close();
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('http-server 精准本机 CORS 白名单、OPTIONS 预检与 /_magpie/bridge.js 兜底', async () => {
  // 纯函数白名单与公网拒绝校验
  assert.equal(resolveAllowedOrigin('null'), 'null');
  assert.equal(resolveAllowedOrigin('http://127.0.0.1:18080'), 'http://127.0.0.1:18080');
  assert.equal(resolveAllowedOrigin('http://localhost:5173'), 'http://localhost:5173');
  assert.equal(resolveAllowedOrigin('http://[::1]:3000'), 'http://[::1]:3000');
  assert.equal(resolveAllowedOrigin('http://wails.localhost'), 'http://wails.localhost');
  assert.equal(resolveAllowedOrigin('magpie://app'), 'magpie://app');
  assert.equal(resolveAllowedOrigin('app://magpie'), 'app://magpie');
  assert.equal(resolveAllowedOrigin('https://evil.com'), '');
  assert.equal(resolveAllowedOrigin('http://localhost.evil.com'), '');
  assert.equal(resolveAllowedOrigin('http://192.168.1.10:8080'), '');

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-cors-test-'));
  try {
    const inst = await plugin.server(
      { directory: tmpDir },
      { port: 0, disableBackground: true, defaultRoots: [] },
    );
    try {
      // 1. 沙盒 iframe (Origin: null) 发起 OPTIONS 预检与 GET /api/status
      const optNull = await fetch(`${inst.url}/api/config`, {
        method: 'OPTIONS',
        headers: {
          Origin: 'null',
          'Access-Control-Request-Method': 'POST',
          'Access-Control-Request-Headers': 'content-type',
        },
      });
      assert.equal(optNull.status, 204);
      assert.equal(optNull.headers.get('access-control-allow-origin'), 'null');
      assert.equal(optNull.headers.get('access-control-allow-private-network'), 'true');

      const getLocal = await fetch(`${inst.url}/api/status`, {
        headers: { Origin: 'http://127.0.0.1:19999' },
      });
      assert.equal(getLocal.status, 200);
      assert.equal(getLocal.headers.get('access-control-allow-origin'), 'http://127.0.0.1:19999');

      // 2. 公网非法 Origin：OPTIONS 返回 403，GET 不得返回 ACAO 头
      const optEvil = await fetch(`${inst.url}/api/config`, {
        method: 'OPTIONS',
        headers: { Origin: 'https://evil.example.com' },
      });
      assert.equal(optEvil.status, 403);
      assert.equal(optEvil.headers.get('access-control-allow-origin'), null);

      const getEvil = await fetch(`${inst.url}/api/status`, {
        headers: { Origin: 'https://evil.example.com' },
      });
      assert.equal(getEvil.status, 200);
      assert.equal(getEvil.headers.get('access-control-allow-origin'), null);

      // 3. 独立打开时 /_magpie/bridge.js 与静态资源（index.html / style.css / app.js）均返回正确 MIME
      const bridgeRes = await fetch(`${inst.url}/_magpie/bridge.js`);
      assert.equal(bridgeRes.status, 200);
      assert.match(bridgeRes.headers.get('content-type') || '', /javascript/);

      const cssRes = await fetch(`${inst.url}/style.css`);
      assert.equal(cssRes.status, 200);
      assert.match(cssRes.headers.get('content-type') || '', /text\/css/);
      const appRes = await fetch(`${inst.url}/app.js`);
      assert.equal(appRes.status, 200);
      assert.match(appRes.headers.get('content-type') || '', /javascript/);
    } finally {
      await inst.stop();
    }
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('12,000 行大日志异步分片扫描期间 /api/status 仍毫秒级响应不阻塞事件循环', async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-bigscan-test-'));
  try {
    const desktopRoot = path.join(tmpDir, 'brain');
    const transcriptPath = path.join(desktopRoot, 'conv-huge', '.system_generated', 'logs', 'transcript.jsonl');
    fs.mkdirSync(path.dirname(transcriptPath), { recursive: true });

    const appStoragePath = path.join(tmpDir, 'app_storage.json');
    fs.writeFileSync(
      appStoragePath,
      JSON.stringify({ 'agy.onboarding.lastLoginUsername': 'alice@gmail.com' }),
      'utf8',
    );

    // 写入 12,000 行 JSONL（模拟重度用户的多 MB 日志）
    const baseMs = Date.parse('2026-12-20T00:00:00Z');
    const lines = [];
    for (let i = 1; i <= 12000; i++) {
      lines.push(
        JSON.stringify({
          type: 'PLANNER_RESPONSE',
          step_index: i,
          created_at: new Date(baseMs + i * 1000).toISOString(),
          model: i % 2 === 0 ? 'gemini-4-neon-high' : 'claude-sonnet-5-5',
          input_tokens: 100 + (i % 50),
          cache_read_tokens: 200,
          output_tokens: 40,
        }),
      );
    }
    fs.writeFileSync(transcriptPath, `${lines.join('\n')}\n`, 'utf8');

    const inst = await plugin.server(
      { directory: path.join(tmpDir, 'data') },
      {
        port: 0,
        disableBackground: true,
        defaultRoots: [{ kind: 'agy_desktop', label: 'Antigravity 桌面端', path: desktopRoot }],
        appStoragePath,
      },
    );

    try {
      // 并行触发全量异步重扫与多次 /api/status 探测，验证 HTTP 响应不被长阻塞
      const scanPromise = inst.collector.rescanAll();
      const latencies = [];
      for (let i = 0; i < 6; i++) {
        const t0 = performance.now();
        const r = await fetch(`${inst.url}/api/status`);
        assert.equal(r.status, 200);
        const body = await r.json();
        assert.equal(body.plugin_id, 'agy-quota');
        latencies.push(performance.now() - t0);
      }

      const scanRes = await scanPromise;
      assert.equal(scanRes.scanSummary.usage_added, 12000);
      const maxLatency = Math.max(...latencies);
      assert.ok(maxLatency < 800, `期望大扫描期间 /api/status 快速响应，实测最大延迟 ${maxLatency.toFixed(1)}ms`);
    } finally {
      await inst.stop();
    }
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('page/app.js 经典脚本语法与多宿主环境服务地址自动解析', async () => {
  const appJsPath = path.resolve(path.dirname(new URL(import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')), '../page/app.js');
  const code = fs.readFileSync(appJsPath, 'utf8');

  // 使用 vm.runInNewContext 确认 app.js 无需 type="module" 即可在经典 <script> 下无报错执行
  const sandbox = {
    URL,
    URLSearchParams,
    AbortController,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    console,
    fetch: globalThis.fetch,
    globalThis: null,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(code, sandbox, { filename: 'app.js' });

  const helpers = sandbox.__agyQuotaMagpiePage;
  assert.ok(helpers && typeof helpers.resolveServiceBase === 'function');

  // 1. Magpie 桌面端沙盒 iframe（opaque origin "null" + magpie.service="" + options.port=3499）
  const baseDesktop = await helpers.resolveServiceBase({
    locationObj: { protocol: 'http:', origin: 'null', hostname: 'wails.localhost', pathname: '/_magpie/plugin/agy-quota/index.html', search: '' },
    magpieObj: {
      ready: Promise.resolve({ dark: true }),
      service: '',
      options: { get: async () => ({ port: 3499 }) },
    },
  });
  assert.equal(baseDesktop, 'http://127.0.0.1:3499');

  // 2. Magpie Web 代理模式（magpie.service 非空）
  const baseWeb = await helpers.resolveServiceBase({
    locationObj: { protocol: 'http:', origin: 'null', hostname: '127.0.0.1', pathname: '/_magpie/plugin/agy-quota/index.html', search: '' },
    magpieObj: {
      ready: Promise.resolve({ dark: false }),
      service: 'http://127.0.0.1:18080/_magpie/service/agy-quota/',
      options: { get: async () => ({ port: 3498 }) },
    },
  });
  assert.equal(baseWeb, 'http://127.0.0.1:18080/_magpie/service/agy-quota');

  // 3. file:// 打开且带 ?port=3502
  const baseFile = await helpers.resolveServiceBase({
    locationObj: { protocol: 'file:', origin: 'null', hostname: '', pathname: '/plugins/magpie/page/index.html', search: '?port=3502' },
    magpieObj: null,
  });
  assert.equal(baseFile, 'http://127.0.0.1:3502');

  // 4. 其他本地静态端口打开（./api/health 返回 404）-> 自动回退 127.0.0.1:3498
  const baseOtherPort = await helpers.resolveServiceBase({
    locationObj: { protocol: 'http:', origin: 'http://127.0.0.1:8080', hostname: '127.0.0.1', pathname: '/plugins/magpie/page/index.html', search: '' },
    magpieObj: null,
    fetchFn: async () => ({ ok: false, status: 404, json: async () => ({}) }),
  });
  assert.equal(baseOtherPort, 'http://127.0.0.1:3498');

  // 5. 直接通过插件自身 HTTP 端口打开（./api/health 匹配 agy-quota）-> 返回 '.'
  const baseDirect = await helpers.resolveServiceBase({
    locationObj: { protocol: 'http:', origin: 'http://127.0.0.1:3498', hostname: '127.0.0.1', pathname: '/', search: '' },
    magpieObj: null,
    fetchFn: async () => ({ ok: true, status: 200, json: async () => ({ ok: true, id: 'agy-quota' }) }),
  });
  assert.equal(baseDirect, '.');

  // 6. 恶意公网 ?service=https://evil.com 被拒绝并安全回落 127.0.0.1:3498
  const baseSafe = await helpers.resolveServiceBase({
    locationObj: { protocol: 'file:', origin: 'null', hostname: '', pathname: '/index.html', search: '?service=https://evil.com' },
    magpieObj: null,
  });
  assert.equal(baseSafe, 'http://127.0.0.1:3498');
});
