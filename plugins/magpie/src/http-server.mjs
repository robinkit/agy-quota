/**
 * 插件本地微 HTTP 服务（仅监听 127.0.0.1）：
 * - GET / 与 GET /dashboard 返回同源看板页 dashboard.html，并注入本次启动随机令牌 <meta name="agy-quota-token">
 * - 提供静态页面资源（style.css、app.js、icon.svg、boot.js、index.html）
 * - 提供同源本地 API（/api/status、/api/config、/api/sync、/api/sync-official、/api/pause、/api/rescan、/api/disconnect、/api/dashboard、/api/open-dashboard）
 * - 强制 Host 白名单校验与 x-agy-quota-token 令牌鉴权，防范 DNS Rebinding 与跨站本地访问
 * - 不设置 X-Frame-Options: DENY，确保页面可在 Magpie 桌面端与网页端 iframe 内正常嵌入展示
 * - 内置 EADDRINUSE 退避重试，优雅适配 Magpie options 变更时的热重启
 */

import { spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { PKG_VERSION } from './collector.mjs';

const PAGE_DIR = fileURLToPath(new URL('../page/', import.meta.url));
const MAX_BODY_BYTES = 128 * 1024;
const TOKEN_PLACEHOLDER = '__AGY_QUOTA_TOKEN__';
const TOKEN_HEADER_NAME = 'x-agy-quota-token';
const STANDALONE_BRIDGE_JS = '/* standalone mode: magpie host bridge not present */\n';

const DASHBOARD_ROUTES = new Set(['/', '/dashboard', '/dashboard.html']);

const STATIC_FILES = new Map([
  ['/index.html', { file: 'index.html', type: 'text/html; charset=utf-8' }],
  ['/boot.js', { file: 'boot.js', type: 'application/javascript; charset=utf-8' }],
  ['/style.css', { file: 'style.css', type: 'text/css; charset=utf-8' }],
  ['/app.js', { file: 'app.js', type: 'application/javascript; charset=utf-8' }],
  ['/icon.svg', { file: 'icon.svg', type: 'image/svg+xml' }],
]);

const ALLOWED_LOOPBACK_HOSTNAMES = new Set(['127.0.0.1', 'localhost', '[::1]']);

/**
 * 严格校验 HTTP Host 头，仅允许本机回环地址与预期端口，防止 DNS Rebinding 攻击。
 * @param {string | undefined} hostHeader
 * @param {number | null | undefined} expectedPort
 * @returns {boolean}
 */
export function isAllowedHostHeader(hostHeader, expectedPort) {
  const raw = String(hostHeader ?? '').trim().toLowerCase();
  if (!raw || /\s/.test(raw)) return false;

  let hostname = '';
  let portStr = '';

  if (raw.startsWith('[')) {
    const closeIdx = raw.indexOf(']');
    if (closeIdx === -1) return false;
    hostname = raw.slice(0, closeIdx + 1);
    const rest = raw.slice(closeIdx + 1);
    if (rest) {
      if (!rest.startsWith(':')) return false;
      portStr = rest.slice(1);
    }
  } else {
    const colonIdx = raw.indexOf(':');
    if (colonIdx !== -1) {
      if (raw.indexOf(':', colonIdx + 1) !== -1) return false;
      hostname = raw.slice(0, colonIdx);
      portStr = raw.slice(colonIdx + 1);
    } else {
      hostname = raw;
    }
  }

  if (!ALLOWED_LOOPBACK_HOSTNAMES.has(hostname)) {
    return false;
  }

  if (portStr) {
    if (!/^\d{1,5}$/.test(portStr)) return false;
    const portNum = Number(portStr);
    if (portNum < 1 || portNum > 65535) return false;
    if (Number.isInteger(expectedPort) && expectedPort > 0) {
      return portNum === expectedPort;
    }
    return true;
  }

  // 未显式携带端口时，若已知监听端口则仅当为默认 80 端口才放行
  if (Number.isInteger(expectedPort) && expectedPort > 0) {
    return expectedPort === 80;
  }
  return true;
}

/**
 * 校验 HTTP Origin 头：
 * - 未携带 Origin 时仅在 required=false 放行（例如浏览器直接 GET 页面或本机探活）
 * - 允许 "null"（Magpie 桌面端 `<iframe sandbox="allow-scripts">` 无 allow-same-origin 时恒为不透明源 "null"）
 * - 允许本机回环同端口 Origin（http://127.0.0.1:<port>、http://localhost:<port>、http://[::1]:<port>）
 * - 严格拒绝其他任意外部域名或非预期端口
 * @param {string | undefined} origin
 * @param {number | null | undefined} expectedPort
 * @param {{ required?: boolean }} [opts]
 * @returns {boolean}
 */
export function originAllowed(origin, expectedPort, { required = false } = {}) {
  if (origin === undefined) return !required;
  const raw = String(origin).trim();
  if (!raw) return false;
  if (raw === 'null') return true;

  if (Number.isInteger(expectedPort) && expectedPort > 0) {
    if (
      raw === `http://127.0.0.1:${expectedPort}` ||
      raw === `http://localhost:${expectedPort}` ||
      raw === `http://[::1]:${expectedPort}`
    ) {
      return true;
    }
    if (
      expectedPort === 80 &&
      (raw === 'http://127.0.0.1' || raw === 'http://localhost' || raw === 'http://[::1]')
    ) {
      return true;
    }
    return false;
  }

  try {
    const parsed = new URL(raw);
    return parsed.protocol === 'http:' && ALLOWED_LOOPBACK_HOSTNAMES.has(parsed.hostname.toLowerCase());
  } catch {
    return false;
  }
}

function constantTimeTokenEquals(actual, expected) {
  const a = Buffer.from(String(actual || ''), 'utf8');
  const b = Buffer.from(String(expected || ''), 'utf8');
  if (a.length === 0 || a.length !== b.length) return false;
  return crypto.timingSafeEqual(a, b);
}

function setSecurityHeaders(res) {
  // 对齐 Magpie 官方 diagnostics 页响应头；严禁设置 X-Frame-Options: DENY，以便 Magpie iframe 正常展示
  res.setHeader('Cache-Control', 'no-store');
  res.setHeader('X-Content-Type-Options', 'nosniff');
  res.setHeader('Referrer-Policy', 'no-referrer');
  res.setHeader('Cross-Origin-Resource-Policy', 'cross-origin');
}

function sendJson(res, status, payload) {
  setSecurityHeaders(res);
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' });
  res.end(JSON.stringify(payload));
}

const CONTROL_OR_WHITESPACE_RE = /[\s\u0000-\u001f\u007f]/;
const TELEGRAM_DEEP_LINK_RE = /^https:\/\/t\.me\/[A-Za-z0-9_]{3,64}\?start=bind_[A-Za-z0-9_-]{8,64}$/;

/**
 * 严格校验 Telegram 个人绑定 Deep Link，防止开放重定向或恶意协议。
 * @param {unknown} rawUrl
 * @returns {{ ok: true, url: string } | { ok: false, error: string }}
 */
export function validateTelegramDeepLink(rawUrl) {
  if (typeof rawUrl !== 'string' || !rawUrl.trim()) {
    return { ok: false, error: '缺少 Telegram 绑定链接' };
  }
  const trimmed = rawUrl.trim();
  if (!TELEGRAM_DEEP_LINK_RE.test(trimmed)) {
    return { ok: false, error: '非法的 Telegram 绑定链接格式' };
  }
  return { ok: true, url: trimmed };
}

/**
 * 严格校验待通过系统默认浏览器打开的外部 HTTP(S) URL：
 * - 严禁换行、空白、控制字符
 * - 仅允许 http: 或 https: 协议且具备有效主机名
 * @param {unknown} rawUrl
 * @returns {{ ok: true, url: string } | { ok: false, error: string }}
 */
export function validateExternalHttpUrl(rawUrl) {
  if (typeof rawUrl !== 'string' || !rawUrl) {
    return { ok: false, error: '尚未配置拼车服务端地址，请先前往「连接配置」保存服务端域名' };
  }
  if (CONTROL_OR_WHITESPACE_RE.test(rawUrl)) {
    return { ok: false, error: '拼车服务端地址包含非法空白或控制字符，已拒绝打开' };
  }
  let parsed;
  try {
    parsed = new URL(rawUrl);
  } catch {
    return { ok: false, error: '拼车服务端地址格式无效，请检查「连接配置」' };
  }
  if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') {
    return { ok: false, error: '仅允许打开 http:// 或 https:// 协议的看板地址' };
  }
  if (!parsed.hostname || CONTROL_OR_WHITESPACE_RE.test(parsed.href)) {
    return { ok: false, error: '拼车服务端地址主机名无效，请检查「连接配置」' };
  }
  return { ok: true, url: parsed.href };
}

