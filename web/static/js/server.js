import {
  apiFetch,
  escapeHTML,
  fmtPct,
  fmtTimeShort,
  fmtTokens,
  fmtUSD,
  poolBadgeClass,
  poolLabel,
  renderMemberCardHTML,
  roleLabel,
  showToast,
} from '/static/js/utils.js';

const state = {
  role: '',
  isOwner: false,
  isCaptain: false,
  canManageCarpool: false,
  member: null,
  carpool: null,
  carpools: [],
  window: '7d',
  pool: 'all',
  dashboard: null,
  adminTab: 'carpool',
  peekCode: '',
  peekData: null,
  welcomeToken: '',
};

const loginView = document.getElementById('login-view');
const appView = document.getElementById('app-view');

async function init() {
  bindEvents();
  try {
    const me = await apiFetch('/api/auth/me');
    if (me.authenticated && me.carpool) {
      applyAuthState(me);
      showDashboardView();
      await loadDashboard();
    } else {
      showLoginView();
    }
  } catch {
    showLoginView();
  }
}

function applyAuthState(me) {
  state.role = me.role || '';
  state.isOwner = Boolean(me.is_owner);
  state.isCaptain = Boolean(me.is_captain);
  state.canManageCarpool = Boolean(me.can_manage_carpool || me.is_owner || me.is_captain);
  state.member = me.member || null;
  state.carpool = me.carpool || null;
  state.carpools = Array.isArray(me.carpools) ? me.carpools : [];
}

function showLoginView() {
  loginView.classList.remove('hidden');
  appView.classList.add('hidden');
  resetPeekPanel();
}

function resetPeekPanel() {
  state.peekCode = '';
  state.peekData = null;
  document.getElementById('peek-form').classList.remove('hidden');
  document.getElementById('peek-result').classList.add('hidden');
  document.getElementById('login-error').classList.add('hidden');
  document.getElementById('join-error').classList.add('hidden');
}

function showDashboardView() {
  loginView.classList.add('hidden');
  appView.classList.remove('hidden');

  const isViewer = state.role === 'viewer';
  document.getElementById('btn-open-admin').classList.toggle('hidden', !state.canManageCarpool);
  document.getElementById('btn-banner-pricing').classList.toggle('hidden', !state.canManageCarpool);
  document.getElementById('btn-open-calibrate').classList.toggle('hidden', isViewer);

  const cpName = state.carpool?.name || 'AGY 拼车额度监控';
  document.getElementById('topbar-carpool-name').textContent = cpName;
  const roleBadge = document.getElementById('topbar-role-badge');
  roleBadge.textContent = roleLabel(state.role);
  roleBadge.className = 'badge ' + (state.isOwner ? 'badge-claude' : state.isCaptain ? 'badge-gemini' : 'badge-neutral');

  const who = state.isOwner
    ? '站长管理视角'
    : state.member
      ? `当前成员：${state.member.name}（${roleLabel(state.role)}）`
      : '队友只读视角（不占座）';
  document.getElementById('topbar-user-info').textContent = `${who} · Ultra 20x 四人拼车账本`;

  renderOwnerCarpoolSwitcher();
  renderWelcomeTokenBanner();
}

function renderOwnerCarpoolSwitcher() {
  const sel = document.getElementById('owner-carpool-switcher');
  if (!state.isOwner || !state.carpools.length) {
    sel.classList.add('hidden');
    return;
  }
  sel.classList.remove('hidden');
  sel.innerHTML = state.carpools.map((cp) => `
    <option value="${cp.id}" ${state.carpool && cp.id === state.carpool.id ? 'selected' : ''}>
      ${escapeHTML(cp.name)}（${cp.used_seats}/${cp.max_seats}座）
    </option>
  `).join('');
}

function renderWelcomeTokenBanner() {
  const box = document.getElementById('welcome-token-banner');
  if (!state.welcomeToken) {
    box.classList.add('hidden');
    return;
  }
  document.getElementById('welcome-token-title').textContent =
    `上车成功！欢迎 ${state.member?.name || ''}（${state.isCaptain ? '你是本车首位车主' : '乘客'}）`;
  document.getElementById('welcome-token-value').textContent = state.welcomeToken;
  box.classList.remove('hidden');
}

function normalizeCodeInput(raw) {
  return String(raw || '').toUpperCase().replace(/\s+/g, '');
}

