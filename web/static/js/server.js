import {
  apiFetch,
  escapeHTML,
  fmtPct,
  fmtRelativeTime,
  fmtTimeShort,
  fmtTokens,
  fmtUSD,
  poolBadgeClass,
  poolLabel,
  renderMemberCardHTML,
  roleLabel,
  showToast,
} from '/static/js/utils.js?v=0.5.6';

const state = {
  role: '',
  isOwner: false,
  isCaptain: false,
  canManageCarpool: false,
  member: null,
  carpool: null,
  carpools: [],
  carpoolMembers: [],
  window: '7d',
  pool: 'all',
  dashboard: null,
  adminTab: 'carpool',
};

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
      showDashboardView();
      await loadDashboard();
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
}

function showLoginView(errorMsg = '') {
  hideBootView();
  byId('login-view')?.classList.remove('hidden');
  byId('app-view')?.classList.add('hidden');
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

function showDashboardView() {
  hideBootView();
  byId('login-view')?.classList.add('hidden');
  byId('app-view')?.classList.remove('hidden');

  const isViewer = state.role === 'viewer';
  const hasMember = Boolean(state.member);
  byId('btn-open-admin')?.classList.toggle('hidden', !state.isOwner);
  byId('btn-banner-pricing')?.classList.toggle('hidden', !state.isOwner);
  byId('btn-open-calibrate')?.classList.toggle('hidden', isViewer || (!state.isOwner && !hasMember));
  byId('btn-topbar-profile')?.classList.toggle('hidden', !hasMember);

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
  renderIdentitySwitcher();
  renderIdentityArea();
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
  const memberBar = byId('member-identity-bar');
  const ownerBar = byId('owner-filter-bar');

  if (state.isOwner) {
    memberBar?.classList.add('hidden');
    ownerBar?.classList.remove('hidden');
    const strict = state.carpool?.strict_account_match !== false;
    const ownerSummary = byId('owner-filter-summary');
    if (ownerSummary) {
      ownerSummary.innerHTML =
        `<span class="badge badge-ok"><span class="dot dot-ok"></span>家庭组模式</span> ` +
        `<span>每位成员自动按本人 Google 邮箱过滤</span> ` +
        `<span class="badge badge-neutral">${strict ? '严格过滤' : '宽松过滤'}</span>`;
    }
    return;
  }

  ownerBar?.classList.add('hidden');

  if (state.member) {
    memberBar?.classList.remove('hidden');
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
    return;
  }

  // 纯拼车码直看全队模式（未选身份）：不展示阻塞引导横幅，直接清爽看全队看板
  memberBar?.classList.add('hidden');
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
      showDashboardView();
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
      showDashboardView();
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

  // 站长登录
  on('owner-login-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('owner-login-error');
    const btn = byId('owner-login-submit');
    const keyInput = byId('owner-key-input');
    const ownerKey = (keyInput?.value || '').trim();
    errEl?.classList.add('hidden');
    if (btn) btn.disabled = true;
    try {
      await apiFetch('/api/owner/login', {
        method: 'POST',
        body: JSON.stringify({ owner_key: ownerKey }),
      });
      if (keyInput) keyInput.value = '';
      const me = await apiFetch('/api/auth/me');
      applyAuthState(me);
      showDashboardView();
      await loadDashboard();
      showToast('站长登录成功');
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    } finally {
      if (btn) btn.disabled = false;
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
      showDashboardView();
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
    showLoginView();
    showToast('已退出登录');
  });

  // 刷新
  on('btn-refresh', 'click', () => loadDashboard(true));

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

  // 通用弹窗关闭
  document.querySelectorAll('[data-close-modal]').forEach((btn) => {
    btn.addEventListener('click', () => {
      byId(btn.dataset.closeModal)?.classList.add('hidden');
    });
  });

  // 手动填入官方剩余百分比弹窗（0 CLI 调用，全队访客/成员/站长均可按需校准）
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
    byId('official-manual-modal')?.classList.remove('hidden');
    pctInput?.focus();
  };

  on('btn-open-official-manual', 'click', () => openOfficialManualModal());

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

  // 撞限流校准弹窗
  on('btn-open-calibrate', 'click', () => {
    byId('cal-error')?.classList.add('hidden');
    if (state.pool === 'gemini' || state.pool === 'claude_gpt') {
      const calPool = byId('cal-pool');
      if (calPool) calPool.value = state.pool;
    }
    if (state.window === '5h' || state.window === '7d') {
      const calWindow = byId('cal-window');
      if (calWindow) calWindow.value = state.window;
    }
    byId('calibrate-modal')?.classList.remove('hidden');
  });

  on('calibrate-form', 'submit', async (e) => {
    e.preventDefault();
    const errEl = byId('cal-error');
    errEl?.classList.add('hidden');
    try {
      const res = await apiFetch('/api/calibrations', {
        method: 'POST',
        body: JSON.stringify({
          pool: byId('cal-pool')?.value,
          window_type: byId('cal-window')?.value,
          note: (byId('cal-note')?.value || '').trim(),
          adopt: Boolean(byId('cal-adopt')?.checked),
        }),
      });
      const noteEl = byId('cal-note');
      if (noteEl) noteEl.value = '';
      byId('calibrate-modal')?.classList.add('hidden');
      showToast(`已记录 ${poolLabel(res.calibration.pool)} 校准快照：${fmtUSD(res.calibration.total_cost_usd)}`);
      await loadDashboard();
    } catch (err) {
      if (errEl) {
        errEl.textContent = err.message;
        errEl.classList.remove('hidden');
      }
    }
  });

  // 管理弹窗
  on('btn-open-admin', 'click', () => openAdminModal('carpool'));
  on('btn-owner-carpool-setting', 'click', () => openAdminModal('carpool'));
  on('btn-banner-pricing', 'click', () => openAdminModal('pricing'));

  on('admin-tabs', 'click', (e) => {
    const btn = e.target.closest('button[data-tab]');
    if (!btn) return;
    switchAdminTab(btn.dataset.tab);
  });

  // 车队名称与严格过滤设置
  on('carpool-settings-form', 'submit', async (e) => {
    e.preventDefault();
    try {
      const name = (byId('setting-carpool-name')?.value || '').trim();
      const strict = Boolean(byId('setting-strict-match')?.checked);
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
  on('btn-toggle-lock', 'click', async () => {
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
  on('btn-rotate-code', 'click', async () => {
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
  on('create-carpool-form', 'submit', async (e) => {
    e.preventDefault();
    try {
      const input = byId('new-carpool-name');
      const name = (input?.value || '').trim();
      const res = await apiFetch('/api/owner/carpools', {
        method: 'POST',
        body: JSON.stringify({ name, max_seats: 0 }),
      });
      if (input) input.value = '';
      revealOneTimeToken(`新车队「${res.carpool.name}」的拼车码（仅展示一次，请发给家庭组成员）`, res.carpool_code);
      await loadOwnerCarpools();
      showToast(`已创建新车队「${res.carpool.name}」`);
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 复制一次性凭据
  on('btn-copy-token', 'click', async () => {
    const val = byId('one-time-token-value')?.textContent || '';
    try {
      await navigator.clipboard.writeText(val);
      showToast('已复制到剪贴板');
    } catch {
      showToast('请手动选中上方内容复制');
    }
  });

  // 新增成员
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
      showToast(`已新增成员「${res.member.name}」（${res.member.email}），成员可直接用拼车码+邮箱上车`);
      await loadAdminMembers();
      if (state.isOwner) await loadOwnerCarpools();
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 保存单价
  on('upsert-pricing-form', 'submit', async (e) => {
    e.preventDefault();
    try {
      await apiFetch('/api/admin/pricing', {
        method: 'POST',
        body: JSON.stringify({
          model_pattern: (byId('price-pattern')?.value || '').trim(),
          pool: byId('price-pool')?.value,
          input_price: Number(byId('price-in')?.value),
          cache_read_price: Number(byId('price-cache')?.value),
          output_price: Number(byId('price-out')?.value),
          note: (byId('price-note')?.value || '').trim(),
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
  on('pool-form-gemini', 'submit', (e) => savePoolSetting(e, 'gemini'));
  on('pool-form-claude', 'submit', (e) => savePoolSetting(e, 'claude_gpt'));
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
    if (Array.isArray(data.carpool_members)) {
      state.carpoolMembers = data.carpool_members;
    }
    state.member = data.current_member || null;
    renderIdentitySwitcher();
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

function fmtUSDCompact(v) {
  const n = Number(v || 0);
  if (Math.abs(n - Math.round(n)) < 1e-6) return '$' + Math.round(n);
  return fmtUSD(n);
}

function renderPoolSummaryCard(poolKey, ps, badgeCls, badgeText, fillCls) {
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
  const hasOfficial = Boolean(p.official_available && p.official_remaining_pct !== undefined);
  const isManualOfficial = hasOfficial && p.quota_source === 'manual_official';
  const remPct = Number(p.official_remaining_pct ?? 100);
  const usedPct = Number(p.official_used_pct ?? 0);
  const barPct = hasOfficial ? Math.min(100, Math.max(0, usedPct)) : Math.min(100, Math.max(0, Number(p.usage_pct_of_cap || 0)));
  const effectiveFillCls = barPct >= 95 ? 'fill-danger' : barPct >= 75 ? 'fill-warn' : fillCls;
  const sourceBadge = hasOfficial
    ? isManualOfficial
      ? '<span class="badge badge-ok">手动填入官方 %</span>'
      : '<span class="badge badge-ok">官方 agy 同步</span>'
    : '<span class="badge badge-neutral">静态参考池</span>';

  let heroHtml = '';
  let resetLineHtml = '';
  if (hasOfficial) {
    heroHtml = `
      <div class="pool-official-hero">
        <span class="metric-big num">剩余 ${fmtPct(remPct)}</span>
        <span class="badge ${usedPct >= 95 ? 'badge-danger' : usedPct >= 75 ? 'badge-warn' : 'badge-neutral'} num">已用 ${fmtPct(usedPct)}</span>
      </div>
    `;
    const resetText = p.official_reset_at
      ? `重置于 ${fmtTimeShort(p.official_reset_at)}`
      : isManualOfficial
        ? '未填重置时间（按常规窗口估算）'
        : '尚未消耗（满额待启）';
    const obsPrefix = isManualOfficial ? ' · 填入于 ' : ' · 同步于 ';
    const obsText = p.official_observed_at ? `${obsPrefix}${fmtRelativeTime(p.official_observed_at)}` : '';
    resetLineHtml = `<div class="metric-sub num">${escapeHTML(resetText + obsText)}</div>`;
  } else {
    heroHtml = `<div class="metric-big num">${fmtUSD(p.cost_usd)}</div>`;
    resetLineHtml = `<div class="metric-sub num">官方参考额度 ${fmtUSD(p.cap_usd)} · 已用 ${fmtPct(p.usage_pct_of_cap)}</div>`;
  }

  const hasImplied = p.implied_pool_usd !== undefined && p.implied_pool_usd !== null && Number(p.implied_pool_usd) > 0;
  const impliedValText = hasImplied
    ? fmtUSD(p.implied_pool_usd)
    : hasOfficial
      ? '待消耗 ≥1%'
      : '待手动校准';
  const impliedSubText = hasImplied
    ? '全员接入后最准'
    : hasOfficial
      ? '已用≥1%自动反推'
      : '填入剩余%即反推';

  const sourceHint = hasOfficial
    ? isManualOfficial
      ? '来源：手动填入官方剩余 % · 实时计算额度 = 全车已上报 ÷ 官方已用%'
      : '来源：官方 agy usage 同步 · 实时计算额度 = 全车已上报 ÷ 官方已用%'
    : '使用静态参考池（可点击「填入官方 %」手动校准，或手动运行 agy-quota sync-official）';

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
          <div class="pool-metric-val num">${fmtUSD(p.cap_usd)}</div>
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
  const { team, members, models, unconfigured_models, trend, recent_rate_limits, recent_calibrations } = data;

  // 未配置单价提醒
  const banner = document.getElementById('unconfigured-banner');
  if (unconfigured_models && unconfigured_models.length > 0) {
    document.getElementById('unconfigured-text').textContent =
      `检测到未配置单价的模型：${unconfigured_models.join('、')}（当前暂按兜底单价估算，建议站长补充精确单价）`;
    banner.classList.remove('hidden');
  } else {
    banner.classList.add('hidden');
  }

  // 顶部三张概览卡（总上报卡 + Gemini 独立池卡 + Claude & GPT 独立池卡，绝不混算双池官方百分比）
  const gem = team.pools?.gemini || { cost_usd: 0, cap_usd: 0, usage_pct_of_cap: 0, event_count: 0 };
  const cld = team.pools?.claude_gpt || { cost_usd: 0, cap_usd: 0, usage_pct_of_cap: 0, event_count: 0 };
  const anyOfficial = Boolean(gem.official_available || cld.official_available);
  const anyManualOnly =
    anyOfficial &&
    gem.quota_source !== 'official_agy_usage' &&
    cld.quota_source !== 'official_agy_usage';

  let teamCardBadge = anyOfficial
    ? anyManualOnly
      ? '<span class="badge badge-ok">已手填官方校准</span>'
      : '<span class="badge badge-ok">已同步官方校准</span>'
    : '<span class="badge badge-neutral">静态参考模式</span>';
  const teamEffCal =
    team.effective_cap_source === 'calibrated' && Number(team.effective_pool_cap_usd || 0) > 0;
  let teamSubLine = teamEffCal
    ? `实测有效满池 ≈ ${fmtUSD(team.effective_pool_cap_usd)} · 官方参考 ${fmtUSD(team.pool_cap_usd)}`
    : `官方参考合计 ${fmtUSD(team.pool_cap_usd)} · Gemini 与 Claude/GPT 独立计额`;
  if (state.pool !== 'all' && team.official_available && team.official_remaining_pct !== undefined) {
    const impliedTxt = team.implied_pool_usd ? ` · 实时计算 ${fmtUSD(team.implied_pool_usd)}` : '';
    teamSubLine = `官方剩余 ${fmtPct(team.official_remaining_pct)} · 官方参考 ${fmtUSD(team.pool_cap_usd)}${impliedTxt}`;
  }

  document.getElementById('summary-grid').innerHTML = `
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

    ${renderPoolSummaryCard('gemini', gem, 'badge-gemini', 'Gemini 池', 'fill-gemini')}
    ${renderPoolSummaryCard('claude_gpt', cld, 'badge-claude', 'Claude & GPT 池', 'fill-claude')}
  `;

  const lockSuffix = data.carpool?.locked ? ' · 站长已手动锁车' : ' · 不限人数';
  document.getElementById('window-range-label').textContent =
    `${fmtTimeShort(data.window_start)} 至 ${fmtTimeShort(data.window_end)} · 当前 ${team.enabled_members} 人在车${lockSuffix}`;

  // 成员卡片
  const membersGrid = document.getElementById('members-grid');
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

init().catch((err) => {
  console.error('[agy-quota] 启动兜底捕获:', err);
  showLoginView(`页面启动异常（${err?.message || '请强制刷新重试'}），请按 Ctrl+F5 强制刷新`);
});