/**
 * 按当前运行平台构造无 shell 的系统默认浏览器拉起命令。
 * @param {string} safeUrl
 * @param {NodeJS.Platform | string} [platform]
 * @returns {{ command: string, args: string[] }}
 */
export function buildOpenBrowserCommand(safeUrl, platform = process.platform) {
  const checked = validateExternalHttpUrl(safeUrl);
  if (!checked.ok) {
    const err = new Error(checked.error);
    err.status = 400;
    throw err;
  }
  if (platform === 'win32') {
    return {
      command: 'rundll32.exe',
      args: ['url.dll,FileProtocolHandler', checked.url],
    };
  }
  if (platform === 'darwin') {
    return {
      command: 'open',
      args: [checked.url],
    };
  }
  return {
    command: 'xdg-open',
    args: [checked.url],
  };
}

/**
 * 使用无 shell、脱离父进程的方式调用系统默认浏览器打开指定安全 HTTP(S) URL。
 * @param {string} safeUrl
 * @param {NodeJS.Platform | string} [platform]
 * @returns {Promise<void>}
 */
export function openExternalUrlDefault(safeUrl, platform = process.platform) {
  const { command, args } = buildOpenBrowserCommand(safeUrl, platform);
  return new Promise((resolve, reject) => {
    let settled = false;
    const child = spawn(command, args, {
      shell: false,
      detached: true,
      stdio: 'ignore',
      windowsHide: true,
    });
    child.once('error', (err) => {
      if (settled) return;
      settled = true;
      reject(new Error(`调起系统默认浏览器失败：${err?.message || err}`));
    });
    child.once('spawn', () => {
      if (settled) return;
      settled = true;
      try {
        child.unref();
      } catch {
        // 忽略
      }
      resolve();
    });
  });
}

