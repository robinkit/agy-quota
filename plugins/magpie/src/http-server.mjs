/**
 * 插件本地微 HTTP 服务（仅监听 127.0.0.1）：
 * - 提供静态页面资源（page/index.html、style.css、app.js、icon.svg）
 * - 提供同源本地 API（/api/status、/api/config、/api/sync、/api/pause、/api/rescan、/api/disconnect）
 * - 代理转发远端全队看板（GET /api/dashboard -> 远端 {serverUrl}/api/dashboard），规避浏览器跨域 CORS
 * - 内置 EADDRINUSE 退避重试，优雅适配 Magpie options 变更时的热重启
 */

import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { PKG_VERSION } from './collector.mjs';

const PAGE_DIR = fileURLToPath(new URL('../page/', import.meta.url));
const MAX_BODY_BYTES = 128 * 1024;
const STANDALONE_BRIDGE_JS = '/* standalone mode: magpie host bridge not present */\n';

const STATIC_FILES = new Map([
  ['/', { file: 'index.html', type: 'text/html; charset=utf-8' }],
  ['/index.html', { file: 'index.html', type: 'text/html; charset=utf-8' }],
  ['/style.css', { file: 'style.css', type: 'text/css; charset=utf-8' }],
  ['/app.js', { file: 'app.js', type: 'application/javascript; charset=utf-8' }],
  ['/icon.svg', { file: 'icon.svg', type: 'image/svg+xml' }],
]);

const ALLOWED_LOCAL_HOSTS = new Set(['127.0.0.1', 'localhost', '::1', '[::1]', 'wails.localhost']);
const ALLOWED_APP_PROTOCOLS = new Set(['app:', 'magpie:', 'wails:']);

/**
 * 精准校验并解析允许跨域访问本机插件服务的 Origin：
 * - 允许 sandboxed iframe / file:// 产生的不透明来源 "null"（Magpie WebView2 宿主页面）
 * - 允许本机回环 http(s)://127.0.0.1:* / localhost:* / [::1]:* / wails.localhost:*
 * - 允许桌面宿主自定义协议 app://* / magpie://* / wails://*
 * - 严格拒绝任何公网或局域网非回环域名
 * @param {string | undefined} originHeader
 * @returns {string}
 */
export function resolveAllowedOrigin(originHeader) {
  const raw = String(originHeader ?? '').trim();
  if (!raw) return '';
  if (raw === 'null') return 'null';
  let parsed;
  try {
    parsed = new URL(raw);
  } catch {
    return '';
  }
  if (ALLOWED_APP_PROTOCOLS.has(parsed.protocol)) {
    return raw;
  }
  if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
    const host = parsed.hostname.toLowerCase();
    if (ALLOWED_LOCAL_HOSTS.has(host)) {
      return parsed.origin;
    }
  }
  return '';
}

function applyCorsHeaders(req, res) {
  const originHeader = req.headers?.origin;
  if (!originHeader) {
    return { hasOrigin: false, allowed: true };
  }
  const allowedOrigin = resolveAllowedOrigin(originHeader);
  res.setHeader('Vary', 'Origin');
  if (!allowedOrigin) {
    return { hasOrigin: true, allowed: false };
  }
  res.setHeader('Access-Control-Allow-Origin', allowedOrigin);
  res.setHeader('Access-Control-Allow-Methods', 'GET, POST, OPTIONS');
  res.setHeader('Access-Control-Allow-Headers', 'Content-Type, Accept');
  res.setHeader('Access-Control-Max-Age', '600');
  res.setHeader('Access-Control-Allow-Private-Network', 'true');
  return { hasOrigin: true, allowed: true };
}

function setCommonHeaders(res, isApi = false) {
  res.setHeader('X-Content-Type-Options', 'nosniff');
  res.setHeader('Referrer-Policy', 'no-referrer');
  // 注意：不可设置 X-Frame-Options: DENY，以便 Magpie 客户端内嵌 iframe 正常渲染页面
  if (isApi) {
    res.setHeader('Cache-Control', 'no-store, no-cache, must-revalidate');
    res.setHeader('Pragma', 'no-cache');
  } else {
    res.setHeader('Cache-Control', 'no-cache');
  }
}

function sendJson(res, status, payload) {
  setCommonHeaders(res, true);
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' });
  res.end(JSON.stringify(payload));
}

function sendError(res, status, message) {
  sendJson(res, status || 500, { error: String(message || '内部错误') });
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
 */
export function createRequestHandler(collector) {
  return async (req, res) => {
    const method = (req.method || 'GET').toUpperCase();
    const cors = applyCorsHeaders(req, res);

    // 统一处理本机 CORS 预检；非本机来源严格返回 403
    if (method === 'OPTIONS') {
      setCommonHeaders(res, true);
      if (!cors.allowed) {
        res.writeHead(403, { 'Content-Type': 'application/json; charset=utf-8' });
        res.end(JSON.stringify({ error: '禁止非本机来源跨域访问' }));
        return;
      }
      res.writeHead(204);
      res.end();
      return;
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
      // 健康检查
      if (method === 'GET' && pathname === '/api/health') {
        sendJson(res, 200, { ok: true, id: 'agy-quota', version: PKG_VERSION });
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

      // 独立浏览器直连 127.0.0.1:3498 时提供无害空桥接脚本，避免 _magpie/bridge.js 报 404
      if ((method === 'GET' || method === 'HEAD') && pathname === '/_magpie/bridge.js') {
        const data = Buffer.from(STANDALONE_BRIDGE_JS, 'utf8');
        setCommonHeaders(res, false);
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
        setCommonHeaders(res, false);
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
}

/**
 * 监听本地 127.0.0.1 端口，并在遇到 EADDRINUSE 时按退避策略重试（适配 Magpie 热重启窗口）。
 * @param {import('./collector.mjs').Collector} collector
 * @param {{ host?: string, port?: number, maxBindRetries?: number, retryBaseMs?: number }} [opts]
 */
export async function startHttpServer(collector, opts = {}) {
  const host = opts.host || '127.0.0.1';
  const requestedPort = opts.port !== undefined ? Number(opts.port) : 3498;
  const maxRetries = opts.maxBindRetries !== undefined ? opts.maxBindRetries : 10;
  const retryBaseMs = opts.retryBaseMs !== undefined ? opts.retryBaseMs : 150;

  const handler = createRequestHandler(collector);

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

      return { server, host, port: actualPort, url, close };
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
