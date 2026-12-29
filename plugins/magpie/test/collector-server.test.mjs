import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import vm from 'node:vm';
import plugin from '../index.mjs';
import { Collector } from '../src/collector.mjs';
import {
  loadAndMergeConfig,
  normalizeCarpoolCode,
  normalizeServerUrl,
  saveConfig,
} from '../src/config.mjs';
import {
  buildOpenBrowserCommand,
  isAllowedHostHeader,
  originAllowed,
  startHttpServer,
  validateExternalHttpUrl,
} from '../src/http-server.mjs';
import { hashSessionId } from '../src/scanner.mjs';

/**
 * 从 GET / 返回的 dashboard.html 中提取注入的随机令牌。
 */
async function fetchDashboardToken(baseUrl) {
  const resp = await fetch(`${baseUrl}/`);
  assert.equal(resp.status, 200);
  const html = await resp.text();
  const m = html.match(/<meta\s+name="agy-quota-token"\s+content="([^"]+)"\s*\/?>/i);
  assert.ok(m && m[1] && m[1] !== '__AGY_QUOTA_TOKEN__', 'dashboard.html 必须注入随机令牌 meta');
  return { token: m[1], html, headers: resp.headers };
}

/**
 * 发送自定义 Host 头的原生 HTTP 请求（Node fetch 不允许覆盖 Host 头）。
 */
function rawHttpGet({ port, path: reqPath, hostHeader, extraHeaders = {} }) {
  return new Promise((resolve, reject) => {
    const req = http.request(
      {
        hostname: '127.0.0.1',
        port,
        path: reqPath,
        method: 'GET',
        headers: {
          Host: hostHeader,
          ...extraHeaders,
        },
      },
      (res) => {
        const chunks = [];
        res.on('data', (c) => chunks.push(c));
        res.on('end', () => {
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: Buffer.concat(chunks).toString('utf8'),
          });
        });
      },
    );
    req.on('error', reject);
    req.end();
  });
}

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

