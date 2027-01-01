import {
  apiFetch,
  escapeHTML,
  fmtPct,
  fmtRelativeTime,
  fmtTimeShort,
  fmtTokens,
  fmtUSD,
  loadDisplayMode,
  normalizeDisplayMode,
  poolBadgeClass,
  poolLabel,
  renderAccountMatchBadge,
  renderHeartbeatBadge,
  renderMemberCardHTML,
  saveDisplayMode,
  showToast,
} from '/static/js/utils.js?v=0.7.2';

const OWNER_PAGES = ['dashboard', 'members', 'pricing', 'telegram', 'carpool'];

const POOL_FORM_CONFIGS = [
  { pool: 'gemini', prefix: 'gemini', label: 'Gemini 池' },
  { pool: 'claude_gpt', prefix: 'claude', label: 'Claude & GPT 池' },
];

const state = {
  role: '',
  isOwner: false,
  isCaptain: false,
  canManageCarpool: false,
  member: null,
  carpool: null,
  carpools: [],
  carpoolMembers: [],
  adminMembers: [],
  adminPricing: [],
  adminPools: null,
  adminOverrides: [],
  adminRules: [],
  adminTelegram: null,
  adminAlerts: [],
  pools7dSummary: null,
  editingMemberId: null,
  revealedCode: '',
  revealedCodeCarpoolId: 0,
  activePage: 'dashboard',
  window: '7d',
  pool: 'all',
  displayMode: loadDisplayMode(),
  dashboard: null,
  confirmAction: null,
};

function syncDisplayModeUI() {
  const mode = normalizeDisplayMode(state.displayMode);
  state.displayMode = mode;
  document.querySelectorAll('#display-mode-toggle button[data-display-mode]').forEach((btn) => {
    const active = btn.dataset.displayMode === mode;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-selected', active ? 'true' : 'false');
  });
}

function byId(id) {
  return document.getElementById(id);
}

function on(id, event, fn) {
  const el = byId(id);
  if (!el) {
    console.warn(`[agy-quota] 缺少预期 DOM 节点 #${id}，已跳过 ${event} 绑定`);
    return null;
  }
  el.addEventListener(event, fn);
  return el;
}

function hideBootView() {
  byId('boot-view')?.classList.add('hidden');
}