function bindEvents() {
  // 自动归一化拼车码输入（去空格、转大写）
  const codeInput = document.getElementById('carpool-code-input');
  codeInput.addEventListener('input', () => {
    const pos = codeInput.selectionStart;
    const norm = normalizeCodeInput(codeInput.value);
    if (codeInput.value !== norm) {
      codeInput.value = norm;
      try {
        codeInput.setSelectionRange(pos, pos);
      } catch {}
    }
  });

  // 第一步：验证拼车码
  document.getElementById('peek-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('login-error');
    const btn = document.getElementById('peek-submit');
    const code = normalizeCodeInput(codeInput.value);
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      const res = await apiFetch('/api/carpool/peek', {
        method: 'POST',
        body: JSON.stringify({ code }),
      });
      state.peekCode = code;
      state.peekData = res.carpool;
      renderPeekResult(res.carpool);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    } finally {
      btn.disabled = false;
    }
  });

  // 第二步（情况 A）：首次上车占座
  document.getElementById('join-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('join-error');
    const btn = document.getElementById('join-submit');
    const name = document.getElementById('join-nickname').value.trim();
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      const res = await apiFetch('/api/carpool/join', {
        method: 'POST',
        body: JSON.stringify({ code: state.peekCode, name, client: 'web' }),
      });
      state.welcomeToken = res.device_token || '';
      document.getElementById('join-nickname').value = '';
      codeInput.value = '';
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      showDashboardView();
      await loadDashboard();
      showToast(`已成功上车「${state.carpool.name}」`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    } finally {
      btn.disabled = false;
    }
  });

  // 第二步（情况 B）：只读进入看板
  document.getElementById('btn-enter-readonly').addEventListener('click', async () => {
    const errEl = document.getElementById('join-error');
    const btn = document.getElementById('btn-enter-readonly');
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      await apiFetch('/api/carpool/enter', {
        method: 'POST',
        body: JSON.stringify({ code: state.peekCode }),
      });
      state.welcomeToken = '';
      codeInput.value = '';
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      showDashboardView();
      await loadDashboard();
      showToast(`已以队友只读身份进入「${state.carpool.name}」`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    } finally {
      btn.disabled = false;
    }
  });

  document.getElementById('btn-reset-peek').addEventListener('click', () => {
    resetPeekPanel();
    codeInput.focus();
  });

  // 站长登录
  document.getElementById('owner-login-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('owner-login-error');
    const btn = document.getElementById('owner-login-submit');
    const ownerKey = document.getElementById('owner-key-input').value.trim();
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      await apiFetch('/api/owner/login', {
        method: 'POST',
        body: JSON.stringify({ owner_key: ownerKey }),
      });
      document.getElementById('owner-key-input').value = '';
      state.welcomeToken = '';
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      showDashboardView();
      await loadDashboard();
      showToast('站长登录成功');
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    } finally {
      btn.disabled = false;
    }
  });

  // 站长切换车队下拉框
  document.getElementById('owner-carpool-switcher').addEventListener('change', async (e) => {
    const cpId = Number(e.target.value);
    if (!cpId) return;
    await switchOwnerCarpool(cpId);
  });

  // 一次性欢迎 Token 提示卡按钮
  document.getElementById('btn-copy-welcome-token').addEventListener('click', async () => {
    if (!state.welcomeToken) return;
    try {
      await navigator.clipboard.writeText(state.welcomeToken);
      showToast('已复制设备 Token');
    } catch {
      showToast('请手动选中上方设备 Token 复制');
    }
  });
  document.getElementById('btn-dismiss-welcome-token').addEventListener('click', () => {
    state.welcomeToken = '';
    renderWelcomeTokenBanner();
  });

  // 顶部醒目横幅一步绑定拼车 Google 邮箱
  document.getElementById('inline-bind-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const emailInput = document.getElementById('inline-bind-email');
    const strictInput = document.getElementById('inline-bind-strict');
    const btn = document.getElementById('inline-bind-submit');
    const raw = emailInput.value.trim();
    if (!raw) {
      showToast('请输入拼车 Google 邮箱', true);
      return;
    }
    btn.disabled = true;
    try {
      await apiFetch('/api/carpool/settings', {
        method: 'PUT',
        body: JSON.stringify({
          bound_accounts: raw,
          strict_account_match: strictInput.checked,
        }),
      });
      emailInput.value = '';
      showToast('已绑定拼车 Google 邮箱！所有在线队友的采集器将在 15 秒内自动同步');
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    } finally {
      btn.disabled = false;
    }
  });

  // 退出登录
  document.getElementById('btn-logout').addEventListener('click', async () => {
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
    state.welcomeToken = '';
    showLoginView();
    showToast('已退出登录');
  });

  // 刷新
  document.getElementById('btn-refresh').addEventListener('click', () => loadDashboard(true));

  // 时间窗口切换
  document.getElementById('window-filter').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-window]');
    if (!btn) return;
    state.window = btn.dataset.window;
    document.querySelectorAll('#window-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
    loadDashboard();
  });

  // 池子筛选
  document.getElementById('pool-filter').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-pool]');
    if (!btn) return;
    state.pool = btn.dataset.pool;
    document.querySelectorAll('#pool-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
    loadDashboard();
  });

  // 通用弹窗关闭
  document.querySelectorAll('[data-close-modal]').forEach((btn) => {
    btn.addEventListener('click', () => {
      document.getElementById(btn.dataset.closeModal).classList.add('hidden');
    });
  });

  // 撞限流校准弹窗
  document.getElementById('btn-open-calibrate').addEventListener('click', () => {
    document.getElementById('cal-error').classList.add('hidden');
    if (state.pool === 'gemini' || state.pool === 'claude_gpt') {
      document.getElementById('cal-pool').value = state.pool;
    }
    if (state.window === '5h' || state.window === '7d') {
      document.getElementById('cal-window').value = state.window;
    }
    document.getElementById('calibrate-modal').classList.remove('hidden');
  });

  document.getElementById('calibrate-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('cal-error');
    errEl.classList.add('hidden');
    try {
      const res = await apiFetch('/api/calibrations', {
        method: 'POST',
        body: JSON.stringify({
          pool: document.getElementById('cal-pool').value,
          window_type: document.getElementById('cal-window').value,
          note: document.getElementById('cal-note').value.trim(),
          adopt: document.getElementById('cal-adopt').checked,
        }),
      });
      document.getElementById('cal-note').value = '';
      document.getElementById('calibrate-modal').classList.add('hidden');
      showToast(`已记录 ${poolLabel(res.calibration.pool)} 校准快照：${fmtUSD(res.calibration.total_cost_usd)}`);
      await loadDashboard();
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    }
  });

  // 管理弹窗
  document.getElementById('btn-open-admin').addEventListener('click', () => openAdminModal('carpool'));
  document.getElementById('btn-banner-pricing').addEventListener('click', () => openAdminModal('pricing'));
  document.getElementById('btn-open-account-setting').addEventListener('click', () => openAdminModal('account'));

  document.getElementById('admin-tabs').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-tab]');
    if (!btn) return;
    switchAdminTab(btn.dataset.tab);
  });

  // 车队锁车 / 解锁
  document.getElementById('btn-toggle-lock').addEventListener('click', async () => {
    const currentlyLocked = Boolean(state.carpool?.locked);
    try {
      const res = await apiFetch('/api/carpool/lock', {
        method: 'POST',
        body: JSON.stringify({ locked: !currentlyLocked }),
      });
      state.carpool = res.carpool;
      renderCarpoolMgmtTab();
      showToast(res.carpool.locked ? '已手动锁车，暂停新成员占座' : '已解除手动锁车');
      if (state.isOwner) await loadOwnerCarpools();
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 重设拼车码
  document.getElementById('btn-rotate-code').addEventListener('click', async () => {
    if (!confirm('确认重设当前车队的拼车码？旧拼车码将立即作废（已上车成员的设备 Token 不受影响）。')) return;
    try {
      const res = await apiFetch('/api/carpool/rotate-code', { method: 'POST', body: '{}' });
      state.carpool = res.carpool;
      renderCarpoolMgmtTab();
      revealOneTimeToken(`「${res.carpool.name}」的新拼车码（仅展示一次，旧码已失效）`, res.carpool_code);
      if (state.isOwner) await loadOwnerCarpools();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 站长创建新车队
  document.getElementById('create-carpool-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const name = document.getElementById('new-carpool-name').value.trim();
      const maxSeats = Number(document.getElementById('new-carpool-seats').value || 4);
      const res = await apiFetch('/api/owner/carpools', {
        method: 'POST',
        body: JSON.stringify({ name, max_seats: maxSeats }),
      });
      document.getElementById('new-carpool-name').value = '';
      revealOneTimeToken(`新车队「${res.carpool.name}」的拼车码（仅展示一次，请发给队友）`, res.carpool_code);
      await loadOwnerCarpools();
      showToast(`已创建新车队「${res.carpool.name}」`);
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 车队邮箱绑定设置
  document.getElementById('account-settings-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const boundRaw = document.getElementById('setting-bound-accounts').value.trim();
      const strict = document.getElementById('setting-strict-match').checked;
      const res = await apiFetch('/api/carpool/settings', {
        method: 'PUT',
        body: JSON.stringify({
          bound_accounts: boundRaw,
          strict_account_match: strict,
        }),
      });
      renderAdminAccountSettings(res.settings);
      showToast(boundRaw ? '已保存拼车邮箱绑定规则，在线采集器 15 秒内自动同步' : '已清空邮箱绑定');
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 复制一次性凭据
  document.getElementById('btn-copy-token').addEventListener('click', async () => {
    const val = document.getElementById('one-time-token-value').textContent;
    try {
      await navigator.clipboard.writeText(val);
      showToast('已复制到剪贴板');
    } catch {
      showToast('请手动选中上方内容复制');
    }
  });

  // 新增成员
  document.getElementById('add-member-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const res = await apiFetch('/api/admin/members', {
        method: 'POST',
        body: JSON.stringify({
          name: document.getElementById('new-member-name').value.trim(),
          share_weight: Number(document.getElementById('new-member-weight').value || 1),
          role: document.getElementById('new-member-role').value,
        }),
      });
      document.getElementById('new-member-name').value = '';
      revealOneTimeToken(`已为「${res.member.name}」生成专属设备 Token（仅展示一次）`, res.device_token || res.token);
      await loadAdminMembers();
      if (state.isOwner) await loadOwnerCarpools();
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 保存单价
  document.getElementById('upsert-pricing-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      await apiFetch('/api/admin/pricing', {
        method: 'POST',
        body: JSON.stringify({
          model_pattern: document.getElementById('price-pattern').value.trim(),
          pool: document.getElementById('price-pool').value,
          input_price: Number(document.getElementById('price-in').value),
          cache_read_price: Number(document.getElementById('price-cache').value),
          output_price: Number(document.getElementById('price-out').value),
          note: document.getElementById('price-note').value.trim(),
        }),
      });
      showToast('单价已保存，历史统计已按新单价实时重算');
      await loadAdminPricing();
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 保存池子容量基准
  document.getElementById('pool-form-gemini').addEventListener('submit', (e) => savePoolSetting(e, 'gemini'));
  document.getElementById('pool-form-claude').addEventListener('submit', (e) => savePoolSetting(e, 'claude_gpt'));
}

function renderPeekResult(cp) {
  document.getElementById('peek-form').classList.add('hidden');
  document.getElementById('peek-result').classList.remove('hidden');
  document.getElementById('join-error').classList.add('hidden');

  document.getElementById('peek-carpool-name').textContent = cp.name;
  document.getElementById('peek-seat-summary').textContent =
    `已占 ${cp.used_seats} / ${cp.max_seats} 座 · 剩余 ${cp.remaining_seats} 个空位（${cp.code_hint}）`;

  const lockBadge = document.getElementById('peek-lock-badge');
  if (cp.can_join) {
    lockBadge.className = 'badge badge-ok';
    lockBadge.textContent = `还有 ${cp.remaining_seats} 个空位`;
  } else if (cp.is_full) {
    lockBadge.className = 'badge badge-warn';
    lockBadge.textContent = '已满员锁车';
  } else {
    lockBadge.className = 'badge badge-warn';
    lockBadge.textContent = '已手动锁车';
  }

  const seatsBox = document.getElementById('peek-seats-list');
  const seats = cp.seats || [];
  if (!seats.length) {
    seatsBox.innerHTML = '<span class="card-subtitle">当前车队尚无成员，首位上车将自动成为车主。</span>';
  } else {
    seatsBox.innerHTML = seats.map((s) => `
      <span class="seat-pill">
        <span>${escapeHTML(s.name)}</span>
        ${s.role === 'captain' ? '<span class="seat-pill-tag">车主</span>' : ''}
      </span>
    `).join('');
  }

  document.getElementById('join-form').classList.toggle('hidden', !cp.can_join);
  document.getElementById('peek-locked-note').classList.toggle('hidden', cp.can_join);
  const roBtn = document.getElementById('btn-enter-readonly');
  roBtn.classList.toggle('btn-primary', !cp.can_join);
}

async function switchOwnerCarpool(cpId) {
  try {
    await apiFetch('/api/owner/switch-carpool', {
      method: 'POST',
      body: JSON.stringify({ carpool_id: cpId }),
    });
    const me = await apiFetch('/api/auth/me');
    applyAuthState(me);
    showDashboardView();
    await loadDashboard();
    if (!document.getElementById('admin-modal').classList.contains('hidden')) {
      await refreshAdminModalData();
    }
    showToast(`已切换到「${state.carpool.name}」`);
  } catch (err) {
    showToast(err.message, true);
  }
}

async function savePoolSetting(e, pool) {
  e.preventDefault();
  const prefix = pool === 'gemini' ? 'gemini' : 'claude';
  try {
    await apiFetch(`/api/admin/pools/${pool}`, {
      method: 'PUT',
      body: JSON.stringify({
        cap_5h_usd: Number(document.getElementById(`cap-${prefix}-5h`).value),
        cap_7d_usd: Number(document.getElementById(`cap-${prefix}-7d`).value),
      }),
    });
    showToast(`已更新 ${poolLabel(pool)} 20x 容量基准`);
    await loadDashboard();
  } catch (err) {
    showToast(err.message, true);
  }
}

async function loadDashboard(showFeedback = false) {
  try {
    const data = await apiFetch(`/api/dashboard?window=${encodeURIComponent(state.window)}&pool=${encodeURIComponent(state.pool)}`);
    state.dashboard = data;
    if (data.carpool) {
      state.carpool = data.carpool;
      document.getElementById('topbar-carpool-name').textContent = data.carpool.name;
    }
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

function renderDashboard(data) {
  const { team, members, models, unconfigured_models, trend, recent_rate_limits, recent_calibrations, account_filter } = data;
  const canManage = Boolean(data.can_manage_carpool || state.canManageCarpool);

  // 未绑定拼车 Google 邮箱时的醒目黄色/橙色引导横幅 vs 已绑定绿色状态徽章条
  const unboundHero = document.getElementById('unbound-account-hero');
  const inlineForm = document.getElementById('inline-bind-form');
  const memberNotice = document.getElementById('unbound-member-notice');
  const afBar = document.getElementById('account-filter-bar');
  const afSummary = document.getElementById('account-filter-summary');
  const afBtn = document.getElementById('btn-open-account-setting');

  if (account_filter && account_filter.enabled && account_filter.bound_accounts_mask?.length) {
    unboundHero.classList.add('hidden');
    afBar.classList.remove('hidden');
    afBtn.classList.toggle('hidden', !canManage);
    const displayList = canManage && account_filter.bound_accounts?.length
      ? account_filter.bound_accounts
      : account_filter.bound_accounts_mask;
    const emailsHTML = displayList
      .map((e) => `<span class="account-email-code">${escapeHTML(e)}</span>`)
      .join(' ');
    const modeLabel = account_filter.strict_account_match ? '严格过滤' : '宽松过滤';
    afSummary.innerHTML = `<span class="badge badge-ok"><span class="dot dot-ok"></span>已绑定拼车号</span> ${emailsHTML} <span class="badge badge-neutral">${modeLabel}</span>`;
  } else {
    afBar.classList.add('hidden');
    unboundHero.classList.remove('hidden');
    inlineForm.classList.toggle('hidden', !canManage);
    memberNotice.classList.toggle('hidden', canManage);
  }

  // 未配置单价提醒
  const banner = document.getElementById('unconfigured-banner');
  if (unconfigured_models && unconfigured_models.length > 0) {
    document.getElementById('unconfigured-text').textContent =
      `检测到未配置单价的模型：${unconfigured_models.join('、')}（当前暂按兜底单价估算，建议车主补充精确单价）`;
    banner.classList.remove('hidden');
  } else {
    banner.classList.add('hidden');
  }

  // 顶部三张概览卡
  const totalFillCls = team.usage_pct_of_cap > 100 ? 'fill-danger' : team.usage_pct_of_cap >= 80 ? 'fill-warn' : 'fill-primary';
  const totalCalBadge = team.cap_calibrated
    ? '<span class="badge badge-ok">已限流校准</span>'
    : '<span class="badge badge-warn">参考估算 · 撞限流后点击校准更准</span>';

  const gem = team.pools?.gemini || { cost_usd: 0, cap_usd: 0, usage_pct_of_cap: 0, event_count: 0 };
  const cld = team.pools?.claude_gpt || { cost_usd: 0, cap_usd: 0, usage_pct_of_cap: 0, event_count: 0 };

  document.getElementById('summary-grid').innerHTML = `
    <article class="card">
      <div class="card-header" style="margin-bottom:8px">
        <span class="card-title">全队 20x 总消耗（${escapeHTML(poolLabel(state.pool))}）</span>
        ${totalCalBadge}
      </div>
      <div class="metric-big num">${fmtUSD(team.total_cost_usd)}</div>
      <div class="metric-sub num">${escapeHTML(team.cap_label)}：${fmtUSD(team.pool_cap_usd)}（已用 ${fmtPct(team.usage_pct_of_cap)}）</div>
      <div class="progress-wrap">
        <div class="progress-track">
          <div class="progress-fill ${totalFillCls}" style="width:${Math.min(100, team.usage_pct_of_cap)}%"></div>
        </div>
      </div>
      <div class="kv-row">
        <span class="kv-item">调用 <strong class="num">${team.event_count}</strong> 次</span>
        <span class="kv-item">输入 <strong class="num">${fmtTokens(team.input_tokens)}</strong></span>
        <span class="kv-item">缓存命中率 <strong class="num">${Math.round(team.cache_hit_rate)}%</strong></span>
        <span class="kv-item">输出 <strong class="num">${fmtTokens(team.output_tokens)}</strong></span>
      </div>
    </article>

    <article class="card">
      <div class="card-header" style="margin-bottom:8px">
        <span class="badge badge-gemini">Gemini 池</span>
        ${gem.cap_calibrated ? '<span class="badge badge-ok">已校准</span>' : '<span class="badge badge-neutral">估算基准</span>'}
      </div>
      <div class="metric-big num">${fmtUSD(gem.cost_usd)}</div>
      <div class="metric-sub num">窗口 20x 基准 ${fmtUSD(gem.cap_usd)} · 已用 ${fmtPct(gem.usage_pct_of_cap)}</div>
      <div class="progress-wrap">
        <div class="progress-track">
          <div class="progress-fill fill-gemini" style="width:${Math.min(100, gem.usage_pct_of_cap)}%"></div>
        </div>
      </div>
      <div class="kv-row">
        <span class="kv-item">5h 基准 <strong class="num">${fmtUSD(gem.cap_5h_usd)}</strong></span>
        <span class="kv-item">7d 基准 <strong class="num">${fmtUSD(gem.cap_7d_usd)}</strong></span>
        <span class="kv-item"><strong class="num">${gem.event_count}</strong> 次</span>
      </div>
    </article>

    <article class="card">
      <div class="card-header" style="margin-bottom:8px">
        <span class="badge badge-claude">Claude &amp; GPT 池</span>
        ${cld.cap_calibrated ? '<span class="badge badge-ok">已校准</span>' : '<span class="badge badge-neutral">估算基准</span>'}
      </div>
      <div class="metric-big num">${fmtUSD(cld.cost_usd)}</div>
      <div class="metric-sub num">窗口 20x 基准 ${fmtUSD(cld.cap_usd)} · 已用 ${fmtPct(cld.usage_pct_of_cap)}</div>
      <div class="progress-wrap">
        <div class="progress-track">
          <div class="progress-fill fill-claude" style="width:${Math.min(100, cld.usage_pct_of_cap)}%"></div>
        </div>
      </div>
      <div class="kv-row">
        <span class="kv-item">5h 基准 <strong class="num">${fmtUSD(cld.cap_5h_usd)}</strong></span>
        <span class="kv-item">7d 基准 <strong class="num">${fmtUSD(cld.cap_7d_usd)}</strong></span>
        <span class="kv-item"><strong class="num">${cld.event_count}</strong> 次</span>
      </div>
    </article>
  `;

  const maxSeats = data.carpool?.max_seats || 4;
  document.getElementById('window-range-label').textContent =
    `${fmtTimeShort(data.window_start)} 至 ${fmtTimeShort(data.window_end)} · 已上车 ${team.enabled_members} / ${maxSeats} 人`;

  // 成员卡片
  const membersGrid = document.getElementById('members-grid');
  if (!members || members.length === 0) {
    membersGrid.innerHTML = '<div class="card empty-state" style="grid-column:1/-1">车队尚无成员上车，将拼车码发给队友即可一键占座。</div>';
  } else {
    membersGrid.innerHTML = members.map(renderMemberCardHTML).join('');
  }

  renderTrendChart(trend || []);

  // 全队模型表
  const tbody = document.getElementById('models-tbody');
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

  renderTimeline(recent_rate_limits || [], recent_calibrations || []);
}

function renderTrendChart(buckets) {
  const el = document.getElementById('trend-chart');
  const titleEl = document.getElementById('trend-title');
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

function renderTimeline(rateLimits, calibrations) {
  const el = document.getElementById('events-timeline');
  const canAdopt = state.role !== 'viewer';
  const items = [];

  for (const rl of rateLimits) {
    const adoptedBadge = rl.adopted_window
      ? `<span class="badge badge-ok">已采纳为 ${escapeHTML(rl.adopted_window)} 基准</span>`
      : '<span class="badge badge-warn">待核对 · 自动 429</span>';
    items.push({
      ts: rl.created_at,
      html: `
        <div class="timeline-item ${rl.adopted_window ? '' : 'alert-item'}">
          <div class="timeline-head">
            <div>
              <strong>${escapeHTML(rl.member_name)} 触发限流</strong>
              <span class="badge ${poolBadgeClass(rl.pool)}" style="margin-left:6px">${escapeHTML(poolLabel(rl.pool))}</span>
            </div>
            ${adoptedBadge}
          </div>
          <div class="timeline-body">
            时间：${escapeHTML(fmtTimeShort(rl.created_at))} · 类型：<code>${escapeHTML(rl.error_category)}</code><br/>
            当时全队窗口总消耗：5h <strong class="num">${fmtUSD(rl.total_cost_5h_usd)}</strong> / 7d <strong class="num">${fmtUSD(rl.total_cost_7d_usd)}</strong>
          </div>
          ${!rl.adopted_window && canAdopt ? `
            <div class="timeline-actions">
              <button class="btn btn-sm" data-adopt-rl="${rl.id}" data-win="5h" data-pool="${escapeHTML(rl.pool)}" type="button">采纳为 5h 基准</button>
              <button class="btn btn-sm" data-adopt-rl="${rl.id}" data-win="7d" data-pool="${escapeHTML(rl.pool)}" type="button">采纳为 7d 基准</button>
            </div>
          ` : ''}
        </div>
      `,
    });
  }

  for (const cal of calibrations) {
    const srcMap = {
      auto_429: '自动 429 采纳',
      manual_button: '手动点击校准',
      manual_override: '手动设定',
    };
    items.push({
      ts: cal.created_at,
      html: `
        <div class="timeline-item">
          <div class="timeline-head">
            <div>
              <span class="badge ${poolBadgeClass(cal.pool)}">${escapeHTML(poolLabel(cal.pool))}</span>
              <strong style="margin-left:6px" class="num">${escapeHTML(cal.window_type)} = ${fmtUSD(cal.total_cost_usd)}</strong>
            </div>
            <span class="badge ${cal.adopted ? 'badge-ok' : 'badge-neutral'}">${cal.adopted ? '已采纳基准' : escapeHTML(srcMap[cal.source] || cal.source)}</span>
          </div>
          <div class="timeline-body">
            ${escapeHTML(fmtTimeShort(cal.created_at))} · 操作人：${escapeHTML(cal.reported_by_name || '系统')}${cal.note ? ' · ' + escapeHTML(cal.note) : ''}
          </div>
        </div>
      `,
    });
  }

  items.sort((a, b) => (b.ts || '').localeCompare(a.ts || ''));
  if (!items.length) {
    el.innerHTML = '<div class="empty-state">暂无限流或校准记录。遇到限流时点击顶部「刚刚撞限流了」即可快速标定 20x 池子容量。</div>';
    return;
  }
  el.innerHTML = items.slice(0, 12).map((i) => i.html).join('');

  el.querySelectorAll('[data-adopt-rl]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      try {
        await apiFetch(`/api/rate-limits/${btn.dataset.adoptRl}/adopt`, {
          method: 'POST',
          body: JSON.stringify({
            window_type: btn.dataset.win,
            pool: btn.dataset.pool === 'unknown' ? 'gemini' : btn.dataset.pool,
          }),
        });
        showToast(`已采纳为 ${btn.dataset.win} 20x 容量基准`);
        await loadDashboard();
      } catch (err) {
        showToast(err.message, true);
      }
    });
  });
}

/* ===== 车主 / 站长管理抽屉逻辑 ===== */
async function openAdminModal(tab = 'carpool') {
  document.getElementById('one-time-token-box').classList.add('hidden');
  document.getElementById('admin-modal-title').textContent = state.isOwner ? '站长与车队管理中心' : '车主管理设置';
  document.getElementById('admin-modal').classList.remove('hidden');
  switchAdminTab(tab);
  await refreshAdminModalData();
}

async function refreshAdminModalData() {
  const tasks = [loadAdminMembers(), loadAdminAccountSettings(), loadAdminPricing(), loadAdminPools()];
  if (state.isOwner) {
    tasks.push(loadOwnerCarpools());
  }
  await Promise.all(tasks);
  renderCarpoolMgmtTab();
}

function switchAdminTab(tab) {
  state.adminTab = tab;
  document.querySelectorAll('#admin-tabs .tab-btn').forEach((b) => b.classList.toggle('active', b.dataset.tab === tab));
  for (const name of ['carpool', 'members', 'account', 'pricing', 'pools']) {
    document.getElementById(`tab-${name}`).classList.toggle('hidden', tab !== name);
  }
}

function renderCarpoolMgmtTab() {
  const cp = state.carpool;
  if (!cp) return;
  document.getElementById('mgmt-carpool-name').textContent = cp.name;
  document.getElementById('mgmt-carpool-meta').textContent =
    `拼车码尾号：${cp.code_hint} · 已占 ${cp.used_seats} / ${cp.max_seats} 座`;

  const lockBadge = document.getElementById('mgmt-carpool-lock-badge');
  const toggleBtn = document.getElementById('btn-toggle-lock');
  if (cp.locked) {
    lockBadge.className = 'badge badge-warn';
    lockBadge.textContent = '已手动锁车';
    toggleBtn.textContent = '解除手动锁车';
  } else if (cp.is_full) {
    lockBadge.className = 'badge badge-warn';
    lockBadge.textContent = '满员自动锁车';
    toggleBtn.textContent = '手动锁车';
  } else {
    lockBadge.className = 'badge badge-ok';
    lockBadge.textContent = '开放上车中';
    toggleBtn.textContent = '手动锁车';
  }

  document.getElementById('owner-carpools-section').classList.toggle('hidden', !state.isOwner);
}

async function loadOwnerCarpools() {
  try {
    const res = await apiFetch('/api/owner/carpools');
    state.carpools = res.carpools || [];
    renderOwnerCarpoolSwitcher();
    const tbody = document.getElementById('owner-carpools-tbody');
    tbody.innerHTML = state.carpools.map((cp) => {
      const isActive = state.carpool && cp.id === state.carpool.id;
      const statusBadge = cp.locked
        ? '<span class="badge badge-warn">手动锁车</span>'
        : cp.is_full
          ? '<span class="badge badge-warn">满员锁车</span>'
          : '<span class="badge badge-ok">可上车</span>';
      const emailBadge = cp.bound_accounts_configured
        ? '<span class="badge badge-ok">已绑定</span>'
        : '<span class="badge badge-warn">未绑定</span>';
      return `
        <tr>
          <td><strong>${escapeHTML(cp.name)}</strong> ${isActive ? '<span class="badge badge-gemini">当前</span>' : ''}</td>
          <td><code>${escapeHTML(cp.code_hint)}</code></td>
          <td class="num">${cp.used_seats} / ${cp.max_seats}</td>
          <td>${emailBadge}</td>
          <td>${statusBadge}</td>
          <td class="text-right" style="white-space:nowrap">
            ${!isActive ? `<button class="btn btn-sm btn-primary" data-switch-cp="${cp.id}" type="button">切换查看</button>` : ''}
            ${state.carpools.length > 1 ? `<button class="btn btn-sm btn-danger" data-del-cp="${cp.id}" type="button">删除</button>` : ''}
          </td>
        </tr>
      `;
    }).join('');

    tbody.querySelectorAll('[data-switch-cp]').forEach((btn) => {
      btn.addEventListener('click', () => switchOwnerCarpool(Number(btn.dataset.switchCp)));
    });
    tbody.querySelectorAll('[data-del-cp]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        if (!confirm('确认删除该车队及其全部用量记录？此操作不可恢复。')) return;
        try {
          await apiFetch(`/api/owner/carpools/${btn.dataset.delCp}`, { method: 'DELETE' });
          showToast('已删除车队');
          await loadOwnerCarpools();
        } catch (err) {
          showToast(err.message, true);
        }
      });
    });
  } catch (err) {
    showToast(err.message, true);
  }
}

async function loadAdminAccountSettings() {
  try {
    const res = await apiFetch('/api/carpool/settings');
    if (res.carpool) state.carpool = res.carpool;
    renderAdminAccountSettings(res.settings || {});
  } catch (err) {
    showToast(err.message, true);
  }
}

function renderAdminAccountSettings(settings) {
  const list = settings.bound_accounts || [];
  document.getElementById('setting-bound-accounts').value = settings.bound_accounts_raw || list.join(',');
  document.getElementById('setting-strict-match').checked = settings.strict_account_match !== false;
  const badge = document.getElementById('setting-account-badge');
  if (list.length > 0) {
    badge.className = 'badge badge-ok';
    badge.textContent = `已绑定 ${list.length} 个邮箱`;
  } else {
    badge.className = 'badge badge-warn';
    badge.textContent = '尚未绑定';
  }
  const updatedEl = document.getElementById('setting-account-updated');
  updatedEl.textContent = settings.updated_at ? `最近更新：${fmtTimeShort(settings.updated_at)}` : '尚未保存过自定义规则';
}

function revealOneTimeToken(title, token) {
  document.getElementById('one-time-token-title').textContent = title;
  document.getElementById('one-time-token-value').textContent = token;
  document.getElementById('one-time-token-box').classList.remove('hidden');
}

async function loadAdminMembers() {
  const res = await apiFetch('/api/admin/members');
  const tbody = document.getElementById('admin-members-tbody');
  tbody.innerHTML = (res.members || []).map((m) => `
    <tr>
      <td><strong>${escapeHTML(m.name)}</strong></td>
      <td>${m.role === 'captain' ? '<span class="badge badge-gemini">车主</span>' : '<span class="badge badge-neutral">乘客</span>'}</td>
      <td class="num">${Number(m.share_weight).toFixed(1)}</td>
      <td><code>${escapeHTML(m.device_token_prefix || '')}</code></td>
      <td>${m.enabled ? '<span class="badge badge-ok">启用</span>' : '<span class="badge badge-danger">禁用</span>'}</td>
      <td class="text-right" style="white-space:nowrap">
        <button class="btn btn-sm" data-act="edit-member" data-id="${m.id}" type="button">编辑</button>
        <button class="btn btn-sm" data-act="toggle-member" data-id="${m.id}" type="button">${m.enabled ? '禁用' : '启用'}</button>
        <button class="btn btn-sm btn-warn" data-act="reset-token" data-id="${m.id}" type="button">重置设备 Token</button>
        <button class="btn btn-sm btn-danger" data-act="delete-member" data-id="${m.id}" type="button">移出</button>
      </td>
    </tr>
  `).join('');

  const byId = Object.fromEntries((res.members || []).map((m) => [String(m.id), m]));
  tbody.querySelectorAll('button[data-act]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const m = byId[btn.dataset.id];
      if (!m) return;
      try {
        if (btn.dataset.act === 'toggle-member') {
          await apiFetch(`/api/admin/members/${m.id}`, {
            method: 'PUT',
            body: JSON.stringify({ name: m.name, role: m.role, share_weight: m.share_weight, enabled: !m.enabled }),
          });
          showToast(`已${m.enabled ? '禁用' : '启用'} ${m.name}`);
        } else if (btn.dataset.act === 'edit-member') {
          const newName = prompt('修改成员昵称：', m.name);
          if (newName === null) return;
          const newWeight = prompt('修改分摊权重（默认 1.0）：', String(m.share_weight));
          if (newWeight === null) return;
          await apiFetch(`/api/admin/members/${m.id}`, {
            method: 'PUT',
            body: JSON.stringify({ name: newName.trim(), role: m.role, share_weight: Number(newWeight) || 1.0, enabled: m.enabled }),
          });
          showToast('成员信息已更新');
        } else if (btn.dataset.act === 'reset-token') {
          if (!confirm(`确认重置「${m.name}」的设备 Token？旧设备 Token 将立即失效。`)) return;
          const r = await apiFetch(`/api/admin/members/${m.id}/reset-token`, { method: 'POST', body: '{}' });
          revealOneTimeToken(`「${r.member.name}」的新设备 Token（仅展示一次，旧 Token 已失效）`, r.device_token || r.token);
        } else if (btn.dataset.act === 'delete-member') {
          if (!confirm(`确认将成员「${m.name}」移出车队？其座位将释放。`)) return;
          await apiFetch(`/api/admin/members/${m.id}`, { method: 'DELETE' });
          showToast(`已移出成员 ${m.name}`);
        }
        await loadAdminMembers();
        if (state.isOwner) await loadOwnerCarpools();
        await loadDashboard();
        renderCarpoolMgmtTab();
      } catch (err) {
        showToast(err.message, true);
      }
    });
  });
}

