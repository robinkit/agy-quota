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
  document.getElementById('login-error').classList.add('hidden');
}

function showDashboardView() {
  loginView.classList.add('hidden');
  appView.classList.remove('hidden');

  const isViewer = state.role === 'viewer';
  const hasMember = Boolean(state.member);
  document.getElementById('btn-open-admin').classList.toggle('hidden', !state.canManageCarpool);
  document.getElementById('btn-banner-pricing').classList.toggle('hidden', !state.canManageCarpool);
  document.getElementById('btn-open-calibrate').classList.toggle('hidden', isViewer);
  document.getElementById('btn-topbar-profile').classList.toggle('hidden', !hasMember);

  const cpName = state.carpool?.name || 'AGY 拼车额度监控';
  document.getElementById('topbar-carpool-name').textContent = cpName;
  const roleBadge = document.getElementById('topbar-role-badge');
  roleBadge.textContent = roleLabel(state.role);
  roleBadge.className = 'badge ' + (state.isOwner ? 'badge-claude' : state.isCaptain ? 'badge-gemini' : 'badge-neutral');

  let who = '已进入车队 · 请先绑定你的 Google 邮箱';
  if (state.isOwner) {
    who = '站长管理视角';
  } else if (state.member) {
    const emailPart = state.member.email ? ` (${state.member.email})` : '';
    who = `${state.member.name}${emailPart}`;
  }
  document.getElementById('topbar-user-info').textContent = `${who} · Google 家庭组 Ultra 20x 账本`;

  renderOwnerCarpoolSwitcher();
  renderIdentityArea();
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
      ${escapeHTML(cp.name)}（当前 ${cp.used_seats} 人）
    </option>
  `).join('');
}

function renderIdentityArea() {
  const bindHero = document.getElementById('bind-self-hero');
  const bindForm = document.getElementById('bind-self-form');
  const bindLocked = document.getElementById('bind-self-locked-notice');
  const memberBar = document.getElementById('member-identity-bar');
  const ownerBar = document.getElementById('owner-filter-bar');

  if (state.isOwner) {
    bindHero.classList.add('hidden');
    memberBar.classList.add('hidden');
    ownerBar.classList.remove('hidden');
    const strict = state.carpool?.strict_account_match !== false;
    document.getElementById('owner-filter-summary').innerHTML =
      `<span class="badge badge-ok"><span class="dot dot-ok"></span>家庭组模式</span> ` +
      `<span>每位成员自动按本人 Google 邮箱过滤</span> ` +
      `<span class="badge badge-neutral">${strict ? '严格过滤' : '宽松过滤'}</span>`;
    return;
  }

  ownerBar.classList.add('hidden');

  if (state.member) {
    bindHero.classList.add('hidden');
    memberBar.classList.remove('hidden');
    document.getElementById('identity-member-name').textContent = state.member.name || '成员';
    const emailEl = document.getElementById('identity-member-email');
    if (state.member.email) {
      emailEl.textContent = state.member.email;
      emailEl.classList.remove('hidden');
    } else {
      emailEl.classList.add('hidden');
    }
    const devCount = Number(state.member.device_count || 1);
    document.getElementById('identity-device-badge').textContent = `${devCount} 台设备`;
    return;
  }

  // 只读进入车队主页但尚未绑定个人 Google 邮箱 -> 顶部醒目引导绑定
  memberBar.classList.add('hidden');
  bindHero.classList.remove('hidden');
  const locked = Boolean(state.carpool?.locked);
  bindForm.classList.toggle('hidden', locked);
  bindLocked.classList.toggle('hidden', !locked);
}

function normalizeCodeInput(raw) {
  return String(raw || '').toUpperCase().replace(/\s+/g, '');
}

function openProfileModal() {
  if (!state.member) return;
  document.getElementById('profile-error').classList.add('hidden');
  document.getElementById('profile-nickname-input').value = state.member.name || '';
  document.getElementById('profile-modal').classList.remove('hidden');
  setTimeout(() => document.getElementById('profile-nickname-input').focus(), 20);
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

  // 首屏：输入拼车码直接进入车队主页
  document.getElementById('enter-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('login-error');
    const btn = document.getElementById('enter-submit');
    const code = normalizeCodeInput(codeInput.value);
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      await apiFetch('/api/carpool/enter', {
        method: 'POST',
        body: JSON.stringify({ code }),
      });
      codeInput.value = '';
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      showDashboardView();
      await loadDashboard();
      showToast(`已进入「${state.carpool.name}」`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    } finally {
      btn.disabled = false;
    }
  });

  // 主页顶部醒目横幅：绑定自己的家庭组 Google 邮箱（+ 可选昵称备注）
  document.getElementById('bind-self-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('bind-self-error');
    const btn = document.getElementById('bind-self-submit');
    const email = document.getElementById('bind-self-email').value.trim();
    const name = document.getElementById('bind-self-name').value.trim();
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      const res = await apiFetch('/api/carpool/bind-self', {
        method: 'POST',
        body: JSON.stringify({ email, name }),
      });
      document.getElementById('bind-self-email').value = '';
      document.getElementById('bind-self-name').value = '';
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      showDashboardView();
      await loadDashboard();
      showToast(
        res.reclaimed
          ? `欢迎回来，${state.member?.name || email}`
          : `已绑定 ${state.member?.email || email}${state.isCaptain ? '（你是本车首位车主）' : ''}`
      );
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    } finally {
      btn.disabled = false;
    }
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

  // 修改自己昵称备注入口（顶部栏 + 身份条 + 自己成员卡片）
  document.getElementById('btn-edit-self-profile').addEventListener('click', openProfileModal);
  document.getElementById('btn-topbar-profile').addEventListener('click', openProfileModal);
  document.getElementById('members-grid').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-edit-self-name]');
    if (btn) openProfileModal();
  });

  document.getElementById('profile-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('profile-error');
    const btn = document.getElementById('profile-submit');
    const name = document.getElementById('profile-nickname-input').value.trim();
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      const res = await apiFetch('/api/member/profile', {
        method: 'PUT',
        body: JSON.stringify({ name }),
      });
      if (res.member) {
        state.member = res.member;
      }
      document.getElementById('profile-modal').classList.add('hidden');
      showDashboardView();
      await loadDashboard();
      showToast(`昵称备注已更新为「${state.member?.name || name}」`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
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
  document.getElementById('btn-owner-carpool-setting').addEventListener('click', () => openAdminModal('carpool'));
  document.getElementById('btn-banner-pricing').addEventListener('click', () => openAdminModal('pricing'));

  document.getElementById('admin-tabs').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-tab]');
    if (!btn) return;
    switchAdminTab(btn.dataset.tab);
  });

  // 车队名称与严格过滤设置
  document.getElementById('carpool-settings-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const name = document.getElementById('setting-carpool-name').value.trim();
      const strict = document.getElementById('setting-strict-match').checked;
      const res = await apiFetch('/api/carpool/settings', {
        method: 'PUT',
        body: JSON.stringify({ name, strict_account_match: strict }),
      });
      if (res.carpool) state.carpool = res.carpool;
      renderCarpoolMgmtTab();
      showDashboardView();
      if (state.isOwner) await loadOwnerCarpools();
      await loadDashboard();
      showToast('车队设置已保存，在线采集器 15 秒内自动同步');
    } catch (err) {
      showToast(err.message, true);
    }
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
      showToast(res.carpool.locked ? '已手动锁车，暂停新成员与新设备绑定' : '已解除手动锁车，恢复自由绑定');
      if (state.isOwner) await loadOwnerCarpools();
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 重设拼车码
  document.getElementById('btn-rotate-code').addEventListener('click', async () => {
    if (!confirm('确认重设当前车队的拼车码？旧拼车码将立即作废（已绑定设备的凭据不受影响）。')) return;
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

  // 站长创建新车队（默认不限人数）
  document.getElementById('create-carpool-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const name = document.getElementById('new-carpool-name').value.trim();
      const res = await apiFetch('/api/owner/carpools', {
        method: 'POST',
        body: JSON.stringify({ name, max_seats: 0 }),
      });
      document.getElementById('new-carpool-name').value = '';
      revealOneTimeToken(`新车队「${res.carpool.name}」的拼车码（仅展示一次，请发给家庭组成员）`, res.carpool_code);
      await loadOwnerCarpools();
      showToast(`已创建新车队「${res.carpool.name}」`);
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
          email: document.getElementById('new-member-email').value.trim(),
          name: document.getElementById('new-member-name').value.trim(),
          share_weight: Number(document.getElementById('new-member-weight').value || 1),
          role: document.getElementById('new-member-role').value,
        }),
      });
      document.getElementById('new-member-email').value = '';
      document.getElementById('new-member-name').value = '';
      showToast(`已新增成员「${res.member.name}」（${res.member.email}），成员可直接用拼车码+邮箱上车`);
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
    if (data.current_member) {
      state.member = data.current_member;
    }
    renderIdentityArea();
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
  const { team, members, models, unconfigured_models, trend, recent_rate_limits, recent_calibrations } = data;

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

  const lockSuffix = data.carpool?.locked ? ' · 车主已手动锁车' : ' · 不限人数';
  document.getElementById('window-range-label').textContent =
    `${fmtTimeShort(data.window_start)} 至 ${fmtTimeShort(data.window_end)} · 当前 ${team.enabled_members} 人在车${lockSuffix}`;

  // 成员卡片
  const membersGrid = document.getElementById('members-grid');
  if (!members || members.length === 0) {
    membersGrid.innerHTML = '<div class="card empty-state" style="grid-column:1/-1">车队尚无成员绑定邮箱，在上方输入你的家庭组 Google 邮箱即可成为首位成员。</div>';
  } else {
    membersGrid.innerHTML = members.map((m) => renderMemberCardHTML(m, { allowEditSelf: true })).join('');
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
  const tasks = [loadAdminCarpoolSettings(), loadAdminMembers(), loadAdminPricing(), loadAdminPools()];
  if (state.isOwner) {
    tasks.push(loadOwnerCarpools());
  }
  await Promise.all(tasks);
  renderCarpoolMgmtTab();
}

function switchAdminTab(tab) {
  state.adminTab = tab;
  document.querySelectorAll('#admin-tabs .tab-btn').forEach((b) => b.classList.toggle('active', b.dataset.tab === tab));
  for (const name of ['carpool', 'members', 'pricing', 'pools']) {
    document.getElementById(`tab-${name}`).classList.toggle('hidden', tab !== name);
  }
}

async function loadAdminCarpoolSettings() {
  try {
    const res = await apiFetch('/api/carpool/settings');
    if (res.carpool) state.carpool = res.carpool;
    renderCarpoolMgmtTab();
  } catch (err) {
    showToast(err.message, true);
  }
}

function renderCarpoolMgmtTab() {
  const cp = state.carpool;
  if (!cp) return;
  document.getElementById('mgmt-carpool-name').textContent = cp.name;
  document.getElementById('mgmt-carpool-meta').textContent =
    `拼车码尾号：${cp.code_hint} · 当前 ${cp.used_seats} 人在车 · 不限人数`;
  document.getElementById('setting-carpool-name').value = cp.name || '';
  document.getElementById('setting-strict-match').checked = cp.strict_account_match !== false;

  const lockBadge = document.getElementById('mgmt-carpool-lock-badge');
  const toggleBtn = document.getElementById('btn-toggle-lock');
  if (cp.locked) {
    lockBadge.className = 'badge badge-warn';
    lockBadge.textContent = '车主已手动锁车';
    toggleBtn.textContent = '解除手动锁车';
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
        : '<span class="badge badge-ok">开放上车</span>';
      const filterBadge = cp.strict_account_match !== false
        ? '<span class="badge badge-ok">严格过滤</span>'
        : '<span class="badge badge-neutral">宽松过滤</span>';
      return `
        <tr>
          <td><strong>${escapeHTML(cp.name)}</strong> ${isActive ? '<span class="badge badge-gemini">当前</span>' : ''}</td>
          <td><code>${escapeHTML(cp.code_hint)}</code></td>
          <td class="num">${cp.used_seats} 人</td>
          <td>${filterBadge}</td>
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
      <td>
        <div><strong>${escapeHTML(m.name)}</strong></div>
        <div class="card-subtitle"><code>${escapeHTML(m.email || '未填邮箱（历史成员）')}</code></div>
      </td>
      <td>${m.role === 'captain' ? '<span class="badge badge-gemini">车主</span>' : '<span class="badge badge-neutral">成员</span>'}</td>
      <td class="num">${Number(m.share_weight).toFixed(1)}</td>
      <td class="num"><span class="badge badge-neutral">${Number(m.device_count || 0)} 台设备</span></td>
      <td>${m.enabled ? '<span class="badge badge-ok">启用</span>' : '<span class="badge badge-danger">禁用</span>'}</td>
      <td class="text-right" style="white-space:nowrap">
        <button class="btn btn-sm" data-act="edit-member" data-id="${m.id}" type="button">编辑</button>
        <button class="btn btn-sm" data-act="toggle-member" data-id="${m.id}" type="button">${m.enabled ? '禁用' : '启用'}</button>
        <button class="btn btn-sm btn-warn" data-act="reset-token" data-id="${m.id}" type="button">吊销设备</button>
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
            body: JSON.stringify({ email: m.email, name: m.name, role: m.role, share_weight: m.share_weight, enabled: !m.enabled }),
          });
          showToast(`已${m.enabled ? '禁用并清空全部设备凭据：' : '启用 '}${m.name}`);
        } else if (btn.dataset.act === 'edit-member') {
          const newName = prompt('修改成员昵称备注：', m.name);
          if (newName === null) return;
          const newEmail = prompt('修改成员 Google 邮箱（留空保持不变）：', m.email || '');
          if (newEmail === null) return;
          const newWeight = prompt('修改分摊权重（默认 1.0）：', String(m.share_weight));
          if (newWeight === null) return;
          await apiFetch(`/api/admin/members/${m.id}`, {
            method: 'PUT',
            body: JSON.stringify({
              email: newEmail.trim(),
              name: newName.trim(),
              role: m.role,
              share_weight: Number(newWeight) || 1.0,
              enabled: m.enabled,
            }),
          });
          showToast('成员信息已更新');
        } else if (btn.dataset.act === 'reset-token') {
          if (!confirm(`确认吊销并重置「${m.name}」名下的全部设备凭据？该成员所有已绑定设备的 Token 将立即失效。`)) return;
          const r = await apiFetch(`/api/admin/members/${m.id}/reset-token`, { method: 'POST', body: '{}' });
          revealOneTimeToken(`「${r.member.name}」的新设备 Token（仅作紧急手动填入用；原有全部设备已下线，重填拼车码+邮箱可重新绑定）`, r.device_token || r.token);
        } else if (btn.dataset.act === 'delete-member') {
          if (!confirm(`确认将成员「${m.name}」移出车队？其全部设备凭据与历史记录将被移除。`)) return;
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