function resolvePageFromHash() {
  const raw = String(window.location.hash || '').replace(/^#/, '').trim().toLowerCase();
  if (state.isOwner && OWNER_PAGES.includes(raw)) {
    return raw;
  }
  return 'dashboard';
}

function setUrlHash(page) {
  const targetHash = `#${page}`;
  if (window.location.hash !== targetHash) {
    try {
      window.history.replaceState(null, '', targetHash);
    } catch {
      window.location.hash = targetHash;
    }
  }
}

async function init() {
  let bindError = null;
  try {
    try {
      bindEvents();
    } catch (err) {
      bindError = err;
      console.error('[agy-quota] bindEvents 初始化异常:', err);
    }
    const me = await apiFetch('/api/auth/me');
    if (me.authenticated && me.carpool) {
      applyAuthState(me);
      state.activePage = resolvePageFromHash();
      showAppView();
      await loadActivePage(false);
    } else {
      showLoginView(bindError ? '部分页面控件初始化异常，若刚升级版本请按 Ctrl+F5 强制刷新' : '');
    }
  } catch (err) {
    console.error('[agy-quota] 页面初始化异常:', err);
    const msg = err?.status === 401
      ? ''
      : `页面初始化异常（${err?.message || '请稍后重试'}），若刚升级版本请按 Ctrl+F5 强制刷新`;
    showLoginView(msg);
  }
}

function applyAuthState(me) {
  state.role = me.role || '';
  state.isOwner = Boolean(me.is_owner);
  state.isCaptain = Boolean(me.is_captain);
  state.canManageCarpool = Boolean(me.can_manage_carpool && me.is_owner);
  state.member = me.member || null;
  state.carpool = me.carpool || null;
  state.carpools = Array.isArray(me.carpools) ? me.carpools : [];
  state.carpoolMembers = Array.isArray(me.carpool_members) ? me.carpool_members : [];
  if (!state.isOwner) {
    state.activePage = 'dashboard';
    state.editingMemberId = null;
  }
}

function showLoginView(errorMsg = '') {
  hideBootView();
  byId('login-view')?.classList.remove('hidden');
  byId('app-view')?.classList.add('hidden');
  byId('one-time-token-box')?.classList.add('hidden');
  const errEl = byId('login-error');
  if (errEl) {
    if (errorMsg) {
      errEl.textContent = errorMsg;
      errEl.classList.remove('hidden');
    } else {
      errEl.textContent = '';
      errEl.classList.add('hidden');
    }
  }
}

function showAppView() {
  hideBootView();
  byId('login-view')?.classList.add('hidden');
  byId('app-view')?.classList.remove('hidden');

  const hasMember = Boolean(state.member);
  byId('owner-nav-bar')?.classList.toggle('hidden', !state.isOwner);
  byId('btn-banner-pricing')?.classList.toggle('hidden', !state.isOwner);
  byId('btn-topbar-profile')?.classList.toggle('hidden', state.isOwner || !hasMember);
  byId('btn-topbar-owner-login')?.classList.toggle('hidden', state.isOwner);

  const cpName = state.carpool?.name || 'AGY 拼车额度监控';
  const cpTitleEl = byId('topbar-carpool-name');
  if (cpTitleEl) cpTitleEl.textContent = cpName;
  const roleBadge = byId('topbar-role-badge');
  if (roleBadge) {
    roleBadge.textContent = state.isOwner ? '站长' : hasMember ? '我的视角' : '全队总览';
    roleBadge.className = 'badge ' + (state.isOwner ? 'badge-claude' : hasMember ? 'badge-ok' : 'badge-gemini');
  }

  let who = '全队直看模式（可在顶栏点选自己邮箱）';
  if (state.isOwner) {
    who = '站长管理视角';
  } else if (state.member) {
    const emailPart = state.member.email ? ` (${state.member.email})` : '';
    who = `${state.member.name}${emailPart}`;
  }
  const userInfoEl = byId('topbar-user-info');
  if (userInfoEl) userInfoEl.textContent = `${who} · Google 家庭组 Ultra 20x 账本`;

  renderOwnerCarpoolSwitcher();
  renderOwnerNavMeta();
  renderIdentitySwitcher();
  renderIdentityArea();
  syncPrimaryNavUI();
}

function syncPrimaryNavUI() {
  const effectivePage = state.isOwner && OWNER_PAGES.includes(state.activePage) ? state.activePage : 'dashboard';
  state.activePage = effectivePage;

  for (const page of OWNER_PAGES) {
    const panel = byId(`page-${page}`);
    if (panel) {
      panel.classList.toggle('hidden', page !== effectivePage);
    }
    const tabBtn = byId(`nav-tab-${page}`);
    if (tabBtn) {
      const active = page === effectivePage;
      tabBtn.classList.toggle('active', active);
      tabBtn.setAttribute('aria-selected', active ? 'true' : 'false');
    }
  }
}

async function switchPage(page, { updateHash = true } = {}) {
  const target = state.isOwner && OWNER_PAGES.includes(page) ? page : 'dashboard';
  state.activePage = target;
  if (state.isOwner && updateHash) {
    setUrlHash(target);
  }
  syncPrimaryNavUI();
  await loadActivePage(false);
}

async function loadActivePage(showFeedback = false) {
  if (state.activePage === 'dashboard' || !state.isOwner) {
    await loadDashboard(showFeedback);
    return;
  }
  if (state.activePage === 'members') {
    await loadAdminMembers();
    if (showFeedback) showToast('成员列表已刷新');
    return;
  }
  if (state.activePage === 'pricing') {
    await Promise.all([loadDashboard(false), loadAdminMembers(), loadAdminPricing(), loadAdminPoolsData(), loadAdminRules()]);
    loadAdminPools();
    renderQuotaMatrix();
    if (showFeedback) showToast('池子、规则与模型单价已刷新');
    return;
  }
  if (state.activePage === 'telegram') {
    await Promise.all([loadAdminTelegram(), loadAdminMembers(), loadAdminAlerts()]);
    if (showFeedback) showToast('通知配置、成员推送与告警流水已刷新');
    return;
  }
  if (state.activePage === 'carpool') {
    await Promise.all([loadAdminCarpoolSettings(), loadOwnerCarpools()]);
    if (showFeedback) showToast('车队与安全配置已刷新');
  }
}

function renderOwnerNavMeta() {
  const metaEl = byId('owner-nav-meta');
  if (!metaEl || !state.isOwner || !state.carpool) return;
  const strict = state.carpool.strict_account_match !== false;
  const locked = Boolean(state.carpool.locked);
  metaEl.innerHTML =
    `<span class="badge ${locked ? 'badge-warn' : 'badge-ok'}"><span class="dot ${locked ? 'dot-warn' : 'dot-ok'}"></span>${locked ? '已手动锁车' : '开放上车'}</span>` +
    `<span class="badge badge-neutral">${strict ? '严格邮箱过滤' : '宽松过滤'}</span>`;

  const cntEl = byId('nav-members-count');
  if (cntEl) {
    const used = Number(state.carpool.used_seats ?? state.carpoolMembers?.length ?? 0);
    cntEl.textContent = String(used);
    cntEl.classList.toggle('hidden', used <= 0);
  }
}

function renderIdentitySwitcher() {
  const wrap = byId('identity-picker-wrap');
  const sel = byId('identity-switcher');
  if (!wrap || !sel) return;
  if (state.isOwner) {
    wrap.classList.add('hidden');
    return;
  }
  wrap.classList.remove('hidden');
  const currentId = state.member ? Number(state.member.id) : 0;
  const opts = ['<option value="0">仅查看全队（未选身份）</option>'];
  for (const m of state.carpoolMembers || []) {
    const label = m.name && m.email && m.name !== m.email
      ? `${m.name} (${m.email})`
      : (m.email || m.name || `成员 #${m.id}`);
    opts.push(`<option value="${m.id}" ${currentId === Number(m.id) ? 'selected' : ''}>${escapeHTML(label)}</option>`);
  }
  sel.innerHTML = opts.join('');
  sel.value = String(currentId);
}

function renderOwnerCarpoolSwitcher() {
  const sel = byId('owner-carpool-switcher');
  if (!sel) return;
  if (!state.isOwner || !state.carpools.length) {
    sel.classList.add('hidden');
    return;
  }
  sel.classList.remove('hidden');
  sel.innerHTML = state.carpools.map((cp) => `
    <option value="${cp.id}" ${state.carpool && cp.id === state.carpool.id ? 'selected' : ''}>
      ${escapeHTML(cp.name)}（${cp.used_seats}人）
    </option>
  `).join('');
}

function renderIdentityArea() {
  const memberBar = byId('member-identity-bar');
  if (!memberBar) return;

  if (state.isOwner || !state.member) {
    memberBar.classList.add('hidden');
    return;
  }

  memberBar.classList.remove('hidden');
  const nameEl = byId('identity-member-name');
  if (nameEl) nameEl.textContent = state.member.name || '成员';
  const emailEl = byId('identity-member-email');
  if (emailEl) {
    if (state.member.email) {
      emailEl.textContent = state.member.email;
      emailEl.classList.remove('hidden');
    } else {
      emailEl.classList.add('hidden');
    }
  }
  const devCount = Number(state.member.device_count || 1);
  const devEl = byId('identity-device-badge');
  if (devEl) devEl.textContent = `${devCount} 台设备`;
}

function normalizeCodeInput(raw) {
  return String(raw || '').toUpperCase().replace(/\s+/g, '');
}

function openProfileModal() {
  if (!state.member) return;
  byId('profile-error')?.classList.add('hidden');
  const input = byId('profile-nickname-input');
  if (input) input.value = state.member.name || '';
  byId('profile-modal')?.classList.remove('hidden');
  setTimeout(() => input?.focus(), 20);
}

function openOwnerLoginModal() {
  byId('modal-owner-login-error')?.classList.add('hidden');
  const input = byId('modal-owner-key-input');
  if (input) input.value = '';
  byId('owner-login-modal')?.classList.remove('hidden');
  setTimeout(() => input?.focus(), 20);
}

function openCreateCarpoolModal() {
  byId('create-carpool-error')?.classList.add('hidden');
  const input = byId('new-carpool-name');
  if (input) input.value = '';
  byId('create-carpool-modal')?.classList.remove('hidden');
  setTimeout(() => input?.focus(), 20);
}

function openConfirmModal({ title, desc, okText = '确认执行', danger = true, onConfirm }) {
  const titleEl = byId('confirm-modal-title');
  const descEl = byId('confirm-modal-desc');
  const okBtn = byId('confirm-modal-ok');
  if (titleEl) titleEl.textContent = title;
  if (descEl) descEl.textContent = desc;
  if (okBtn) {
    okBtn.textContent = okText;
    okBtn.className = danger ? 'btn btn-danger' : 'btn btn-warn';
    okBtn.disabled = false;
  }
  state.confirmAction = onConfirm;
  byId('confirm-modal')?.classList.remove('hidden');
}

function closeConfirmModal() {
  state.confirmAction = null;
  byId('confirm-modal')?.classList.add('hidden');
}

function revealOneTimeToken(title, token) {
  const titleEl = byId('one-time-token-title');
  const valEl = byId('one-time-token-value');
  if (titleEl) titleEl.textContent = title;
  if (valEl) valEl.textContent = token;
  byId('one-time-token-box')?.classList.remove('hidden');
  window.scrollTo({ top: 0, behavior: 'smooth' });
}

function resolveHeartbeatStatusLocal(lastHeartbeatAt) {
  if (!lastHeartbeatAt) return 'never';
  const t = Date.parse(lastHeartbeatAt);
  if (Number.isNaN(t)) return 'never';
  const diffMs = Date.now() - t;
  if (diffMs <= 5 * 60 * 1000) return 'online';
  if (diffMs <= 24 * 60 * 60 * 1000) return 'recent';
  return 'offline_warn';
}

function bindEvents() {
  // 自动归一化拼车码输入（去空格、转大写）
  const codeInput = on('carpool-code-input', 'input', () => {
    if (!codeInput) return;
    const pos = codeInput.selectionStart;
    const norm = normalizeCodeInput(codeInput.value);
    if (codeInput.value !== norm) {
      codeInput.value = norm;
      try {
        codeInput.setSelectionRange(pos, pos);
      } catch {}
    }
  });

  // 首屏：输入拼车码直接进入车队主页
  on('enter-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('login-error');
    const btn = byId('enter-submit');
    const code = normalizeCodeInput(codeInput?.value);
    errEl?.classList.add('hidden');
    if (btn) btn.disabled = true;
    try {
      await apiFetch('/api/carpool/enter', {
        method: 'POST',
        body: JSON.stringify({ code }),
      });
      if (codeInput) codeInput.value = '';
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      state.activePage = 'dashboard';
      showAppView();
      await loadDashboard();
      showToast(`已进入「${state.carpool.name}」`);
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    } finally {
      if (btn) btn.disabled = false;
    }
  });

  // 顶栏「我的身份」下拉切换自己邮箱（或切回仅查看全队）
  on('identity-switcher', 'change', async (e) => {
    const memberId = Number(e.target.value || 0);
    const sel = byId('identity-switcher');
    if (sel) sel.disabled = true;
    try {
      await apiFetch('/api/carpool/select-identity', {
        method: 'POST',
        body: JSON.stringify({ member_id: memberId }),
      });
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      showAppView();
      await loadDashboard();
      if (state.member) {
        showToast(`已切换为「${state.member.name}」（${state.member.email}）`);
      } else {
        showToast('已切换为仅查看全队模式');
      }
    } catch (err) {
      showToast(err.message, true);
      renderIdentitySwitcher();
    } finally {
      if (sel) sel.disabled = false;
    }
  });

  // 首屏折叠站长登录
  on('owner-login-form', 'submit', async (e) => {
    e.preventDefault();
    await handleOwnerLoginSubmit('owner-key-input', 'owner-login-error', 'owner-login-submit', false);
  });

  // 顶栏站长入口弹窗登录
  on('btn-topbar-owner-login', 'click', openOwnerLoginModal);
  on('modal-owner-login-form', 'submit', async (e) => {
    e.preventDefault();
    await handleOwnerLoginSubmit('modal-owner-key-input', 'modal-owner-login-error', 'modal-owner-login-submit', true);
  });

  // 一级主导航 Tab 切换（仅站长）
  on('primary-tabs', 'click', (e) => {
    const btn = e.target.closest('button[data-page]');
    if (!btn || !state.isOwner) return;
    switchPage(btn.dataset.page);
  });

  // URL hash 变更联动（支持浏览器前进/后退与直链）
  window.addEventListener('hashchange', () => {
    if (!state.isOwner) return;
    const next = resolvePageFromHash();
    if (next !== state.activePage) {
      switchPage(next, { updateHash: false });
    }
  });

  // 站长切换车队下拉框
  on('owner-carpool-switcher', 'change', async (e) => {
    const cpId = Number(e.target.value);
    if (!cpId) return;
    await switchOwnerCarpool(cpId);
  });

  // 修改自己昵称备注入口（顶部栏 + 身份条 + 自己成员卡片）
  on('btn-edit-self-profile', 'click', openProfileModal);
  on('btn-topbar-profile', 'click', openProfileModal);
  on('members-grid', 'click', (e) => {
    const btn = e.target.closest('button[data-edit-self-name]');
    if (btn) openProfileModal();
  });

  on('profile-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('profile-error');
    const btn = byId('profile-submit');
    const name = (byId('profile-nickname-input')?.value || '').trim();
    errEl?.classList.add('hidden');
    if (btn) btn.disabled = true;
    try {
      const res = await apiFetch('/api/member/profile', {
        method: 'PUT',
        body: JSON.stringify({ name }),
      });
      if (res.member) {
        state.member = res.member;
      }
      byId('profile-modal')?.classList.add('hidden');
      showAppView();
      await loadDashboard();
      showToast(`昵称备注已更新为「${state.member?.name || name}」`);
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    } finally {
      if (btn) btn.disabled = false;
    }
  });

  // 退出登录
  on('btn-logout', 'click', async () => {
    try {
      await apiFetch('/api/auth/logout', { method: 'POST' });
    } catch {}
    state.role = '';
    state.isOwner = false;
    state.isCaptain = false;
    state.canManageCarpool = false;
    state.member = null;
    state.carpool = null;
    state.carpools = [];
    state.activePage = 'dashboard';
    state.editingMemberId = null;
    try {
      window.history.replaceState(null, '', window.location.pathname);
    } catch {}
    showLoginView();
    showToast('已退出登录');
  });

  // 刷新当前一级页面
  on('btn-refresh', 'click', () => loadActivePage(true));

  // 时间窗口切换
  on('window-filter', 'click', (e) => {
    const btn = e.target.closest('button[data-window]');
    if (!btn) return;
    state.window = btn.dataset.window;
    document.querySelectorAll('#window-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
    loadDashboard();
  });

  // 池子筛选
  on('pool-filter', 'click', (e) => {
    const btn = e.target.closest('button[data-pool]');
    if (!btn) return;
    state.pool = btn.dataset.pool;
    document.querySelectorAll('#pool-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
    loadDashboard();
  });

  // 剩余 / 已用展示模式切换（带 localStorage 持久化，即时重绘共享池与个人额度条）
  syncDisplayModeUI();
  on('display-mode-toggle', 'click', (e) => {
    const btn = e.target.closest('button[data-display-mode]');
    if (!btn) return;
    const nextMode = normalizeDisplayMode(btn.dataset.displayMode);
    if (nextMode === state.displayMode) return;
    state.displayMode = saveDisplayMode(nextMode);
    syncDisplayModeUI();
    if (state.dashboard) {
      renderDashboard(state.dashboard);
    }
  });

  // 未配置单价提醒 → 直接跳转到一级「池子与费率」Tab
  on('btn-banner-pricing', 'click', () => {
    if (state.isOwner) switchPage('pricing');
  });

  // 通用弹窗关闭（含点遮罩关闭与 ESC 关闭）
  document.querySelectorAll('[data-close-modal]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const targetId = btn.dataset.closeModal;
      if (targetId === 'confirm-modal') {
        closeConfirmModal();
      } else {
        byId(targetId)?.classList.add('hidden');
      }
    });
  });

  on('confirm-modal-cancel', 'click', closeConfirmModal);
  on('confirm-modal-ok', 'click', async () => {
    const fn = state.confirmAction;
    if (!fn) {
      closeConfirmModal();
      return;
    }
    const okBtn = byId('confirm-modal-ok');
    if (okBtn) okBtn.disabled = true;
    try {
      await fn();
      closeConfirmModal();
    } catch (err) {
      showToast(err.message, true);
      if (okBtn) okBtn.disabled = false;
    }
  });

  // 手动填入官方剩余百分比弹窗
  const openOfficialManualModal = (prefPool, prefWindow) => {
    byId('om-error')?.classList.add('hidden');
    const poolSel = byId('om-pool');
    const winSel = byId('om-window');
    const pctInput = byId('om-remaining-pct');
    const resetInput = byId('om-reset-time');
    if (poolSel) {
      if (prefPool === 'gemini' || prefPool === 'claude_gpt') {
        poolSel.value = prefPool;
      } else if (state.pool === 'gemini' || state.pool === 'claude_gpt') {
        poolSel.value = state.pool;
      }
    }
    if (winSel) {
      if (prefWindow === '5h' || prefWindow === '7d') {
        winSel.value = prefWindow;
      } else if (state.window === '5h' || state.window === '7d') {
        winSel.value = state.window;
      } else {
        winSel.value = '7d';
      }
    }
    if (pctInput) pctInput.value = '';
    if (resetInput) resetInput.value = '';
    const resetWrap = byId('om-reset-cycle-wrap');
    const resetChk = byId('om-reset-cycle');
    if (resetWrap) resetWrap.classList.toggle('hidden', !state.isOwner);
    if (resetChk) resetChk.checked = false;
    byId('official-manual-modal')?.classList.remove('hidden');
    pctInput?.focus();
  };

  on('btn-topbar-official', 'click', () => openOfficialManualModal());

  on('summary-grid', 'click', (e) => {
    const btn = e.target.closest('button[data-open-manual-pool]');
    if (!btn) return;
    openOfficialManualModal(btn.dataset.openManualPool, state.window === '5h' ? '5h' : '7d');
  });

  on('official-manual-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('om-error');
    const submitBtn = byId('om-submit');
    errEl?.classList.add('hidden');
    const pool = byId('om-pool')?.value || 'gemini';
    const windowType = byId('om-window')?.value || '7d';
    const rawPct = (byId('om-remaining-pct')?.value || '').trim();
    const pctNum = Number(rawPct);
    if (rawPct === '' || !Number.isFinite(pctNum) || pctNum < 0 || pctNum > 100) {
      if (errEl) {
        errEl.textContent = '请输入 0 到 100 之间的有效数字';
        errEl.classList.remove('hidden');
      }
      return;
    }
    let resetTimeISO = '';
    const rawReset = (byId('om-reset-time')?.value || '').trim();
    if (rawReset) {
      const dt = new Date(rawReset);
      if (Number.isNaN(dt.getTime())) {
        if (errEl) {
          errEl.textContent = '重置时间格式无效';
          errEl.classList.remove('hidden');
        }
        return;
      }
      resetTimeISO = dt.toISOString();
    }
    if (submitBtn) submitBtn.disabled = true;
    try {
      const payload = {
        pool,
        window_type: windowType,
        remaining_pct: pctNum,
      };
      if (resetTimeISO) payload.reset_time = resetTimeISO;
      if (state.isOwner && state.carpool?.id) payload.carpool_id = state.carpool.id;
      if (state.isOwner && byId('om-reset-cycle')?.checked) payload.reset_cycle = true;
      await apiFetch('/api/official-quotas/manual', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      byId('official-manual-modal')?.classList.add('hidden');
      showToast(`已保存 ${poolLabel(pool)}（${windowType === '5h' ? '5 小时' : '7 天周池'}）官方剩余 ${pctNum.toFixed(1)}%`);
      await loadDashboard();
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  });

  // 一次性凭据复制与收起
  on('btn-copy-token', 'click', async () => {
    const val = byId('one-time-token-value')?.textContent || '';
    try {
      await navigator.clipboard.writeText(val);
      showToast('已复制到剪贴板');
    } catch {
      showToast('请手动选中上方内容复制');
    }
  });
  on('btn-dismiss-token', 'click', () => {
    byId('one-time-token-box')?.classList.add('hidden');
  });

  // === 成员管理 Tab 事件 ===
  on('add-member-form', 'submit', async (e) => {
    e.preventDefault();
    try {
      const emailInput = byId('new-member-email');
      const nameInput = byId('new-member-name');
      const res = await apiFetch('/api/admin/members', {
        method: 'POST',
        body: JSON.stringify({
          email: (emailInput?.value || '').trim(),
          name: (nameInput?.value || '').trim(),
          share_weight: Number(byId('new-member-weight')?.value || 1),
          role: byId('new-member-role')?.value || 'member',
        }),
      });
      if (emailInput) emailInput.value = '';
      if (nameInput) nameInput.value = '';
      showToast(`已新增成员「${res.member.name}」（${res.member.email}）`);
      await Promise.all([loadAdminMembers(), loadOwnerCarpools()]);
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 成员列表事件委托（行内编辑 / 启用禁用 / 吊销设备 / 移出成员）
  on('admin-members-list', 'click', async (e) => {
    const btn = e.target.closest('button[data-act]');
    if (!btn) return;
    const id = Number(btn.dataset.id);
    const m = state.adminMembers.find((x) => Number(x.id) === id);
    if (!m) return;

    const act = btn.dataset.act;
    if (act === 'open-edit') {
      state.editingMemberId = state.editingMemberId === id ? null : id;
      renderAdminMembersList();
      return;
    }
    if (act === 'cancel-edit') {
      state.editingMemberId = null;
      renderAdminMembersList();
      return;
    }
    if (act === 'devices') {
      await openDevicesModal(m);
      return;
    }
    if (act === 'adjust-usage') {
      await openUsageAdjustModal(m);
      return;
    }
    if (act === 'tg-bind-token') {
      await openMemberTGBindModal(m);
      return;
    }
    if (act === 'toggle-member') {
      try {
        await apiFetch(`/api/admin/members/${m.id}`, {
          method: 'PUT',
          body: JSON.stringify({
            email: m.email,
            name: m.name,
            role: m.role,
            share_weight: m.share_weight,
            enabled: !m.enabled,
          }),
        });
        showToast(`已${m.enabled ? '禁用并清空全部设备凭据：' : '启用 '}${m.name}`);
        await Promise.all([loadAdminMembers(), loadOwnerCarpools()]);
      } catch (err) {
        showToast(err.message, true);
      }
      return;
    }
    if (act === 'reset-token') {
      openConfirmModal({
        title: `吊销「${m.name}」的全部设备凭据`,
        desc: `确认吊销并重置「${m.name}」（${m.email || '未填邮箱'}）名下的全部设备凭据？其所有已绑定设备的 Token 将立即失效，需重新用拼车码+邮箱自动上车。`,
        okText: '确认吊销',
        danger: false,
        onConfirm: async () => {
          const r = await apiFetch(`/api/admin/members/${m.id}/reset-token`, { method: 'POST', body: '{}' });
          revealOneTimeToken(
            `「${r.member.name}」的新设备 Token（原有全部设备已下线，重填拼车码+邮箱可自动重新绑定）`,
            r.device_token || r.token,
          );
          await loadAdminMembers();
          showToast(`已吊销并重置「${r.member.name}」的设备凭据`);
        },
      });
      return;
    }
    if (act === 'delete-member') {
      openConfirmModal({
        title: `移出成员「${m.name}」`,
        desc: `确认将「${m.name}」（${m.email || '未填邮箱'}）移出当前车队？其全部设备凭据与历史记录将被永久删除，此操作不可恢复。`,
        okText: '确认移出',
        danger: true,
        onConfirm: async () => {
          await apiFetch(`/api/admin/members/${m.id}`, { method: 'DELETE' });
          if (state.editingMemberId === m.id) state.editingMemberId = null;
          await Promise.all([loadAdminMembers(), loadOwnerCarpools()]);
          showToast(`已移出成员 ${m.name}`);
        },
      });
    }
  });

  on('admin-members-list', 'submit', async (e) => {
    const form = e.target.closest('form[data-edit-member-form]');
    if (!form) return;
    e.preventDefault();
    const id = Number(form.dataset.editMemberForm);
    const m = state.adminMembers.find((x) => Number(x.id) === id);
    if (!m) return;

    const name = (form.querySelector('[name="name"]')?.value || '').trim();
    const email = (form.querySelector('[name="email"]')?.value || '').trim();
    const note = (form.querySelector('[name="note"]')?.value || '').trim();
    const tgUserId = (form.querySelector('[name="tg_user_id"]')?.value || '').trim();
    const rawGemPct = (form.querySelector('[name="share_gemini_pct"]')?.value || '').trim();
    const raw3pPct = (form.querySelector('[name="share_3p_pct"]')?.value || '').trim();
    const shareGeminiPct = rawGemPct === '' ? -1 : Number(rawGemPct);
    const share3pPct = raw3pPct === '' ? -1 : Number(raw3pPct);
    const shareWeight = Number(form.querySelector('[name="share_weight"]')?.value || m.share_weight);
    const role = form.querySelector('[name="role"]')?.value || m.role;

    try {
      await apiFetch(`/api/admin/members/${m.id}`, {
        method: 'PUT',
        body: JSON.stringify({
          email,
          name,
          note,
          tg_user_id: tgUserId,
          share_gemini_pct: Number.isFinite(shareGeminiPct) ? shareGeminiPct : -1,
          share_3p_pct: Number.isFinite(share3pPct) ? share3pPct : -1,
          role,
          share_weight: Number.isFinite(shareWeight) && shareWeight > 0 ? shareWeight : 1.0,
          enabled: m.enabled,
        }),
      });
      state.editingMemberId = null;
      await loadAdminMembers();
      showToast(`已更新成员「${name || m.name}」信息`);
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // === 池子与费率 Tab 事件 ===
  on('pools-settings-form', 'submit', saveAllPoolSettings);

  for (const { prefix } of POOL_FORM_CONFIGS) {
    on(`override-${prefix}-input`, 'input', () => syncPoolOverrideClearBtn(prefix));
    on(`override-${prefix}-input`, 'change', () => syncPoolOverrideClearBtn(prefix));
  }

  document.querySelectorAll('button[data-override-now]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const pool = btn.dataset.overrideNow;
      const prefix = pool === 'gemini' ? 'gemini' : 'claude';
      const input = byId(`override-${prefix}-input`);
      if (!input) return;
      input.value = nowToDatetimeLocal();
      syncPoolOverrideClearBtn(prefix);
      input.focus();
      showToast(`已为 ${poolLabel(pool)}填入当前本地时间，点击「保存双池配置」生效`);
    });
  });

  document.querySelectorAll('button[data-override-clear]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const pool = btn.dataset.overrideClear;
      const prefix = pool === 'gemini' ? 'gemini' : 'claude';
      const input = byId(`override-${prefix}-input`);
      if (!input) return;
      input.value = '';
      syncPoolOverrideClearBtn(prefix);
      showToast(`已清空 ${poolLabel(pool)}本周期起算时间，点击「保存双池配置」恢复默认`);
    });
  });

  on('upsert-pricing-form', 'submit', async (e) => {
    e.preventDefault();
    try {
      const editId = (byId('price-edit-id')?.value || '').trim();
      const body = {
        model_pattern: (byId('price-pattern')?.value || '').trim(),
        match_type: byId('price-match-type')?.value || 'prefix',
        pool: byId('price-pool')?.value,
        input_price: Number(byId('price-in')?.value),
        cache_read_price: Number(byId('price-cache')?.value),
        output_price: Number(byId('price-out')?.value),
        note: (byId('price-note')?.value || '').trim(),
        enabled: Boolean(byId('price-enabled')?.checked),
      };
      if (editId) {
        await apiFetch(`/api/admin/pricing/${editId}`, { method: 'PUT', body: JSON.stringify(body) });
      } else {
        await apiFetch('/api/admin/pricing', { method: 'POST', body: JSON.stringify(body) });
      }
      resetPricingForm();
      showToast('模型单价已保存，历史与实时统计已按新单价重算');
      await loadAdminPricing();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  on('btn-cancel-price-edit', 'click', resetPricingForm);
  on('btn-test-pricing-match', 'click', runPricingMatchTest);
  on('pricing-test-input', 'keydown', (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      runPricingMatchTest();
    }
  });

  on('admin-pricing-tbody', 'click', (e) => {
    const fillBtn = e.target.closest('button[data-fill-price]');
    if (fillBtn) {
      const p = state.adminPricing.find((x) => String(x.id) === fillBtn.dataset.fillPrice);
      if (!p) return;
      if (byId('price-edit-id')) byId('price-edit-id').value = String(p.id);
      byId('price-pattern').value = p.model_pattern;
      if (byId('price-match-type')) byId('price-match-type').value = p.match_type === 'exact' ? 'exact' : 'prefix';
      byId('price-pool').value = p.pool;
      byId('price-in').value = p.input_price;
      byId('price-cache').value = p.cache_read_price;
      byId('price-out').value = p.output_price;
      byId('price-note').value = p.note || '';
      if (byId('price-enabled')) byId('price-enabled').checked = p.enabled !== false;
      byId('btn-cancel-price-edit')?.classList.remove('hidden');
      if (byId('btn-save-price')) byId('btn-save-price').textContent = '更新单价';
      byId('price-pattern')?.focus();
      return;
    }
    const delBtn = e.target.closest('button[data-del-price]');
    if (delBtn) {
      const p = state.adminPricing.find((x) => String(x.id) === delBtn.dataset.delPrice);
      openConfirmModal({
        title: `删除模型单价「${p?.model_pattern || ''}」`,
        desc: '确认删除该模型单价规则？删除后命中该模型的调用将按其他前缀或兜底单价重算。',
        okText: '确认删除',
        danger: true,
        onConfirm: async () => {
          await apiFetch(`/api/admin/pricing/${delBtn.dataset.delPrice}`, { method: 'DELETE' });
          await loadAdminPricing();
          showToast('已删除模型单价规则');
        },
      });
    }
  });

  // 清除历史学习容量 / 周期归零 / 撤销归零
  document.querySelectorAll('button[data-clear-calib]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const pool = btn.dataset.clearCalib;
      try {
        await apiFetch(`/api/admin/pools/${pool}/calibrated-cap`, { method: 'DELETE' });
        await Promise.all([loadAdminPoolsData(), loadDashboard(false)]);
        loadAdminPools();
        showToast(`已清除 ${poolLabel(pool)} 的历史实测容量学习值`);
      } catch (err) {
        showToast(err.message, true);
      }
    });
  });

  document.querySelectorAll('button[data-reset-cycle]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const pool = btn.dataset.resetCycle;
      const win = btn.dataset.resetWin || '7d';
      openConfirmModal({
        title: `归零 ${poolLabel(pool)}（${win}）本周期统计`,
        desc: '确认将该池本周期统计起点归零至当前时刻？历史流水完整保留，仅重新起算本周期用量。',
        okText: '确认归零',
        danger: false,
        onConfirm: async () => {
          await apiFetch(`/api/admin/pools/${pool}/reset-cycle`, {
            method: 'POST',
            body: JSON.stringify({ window: win }),
          });
          await Promise.all([loadAdminPoolsData(), loadDashboard(false)]);
          loadAdminPools();
          showToast(`已归零 ${poolLabel(pool)}（${win}）本周期统计`);
        },
      });
    });
  });

  document.querySelectorAll('button[data-clear-reset-cycle]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const pool = btn.dataset.clearResetCycle;
      const win = btn.dataset.resetWin || '7d';
      try {
        await apiFetch(`/api/admin/pools/${pool}/reset-cycle?window=${encodeURIComponent(win)}`, { method: 'DELETE' });
        await Promise.all([loadAdminPoolsData(), loadDashboard(false)]);
        loadAdminPools();
        showToast(`已撤销 ${poolLabel(pool)}（${win}）的手动归零`);
      } catch (err) {
        showToast(err.message, true);
      }
    });
  });

  // 成员百分比覆写矩阵保存
  on('quota-matrix-tbody', 'click', async (e) => {
    const btn = e.target.closest('button[data-save-matrix-member]');
    if (!btn) return;
    const memberId = Number(btn.dataset.saveMatrixMember);
    const tr = btn.closest('tr');
    if (!tr || !memberId) return;
    const overrides = [];
    tr.querySelectorAll('input[data-ov-pool][data-ov-win]').forEach((inp) => {
      const raw = String(inp.value || '').trim();
      if (raw === '') return;
      const val = Number(raw);
      if (Number.isFinite(val) && val >= 0 && val <= 100) {
        overrides.push({
          pool: inp.dataset.ovPool,
          window_key: inp.dataset.ovWin,
          quota_pct: val,
        });
      }
    });
    btn.disabled = true;
    try {
      await apiFetch(`/api/admin/members/${memberId}/quotas`, {
        method: 'PUT',
        body: JSON.stringify({ overrides }),
      });
      await loadAdminPoolsData();
      renderQuotaMatrix();
      showToast('已保存该成员分窗百分比覆写');
    } catch (err) {
      showToast(err.message, true);
    } finally {
      btn.disabled = false;
    }
  });

  // 自定义风控规则
  on('btn-open-rule-modal', 'click', () => openRuleModal(null));
  on('rule-window-type', 'change', () => {
    const wt = byId('rule-window-type')?.value;
    const secInput = byId('rule-window-seconds');
    if (secInput) secInput.disabled = wt === 'calendar_day';
  });
  on('rule-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('rule-error');
    const submitBtn = byId('rule-submit');
    errEl?.classList.add('hidden');
    const id = (byId('rule-id')?.value || '').trim();
    const payload = {
      name: (byId('rule-name')?.value || '').trim(),
      member_id: Number(byId('rule-member')?.value || 0),
      pool: byId('rule-pool')?.value || 'claude_gpt',
      window_type: byId('rule-window-type')?.value || 'calendar_day',
      window_seconds: Number(byId('rule-window-seconds')?.value || 86400),
      basis: byId('rule-basis')?.value || 'member_quota',
      reference_window: byId('rule-ref-window')?.value || '7d',
      warn_pct: Number(byId('rule-warn-pct')?.value || 80),
      limit_pct: Number(byId('rule-limit-pct')?.value || 100),
      cooldown_minutes: Number(byId('rule-cooldown')?.value || 60),
      enabled: Boolean(byId('rule-enabled')?.checked),
    };
    if (submitBtn) submitBtn.disabled = true;
    try {
      if (id) {
        await apiFetch(`/api/admin/rules/${id}`, { method: 'PUT', body: JSON.stringify(payload) });
        showToast('风控规则已更新');
      } else {
        await apiFetch('/api/admin/rules', { method: 'POST', body: JSON.stringify(payload) });
        showToast('风控规则已新增');
      }
      byId('rule-modal')?.classList.add('hidden');
      await loadAdminRules();
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  });

  on('admin-rules-tbody', 'click', (e) => {
    const editBtn = e.target.closest('button[data-edit-rule]');
    if (editBtn) {
      const r = state.adminRules.find((x) => String(x.id) === editBtn.dataset.editRule);
      if (r) openRuleModal(r);
      return;
    }
    const delBtn = e.target.closest('button[data-del-rule]');
    if (delBtn) {
      const r = state.adminRules.find((x) => String(x.id) === delBtn.dataset.delRule);
      openConfirmModal({
        title: `删除风控规则「${r?.name || ''}」`,
        desc: '确认删除该自定义限制规则？',
        okText: '确认删除',
        danger: true,
        onConfirm: async () => {
          await apiFetch(`/api/admin/rules/${delBtn.dataset.delRule}`, { method: 'DELETE' });
          await loadAdminRules();
          showToast('已删除风控规则');
        },
      });
    }
  });

  // 成员用量校准弹窗事件
  on('adj-mode', 'change', syncUsageAdjModeLabel);
  on('usage-adjust-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('adj-error');
    const submitBtn = byId('adj-submit');
    errEl?.classList.add('hidden');
    const memberId = Number(byId('adj-member-id')?.value || 0);
    const pool = byId('adj-pool')?.value || 'gemini';
    const windowKey = byId('adj-window')?.value || '7d';
    const mode = byId('adj-mode')?.value || 'set_total';
    const amt = Number(byId('adj-amount')?.value);
    const note = (byId('adj-note')?.value || '').trim();
    if (!Number.isFinite(amt)) {
      if (errEl) {
        errEl.textContent = '请输入有效金额';
        errEl.classList.remove('hidden');
      }
      return;
    }
    const body = { pool, window_key: windowKey, mode, note };
    if (mode === 'set_total') body.target_usd = amt;
    else body.amount_usd = amt;
    if (submitBtn) submitBtn.disabled = true;
    try {
      await apiFetch(`/api/admin/members/${memberId}/usage-adjustments`, {
        method: 'POST',
        body: JSON.stringify(body),
      });
      if (byId('adj-amount')) byId('adj-amount').value = '';
      if (byId('adj-note')) byId('adj-note').value = '';
      showToast('用量校准记录已写入');
      const m = state.adminMembers.find((x) => Number(x.id) === memberId);
      if (m) await openUsageAdjustModal(m);
      await loadDashboard(false);
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    } finally {
      if (submitBtn) submitBtn.disabled = false;
    }
  });

  on('adj-history-list', 'click', async (e) => {
    const delBtn = e.target.closest('button[data-del-adj]');
    if (!delBtn) return;
    const adjId = Number(delBtn.dataset.delAdj);
    const memberId = Number(byId('adj-member-id')?.value || 0);
    delBtn.disabled = true;
    try {
      await apiFetch(`/api/admin/usage-adjustments/${adjId}`, { method: 'DELETE' });
      showToast('已撤销该条校准记录');
      const m = state.adminMembers.find((x) => Number(x.id) === memberId);
      if (m) await openUsageAdjustModal(m);
      await loadDashboard(false);
    } catch (err) {
      showToast(err.message, true);
      delBtn.disabled = false;
    }
  });

  // 成员设备弹窗单设备踢出
  on('devices-modal-body', 'click', async (e) => {
    const btn = e.target.closest('button[data-del-device]');
    if (!btn) return;
    const memberId = Number(btn.dataset.memberId);
    const tokenId = Number(btn.dataset.delDevice);
    btn.disabled = true;
    try {
      await apiFetch(`/api/admin/members/${memberId}/devices/${tokenId}`, { method: 'DELETE' });
      showToast('已踢出该设备');
      const m = state.adminMembers.find((x) => Number(x.id) === memberId);
      if (m) await openDevicesModal(m);
      await loadAdminMembers();
    } catch (err) {
      showToast(err.message, true);
      btn.disabled = false;
    }
  });

  // === 通知与告警 Tab 事件 ===
  on('tg-config-form', 'submit', saveTelegramConfig);
  on('btn-apply-tg-mute', 'click', () => applyTelegramMute());
  on('btn-clear-tg-mute', 'click', () => applyTelegramMute('off'));
  on('tg-allow-code-bind', 'change', saveAllowMemberCodeBindToggle);
  on('tg-members-tbody', 'change', handleAdminMemberTGPrefToggle);
  on('tg-members-tbody', 'click', handleAdminMemberTGActionClick);
  on('btn-tg-test', 'click', async () => {
    const btn = byId('btn-tg-test');
    if (btn) btn.disabled = true;
    try {
      await apiFetch('/api/admin/telegram/test', { method: 'POST', body: '{}' });
      showToast('Telegram 测试消息发送成功');
    } catch (err) {
      showToast(err.message, true);
    } finally {
      if (btn) btn.disabled = false;
    }
  });
  on('btn-tg-digest', 'click', async () => {
    const btn = byId('btn-tg-digest');
    if (btn) btn.disabled = true;
    try {
      await apiFetch('/api/admin/telegram/digest', { method: 'POST', body: '{}' });
      showToast('已触发发送今日汇总简报');
      await loadAdminAlerts();
    } catch (err) {
      showToast(err.message, true);
    } finally {
      if (btn) btn.disabled = false;
    }
  });

  // === 车队与安全 Tab 事件 ===
  on('plan-preset-chips', 'click', (e) => {
    const btn = e.target.closest('button[data-plan-preset]');
    if (!btn) return;
    const input = byId('setting-carpool-plan-name');
    if (input) input.value = btn.dataset.planPreset || '';
  });

  on('btn-reveal-code', 'click', toggleRevealCarpoolCode);
  on('btn-copy-revealed-code', 'click', copyCarpoolCode);

  on('carpool-settings-form', 'submit', async (e) => {
    e.preventDefault();
    try {
      const name = (byId('setting-carpool-name')?.value || '').trim();
      const planName = (byId('setting-carpool-plan-name')?.value || '').trim();
      const strict = Boolean(byId('setting-strict-match')?.checked);
      const res = await apiFetch('/api/carpool/settings', {
        method: 'PUT',
        body: JSON.stringify({ name, plan_name: planName, strict_account_match: strict }),
      });
      if (res.carpool) state.carpool = res.carpool;
      renderCarpoolMgmtPage();
      showAppView();
      await loadOwnerCarpools();
      showToast('车队设置已保存，在线采集器 15 秒内自动同步');
    } catch (err) {
      showToast(err.message, true);
    }
  });

  on('btn-toggle-lock', 'click', async () => {
    const currentlyLocked = Boolean(state.carpool?.locked);
    try {
      const res = await apiFetch('/api/carpool/lock', {
        method: 'POST',
        body: JSON.stringify({ locked: !currentlyLocked }),
      });
      state.carpool = res.carpool;
      renderCarpoolMgmtPage();
      renderOwnerNavMeta();
      await loadOwnerCarpools();
      showToast(res.carpool.locked ? '已手动锁车，暂停新成员与新设备绑定' : '已解除手动锁车，恢复自由绑定');
    } catch (err) {
      showToast(err.message, true);
    }
  });

  on('btn-rotate-code', 'click', () => {
    openConfirmModal({
      title: '轮换当前车队拼车码',
      desc: `确认轮换「${state.carpool?.name || '当前车队'}」的拼车码？旧拼车码将立即作废（已绑定设备的凭据不受影响，新成员与新设备需使用新拼车码）。`,
      okText: '确认轮换',
      danger: false,
      onConfirm: async () => {
        const res = await apiFetch('/api/carpool/rotate-code', { method: 'POST', body: '{}' });
        state.carpool = res.carpool;
        renderCarpoolMgmtPage();
        revealOneTimeToken(`「${res.carpool.name}」的新拼车码（仅展示一次，旧码已失效）`, res.carpool_code);
        await loadOwnerCarpools();
        showToast('已生成新拼车码');
      },
    });
  });

  on('btn-open-create-carpool', 'click', openCreateCarpoolModal);

  on('create-carpool-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('create-carpool-error');
    const btn = byId('create-carpool-submit');
    errEl?.classList.add('hidden');
    if (btn) btn.disabled = true;
    try {
      const input = byId('new-carpool-name');
      const name = (input?.value || '').trim();
      const res = await apiFetch('/api/owner/carpools', {
        method: 'POST',
        body: JSON.stringify({ name, max_seats: 0 }),
      });
      if (input) input.value = '';
      byId('create-carpool-modal')?.classList.add('hidden');
      revealOneTimeToken(`新车队「${res.carpool.name}」的拼车码（仅展示一次，请发给家庭组成员）`, res.carpool_code);
      await loadOwnerCarpools();
      showToast(`已创建新车队「${res.carpool.name}」`);
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    } finally {
      if (btn) btn.disabled = false;
    }
  });

  on('owner-carpools-list', 'click', (e) => {
    const switchBtn = e.target.closest('button[data-switch-cp]');
    if (switchBtn) {
      switchOwnerCarpool(Number(switchBtn.dataset.switchCp));
      return;
    }
    const delBtn = e.target.closest('button[data-del-cp]');
    if (delBtn) {
      const cp = state.carpools.find((c) => String(c.id) === delBtn.dataset.delCp);
      openConfirmModal({
        title: `删除车队「${cp?.name || ''}」`,
        desc: `确认永久删除车队「${cp?.name || ''}」及其全部成员、设备凭据与用量记录？此操作不可恢复。`,
        okText: '确认删除车队',
        danger: true,
        onConfirm: async () => {
          await apiFetch(`/api/owner/carpools/${delBtn.dataset.delCp}`, { method: 'DELETE' });
          await loadOwnerCarpools();
          showToast('已删除车队');
        },
      });
    }
  });
}