test('端到端：自动 join 换 Token、严格过滤、修改邮箱重绑重评、断网补传与同源令牌代理看板', async () => {
  const remote = await startMockRemoteServer();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-e2e-test-'));

  try {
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
      const { token } = await fetchDashboardToken(inst.url);
      const authHeaders = { 'x-agy-quota-token': token };

      // 1. 初始状态未配置
      const st0 = await fetch(`${inst.url}/api/status`, { headers: authHeaders }).then((r) => r.json());
      assert.equal(st0.configured, false);
      assert.equal(st0.accountStatus.matchStatus, 'unconfigured');

      // 2. 通过本地 HTTP API 提交 3 参数 -> 自动 join 换 Token + 仅上传 alice 的调用
      const saveRes = await fetch(`${inst.url}/api/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders },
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
      assert.equal('account_email' in firstIngest.usage[0], false);
      assert.equal(firstIngest.detected_account_match, false);
      assert.equal(firstIngest.matched_account_mask, undefined);
      assert.equal(JSON.stringify(firstIngest).includes('bob'), false);
      assert.equal(JSON.stringify(firstIngest).includes('SECRET_'), false);

      // 3. 同源代理拉取远端全队看板
      const dashResp = await fetch(`${inst.url}/api/dashboard?window=5h&pool=gemini`, {
        headers: authHeaders,
      }).then((r) => r.json());
      assert.equal(dashResp.configured, true);
      assert.equal(dashResp.dashboard.window, '5h');
      assert.equal(dashResp.dashboard.pool, 'gemini');
      assert.equal(remote.dashboardCalls.length, 1);
      assert.equal(remote.dashboardCalls[0].window, '5h');
      assert.equal(remote.dashboardCalls[0].pool, 'gemini');

      // 4. 修改邮箱为 bob@gmail.com（拼车码留空自动沿用）
      const rebindRes = await fetch(`${inst.url}/api/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders },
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
      assert.equal(secondIngest.detected_account_match, true);
      assert.equal(secondIngest.matched_account_mask, 'b***@gmail.com');

      // 5. 断网缓存补传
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

      const offlineSync = await fetch(`${inst.url}/api/sync`, {
        method: 'POST',
        headers: authHeaders,
        body: '{}',
      }).then((r) => r.json());
      assert.equal(offlineSync.ok, false);
      assert.equal(offlineSync.status.syncStats.pending_usage, 1);

      remote.setFailIngest(false);
      const onlineSync = await fetch(`${inst.url}/api/sync`, {
        method: 'POST',
        headers: authHeaders,
        body: '{}',
      }).then((r) => r.json());
      assert.equal(onlineSync.ok, true);
      assert.equal(onlineSync.status.syncStats.pending_usage, 0);
      assert.equal(remote.ingests.length, 3);
      assert.equal(remote.ingests[2].body.usage[0].step_index, 3);

      // 6. 暂停上报仅发空心跳
      const pauseRes = await fetch(`${inst.url}/api/pause`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders },
        body: JSON.stringify({ paused: true }),
      }).then((r) => r.json());
      assert.equal(pauseRes.paused, true);
      assert.equal(remote.ingests[remote.ingests.length - 1].body.paused, true);
      assert.equal(remote.ingests[remote.ingests.length - 1].body.usage.length, 0);
      assert.match(String(remote.joins[0].device_id || ''), /^[a-f0-9]{16}$/);
      assert.equal(remote.ingests[0].body.device_id, remote.joins[0].device_id);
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

test('http-server 托管 dashboard.html、安全响应头、随机令牌鉴权与跨 Host 拒绝', async () => {
  // 1. Host 白名单与 Origin 白名单纯函数单元测试
  assert.equal(isAllowedHostHeader('127.0.0.1:3498', 3498), true);
  assert.equal(isAllowedHostHeader('localhost:3498', 3498), true);
  assert.equal(isAllowedHostHeader('[::1]:3498', 3498), true);
  assert.equal(isAllowedHostHeader('127.0.0.1:9999', 3498), false);
  assert.equal(isAllowedHostHeader('127.0.0.1', 3498), false);
  assert.equal(isAllowedHostHeader('evil.com:3498', 3498), false);
  assert.equal(isAllowedHostHeader('127.0.0.1.evil.com:3498', 3498), false);
  assert.equal(isAllowedHostHeader('', 3498), false);

  assert.equal(originAllowed(undefined, 3498), true);
  assert.equal(originAllowed(undefined, 3498, { required: true }), false);
  assert.equal(originAllowed('null', 3498, { required: true }), true);
  assert.equal(originAllowed('http://127.0.0.1:3498', 3498, { required: true }), true);
  assert.equal(originAllowed('http://localhost:3498', 3498, { required: true }), true);
  assert.equal(originAllowed('http://[::1]:3498', 3498, { required: true }), true);
  assert.equal(originAllowed('http://127.0.0.1:9999', 3498, { required: true }), false);
  assert.equal(originAllowed('https://evil.example', 3498, { required: true }), false);
  assert.equal(originAllowed('', 3498, { required: true }), false);

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-sec-test-'));
  try {
    const inst = await plugin.server(
      { directory: tmpDir },
      { port: 0, disableBackground: true, defaultRoots: [] },
    );
    try {
      // 2. GET / 与 GET /dashboard 返回 dashboard.html，含注入 token 且无 X-Frame-Options: DENY
      const { token, html, headers } = await fetchDashboardToken(inst.url);
      assert.equal(token, inst.authToken);
      assert.ok(html.includes('id="config-form"'), 'GET / 应直接返回完整看板页 dashboard.html');
      assert.ok(html.includes('id="tab-dashboard"') && html.includes('id="tab-config"'), 'dashboard.html 应包含 2-Tab 切换按钮');
      assert.ok(html.includes('id="panel-dashboard"') && html.includes('id="panel-config"'), 'dashboard.html 应包含对应 Tab 面板');
      assert.ok(html.includes('id="topbar-synced-pill"') && html.includes('id="btn-go-config"'), 'dashboard.html 应包含顶栏已同步徽章与未配置跳转按钮');
      assert.ok(html.includes('./app.js'), 'dashboard.html 应加载 ./app.js');
      assert.equal(headers.get('x-frame-options'), null, '不得设置 X-Frame-Options 以免 Magpie iframe 拦截');
      assert.equal(headers.get('cache-control'), 'no-store');
      assert.equal(headers.get('x-content-type-options'), 'nosniff');
      assert.equal(headers.get('referrer-policy'), 'no-referrer');
      assert.equal(headers.get('cross-origin-resource-policy'), 'cross-origin');

      const dashRouteRes = await fetch(`${inst.url}/dashboard`);
      assert.equal(dashRouteRes.status, 200);
      assert.equal(dashRouteRes.headers.get('x-frame-options'), null);
      const dashRouteHtml = await dashRouteRes.text();
      assert.ok(dashRouteHtml.includes(`content="${token}"`));

      // 3. 轻量桥接页 index.html 与 boot.js 静态存在且不包含任何 fetch()
      const pageDir = path.resolve(
        path.dirname(new URL(import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')),
        '../page',
      );
      const bootJsDisk = fs.readFileSync(path.join(pageDir, 'boot.js'), 'utf8');
      const appJsDisk = fs.readFileSync(path.join(pageDir, 'app.js'), 'utf8');
      const indexHtmlDisk = fs.readFileSync(path.join(pageDir, 'index.html'), 'utf8');
      assert.ok(!/\bfetch\s*\(/.test(bootJsDisk), 'boot.js 严禁发起 fetch 请求');
      assert.ok(!/\bfetch\s*\(/.test(indexHtmlDisk), 'index.html 严禁发起 fetch 请求');
      assert.ok(!/\bsessionStorage\b/.test(appJsDisk), 'app.js 不应访问 sessionStorage');
      assert.ok(!/\b(localStorage|sessionStorage)\b/.test(bootJsDisk), 'boot.js 严禁访问 localStorage/sessionStorage');
      // 校验 app.js 在严格沙盒 iframe（访问 window.localStorage 直接抛 SecurityError）中可零报错加载与切换展示模式
      {
        const throwingWindow = {};
        Object.defineProperty(throwingWindow, 'localStorage', {
          get() {
            throw new DOMException('Blocked a frame with origin "null" from accessing storage.', 'SecurityError');
          },
        });
        const sandbox = {
          window: throwingWindow,
          URL,
          URLSearchParams,
          console,
          setTimeout,
          clearTimeout,
          setInterval,
          clearInterval,
          Buffer,
          TextDecoder,
          globalThis: {},
        };
        sandbox.globalThis = sandbox;
        vm.runInNewContext(appJsDisk, sandbox);
        const h = sandbox.__agyQuotaMagpiePage;
        assert.equal(h.loadDisplayMode(), 'remaining');
        assert.equal(h.saveDisplayMode('used'), 'used');
      }
      assert.ok(indexHtmlDisk.includes('_magpie/bridge.js'));
      assert.ok(indexHtmlDisk.includes('boot.js'));

      const bootHttpRes = await fetch(`${inst.url}/boot.js`);
      assert.equal(bootHttpRes.status, 200);
      assert.match(bootHttpRes.headers.get('content-type') || '', /javascript/);

      // 4. API 令牌鉴权：无 token / 错 token 返回 403 且带结构化 code: 'invalid_token'，正确 token 返回 200
      const noTokenStatus = await fetch(`${inst.url}/api/status`);
      assert.equal(noTokenStatus.status, 403);
      const noTokenBody = await noTokenStatus.json();
      assert.equal(noTokenBody.code, 'invalid_token');

      const badTokenStatus = await fetch(`${inst.url}/api/status`, {
        headers: { 'x-agy-quota-token': 'wrong-token' },
      });
      assert.equal(badTokenStatus.status, 403);
      const badTokenBody = await badTokenStatus.json();
      assert.equal(badTokenBody.code, 'invalid_token');

      const badTokenConfig = await fetch(`${inst.url}/api/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'x-agy-quota-token': 'wrong-token' },
        body: '{}',
      });
      assert.equal(badTokenConfig.status, 403);
      const badTokenConfigBody = await badTokenConfig.json();
      assert.equal(badTokenConfigBody.code, 'invalid_token');

      const okStatus = await fetch(`${inst.url}/api/status`, {
        headers: { 'x-agy-quota-token': token },
      });
      assert.equal(okStatus.status, 200);
      const okBody = await okStatus.json();
      assert.equal(okBody.plugin_id, 'agy-quota');

      // 4.1 真实 Magpie 沙盒 iframe（Origin: null）预检 + 带令牌放行 + 无/错令牌拦截
      const nullOptRes = await fetch(`${inst.url}/api/status`, {
        method: 'OPTIONS',
        headers: {
          Origin: 'null',
          'Access-Control-Request-Method': 'GET',
          'Access-Control-Request-Headers': 'x-agy-quota-token',
        },
      });
      assert.equal(nullOptRes.status, 204);
      assert.equal(nullOptRes.headers.get('access-control-allow-origin'), 'null');
      assert.match(nullOptRes.headers.get('access-control-allow-methods') || '', /GET/);
      assert.match(nullOptRes.headers.get('access-control-allow-methods') || '', /POST/);
      assert.match(nullOptRes.headers.get('access-control-allow-methods') || '', /OPTIONS/);
      assert.match(nullOptRes.headers.get('access-control-allow-headers') || '', /x-agy-quota-token/i);
      assert.equal(nullOptRes.headers.get('access-control-allow-private-network'), 'true');
      assert.equal(nullOptRes.headers.get('access-control-max-age'), '600');
      assert.equal(nullOptRes.headers.get('vary'), 'Origin');

      const nullGetOk = await fetch(`${inst.url}/api/status`, {
        headers: { Origin: 'null', 'x-agy-quota-token': token },
      });
      assert.equal(nullGetOk.status, 200);
      assert.equal(nullGetOk.headers.get('access-control-allow-origin'), 'null');
      assert.equal(nullGetOk.headers.get('vary'), 'Origin');

      const nullPostOk = await fetch(`${inst.url}/api/pause`, {
        method: 'POST',
        headers: {
          Origin: 'null',
          'Content-Type': 'application/json',
          'x-agy-quota-token': token,
        },
        body: JSON.stringify({ paused: false }),
      });
      assert.equal(nullPostOk.status, 200);
      assert.equal(nullPostOk.headers.get('access-control-allow-origin'), 'null');
      assert.equal(nullPostOk.headers.get('vary'), 'Origin');

      const nullStaticOk = await fetch(`${inst.url}/app.js`, {
        headers: { Origin: 'null' },
      });
      assert.equal(nullStaticOk.status, 200);
      assert.equal(nullStaticOk.headers.get('access-control-allow-origin'), 'null');
      assert.equal(nullStaticOk.headers.get('vary'), 'Origin');

      const nullGetMissingToken = await fetch(`${inst.url}/api/status`, {
        headers: { Origin: 'null' },
      });
      assert.equal(nullGetMissingToken.status, 403);

      const nullGetWrongToken = await fetch(`${inst.url}/api/status`, {
        headers: { Origin: 'null', 'x-agy-quota-token': 'wrong-token' },
      });
      assert.equal(nullGetWrongToken.status, 403);

      // 4.2 外部跨站 Origin（OPTIONS 与 GET 均严格拒绝且不暴露 ACAO）
      const optRes = await fetch(`${inst.url}/api/status`, {
        method: 'OPTIONS',
        headers: {
          Origin: 'https://evil.example',
          'Access-Control-Request-Headers': 'x-agy-quota-token',
        },
      });
      assert.equal(optRes.status, 403);
      assert.equal(optRes.headers.get('access-control-allow-origin'), null);

      const evilGetRes = await fetch(`${inst.url}/api/status`, {
        headers: {
          Origin: 'https://evil.example',
          'x-agy-quota-token': token,
        },
      });
      assert.equal(evilGetRes.status, 403);
      assert.equal(evilGetRes.headers.get('access-control-allow-origin'), null);

      // 5. 跨 Host 请求（DNS Rebinding 防护）一律返回 403
      const evilHostRoot = await rawHttpGet({
        port: inst.port,
        path: '/',
        hostHeader: `evil.example.com:${inst.port}`,
      });
      assert.equal(evilHostRoot.status, 403);

      const wrongPortHost = await rawHttpGet({
        port: inst.port,
        path: '/api/status',
        hostHeader: '127.0.0.1:9999',
        extraHeaders: { 'x-agy-quota-token': token },
      });
      assert.equal(wrongPortHost.status, 403);

      const validLocalhost = await rawHttpGet({
        port: inst.port,
        path: '/api/status',
        hostHeader: `localhost:${inst.port}`,
        extraHeaders: { 'x-agy-quota-token': token },
      });
      assert.equal(validLocalhost.status, 200);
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
      const { token } = await fetchDashboardToken(inst.url);
      const scanPromise = inst.collector.rescanAll();
      const latencies = [];
      for (let i = 0; i < 6; i++) {
        const t0 = performance.now();
        const r = await fetch(`${inst.url}/api/status`, {
          headers: { 'x-agy-quota-token': token },
        });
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

test('page/boot.js 与 page/app.js 经典脚本执行、桥接跳转决策与主题 Tokens 透传', async () => {
  const pageDir = path.resolve(
    path.dirname(new URL(import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')),
    '../page',
  );

  // 加载 boot.js
  const bootSandbox = {
    URL,
    URLSearchParams,
    TextEncoder,
    btoa,
    Buffer,
    setTimeout,
    clearTimeout,
    console,
    globalThis: null,
  };
  bootSandbox.globalThis = bootSandbox;
  vm.runInNewContext(fs.readFileSync(path.join(pageDir, 'boot.js'), 'utf8'), bootSandbox, {
    filename: 'boot.js',
  });
  const bootHelpers = bootSandbox.__agyQuotaMagpieBoot;
  assert.ok(bootHelpers && typeof bootHelpers.resolveBootTarget === 'function');

  // 1. Magpie 桌面端（无 service，options.port=3499，深色 + tokens）-> 跳转 http://127.0.0.1:3499/?theme=dark&lang=zh&tokens=...
  const desktopTarget = await bootHelpers.resolveBootTarget({
    locationObj: {
      protocol: 'http:',
      origin: 'null',
      hostname: 'wails.localhost',
      pathname: '/_magpie/plugin/agy-quota/index.html',
      search: '',
    },
    magpieObj: {
      ready: Promise.resolve({
        dark: true,
        lang: 'zh-CN',
        tokens: { bg: '#10141f', surface: '#182030', primary: '#3b82f6' },
      }),
      service: '',
      options: { get: async () => ({ port: 3499 }) },
    },
  });
  assert.equal(desktopTarget.mode, 'redirect');
  const desktopUrl = new URL(desktopTarget.targetUrl);
  assert.equal(desktopUrl.origin, 'http://127.0.0.1:3499');
  assert.equal(desktopUrl.searchParams.get('theme'), 'dark');
  assert.equal(desktopUrl.searchParams.get('lang'), 'zh-CN');
  assert.ok(desktopUrl.searchParams.get('tokens'));

  // 2. Magpie Web（注入了 window.magpie.service）-> 跳 service 并自动补齐末尾 `/`
  const webTarget = await bootHelpers.resolveBootTarget({
    locationObj: {
      protocol: 'https:',
      origin: 'https://magpie.example.com',
      hostname: 'magpie.example.com',
      href: 'https://magpie.example.com/_magpie/plugin/agy-quota/index.html',
      search: '',
    },
    magpieObj: {
      ready: Promise.resolve({ dark: false, lang: 'en' }),
      service: '/_magpie/service/agy-quota',
      options: { get: async () => ({ port: 3498 }) },
    },
  });
  assert.equal(webTarget.mode, 'redirect');
  assert.equal(webTarget.targetUrl, 'https://magpie.example.com/_magpie/service/agy-quota/?theme=light&lang=en');

  // 3. 远程主机访问且未注入 service -> 不盲跳 127.0.0.1，返回 SSH 端口转发提示
  const remoteTarget = await bootHelpers.resolveBootTarget({
    locationObj: {
      protocol: 'https:',
      origin: 'https://remote-dev.example.com',
      hostname: 'remote-dev.example.com',
      search: '',
    },
    magpieObj: {
      ready: Promise.resolve({ dark: true }),
      service: '',
      options: { get: async () => ({ port: 3498 }) },
    },
  });
  assert.equal(remoteTarget.mode, 'ssh_hint');
  assert.equal(remoteTarget.hostname, 'remote-dev.example.com');
  assert.equal(remoteTarget.port, 3498);

  // 加载 app.js 并验证它能正确解码 boot.js 生成的 theme/tokens 并过滤恶意 CSS 值
  const appSandbox = {
    URL,
    URLSearchParams,
    TextDecoder,
    atob,
    Buffer,
    AbortController,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    console,
    fetch: globalThis.fetch,
    globalThis: null,
  };
  appSandbox.globalThis = appSandbox;
  vm.runInNewContext(fs.readFileSync(path.join(pageDir, 'app.js'), 'utf8'), appSandbox, {
    filename: 'app.js',
  });
  const appHelpers = appSandbox.__agyQuotaMagpiePage;
  assert.ok(appHelpers && typeof appHelpers.applyHostTheme === 'function');

  const appliedProps = new Map();
  const fakeDoc = {
    documentElement: {
      dataset: {},
      lang: '',
      style: {
        colorScheme: '',
        setProperty(k, v) {
          appliedProps.set(k, v);
        },
      },
    },
    querySelector(sel) {
      if (sel.includes('agy-quota-token')) {
        return { getAttribute: () => 'abc123token' };
      }
      return null;
    },
  };

  appHelpers.applyHostTheme(desktopUrl.search, fakeDoc);
  assert.equal(fakeDoc.documentElement.dataset.theme, 'dark');
  assert.equal(fakeDoc.documentElement.lang, 'zh-CN');
  assert.equal(appliedProps.get('--bg'), '#10141f');
  assert.equal(appliedProps.get('--surface'), '#182030');
  assert.equal(appliedProps.get('--primary'), '#3b82f6');
  assert.equal(appHelpers.readAuthToken(fakeDoc), 'abc123token');
  assert.equal(appHelpers.buildSameOriginApiUrl('/api/status?window=7d'), './api/status?window=7d');
  assert.equal(appHelpers.resolveInitialTab(true), 'dashboard');
  assert.equal(appHelpers.resolveInitialTab(false), 'config');
  assert.equal(appHelpers.normalizeTab('config'), 'config');
  assert.equal(appHelpers.normalizeTab('dashboard'), 'dashboard');
  assert.equal(appHelpers.normalizeTab('unknown'), 'dashboard');

  // 恶意 CSS 注入 token 被拦截
  const badTokens = Buffer.from(JSON.stringify({ bg: 'red; background: url(https://evil.com)' })).toString('base64url');
  const parsedBad = appHelpers.parseHostThemeParams(`?theme=light&tokens=${badTokens}`);
  assert.equal(Object.keys(parsedBad.tokens).length, 0);

  // 本地令牌 403 失效自动静默刷新判定与 10 秒防死循环保护
  assert.equal(appHelpers.isInvalidTokenError({ status: 403, code: 'invalid_token', message: 'denied' }), true);
  assert.equal(appHelpers.isInvalidTokenError({ status: 403, message: '无效或缺失本地访问令牌' }), true);
  assert.equal(appHelpers.isInvalidTokenError({ status: 403, message: '禁止跨站访问' }), false);
  assert.equal(appHelpers.isInvalidTokenError({ status: 500, code: 'invalid_token', message: '令牌异常' }), false);

  const reload1 = appHelpers.buildTokenReloadUrl('http://127.0.0.1:3498/?theme=dark&lang=zh-CN', 1700000000000, 10000);
  assert.ok(reload1, '首次令牌失效必须构造带 _r 时间戳的刷新地址');
  const reload1Url = new URL(reload1);
  assert.equal(reload1Url.searchParams.get('theme'), 'dark');
  assert.equal(reload1Url.searchParams.get('lang'), 'zh-CN');
  assert.equal(reload1Url.searchParams.get('_r'), '1700000000000');

  // 10 秒冷却窗口内返回 null，阻止死循环刷新
  const reloadBlocked = appHelpers.buildTokenReloadUrl(reload1, 1700000005000, 10000);
  assert.equal(reloadBlocked, null);

  // 超过 10 秒后允许再次刷新
  const reloadAfterCooldown = appHelpers.buildTokenReloadUrl(reload1, 1700000010000, 10000);
  assert.ok(reloadAfterCooldown);
  assert.equal(new URL(reloadAfterCooldown).searchParams.get('_r'), '1700000010000');

  // 非 HTTP(S) URL 不触发刷新
  assert.equal(appHelpers.buildTokenReloadUrl('about:blank', 1700000000000, 10000), null);

  // maybeAutoReloadOnInvalidToken 端到端行为（首次 replace、冷却内停止并标记 exhausted）
  const replacedUrls = [];
  const err403 = Object.assign(new Error('无效或缺失本地访问令牌'), { status: 403, code: 'invalid_token' });
  const didReload = appHelpers.maybeAutoReloadOnInvalidToken(
    err403,
    {
      href: 'http://127.0.0.1:3498/?theme=dark',
      replace(u) {
        replacedUrls.push(u);
      },
    },
    1700000020000,
  );
  assert.equal(didReload, true);
  assert.equal(err403.tokenReloadTriggered, true);
  assert.equal(replacedUrls.length, 1);
  assert.equal(new URL(replacedUrls[0]).searchParams.get('_r'), '1700000020000');

  // 在全新沙盒中模拟 10 秒冷却期内再次遇到 403 -> 不再触发 replace，标记 exhausted
  const appSandbox2 = { ...appSandbox, globalThis: null };
  appSandbox2.globalThis = appSandbox2;
  vm.runInNewContext(fs.readFileSync(path.join(pageDir, 'app.js'), 'utf8'), appSandbox2, {
    filename: 'app.js',
  });
  const appHelpers2 = appSandbox2.__agyQuotaMagpiePage;
  const replacedUrls2 = [];
  const err403Second = Object.assign(new Error('无效或缺失本地访问令牌'), { status: 403, code: 'invalid_token' });
  const didReload2 = appHelpers2.maybeAutoReloadOnInvalidToken(
    err403Second,
    {
      href: replacedUrls[0],
      replace(u) {
        replacedUrls2.push(u);
      },
    },
    1700000023000,
  );
  assert.equal(didReload2, false);
  assert.equal(err403Second.tokenReloadExhausted, true);
  assert.equal(replacedUrls2.length, 0);
});

test('POST /api/open-dashboard 校验令牌、仅打开已配置合法 HTTP(S) 地址并拒绝非法协议', async () => {
  // 1. 纯函数校验与各平台命令构造（严禁 shell / cmd /c）
  assert.deepEqual(validateExternalHttpUrl('https://quota.example.com'), {
    ok: true,
    url: 'https://quota.example.com/',
  });
  assert.deepEqual(validateExternalHttpUrl('http://127.0.0.1:8096/team'), {
    ok: true,
    url: 'http://127.0.0.1:8096/team',
  });
  assert.equal(validateExternalHttpUrl('').ok, false);
  assert.equal(validateExternalHttpUrl('javascript:alert(1)').ok, false);
  assert.equal(validateExternalHttpUrl('file:///etc/passwd').ok, false);
  assert.equal(validateExternalHttpUrl('https://quota.example.com\ncalc.exe').ok, false);
  assert.equal(validateExternalHttpUrl('https://quota.example.com --evil').ok, false);

  assert.deepEqual(buildOpenBrowserCommand('https://quota.example.com', 'win32'), {
    command: 'rundll32.exe',
    args: ['url.dll,FileProtocolHandler', 'https://quota.example.com/'],
  });
  assert.deepEqual(buildOpenBrowserCommand('https://quota.example.com', 'darwin'), {
    command: 'open',
    args: ['https://quota.example.com/'],
  });
  assert.deepEqual(buildOpenBrowserCommand('https://quota.example.com', 'linux'), {
    command: 'xdg-open',
    args: ['https://quota.example.com/'],
  });

  // 2. HTTP 端到端接口测试（注入模拟 opener，不弹窗）
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-open-dash-test-'));
  const openedUrls = [];
  try {
    const inst = await plugin.server(
      { directory: tmpDir },
      {
        port: 0,
        disableBackground: true,
        defaultRoots: [],
        openExternalUrl: async (url) => {
          openedUrls.push(url);
        },
      },
    );
    try {
      const { token } = await fetchDashboardToken(inst.url);

      // 2.1 无令牌 / 错令牌拒 403 且带 code: 'invalid_token'
      const noTok = await fetch(`${inst.url}/api/open-dashboard`, { method: 'POST', body: '{}' });
      assert.equal(noTok.status, 403);
      assert.equal((await noTok.json()).code, 'invalid_token');

      const badTok = await fetch(`${inst.url}/api/open-dashboard`, {
        method: 'POST',
        headers: { 'x-agy-quota-token': 'bad-token' },
        body: '{}',
      });
      assert.equal(badTok.status, 403);
      assert.equal((await badTok.json()).code, 'invalid_token');
      assert.equal(openedUrls.length, 0);

      // 2.2 未配置 serverUrl 返回 400 友好提示
      const uncfg = await fetch(`${inst.url}/api/open-dashboard`, {
        method: 'POST',
        headers: { 'x-agy-quota-token': token, 'Content-Type': 'application/json' },
        body: JSON.stringify({ url: 'https://evil.example.com' }),
      });
      assert.equal(uncfg.status, 400);
      const uncfgBody = await uncfg.json();
      assert.match(uncfgBody.error || '', /尚未配置/);
      assert.equal(openedUrls.length, 0);

      // 2.3 配置合法 https:// 地址后调用成功，且严格忽略请求体中任何外部 URL
      inst.collector.config.serverUrl = 'https://quota.example.com';
      const okResp = await fetch(`${inst.url}/api/open-dashboard`, {
        method: 'POST',
        headers: {
          Origin: 'null',
          'x-agy-quota-token': token,
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({ url: 'https://attacker.example.com', serverUrl: 'javascript:alert(1)' }),
      });
      assert.equal(okResp.status, 200);
      assert.equal(okResp.headers.get('access-control-allow-origin'), 'null');
      const okBody = await okResp.json();
      assert.equal(okBody.ok, true);
      assert.equal(okBody.url, 'https://quota.example.com/');
      assert.deepEqual(openedUrls, ['https://quota.example.com/']);

      // 2.4 非法协议或含换行控制字符的 serverUrl 被拒 400 且绝不触发 opener
      for (const badUrl of [
        'javascript:alert(1)',
        'file:///C:/Windows/System32/calc.exe',
        'ftp://quota.example.com',
        'https://quota.example.com\r\ncalc.exe',
        'https://quota.example.com foo',
      ]) {
        inst.collector.config.serverUrl = badUrl;
        const badResp = await fetch(`${inst.url}/api/open-dashboard`, {
          method: 'POST',
          headers: { 'x-agy-quota-token': token },
          body: '{}',
        });
        assert.equal(badResp.status, 400, `期望非法地址被拒: ${JSON.stringify(badUrl)}`);
      }
      assert.deepEqual(openedUrls, ['https://quota.example.com/']);
    } finally {
      await inst.stop();
    }
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('POST /api/sync-official 与 syncOfficialQuota 开关保存（防串号、单次查询上报与令牌鉴权）', async () => {
  const remote = await startMockRemoteServer();
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-sync-official-test-'));
  const sampleUsage = JSON.stringify({
    status: 'SUCCESS',
    command: {
      name: 'usage',
      data: {
        groups: [
          {
            name: 'Gemini Models',
            buckets: [
              { id: 'gemini-weekly', remaining_fraction: 0.69, reset_time: '2026-12-30T10:00:00Z' },
              { id: 'gemini-5h', remaining_fraction: 0.85, reset_time: '2026-12-24T15:00:00Z' },
            ],
          },
          {
            name: 'Claude and GPT models',
            buckets: [
              { id: '3p-weekly', remaining_fraction: 0.48 },
            ],
          },
        ],
      },
    },
  });

  try {
    const cliRoot = path.join(tmpDir, 'antigravity-cli');
    const cliBrain = path.join(cliRoot, 'brain');
    const cliLogDir = path.join(cliRoot, 'log');
    fs.mkdirSync(cliBrain, { recursive: true });
    fs.mkdirSync(cliLogDir, { recursive: true });
    const cliLogPath = path.join(cliLogDir, 'cli-20261224_080000.log');
    fs.writeFileSync(
      cliLogPath,
      'I1224 08:00:00.000000 100 auth.go:1] applyAuthResult: email=alice@gmail.com\n',
      'utf8',
    );

    let runnerCalls = 0;
    const inst = await plugin.server(
      { directory: path.join(tmpDir, 'data') },
      {
        port: 0,
        disableBackground: true,
        defaultRoots: [{ kind: 'agy_cli', label: 'AGY CLI', path: cliBrain }],
        appStoragePath: path.join(tmpDir, 'missing-app-storage.json'),
        useUTCLogs: true,
        officialQuotaRunner: async () => {
          runnerCalls += 1;
          return sampleUsage;
        },
      },
    );

    try {
      const { token, html } = await fetchDashboardToken(inst.url);
      assert.ok(html.includes('id="input-sync-official-quota"'), 'dashboard.html 应包含官方余量开关');
      assert.ok(html.includes('自动低频上传官方余量'), 'dashboard.html 应使用「自动低频上传官方余量」开关文案');
      assert.ok(html.includes('id="btn-sync-official-config"'), 'dashboard.html 应包含配置区手动上传按钮');
      assert.ok(html.includes('立即上传官方余量'), 'dashboard.html 配置区应使用「立即上传官方余量」文案');
      assert.ok(html.includes('id="btn-sync-official-board"'), 'dashboard.html 应包含看板区手动上传按钮');
      assert.ok(html.includes('>上传官方余量</button>'), 'dashboard.html 看板区应使用「上传官方余量」文案');

      // 1. 无 token 拒 403
      const noTok = await fetch(`${inst.url}/api/sync-official`, { method: 'POST', body: '{}' });
      assert.equal(noTok.status, 403);
      assert.equal((await noTok.json()).code, 'invalid_token');

      // 2. 未配置拒 400
      const uncfg = await fetch(`${inst.url}/api/sync-official`, {
        method: 'POST',
        headers: { 'x-agy-quota-token': token },
        body: '{}',
      });
      assert.equal(uncfg.status, 400);
      assert.equal(runnerCalls, 0);

      // 3. 保存配置并默认关闭 syncOfficialQuota，确认 GET /api/status 回传 false 且不自动调 CLI
      const saveOff = await fetch(`${inst.url}/api/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'x-agy-quota-token': token },
        body: JSON.stringify({
          serverUrl: remote.url,
          carpoolCode: 'AGY-TEST-2026',
          email: 'alice@gmail.com',
          syncOfficialQuota: false,
        }),
      }).then((r) => r.json());
      assert.equal(saveOff.ok, true);
      assert.equal(saveOff.status.config.syncOfficialQuota, false);
      assert.equal(runnerCalls, 0);

      // 4. 手动点击 POST /api/sync-official -> 即使开关关闭也允许用户显式单次查询上报并返回中文摘要
      const manualRes = await fetch(`${inst.url}/api/sync-official`, {
        method: 'POST',
        headers: { Origin: 'null', 'x-agy-quota-token': token },
        body: '{}',
      });
      assert.equal(manualRes.status, 200);
      const manualBody = await manualRes.json();
      assert.equal(manualBody.ok, true);
      assert.equal(runnerCalls, 1);
      assert.match(manualBody.message, /已上传官方余量：Gemini 剩 69%/);
      assert.match(manualBody.message, /Claude\/GPT 剩 48%/);
      assert.equal(manualBody.officialQuotas.length, 3);
      const latestIngest = remote.ingests[remote.ingests.length - 1].body;
      assert.equal(Array.isArray(latestIngest.official_quotas), true);
      assert.equal(latestIngest.official_quotas.length, 3);

      // 5. 保存开启 syncOfficialQuota: true，持久化生效
      const saveOn = await fetch(`${inst.url}/api/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'x-agy-quota-token': token },
        body: JSON.stringify({
          serverUrl: remote.url,
          carpoolCode: '',
          email: 'alice@gmail.com',
          syncOfficialQuota: true,
        }),
      }).then((r) => r.json());
      assert.equal(saveOn.ok, true);
      assert.equal(saveOn.status.config.syncOfficialQuota, true);

      // 6. 本机 CLI 切换为他人邮箱 -> 防串号拒绝 400 且绝不拉起 runner
      const prevCalls = runnerCalls;
      fs.writeFileSync(
        cliLogPath,
        'I1224 09:00:00.000000 100 auth.go:1] applyAuthResult: email=other@gmail.com\n',
        'utf8',
      );
      const mismatchRes = await fetch(`${inst.url}/api/sync-official`, {
        method: 'POST',
        headers: { 'x-agy-quota-token': token },
        body: '{}',
      });
      assert.equal(mismatchRes.status, 400);
      assert.match((await mismatchRes.json()).error || '', /防串号/);
      assert.equal(runnerCalls, prevCalls);
    } finally {
      await inst.stop();
    }
  } finally {
    await remote.close();
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test('Magpie 成员卡片双比例口径：已校准优先显示实测均摊与参考对照，未校准回退参考均摊并按 75/95 分级', () => {
  const appSource = fs.readFileSync(
    path.resolve(path.dirname(new URL(import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')), '../page/app.js'),
    'utf8',
  );
  const sandbox = {
    URL,
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    Buffer,
    TextDecoder,
    globalThis: {},
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(appSource, sandbox);
  const helpers = sandbox.__agyQuotaMagpiePage;
  assert.ok(helpers && typeof helpers.resolveMemberQuota === 'function');
  assert.ok(typeof helpers.renderMemberCard === 'function');

  // 1. 已校准：实测均摊 $381.63，参考 $612.50，已用 44.32% (<75% -> ok)
  const calMember = {
    id: 1,
    name: 'Alice',
    email: 'alice@gmail.com',
    is_self: true,
    role: 'member',
    device_count: 1,
    share_pct: 25,
    cost_usd: 169.13,
    quota_cap_usd: 612.5,
    quota_usage_pct: 27.61,
    effective_cap_usd: 381.63,
    effective_cap_source: 'calibrated',
    effective_used_pct: 44.32,
    reference_cap_usd: 612.5,
    team_share_pct: 34.8,
    quota_status: 'ok',
    input_tokens: 100000,
    cache_read_tokens: 300000,
    output_tokens: 50000,
    cache_hit_rate: 75,
    event_count: 42,
    heartbeat_status: 'online',
    account_match_status: 'matched',
    models: [],
  };
  const qCal = helpers.resolveMemberQuota(calMember);
  assert.equal(qCal.isCalibrated, true);
  assert.equal(qCal.effectiveCapUsd, 381.63);
  assert.equal(qCal.referenceCapUsd, 612.5);
  assert.equal(qCal.effectiveUsedPct, 44.32);
  assert.equal(qCal.status, 'ok');

  const htmlCal = helpers.renderMemberCard(calMember, 'used');
  assert.ok(htmlCal.includes('实测均摊 ≈ $381.63'), '应主显实测均摊金额');
  assert.ok(htmlCal.includes('参考 $612.50'), '应附注静态参考金额');
  assert.ok(htmlCal.includes('个人实测额度进度'), '已用模式应标明个人实测额度进度');
  assert.ok(htmlCal.includes('44.3%'), '已用模式应显示 effective_used_pct');
  assert.ok(htmlCal.includes('34.8%'), '应显示占全队比例');
  assert.ok(htmlCal.includes('fill-ok'), '<75% 应使用绿色 fill-ok');
  assert.ok(htmlCal.includes('benchmark-line'), '占全队条应带均摊竖线');

  // 1.5 默认「剩余」模式：个人额度条满条往下掉（55.7%），占全队比例（34.8%）不受切换影响
  const htmlCalRem = helpers.renderMemberCard(calMember);
  assert.ok(htmlCalRem.includes('个人实测剩余额度'), '默认剩余模式应标明个人实测剩余额度');
  assert.ok(htmlCalRem.includes('剩 55.7%'), '剩余模式应显示 100 - 44.32 = 55.7%');
  assert.ok(htmlCalRem.includes('34.8%'), '占全队消耗比例不受剩余/已用切换影响');

  // 2. 警戒区间 (75~95% -> warn)、超额区间 (>=95% -> over) 及 >=100% 超额标注
  const htmlWarn = helpers.renderMemberCard({ ...calMember, effective_used_pct: 82.0, quota_status: 'warn' }, 'used');
  assert.ok(htmlWarn.includes('fill-warn'), '75~95% 应使用橙色 fill-warn');
  const htmlOver = helpers.renderMemberCard({ ...calMember, effective_used_pct: 96.5, quota_status: 'over' }, 'used');
  assert.ok(htmlOver.includes('fill-danger'), '>=95% 应使用红色 fill-danger');
  const htmlExceededRem = helpers.renderMemberCard({ ...calMember, cost_usd: 450, effective_used_pct: 117.9, quota_status: 'over' }, 'remaining');
  assert.ok(htmlExceededRem.includes('已超额 +17.9%'), '超额时剩余模式应明确标注超额百分比');
  assert.ok(htmlExceededRem.includes('width: 0%'), '超额时剩余模式进度条宽度应归零');

  // 3. 未校准：回退静态参考 $612.50
  const htmlRef = helpers.renderMemberCard({
    ...calMember,
    effective_cap_usd: 612.5,
    effective_cap_source: 'reference',
    effective_used_pct: 27.61,
  }, 'used');
  assert.ok(htmlRef.includes('参考均摊 $612.50'));
  assert.ok(htmlRef.includes('个人参考额度进度'));

  // 3.5 共享池展示模式（剩余/已用）计算与持久化（含受限沙盒 SecurityError 回退）
  const memMap = new Map();
  const fakeStorage = {
    getItem: (k) => (memMap.has(k) ? memMap.get(k) : null),
    setItem: (k, v) => { memMap.set(k, String(v)); },
  };
  assert.equal(helpers.loadDisplayMode(fakeStorage), 'remaining');
  assert.equal(helpers.saveDisplayMode('used', fakeStorage), 'used');
  assert.equal(helpers.loadDisplayMode(fakeStorage), 'used');
  const throwingStorage = {
    getItem: () => { throw new Error('SecurityError'); },
    setItem: () => { throw new Error('SecurityError'); },
  };
  assert.equal(helpers.loadDisplayMode(throwingStorage), 'remaining');
  assert.equal(helpers.saveDisplayMode('used', throwingStorage), 'used');

  const poolSample = {
    cost_usd: 442.37,
    cap_usd: 2400,
    usage_pct_of_cap: 18.43,
    official_available: true,
    official_remaining_pct: 79.6,
    official_used_pct: 20.4,
  };
  const pmRem = helpers.resolvePoolDisplayMetrics(poolSample, 'remaining', 'fill-gemini');
  assert.equal(pmRem.barWidthPct, 79.6);
  assert.equal(pmRem.fillCls, 'fill-gemini');
  assert.ok(pmRem.valueText.startsWith('剩余 79.6%'));

  const pmUsed = helpers.resolvePoolDisplayMetrics(poolSample, 'used', 'fill-gemini');
  assert.equal(pmUsed.barWidthPct, 20.4);
  assert.equal(pmUsed.fillCls, 'fill-gemini');
  assert.ok(pmUsed.valueText.startsWith('已用 20.4%'));

  const pmLowRem = helpers.resolvePoolDisplayMetrics({ ...poolSample, official_remaining_pct: 12.0, official_used_pct: 88.0 }, 'remaining', 'fill-gemini');
  assert.equal(pmLowRem.fillCls, 'fill-warn');
  const pmCritRem = helpers.resolvePoolDisplayMetrics({ ...poolSample, official_remaining_pct: 3.5, official_used_pct: 96.5 }, 'remaining', 'fill-gemini');
  assert.equal(pmCritRem.fillCls, 'fill-danger');

  // 验证 Magpie CSS 允许 .pool-meta-sub 柔和换行且不再使用截断省略号
  const stylePath = new URL('../page/style.css', import.meta.url);
  const styleCss = fs.readFileSync(stylePath, 'utf8');
  const poolMetaRule = styleCss.match(/\.pool-meta-sub\s*\{[^}]+\}/);
  assert.ok(poolMetaRule, 'style.css 必须包含 .pool-meta-sub 规则');
  assert.ok(!poolMetaRule[0].includes('text-overflow: ellipsis'), '.pool-meta-sub 不得使用省略号截断重置时间');
  assert.ok(poolMetaRule[0].includes('white-space: normal'), '.pool-meta-sub 应允许柔和换行完整显示重置时间');

  // 4. 池子元信息格式化：手动起算时间 + <5% 低样本防抖
  assert.ok(typeof helpers.formatPoolMetaSummary === 'function');
  const lowSampleMeta = helpers.formatPoolMetaSummary({
    cost_usd: 18.5,
    cap_usd: 2400,
    official_available: true,
    official_remaining_pct: 98.4,
    official_used_pct: 1.6,
    official_reset_at: '2026-12-30T10:51:49Z',
    quota_source: 'official_agy_usage',
    cycle_start_override: '2026-12-25T00:00:00Z',
    effective_cycle_start: '2026-12-25T00:00:00Z',
    cycle_start_is_override: true,
    implied_pool_low_sample: true,
  });
  assert.ok(lowSampleMeta.includes('已用不足 5%，暂按参考池'));
  assert.ok(lowSampleMeta.includes('起算'));
  assert.ok(!lowSampleMeta.includes('计算 $'));

  const calPoolMeta = helpers.formatPoolMetaSummary({
    cost_usd: 20,
    cap_usd: 50,
    official_available: true,
    official_remaining_pct: 66.7,
    official_used_pct: 33.3,
    implied_pool_usd: 60.06,
    quota_source: 'official_agy_usage',
    cycle_start_is_override: false,
    implied_pool_low_sample: false,
  });
  assert.ok(calPoolMeta.includes('计算 $60.06'));
  assert.ok(!calPoolMeta.includes('起算'));

  // 5. 成员卡风控规则胶囊与手动校准标注
  const htmlRules = helpers.renderMemberCard({
    ...calMember,
    tg_bound: true,
    manual_adjustment_usd: 12.5,
    rule_statuses: [
      { name: 'Claude 自然日限', spent_usd: 4.5, base_usd: 12.5, used_pct: 36.0, status: 'critical' },
    ],
  }, 'remaining');
  assert.ok(htmlRules.includes('TG'));
  assert.ok(htmlRules.includes('校准 +$12.50'));
  assert.ok(htmlRules.includes('Claude 自然日限 36.0%'));
  assert.ok(htmlRules.includes('badge-danger'));
});

test('Magpie 本地 HTTP 服务支持个人 Telegram 代理接口与 Deep Link 白名单校验', async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'agy-magpie-tg-'));
  const openedUrls = [];
  const remoteCalls = [];
  const collector = new Collector({
    configPath: path.join(dir, 'config.json'),
    statePath: path.join(dir, 'state.json'),
    defaultRoots: [],
    fetchImpl: async (url, init = {}) => {
      const u = new URL(url);
      remoteCalls.push({ method: init.method || 'GET', path: u.pathname, auth: init.headers?.Authorization || '' });
      if (u.pathname === '/api/member/telegram' && (init.method || 'GET') === 'GET') {
        return new Response(JSON.stringify({
          bot_enabled: true,
          bound: true,
          tg_user_id_mask: '12***89',
          prefs: { notify_alerts: true, notify_digest: false, notify_pool_low: true },
        }), { status: 200 });
      }
      if (u.pathname === '/api/member/telegram/bind-token') {
        return new Response(JSON.stringify({
          ok: true,
          bind_token: 'tgbind_abcdef123456',
          deep_link: 'https://t.me/agy_quota_bot?start=bind_tgbind_abcdef123456',
          manual_command: '/bind tgbind_abcdef123456',
        }), { status: 201 });
      }
      if (u.pathname === '/api/member/telegram/prefs') {
        return new Response(JSON.stringify({
          ok: true,
          bot_enabled: true,
          bound: true,
          tg_user_id_mask: '12***89',
          prefs: { notify_alerts: false, notify_digest: true, notify_pool_low: true },
        }), { status: 200 });
      }
      if (u.pathname === '/api/member/telegram' && init.method === 'DELETE') {
        return new Response(JSON.stringify({ ok: true, bound: false }), { status: 200 });
      }
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    },
  });
  collector.config.serverUrl = 'https://quota.example.com';
  collector.state.auth.deviceToken = 'agy_dev_magpie_tg_tok';

  const srv = await startHttpServer(collector, {
    port: 0,
    openExternalUrl: async (u) => { openedUrls.push(u); },
  });
  try {
    const hdr = { 'x-agy-quota-token': srv.authToken, 'Content-Type': 'application/json' };
    const rStatus = await fetch(`${srv.url}/api/telegram/status`, { headers: hdr });
    assert.equal(rStatus.status, 200);
    const stJson = await rStatus.json();
    assert.equal(stJson.bound, true);
    assert.equal(stJson.tg_user_id_mask, '12***89');

    const rTok = await fetch(`${srv.url}/api/telegram/bind-token`, { method: 'POST', headers: hdr, body: '{}' });
    assert.equal(rTok.status, 200);
    const tokJson = await rTok.json();
    assert.equal(tokJson.manual_command, '/bind tgbind_abcdef123456');

    const rPrefs = await fetch(`${srv.url}/api/telegram/prefs`, {
      method: 'PUT',
      headers: hdr,
      body: JSON.stringify({ notify_alerts: false, notify_digest: true, notify_pool_low: true }),
    });
    assert.equal(rPrefs.status, 200);

    const rOpenBad = await fetch(`${srv.url}/api/open-telegram-link`, {
      method: 'POST',
      headers: hdr,
      body: JSON.stringify({ url: 'https://evil.example.com/?start=bind_12345678' }),
    });
    assert.equal(rOpenBad.status, 400);

    const rOpenOk = await fetch(`${srv.url}/api/open-telegram-link`, {
      method: 'POST',
      headers: hdr,
      body: JSON.stringify({ url: 'https://t.me/agy_quota_bot?start=bind_tgbind_abcdef123456' }),
    });
    assert.equal(rOpenOk.status, 200);
    assert.deepEqual(openedUrls, ['https://t.me/agy_quota_bot?start=bind_tgbind_abcdef123456']);

    const rDel = await fetch(`${srv.url}/api/telegram/bind`, { method: 'DELETE', headers: hdr });
    assert.equal(rDel.status, 200);
    assert.ok(remoteCalls.every((c) => c.auth === 'Bearer agy_dev_magpie_tg_tok'));
  } finally {
    await srv.close();
    fs.rmSync(dir, { recursive: true, force: true });
  }
});
