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
  showToast,
} from '/static/js/utils.js';

const state = {
  member: null,
  window: '7d',
  pool: 'all',
  dashboard: null,
  adminTab: 'members',
};

const loginView = document.getElementById('login-view');
const appView = document.getElementById('app-view');

async function init() {
  bindEvents();
  try {
    const me = await apiFetch('/api/auth/me');
    if (me.authenticated && me.member) {
      state.member = me.member;
      showDashboardView();
      await loadDashboard();
    } else {
      showLoginView();
    }
  } catch (err) {
    showLoginView();
  }
}

function showLoginView() {
  loginView.classList.remove('hidden');
  appView.classList.add('hidden');
}

function showDashboardView() {
  loginView.classList.add('hidden');
  appView.classList.remove('hidden');
  const isAdmin = state.member?.role === 'admin';
  document.getElementById('btn-open-admin').classList.toggle('hidden', !isAdmin);
  document.getElementById('btn-banner-pricing').classList.toggle('hidden', !isAdmin);
  document.getElementById('topbar-user-info').textContent =
    `当前登录：${state.member.name}（${isAdmin ? '管理员' : '成员'}） · Ultra 20x 拼车看板`;
}

function bindEvents() {
  // 登录表单
  document.getElementById('login-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const errEl = document.getElementById('login-error');
    const btn = document.getElementById('login-submit');
    const token = document.getElementById('login-token').value.trim();
    errEl.classList.add('hidden');
    btn.disabled = true;
    try {
      const res = await apiFetch('/api/auth/login', {
        method: 'POST',
        body: JSON.stringify({ token }),
      });
      state.member = res.member;
      document.getElementById('login-token').value = '';
      showDashboardView();
      await loadDashboard();
      showToast(`欢迎回来，${state.member.name}`);
    } catch (err) {
      errEl.textContent = err.message;
      errEl.classList.remove('hidden');
    } finally {
      btn.disabled = false;
    }
  });

  // 退出登录
  document.getElementById('btn-logout').addEventListener('click', async () => {
    await apiFetch('/api/auth/logout', { method: 'POST' });
    state.member = null;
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

  // 打开撞限流校准弹窗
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

  // 提交撞限流校准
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

  // 管理员弹窗
  document.getElementById('btn-open-admin').addEventListener('click', () => openAdminModal('members'));
  document.getElementById('btn-banner-pricing').addEventListener('click', () => openAdminModal('pricing'));
  document.getElementById('btn-open-account-setting').addEventListener('click', () => openAdminModal('account'));

  document.getElementById('admin-tabs').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-tab]');
    if (!btn) return;
    switchAdminTab(btn.dataset.tab);
  });

  // 保存拼车账号绑定设置
  document.getElementById('account-settings-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const boundRaw = document.getElementById('setting-bound-accounts').value.trim();
      const strict = document.getElementById('setting-strict-match').checked;
      const res = await apiFetch('/api/admin/settings', {
        method: 'PUT',
        body: JSON.stringify({
          bound_accounts: boundRaw,
          strict_account_match: strict,
        }),
      });
      renderAdminAccountSettings(res.settings);
      showToast(boundRaw ? '已保存拼车账号绑定规则，在线采集器将在 15 秒内自动同步' : '已清空账号绑定（恢复全部账号统计）');
      await loadDashboard();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  document.getElementById('btn-copy-token').addEventListener('click', async () => {
    const val = document.getElementById('one-time-token-value').textContent;
    try {
      await navigator.clipboard.writeText(val);
      showToast('已复制专属 Token');
    } catch {
      showToast('请手动选中上方 Token 复制');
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
      revealOneTimeToken(`已为「${res.member.name}」生成专属 Token（仅展示一次，请立即保存发给成员）`, res.token);
      await loadAdminMembers();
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

  // 保存两池子基准
  document.getElementById('pool-form-gemini').addEventListener('submit', (e) => savePoolSetting(e, 'gemini'));
  document.getElementById('pool-form-claude').addEventListener('submit', (e) => savePoolSetting(e, 'claude_gpt'));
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
  const isAdmin = state.member?.role === 'admin';

  // 账号绑定过滤状态条
  const afBar = document.getElementById('account-filter-bar');
  const afSummary = document.getElementById('account-filter-summary');
  const afBtn = document.getElementById('btn-open-account-setting');
  if (account_filter) {
    afBar.classList.remove('hidden');
    afBtn.classList.toggle('hidden', !isAdmin);
    if (account_filter.enabled && account_filter.bound_accounts?.length) {
      const emailsHTML = account_filter.bound_accounts
        .map((e) => `<span class="account-email-code">${escapeHTML(e)}</span>`)
        .join(' ');
      const modeBadge = account_filter.strict_account_match
        ? '<span class="badge badge-ok">严格模式</span>'
        : '<span class="badge badge-neutral">宽松模式</span>';
      afSummary.innerHTML = `<span class="dot dot-ok"></span><strong>已绑定拼车账号：</strong>${emailsHTML}${modeBadge}`;
      afBtn.textContent = '调整绑定';
    } else {
      afSummary.innerHTML = `<span class="dot dot-neutral"></span><span>未绑定指定 Google 账号（当前统计全部账号用量）</span>`;
      afBtn.textContent = '绑定拼车账号';
    }
  }

  // 未配置单价提醒
  const banner = document.getElementById('unconfigured-banner');
  if (unconfigured_models && unconfigured_models.length > 0) {
    document.getElementById('unconfigured-text').textContent =
      `检测到未配置单价的模型：${unconfigured_models.join('、')}（当前暂按兜底单价估算，建议管理员补充精确单价）`;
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

  document.getElementById('window-range-label').textContent =
    `${fmtTimeShort(data.window_start)} 至 ${fmtTimeShort(data.window_end)} · ${team.enabled_members} 位启用成员`;

  // 成员卡片
  const membersGrid = document.getElementById('members-grid');
  if (!members || members.length === 0) {
    membersGrid.innerHTML = '<div class="card empty-state" style="grid-column:1/-1">暂无成员数据，请在管理员设置中新增拼车成员。</div>';
  } else {
    membersGrid.innerHTML = members.map(renderMemberCardHTML).join('');
  }

  // 趋势图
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

  // 限流与校准时间线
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
          ${!rl.adopted_window ? `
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
      manual_override: '管理员设定',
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

/* ===== 管理员设置逻辑 ===== */
async function openAdminModal(tab = 'members') {
  document.getElementById('one-time-token-box').classList.add('hidden');
  document.getElementById('admin-modal').classList.remove('hidden');
  switchAdminTab(tab);
  await Promise.all([loadAdminMembers(), loadAdminAccountSettings(), loadAdminPricing(), loadAdminPools()]);
}

function switchAdminTab(tab) {
  state.adminTab = tab;
  document.querySelectorAll('#admin-tabs .tab-btn').forEach((b) => b.classList.toggle('active', b.dataset.tab === tab));
  document.getElementById('tab-members').classList.toggle('hidden', tab !== 'members');
  document.getElementById('tab-account').classList.toggle('hidden', tab !== 'account');
  document.getElementById('tab-pricing').classList.toggle('hidden', tab !== 'pricing');
  document.getElementById('tab-pools').classList.toggle('hidden', tab !== 'pools');
}

async function loadAdminAccountSettings() {
  try {
    const res = await apiFetch('/api/admin/settings');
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
    badge.textContent = `已绑定 ${list.length} 个账号`;
  } else {
    badge.className = 'badge badge-neutral';
    badge.textContent = '未设过滤 · 全部计入';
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
      <td>${m.role === 'admin' ? '<span class="badge badge-gemini">管理员</span>' : '<span class="badge badge-neutral">成员</span>'}</td>
      <td class="num">${Number(m.share_weight).toFixed(1)}</td>
      <td><code>${escapeHTML(m.token_prefix)}</code></td>
      <td>${m.enabled ? '<span class="badge badge-ok">启用</span>' : '<span class="badge badge-danger">禁用</span>'}</td>
      <td class="text-right" style="white-space:nowrap">
        <button class="btn btn-sm" data-act="edit-member" data-id="${m.id}" type="button">编辑</button>
        <button class="btn btn-sm" data-act="toggle-member" data-id="${m.id}" data-enabled="${m.enabled}" type="button">${m.enabled ? '禁用' : '启用'}</button>
        <button class="btn btn-sm btn-warn" data-act="reset-token" data-id="${m.id}" type="button">重置 Token</button>
        <button class="btn btn-sm btn-danger" data-act="delete-member" data-id="${m.id}" type="button">删除</button>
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
          if (!confirm(`确认重置「${m.name}」的 Token？旧 Token 将立即失效。`)) return;
          const r = await apiFetch(`/api/admin/members/${m.id}/reset-token`, { method: 'POST' });
          revealOneTimeToken(`「${r.member.name}」的新 Token（仅展示一次，旧 Token 已失效）`, r.token);
        } else if (btn.dataset.act === 'delete-member') {
          if (!confirm(`确认删除成员「${m.name}」及其历史用量记录？`)) return;
          await apiFetch(`/api/admin/members/${m.id}`, { method: 'DELETE' });
          showToast(`已删除成员 ${m.name}`);
        }
        await loadAdminMembers();
        await loadDashboard();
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