async function handleOwnerLoginSubmit(inputId, errorId, submitId, closeModal) {
  const errEl = byId(errorId);
  const btn = byId(submitId);
  const keyInput = byId(inputId);
  const ownerKey = (keyInput?.value || '').trim();
  errEl?.classList.add('hidden');
  if (btn) btn.disabled = true;
  try {
    await apiFetch('/api/owner/login', {
      method: 'POST',
      body: JSON.stringify({ owner_key: ownerKey }),
    });
    if (keyInput) keyInput.value = '';
    if (closeModal) {
      byId('owner-login-modal')?.classList.add('hidden');
    }
    const me = await apiFetch('/api/auth/me');
    applyAuthState(me);
    state.activePage = resolvePageFromHash();
    setUrlHash(state.activePage);
    showAppView();
    await loadActivePage(false);
    showToast('站长登录成功');
  } catch (err) {
    if (errEl) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    }
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function switchOwnerCarpool(cpId) {
  try {
    await apiFetch('/api/owner/switch-carpool', {
      method: 'POST',
      body: JSON.stringify({ carpool_id: cpId }),
    });
    const me = await apiFetch('/api/auth/me');
    applyAuthState(me);
    state.editingMemberId = null;
    showAppView();
    await loadActivePage(false);
    showToast(`已切换到「${state.carpool.name}」`);
  } catch (err) {
    showToast(err.message, true);
  }
}

function fmtMonthDayTime(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (x) => String(x).padStart(2, '0');
  return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function isoToDatetimeLocal(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const pad = (x) => String(x).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function nowToDatetimeLocal() {
  const d = new Date();
  const pad = (x) => String(x).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function datetimeLocalToISO(raw) {
  const val = String(raw || '').trim();
  if (!val) return '';
  const d = new Date(val);
  if (Number.isNaN(d.getTime())) return null;
  return d.toISOString().replace(/\.\d{3}Z$/, 'Z');
}

async function loadAdminPoolsData() {
  try {
    const [poolsRes, dash7d] = await Promise.all([
      apiFetch('/api/admin/pools'),
      apiFetch('/api/dashboard?window=7d&pool=all'),
    ]);
    if (poolsRes?.pool_settings) {
      state.adminPools = poolsRes.pool_settings;
    }
    if (Array.isArray(poolsRes?.overrides)) {
      state.adminOverrides = poolsRes.overrides;
    }
    if (dash7d?.team?.pools) {
      state.pools7dSummary = dash7d.team.pools;
    }
  } catch (err) {
    showToast(err.message, true);
  }
}

function syncPoolOverrideClearBtn(prefix) {
  const input = byId(`override-${prefix}-input`);
  const clearBtn = byId(`btn-override-clear-${prefix}`);
  if (!clearBtn) return;
  const hasVal = Boolean((input?.value || '').trim() || input?.validity?.badInput);
  clearBtn.disabled = !hasVal;
}

function validatePoolDraft({ pool, prefix, label }) {
  const cap5hEl = byId(`cap-${prefix}-5h`);
  const cap7dEl = byId(`cap-${prefix}-7d`);
  const cap30dEl = byId(`cap-${prefix}-30d`);
  const overrideEl = byId(`override-${prefix}-input`);

  const raw5h = (cap5hEl?.value || '').trim();
  const cap5h = Number(raw5h);
  if (raw5h === '' || !Number.isFinite(cap5h) || cap5h < 1) {
    return {
      error: `${label} 5 小时参考额度必须为不小于 1 的有效数字`,
      focusEl: cap5hEl,
    };
  }

  const raw7d = (cap7dEl?.value || '').trim();
  const cap7d = Number(raw7d);
  if (raw7d === '' || !Number.isFinite(cap7d) || cap7d < 1) {
    return {
      error: `${label} 7 天周参考额度必须为不小于 1 的有效数字`,
      focusEl: cap7dEl,
    };
  }

  if (overrideEl?.validity?.badInput) {
    return {
      error: `${label}本周期起算时间格式无效，请重新选择`,
      focusEl: overrideEl,
    };
  }

  const rawOverride = (overrideEl?.value || '').trim();
  let overrideISO = '';
  if (rawOverride) {
    overrideISO = datetimeLocalToISO(rawOverride);
    if (!overrideISO) {
      return {
        error: `${label}本周期起算时间格式无效，请重新选择`,
        focusEl: overrideEl,
      };
    }
    const ovTime = Date.parse(overrideISO);
    if (Number.isNaN(ovTime) || ovTime > Date.now() + 5 * 60 * 1000) {
      return {
        error: `${label}本周期起算时间不能晚于当前时间`,
        focusEl: overrideEl,
      };
    }
  }

  const raw30d = (cap30dEl?.value || '').trim();
  const cap30d = raw30d === '' ? 0 : Number(raw30d);
  if (!Number.isFinite(cap30d) || cap30d < 0) {
    return {
      error: `${label} 30 天参考额度不能为负`,
      focusEl: cap30dEl,
    };
  }

  return {
    pool,
    prefix,
    label,
    payload: {
      cap_5h_usd: cap5h,
      cap_7d_usd: cap7d,
      cap_30d_usd: cap30d,
      cycle_start_override: overrideISO,
    },
  };
}

async function saveAllPoolSettings(e) {
  e.preventDefault();

  const drafts = [];
  for (const cfg of POOL_FORM_CONFIGS) {
    const result = validatePoolDraft(cfg);
    if (result.error) {
      showToast(result.error, true);
      result.focusEl?.focus();
      return;
    }
    drafts.push(result);
  }

  const saveBtn = byId('btn-save-pools');
  const origText = saveBtn ? saveBtn.textContent : '保存双池配置';
  if (saveBtn) {
    saveBtn.disabled = true;
    saveBtn.textContent = '保存中...';
  }

  const succeeded = [];
  const failed = [];
  let latestPoolSettings = null;

  try {
    for (const draft of drafts) {
      try {
        const res = await apiFetch(`/api/admin/pools/${draft.pool}`, {
          method: 'PUT',
          body: JSON.stringify(draft.payload),
        });
        if (res.pool_settings) {
          latestPoolSettings = res.pool_settings;
        }
        succeeded.push(draft);
      } catch (err) {
        failed.push({
          draft,
          message: err?.message || '保存失败',
        });
      }
    }

    if (latestPoolSettings) {
      state.adminPools = latestPoolSettings;
      if (state.dashboard) {
        state.dashboard.pool_settings = latestPoolSettings;
      }
    }

    if (failed.length > 0) {
      if (succeeded.length > 0) {
        await loadDashboard(false);
        const okNames = succeeded.map((d) => d.label).join('、');
        const errDetail = failed.map((f) => `${f.draft.label}：${f.message}`).join('；');
        showToast(`${okNames}已保存，但 ${errDetail}（已保留当前输入）`, true);
      } else {
        const errDetail = failed.map((f) => `${f.draft.label}：${f.message}`).join('；');
        showToast(`双池配置保存失败：${errDetail}`, true);
      }
      return;
    }

    await Promise.all([loadDashboard(false), loadAdminPoolsData()]);
    loadAdminPools();

    const anyOverride = drafts.some((d) => Boolean(d.payload.cycle_start_override));
    if (anyOverride) {
      const parts = drafts.map((d) => {
        const ov = d.payload.cycle_start_override;
        return ov ? `${d.label}自 ${fmtMonthDayTime(ov)} 起算` : `${d.label}默认周期`;
      });
      showToast(`已保存双池配置（${parts.join(' · ')}）`);
    } else {
      showToast('已保存双池配置（均默认跟随官方重置日 - 7 天）');
    }
  } finally {
    if (saveBtn) {
      saveBtn.disabled = false;
      saveBtn.textContent = origText;
    }
  }
}

async function loadDashboard(showFeedback = false) {
  try {
    const data = await apiFetch(`/api/dashboard?window=${encodeURIComponent(state.window)}&pool=${encodeURIComponent(state.pool)}`);
    state.dashboard = data;
    if (data.carpool) {
      state.carpool = data.carpool;
      const cpTitle = byId('topbar-carpool-name');
      if (cpTitle) cpTitle.textContent = data.carpool.name;
    }
    if (Array.isArray(data.carpool_members)) {
      state.carpoolMembers = data.carpool_members;
    }
    state.member = data.current_member || null;
    renderIdentitySwitcher();
    renderIdentityArea();
    renderOwnerNavMeta();
    renderDashboard(data);
    if (showFeedback) showToast('看板数据已刷新');
  } catch (err) {
    if (err.status === 401) {
      showLoginView();
      return;
    }
    showToast(err.message, true);
  }
}

function fmtUSDCompact(v) {
  const n = Number(v || 0);
  if (Math.abs(n - Math.round(n)) < 1e-6) return '$' + Math.round(n);
  return fmtUSD(n);
}

function renderPoolSummaryCard(poolKey, ps, badgeCls, badgeText, fillCls, displayMode = 'remaining') {
  const p = ps || {
    cost_usd: 0,
    cap_usd: 0,
    usage_pct_of_cap: 0,
    event_count: 0,
    cap_5h_usd: 0,
    cap_7d_usd: 0,
    official_available: false,
    quota_source: 'static_reference',
  };
  const isRemaining = normalizeDisplayMode(displayMode) === 'remaining';
  const hasOfficial = Boolean(p.official_available && p.official_remaining_pct !== undefined);
  const isPureStat30d = state.window === '30d' || (!hasOfficial && Number(p.cap_usd || 0) <= 0);
  const isManualOfficial = hasOfficial && p.quota_source === 'manual_official';
  const usedPct = isPureStat30d
    ? 0
    : hasOfficial
      ? Number(p.official_used_pct ?? Math.max(0, 100 - Number(p.official_remaining_pct ?? 100)))
      : Number(p.usage_pct_of_cap || 0);
  const remPct = isPureStat30d
    ? 100
    : hasOfficial
      ? Number(p.official_remaining_pct ?? 100)
      : Math.min(100, Math.max(0, 100 - usedPct));
  const barPct = isPureStat30d
    ? 0
    : isRemaining
      ? Math.min(100, Math.max(0, remPct))
      : Math.min(100, Math.max(0, usedPct));
  const isDanger = !isPureStat30d && (isRemaining ? remPct < 5 : usedPct >= 95);
  const isWarn = !isPureStat30d && !isDanger && (isRemaining ? remPct <= 25 : usedPct >= 75);
  const effectiveFillCls = isDanger ? 'fill-danger' : isWarn ? 'fill-warn' : fillCls;
  const statusBadgeCls = isDanger ? 'badge-danger' : isWarn ? 'badge-warn' : 'badge-neutral';
  const sourceBadge = isPureStat30d
    ? '<span class="badge badge-neutral">月度消费统计</span>'
    : hasOfficial
      ? isManualOfficial
        ? '<span class="badge badge-ok">手动填入官方 %</span>'
        : '<span class="badge badge-ok">官方 agy 同步</span>'
      : '<span class="badge badge-neutral">静态参考池</span>';

  const heroHtml = isPureStat30d
    ? `
      <div class="pool-official-hero">
        <span class="metric-big num">${fmtUSD(p.cost_usd)}</span>
        <span class="badge badge-neutral">近 30 天累计</span>
      </div>
    `
    : isRemaining
      ? `
        <div class="pool-official-hero">
          <span class="metric-big num">剩余 ${fmtPct(remPct)}</span>
          <span class="badge ${statusBadgeCls} num">已用 ${fmtPct(usedPct)}</span>
        </div>
      `
      : `
        <div class="pool-official-hero">
          <span class="metric-big num">已用 ${fmtPct(usedPct)}</span>
          <span class="badge ${statusBadgeCls} num">剩余 ${fmtPct(remPct)}</span>
        </div>
      `;

  let resetLineHtml = '';
  if (isPureStat30d) {
    resetLineHtml = '<div class="metric-sub">纯月度消费统计（不设默认 30d 限额，配额预警仅针对 5h / 7d）</div>';
  } else if (hasOfficial) {
    const resetText = p.official_reset_at
      ? `重置于 ${fmtTimeShort(p.official_reset_at)}`
      : isManualOfficial
        ? '未填重置时间（按常规窗口估算）'
        : '尚未消耗（满额待启）';
    const obsPrefix = isManualOfficial ? ' · 填入于 ' : ' · 同步于 ';
    const obsText = p.official_observed_at ? `${obsPrefix}${fmtRelativeTime(p.official_observed_at)}` : '';
    resetLineHtml = `<div class="metric-sub num">${escapeHTML(resetText + obsText)}</div>`;
  } else {
    resetLineHtml = `<div class="metric-sub num">已报 ${fmtUSD(p.cost_usd)} · 官方参考额度 ${fmtUSD(p.cap_usd)}</div>`;
  }

  const isLowSample = !isPureStat30d && Boolean(p.implied_pool_low_sample);
  const hasImplied = !isPureStat30d && !isLowSample && p.implied_pool_usd !== undefined && p.implied_pool_usd !== null && Number(p.implied_pool_usd) > 0;
  const impliedValText = isPureStat30d
    ? '纯统计'
    : hasImplied
      ? fmtUSD(p.implied_pool_usd)
      : isLowSample
        ? '暂按参考池'
        : hasOfficial
          ? '待消耗 ≥5%'
          : '待手动校准';
  const impliedSubText = isPureStat30d
    ? '不设默认月限额'
    : hasImplied
      ? '全员接入后最准'
      : isLowSample
        ? '已用不足 5%'
        : hasOfficial
          ? '已用≥5%自动反推'
          : '填入剩余%即反推';

  const metaBadges = [];
  if (p.cycle_start_is_override && p.effective_cycle_start) {
    metaBadges.push(`<span class="badge badge-cycle-override num" title="站长手动校准本周期起算时间，仅影响 7 天滚动统计">自 ${escapeHTML(fmtMonthDayTime(p.effective_cycle_start))} 起算</span>`);
  }
  if (p.cycle_reset_at) {
    const reasonText = p.cycle_reset_reason === 'manual' ? '手动归零' : '官方自动重置';
    metaBadges.push(`<span class="badge badge-ok num" title="统计起点已对齐至本次重置时刻">${reasonText} ${escapeHTML(fmtMonthDayTime(p.cycle_reset_at))}</span>`);
  }
  if (Number(p.unreported_gap_pct || 0) > 15) {
    metaBadges.push(`<span class="badge badge-warn num" title="官方新增已用与全队同段上报占比存在较大差额，建议排查离线设备">未上报差额 ${fmtPct(p.unreported_gap_pct)}</span>`);
  }
  if (Math.abs(Number(p.manual_adjustment_usd || 0)) >= 0.005) {
    const a = Number(p.manual_adjustment_usd);
    metaBadges.push(`<span class="badge badge-neutral num">含校准 ${a > 0 ? '+' : '-'}${fmtUSD(Math.abs(a))}</span>`);
  }
  const cycleOverrideBadge = metaBadges.length
    ? `<div class="pool-meta-badges">${metaBadges.join('')}</div>`
    : '';

  const sourceHint = hasOfficial
    ? isLowSample
      ? '已用不足 5%，暂按参考池均摊（官方已用达到 5% 后自动启用实测满池）'
      : isManualOfficial
        ? '来源：手动填入官方剩余 % · 实时计算额度 = 全车已上报 ÷ 官方已用%'
        : '来源：官方 agy usage 同步 · 实时计算额度 = 全车已上报 ÷ 官方已用%'
    : '使用静态参考池（可点击「填入官方 %」手动校准，或按需运行 agy-quota sync-official）';

  return `
    <article class="card pool-summary-card">
      <div class="card-header" style="margin-bottom:8px;gap:6px">
        <span class="badge ${badgeCls}">${escapeHTML(badgeText)}</span>
        <div class="pool-card-head-right">
          ${sourceBadge}
          <button class="btn-inline-link" type="button" data-open-manual-pool="${escapeHTML(poolKey)}">填入官方 %</button>
        </div>
      </div>
      ${heroHtml}
      ${resetLineHtml}
      ${cycleOverrideBadge}
      <div class="progress-wrap">
        <div class="progress-track">
          <div class="progress-fill ${effectiveFillCls}" style="width:${barPct}%"></div>
        </div>
      </div>
      <div class="pool-metrics-grid">
        <div class="pool-metric-cell">
          <div class="pool-metric-label">全车已上报</div>
          <div class="pool-metric-val num">${fmtUSD(p.cost_usd)}</div>
          <div class="pool-metric-sub num">${Number(p.event_count || 0)} 次调用</div>
        </div>
        <div class="pool-metric-cell">
          <div class="pool-metric-label">官方参考额度</div>
          <div class="pool-metric-val num">${isPureStat30d ? '不设限额' : fmtUSD(p.cap_usd)}</div>
          <div class="pool-metric-sub num">5h ${fmtUSDCompact(p.cap_5h_usd)} / 7d ${fmtUSDCompact(p.cap_7d_usd)}</div>
        </div>
        <div class="pool-metric-cell" title="基于已接入成员上报自动反推：全车已上报 ÷ 官方已用%，全员接入后最准">
          <div class="pool-metric-label">实时计算额度</div>
          <div class="pool-metric-val num ${hasImplied ? 'text-primary' : ''}">${escapeHTML(impliedValText)}</div>
          <div class="pool-metric-sub">${escapeHTML(impliedSubText)}</div>
        </div>
      </div>
      <div class="pool-source-note">${escapeHTML(sourceHint)}</div>
    </article>
  `;
}

function renderDashboard(data) {
  const { team, members, models, unconfigured_models, trend } = data;

  const planBadge = byId('topbar-plan-badge');
  if (planBadge) {
    const pname = String(data.plan_name || data.carpool?.plan_name || '').trim();
    if (pname) {
      planBadge.textContent = pname;
      planBadge.classList.remove('hidden');
    } else {
      planBadge.textContent = '';
      planBadge.classList.add('hidden');
    }
  }

  // 未配置单价提醒
  const banner = byId('unconfigured-banner');
  if (banner) {
    if (unconfigured_models && unconfigured_models.length > 0) {
      byId('unconfigured-text').textContent =
        `检测到未配置单价的模型：${unconfigured_models.join('、')}（当前暂按兜底单价估算，建议站长补充精确单价）`;
      banner.classList.remove('hidden');
    } else {
      banner.classList.add('hidden');
    }
  }

  // 顶部三张概览卡（总上报卡 + Gemini 独立池卡 + Claude & GPT 独立池卡）
  const gem = team.pools?.gemini || { cost_usd: 0, cap_usd: 0, usage_pct_of_cap: 0, event_count: 0 };
  const cld = team.pools?.claude_gpt || { cost_usd: 0, cap_usd: 0, usage_pct_of_cap: 0, event_count: 0 };
  const anyOfficial = Boolean(gem.official_available || cld.official_available);
  const anyManualOnly =
    anyOfficial &&
    gem.quota_source !== 'official_agy_usage' &&
    cld.quota_source !== 'official_agy_usage';

  const teamCardBadge = anyOfficial
    ? anyManualOnly
      ? '<span class="badge badge-ok">已手填官方校准</span>'
      : '<span class="badge badge-ok">已同步官方校准</span>'
    : '<span class="badge badge-neutral">静态参考模式</span>';
  const teamEffCal =
    state.window !== '30d' && team.effective_cap_source === 'calibrated' && Number(team.effective_pool_cap_usd || 0) > 0;
  let teamSubLine = state.window === '30d'
    ? '近 30 天纯消费统计 · 不设默认月限额（真实限额以 5h / 7d 为准）'
    : teamEffCal
      ? `实测有效满池 ≈ ${fmtUSD(team.effective_pool_cap_usd)} · 官方参考 ${fmtUSD(team.pool_cap_usd)}`
      : `官方参考合计 ${fmtUSD(team.pool_cap_usd)} · Gemini 与 Claude/GPT 独立计额`;
  if (state.pool !== 'all' && team.official_available && team.official_remaining_pct !== undefined) {
    const impliedTxt = team.implied_pool_usd ? ` · 实时计算 ${fmtUSD(team.implied_pool_usd)}` : '';
    const officialLead = state.displayMode === 'used'
      ? `官方已用 ${fmtPct(team.official_used_pct ?? Math.max(0, 100 - Number(team.official_remaining_pct || 0)))}`
      : `官方剩余 ${fmtPct(team.official_remaining_pct)}`;
    teamSubLine = `${officialLead} · 官方参考 ${fmtUSD(team.pool_cap_usd)}${impliedTxt}`;
  }

  byId('summary-grid').innerHTML = `
    <article class="card">
      <div class="card-header" style="margin-bottom:8px">
        <span class="card-title">全队已上报消耗（${escapeHTML(poolLabel(state.pool))}）</span>
        ${teamCardBadge}
      </div>
      <div class="metric-big num">${fmtUSD(team.total_cost_usd)}</div>
      <div class="metric-sub num">${escapeHTML(teamSubLine)}</div>
      <div class="kv-row" style="margin-top:14px">
        <span class="kv-item">在车 <strong class="num">${team.enabled_members}</strong> 人</span>
        <span class="kv-item">调用 <strong class="num">${team.event_count}</strong> 次</span>
        <span class="kv-item">输入 <strong class="num">${fmtTokens(team.input_tokens)}</strong></span>
        <span class="kv-item">缓存命中 <strong class="num">${Math.round(team.cache_hit_rate)}%</strong></span>
        <span class="kv-item">输出 <strong class="num">${fmtTokens(team.output_tokens)}</strong></span>
      </div>
      <div class="pool-source-note" style="margin-top:12px">
        ${anyOfficial
          ? '右侧两池独立展示官方真实剩余水位与自动反推满池额度；若计算额度明显低于官方参考额度，可排查是否有队友尚未接入客户端。'
          : '客户端默认纯只读本地日志（0 次调用 agy CLI）。点击「填入官方剩余 %」或按需运行 agy-quota sync-official 即可校准双池。'}
      </div>
    </article>

    ${renderPoolSummaryCard('gemini', gem, 'badge-gemini', 'Gemini 池', 'fill-gemini', state.displayMode)}
    ${renderPoolSummaryCard('claude_gpt', cld, 'badge-claude', 'Claude & GPT 池', 'fill-claude', state.displayMode)}
  `;

  const lockSuffix = data.carpool?.locked ? ' · 站长已手动锁车' : ' · 不限人数';
  byId('window-range-label').textContent =
    `${fmtTimeShort(data.window_start)} 至 ${fmtTimeShort(data.window_end)} · 当前 ${team.enabled_members} 人在车${lockSuffix}`;

  // 成员双比例卡片
  const membersGrid = byId('members-grid');
  if (!members || members.length === 0) {
    membersGrid.innerHTML = `
      <div class="card empty-state" style="grid-column:1/-1;text-align:center;padding:28px 20px">
        <div style="font-size:15px;font-weight:700;margin-bottom:8px">车队暂时还没有成员上报数据</div>
        <div class="card-subtitle" style="max-width:560px;margin:0 auto;line-height:1.6">
          在 <strong>Go 客户端</strong>、<strong>Orca 插件</strong> 或 <strong>Magpie 插件</strong> 任一端填好相同的服务地址、拼车码与自己的 Google 邮箱后，你的成员卡片与实时额度进度会自动出现在这里。
        </div>
      </div>
    `;
  } else {
    membersGrid.innerHTML = members
      .map((m) => renderMemberCardHTML(m, { allowEditSelf: true, displayMode: state.displayMode, window: state.window }))
      .join('');
  }

  renderTrendChart(trend || []);

  // 全队模型表
  const tbody = byId('models-tbody');
  if (!models || models.length === 0) {
    tbody.innerHTML = '<tr><td colspan="6" class="empty-state">本窗口暂无模型调用记录</td></tr>';
  } else {
    tbody.innerHTML = models.map((m) => `
      <tr>
        <td>
          <span class="dot" style="background:${m.pool === 'claude_gpt' ? 'var(--claude)' : 'var(--gemini)'};margin-right:6px"></span>
          <strong>${escapeHTML(m.model)}</strong>
          ${m.unconfigured ? '<span class="badge badge-warn" style="margin-left:6px;padding:1px 6px;font-size:11px">未配置单价</span>' : ''}
        </td>
        <td class="hide-mobile"><span class="badge ${poolBadgeClass(m.pool)}">${escapeHTML(poolLabel(m.pool))}</span></td>
        <td class="text-right num hide-mobile">${fmtTokens(m.input_tokens)}</td>
        <td class="text-right num hide-mobile">${fmtTokens(m.cache_read_tokens)}</td>
        <td class="text-right num hide-mobile">${fmtTokens(m.output_tokens)}</td>
        <td class="text-right num"><strong>${fmtUSD(m.cost_usd)}</strong></td>
      </tr>
    `).join('');
  }
}

function renderTrendChart(buckets) {
  const el = byId('trend-chart');
  const titleEl = byId('trend-title');
  titleEl.textContent = (state.window === '5h' || state.window === 'today') ? '每小时等值消耗趋势' : '每日等值消耗趋势';

  if (!buckets.length) {
    el.innerHTML = '<div class="empty-state" style="width:100%">暂无趋势数据</div>';
    return;
  }
  const maxVal = Math.max(0.01, ...buckets.map((b) => Number(b.total_cost_usd || 0)));
  el.innerHTML = buckets.map((b) => {
    const total = Number(b.total_cost_usd || 0);
    const gemH = Math.round((Number(b.gemini_cost_usd || 0) / maxVal) * 112);
    const cldH = Math.round((Number(b.claude_gpt_cost_usd || 0) / maxVal) * 112);
    const totalH = Math.max(total > 0 ? 4 : 2, gemH + cldH);
    return `
      <div class="trend-col" title="${escapeHTML(b.label)}：总计 ${fmtUSD(total)}（Gemini ${fmtUSD(b.gemini_cost_usd)} / Claude&GPT ${fmtUSD(b.claude_gpt_cost_usd)}）">
        <div class="trend-val num">${total > 0 ? fmtUSD(total) : ''}</div>
        <div class="trend-bar-stack" style="height:${totalH}px">
          ${gemH > 0 ? `<div class="trend-seg-gemini" style="height:${gemH}px"></div>` : ''}
          ${cldH > 0 ? `<div class="trend-seg-claude" style="height:${cldH}px"></div>` : ''}
        </div>
        <div class="trend-label num">${escapeHTML(b.label)}</div>
      </div>
    `;
  }).join('');
}

/* ===== 一级页面 2：成员管理 ===== */
async function loadAdminMembers() {
  try {
    const res = await apiFetch('/api/admin/members');
    state.adminMembers = Array.isArray(res.members) ? res.members : [];
    renderAdminMembersList();
    renderTelegramMembersTable();
  } catch (err) {
    showToast(err.message, true);
  }
}

function renderAdminMembersList() {
  const listEl = byId('admin-members-list');
  const statsEl = byId('members-page-stats');
  if (!listEl) return;

  const members = state.adminMembers || [];
  const enabledCount = members.filter((m) => m.enabled).length;
  const totalDevices = members.reduce((sum, m) => sum + Number(m.device_count || 0), 0);

  if (statsEl) {
    statsEl.innerHTML = `
      <span class="badge badge-neutral num">共 ${members.length} 人</span>
      <span class="badge badge-ok num">${enabledCount} 人启用</span>
      <span class="badge badge-gemini num">${totalDevices} 台设备</span>
    `;
  }

  const navCount = byId('nav-members-count');
  if (navCount) {
    navCount.textContent = String(enabledCount);
    navCount.classList.toggle('hidden', enabledCount <= 0);
  }

  if (!members.length) {
    listEl.innerHTML = '<div class="empty-state">当前车队暂无成员，可在上方新增成员或将拼车码发给队友自动上车。</div>';
    return;
  }

  listEl.innerHTML = members.map((m) => {
    const hbStatus = resolveHeartbeatStatusLocal(m.last_heartbeat_at);
    const isEditing = state.editingMemberId === Number(m.id);
    const filteredNum = Number(m.filtered_count || 0);
    const matchBadge = renderAccountMatchBadge({
      account_match_status: m.account_match_status,
      account_masked: m.detected_account_mask,
      filtered_count: filteredNum,
    });

    const editFormHtml = isEditing
      ? `
        <form class="mgmt-inline-edit" data-edit-member-form="${m.id}">
          <div class="field">
            <label>备注昵称</label>
            <input class="input" name="name" type="text" maxlength="32" value="${escapeHTML(m.name)}" required />
          </div>
          <div class="field">
            <label>Google 邮箱</label>
            <input class="input" name="email" type="email" value="${escapeHTML(m.email || '')}" placeholder="留空保持不变" />
          </div>
          <div class="field">
            <label>份数权重</label>
            <input class="input num" name="share_weight" type="number" step="0.1" min="0.1" value="${Number(m.share_weight).toFixed(1)}" required />
          </div>
          <div class="field">
            <label>角色</label>
            <select class="select" name="role">
              <option value="member" ${m.role !== 'captain' ? 'selected' : ''}>成员</option>
              <option value="captain" ${m.role === 'captain' ? 'selected' : ''}>车主</option>
            </select>
          </div>
          <div class="field">
            <label>成员备注</label>
            <input class="input" name="note" type="text" maxlength="100" value="${escapeHTML(m.note || '')}" placeholder="可选备注" />
          </div>
          <div class="field">
            <label>Telegram ID</label>
            <input class="input num" name="tg_user_id" type="text" maxlength="32" value="${escapeHTML(m.tg_user_id || '')}" placeholder="个人 TG 数字 ID" />
          </div>
          <div class="field">
            <label>Gemini 份额%</label>
            <input class="input num" name="share_gemini_pct" type="number" step="0.1" min="-1" max="100" value="${Number(m.share_gemini_pct ?? -1) >= 0 ? Number(m.share_gemini_pct) : ''}" placeholder="留空按权重" />
          </div>
          <div class="field">
            <label>Claude/GPT 份额%</label>
            <input class="input num" name="share_3p_pct" type="number" step="0.1" min="-1" max="100" value="${Number(m.share_3p_pct ?? -1) >= 0 ? Number(m.share_3p_pct) : ''}" placeholder="留空按权重" />
          </div>
          <div class="mgmt-inline-edit-btns">
            <button class="btn btn-primary btn-sm" type="submit">保存</button>
            <button class="btn btn-sm" type="button" data-act="cancel-edit" data-id="${m.id}">取消</button>
          </div>
        </form>
      `
      : '';

    return `
      <div class="mgmt-member-row${m.enabled ? '' : ' is-disabled'}">
        <div class="mgmt-member-main">
          <div class="mgmt-member-info">
            <div class="mgmt-member-title-row">
              <span class="mgmt-member-name">${escapeHTML(m.name)}</span>
              ${m.role === 'captain' ? '<span class="badge badge-gemini">车主</span>' : '<span class="badge badge-neutral">成员</span>'}
              ${m.enabled ? '<span class="badge badge-ok">启用</span>' : '<span class="badge badge-danger">已禁用</span>'}
              ${m.tg_user_id ? `<span class="badge badge-ok num">TG:${escapeHTML(m.tg_user_id)}</span>` : ''}
              ${renderHeartbeatBadge(hbStatus, m.last_heartbeat_at)}
              ${matchBadge}
            </div>
            <div class="mgmt-member-meta-row">
              <span class="account-email-code">${escapeHTML(m.email || '未填邮箱（历史成员）')}</span>
              <span class="badge badge-neutral num">${Number(m.device_count || 0)} 台设备</span>
              <span class="badge badge-neutral num">权重 ${Number(m.share_weight).toFixed(1)}</span>
              ${Number(m.share_gemini_pct ?? -1) >= 0 ? `<span class="badge badge-gemini num">G ${Number(m.share_gemini_pct).toFixed(1)}%</span>` : ''}
              ${Number(m.share_3p_pct ?? -1) >= 0 ? `<span class="badge badge-claude num">C ${Number(m.share_3p_pct).toFixed(1)}%</span>` : ''}
              ${filteredNum > 0 ? `<span class="badge badge-warn num">已跳过 ${filteredNum} 笔他号</span>` : ''}
              ${m.note ? `<span>${escapeHTML(m.note)}</span>` : ''}
              ${m.agent_os ? `<span>${escapeHTML(m.agent_os)}</span>` : ''}
            </div>
          </div>
          <div class="mgmt-member-actions">
            <button class="btn btn-sm" data-act="open-edit" data-id="${m.id}" type="button">${isEditing ? '收起' : '编辑'}</button>
            <button class="btn btn-sm" data-act="devices" data-id="${m.id}" type="button">设备</button>
            <button class="btn btn-sm" data-act="adjust-usage" data-id="${m.id}" type="button">用量校准</button>
            <button class="btn btn-sm" data-act="tg-bind-token" data-id="${m.id}" type="button">TG 码</button>
            <button class="btn btn-sm" data-act="toggle-member" data-id="${m.id}" type="button">${m.enabled ? '禁用' : '启用'}</button>
            <button class="btn btn-sm btn-warn" data-act="reset-token" data-id="${m.id}" type="button">吊销全部</button>
            <button class="btn btn-sm btn-danger" data-act="delete-member" data-id="${m.id}" type="button">移出</button>
          </div>
        </div>
        ${editFormHtml}
      </div>
    `;
  }).join('');
}

/* ===== 一级页面 3：池子、规则与费率 ===== */
function resetPricingForm() {
  if (byId('price-edit-id')) byId('price-edit-id').value = '';
  if (byId('price-pattern')) byId('price-pattern').value = '';
  if (byId('price-match-type')) byId('price-match-type').value = 'prefix';
  if (byId('price-pool')) byId('price-pool').value = 'gemini';
  if (byId('price-in')) byId('price-in').value = '2.00';
  if (byId('price-cache')) byId('price-cache').value = '0.10';
  if (byId('price-out')) byId('price-out').value = '10.00';
  if (byId('price-note')) byId('price-note').value = '';
  if (byId('price-enabled')) byId('price-enabled').checked = true;
  byId('btn-cancel-price-edit')?.classList.add('hidden');
  if (byId('btn-save-price')) byId('btn-save-price').textContent = '保存单价';
}

function runPricingMatchTest() {
  const input = (byId('pricing-test-input')?.value || '').trim().toLowerCase();
  const outEl = byId('pricing-test-result');
  if (!outEl) return;
  if (!input) {
    outEl.textContent = '请输入模型名称';
    return;
  }
  const active = (state.adminPricing || []).filter((p) => p.enabled !== false);
  let matched = active.find((p) => p.match_type === 'exact' && String(p.model_pattern || '').toLowerCase() === input);
  if (!matched) {
    const prefixes = active
      .filter((p) => p.match_type !== 'exact' && input.startsWith(String(p.model_pattern || '').toLowerCase()))
      .sort((a, b) => String(b.model_pattern || '').length - String(a.model_pattern || '').length);
    matched = prefixes[0];
  }
  if (matched) {
    outEl.textContent = `命中 [${matched.match_type === 'exact' ? '精确' : '前缀'}] ${matched.model_pattern} · ${poolLabel(matched.pool)} · $${Number(matched.input_price).toFixed(2)} / $${Number(matched.cache_read_price).toFixed(3)} / $${Number(matched.output_price).toFixed(2)}`;
  } else {
    outEl.textContent = '未命中任何已启用规则（将按兜底单价 $2.00 / $0.10 / $10.00 估算）';
  }
}

async function loadAdminPricing() {
  try {
    const res = await apiFetch('/api/admin/pricing');
    state.adminPricing = Array.isArray(res.pricing) ? res.pricing : [];
    const tbody = byId('admin-pricing-tbody');
    if (!tbody) return;
    if (!state.adminPricing.length) {
      tbody.innerHTML = '<tr><td colspan="9" class="empty-state">暂无模型单价配置</td></tr>';
      return;
    }
    tbody.innerHTML = state.adminPricing.map((p) => {
      const enabled = p.enabled !== false;
      const mt = p.match_type === 'exact' ? '精确' : '前缀';
      return `
        <tr>
          <td><code>${escapeHTML(p.model_pattern)}</code></td>
          <td><span class="badge badge-neutral">${mt}</span></td>
          <td><span class="badge ${poolBadgeClass(p.pool)}">${escapeHTML(poolLabel(p.pool))}</span></td>
          <td class="text-right num">$${Number(p.input_price).toFixed(3)}</td>
          <td class="text-right num">$${Number(p.cache_read_price).toFixed(3)}</td>
          <td class="text-right num">$${Number(p.output_price).toFixed(3)}</td>
          <td>${enabled ? '<span class="badge badge-ok">启用</span>' : '<span class="badge badge-neutral">禁用</span>'}</td>
          <td class="hide-mobile" style="max-width:220px;white-space:normal;word-break:break-word"><span class="card-subtitle">${escapeHTML(p.note || '-')}</span></td>
          <td class="text-right" style="white-space:nowrap">
            <button class="btn btn-sm" data-fill-price="${p.id}" type="button">编辑</button>
            <button class="btn btn-sm btn-danger" data-del-price="${p.id}" type="button">删除</button>
          </td>
        </tr>
      `;
    }).join('');
  } catch (err) {
    showToast(err.message, true);
  }
}

function renderQuotaMatrix() {
  const tbody = byId('quota-matrix-tbody');
  if (!tbody) return;
  const members = (state.adminMembers || []).filter((m) => m.enabled);
  if (!members.length) {
    tbody.innerHTML = '<tr><td colspan="8" class="empty-state">暂无启用成员</td></tr>';
    return;
  }
  const ovMap = new Map();
  for (const o of state.adminOverrides || []) {
    ovMap.set(`${o.member_id}|${o.pool}|${o.window_key}`, o.quota_pct);
  }
  const cols = [
    ['gemini', '5h'], ['gemini', '7d'], ['gemini', '30d'],
    ['claude_gpt', '5h'], ['claude_gpt', '7d'], ['claude_gpt', '30d'],
  ];
  tbody.innerHTML = members.map((m) => {
    const inputs = cols.map(([pool, win]) => {
      const key = `${m.id}|${pool}|${win}`;
      const val = ovMap.has(key) ? ovMap.get(key) : '';
      return `<td class="text-right"><input class="input matrix-input num" type="number" step="0.5" min="0" max="100" data-ov-pool="${pool}" data-ov-win="${win}" value="${escapeHTML(val)}" placeholder="-" /></td>`;
    }).join('');
    return `
      <tr>
        <td><strong>${escapeHTML(m.name)}</strong><div class="card-subtitle">${escapeHTML(m.email || '')}</div></td>
        ${inputs}
        <td class="text-right"><button class="btn btn-sm btn-primary" type="button" data-save-matrix-member="${m.id}">保存</button></td>
      </tr>
    `;
  }).join('');
}

async function loadAdminRules() {
  try {
    const res = await apiFetch('/api/admin/rules');
    state.adminRules = Array.isArray(res.rules) ? res.rules : [];
    renderAdminRules();
  } catch (err) {
    showToast(err.message, true);
  }
}

function formatRuleWindowLabel(r) {
  if (r.window_type === 'calendar_day') return '自然日（今日）';
  const sec = Number(r.window_seconds || 0);
  if (sec >= 86400 && sec % 86400 === 0) return `滚动 ${sec / 86400} 天`;
  if (sec >= 3600 && sec % 3600 === 0) return `滚动 ${sec / 3600} 小时`;
  if (sec >= 60 && sec % 60 === 0) return `滚动 ${sec / 60} 分钟`;
  return `滚动 ${sec} 秒`;
}

function renderAdminRules() {
  const tbody = byId('admin-rules-tbody');
  if (!tbody) return;
  if (!state.adminRules.length) {
    tbody.innerHTML = '<tr><td colspan="9" class="empty-state">暂无自定义风控规则</td></tr>';
    return;
  }
  const memberMap = new Map((state.adminMembers || []).map((m) => [Number(m.id), m.name]));
  tbody.innerHTML = state.adminRules.map((r) => {
    const targetName = Number(r.member_id || 0) > 0 ? (memberMap.get(Number(r.member_id)) || `成员 #${r.member_id}`) : '全队通用';
    const basisText = (r.basis === 'pool' ? '全队池额' : '个人配额') + ` (${r.reference_window || '7d'})`;
    return `
      <tr>
        <td><strong>${escapeHTML(r.name)}</strong></td>
        <td>${escapeHTML(targetName)}</td>
        <td><span class="badge ${poolBadgeClass(r.pool)}">${escapeHTML(poolLabel(r.pool))}</span></td>
        <td class="num">${escapeHTML(formatRuleWindowLabel(r))}</td>
        <td>${escapeHTML(basisText)}</td>
        <td class="text-right num">${Number(r.warn_pct)}% / ${Number(r.limit_pct)}%</td>
        <td class="text-right num">${Number(r.cooldown_minutes)}</td>
        <td>${r.enabled ? '<span class="badge badge-ok">启用</span>' : '<span class="badge badge-neutral">停用</span>'}</td>
        <td class="text-right" style="white-space:nowrap">
          <button class="btn btn-sm" type="button" data-edit-rule="${r.id}">编辑</button>
          <button class="btn btn-sm btn-danger" type="button" data-del-rule="${r.id}">删除</button>
        </td>
      </tr>
    `;
  }).join('');
}

function openRuleModal(rule) {
  byId('rule-error')?.classList.add('hidden');
  const sel = byId('rule-member');
  if (sel) {
    const opts = ['<option value="0">全队通用（所有成员）</option>'];
    for (const m of state.adminMembers || []) {
      opts.push(`<option value="${m.id}">${escapeHTML(m.name)} (${escapeHTML(m.email || '')})</option>`);
    }
    sel.innerHTML = opts.join('');
  }
  byId('rule-modal-title').textContent = rule ? '编辑自定义风控规则' : '新增自定义风控规则';
  byId('rule-id').value = rule ? String(rule.id) : '';
  byId('rule-name').value = rule ? rule.name : '';
  byId('rule-member').value = rule ? String(rule.member_id || 0) : '0';
  byId('rule-pool').value = rule ? rule.pool : 'claude_gpt';
  byId('rule-window-type').value = rule ? rule.window_type : 'calendar_day';
  byId('rule-window-seconds').value = rule ? String(rule.window_seconds || 900) : '900';
  byId('rule-window-seconds').disabled = (rule ? rule.window_type : 'calendar_day') === 'calendar_day';
  byId('rule-basis').value = rule ? rule.basis : 'member_quota';
  byId('rule-ref-window').value = rule ? (rule.reference_window || '7d') : '7d';
  byId('rule-warn-pct').value = rule ? String(rule.warn_pct) : '80';
  byId('rule-limit-pct').value = rule ? String(rule.limit_pct) : '100';
  byId('rule-cooldown').value = rule ? String(rule.cooldown_minutes || 60) : '60';
  byId('rule-enabled').checked = rule ? Boolean(rule.enabled) : true;
  byId('rule-modal')?.classList.remove('hidden');
}

async function openDevicesModal(m) {
  byId('devices-modal-title').textContent = `成员设备管理 · ${m.name}`;
  const body = byId('devices-modal-body');
  if (body) body.innerHTML = '<div class="hint">正在加载已绑定设备...</div>';
  byId('devices-modal')?.classList.remove('hidden');
  try {
    const res = await apiFetch(`/api/admin/members/${m.id}/devices`);
    const devs = Array.isArray(res.devices) ? res.devices : [];
    if (!devs.length) {
      body.innerHTML = '<div class="empty-state">该成员暂无已绑定设备记录</div>';
      return;
    }
    body.innerHTML = devs.map((d) => `
      <div class="device-row">
        <div>
          <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
            <strong>${escapeHTML(d.client_type || d.label || 'go')}</strong>
            <code class="account-email-code">${escapeHTML(d.token_prefix || '')}</code>
            ${d.device_id ? `<span class="badge badge-neutral num">ID:${escapeHTML(d.device_id.slice(0, 8))}</span>` : ''}
            ${d.agent_os ? `<span class="badge badge-neutral">${escapeHTML(d.agent_os)}</span>` : ''}
          </div>
          <div class="card-subtitle" style="margin-top:4px">
            版本：${escapeHTML(d.agent_version || '-')} · 最近活跃：${escapeHTML(d.last_used_at ? fmtTimeShort(d.last_used_at) : '未知')}
          </div>
        </div>
        <button class="btn btn-sm btn-danger" type="button" data-member-id="${m.id}" data-del-device="${d.id}">踢出设备</button>
      </div>
    `).join('');
  } catch (err) {
    if (body) body.innerHTML = `<div class="error-text">${escapeHTML(err.message)}</div>`;
  }
}

function syncUsageAdjModeLabel() {
  const mode = byId('adj-mode')?.value || 'set_total';
  const lbl = byId('adj-amount-label');
  if (lbl) {
    lbl.textContent = mode === 'set_total' ? '目标净消耗总额 (USD)' : '增减差额 USD（正数加，负数减）';
  }
}

async function openUsageAdjustModal(m) {
  byId('usage-adjust-title').textContent = `成员用量校准 · ${m.name}`;
  byId('adj-member-id').value = String(m.id);
  byId('adj-error')?.classList.add('hidden');
  syncUsageAdjModeLabel();
  const curEl = byId('usage-adjust-current');
  const listEl = byId('adj-history-list');
  if (curEl) curEl.textContent = '正在读取当前窗口净消耗基准...';
  if (listEl) listEl.innerHTML = '';
  byId('usage-adjust-modal')?.classList.remove('hidden');
  try {
    const res = await apiFetch(`/api/admin/members/${m.id}/usage-adjustments`);
    const cs = res.current_spent || {};
    const g = cs.gemini || {};
    const c = cs.claude_gpt || {};
    if (curEl) {
      curEl.textContent = `当前净消耗 — Gemini：7d ${fmtUSD(g['7d'])} / 5h ${fmtUSD(g['5h'])} / 今日 ${fmtUSD(g.today)} · Claude/GPT：7d ${fmtUSD(c['7d'])} / 5h ${fmtUSD(c['5h'])} / 今日 ${fmtUSD(c.today)}`;
    }
    const adjs = Array.isArray(res.adjustments) ? res.adjustments : [];
    if (!adjs.length) {
      listEl.innerHTML = '<div class="hint">暂无历史校准记录</div>';
      return;
    }
    listEl.innerHTML = adjs.map((a) => {
      const sign = Number(a.amount_usd) >= 0 ? '+' : '-';
      return `
        <div class="adj-history-row">
          <div>
            <span class="badge ${poolBadgeClass(a.pool)}">${escapeHTML(poolLabel(a.pool))}</span>
            <strong class="num" style="margin-left:6px">${sign}${fmtUSD(Math.abs(Number(a.amount_usd)))}</strong>
            <span class="card-subtitle" style="margin-left:6px">${escapeHTML(fmtTimeShort(a.effective_at))}</span>
            ${a.note ? `<div class="card-subtitle" style="margin-top:2px">${escapeHTML(a.note)}</div>` : ''}
          </div>
          <button class="btn btn-sm btn-danger" type="button" data-del-adj="${a.id}">撤销</button>
        </div>
      `;
    }).join('');
  } catch (err) {
    if (curEl) curEl.textContent = `读取失败：${err.message}`;
  }
}

async function openMemberTGBindModal(m) {
  byId('tg-bind-modal-title').textContent = `生成 Telegram 绑定码 · ${m.name}`;
  const body = byId('tg-bind-modal-body');
  if (body) body.innerHTML = '<div class="hint">正在生成一次性绑定码...</div>';
  byId('tg-bind-modal')?.classList.remove('hidden');
  try {
    const res = await apiFetch(`/api/admin/members/${m.id}/tg-bind-token`, { method: 'POST', body: '{}' });
    const cmd = res.manual_command || `/bind ${res.bind_token}`;
    const linkHtml = res.deep_link
      ? `<div style="margin-top:8px"><a class="btn btn-sm btn-primary" href="${escapeHTML(res.deep_link)}" target="_blank" rel="noopener noreferrer">一键打开 Telegram 绑定 ↗</a></div>`
      : '';
    body.innerHTML = `
      <div class="card-subtitle">有效期 10 分钟，仅可使用一次。请让队友在 Telegram 中私聊 Bot 发送下方指令：</div>
      <div class="tg-bind-code-box">${escapeHTML(cmd)}</div>
      <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center">
        <button class="btn btn-sm" type="button" id="btn-copy-member-tg-cmd">复制绑定指令</button>
        ${linkHtml}
      </div>
    `;
    byId('btn-copy-member-tg-cmd')?.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(cmd);
        showToast('已复制绑定指令');
      } catch {
        showToast('请手动选中复制');
      }
    });
  } catch (err) {
    if (body) body.innerHTML = `<div class="error-text">${escapeHTML(err.message)}</div>`;
  }
}

function renderPoolOverrideControl(poolKey, prefix, setting, summary7d) {
  const input = byId(`override-${prefix}-input`);
  const statusEl = byId(`override-status-${prefix}`);
  const clearBtn = byId(`btn-override-clear-${prefix}`);
  const overrideIso = (setting?.cycle_start_override || '').trim();
  if (input) {
    input.value = overrideIso ? isoToDatetimeLocal(overrideIso) : '';
  }
  if (clearBtn) {
    clearBtn.disabled = !overrideIso;
  }
  if (!statusEl) return;
  if (!overrideIso) {
    statusEl.className = 'badge badge-neutral';
    statusEl.textContent = '默认跟随官方重置日 - 7天';
    return;
  }
  if (summary7d?.cycle_start_is_override) {
    const startText = fmtMonthDayTime(summary7d.effective_cycle_start || overrideIso);
    statusEl.className = 'badge badge-ok num';
    statusEl.textContent = `已生效 · 自 ${startText} 起算`;
    return;
  }
  const setText = fmtMonthDayTime(overrideIso);
  statusEl.className = 'badge badge-warn num';
  statusEl.textContent = setText ? `已设 ${setText}（未生效/已过周期）` : '已设置（当前周期未生效）';
}

function loadAdminPools() {
  const ps = state.adminPools || state.dashboard?.pool_settings || {};
  const pools7d = state.pools7dSummary || (state.dashboard?.window === '7d' ? state.dashboard?.team?.pools : null) || {};
  const formatCalibText = (s) => {
    const c5 = Number(s?.cap_5h_calibrated || 0);
    const c7 = Number(s?.cap_7d_calibrated || 0);
    if (c5 <= 0 && c7 <= 0) return '历史学习基线：暂无';
    return `历史学习基线：5h ${c5 > 0 ? fmtUSD(c5) : '-'} / 7d ${c7 > 0 ? fmtUSD(c7) : '-'}`;
  };
  if (ps.gemini) {
    if (byId('cap-gemini-5h')) byId('cap-gemini-5h').value = ps.gemini.cap_5h_usd;
    if (byId('cap-gemini-7d')) byId('cap-gemini-7d').value = ps.gemini.cap_7d_usd;
    if (byId('cap-gemini-30d')) byId('cap-gemini-30d').value = ps.gemini.cap_30d_usd || '';
    if (byId('calib-status-gemini')) byId('calib-status-gemini').textContent = formatCalibText(ps.gemini);
  }
  renderPoolOverrideControl('gemini', 'gemini', ps.gemini, pools7d.gemini);

  if (ps.claude_gpt) {
    if (byId('cap-claude-5h')) byId('cap-claude-5h').value = ps.claude_gpt.cap_5h_usd;
    if (byId('cap-claude-7d')) byId('cap-claude-7d').value = ps.claude_gpt.cap_7d_usd;
    if (byId('cap-claude-30d')) byId('cap-claude-30d').value = ps.claude_gpt.cap_30d_usd || '';
    if (byId('calib-status-claude')) byId('calib-status-claude').textContent = formatCalibText(ps.claude_gpt);
  }
  renderPoolOverrideControl('claude_gpt', 'claude', ps.claude_gpt, pools7d.claude_gpt);
}

/* ===== 一级页面 4：通知与告警 ===== */
function maskTGUserID(uid) {
  const s = String(uid || '').trim();
  if (!s) return '';
  if (s.length <= 4) return `${s.slice(0, 1)}***`;
  return `${s.slice(0, 2)}***${s.slice(-2)}`;
}

function isFutureISO(iso) {
  const s = String(iso || '').trim();
  if (!s) return false;
  const ts = Date.parse(s);
  return !Number.isNaN(ts) && ts > Date.now();
}

function syncTelegramMuteStatusUI(mutedUntil) {
  const muteStatus = byId('tg-muted-status');
  const clearBtn = byId('btn-clear-tg-mute');
  const active = isFutureISO(mutedUntil);
  if (muteStatus) {
    muteStatus.className = active ? 'badge badge-warn num' : 'badge badge-neutral';
    muteStatus.textContent = active ? `静音至 ${fmtTimeShort(mutedUntil)}` : '当前未手动静音';
  }
  if (clearBtn) {
    clearBtn.classList.toggle('hidden', !active);
  }
}

async function loadAdminTelegram() {
  try {
    const res = await apiFetch('/api/admin/telegram');
    const cfg = res.telegram || {};
    state.adminTelegram = cfg;
    if (byId('tg-enabled')) byId('tg-enabled').checked = Boolean(cfg.enabled);
    if (byId('tg-allow-code-bind')) byId('tg-allow-code-bind').checked = cfg.allow_member_code_bind !== false;
    if (byId('tg-bot-token')) byId('tg-bot-token').value = cfg.bot_token || '';
    if (byId('tg-group-chat-id')) byId('tg-group-chat-id').value = cfg.group_chat_id || '';
    if (byId('tg-admin-chat-id')) byId('tg-admin-chat-id').value = cfg.admin_chat_id || '';
    if (byId('tg-warn-target')) byId('tg-warn-target').value = cfg.notify_warn_target || 'admin';
    if (byId('tg-critical-target')) byId('tg-critical-target').value = cfg.notify_critical_target || 'both';
    if (byId('tg-digest-target')) byId('tg-digest-target').value = cfg.notify_digest_target || 'group';
    if (byId('tg-digest-enabled')) byId('tg-digest-enabled').checked = Boolean(cfg.digest_enabled);
    if (byId('tg-digest-hour')) byId('tg-digest-hour').value = String(cfg.digest_hour ?? 22);
    if (byId('tg-gap-pct')) byId('tg-gap-pct').value = String(cfg.gap_alert_pct ?? 15);
    if (byId('tg-pool-thresholds')) byId('tg-pool-thresholds').value = cfg.pool_low_thresholds || '50,20,10';
    if (byId('tg-silent-start')) byId('tg-silent-start').value = String(cfg.silent_start_hour ?? 23);
    if (byId('tg-silent-end')) byId('tg-silent-end').value = String(cfg.silent_end_hour ?? 8);

    const enabled = Boolean(cfg.enabled);
    const badge = byId('tg-enabled-badge');
    if (badge) {
      badge.className = enabled ? 'badge badge-ok' : 'badge badge-neutral';
      badge.textContent = enabled ? '已启用' : '未启用';
    }
    const headBadge = byId('tg-head-enabled-badge');
    if (headBadge) {
      headBadge.className = enabled ? 'badge badge-ok' : 'badge badge-neutral';
      headBadge.textContent = enabled ? 'Bot 已启用' : 'Bot 未启用';
    }

    const hasEnv = Boolean(cfg.has_env_fallback);
    const hasCustomTok = Boolean(String(cfg.bot_token || '').trim());
    const envBadge = byId('tg-env-fallback-badge');
    if (envBadge) {
      envBadge.classList.toggle('hidden', !hasEnv);
      envBadge.textContent = hasCustomTok ? '存在全局环境变量兜底' : '已继承全局环境变量';
    }
    const tokHint = byId('tg-bot-token-hint');
    if (tokHint) {
      if (hasEnv && !hasCustomTok) {
        tokHint.textContent = '已自动继承服务端全局 AGY_QUOTA_TG_BOT_TOKEN，留空即继续沿用；如需为本车队配置独立 Bot 可直接填写覆盖。';
      } else if (hasEnv && hasCustomTok) {
        tokHint.textContent = '当前已配置车队独立 Token（已脱敏，留空或保留 *** 不修改）；服务端同时存在全局 AGY_QUOTA_TG_BOT_TOKEN 兜底。';
      } else {
        tokHint.textContent = '留空或保留 *** 不修改；也可通过服务端环境变量 AGY_QUOTA_TG_BOT_TOKEN 全局兜底。';
      }
    }

    const bindStatus = byId('tg-allow-code-bind-status');
    if (bindStatus) {
      bindStatus.className = 'badge badge-neutral';
      bindStatus.textContent = '切换即自动保存';
    }
    syncTelegramMuteStatusUI(cfg.muted_until);
  } catch (err) {
    showToast(err.message, true);
  }
}

function parseNumericInput(id, fallback) {
  const raw = String(byId(id)?.value ?? '').trim();
  if (raw === '') return fallback;
  const n = Number(raw);
  return Number.isFinite(n) ? n : fallback;
}

async function saveTelegramConfig(e) {
  e.preventDefault();
  const submitBtn = byId('btn-save-tg-config');
  if (submitBtn) submitBtn.disabled = true;
  try {
    const payload = {
      enabled: Boolean(byId('tg-enabled')?.checked),
      allow_member_code_bind: Boolean(byId('tg-allow-code-bind')?.checked),
      bot_token: (byId('tg-bot-token')?.value || '').trim(),
      group_chat_id: (byId('tg-group-chat-id')?.value || '').trim(),
      admin_chat_id: (byId('tg-admin-chat-id')?.value || '').trim(),
      notify_warn_target: byId('tg-warn-target')?.value || 'admin',
      notify_critical_target: byId('tg-critical-target')?.value || 'both',
      notify_digest_target: byId('tg-digest-target')?.value || 'group',
      digest_enabled: Boolean(byId('tg-digest-enabled')?.checked),
      digest_hour: parseNumericInput('tg-digest-hour', 22),
      gap_alert_pct: parseNumericInput('tg-gap-pct', 15),
      pool_low_thresholds: (byId('tg-pool-thresholds')?.value || '50,20,10').trim(),
      silent_start_hour: parseNumericInput('tg-silent-start', 23),
      silent_end_hour: parseNumericInput('tg-silent-end', 8),
    };
    await apiFetch('/api/admin/telegram', { method: 'PUT', body: JSON.stringify(payload) });
    showToast('Telegram 配置已保存并热重载');
    await loadAdminTelegram();
  } catch (err) {
    showToast(err.message, true);
  } finally {
    if (submitBtn) submitBtn.disabled = false;
  }
}

async function saveAllowMemberCodeBindToggle(e) {
  const input = e.target;
  const nextVal = Boolean(input?.checked);
  const statusEl = byId('tg-allow-code-bind-status');
  const saved = state.adminTelegram || {};
  input.disabled = true;
  if (statusEl) {
    statusEl.className = 'badge badge-neutral';
    statusEl.textContent = '保存中...';
  }
  try {
    const payload = {
      enabled: Boolean(saved.enabled),
      allow_member_code_bind: nextVal,
      bot_token: '',
      group_chat_id: saved.group_chat_id || '',
      admin_chat_id: saved.admin_chat_id || '',
      notify_warn_target: saved.notify_warn_target || 'admin',
      notify_critical_target: saved.notify_critical_target || 'both',
      notify_digest_target: saved.notify_digest_target || 'group',
      digest_enabled: Boolean(saved.digest_enabled),
      digest_hour: Number(saved.digest_hour ?? 22),
      gap_alert_pct: Number(saved.gap_alert_pct ?? 15),
      pool_low_thresholds: saved.pool_low_thresholds || '50,20,10',
      silent_start_hour: Number(saved.silent_start_hour ?? 23),
      silent_end_hour: Number(saved.silent_end_hour ?? 8),
    };
    const res = await apiFetch('/api/admin/telegram', { method: 'PUT', body: JSON.stringify(payload) });
    if (res.telegram) {
      state.adminTelegram = res.telegram;
    } else {
      state.adminTelegram = { ...saved, allow_member_code_bind: nextVal };
    }
    if (statusEl) {
      statusEl.className = 'badge badge-ok';
      statusEl.textContent = '已保存';
    }
    showToast(nextVal ? '已开启成员「拼车码 + 邮箱」自助绑定' : '已关闭成员「拼车码 + 邮箱」自助绑定');
  } catch (err) {
    input.checked = !nextVal;
    if (statusEl) {
      statusEl.className = 'badge badge-danger';
      statusEl.textContent = '保存失败';
    }
    showToast(err.message, true);
  } finally {
    input.disabled = false;
  }
}

async function applyTelegramMute(explicitDuration = '') {
  const dur = explicitDuration || (byId('tg-mute-preset')?.value || '');
  if (!dur) {
    showToast('请先选择静音时长或解除静音', true);
    return;
  }
  const applyBtn = byId('btn-apply-tg-mute');
  const clearBtn = byId('btn-clear-tg-mute');
  if (applyBtn) applyBtn.disabled = true;
  if (clearBtn) clearBtn.disabled = true;
  try {
    await apiFetch('/api/admin/telegram/mute', {
      method: 'POST',
      body: JSON.stringify({ carpool_id: state.carpool?.id || 0, duration: dur }),
    });
    if (byId('tg-mute-preset')) byId('tg-mute-preset').value = '';
    showToast(dur === 'off' ? '已解除车队告警静音' : `已设置车队静音 ${dur}`);
    await loadAdminTelegram();
  } catch (err) {
    showToast(err.message, true);
  } finally {
    if (applyBtn) applyBtn.disabled = false;
    if (clearBtn) clearBtn.disabled = false;
  }
}

function renderTelegramMembersTable() {
  const tbody = byId('tg-members-tbody');
  if (!tbody) return;
  const members = state.adminMembers || [];
  const boundCount = members.filter((m) => Boolean(String(m.tg_user_id || '').trim())).length;

  const summaryEl = byId('tg-members-bind-summary');
  if (summaryEl) {
    summaryEl.className = boundCount > 0 ? 'badge badge-ok num' : 'badge badge-neutral num';
    summaryEl.textContent = `已绑定 ${boundCount} / ${members.length} 人`;
  }
  const headBound = byId('tg-head-bound-badge');
  if (headBound) {
    headBound.className = boundCount > 0 ? 'badge badge-gemini num' : 'badge badge-neutral num';
    headBound.textContent = `个人绑定 ${boundCount}/${members.length}`;
  }

  if (!members.length) {
    tbody.innerHTML = '<tr class="tg-empty-row"><td colspan="7" class="empty-state">当前车队暂无成员，可先在「成员管理」添加成员或分享拼车码上车</td></tr>';
    return;
  }

  const renderSwitch = (m, prefKey, checked, label, bound) => `
    <span class="tg-switch-cell-wrap" title="${bound ? escapeHTML(`切换 ${m.name} 的${label}`) : '成员绑定 Telegram 后可调整'}">
      <label class="tg-switch tg-switch-sm">
        <input
          type="checkbox"
          role="switch"
          data-tg-pref="${prefKey}"
          data-member-id="${m.id}"
          aria-label="${escapeHTML(`${m.name} ${label}`)}"
          ${checked ? 'checked' : ''}
          ${bound ? '' : 'disabled'}
        />
        <span class="tg-switch-track" aria-hidden="true"></span>
      </label>
    </span>
  `;

  tbody.innerHTML = members.map((m) => {
    const rawUID = String(m.tg_user_id || '').trim();
    const bound = Boolean(rawUID);
    const maskedUID = maskTGUserID(rawUID);
    const alertsOn = m.tg_notify_alerts !== false;
    const digestOn = m.tg_notify_digest !== false;
    const poolLowOn = m.tg_notify_pool_low !== false;
    const isMuted = bound && isFutureISO(m.tg_muted_until);

    const bindCell = bound
      ? `<span class="tg-bind-state-cell"><span class="badge badge-ok">已绑定</span><code class="account-email-code num">${escapeHTML(maskedUID)}</code></span>`
      : '<span class="badge badge-neutral">未绑定</span>';

    const muteCell = !bound
      ? '<span class="card-subtitle">—</span>'
      : isMuted
        ? `<span class="tg-mute-cell"><span class="badge badge-warn num">静音至 ${escapeHTML(fmtTimeShort(m.tg_muted_until))}</span><button class="btn btn-sm" type="button" data-tg-unmute-member="${m.id}">解除</button></span>`
        : '<span class="card-subtitle">正常接收</span>';

    const actionCell = bound
      ? `<button class="btn btn-sm" type="button" data-tg-gen-bind="${m.id}">重发绑定码</button>`
      : `<button class="btn btn-sm btn-primary" type="button" data-tg-gen-bind="${m.id}">生成绑定码</button>`;

    return `
      <tr class="${bound ? '' : 'tg-member-row-unbound'}">
        <td class="tg-member-col-ident">
          <div class="tg-member-cell-name">
            <span>${escapeHTML(m.name)}</span>
            ${m.role === 'captain' ? '<span class="badge badge-gemini">车主</span>' : ''}
            ${m.enabled === false ? '<span class="badge badge-danger">已禁用</span>' : ''}
          </div>
          <div class="tg-member-cell-email">${escapeHTML(m.email || '未填邮箱')}</div>
        </td>
        <td data-label="TG 绑定状态">${bindCell}</td>
        <td class="text-center" data-label="个人配额告警">${renderSwitch(m, 'notify_alerts', alertsOn, '个人配额告警', bound)}</td>
        <td class="text-center" data-label="个人每日简报">${renderSwitch(m, 'notify_digest', digestOn, '个人每日简报', bound)}</td>
        <td class="text-center" data-label="共享池低水位提醒">${renderSwitch(m, 'notify_pool_low', poolLowOn, '共享池低水位提醒', bound)}</td>
        <td data-label="个人静音状态">${muteCell}</td>
        <td class="text-right" data-label="快捷操作">${actionCell}</td>
      </tr>
    `;
  }).join('');
}

async function handleAdminMemberTGPrefToggle(e) {
  const input = e.target.closest('input[data-tg-pref][data-member-id]');
  if (!input) return;
  const memberId = Number(input.dataset.memberId);
  const prefKey = input.dataset.tgPref;
  const nextVal = Boolean(input.checked);
  const cpId = Number(state.carpool?.id || 0);
  if (!memberId || !cpId || !prefKey) return;

  const prefLabelMap = {
    notify_alerts: '个人配额告警',
    notify_digest: '个人每日简报',
    notify_pool_low: '共享池低水位提醒',
  };
  const m = state.adminMembers.find((x) => Number(x.id) === memberId);
  input.disabled = true;
  try {
    const res = await apiFetch(`/api/admin/carpools/${cpId}/members/${memberId}/telegram/prefs`, {
      method: 'PUT',
      body: JSON.stringify({ [prefKey]: nextVal }),
    });
    if (res.member) {
      const idx = state.adminMembers.findIndex((x) => Number(x.id) === memberId);
      if (idx >= 0) {
        state.adminMembers[idx] = { ...state.adminMembers[idx], ...res.member };
      }
    }
    renderTelegramMembersTable();
    showToast(`已${nextVal ? '开启' : '关闭'}「${m?.name || '成员'}」的${prefLabelMap[prefKey] || '推送设置'}`);
  } catch (err) {
    input.checked = !nextVal;
    input.disabled = false;
    showToast(err.message, true);
  }
}

async function handleAdminMemberTGActionClick(e) {
  const bindBtn = e.target.closest('button[data-tg-gen-bind]');
  if (bindBtn) {
    const memberId = Number(bindBtn.dataset.tgGenBind);
    const m = state.adminMembers.find((x) => Number(x.id) === memberId);
    if (m) await openMemberTGBindModal(m);
    return;
  }
  const unmuteBtn = e.target.closest('button[data-tg-unmute-member]');
  if (unmuteBtn) {
    const memberId = Number(unmuteBtn.dataset.tgUnmuteMember);
    const cpId = Number(state.carpool?.id || 0);
    const m = state.adminMembers.find((x) => Number(x.id) === memberId);
    if (!memberId || !cpId) return;
    unmuteBtn.disabled = true;
    try {
      const res = await apiFetch(`/api/admin/carpools/${cpId}/members/${memberId}/telegram/prefs`, {
        method: 'PUT',
        body: JSON.stringify({ mute_duration: 'off' }),
      });
      if (res.member) {
        const idx = state.adminMembers.findIndex((x) => Number(x.id) === memberId);
        if (idx >= 0) {
          state.adminMembers[idx] = { ...state.adminMembers[idx], ...res.member };
        }
      }
      renderTelegramMembersTable();
      showToast(`已解除「${m?.name || '成员'}」的个人静音`);
    } catch (err) {
      unmuteBtn.disabled = false;
      showToast(err.message, true);
    }
  }
}

async function loadAdminAlerts() {
  try {
    const res = await apiFetch('/api/admin/alerts?limit=100');
    state.adminAlerts = Array.isArray(res.alerts) ? res.alerts : [];
    const tbody = byId('admin-alerts-tbody');
    if (!tbody) return;
    if (!state.adminAlerts.length) {
      tbody.innerHTML = '<tr><td colspan="5" class="empty-state">暂无告警触发记录</td></tr>';
      return;
    }
    tbody.innerHTML = state.adminAlerts.map((a) => {
      const sevCls = a.severity === 'critical' ? 'badge-danger' : a.severity === 'warn' ? 'badge-warn' : 'badge-neutral';
      const sevText = a.severity === 'critical' ? '紧急' : a.severity === 'warn' ? '预警' : '通知';
      return `
        <tr>
          <td class="num" style="white-space:nowrap">${escapeHTML(fmtTimeShort(a.sent_at))}</td>
          <td><span class="badge ${sevCls}">${sevText}</span></td>
          <td><code>${escapeHTML(a.rule_key || '')}</code></td>
          <td><strong>${escapeHTML(a.title || '')}</strong></td>
          <td><span class="card-subtitle">${escapeHTML(a.message || '')}</span></td>
        </tr>
      `;
    }).join('');
  } catch (err) {
    showToast(err.message, true);
  }
}

/* ===== 一级页面 5：车队与安全 ===== */
async function toggleRevealCarpoolCode() {
  const cp = state.carpool;
  if (!cp) return;
  const displayEl = byId('setting-carpool-code-hint');
  const btn = byId('btn-reveal-code');
  const noteEl = byId('setting-carpool-code-note');
  if (state.revealedCode && state.revealedCodeCarpoolId === cp.id) {
    state.revealedCode = '';
    state.revealedCodeCarpoolId = 0;
    if (displayEl) displayEl.textContent = cp.code_hint || '-';
    if (btn) btn.textContent = '显示';
    return;
  }
  if (btn) btn.disabled = true;
  try {
    const res = await apiFetch('/api/carpool/reveal-code', { method: 'POST', body: '{}' });
    state.revealedCode = res.carpool_code || '';
    state.revealedCodeCarpoolId = cp.id;
    if (displayEl) displayEl.textContent = state.revealedCode || cp.code_hint || '-';
    if (btn) btn.textContent = '隐藏';
    noteEl?.classList.add('hidden');
  } catch (err) {
    if (noteEl) {
      noteEl.textContent = err.message;
      noteEl.classList.remove('hidden');
    } else {
      showToast(err.message, true);
    }
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function copyCarpoolCode() {
  const cp = state.carpool;
  if (!cp) return;
  let plain = state.revealedCode && state.revealedCodeCarpoolId === cp.id ? state.revealedCode : '';
  if (!plain) {
    try {
      const res = await apiFetch('/api/carpool/reveal-code', { method: 'POST', body: '{}' });
      plain = res.carpool_code || '';
    } catch (err) {
      showToast(err.message, true);
      return;
    }
  }
  if (!plain) {
    showToast('当前拼车码不可读取，请先轮换一次拼车码', true);
    return;
  }
  try {
    await navigator.clipboard.writeText(plain);
    showToast('已复制完整拼车码');
  } catch {
    showToast('请点击「显示」后手动复制');
  }
}
async function loadAdminCarpoolSettings() {
  try {
    const res = await apiFetch('/api/carpool/settings');
    if (res.carpool) state.carpool = res.carpool;
    renderCarpoolMgmtPage();
    renderOwnerNavMeta();
  } catch (err) {
    showToast(err.message, true);
  }
}

function renderCarpoolMgmtPage() {
  const cp = state.carpool;
  if (!cp) return;
  if (byId('mgmt-carpool-name')) byId('mgmt-carpool-name').textContent = cp.name;
  if (byId('mgmt-carpool-meta')) {
    byId('mgmt-carpool-meta').textContent = `当前 ${cp.used_seats} 人在车 · 不限人数自由拼车`;
  }
  if (byId('setting-carpool-name')) byId('setting-carpool-name').value = cp.name || '';
  if (byId('setting-carpool-plan-name')) byId('setting-carpool-plan-name').value = cp.plan_name || '';
  if (state.revealedCodeCarpoolId !== cp.id) {
    state.revealedCode = '';
    state.revealedCodeCarpoolId = 0;
  }
  if (byId('setting-carpool-code-hint')) {
    byId('setting-carpool-code-hint').textContent =
      state.revealedCode && state.revealedCodeCarpoolId === cp.id ? state.revealedCode : (cp.code_hint || '-');
  }
  if (byId('btn-reveal-code')) {
    byId('btn-reveal-code').textContent =
      state.revealedCode && state.revealedCodeCarpoolId === cp.id ? '隐藏' : '显示';
  }
  byId('setting-carpool-code-note')?.classList.add('hidden');
  if (byId('setting-strict-match')) byId('setting-strict-match').checked = cp.strict_account_match !== false;

  const lockBadge = byId('mgmt-carpool-lock-badge');
  const toggleBtn = byId('btn-toggle-lock');
  if (lockBadge && toggleBtn) {
    if (cp.locked) {
      lockBadge.className = 'badge badge-warn';
      lockBadge.textContent = '站长已手动锁车';
      toggleBtn.textContent = '解除手动锁车';
    } else {
      lockBadge.className = 'badge badge-ok';
      lockBadge.textContent = '开放上车中';
      toggleBtn.textContent = '手动锁车';
    }
  }
}

async function loadOwnerCarpools() {
  try {
    const res = await apiFetch('/api/owner/carpools');
    state.carpools = Array.isArray(res.carpools) ? res.carpools : [];
    renderOwnerCarpoolSwitcher();

    const cntEl = byId('owner-carpools-count');
    if (cntEl) cntEl.textContent = `共 ${state.carpools.length} 辆车队`;

    const listEl = byId('owner-carpools-list');
    if (!listEl) return;
    listEl.innerHTML = state.carpools.map((cp) => {
      const isActive = state.carpool && cp.id === state.carpool.id;
      const statusBadge = cp.locked
        ? '<span class="badge badge-warn">手动锁车</span>'
        : '<span class="badge badge-ok">开放上车</span>';
      const filterBadge = cp.strict_account_match !== false
        ? '<span class="badge badge-ok">严格过滤</span>'
        : '<span class="badge badge-neutral">宽松过滤</span>';
      return `
        <div class="carpool-list-row${isActive ? ' is-active' : ''}">
          <div class="carpool-list-info">
            <div class="carpool-list-title">
              <span>${escapeHTML(cp.name)}</span>
              ${isActive ? '<span class="badge badge-gemini">当前管理</span>' : ''}
              ${statusBadge}
              ${filterBadge}
            </div>
            <div class="carpool-list-meta">
              <span class="account-email-code">${escapeHTML(cp.code_hint)}</span>
              <span class="num">${cp.used_seats} 人在车</span>
            </div>
          </div>
          <div class="carpool-list-actions">
            ${!isActive ? `<button class="btn btn-sm btn-primary" data-switch-cp="${cp.id}" type="button">切换管理</button>` : ''}
            ${!isActive && state.carpools.length > 1 ? `<button class="btn btn-sm btn-danger" data-del-cp="${cp.id}" type="button">删除</button>` : ''}
          </div>
        </div>
      `;
    }).join('');
  } catch (err) {
    showToast(err.message, true);
  }
}

init().catch((err) => {
  console.error('[agy-quota] 启动兜底捕获:', err);
  showLoginView(`页面启动异常（${err?.message || '请强制刷新重试'}），请按 Ctrl+F5 强制刷新`);
});
