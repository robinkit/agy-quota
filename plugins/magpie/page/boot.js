/**
 * Magpie 轻量桥接页引导脚本。
 * 说明：Magpie 加载静态插件页时会施加 CSP connect-src 'none'，因此本页严禁发起任何网络请求，
 * 仅通过 window.magpie 桥接读取主题/语言/设计令牌与服务端口，并跳转至同源本地看板页。
 */
(function () {
  'use strict';

  const DEFAULT_SERVICE_PORT = 3498;
  const BRIDGE_READY_TIMEOUT_MS = 2000;
  const BRIDGE_OPTIONS_TIMEOUT_MS = 1500;
  const MAX_TOKENS_PARAM_LEN = 2400;
  const PRIORITY_TOKEN_KEYS = [
    'bg',
    'background',
    'bgSecondary',
    'surface',
    'surfaceSubtle',
    'card',
    'panel',
    'border',
    'borderStrong',
    'text',
    'foreground',
    'textPrimary',
    'textSecondary',
    'textMuted',
    'muted',
    'accent',
    'primary',
    'primaryHover',
    'danger',
    'warning',
    'success',
  ];

  function withTimeout(promise, ms, fallbackValue) {
    if (!promise || typeof promise.then !== 'function') {
      return Promise.resolve(promise ?? fallbackValue);
    }
    let timer;
    return Promise.race([
      Promise.resolve(promise).catch(() => fallbackValue),
      new Promise((resolve) => {
        timer = setTimeout(() => resolve(fallbackValue), ms);
      }),
    ]).finally(() => clearTimeout(timer));
  }

  function parsePort(raw) {
    if (raw === undefined || raw === null || raw === '') return null;
    const n = Number(raw);
    if (!Number.isInteger(n) || n < 1 || n > 65535) return null;
    return n;
  }

  function utf8ToBase64Url(str) {
    if (typeof TextEncoder === 'function' && typeof btoa === 'function') {
      const bytes = new TextEncoder().encode(str);
      let binary = '';
      for (let i = 0; i < bytes.length; i++) {
        binary += String.fromCharCode(bytes[i]);
      }
      return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
    }
    if (typeof Buffer !== 'undefined') {
      return Buffer.from(str, 'utf8').toString('base64url');
    }
    return '';
  }

  function sanitizeTokensObject(raw) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
    const clean = {};
    for (const [k, v] of Object.entries(raw)) {
      const key = String(k || '').trim();
      const val = typeof v === 'string' ? v.trim() : '';
      if (!key || !val) continue;
      if (!/^[a-zA-Z0-9_-]{1,64}$/.test(key)) continue;
      if (val.length > 128 || /[;{}<>]|url\(|expression\(/i.test(val)) continue;
      clean[key] = val;
    }
    return Object.keys(clean).length > 0 ? clean : null;
  }

  function encodeTokensParam(rawTokens) {
    const clean = sanitizeTokensObject(rawTokens);
    if (!clean) return '';

    const fullEncoded = utf8ToBase64Url(JSON.stringify(clean));
    if (fullEncoded.length <= MAX_TOKENS_PARAM_LEN) {
      return fullEncoded;
    }

    // 超长时优先保留核心视觉语义令牌，避免超出 URL 长度限制
    const subset = {};
    for (const key of PRIORITY_TOKEN_KEYS) {
      if (clean[key]) subset[key] = clean[key];
      const dashed = `--${key}`;
      if (clean[dashed]) subset[dashed] = clean[dashed];
      const magpieDashed = `--magpie-${key}`;
      if (clean[magpieDashed]) subset[magpieDashed] = clean[magpieDashed];
    }
    if (Object.keys(subset).length === 0) return '';
    const subEncoded = utf8ToBase64Url(JSON.stringify(subset));
    return subEncoded.length <= MAX_TOKENS_PARAM_LEN ? subEncoded : '';
  }

  function buildBridgeQuery({ theme, lang, tokens }) {
    const params = new URLSearchParams();
    if (theme === 'dark' || theme === 'light') {
      params.set('theme', theme);
    }
    const cleanLang = typeof lang === 'string' ? lang.trim().slice(0, 32) : '';
    if (cleanLang) {
      params.set('lang', cleanLang);
    }
    const encodedTokens = encodeTokensParam(tokens);
    if (encodedTokens) {
      params.set('tokens', encodedTokens);
    }
    return params.toString();
  }

  function isLoopbackHost(hostname) {
    const host = String(hostname || '').trim().toLowerCase();
    return (
      host === '' ||
      host === '127.0.0.1' ||
      host === 'localhost' ||
      host === '::1' ||
      host === '[::1]' ||
      host === 'wails.localhost' ||
      host.endsWith('.localhost')
    );
  }

  function isLocalOrLoopbackLocation(loc) {
    const protocol = String(loc?.protocol || '').toLowerCase();
    const hostname = String(loc?.hostname || '').toLowerCase();
    if (protocol === 'file:' || protocol === 'app:' || protocol === 'magpie:' || protocol === 'wails:') {
      return true;
    }
    return isLoopbackHost(hostname);
  }

  /**
   * 规范化 Magpie 注入的 service URL，并确保目录路径以 `/` 结尾以便相对路径资源正确解析。
   */
  function normalizeServiceUrl(rawService, loc) {
    const raw = String(rawService || '').trim();
    if (!raw) return '';
    if (/^javascript:/i.test(raw) || /^data:/i.test(raw)) return '';

    const hasRelativeBase = raw.startsWith('/');
    let baseHref = 'http://127.0.0.1/';
    if (loc && typeof loc.href === 'string' && /^https?:/i.test(loc.href)) {
      baseHref = loc.href;
    } else if (loc && typeof loc.origin === 'string' && /^https?:/i.test(loc.origin)) {
      baseHref = `${loc.origin}/`;
    }

    let parsed;
    try {
      parsed = hasRelativeBase ? new URL(raw, baseHref) : new URL(raw);
    } catch {
      return '';
    }
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return '';
    }
    if (!parsed.pathname.endsWith('/') && !/\.[a-z0-9]{1,8}$/i.test(parsed.pathname)) {
      parsed.pathname += '/';
    }

    if (hasRelativeBase && (!loc?.origin || loc.origin === 'null')) {
      return `${parsed.pathname}${parsed.search}`;
    }
    return parsed.toString();
  }

  function appendQuerySuffix(baseUrl, suffix) {
    if (!suffix) return baseUrl;
    const sep = baseUrl.includes('?') ? '&' : '?';
    return `${baseUrl}${sep}${suffix}`;
  }

  /**
   * 计算桥接目标：返回 { mode: 'redirect', targetUrl, port, theme } 或 { mode: 'ssh_hint', targetUrl, port, hostname, theme }。
   */
  async function resolveBootTarget(env = {}) {
    const loc = env.locationObj || (typeof window !== 'undefined' ? window.location : {});
    const magpieObj = env.magpieObj !== undefined ? env.magpieObj : typeof window !== 'undefined' ? window.magpie : null;
    const prefersDark =
      typeof env.prefersDark === 'boolean'
        ? env.prefersDark
        : Boolean(typeof window !== 'undefined' && window.matchMedia?.('(prefers-color-scheme: dark)').matches);

    const ready = magpieObj?.ready ? await withTimeout(magpieObj.ready, BRIDGE_READY_TIMEOUT_MS, null) : null;

    const darkFlag =
      typeof ready?.dark === 'boolean'
        ? ready.dark
        : typeof magpieObj?.dark === 'boolean'
          ? magpieObj.dark
          : prefersDark;
    const theme = darkFlag ? 'dark' : 'light';
    const lang = ready?.lang || magpieObj?.lang || '';
    const tokens = ready?.tokens || magpieObj?.tokens || null;

    const suffix = buildBridgeQuery({ theme, lang, tokens });

    // 1. 优先使用 Magpie 宿主为 page.service 注入的代理/服务地址
    const rawService = typeof magpieObj?.service === 'string' ? magpieObj.service.trim() : '';
    const normalizedService = normalizeServiceUrl(rawService, loc);
    if (normalizedService) {
      return {
        mode: 'redirect',
        targetUrl: appendQuerySuffix(normalizedService, suffix),
        port: DEFAULT_SERVICE_PORT,
        theme,
      };
    }

    // 2. 读取端口配置（Magpie options.port > URL ?port= > 默认 3498）
    const currentParams = new URLSearchParams(typeof loc?.search === 'string' ? loc.search : '');
    let port = parsePort(currentParams.get('port')) || DEFAULT_SERVICE_PORT;
    if (magpieObj?.options && typeof magpieObj.options.get === 'function') {
      const opts = await withTimeout(magpieObj.options.get(), BRIDGE_OPTIONS_TIMEOUT_MS, null);
      const optPort = parsePort(opts?.port);
      if (optPort) {
        port = optPort;
      }
    }

    const loopbackUrl = appendQuerySuffix(`http://127.0.0.1:${port}/`, suffix);

    // 3. 本地 / 回环 / file: 宿主直接 location.replace 跳转至同源本地服务
    if (isLocalOrLoopbackLocation(loc)) {
      return {
        mode: 'redirect',
        targetUrl: loopbackUrl,
        port,
        theme,
      };
    }

    // 4. 非回环远程访问且宿主未注入 service 代理时，提示 SSH 端口转发
    return {
      mode: 'ssh_hint',
      targetUrl: loopbackUrl,
      port,
      hostname: String(loc?.hostname || 'remote-host'),
      theme,
    };
  }

  async function boot() {
    const result = await resolveBootTarget();

    if (typeof document !== 'undefined' && document.documentElement) {
      document.documentElement.dataset.theme = result.theme;
      document.documentElement.style.colorScheme = result.theme;
    }

    if (result.mode === 'redirect') {
      window.location.replace(result.targetUrl);
      return;
    }

    const statusEl = document.getElementById('boot-status');
    const hintBox = document.getElementById('boot-remote-hint');
    const descEl = document.getElementById('boot-remote-desc');
    const cmdEl = document.getElementById('boot-ssh-cmd');
    const linkEl = document.getElementById('boot-direct-link');

    if (statusEl) {
      statusEl.textContent = `本地服务仅监听 127.0.0.1:${result.port}，当前正在远程主机（${result.hostname}）访问。`;
    }
    if (descEl) {
      descEl.textContent = '请在本机终端执行以下 SSH 端口转发命令，然后刷新此页面或点击下方按钮打开：';
    }
    if (cmdEl) {
      cmdEl.textContent = `ssh -L ${result.port}:127.0.0.1:${result.port} ${result.hostname}`;
    }
    if (linkEl) {
      linkEl.setAttribute('href', result.targetUrl);
    }
    if (hintBox) {
      hintBox.classList.remove('hidden');
    }
  }

  if (typeof globalThis !== 'undefined') {
    globalThis.__agyQuotaMagpieBoot = {
      DEFAULT_SERVICE_PORT,
      parsePort,
      encodeTokensParam,
      buildBridgeQuery,
      isLoopbackHost,
      isLocalOrLoopbackLocation,
      normalizeServiceUrl,
      resolveBootTarget,
    };
  }

  if (typeof document !== 'undefined' && typeof window !== 'undefined' && document.getElementById) {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', () => {
        boot().catch(() => {});
      }, { once: true });
    } else {
      boot().catch(() => {});
    }
  }
})();