function sendError(res, status, message, extra = null) {
  const payload = { error: String(message || '内部错误') };
  if (extra && typeof extra === 'object') {
    Object.assign(payload, extra);
  }
  sendJson(res, status || 500, payload);
}

function readJsonBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let total = 0;
    req.on('data', (chunk) => {
      total += chunk.length;
      if (total > MAX_BODY_BYTES) {
        const err = new Error('请求体过大');
        err.status = 413;
        reject(err);
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on('end', () => {
      const raw = Buffer.concat(chunks).toString('utf8').trim();
      if (!raw) {
        resolve({});
        return;
      }
      try {
        const parsed = JSON.parse(raw);
        resolve(parsed && typeof parsed === 'object' ? parsed : {});
      } catch {
        const err = new Error('JSON 参数格式无效');
        err.status = 400;
        reject(err);
      }
    });
    req.on('error', (err) => reject(err));
  });
}

/**
 * 创建 HTTP 请求处理器（不依赖端口监听，便于复用）。
 * @param {import('./collector.mjs').Collector} collector
 * @param {{
 *   authToken?: string,
 *   getPort?: () => number | null,
 *   openExternalUrl?: (url: string) => Promise<void> | void,
 * }} [opts]
 */
export function createRequestHandler(collector, opts = {}) {
  const authToken = opts.authToken || crypto.randomBytes(24).toString('hex');
  const getPort = typeof opts.getPort === 'function' ? opts.getPort : () => null;
  const openExternalUrl =
    typeof opts.openExternalUrl === 'function' ? opts.openExternalUrl : openExternalUrlDefault;

  const handler = async (req, res) => {
    const method = (req.method || 'GET').toUpperCase();
    const expectedPort = getPort();

    // 1. 强制 Host 白名单校验（防 DNS Rebinding）
    if (!isAllowedHostHeader(req.headers?.host, expectedPort)) {
      sendError(res, 403, '禁止非本机 Host 访问本地插件服务');
      return;
    }

    const rawOrigin = req.headers?.origin;
    const normalizedOrigin = rawOrigin !== undefined ? String(rawOrigin).trim() : undefined;

    // 2. 处理 CORS 预检（兼容 Magpie `<iframe sandbox="allow-scripts">` 的 Origin: null，同时严格拒绝外部域名）
    if (method === 'OPTIONS') {
      if (!originAllowed(normalizedOrigin, expectedPort, { required: true })) {
        sendError(res, 403, '禁止跨站预检访问本地插件服务');
        return;
      }
      setSecurityHeaders(res);
      res.setHeader('Access-Control-Allow-Origin', normalizedOrigin);
      res.setHeader('Access-Control-Allow-Methods', 'GET, POST, PUT, DELETE, OPTIONS');
      res.setHeader('Access-Control-Allow-Headers', `Content-Type, Accept, ${TOKEN_HEADER_NAME}`);
      res.setHeader('Access-Control-Allow-Private-Network', 'true');
      res.setHeader('Access-Control-Max-Age', '600');
      res.setHeader('Vary', 'Origin');
      res.writeHead(204);
      res.end();
      return;
    }

    // 3. 校验非预检请求的 Origin（外部跨站直接 403；允许的本机/沙盒 null Origin 回显 ACAO + Vary）
    if (normalizedOrigin !== undefined) {
      if (!originAllowed(normalizedOrigin, expectedPort, { required: true })) {
        sendError(res, 403, '禁止跨站 Origin 访问本地插件服务');
        return;
      }
      res.setHeader('Access-Control-Allow-Origin', normalizedOrigin);
      res.setHeader('Vary', 'Origin');
    }

    let parsedUrl;
    try {
      parsedUrl = new URL(req.url || '/', 'http://127.0.0.1');
    } catch {
      sendError(res, 400, '请求路径无效');
      return;
    }

    const pathname = parsedUrl.pathname;

    try {
      // 健康探活（无需令牌，供 Magpie 或探活检查本地服务就绪）
      if (method === 'GET' && pathname === '/api/health') {
        sendJson(res, 200, { ok: true, id: 'agy-quota', version: PKG_VERSION });
        return;
      }

      // 所有其他 /api/* 路由强制随机启动令牌鉴权
      if (pathname.startsWith('/api/')) {
        const providedToken = req.headers?.[TOKEN_HEADER_NAME];
        if (!constantTimeTokenEquals(providedToken, authToken)) {
          sendError(res, 403, '无效或缺失本地访问令牌，请刷新页面重试', { code: 'invalid_token' });
          return;
        }

        // 获取采集器状态、脱敏配置与本机扫描汇总
        if (method === 'GET' && pathname === '/api/status') {
          const w = parsedUrl.searchParams.get('window') || '7d';
          const p = parsedUrl.searchParams.get('pool') || 'all';
          sendJson(res, 200, collector.getStatus(w, p));
          return;
        }

        // 保存 3 参数配置并立即自动上车 + 扫描同步
        if (method === 'POST' && pathname === '/api/config') {
          const body = await readJsonBody(req);
          const result = await collector.updateConfig(body);
          sendJson(res, 200, result);
          return;
        }

        // 暂停 / 恢复上报
        if (method === 'POST' && pathname === '/api/pause') {
          const body = await readJsonBody(req);
          const result = await collector.togglePause(Boolean(body.paused));
          sendJson(res, 200, result);
          return;
        }

        // 立即扫描并同步
        if (method === 'POST' && pathname === '/api/sync') {
          const result = await collector.syncOnce();
          sendJson(res, 200, result);
          return;
        }

        // 手动触发单次只读 `agy usage --json` 官方余量查询并上报
        if (method === 'POST' && pathname === '/api/sync-official') {
          const result = await collector.syncOfficialQuotaOnce();
          sendJson(res, 200, result);
          return;
        }

        // 全量重扫本机日志并重新归属账号
        if (method === 'POST' && pathname === '/api/rescan') {
          const result = await collector.rescanAll();
          sendJson(res, 200, result);
          return;
        }

        // 退出当前车队 / 清除设备 Token
        if (method === 'POST' && pathname === '/api/disconnect') {
          const result = await collector.disconnect();
          sendJson(res, 200, result);
          return;
        }

        // 代理拉取远端全队看板（规避浏览器跨域 CORS）
        if (method === 'GET' && pathname === '/api/dashboard') {
          const w = parsedUrl.searchParams.get('window') || '7d';
          const p = parsedUrl.searchParams.get('pool') || 'all';
          const result = await collector.fetchDashboard(w, p);
          sendJson(res, 200, result);
          return;
        }

        // 在系统默认浏览器中打开已配置的完整网页看板（严禁接受外部传入 URL，防开放重定向与命令注入）
        if (method === 'POST' && pathname === '/api/open-dashboard') {
          const rawServerUrl = collector?.config?.serverUrl;
          if (typeof rawServerUrl !== 'string' || !rawServerUrl.trim()) {
            sendError(res, 400, '尚未配置拼车服务端地址，请先前往「连接配置」保存服务端域名');
            return;
          }
          const checked = validateExternalHttpUrl(rawServerUrl);
          if (!checked.ok) {
            sendError(res, 400, checked.error);
            return;
          }
          await openExternalUrl(checked.url);
          sendJson(res, 200, { ok: true, url: checked.url });
          return;
        }

        // 成员个人 Telegram 绑定与推送偏好（代理至服务端 Bearer 接口）
        if (method === 'GET' && pathname === '/api/telegram/status') {
          const result = await collector.getMemberTelegram();
          sendJson(res, 200, result);
          return;
        }

        if (method === 'POST' && pathname === '/api/telegram/bind-token') {
          const result = await collector.createMemberTelegramBindToken();
          sendJson(res, 200, result);
          return;
        }

        if (method === 'PUT' && pathname === '/api/telegram/prefs') {
          const body = await readJsonBody(req);
          const result = await collector.updateMemberTelegramPrefs(body);
          sendJson(res, 200, result);
          return;
        }

        if (method === 'DELETE' && pathname === '/api/telegram/bind') {
          const result = await collector.unbindMemberTelegram();
          sendJson(res, 200, result);
          return;
        }

        if (method === 'POST' && pathname === '/api/open-telegram-link') {
          const body = await readJsonBody(req);
          const checked = validateTelegramDeepLink(body?.url);
          if (!checked.ok) {
            sendError(res, 400, checked.error);
            return;
          }
          await openExternalUrl(checked.url);
          sendJson(res, 200, { ok: true, url: checked.url });
          return;
        }

        sendError(res, 404, '接口不存在');
        return;
      }

      // 同源真实看板页（注入本次启动随机令牌）
      if ((method === 'GET' || method === 'HEAD') && DASHBOARD_ROUTES.has(pathname)) {
        const absPath = path.join(PAGE_DIR, 'dashboard.html');
        const htmlTemplate = await fs.promises.readFile(absPath, 'utf8');
        const rendered = htmlTemplate.replace(TOKEN_PLACEHOLDER, authToken);
        const data = Buffer.from(rendered, 'utf8');
        setSecurityHeaders(res);
        res.writeHead(200, {
          'Content-Type': 'text/html; charset=utf-8',
          'Content-Length': data.length,
        });
        if (method === 'HEAD') {
          res.end();
        } else {
          res.end(data);
        }
        return;
      }

      // 独立打开桥接页时提供无害空脚本，避免 _magpie/bridge.js 报 404
      if ((method === 'GET' || method === 'HEAD') && pathname === '/_magpie/bridge.js') {
        const data = Buffer.from(STANDALONE_BRIDGE_JS, 'utf8');
        setSecurityHeaders(res);
        res.writeHead(200, {
          'Content-Type': 'application/javascript; charset=utf-8',
          'Content-Length': data.length,
        });
        if (method === 'HEAD') {
          res.end();
        } else {
          res.end(data);
        }
        return;
      }

      // 静态页面资源（异步读取，不阻塞事件循环）
      if ((method === 'GET' || method === 'HEAD') && STATIC_FILES.has(pathname)) {
        const entry = STATIC_FILES.get(pathname);
        const absPath = path.join(PAGE_DIR, entry.file);
        const data = await fs.promises.readFile(absPath);
        setSecurityHeaders(res);
        res.writeHead(200, {
          'Content-Type': entry.type,
          'Content-Length': data.length,
        });
        if (method === 'HEAD') {
          res.end();
        } else {
          res.end(data);
        }
        return;
      }

      if (method === 'GET' && pathname === '/favicon.ico') {
        setSecurityHeaders(res);
        res.writeHead(204);
        res.end();
        return;
      }

      sendError(res, 404, '接口或资源不存在');
    } catch (err) {
      const status = Number.isInteger(err?.status) && err.status >= 400 && err.status < 600 ? err.status : 500;
      sendError(res, status, err?.message || '处理请求失败');
    }
  };

  handler.authToken = authToken;
  return handler;
}