async function loadAdminPricing() {
  const res = await apiFetch('/api/admin/pricing');
  const tbody = document.getElementById('admin-pricing-tbody');
  tbody.innerHTML = (res.pricing || []).map((p) => `
    <tr>
      <td><code>${escapeHTML(p.model_pattern)}</code></td>
      <td><span class="badge ${poolBadgeClass(p.pool)}">${escapeHTML(poolLabel(p.pool))}</span></td>
      <td class="text-right num">$${Number(p.input_price).toFixed(3)}</td>
      <td class="text-right num">$${Number(p.cache_read_price).toFixed(3)}</td>
      <td class="text-right num">$${Number(p.output_price).toFixed(3)}</td>
      <td class="text-right" style="white-space:nowrap">
        <button class="btn btn-sm" data-fill-price="${p.id}" type="button">编辑</button>
        <button class="btn btn-sm btn-danger" data-del-price="${p.id}" type="button">删除</button>
      </td>
    </tr>
  `).join('');

  const byId = Object.fromEntries((res.pricing || []).map((p) => [String(p.id), p]));
  tbody.querySelectorAll('[data-fill-price]').forEach((btn) => {
    btn.addEventListener('click', () => {
      const p = byId[btn.dataset.fillPrice];
      if (!p) return;
      document.getElementById('price-pattern').value = p.model_pattern;
      document.getElementById('price-pool').value = p.pool;
      document.getElementById('price-in').value = p.input_price;
      document.getElementById('price-cache').value = p.cache_read_price;
      document.getElementById('price-out').value = p.output_price;
      document.getElementById('price-note').value = p.note || '';
    });
  });
  tbody.querySelectorAll('[data-del-price]').forEach((btn) => {
    btn.addEventListener('click', async () => {
      if (!confirm('确认删除该模型单价规则？')) return;
      try {
        await apiFetch(`/api/admin/pricing/${btn.dataset.delPrice}`, { method: 'DELETE' });
        showToast('已删除单价规则');
        await loadAdminPricing();
        await loadDashboard();
      } catch (err) {
        showToast(err.message, true);
      }
    });
  });
}

async function loadAdminPools() {
  const ps = state.dashboard?.pool_settings || {};
  if (ps.gemini) {
    document.getElementById('cap-gemini-5h').value = ps.gemini.cap_5h_usd;
    document.getElementById('cap-gemini-7d').value = ps.gemini.cap_7d_usd;
  }
  if (ps.claude_gpt) {
    document.getElementById('cap-claude-5h').value = ps.claude_gpt.cap_5h_usd;
    document.getElementById('cap-claude-7d').value = ps.claude_gpt.cap_7d_usd;
  }
}

init();
