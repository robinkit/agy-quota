(function () {
  'use strict';

  const DEFAULT_SERVICE_PORT = 3498;
  const HEALTH_TIMEOUT_MS = 2500;
  const STATUS_TIMEOUT_MS = 8000;
  const ACTION_TIMEOUT_MS = 15000;
  const BRIDGE_READY_TIMEOUT_MS = 2000;
  const BRIDGE_OPTIONS_TIMEOUT_MS = 1500;

  const state = {
    window: '7d',
    pool: 'all',
    paused: false,
    formHydrated: false,
    hasCarpoolCode: false,
    refreshTimer: null,
    resolvedBase: null,
    resolvingBase: null,
    savingConfig: false,
    lastStatusOk: false,
  };

  function sleep(ms) {
    return new Promise((resolve) => setTimeout(resolve, ms));
  }

  function withTimeout(promise, ms, fallbackValue) {
    let timer;
    return Promise.race([
      Promise.resolve(promise).catch(() => fallbackValue),
      new Promise((resolve) => {
        timer = setTimeout(() => resolve(fallbackValue), ms);
      }),
    ]).finally(() => clearTimeout(timer));
  }

  function parsePortParam(raw) {
    if (raw === undefined || raw === null || raw === '') return null;
    const n = Number(raw);
    if (!Number.isInteger(n) || n < 1 || n > 65535) return null;
    return n;
  }

  function normalizeServiceBase(raw) {
    const s = String(raw ?? '').trim();
    if (!s) return '';
    return s.replace(/\/+$/, '');
  }

  /**
   * 校验显式传入的 serviceUrl / service 参数仅允许本机回环或 Magpie 站内代理路径。
   */
  function sanitizeExplicitService(raw) {
    const s = normalizeServiceBase(raw);
    if (!s) return '';
    if (s.startsWith('/_magpie/service/')) return s;
    try {
      const u = new URL(s);
      if (u.protocol !== 'http:' && u.protocol !== 'https:') return '';
      const host = u.hostname.toLowerCase();
      if (
        host === '127.0.0.1' ||
        host === 'localhost' ||
        host === '::1' ||
        host === '[::1]' ||
        host === 'wails.localhost' ||
        u.pathname.startsWith('/_magpie/service/')
      ) {
        return `${u.protocol}//${u.host}${u.pathname.replace(/\/+$/, '')}`;
      }
      return '';
    } catch {
      return '';
    }
  }

  async function fetchJsonWithTimeout(url, options = {}, timeoutMs = STATUS_TIMEOUT_MS, fetchFn = globalThis.fetch) {
    const controller = typeof AbortController === 'function' ? new AbortController() : null;
    const timer = controller ? setTimeout(() => controller.abort(), timeoutMs) : null;
    try {
      const resp = await fetchFn(url, {
        cache: 'no-store',
        ...options,
        signal: controller ? controller.signal : options.signal,
        headers: {
          Accept: 'application/json',
          ...(options.body !== undefined ? { 'Content-Type': 'application/json' } : {}),
          ...(options.headers || {}),
        },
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

  async function probeSameOriginHealth(fetchFn = globalThis.fetch) {
    try {
      const data = await fetchJsonWithTimeout('./api/health', { method: 'GET' }, HEALTH_TIMEOUT_MS, fetchFn);
      return Boolean(data && data.ok === true && data.id === 'agy-quota');
    } catch {
      return false;
    }
  }

  /**
   * 统一解析后端本地插件服务地址（兼容 Magpie WebView2 沙盒 iframe / magpie web 代理 / file:// / 任意本地端口 / 直连 3498）。
   * @param {{
   *   locationObj?: { protocol?: string, origin?: string, hostname?: string, pathname?: string, search?: string },
   *   magpieObj?: any,
   *   fetchFn?: typeof fetch,
   * }} [env]
   */
  async function resolveServiceBase(env = {}) {
    const loc = env.locationObj || (typeof window !== 'undefined' ? window.location : {});
    const magpieObj = env.magpieObj !== undefined ? env.magpieObj : typeof window !== 'undefined' ? window.magpie : null;
    const fetchFn = env.fetchFn || globalThis.fetch;

    const search = typeof loc?.search === 'string' ? loc.search : '';
    const params = new URLSearchParams(search);
    const queryPort = parsePortParam(params.get('port'));
    const queryService = sanitizeExplicitService(params.get('service') || params.get('serviceUrl') || '');

    // 1. 若存在 Magpie Bridge，先等待 ready（带 2s 超时保护，绝不挂起）
    if (magpieObj && magpieObj.ready) {
      await withTimeout(magpieObj.ready, BRIDGE_READY_TIMEOUT_MS, null);
    }

    // 2. magpie web 场景：宿主通过 magpie.service 给出代理基址（如 http://host/_magpie/service/agy-quota/）
    const bridgeService = sanitizeExplicitService(magpieObj?.service || '');
    if (bridgeService) {
      return bridgeService;
    }

    // 3. 查询参数显式指定了合法本机服务地址
    if (queryService) {
      return queryService;
    }

    // 4. 读取端口配置（优先级：Magpie options.port > URL ?port= > 默认 3498）
    let port = queryPort || DEFAULT_SERVICE_PORT;
    if (magpieObj && magpieObj.options && typeof magpieObj.options.get === 'function') {
      const opts = await withTimeout(magpieObj.options.get(), BRIDGE_OPTIONS_TIMEOUT_MS, null);
      const optPort = parsePortParam(opts?.port);
      if (optPort) {
        port = optPort;
      }
    }
    const loopbackBase = `http://127.0.0.1:${port}`;

    const protocol = String(loc?.protocol || '').toLowerCase();
    const origin = String(loc?.origin || '').toLowerCase();
    const hostname = String(loc?.hostname || '').toLowerCase();
    const pathname = String(loc?.pathname || '');

    // 5. Magpie 桌面端沙盒 iframe（opaque origin "null" / /_magpie/plugin/ / wails.localhost）或 file://
    const hostedOutsideService =
      Boolean(magpieObj) ||
      protocol === 'file:' ||
      origin === 'null' ||
      hostname === 'wails.localhost' ||
      pathname.includes('/_magpie/plugin/');

    if (hostedOutsideService) {
      return loopbackBase;
    }

    // 6. 普通 HTTP(S) 页面：先探测同源 ./api/health；若同源就是 agy-quota 服务则直连同源，否则自动回落 127.0.0.1:<port>
    if (protocol === 'http:' || protocol === 'https:') {
      const sameOriginOk = await probeSameOriginHealth(fetchFn);
      if (sameOriginOk) {
        return '.';
      }
    }

    return loopbackBase;
  }

  async function ensureApiBase(forceReprobe = false) {
    if (!forceReprobe && state.resolvedBase !== null) {
      return state.resolvedBase;
    }
    if (!forceReprobe && state.resolvingBase) {
      return state.resolvingBase;
    }
    state.resolvingBase = resolveServiceBase()
      .then((base) => {
        state.resolvedBase = base || `http://127.0.0.1:${DEFAULT_SERVICE_PORT}`;
        return state.resolvedBase;
      })
      .finally(() => {
        state.resolvingBase = null;
      });
    return state.resolvingBase;
  }

  async function apiFetch(pathname, options = {}, timeoutMs = STATUS_TIMEOUT_MS) {
    const base = await ensureApiBase(false);
    const url = `${base}${pathname}`;
    return fetchJsonWithTimeout(url, options, timeoutMs);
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

  function renderConnectionFailure(errMsg) {
    const base = state.resolvedBase || `http://127.0.0.1:${DEFAULT_SERVICE_PORT}`;
    const banner = byId('alert-banner');
    if (banner) {
      banner.className = 'banner banner-danger';
      banner.textContent = `无法连接本地插件服务（${base}）：${errMsg}。请确认 Magpie 中 AGY Quota 插件已启用后点击右上角「立即同步」重试。`;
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
  }

  function renderStatus(status) {
    state.lastStatusOk = true;
    const cfg = status.config || {};
    const auth = status.auth || {};
    const rt = status.runtime || {};
    const acct = status.accountStatus || {};
    const stats = status.syncStats || {};

    state.paused = Boolean(cfg.paused);
    state.hasCarpoolCode = Boolean(cfg.hasCarpoolCode);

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

    // 打开完整网页看板链接
    const fullLink = byId('link-full-dashboard');
    if (cfg.serverUrl) {
      fullLink.href = cfg.serverUrl;
      fullLink.classList.remove('hidden');
    } else {
      fullLink.classList.add('hidden');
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
      state.formHydrated = true;
    }

    byId('code-saved-hint').classList.toggle('hidden', !cfg.hasCarpoolCode);
    byId('btn-disconnect').classList.toggle('hidden', !auth.hasToken && !cfg.hasCarpoolCode);

    // 同步计数
    byId('stat-included').textContent = String(stats.included_usage ?? 0);
    byId('stat-synced').textContent = String(stats.synced_usage ?? 0);
    byId('stat-pending').textContent = String(stats.pending_usage ?? 0);
    byId('stat-filtered').textContent = String(stats.account_filtered_usage ?? 0);

    // 扫描与同步时间元信息
    const metaParts = [];
    if (rt.lastScanAt) metaParts.push(`扫描：${fmtRelativeTime(rt.lastScanAt)}`);
    if (rt.lastSyncAt) metaParts.push(`同步：${fmtRelativeTime(rt.lastSyncAt)}`);
    if (auth.tokenPrefix) metaParts.push(`凭据：${auth.tokenPrefix}`);
    byId('sync-meta-text').textContent = metaParts.join(' · ') || '等待首次扫描';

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
    if (status === 'over') return `<span class="badge badge-danger num">超均摊 ${fmtPct(pct)}</span>`;
    if (status === 'warn') return `<span class="badge badge-warn num">接近上限 ${fmtPct(pct)}</span>`;
    return `<span class="badge badge-ok num">健康 ${fmtPct(pct)}</span>`;
  }

  function renderMemberMatchBadge(m) {
    const st = m?.account_match_status || '';
    if (st === 'matched') return '<span class="badge badge-ok">已匹配</span>';
    if (st === 'mismatched') return '<span class="badge badge-warn">非拼车号</span>';
    if (st === 'paused') return '<span class="badge badge-warn">已暂停</span>';
    return '';
  }

  function renderMemberCard(m) {
    const fillCls = m.quota_status === 'over' ? 'fill-danger' : m.quota_status === 'warn' ? 'fill-warn' : 'fill-ok';
    const quotaBarWidth = Math.min(100, Math.max(0, Number(m.quota_usage_pct || 0)));
    const teamShareWidth = Math.min(100, Math.max(0, Number(m.team_share_pct || 0)));
    const benchPct = Math.min(96, Math.max(4, Number(m.share_pct || 25)));
    const emailDisplay = m.email || m.email_mask || '';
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
          <div class="member-cap num">个人配额 ${fmtUSD(m.quota_cap_usd)}</div>
        </div>
      </div>

      <div class="progress-wrap">
        <div class="progress-meta">
          <span>个人均摊配额进度</span>
          ${renderQuotaStatusBadge(m.quota_status, m.quota_usage_pct)}
        </div>
        <div class="progress-track">
          <div class="progress-fill ${fillCls}" style="width: ${quotaBarWidth}%"></div>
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

      <div class="model-chips">${modelsHTML}</div>
    </article>
  `;
  }

  function renderDashboard(resp) {
    const emptyEl = byId('empty-state');
    const contentEl = byId('dashboard-content');
    const metaEl = byId('dashboard-meta');

    if (!resp || !resp.configured || !resp.dashboard) {
      emptyEl.classList.remove('hidden');
      contentEl.classList.add('hidden');
      metaEl.textContent = '保存配置上车后自动拉取全队进度';
      return;
    }

    emptyEl.classList.add('hidden');
    contentEl.classList.remove('hidden');

    const d = resp.dashboard;
    const team = d.team || {};
    const pools = team.pools || {};
    const gPool = pools.gemini || {};
    const cPool = pools.claude_gpt || {};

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
      : team.cap_calibrated
        ? '实测校准'
        : '静态参考池';
    calBadge.className = anyOfficial || team.cap_calibrated ? 'badge badge-ok' : 'badge badge-neutral';

    byId('team-total-cost').textContent = fmtUSD(team.total_cost_usd);
    byId('team-cap-sub').textContent = `/ 参考 ${fmtUSD(team.pool_cap_usd)}`;
    byId('team-cap-label').textContent =
      state.pool === 'all' ? '全队已上报消耗（两池独立计额）' : team.cap_label || '总池子容量';
    byId('team-cap-pct').textContent =
      state.pool !== 'all' && team.official_available && team.official_remaining_pct !== undefined
        ? `剩余 ${fmtPct(team.official_remaining_pct)}`
        : fmtPct(team.usage_pct_of_cap);

    const teamPct =
      state.pool !== 'all' && team.official_available && team.official_used_pct !== undefined
        ? Math.min(100, Math.max(0, Number(team.official_used_pct || 0)))
        : Math.min(100, Math.max(0, Number(team.usage_pct_of_cap || 0)));
    const teamBar = byId('team-cap-bar');
    teamBar.style.width = `${teamPct}%`;
    teamBar.className = `progress-fill ${teamPct >= 95 ? 'fill-danger' : teamPct >= 80 ? 'fill-warn' : 'fill-primary'}`;

    const renderPoolRow = (poolData, valId, barId, metaId) => {
      const hasOfficial = Boolean(poolData.official_available && poolData.official_remaining_pct !== undefined);
      const remPct = Number(poolData.official_remaining_pct ?? 100);
      const usedPct = Number(poolData.official_used_pct ?? 0);
      const pct = hasOfficial
        ? Math.min(100, Math.max(0, usedPct))
        : Math.min(100, Math.max(0, Number(poolData.usage_pct_of_cap || 0)));
      byId(valId).textContent = hasOfficial
        ? `剩余 ${fmtPct(remPct)} · 已用 ${fmtPct(usedPct)}`
        : `${fmtUSD(poolData.cost_usd)} / 参考 ${fmtUSD(poolData.cap_usd)}`;
      byId(barId).style.width = `${pct}%`;

      const impliedTxt =
        poolData.implied_pool_usd && Number(poolData.implied_pool_usd) > 0
          ? `计算 ${fmtUSD(poolData.implied_pool_usd)}`
          : hasOfficial
            ? '计算 待≥1%'
            : '计算 待校准';
      const srcTxt = hasOfficial ? (poolData.quota_source === 'manual_official' ? ' · 手填' : ' · CLI') : '';
      const resetTxt = hasOfficial && poolData.official_reset_at ? ` · 重置 ${fmtResetShort(poolData.official_reset_at)}` : '';
      const poolMetaEl = byId(metaId);
      if (poolMetaEl) {
        poolMetaEl.textContent = `已报 ${fmtUSD(poolData.cost_usd)} · 参考 ${fmtUSD(poolData.cap_usd)} · ${impliedTxt}${resetTxt}${srcTxt}`;
      }
    };

    byId('team-events-badge').textContent = `${team.event_count ?? 0} 次调用`;
    renderPoolRow(gPool, 'pool-gemini-val', 'pool-gemini-bar', 'pool-gemini-meta');
    renderPoolRow(cPool, 'pool-claude-val', 'pool-claude-bar', 'pool-claude-meta');

    byId('team-members-badge').textContent = `${team.enabled_members ?? 0} 人启用`;
    byId('team-cache-hit').textContent = fmtPct(team.cache_hit_rate);
    byId('team-in-tokens').textContent = fmtTokens(team.input_tokens);
    byId('team-cache-tokens').textContent = fmtTokens(team.cache_read_tokens);
    byId('team-out-tokens').textContent = fmtTokens(team.output_tokens);

    const members = Array.isArray(d.members) ? d.members : [];
    byId('members-grid').innerHTML =
      members.length > 0
        ? members.map(renderMemberCard).join('')
        : '<div class="card empty-card" style="grid-column:1/-1">车队暂无成员用量记录</div>';
  }

  let refreshSeq = 0;

  async function refreshAll(opts = {}) {
    const seq = ++refreshSeq;
    const retryDelays = opts.retryOnConnectError ? [400, 800, 1500] : [];
    const qs = `window=${encodeURIComponent(state.window)}&pool=${encodeURIComponent(state.pool)}`;

    if (opts.forceReprobe) {
      await ensureApiBase(true);
    }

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
        if (attempt < retryDelays.length) {
          const detectedEl = byId('detected-email');
          if (detectedEl && !state.lastStatusOk) {
            detectedEl.textContent = '连接本地服务中...';
          }
          await sleep(retryDelays[attempt]);
          if (attempt === 1) {
            await ensureApiBase(true);
          }
        }
      }
    }

    if (seq !== refreshSeq) return;

    if (statusRes) {
      renderStatus(statusRes);
    } else {
      const msg = lastStatusErr?.message || '未知错误';
      renderConnectionFailure(msg);
      showToast(`读取插件状态失败：${msg}`, true);
      return;
    }

    try {
      const dashRes = await apiFetch(`/api/dashboard?${qs}`, { method: 'GET' }, ACTION_TIMEOUT_MS);
      if (seq !== refreshSeq) return;
      renderDashboard(dashRes);
    } catch (err) {
      if (seq !== refreshSeq) return;
      byId('dashboard-meta').textContent = `拉取看板失败：${err?.message || '未知错误'}`;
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
          body: JSON.stringify({ serverUrl, carpoolCode, email }),
        },
        ACTION_TIMEOUT_MS,
      );
      state.formHydrated = false;
      if (res.status) renderStatus(res.status);
      const cpName = res.join?.carpool_name || res.status?.auth?.carpoolName || '车队';
      showToast(`已成功连接「${cpName}」，后台静默上报已开启`);
      await refreshAll();
    } catch (err) {
      errEl.textContent = err?.message || '保存配置失败';
      errEl.classList.remove('hidden');
    } finally {
      state.savingConfig = false;
      btn.disabled = false;
      btn.textContent = '保存并上车';
    }
  }

  function bindEvents() {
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

    // 兼容 sandbox="allow-scripts"（无 allow-forms / form-action 'none'）：通过按钮 click 与回车直接提交
    byId('config-form').addEventListener('submit', (e) => {
      e.preventDefault();
      handleSaveConfig().catch(() => {});
    });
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

    // 沙盒 iframe 中外链走 Magpie bridge.open（无 bridge 时保留默认 _blank）
    byId('link-full-dashboard').addEventListener('click', (e) => {
      const href = e.currentTarget?.getAttribute('href') || '';
      if (window.magpie && typeof window.magpie.open === 'function' && /^https?:\/\//i.test(href)) {
        e.preventDefault();
        window.magpie.open(href).catch(() => {});
      }
    });

    byId('btn-sync').addEventListener('click', async () => {
      const btn = byId('btn-sync');
      btn.disabled = true;
      btn.textContent = '同步中...';
      try {
        await ensureApiBase(!state.lastStatusOk);
        const res = await apiFetch('/api/sync', { method: 'POST', body: '{}' }, ACTION_TIMEOUT_MS);
        if (res.syncError) {
          showToast(`同步失败：${res.syncError}`, true);
        } else {
          showToast('扫描并同步完成');
        }
        await refreshAll();
      } catch (err) {
        showToast(err?.message || '同步失败', true);
        if (!state.lastStatusOk) {
          renderConnectionFailure(err?.message || '同步失败');
        }
      } finally {
        btn.disabled = false;
        btn.textContent = '立即同步';
      }
    });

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
        showToast(err?.message || '切换暂停状态失败', true);
      }
    });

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
        showToast('已退出当前车队，可重新填写拼车码上车');
        await refreshAll();
      } catch (err) {
        showToast(err?.message || '退出车队失败', true);
      }
    });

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

    if (window.magpie && typeof window.magpie.onVisibility === 'function') {
      window.magpie.onVisibility((visible) => {
        if (visible) {
          refreshAll().catch(() => {});
        }
      });
    }
  }

  function init() {
    bindEvents();
    refreshAll({ retryOnConnectError: true }).catch(() => {});
    state.refreshTimer = setInterval(() => {
      const hostHidden = window.magpie && window.magpie.visible === false;
      if (!document.hidden && !hostHidden) {
        refreshAll().catch(() => {});
      }
    }, 20000);
  }

  const exportedHelpers = {
    DEFAULT_SERVICE_PORT,
    parsePortParam,
    normalizeServiceBase,
    sanitizeExplicitService,
    resolveServiceBase,
  };

  if (typeof globalThis !== 'undefined') {
    globalThis.__agyQuotaMagpiePage = exportedHelpers;
  }

  if (typeof document !== 'undefined' && typeof window !== 'undefined' && document.getElementById) {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', init, { once: true });
    } else {
      init();
    }
  }
})();