/**
 * 监听本地 127.0.0.1 端口，并在遇到 EADDRINUSE 时按退避策略重试（适配 Magpie 热重启窗口）。
 * @param {import('./collector.mjs').Collector} collector
 * @param {{
 *   host?: string,
 *   port?: number,
 *   maxBindRetries?: number,
 *   retryBaseMs?: number,
 *   authToken?: string,
 *   openExternalUrl?: (url: string) => Promise<void> | void,
 * }} [opts]
 */
export async function startHttpServer(collector, opts = {}) {
  const host = opts.host || '127.0.0.1';
  const requestedPort = opts.port !== undefined ? Number(opts.port) : 3498;
  const maxRetries = opts.maxBindRetries !== undefined ? opts.maxBindRetries : 10;
  const retryBaseMs = opts.retryBaseMs !== undefined ? opts.retryBaseMs : 150;
  const authToken = opts.authToken || crypto.randomBytes(24).toString('hex');

  let boundPort = requestedPort > 0 ? requestedPort : null;
  const handler = createRequestHandler(collector, {
    authToken,
    getPort: () => boundPort,
    openExternalUrl: opts.openExternalUrl,
  });

  let lastErr = null;
  for (let attempt = 0; attempt <= maxRetries; attempt++) {
    const server = http.createServer(handler);
    try {
      await new Promise((resolve, reject) => {
        const onError = (err) => {
          server.removeListener('listening', onListening);
          reject(err);
        };
        const onListening = () => {
          server.removeListener('error', onError);
          resolve();
        };
        server.once('error', onError);
        server.once('listening', onListening);
        server.listen(requestedPort, host);
      });

      const addr = server.address();
      const actualPort = typeof addr === 'object' && addr ? addr.port : requestedPort;
      boundPort = actualPort;
      const url = `http://${host}:${actualPort}`;

      const close = () =>
        new Promise((resolve) => {
          try {
            server.closeAllConnections?.();
          } catch {
            // 忽略
          }
          server.close(() => resolve());
        });

      return { server, host, port: actualPort, url, authToken, close };
    } catch (err) {
      lastErr = err;
      try {
        server.close();
      } catch {
        // 忽略
      }
      if (err?.code === 'EADDRINUSE' && attempt < maxRetries) {
        const delayMs = Math.min(1000, retryBaseMs * (attempt + 1));
        await new Promise((r) => setTimeout(r, delayMs));
        continue;
      }
      throw err;
    }
  }

  throw lastErr || new Error(`无法监听端口 ${requestedPort}`);
}
