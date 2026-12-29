(function () {
  'use strict';

  const STATUS_TIMEOUT_MS = 8000;
  const ACTION_TIMEOUT_MS = 15000;
  const OFFICIAL_SYNC_TIMEOUT_MS = 70000;
  const TOKEN_HEADER_NAME = 'x-agy-quota-token';
  const TOKEN_META_NAME = 'agy-quota-token';
  const TOKEN_RELOAD_PARAM = '_r';
  const TOKEN_RELOAD_COOLDOWN_MS = 10000;
  const TAB_DASHBOARD = 'dashboard';
  const TAB_CONFIG = 'config';
  const DISPLAY_MODE_STORAGE_KEY = 'agy_quota_magpie_display_mode';
  const DISPLAY_MODE_REMAINING = 'remaining';
  const DISPLAY_MODE_USED = 'used';

  const TOKEN_CSS_VAR_MAP = {
    bg: '--bg',
    background: '--bg',
    bgSecondary: '--surface-subtle',
    surface: '--surface',
    surfaceSubtle: '--surface-subtle',
    card: '--surface',
    panel: '--surface',
    border: '--border',
    borderStrong: '--border-strong',
    text: '--text',
    foreground: '--text',
    textPrimary: '--text',
    textSecondary: '--text-secondary',
    textMuted: '--text-muted',
    muted: '--text-muted',
    accent: '--primary',
    primary: '--primary',
    primaryHover: '--primary-hover',
    danger: '--danger',
    warning: '--warn',
    success: '--ok',
  };

  const state = {
    activeTab: TAB_DASHBOARD,
    hasInitializedTab: false,
    userSwitchedTab: false,
    configured: false,
    serverUrl: '',
    window: '7d',
    pool: 'all',
    displayMode: DISPLAY_MODE_REMAINING,
    lastDashboardResp: null,
    paused: false,
    formHydrated: false,
    hasCarpoolCode: false,
    refreshTimer: null,
    savingConfig: false,
    syncingOfficial: false,
    openingDashboard: false,
    reloadingForToken: false,
    lastStatusOk: false,
  };

  function sleep(ms) {
    return new Promise((resolve) => setTimeout(resolve, ms));
  }

  /**
   * 计算首次打开页面时的默认激活 Tab：已配置默认进入配额看板，未配置默认进入连接配置。
   */
  function resolveInitialTab(configured) {
    return configured ? TAB_DASHBOARD : TAB_CONFIG;
  }

  function normalizeTab(tab) {
    return tab === TAB_CONFIG ? TAB_CONFIG : TAB_DASHBOARD;
  }

  function normalizeDisplayMode(raw) {
    return raw === DISPLAY_MODE_USED ? DISPLAY_MODE_USED : DISPLAY_MODE_REMAINING;
  }

  function getSafeLocalStorage() {
    try {
      if (typeof window !== 'undefined' && window.localStorage) {
        return window.localStorage;
      }
    } catch {
      // 严格沙盒 iframe（null origin）访问 localStorage 会抛出 SecurityError，自动降级内存态
    }
    return null;
  }

  function loadDisplayMode(storage = getSafeLocalStorage()) {
    try {
      return normalizeDisplayMode(storage?.getItem?.(DISPLAY_MODE_STORAGE_KEY));
    } catch {
      return DISPLAY_MODE_REMAINING;
    }
  }

  function saveDisplayMode(mode, storage = getSafeLocalStorage()) {
    const norm = normalizeDisplayMode(mode);
    try {
      storage?.setItem?.(DISPLAY_MODE_STORAGE_KEY, norm);
    } catch {
      // 忽略受限沙盒存储异常，保留内存态
    }
    return norm;
  }

  function syncDisplayModeButtons(mode = state.displayMode) {
    const norm = normalizeDisplayMode(mode);
    if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function') return;
    document.querySelectorAll('#display-mode-toggle button[data-display-mode]').forEach((btn) => {
      const active = btn.dataset.displayMode === norm;
      btn.classList.toggle('active', active);
      btn.setAttribute('aria-selected', active ? 'true' : 'false');
    });
  }

  function base64UrlToUtf8(encoded) {
    const raw = String(encoded || '').trim();
    if (!raw || raw.length > 4096) return '';
    const std = raw.replace(/-/g, '+').replace(/_/g, '/');
    const padded = std + '='.repeat((4 - (std.length % 4)) % 4);
    try {
      if (typeof atob === 'function' && typeof TextDecoder === 'function') {
        const binary = atob(padded);
        const bytes = new Uint8Array(binary.length);
        for (let i = 0; i < binary.length; i++) {
          bytes[i] = binary.charCodeAt(i);
        }
        return new TextDecoder('utf-8', { fatal: false }).decode(bytes);
      }
      if (typeof Buffer !== 'undefined') {
        return Buffer.from(padded, 'base64').toString('utf8');
      }
    } catch {
      return '';
    }
    return '';
  }

  function isSafeCssValue(val) {
    if (typeof val !== 'string') return false;
    const trimmed = val.trim();
    if (!trimmed || trimmed.length > 128) return false;
    return !/[;{}<>]|url\(|expression\(/i.test(trimmed);
  }

  /**
   * 解析桥接页透传的 ?theme=dark|light&lang=...&tokens=<base64json> 参数。
   */
  function parseHostThemeParams(searchStr) {
    const params = new URLSearchParams(typeof searchStr === 'string' ? searchStr : '');
    const rawTheme = String(params.get('theme') || '').trim().toLowerCase();
    const theme = rawTheme === 'dark' || rawTheme === 'light' ? rawTheme : '';
    const lang = String(params.get('lang') || '').trim().slice(0, 32);

    const tokens = {};
    const rawTokens = params.get('tokens');
    if (rawTokens) {
      const jsonText = base64UrlToUtf8(rawTokens);
      if (jsonText) {
        try {
          const parsed = JSON.parse(jsonText);
          if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
            for (const [k, v] of Object.entries(parsed)) {
              const key = String(k || '').trim();
              if (!/^[a-zA-Z0-9_-]{1,64}$/.test(key)) continue;
              if (!isSafeCssValue(v)) continue;
              tokens[key] = v.trim();
            }
          }
        } catch {
          // 忽略格式损坏的 tokens
        }
      }
    }

    return { theme, lang, tokens };
  }

  function applyHostTheme(searchStr, doc = typeof document !== 'undefined' ? document : null) {
    const parsed = parseHostThemeParams(searchStr);
    if (!doc || !doc.documentElement) return parsed;

    const root = doc.documentElement;
    if (parsed.theme) {
      root.dataset.theme = parsed.theme;
      if (root.style) {
        root.style.colorScheme = parsed.theme;
      }
    }
    if (parsed.lang) {
      root.lang = parsed.lang;
    }

    if (root.style && typeof root.style.setProperty === 'function') {
      for (const [key, val] of Object.entries(parsed.tokens)) {
        if (key.startsWith('--')) {
          root.style.setProperty(key, val);
          const stripped = key.replace(/^--(?:magpie-)?/, '');
          const mapped = TOKEN_CSS_VAR_MAP[stripped];
          if (mapped) {
            root.style.setProperty(mapped, val);
          }
        } else {
          root.style.setProperty(`--magpie-${key}`, val);
          const mapped = TOKEN_CSS_VAR_MAP[key];
          if (mapped) {
            root.style.setProperty(mapped, val);
          }
        }
      }
    }

    return parsed;
  }

  function readAuthToken(doc = typeof document !== 'undefined' ? document : null) {
    if (!doc || typeof doc.querySelector !== 'function') return '';
    const meta = doc.querySelector(`meta[name="${TOKEN_META_NAME}"]`);
    const content = String(meta?.getAttribute?.('content') || '').trim();
    if (!content || content === '__AGY_QUOTA_TOKEN__') return '';
    return content;
  }

  /**
   * 构造同源相对 API 路径，同时兼容根路径 /、/dashboard 与 Magpie 反向代理前缀 /_magpie/service/agy-quota/。
   */
  function buildSameOriginApiUrl(pathname) {
    const clean = String(pathname || '').replace(/^\/+/, '');
    return `./${clean}`;
  }

  /**
   * 判断错误是否为本地随机访问令牌失效/缺失（例如 Magpie 插件宿主重启后旧页面持有过期令牌）。
   */
  function isInvalidTokenError(err) {
    if (!err || err.status !== 403) return false;
    if (err.code === 'invalid_token') return true;
    return /令牌/.test(String(err.message || ''));
  }

  /**
   * 为本地令牌失效自动刷新构造带防死循环时间戳参数 `_r` 的新 URL：
   * - 不依赖浏览器持久化存储，完全兼容严格沙盒 iframe（不透明 null origin）
   * - 若当前 URL 已携带 `_r` 且距今小于 cooldownMs（默认 10 秒），返回 null 停止自动刷新
   */
  function buildTokenReloadUrl(currentHref, nowMs = Date.now(), cooldownMs = TOKEN_RELOAD_COOLDOWN_MS) {
    if (typeof currentHref !== 'string' || !currentHref) return null;
    let parsed;
    try {
      parsed = new URL(currentHref);
    } catch {
      return null;
    }
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return null;

    const prevRaw = parsed.searchParams.get(TOKEN_RELOAD_PARAM);
    if (prevRaw !== null && /^\d+$/.test(prevRaw)) {
      const prevTs = Number(prevRaw);
      if (Number.isFinite(prevTs) && prevTs > 0 && nowMs >= prevTs && nowMs - prevTs < cooldownMs) {
        return null;
      }
    }

    parsed.searchParams.set(TOKEN_RELOAD_PARAM, String(Math.floor(nowMs)));
    return parsed.toString();
  }

  /**
   * 检测到本地令牌 403 失效时尝试静默重载页面获取新令牌（10 秒内最多自动刷新一次）。
   * 返回 true 表示已触发页面刷新；返回 false 表示在冷却窗口内或非令牌错误，需向用户展示提示。
   */
  function maybeAutoReloadOnInvalidToken(err, locationObj = typeof window !== 'undefined' ? window.location : null, nowMs = Date.now()) {
    if (!isInvalidTokenError(err)) return false;
    if (state.reloadingForToken) {
      err.tokenReloadTriggered = true;
      return true;
    }
    const href = locationObj?.href;
    const nextUrl = buildTokenReloadUrl(href, nowMs, TOKEN_RELOAD_COOLDOWN_MS);
    if (!nextUrl || typeof locationObj?.replace !== 'function') {
      err.tokenReloadExhausted = true;
      return false;
    }
    state.reloadingForToken = true;
    err.tokenReloadTriggered = true;
    if (state.refreshTimer) {
      clearInterval(state.refreshTimer);
      state.refreshTimer = null;
    }
    try {
      locationObj.replace(nextUrl);
      return true;
    } catch {
      state.reloadingForToken = false;
      err.tokenReloadTriggered = false;
      err.tokenReloadExhausted = true;
      return false;
    }
  }

  async function fetchJsonWithTimeout(url, options = {}, timeoutMs = STATUS_TIMEOUT_MS, fetchFn = globalThis.fetch) {
    const controller = typeof AbortController === 'function' ? new AbortController() : null;
    const timer = controller ? setTimeout(() => controller.abort(), timeoutMs) : null;
    const token = readAuthToken();
    try {
      const headers = {
        Accept: 'application/json',
        ...(options.body !== undefined ? { 'Content-Type': 'application/json' } : {}),
        ...(token ? { [TOKEN_HEADER_NAME]: token } : {}),
        ...(options.headers || {}),
      };
      const resp = await fetchFn(url, {
        cache: 'no-store',
        credentials: 'same-origin',
        ...options,
        signal: controller ? controller.signal : options.signal,
        headers,
      });
      let data = {};
      try {
        data = await resp.json();
      } catch {
        data = {};
      }
      if (!resp.ok) {
        const err = new Error(data?.error || `请求失败 (${resp.status})`);
        err.status = resp.status;
        if (typeof data?.code === 'string' && data.code) {
          err.code = data.code;
        }
        throw err;
      }
      return data;
    } catch (err) {
      if (err && err.name === 'AbortError') {
        const timeoutErr = new Error('连接本地插件服务超时，请稍后重试');
        timeoutErr.isNetworkError = true;
        throw timeoutErr;
      }
      if (!err?.status) {
        err.isNetworkError = true;
      }
      throw err;
    } finally {
      if (timer) clearTimeout(timer);
    }
  }

  async function apiFetch(pathname, options = {}, timeoutMs = STATUS_TIMEOUT_MS) {
    const url = buildSameOriginApiUrl(pathname);
    try {
      return await fetchJsonWithTimeout(url, options, timeoutMs);
    } catch (err) {
      maybeAutoReloadOnInvalidToken(err);
      throw err;
    }
  }

  function byId(id) {
    return document.getElementById(id);
  }

  function escapeHTML(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function fmtUSD(v) {
    const n = Number(v || 0);
    if (n > 0 && n < 0.01) return `$${n.toFixed(4)}`;
    return `$${n.toFixed(2)}`;
  }

  function fmtTokens(n) {
    const v = Number(n || 0);
    if (v >= 1_000_000_000) return `${(v / 1_000_000_000).toFixed(2)}B`;
    if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(2)}M`;
    if (v >= 1_000) return `${(v / 1_000).toFixed(1)}K`;
    return String(v);
  }

  function fmtPct(v) {
    return `${Number(v || 0).toFixed(1)}%`;
  }

  function fmtRelativeTime(iso) {
    if (!iso) return '尚未同步';
    const t = Date.parse(iso);
    if (Number.isNaN(t)) return iso;
    const diffSec = Math.max(0, Math.floor((Date.now() - t) / 1000));
    if (diffSec < 60) return '刚刚';
    if (diffSec < 3600) return `${Math.floor(diffSec / 60)} 分钟前`;
    if (diffSec < 86400) return `${Math.floor(diffSec / 3600)} 小时前`;
    return `${Math.floor(diffSec / 86400)} 天前`;
  }

  function fmtResetShort(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    const pad = (n) => String(n).padStart(2, '0');
    return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function sourceLabel(src) {
    switch (src) {
      case 'desktop_app_storage': return '桌面端';
      case 'orca_log': return 'Orca 日志';
      case 'cli_log': return 'CLI 日志';
      case 'extra_log': return '自定义日志';
      default: return '未识别';
    }
  }

  function showToast(msg, isError = false) {
    const box = byId('toast-container');
    if (!box) return;
    const el = document.createElement('div');
    el.className = `toast${isError ? ' toast-error' : ''}`;
    el.textContent = msg;
    box.appendChild(el);
    setTimeout(() => el.remove(), 3200);
  }

  /**
   * 切换顶部主 Tab（配额看板 / 连接配置），纯内存状态管理，不依赖浏览器持久化存储以兼容严格沙盒 iframe。
   */
  function setActiveTab(tab, opts = {}) {
    const target = normalizeTab(tab);
    state.activeTab = target;
    if (opts.byUser) {
      state.userSwitchedTab = true;
      state.hasInitializedTab = true;
    }

    const dashTab = byId('tab-dashboard');
    const cfgTab = byId('tab-config');
    const dashPanel = byId('panel-dashboard');
    const cfgPanel = byId('panel-config');

    const isDash = target === TAB_DASHBOARD;
    if (dashTab) {
      dashTab.classList.toggle('active', isDash);
      dashTab.setAttribute('aria-selected', isDash ? 'true' : 'false');
    }
    if (cfgTab) {
      cfgTab.classList.toggle('active', !isDash);
      cfgTab.setAttribute('aria-selected', !isDash ? 'true' : 'false');
    }
    if (dashPanel) {
      dashPanel.classList.toggle('hidden', !isDash);
    }
    if (cfgPanel) {
      cfgPanel.classList.toggle('hidden', isDash);
    }

    if (!isDash && opts.focusInput) {
      const serverInput = byId('input-server-url');
      const codeInput = byId('input-carpool-code');
      const targetInput = serverInput && !serverInput.value.trim() ? serverInput : codeInput || serverInput;
      if (targetInput && typeof targetInput.focus === 'function') {
        targetInput.focus();
      }
    }
  }

  function renderConnectionFailure(errMsg) {
    const rawOrigin = typeof window !== 'undefined' ? window.location?.origin : '';
    const origin =
      rawOrigin && rawOrigin !== 'null'
        ? rawOrigin
        : typeof window !== 'undefined' && window.location?.host
          ? `${window.location.protocol}//${window.location.host}`
          : 'http://127.0.0.1:3498';
    const banner = byId('alert-banner');
    if (banner) {
      banner.className = 'banner banner-danger';
      banner.textContent = `无法连接本地插件服务（${origin}）：${errMsg}。请确认 Magpie 中 AGY Quota 插件已启用后点击右上角「立即同步」重试。`;
      banner.classList.remove('hidden');
    }
    const detectedEmailEl = byId('detected-email');
    const detectedSourceEl = byId('detected-source');
    if (detectedEmailEl && !state.lastStatusOk) {
      detectedEmailEl.textContent = '本地服务未连接';
    }
    if (detectedSourceEl && !state.lastStatusOk) {
      detectedSourceEl.textContent = '离线';
      detectedSourceEl.className = 'badge badge-danger';
    }
    const metaEl = byId('dashboard-meta');
    if (metaEl && !state.lastStatusOk) {
      metaEl.textContent = '等待本地插件服务就绪...';
    }
    const loadingTitle = byId('dashboard-loading-title');
    const loadingDesc = byId('dashboard-loading-desc');
    if (loadingTitle && !state.lastStatusOk) {
      loadingTitle.textContent = '本地插件服务暂未就绪';
    }
    if (loadingDesc && !state.lastStatusOk) {
      loadingDesc.textContent = '请确认 Magpie 中 AGY Quota 插件已启用后点击右上角「立即同步」重试。';
    }
  }

  function renderStatus(status) {
    state.lastStatusOk = true;
    const cfg = status.config || {};
    const auth = status.auth || {};
    const rt = status.runtime || {};
    const acct = status.accountStatus || {};
    const stats = status.syncStats || {};

    state.configured = Boolean(status.configured);
    state.paused = Boolean(cfg.paused);
    state.hasCarpoolCode = Boolean(cfg.hasCarpoolCode);

    // 首次拉取状态时按配置状态决定默认激活 Tab：已配置→配额看板，未配置→连接配置
    if (!state.hasInitializedTab && !state.userSwitchedTab) {
      state.hasInitializedTab = true;
      setActiveTab(resolveInitialTab(state.configured), { byUser: false });
    }

    // 顶部车队徽章
    const carpoolPill = byId('carpool-pill');
    if (auth.carpoolName) {
      carpoolPill.textContent = auth.carpoolName;
      carpoolPill.className = 'badge badge-gemini';
    } else if (status.configured) {
      carpoolPill.textContent = '待连接车队';
      carpoolPill.className = 'badge badge-warn';
    } else {
      carpoolPill.textContent = '未上车';
      carpoolPill.className = 'badge badge-neutral';
    }

    // 账号匹配与上报状态徽章（绿色匹配 / 橙色跳过或暂停 / 灰色未配置）
    const badge = byId('account-status-badge');
    if (cfg.paused) {
      badge.className = 'badge badge-warn';
      badge.innerHTML = '<span class="dot dot-warn"></span><span>已暂停上报</span>';
    } else if (!status.configured) {
      badge.className = 'badge badge-neutral';
      badge.innerHTML = '<span class="dot dot-neutral"></span><span>未配置</span>';
    } else if (acct.matchStatus === 'matched') {
      badge.className = 'badge badge-ok';
      badge.innerHTML = '<span class="dot dot-ok"></span><span>已匹配 · 上报中</span>';
    } else {
      badge.className = 'badge badge-warn';
      badge.innerHTML = '<span class="dot dot-warn"></span><span>其他账号 · 已跳过</span>';
    }

    // 顶栏紧凑已同步笔数徽章
    const syncedCount = Number(stats.synced_usage ?? 0);
    const pendingCount = Number(stats.pending_usage ?? 0);
    const topbarSyncedCount = byId('topbar-synced-count');
    const topbarSyncedPill = byId('topbar-synced-pill');
    if (topbarSyncedCount) {
      topbarSyncedCount.textContent = String(syncedCount);
    }
    if (topbarSyncedPill) {
      topbarSyncedPill.title = `已计入 ${stats.included_usage ?? 0} 笔 · 已同步 ${syncedCount} 笔 · 待同步 ${pendingCount} 笔 · 已跳过他号 ${stats.account_filtered_usage ?? 0} 笔`;
    }

    // 连接配置 Tab 状态提醒圆点（未配置或存在账号不匹配/同步异常时亮起）
    const cfgDot = byId('tab-config-dot');
    if (cfgDot) {
      const needAttention = !status.configured || Boolean(rt.lastSyncError) || acct.matchStatus === 'mismatched';
      cfgDot.classList.toggle('hidden', !needAttention);
    }

    // 暂停按钮
    const pauseDot = byId('pause-dot');
    const pauseLabel = byId('pause-label');
    if (cfg.paused) {
      pauseDot.className = 'dot dot-warn';
      pauseLabel.textContent = '恢复上报';
    } else {
      pauseDot.className = 'dot dot-ok';
      pauseLabel.textContent = '暂停上报';
    }

    // 打开完整网页看板按钮（经本地后端 POST /api/open-dashboard 调起系统默认浏览器，绕开沙盒弹窗拦截）
    state.serverUrl = String(cfg.serverUrl || '').trim();
    const fullBtn = byId('link-full-dashboard');
    if (fullBtn) {
      if (state.serverUrl) {
        fullBtn.dataset.url = state.serverUrl;
        fullBtn.title = `在默认浏览器打开 ${state.serverUrl}`;
        fullBtn.classList.remove('hidden');
      } else {
        delete fullBtn.dataset.url;
        fullBtn.removeAttribute('title');
        fullBtn.classList.add('hidden');
      }
    }

    // 告警横幅
    const banner = byId('alert-banner');
    if (rt.lastSyncError) {
      banner.className = 'banner banner-danger';
      banner.textContent = `远端同步异常：${rt.lastSyncError}（本地扫描数据已安全缓存，恢复后自动补传）`;
      banner.classList.remove('hidden');
    } else if (cfg.paused) {
      banner.className = 'banner banner-warn';
      banner.textContent = '当前处于暂停上报模式（个人号模式）：本机不再向拼车账本上传任何用量数据。';
      banner.classList.remove('hidden');
    } else if (status.configured && acct.matchStatus === 'mismatched') {
      banner.className = 'banner banner-warn';
      banner.textContent = `当前本机识别到的 AGY 账号与绑定邮箱（${cfg.email}）不一致，非本人拼车调用将自动跳过、绝不上传。`;
      banner.classList.remove('hidden');
    } else {
      banner.classList.add('hidden');
    }

    // 本机识别到的 AGY 邮箱
    const detectedEmailEl = byId('detected-email');
    const detectedSourceEl = byId('detected-source');
    detectedEmailEl.textContent = acct.detectedMask || acct.detectedEmail || '尚未检测到登录记录';
    detectedSourceEl.textContent = sourceLabel(acct.detectedSource);
    detectedSourceEl.className = acct.detectedEmail ? 'badge badge-ok' : 'badge badge-neutral';

    // 表单回填（仅首次或保存后刷新时回填，避免打断用户输入）
    if (!state.formHydrated) {
      byId('input-server-url').value = cfg.serverUrl || '';
      byId('input-email').value = cfg.email || '';
      const codeInput = byId('input-carpool-code');
      codeInput.value = '';
      codeInput.placeholder = cfg.hasCarpoolCode
        ? `已保存 (${cfg.carpoolCodeMasked})，留空沿用`
        : 'AGY-XXXX-XXXX-XXXX';
      const officialCheckbox = byId('input-sync-official-quota');
      if (officialCheckbox) {
        officialCheckbox.checked = Boolean(cfg.syncOfficialQuota);
      }
      state.formHydrated = true;
    }

    byId('code-saved-hint').classList.toggle('hidden', !cfg.hasCarpoolCode);
    byId('btn-disconnect').classList.toggle('hidden', !auth.hasToken && !cfg.hasCarpoolCode);

    // 同步计数
    byId('stat-included').textContent = String(stats.included_usage ?? 0);
    byId('stat-synced').textContent = String(syncedCount);
    byId('stat-pending').textContent = String(pendingCount);
    byId('stat-filtered').textContent = String(stats.account_filtered_usage ?? 0);

    // 扫描与同步时间元信息
    const metaParts = [];
    if (rt.lastScanAt) metaParts.push(`扫描：${fmtRelativeTime(rt.lastScanAt)}`);
    if (rt.lastSyncAt) metaParts.push(`同步：${fmtRelativeTime(rt.lastSyncAt)}`);
    if (auth.tokenPrefix) metaParts.push(`凭据：${auth.tokenPrefix}`);
    const syncMetaSummary = metaParts.join(' · ') || '等待首次扫描';
    byId('sync-meta-text').textContent = syncMetaSummary;

    const topbarSyncMeta = byId('topbar-sync-meta');
    if (topbarSyncMeta) {
      const shortParts = [];
      if (rt.lastSyncAt) shortParts.push(`同步：${fmtRelativeTime(rt.lastSyncAt)}`);
      else if (rt.lastScanAt) shortParts.push(`扫描：${fmtRelativeTime(rt.lastScanAt)}`);
      if (pendingCount > 0) shortParts.push(`待同步 ${pendingCount} 笔`);
      topbarSyncMeta.textContent = shortParts.join(' · ') || '只读增量扫描 · 按个人邮箱过滤';
    }

    // 3 个只读目录状态
    const sources = Array.isArray(status.sources) ? status.sources : [];
    byId('sources-list').innerHTML = sources
      .map(
        (s) => `
      <div class="source-item">
        <div class="source-head">
          <span class="source-name">${escapeHTML(s.label)}</span>
          <span class="badge ${s.exists ? 'badge-ok' : 'badge-neutral'} num">
            ${s.exists ? `${s.file_count} 个会话` : '未发现'}
          </span>
        </div>
        <div class="source-path" title="${escapeHTML(s.path)}">${escapeHTML(s.path)}</div>
      </div>
    `,
      )
      .join('');

    // 未上车时的本机预览条
    const local = status.localSummary || {};
    byId('empty-local-strip').innerHTML = `
    <span class="mini-chip">本机窗口估算 <strong class="num">${fmtUSD(local.total_cost_usd)}</strong></span>
    <span class="mini-chip">本机调用 <strong class="num">${local.event_count ?? 0} 次</strong></span>
    <span class="mini-chip">已发现目录 <strong class="num">${sources.filter((x) => x.exists).length}/${sources.length}</strong></span>
  `;

    // 若未配置，立刻切换掉加载占位，避免出现残留加载态
    if (!status.configured) {
      byId('dashboard-loading')?.classList.add('hidden');
      byId('empty-state')?.classList.remove('hidden');
      byId('dashboard-content')?.classList.add('hidden');
      byId('dashboard-meta').textContent = '完成连接配置后自动拉取全队进度';
    }
  }

  function renderHeartbeatBadge(status, lastAt) {
    if (status === 'online') {
      return '<span class="badge badge-ok"><span class="dot dot-ok"></span>在线</span>';
    }
    if (status === 'recent') {
      return `<span class="badge badge-neutral"><span class="dot dot-ok"></span>${escapeHTML(fmtRelativeTime(lastAt))}</span>`;
    }
    if (status === 'offline_warn') {
      return '<span class="badge badge-warn"><span class="dot dot-warn"></span>离线超 24h</span>';
    }
    return '<span class="badge badge-neutral"><span class="dot dot-neutral"></span>未上报</span>';
  }

  function renderQuotaStatusBadge(status, pct) {
    const p = Number(pct || 0);
    if (status === 'over' || p >= 95) return `<span class="badge badge-danger num">接近/超额 ${fmtPct(p)}</span>`;
    if (status === 'warn' || p >= 75) return `<span class="badge badge-warn num">偏高警戒 ${fmtPct(p)}</span>`;
    return `<span class="badge badge-ok num">健康 ${fmtPct(p)}</span>`;
  }

  /** 解析成员真实可用额度（优先采用实测计算满池均摊，兼容未校准与旧版响应）。 */
  function resolveMemberQuota(m) {
    const hasEff = typeof m?.effective_cap_usd === 'number' && Number.isFinite(m.effective_cap_usd) && m.effective_cap_usd > 0;
    const fallbackCap = Number(m?.quota_cap_usd || 0);
    const effectiveCapUsd = hasEff ? m.effective_cap_usd : fallbackCap;
    const referenceCapUsd =
      typeof m?.reference_cap_usd === 'number' && Number.isFinite(m.reference_cap_usd) && m.reference_cap_usd > 0
        ? m.reference_cap_usd
        : fallbackCap;
    const isCalibrated = m?.effective_cap_source === 'calibrated' && hasEff;
    const costUsd = Number(m?.cost_usd || 0);
    const effectiveUsedPct =
      typeof m?.effective_used_pct === 'number' && Number.isFinite(m.effective_used_pct)
        ? m.effective_used_pct
        : effectiveCapUsd > 0
          ? (costUsd / effectiveCapUsd) * 100
          : Number(m?.quota_usage_pct || 0);
    const isOver = effectiveUsedPct >= 100;
    const overPct = Math.max(0, effectiveUsedPct - 100);
    const remainingPct = isOver ? 0 : Math.min(100, Math.max(0, 100 - effectiveUsedPct));
    const remainingUsd = Math.max(0, effectiveCapUsd - costUsd);
    const status = effectiveUsedPct >= 95 || m?.quota_status === 'over'
      ? 'over'
      : effectiveUsedPct >= 75 || m?.quota_status === 'warn'
        ? 'warn'
        : 'ok';
    return {
      effectiveCapUsd,
      referenceCapUsd,
      effectiveUsedPct,
      remainingPct,
      remainingUsd,
      isOver,
      overPct,
      isCalibrated,
      status,
    };
  }

  /** 按「剩余 / 已用」模式解析共享池进度条宽度、颜色与主标文案。 */
  function resolvePoolDisplayMetrics(poolData, displayMode = DISPLAY_MODE_REMAINING, defaultFillCls = 'fill-gemini') {
    const p = poolData || {};
    const mode = normalizeDisplayMode(displayMode);
    const isRemaining = mode === DISPLAY_MODE_REMAINING;
    const hasOfficial = Boolean(p.official_available && p.official_remaining_pct !== undefined);
    const usedPct = hasOfficial
      ? Number(p.official_used_pct ?? Math.max(0, 100 - Number(p.official_remaining_pct ?? 100)))
      : Number(p.usage_pct_of_cap || 0);
    const remPct = hasOfficial
      ? Number(p.official_remaining_pct ?? 100)
      : Math.min(100, Math.max(0, 100 - usedPct));
    const barWidthPct = isRemaining
      ? Math.min(100, Math.max(0, remPct))
      : Math.min(100, Math.max(0, usedPct));
    const isDanger = isRemaining ? remPct < 5 : usedPct >= 95;
    const isWarn = !isDanger && (isRemaining ? remPct <= 25 : usedPct >= 75);
    const fillCls = isDanger ? 'fill-danger' : isWarn ? 'fill-warn' : defaultFillCls;
    const valueText = isRemaining
      ? hasOfficial
        ? `剩余 ${fmtPct(remPct)} · 已用 ${fmtPct(usedPct)}`
        : `剩余 ${fmtPct(remPct)} · 已报 ${fmtUSD(p.cost_usd)}`
      : hasOfficial
        ? `已用 ${fmtPct(usedPct)} · 剩余 ${fmtPct(remPct)}`
        : `已用 ${fmtPct(usedPct)} · 已报 ${fmtUSD(p.cost_usd)}`;
    return {
      mode,
      isRemaining,
      hasOfficial,
      usedPct,
      remPct,
      barWidthPct,
      fillCls,
      valueText,
    };
  }

  /** 按「剩余 / 已用」模式解析成员个人配额条的宽度、色阶与文案（占全队消耗比例不受影响）。 */
  function resolveMemberDisplayMetrics(m, displayMode = DISPLAY_MODE_REMAINING) {
    const mode = normalizeDisplayMode(displayMode);
    const isRemaining = mode === DISPLAY_MODE_REMAINING;
    const q = resolveMemberQuota(m);
    const fillCls = q.status === 'over' ? 'fill-danger' : q.status === 'warn' ? 'fill-warn' : 'fill-ok';
    const barWidthPct = isRemaining
      ? q.isOver
        ? 0
        : q.remainingPct
      : Math.min(100, Math.max(0, q.effectiveUsedPct));
    const label = isRemaining
      ? q.isCalibrated
        ? '个人实测剩余额度'
        : '个人参考剩余额度'
      : q.isCalibrated
        ? '个人实测额度进度'
        : '个人参考额度进度';
    let badgeHTML = '';
    if (isRemaining) {
      if (q.isOver) {
        badgeHTML = `<span class="badge badge-danger num">已超额 +${fmtPct(q.overPct)}</span>`;
      } else if (q.status === 'over') {
        badgeHTML = `<span class="badge badge-danger num">告急 · 剩 ${fmtPct(q.remainingPct)}</span>`;
      } else if (q.status === 'warn') {
        badgeHTML = `<span class="badge badge-warn num">偏低 · 剩 ${fmtPct(q.remainingPct)}</span>`;
      } else {
        badgeHTML = `<span class="badge badge-ok num">剩 ${fmtPct(q.remainingPct)} · ${fmtUSD(q.remainingUsd)}</span>`;
      }
    } else {
      badgeHTML = renderQuotaStatusBadge(q.status, q.effectiveUsedPct);
    }
    return {
      ...q,
      mode,
      isRemaining,
      fillCls,
      barWidthPct,
      label,
      badgeHTML,
    };
  }

  function renderMemberMatchBadge(m) {
    const st = m?.account_match_status || '';
    if (st === 'matched') return '<span class="badge badge-ok">已匹配</span>';
    if (st === 'mismatched') return '<span class="badge badge-warn">非拼车号</span>';
    if (st === 'paused') return '<span class="badge badge-warn">已暂停</span>';
    return '';
  }

  function renderMemberCard(m, displayMode = state.displayMode) {
    const dm = resolveMemberDisplayMetrics(m, displayMode);
    const teamShareWidth = Math.min(100, Math.max(0, Number(m.team_share_pct || 0)));
    const benchPct = Math.min(96, Math.max(4, Number(m.share_pct || 25)));
    const emailDisplay = m.email || m.email_mask || '';
    const capPrimaryHTML = dm.isCalibrated
      ? `<div class="member-cap num" title="按官方实时校准反推满池均摊">实测均摊 ≈ ${fmtUSD(dm.effectiveCapUsd)}</div><div class="member-cap-ref num">参考 ${fmtUSD(dm.referenceCapUsd)}</div>`
      : `<div class="member-cap num">参考均摊 ${fmtUSD(dm.effectiveCapUsd)}</div>`;
    const adjUsd = Number(m.manual_adjustment_usd || 0);
    const adjBadgeHTML = Math.abs(adjUsd) >= 0.005
      ? `<span class="badge badge-neutral num" title="含站长手动用量校准净额">校准 ${adjUsd > 0 ? '+' : '-'}${fmtUSD(Math.abs(adjUsd))}</span>`
      : '';
    const tgBadgeHTML = m.tg_bound
      ? '<span class="badge badge-ok" title="已绑定个人 Telegram 监控推送">TG</span>'
      : '';
    const ruleStatuses = Array.isArray(m.rule_statuses) ? m.rule_statuses : [];
    const rulesHTML = ruleStatuses.length > 0
      ? `<div class="member-rules-row">${ruleStatuses.slice(0, 3).map((rs) => {
          const st = String(rs.status || 'ok').toLowerCase();
          const cls = st === 'critical' ? 'badge-danger' : st === 'warn' ? 'badge-warn' : 'badge-neutral';
          return `<span class="badge ${cls} num" title="${escapeHTML(`${rs.name}: ${fmtUSD(rs.spent_usd)} / ${fmtUSD(rs.base_usd)} (${fmtPct(rs.used_pct)})`)}">${escapeHTML(rs.name)} ${fmtPct(rs.used_pct)}</span>`;
        }).join('')}</div>`
      : '';
    const modelsHTML =
      Array.isArray(m.models) && m.models.length > 0
        ? m.models
            .slice(0, 4)
            .map(
              (md) => `
        <span class="model-chip">
          <span class="dot ${md.pool === 'claude_gpt' ? 'dot-claude' : 'dot-gemini'}"></span>
          <span class="model-chip-name" title="${escapeHTML(md.model)}">${escapeHTML(md.model)}</span>
          <strong class="num">${fmtUSD(md.cost_usd)}</strong>
        </span>`,
            )
            .join('')
        : '<span class="card-subtitle">当前窗口暂无调用记录</span>';

    return `
    <article class="card member-card">
      <div class="member-top">
        <div class="member-ident">
          <div class="member-name-row">
            <span class="member-name">${escapeHTML(m.name)}</span>
            ${m.is_self ? '<span class="badge badge-ok">我</span>' : ''}
            ${m.role === 'captain' ? '<span class="badge badge-gemini">车主</span>' : ''}
            ${tgBadgeHTML}
            ${adjBadgeHTML}
            ${renderHeartbeatBadge(m.heartbeat_status, m.last_heartbeat_at)}
            ${renderMemberMatchBadge(m)}
          </div>
          <div class="member-email-line">
            ${emailDisplay ? `<span class="member-email-code">${escapeHTML(emailDisplay)}</span>` : ''}
            ${Number(m.device_count || 0) > 0 ? `<span class="badge badge-neutral num">${m.device_count} 台设备</span>` : ''}
            <span class="card-subtitle">均摊基准 ${fmtPct(m.share_pct)}</span>
          </div>
        </div>
        <div class="member-cost-box">
          <div class="member-cost num">${fmtUSD(m.cost_usd)}</div>
          ${capPrimaryHTML}
        </div>
      </div>

      <div class="progress-wrap">
        <div class="progress-meta">
          <span>${dm.label}</span>
          ${dm.badgeHTML}
        </div>
        <div class="progress-track">
          <div class="progress-fill ${dm.fillCls}" style="width: ${dm.barWidthPct}%"></div>
        </div>
      </div>

      <div class="progress-wrap">
        <div class="progress-meta">
          <span>占全队消耗比例</span>
          <strong class="num">${fmtPct(m.team_share_pct)}</strong>
        </div>
        <div class="progress-track has-benchmark">
          <div class="progress-fill fill-primary" style="width: ${teamShareWidth}%"></div>
          <div class="benchmark-line" style="left: ${benchPct}%" title="均摊基准 ${Math.round(m.share_pct)}%"></div>
        </div>
      </div>

      <div class="token-strip">
        <div>
          <div class="token-cell-label">输入 Token</div>
          <div class="token-cell-val num">${fmtTokens(m.input_tokens)}</div>
        </div>
        <div>
          <div class="token-cell-label">缓存读取</div>
          <div class="token-cell-val num">${fmtTokens(m.cache_read_tokens)} (${Math.round(m.cache_hit_rate || 0)}%)</div>
        </div>
        <div>
          <div class="token-cell-label">输出 Token</div>
          <div class="token-cell-val num">${fmtTokens(m.output_tokens)}</div>
        </div>
        <div>
          <div class="token-cell-label">调用次数</div>
          <div class="token-cell-val num">${m.event_count ?? 0} 次</div>
        </div>
      </div>

      ${rulesHTML}
      <div class="model-chips">${modelsHTML}</div>
    </article>
  `;
  }

  function formatPoolMetaSummary(poolData) {
    const p = poolData || {};
    const hasOfficial = Boolean(p.official_available && p.official_remaining_pct !== undefined);
    const isLowSample = Boolean(p.implied_pool_low_sample);
    const impliedTxt =
      !isLowSample && p.implied_pool_usd && Number(p.implied_pool_usd) > 0
        ? `计算 ${fmtUSD(p.implied_pool_usd)}`
        : isLowSample
          ? '已用不足 5%，暂按参考池'
          : hasOfficial
            ? '计算 待≥5%'
            : '计算 待校准';
    const cycleStartTxt =
      p.cycle_start_is_override && p.effective_cycle_start
        ? ` · 自 ${fmtResetShort(p.effective_cycle_start)} 起算`
        : '';
    const srcTxt = hasOfficial ? (p.quota_source === 'manual_official' ? ' · 手填' : ' · CLI') : '';
    const resetTxt = hasOfficial && p.official_reset_at ? ` · 重置 ${fmtResetShort(p.official_reset_at)}` : '';
    return `已报 ${fmtUSD(p.cost_usd)} · 参考 ${fmtUSD(p.cap_usd)} · ${impliedTxt}${cycleStartTxt}${resetTxt}${srcTxt}`;
  }

  function renderDashboard(resp) {
    state.lastDashboardResp = resp || null;
    const loadingEl = byId('dashboard-loading');
    const emptyEl = byId('empty-state');
    const contentEl = byId('dashboard-content');
    const metaEl = byId('dashboard-meta');

    loadingEl?.classList.add('hidden');

    if (!resp || !resp.configured || !resp.dashboard) {
      emptyEl.classList.remove('hidden');
      contentEl.classList.add('hidden');
      metaEl.textContent = '完成连接配置后自动拉取全队进度';
      return;
    }

    emptyEl.classList.add('hidden');
    contentEl.classList.remove('hidden');

    const d = resp.dashboard;
    const planPill = byId('plan-pill');
    if (planPill) {
      const pname = String(d.plan_name || d.carpool?.plan_name || '').trim();
      if (pname) {
        planPill.textContent = pname;
        planPill.classList.remove('hidden');
      } else {
        planPill.textContent = '';
        planPill.classList.add('hidden');
      }
    }
    const team = d.team || {};
    const pools = team.pools || {};
    const gPool = pools.gemini || {};
    const cPool = pools.claude_gpt || {};
    const displayMode = normalizeDisplayMode(state.displayMode);
    const isRemaining = displayMode === DISPLAY_MODE_REMAINING;

    metaEl.textContent = `${d.carpool?.name || '车队'} · ${d.timezone || 'UTC+8'}`;

    const anyOfficial = Boolean(gPool.official_available || cPool.official_available);
    const anyManualOnly =
      anyOfficial &&
      gPool.quota_source !== 'official_agy_usage' &&
      cPool.quota_source !== 'official_agy_usage';
    const calBadge = byId('team-cal-badge');
    calBadge.textContent = anyOfficial
      ? anyManualOnly
        ? '手动填入官方 %'
        : '官方 agy 同步'
      : '静态参考池';
    calBadge.className = anyOfficial ? 'badge badge-ok' : 'badge badge-neutral';

    const teamEffCal =
      team.effective_cap_source === 'calibrated' && Number(team.effective_pool_cap_usd || 0) > 0;
    const teamEffCap = teamEffCal ? Number(team.effective_pool_cap_usd) : Number(team.pool_cap_usd || 0);
    const teamEffPct =
      teamEffCap > 0 ? (Number(team.total_cost_usd || 0) / teamEffCap) * 100 : Number(team.usage_pct_of_cap || 0);

    byId('team-total-cost').textContent = fmtUSD(team.total_cost_usd);
    const capSubEl = byId('team-cap-sub');
    capSubEl.textContent = teamEffCal
      ? `/ 实测 ≈ ${fmtUSD(teamEffCap)}`
      : `/ 参考 ${fmtUSD(team.pool_cap_usd)}`;
    capSubEl.title = teamEffCal ? `静态参考满池 ${fmtUSD(team.pool_cap_usd)}` : '';
    byId('team-cap-label').textContent =
      state.pool === 'all' ? '全队已上报消耗（两池独立计额）' : team.cap_label || '总池子容量';

    const teamUsedPct =
      state.pool !== 'all' && team.official_available && team.official_used_pct !== undefined
        ? Number(team.official_used_pct || 0)
        : teamEffPct;
    const teamRemPct =
      state.pool !== 'all' && team.official_available && team.official_remaining_pct !== undefined
        ? Number(team.official_remaining_pct || 0)
        : Math.min(100, Math.max(0, 100 - teamUsedPct));
    byId('team-cap-pct').textContent = isRemaining ? `剩余 ${fmtPct(teamRemPct)}` : `已用 ${fmtPct(teamUsedPct)}`;

    const teamBarWidth = isRemaining
      ? Math.min(100, Math.max(0, teamRemPct))
      : Math.min(100, Math.max(0, teamUsedPct));
    const teamDanger = isRemaining ? teamRemPct < 5 : teamUsedPct >= 95;
    const teamWarn = !teamDanger && (isRemaining ? teamRemPct <= 25 : teamUsedPct >= 75);
    const teamBar = byId('team-cap-bar');
    teamBar.style.width = `${teamBarWidth}%`;
    teamBar.className = `progress-fill ${teamDanger ? 'fill-danger' : teamWarn ? 'fill-warn' : 'fill-primary'}`;

    const renderPoolRow = (poolData, valId, barId, metaId, defaultFillCls) => {
      const m = resolvePoolDisplayMetrics(poolData, displayMode, defaultFillCls);
      byId(valId).textContent = m.valueText;
      const barEl = byId(barId);
      barEl.style.width = `${m.barWidthPct}%`;
      barEl.className = `progress-fill ${m.fillCls}`;

      const poolMetaEl = byId(metaId);
      if (poolMetaEl) {
        const metaText = formatPoolMetaSummary(poolData);
        poolMetaEl.textContent = metaText;
        poolMetaEl.title = metaText;
      }
    };

    byId('team-events-badge').textContent = `${team.event_count ?? 0} 次调用`;
    renderPoolRow(gPool, 'pool-gemini-val', 'pool-gemini-bar', 'pool-gemini-meta', 'fill-gemini');
    renderPoolRow(cPool, 'pool-claude-val', 'pool-claude-bar', 'pool-claude-meta', 'fill-claude');

    byId('team-members-badge').textContent = `${team.enabled_members ?? 0} 人启用`;
    byId('team-cache-hit').textContent = fmtPct(team.cache_hit_rate);
    byId('team-in-tokens').textContent = fmtTokens(team.input_tokens);
    byId('team-cache-tokens').textContent = fmtTokens(team.cache_read_tokens);
    byId('team-out-tokens').textContent = fmtTokens(team.output_tokens);

    const members = Array.isArray(d.members) ? d.members : [];
    byId('members-grid').innerHTML =
      members.length > 0
        ? members.map((m) => renderMemberCard(m, displayMode)).join('')
        : '<div class="card empty-card" style="grid-column:1/-1">车队暂无成员用量记录</div>';
  }

  let refreshSeq = 0;

  async function refreshAll(opts = {}) {
    const seq = ++refreshSeq;
    const retryDelays = opts.retryOnConnectError ? [400, 800, 1500] : [];
    const qs = `window=${encodeURIComponent(state.window)}&pool=${encodeURIComponent(state.pool)}`;

    let statusRes = null;
    let lastStatusErr = null;
    for (let attempt = 0; attempt <= retryDelays.length; attempt++) {
      if (seq !== refreshSeq) return;
      try {
        statusRes = await apiFetch(`/api/status?${qs}`, { method: 'GET' }, STATUS_TIMEOUT_MS);
        lastStatusErr = null;
        break;
      } catch (err) {
        lastStatusErr = err;
        if (err?.tokenReloadTriggered || isInvalidTokenError(err)) {
          break;
        }
        if (attempt < retryDelays.length) {
          const detectedEl = byId('detected-email');
          if (detectedEl && !state.lastStatusOk) {
            detectedEl.textContent = '连接本地服务中...';
          }
          await sleep(retryDelays[attempt]);
        }
      }
    }

    if (seq !== refreshSeq) return;

    if (statusRes) {
      renderStatus(statusRes);
    } else {
      if (lastStatusErr?.tokenReloadTriggered) return;
      const msg = lastStatusErr?.tokenReloadExhausted
        ? '本地访问令牌已失效且自动刷新未恢复，请关闭并重新打开插件窗口重试'
        : lastStatusErr?.message || '未知错误';
      renderConnectionFailure(msg);
      showToast(`读取插件状态失败：${msg}`, true);
      return;
    }

    if (!statusRes.configured) {
      renderDashboard({ configured: false });
      return;
    }

    try {
      const dashRes = await apiFetch(`/api/dashboard?${qs}`, { method: 'GET' }, ACTION_TIMEOUT_MS);
      if (seq !== refreshSeq) return;
      renderDashboard(dashRes);
    } catch (err) {
      if (seq !== refreshSeq || err?.tokenReloadTriggered) return;
      const errMsg = err?.tokenReloadExhausted
        ? '本地访问令牌已失效且自动刷新未恢复，请关闭并重新打开插件窗口重试'
        : err?.message || '未知错误';
      byId('dashboard-meta').textContent = `拉取看板失败：${errMsg}`;
      const loadingEl = byId('dashboard-loading');
      const contentEl = byId('dashboard-content');
      if (loadingEl && contentEl && contentEl.classList.contains('hidden')) {
        const titleEl = byId('dashboard-loading-title');
        const descEl = byId('dashboard-loading-desc');
        if (titleEl) titleEl.textContent = '拉取全队看板失败';
        if (descEl) descEl.textContent = `${errMsg}。请检查拼车服务端可达性后点击「立即同步」重试。`;
        loadingEl.classList.remove('hidden');
      }
    }
  }

  async function handleSaveConfig() {
    if (state.savingConfig) return;
    const errEl = byId('form-error');
    const btn = byId('btn-save-config');
    const codeEl = byId('input-carpool-code');
    errEl.classList.add('hidden');

    const serverUrl = byId('input-server-url').value.trim();
    const carpoolCode = codeEl.value.trim();
    const email = byId('input-email').value.trim();
    const syncOfficialQuota = Boolean(byId('input-sync-official-quota')?.checked);

    if (!serverUrl) {
      errEl.textContent = '请填写拼车服务端域名';
      errEl.classList.remove('hidden');
      return;
    }
    if (!carpoolCode && !state.hasCarpoolCode) {
      errEl.textContent = '请填写拼车码';
      errEl.classList.remove('hidden');
      return;
    }
    if (!email) {
      errEl.textContent = '请填写你的 Google 邮箱';
      errEl.classList.remove('hidden');
      return;
    }

    state.savingConfig = true;
    btn.disabled = true;
    btn.textContent = '保存并上车中...';
    try {
      const res = await apiFetch(
        '/api/config',
        {
          method: 'POST',
          body: JSON.stringify({ serverUrl, carpoolCode, email, syncOfficialQuota }),
        },
        ACTION_TIMEOUT_MS,
      );
      state.formHydrated = false;
      if (res.status) renderStatus(res.status);
      const cpName = res.join?.carpool_name || res.status?.auth?.carpoolName || '车队';
      showToast(`已成功连接「${cpName}」，后台静默上报已开启`);
      // 保存并上车成功后自动切回「配额看板」Tab 并刷新全队数据
      setActiveTab(TAB_DASHBOARD, { byUser: false });
      await refreshAll();
    } catch (err) {
      if (err?.tokenReloadTriggered) return;
      errEl.textContent = err?.tokenReloadExhausted
        ? '本地访问令牌已失效，请重新打开插件窗口后再保存'
        : err?.message || '保存配置失败';
      errEl.classList.remove('hidden');
    } finally {
      state.savingConfig = false;
      btn.disabled = false;
      btn.textContent = '保存并上车';
    }
  }

  async function handleSyncOfficialQuota() {
    if (state.syncingOfficial) return;
    const cfgBtn = byId('btn-sync-official-config');
    const boardBtn = byId('btn-sync-official-board');
    const cfgOrig = cfgBtn?.textContent || '立即上传官方余量';
    const boardOrig = boardBtn?.textContent || '上传官方余量';

    state.syncingOfficial = true;
    if (cfgBtn) {
      cfgBtn.disabled = true;
      cfgBtn.textContent = '上传中…';
    }
    if (boardBtn) {
      boardBtn.disabled = true;
      boardBtn.textContent = '上传中…';
    }
    try {
      const res = await apiFetch('/api/sync-official', { method: 'POST', body: '{}' }, OFFICIAL_SYNC_TIMEOUT_MS);
      if (res.status) renderStatus(res.status);
      showToast(res.message || '已上传官方余量');
      await refreshAll();
    } catch (err) {
      if (err?.tokenReloadTriggered) return;
      showToast(err?.message || '上传官方余量失败', true);
    } finally {
      state.syncingOfficial = false;
      if (cfgBtn) {
        cfgBtn.disabled = false;
        cfgBtn.textContent = cfgOrig;
      }
      if (boardBtn) {
        boardBtn.disabled = false;
        boardBtn.textContent = boardOrig;
      }
    }
  }

  function bindEvents() {
    // 顶部 2-Tab 分页切换（鼠标点击 + 左右方向键）
    const mainTabs = byId('main-tabs');
    if (mainTabs) {
      mainTabs.addEventListener('click', (e) => {
        const btn = e.target.closest('button[data-tab]');
        if (!btn) return;
        setActiveTab(btn.dataset.tab, { byUser: true });
      });
      mainTabs.addEventListener('keydown', (e) => {
        if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
        const nextTab = state.activeTab === TAB_DASHBOARD ? TAB_CONFIG : TAB_DASHBOARD;
        e.preventDefault();
        setActiveTab(nextTab, { byUser: true });
        const nextBtn = byId(nextTab === TAB_DASHBOARD ? 'tab-dashboard' : 'tab-config');
        nextBtn?.focus?.();
      });
    }

    // 未配置态「配额看板」引导按钮 → 跳转至「连接配置」Tab
    const goConfigBtn = byId('btn-go-config');
    if (goConfigBtn) {
      goConfigBtn.addEventListener('click', () => {
        setActiveTab(TAB_CONFIG, { byUser: true, focusInput: true });
      });
    }

    const codeEl = byId('input-carpool-code');
    codeEl.addEventListener('input', () => {
      const pos = codeEl.selectionStart;
      const norm = codeEl.value.toUpperCase().replace(/\s+/g, '');
      if (codeEl.value !== norm) {
        codeEl.value = norm;
        try {
          codeEl.setSelectionRange(pos, pos);
        } catch {
          // 忽略
        }
      }
    });

    // 通过按钮 click 与回车直接提交，避免缺少 allow-forms 的受限 iframe 拦截表单提交
    byId('btn-save-config').addEventListener('click', () => {
      handleSaveConfig().catch(() => {});
    });
    for (const inputId of ['input-server-url', 'input-carpool-code', 'input-email']) {
      const el = byId(inputId);
      if (el) {
        el.addEventListener('keydown', (e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            handleSaveConfig().catch(() => {});
          }
        });
      }
    }

    byId('btn-sync').addEventListener('click', async () => {
      const btn = byId('btn-sync');
      btn.disabled = true;
      btn.textContent = '同步中...';
      try {
        const res = await apiFetch('/api/sync', { method: 'POST', body: '{}' }, ACTION_TIMEOUT_MS);
        if (res.syncError) {
          showToast(`同步失败：${res.syncError}`, true);
        } else {
          showToast('扫描并同步完成');
        }
        await refreshAll();
      } catch (err) {
        if (err?.tokenReloadTriggered) return;
        const msg = err?.tokenReloadExhausted
          ? '本地访问令牌已失效，请关闭并重新打开插件窗口重试'
          : err?.message || '同步失败';
        showToast(msg, true);
        if (!state.lastStatusOk) {
          renderConnectionFailure(msg);
        }
      } finally {
        btn.disabled = false;
        btn.textContent = '立即同步';
      }
    });

    const fullDashboardBtn = byId('link-full-dashboard');
    if (fullDashboardBtn) {
      fullDashboardBtn.addEventListener('click', async () => {
        if (state.openingDashboard) return;
        state.openingDashboard = true;
        fullDashboardBtn.disabled = true;
        try {
          await apiFetch('/api/open-dashboard', { method: 'POST', body: '{}' }, ACTION_TIMEOUT_MS);
          showToast('已在默认浏览器打开完整看板');
        } catch (err) {
          if (err?.tokenReloadTriggered) return;
          const fallbackUrl = state.serverUrl || fullDashboardBtn.dataset.url || '';
          let opened = null;
          if (fallbackUrl && typeof window !== 'undefined' && typeof window.open === 'function') {
            try {
              opened = window.open(fallbackUrl, '_blank', 'noopener,noreferrer');
            } catch {
              opened = null;
            }
          }
          if (opened) {
            showToast('已在默认浏览器打开完整看板');
          } else {
            const detail = err?.message || '本地服务暂不可用';
            const hint = fallbackUrl ? `，请手动访问：${fallbackUrl}` : '';
            showToast(`无法自动打开完整看板（${detail}）${hint}`, true);
          }
        } finally {
          state.openingDashboard = false;
          fullDashboardBtn.disabled = false;
        }
      });
    }

    byId('btn-pause').addEventListener('click', async () => {
      const nextPaused = !state.paused;
      try {
        await apiFetch(
          '/api/pause',
          {
            method: 'POST',
            body: JSON.stringify({ paused: nextPaused }),
          },
          ACTION_TIMEOUT_MS,
        );
        showToast(nextPaused ? '已暂停上报（个人号模式）' : '已恢复拼车上报');
        await refreshAll();
      } catch (err) {
        if (err?.tokenReloadTriggered) return;
        showToast(err?.message || '切换暂停状态失败', true);
      }
    });

    for (const officialBtnId of ['btn-sync-official-config', 'btn-sync-official-board']) {
      const btn = byId(officialBtnId);
      if (btn) {
        btn.addEventListener('click', () => {
          handleSyncOfficialQuota().catch(() => {});
        });
      }
    }

    byId('btn-rescan').addEventListener('click', async () => {
      const btn = byId('btn-rescan');
      btn.disabled = true;
      btn.textContent = '重扫中...';
      try {
        const res = await apiFetch('/api/rescan', { method: 'POST', body: '{}' }, ACTION_TIMEOUT_MS);
        const inc = res.scanSummary?.usage_included ?? 0;
        const flt = res.scanSummary?.usage_filtered ?? 0;
        showToast(`重扫完成：已计入 ${inc} 笔，跳过他号 ${flt} 笔`);
        await refreshAll();
      } catch (err) {
        if (err?.tokenReloadTriggered) return;
        showToast(err?.message || '重扫失败', true);
      } finally {
        btn.disabled = false;
        btn.textContent = '重扫本机';
      }
    });

    byId('btn-disconnect').addEventListener('click', async () => {
      try {
        await apiFetch('/api/disconnect', { method: 'POST', body: '{}' }, ACTION_TIMEOUT_MS);
        state.formHydrated = false;
        clearTelegramBindBox();
        showToast('已退出当前车队，可重新填写拼车码上车');
        await refreshAll();
      } catch (err) {
        if (err?.tokenReloadTriggered) return;
        showToast(err?.message || '退出车队失败', true);
      }
    });

    bindTelegramEvents();

    byId('window-filter').addEventListener('click', (e) => {
      const btn = e.target.closest('button[data-window]');
      if (!btn) return;
      state.window = btn.dataset.window;
      document.querySelectorAll('#window-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
      refreshAll().catch(() => {});
    });

    byId('pool-filter').addEventListener('click', (e) => {
      const btn = e.target.closest('button[data-pool]');
      if (!btn) return;
      state.pool = btn.dataset.pool;
      document.querySelectorAll('#pool-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
      refreshAll().catch(() => {});
    });

    const displayModeToggle = byId('display-mode-toggle');
    if (displayModeToggle) {
      displayModeToggle.addEventListener('click', (e) => {
        const btn = e.target.closest('button[data-display-mode]');
        if (!btn) return;
        const nextMode = normalizeDisplayMode(btn.dataset.displayMode);
        if (nextMode === state.displayMode) return;
        state.displayMode = saveDisplayMode(nextMode);
        syncDisplayModeButtons(state.displayMode);
        if (state.lastDashboardResp) {
          renderDashboard(state.lastDashboardResp);
        }
      });
    }
  }

  const TG_DEEP_LINK_RE = /^https:\/\/t\.me\/[A-Za-z0-9_]{3,64}\?start=bind_[A-Za-z0-9_-]{8,64}$/;
  let tgDeepLinkCurrent = '';
  let tgManualCmdCurrent = '';

  function clearTelegramBindBox() {
    tgDeepLinkCurrent = '';
    tgManualCmdCurrent = '';
    byId('tg-bind-result')?.classList.add('hidden');
    byId('tg-deep-link-row')?.classList.add('hidden');
    const cmdEl = byId('tg-manual-cmd');
    if (cmdEl) cmdEl.textContent = '';
    const linkEl = byId('tg-deep-link-text');
    if (linkEl) linkEl.textContent = '';
  }

  function renderTelegramStatus(data) {
    const pill = byId('tg-status-pill');
    const unbindBtn = byId('btn-tg-unbind');
    const bindBtn = byId('btn-tg-bind');
    if (!data) return;
    const botEnabled = Boolean(data.bot_enabled);
    const bound = Boolean(data.bound);
    if (pill) {
      if (!botEnabled) {
        pill.className = 'badge badge-neutral';
        pill.textContent = '服务端未启用 Bot';
      } else if (bound) {
        pill.className = 'badge badge-ok';
        pill.textContent = `已绑定 · ${data.tg_user_id_mask || 'TG'}`;
      } else {
        pill.className = 'badge badge-warn';
        pill.textContent = '未绑定';
      }
    }
    if (unbindBtn) unbindBtn.classList.toggle('hidden', !bound);
    if (bindBtn) bindBtn.textContent = bound ? '重新生成绑定链接' : '生成绑定链接';
    const prefs = data.prefs || {};
    if (byId('tg-pref-alerts')) byId('tg-pref-alerts').checked = prefs.notify_alerts !== false;
    if (byId('tg-pref-digest')) byId('tg-pref-digest').checked = prefs.notify_digest !== false;
    if (byId('tg-pref-pool-low')) byId('tg-pref-pool-low').checked = prefs.notify_pool_low !== false;
  }

  async function refreshTelegramStatus() {
    if (!state.serverUrl) return;
    try {
      const data = await apiFetch('/api/telegram/status', { method: 'GET' }, STATUS_TIMEOUT_MS);
      renderTelegramStatus(data);
    } catch {
      // 未配置或老服务端不支持时静默忽略
    }
  }

  function bindTelegramEvents() {
    byId('btn-tg-refresh')?.addEventListener('click', async () => {
      try {
        const data = await apiFetch('/api/telegram/status', { method: 'GET' }, STATUS_TIMEOUT_MS);
        renderTelegramStatus(data);
        showToast('Telegram 绑定状态已刷新');
      } catch (err) {
        showToast(err?.message || '读取 Telegram 状态失败', true);
      }
    });

    byId('btn-tg-bind')?.addEventListener('click', async () => {
      const btn = byId('btn-tg-bind');
      if (btn) btn.disabled = true;
      try {
        const res = await apiFetch('/api/telegram/bind-token', { method: 'POST', body: '{}' }, ACTION_TIMEOUT_MS);
        tgManualCmdCurrent = res.manual_command || (res.bind_token ? `/bind ${res.bind_token}` : '');
        tgDeepLinkCurrent = res.deep_link && TG_DEEP_LINK_RE.test(res.deep_link) ? res.deep_link : '';
        if (byId('tg-manual-cmd')) byId('tg-manual-cmd').textContent = tgManualCmdCurrent;
        byId('tg-bind-result')?.classList.remove('hidden');
        if (tgDeepLinkCurrent) {
          if (byId('tg-deep-link-text')) byId('tg-deep-link-text').textContent = tgDeepLinkCurrent;
          byId('tg-deep-link-row')?.classList.remove('hidden');
        } else {
          byId('tg-deep-link-row')?.classList.add('hidden');
        }
        showToast('已生成一次性绑定码（10 分钟有效）');
      } catch (err) {
        showToast(err?.message || '生成绑定码失败', true);
      } finally {
        if (btn) btn.disabled = false;
      }
    });

    byId('btn-tg-copy-cmd')?.addEventListener('click', async () => {
      if (!tgManualCmdCurrent) return;
      try {
        await navigator.clipboard.writeText(tgManualCmdCurrent);
        showToast('已复制绑定指令');
      } catch {
        showToast('请手动选中复制');
      }
    });

    byId('btn-tg-open-link')?.addEventListener('click', async () => {
      if (!tgDeepLinkCurrent || !TG_DEEP_LINK_RE.test(tgDeepLinkCurrent)) return;
      try {
        await apiFetch(
          '/api/open-telegram-link',
          { method: 'POST', body: JSON.stringify({ url: tgDeepLinkCurrent }) },
          ACTION_TIMEOUT_MS,
        );
        showToast('已在系统浏览器打开 Telegram 绑定链接');
      } catch (err) {
        showToast(err?.message || '打开 Telegram 链接失败', true);
      }
    });

    byId('btn-tg-unbind')?.addEventListener('click', async () => {
      const btn = byId('btn-tg-unbind');
      if (btn) btn.disabled = true;
      try {
        await apiFetch('/api/telegram/bind', { method: 'DELETE' }, ACTION_TIMEOUT_MS);
        clearTelegramBindBox();
        showToast('已解除个人 Telegram 推送绑定');
        await refreshTelegramStatus();
      } catch (err) {
        showToast(err?.message || '解绑失败', true);
      } finally {
        if (btn) btn.disabled = false;
      }
    });

    for (const id of ['tg-pref-alerts', 'tg-pref-digest', 'tg-pref-pool-low']) {
      byId(id)?.addEventListener('change', async () => {
        try {
          const data = await apiFetch(
            '/api/telegram/prefs',
            {
              method: 'PUT',
              body: JSON.stringify({
                notify_alerts: Boolean(byId('tg-pref-alerts')?.checked),
                notify_digest: Boolean(byId('tg-pref-digest')?.checked),
                notify_pool_low: Boolean(byId('tg-pref-pool-low')?.checked),
              }),
            },
            ACTION_TIMEOUT_MS,
          );
          renderTelegramStatus(data);
          showToast('个人推送偏好已保存');
        } catch (err) {
          showToast(err?.message || '保存推送偏好失败', true);
        }
      });
    }
  }

  function init() {
    state.displayMode = loadDisplayMode();
    applyHostTheme(window.location?.search || '', document);
    bindEvents();
    syncDisplayModeButtons(state.displayMode);
    refreshAll({ retryOnConnectError: true })
      .then(() => refreshTelegramStatus())
      .catch(() => {});
    state.refreshTimer = setInterval(() => {
      if (!document.hidden) {
        refreshAll().catch(() => {});
      }
    }, 20000);
  }

  const exportedHelpers = {
    TOKEN_HEADER_NAME,
    TOKEN_META_NAME,
    TOKEN_RELOAD_PARAM,
    TOKEN_RELOAD_COOLDOWN_MS,
    TAB_DASHBOARD,
    TAB_CONFIG,
    DISPLAY_MODE_STORAGE_KEY,
    DISPLAY_MODE_REMAINING,
    DISPLAY_MODE_USED,
    resolveInitialTab,
    normalizeTab,
    normalizeDisplayMode,
    loadDisplayMode,
    saveDisplayMode,
    parseHostThemeParams,
    applyHostTheme,
    readAuthToken,
    buildSameOriginApiUrl,
    isInvalidTokenError,
    buildTokenReloadUrl,
    maybeAutoReloadOnInvalidToken,
    resolveMemberQuota,
    resolvePoolDisplayMetrics,
    resolveMemberDisplayMetrics,
    renderMemberCard,
    formatPoolMetaSummary,
  };

  if (typeof globalThis !== 'undefined') {
    globalThis.__agyQuotaMagpiePage = exportedHelpers;
  }

  if (typeof document !== 'undefined' && typeof window !== 'undefined' && document.getElementById) {
    applyHostTheme(window.location?.search || '', document);
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', init, { once: true });
    } else {
      init();
    }
  }
})();
