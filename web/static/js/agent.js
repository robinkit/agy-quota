import {
  apiFetch,
  escapeHTML,
  fmtPct,
  fmtRelativeTime,
  fmtTokens,
  fmtUSD,
  poolBadgeClass,
  poolLabel,
  renderMemberCardHTML,
  showToast,
} from '/static/js/utils.js';

const state = {
  window: '7d',
  pool: 'all',
  accountScope: 'bound',
  paused: false,
  configLoaded: false,
};

async function init() {
  bindEvents();
  await refreshAll();
}

function bindEvents() {
  document.getElementById('agent-window-filter').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-window]');
    if (!btn) return;
    state.window = btn.dataset.window;
    document.querySelectorAll('#agent-window-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
    refreshAll();
  });

  document.getElementById('agent-pool-filter').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-pool]');
    if (!btn) return;
    state.pool = btn.dataset.pool;
    document.querySelectorAll('#agent-pool-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
    refreshAll();
  });

  // 仅绑定拼车账号 vs 本机全部账号切换
  document.getElementById('agent-scope-filter').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-scope]');
    if (!btn) return;
    state.accountScope = btn.dataset.scope;
    document.querySelectorAll('#agent-scope-filter .seg-btn').forEach((b) => b.classList.toggle('active', b === btn));
    refreshAll();
  });

  // 重新扫描本机（按当前账号规则重新归属并评估过滤）
  document.getElementById('btn-rescan-local').addEventListener('click', async () => {
    const btn = document.getElementById('btn-rescan-local');
    btn.disabled = true;
    btn.textContent = '重扫中...';
    try {
      const res = await apiFetch('/api/local/rescan', { method: 'POST' });
      const inc = res.scan_summary?.usage_included || 0;
      const flt = res.scan_summary?.usage_filtered || 0;
      showToast(`本机重扫完成：已计入 ${inc} 笔，已自动过滤 ${flt} 笔`);
      await refreshAll();
    } catch (err) {
      showToast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = '重新扫描本机';
    }
  });

  // 暂停上报（个人号模式）开关
  document.getElementById('btn-pause-toggle').addEventListener('click', async () => {
    const nextPaused = !state.paused;
    try {
      await apiFetch('/api/local/pause', {
        method: 'POST',
        body: JSON.stringify({ paused: nextPaused }),
      });
      state.paused = nextPaused;
      showToast(nextPaused ? '已开启暂停上报（个人号模式）：此期间新记录不会上传拼车账本' : '已恢复拼车模式上报');
      await refreshAll();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 手动扫描同步
  document.getElementById('btn-manual-sync').addEventListener('click', async () => {
    const btn = document.getElementById('btn-manual-sync');
    btn.disabled = true;
    try {
      const res = await apiFetch('/api/local/sync', { method: 'POST' });
      const added = res.scan_summary?.usage_added || 0;
      if (res.sync_error) {
        showToast(`扫描完成（新增 ${added} 条），远端上报失败：${res.sync_error}`, true);
      } else {
        showToast(`扫描同步完成（本次新增 ${added} 条调用记录）`);
      }
      await refreshAll();
    } catch (err) {
      showToast(err.message, true);
    } finally {
      btn.disabled = false;
    }
  });

  // 保存远端配置
  document.getElementById('agent-config-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const extraDirs = document.getElementById('cfg-extra-dirs').value
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
    try {
      const res = await apiFetch('/api/local/config', {
        method: 'POST',
        body: JSON.stringify({
          server_url: document.getElementById('cfg-server-url').value.trim(),
          token: document.getElementById('cfg-token').value.trim(),
          extra_dirs: extraDirs,
          local_bound_accounts: document.getElementById('cfg-local-bound-accounts').value.trim(),
          local_strict_account_match: document.getElementById('cfg-local-strict-match').checked,
          use_local_account_override: document.getElementById('cfg-use-local-override').checked,
        }),
      });
      document.getElementById('cfg-token').value = '';
      if (res.sync_warning) {
        showToast(`配置已保存，但首次连接远端失败：${res.sync_warning}`, true);
      } else {
        showToast('本地配置已保存并触发同步');
      }
      state.configLoaded = false;
      await refreshAll();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 切换纯本地模式
  document.getElementById('btn-clear-remote').addEventListener('click', async () => {
    try {
      await apiFetch('/api/local/config', {
        method: 'POST',
        body: JSON.stringify({ server_url: '', clear_token: true }),
      });
      state.configLoaded = false;
      showToast('已切换为纯本地模式');
      await refreshAll();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // 撞限流弹窗
  document.getElementById('btn-agent-calibrate').addEventListener('click', () => {
    document.getElementById('agent-cal-modal').classList.remove('hidden');
  });
  document.getElementById('btn-close-agent-cal').addEventListener('click', () => {
    document.getElementById('agent-cal-modal').classList.add('hidden');
  });
  document.getElementById('btn-cancel-agent-cal').addEventListener('click', () => {
    document.getElementById('agent-cal-modal').classList.add('hidden');
  });
  document.getElementById('agent-cal-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    try {
      const res = await apiFetch('/api/local/calibrate', {
        method: 'POST',
        body: JSON.stringify({
          pool: document.getElementById('acal-pool').value,
          window_type: document.getElementById('acal-window').value,
          note: document.getElementById('acal-note').value.trim(),
          adopt: document.getElementById('acal-adopt').checked,
        }),
      });
      document.getElementById('acal-note').value = '';
      document.getElementById('agent-cal-modal').classList.add('hidden');
      showToast(`已提交校准样本：${fmtUSD(res.calibration.total_cost_usd)}`);
      await refreshAll();
    } catch (err) {
      showToast(err.message, true);
    }
  });
}

async function refreshAll() {
  const q = `?window=${encodeURIComponent(state.window)}&pool=${encodeURIComponent(state.pool)}`;
  const localQ = `${q}&account_scope=${encodeURIComponent(state.accountScope)}`;
  try {
    const localData = await apiFetch('/api/local/status' + localQ);
    renderLocalStatus(localData);
  } catch (err) {
    showToast(err.message, true);
  }

  try {
    const teamRes = await apiFetch('/api/local/team' + q);
    renderTeamSection(teamRes);
  } catch (err) {
    document.getElementById('team-section').innerHTML =
      `<div class="card empty-state">拉取远端全队看板失败：${escapeHTML(err.message)}</div>`;
  }
}

function sourceLabel(src) {
  switch (src) {
    case 'desktop_app_storage': return '桌面端 app_storage.json';
    case 'cli_log': return 'CLI 认证日志';
    case 'orca_log': return 'Orca 会话日志';
    case 'extra_log': return '自定义目录日志';
    default: return '未检测到登录日志';
  }
}

function filterSourceLabel(src) {
  switch (src) {
    case 'server': return '服务端统一下发';
    case 'local_override': return '本机自定义覆盖';
    case 'local': return '本地配置';
    default: return '未设过滤';
  }
}

function renderLocalStatus(data) {
  const { config, runtime, sources, sync_stats, local_summary, account_status } = data;
  state.paused = !!config.paused;

  // 顶部 AGY 账号识别与过滤状态卡
  if (account_status) {
    const heroCard = document.getElementById('account-hero-card');
    const emailEl = document.getElementById('detected-account-email');
    const srcEl = document.getElementById('detected-account-source');
    const badgeEl = document.getElementById('detected-account-badge');
    const ruleEl = document.getElementById('effective-rule-summary');

    emailEl.textContent = account_status.detected_account || '未检测到登录邮箱';
    srcEl.textContent = sourceLabel(account_status.detected_source);

    const ms = account_status.current_match_status || 'unfiltered';
    heroCard.classList.remove('state-matched', 'state-mismatched', 'state-unfiltered');
    heroCard.classList.add('state-' + ms);
    if (ms === 'matched') {
      badgeEl.className = 'badge badge-ok';
      badgeEl.textContent = '已匹配拼车账号 · 正常计入';
    } else if (ms === 'mismatched') {
      badgeEl.className = 'badge badge-warn';
      badgeEl.textContent = '非绑定账号 · 已自动跳过上报';
    } else {
      badgeEl.className = 'badge badge-gemini';
      badgeEl.textContent = '未设账号绑定 · 全部计入';
    }

    const modeText = account_status.effective_strict ? '严格模式' : '宽松模式';
    if (account_status.filter_active && account_status.effective_bound_raw) {
      ruleEl.textContent = `当前生效规则（${filterSourceLabel(account_status.filter_source)} · ${modeText}）：仅统计 ${account_status.effective_bound_raw}`;
    } else {
      ruleEl.textContent = `当前生效规则（${filterSourceLabel(account_status.filter_source)}）：未限制指定 Google 账号，所有本机调用均计入`;
    }

    document.getElementById('acct-stat-included').textContent = account_status.included_usage ?? sync_stats.included_usage ?? 0;
    document.getElementById('acct-stat-filtered').textContent = account_status.filtered_usage ?? sync_stats.account_filtered_usage ?? 0;

    const scopeHint = document.getElementById('local-scope-hint');
    scopeHint.textContent = `本窗口计入 ${account_status.window_included_count || 0} 笔 / 过滤 ${account_status.window_filtered_count || 0} 笔`;

    // 设置区规则来源徽章
    const srcBadge = document.getElementById('cfg-filter-source-badge');
    srcBadge.textContent = `生效来源：${filterSourceLabel(account_status.filter_source)}`;
    srcBadge.className = 'badge ' + (account_status.filter_active ? 'badge-ok' : 'badge-neutral');
  }

  // 顶部状态与暂停按钮
  const pauseBtn = document.getElementById('btn-pause-toggle');
  const pauseDot = document.getElementById('pause-dot');
  const pauseLabel = document.getElementById('pause-label');
  pauseBtn.classList.toggle('paused', state.paused);
  pauseDot.className = 'dot ' + (state.paused ? 'dot-warn' : 'dot-ok');
  pauseLabel.textContent = state.paused ? '已暂停上报（个人号模式）' : '上报中（拼车模式）';

  document.getElementById('agent-subtitle').textContent =
    `v${data.version} · ${data.os} · 仅读取脱敏 Token 元数据`;

  const hasRemote = Boolean(config.server_url && config.has_token);
  document.getElementById('btn-agent-calibrate').classList.toggle('hidden', !hasRemote);

  const badge = document.getElementById('remote-status-badge');
  if (!hasRemote) {
    badge.className = 'badge badge-neutral';
    badge.textContent = '纯本地模式';
  } else if (state.paused) {
    badge.className = 'badge badge-warn';
    badge.textContent = '个人号模式 · 暂停上报';
  } else if (runtime.remote_connected) {
    badge.className = 'badge badge-ok';
    badge.textContent = `已连接 · ${runtime.remote_member_name || '远端服务端'}`;
  } else {
    badge.className = 'badge badge-danger';
    badge.textContent = '远端连接异常（已本地缓存）';
  }

  const alertEl = document.getElementById('agent-alert');
  if (state.paused) {
    alertEl.className = 'banner banner-warn';
    alertEl.textContent = '当前处于「暂停上报（个人号模式）」：在此期间扫描到的新调用仅记录在本机并标记跳过，恢复上报后也不会误算进拼车账本。';
    alertEl.classList.remove('hidden');
  } else if (runtime.last_sync_error) {
    alertEl.className = 'banner banner-warn';
    alertEl.textContent = `远端同步暂未成功：${runtime.last_sync_error}（数据已安全缓存在本地 SQLite，恢复后自动补传）`;
    alertEl.classList.remove('hidden');
  } else {
    alertEl.classList.add('hidden');
  }

  // 本机用量卡片
  document.getElementById('local-total-cost').textContent = fmtUSD(local_summary.total_cost_usd);
  document.getElementById('local-scan-meta').textContent =
    `最近扫描：${fmtRelativeTime(runtime.last_scan_at)}${runtime.last_sync_at ? ' · 最近同步：' + fmtRelativeTime(runtime.last_sync_at) : ''}`;
  document.getElementById('local-pool-split').innerHTML = `
    <span class="kv-item"><span class="badge badge-gemini">Gemini</span> <strong class="num">${fmtUSD(local_summary.gemini_cost_usd)}</strong></span>
    <span class="kv-item"><span class="badge badge-claude">Claude &amp; GPT</span> <strong class="num">${fmtUSD(local_summary.claude_gpt_cost_usd)}</strong></span>
    <span class="kv-item">缓存命中率 <strong class="num">${Math.round(local_summary.cache_hit_rate)}%</strong></span>
    <span class="kv-item">输入 <strong class="num">${fmtTokens(local_summary.input_tokens)}</strong> / 输出 <strong class="num">${fmtTokens(local_summary.output_tokens)}</strong></span>
  `;

  document.getElementById('stat-included').textContent = sync_stats.included_usage ?? sync_stats.total_usage;
  document.getElementById('stat-synced').textContent = sync_stats.synced_usage;
  document.getElementById('stat-pending').textContent = sync_stats.pending_usage;
  const filteredTotal = Number(sync_stats.account_filtered_usage || 0) + Number(sync_stats.skipped_usage || 0);
  document.getElementById('stat-skipped').textContent = filteredTotal;
  document.getElementById('stat-skipped').title =
    `账号过滤跳过 ${sync_stats.account_filtered_usage || 0} 笔，手动暂停跳过 ${sync_stats.skipped_usage || 0} 笔`;

  const tbody = document.getElementById('local-models-tbody');
  const models = local_summary.models || [];
  if (!models.length) {
    tbody.innerHTML = '<tr><td colspan="4" class="empty-state">本窗口内暂无本机调用记录</td></tr>';
  } else {
    tbody.innerHTML = models.slice(0, 8).map((m) => `
      <tr>
        <td>
          <span class="dot" style="background:${m.pool === 'claude_gpt' ? 'var(--claude)' : 'var(--gemini)'};margin-right:6px"></span>
          <strong>${escapeHTML(m.model)}</strong>
        </td>
        <td class="hide-mobile"><span class="badge ${poolBadgeClass(m.pool)}">${escapeHTML(poolLabel(m.pool))}</span></td>
        <td class="text-right num hide-mobile">${m.event_count}</td>
        <td class="text-right num"><strong>${fmtUSD(m.cost_usd)}</strong></td>
      </tr>
    `).join('');
  }

  // 服务端统一下发提示
  const remoteRuleHint = document.getElementById('cfg-remote-rule-hint');
  if (hasRemote) {
    if (config.remote_bound_accounts_raw) {
      remoteRuleHint.textContent = `服务端下发：${config.remote_bound_accounts_raw}（${config.remote_strict_account_match ? '严格模式' : '宽松模式'}）`;
    } else if (config.remote_config_synced_at) {
      remoteRuleHint.textContent = '服务端当前未限制绑定账号（全部计入）';
    } else {
      remoteRuleHint.textContent = '尚未拉取到服务端账号绑定配置，点击同步即可获取';
    }
  } else {
    remoteRuleHint.textContent = '当前为纯本地模式，直接生效下方填写的本地绑定邮箱与严格模式';
  }
  document.getElementById('cfg-override-row').classList.toggle('hidden', !hasRemote);

  // 表单回填（仅首次加载避免打断用户输入）
  if (!state.configLoaded) {
    document.getElementById('cfg-server-url').value = config.server_url || '';
    document.getElementById('cfg-token-hint').textContent = config.has_token ? `（当前已保存：${config.token_prefix}）` : '（未配置）';
    document.getElementById('cfg-extra-dirs').value = (config.extra_dirs || []).join('\n');
    document.getElementById('cfg-local-bound-accounts').value = config.local_bound_accounts_raw || '';
    document.getElementById('cfg-local-strict-match').checked = config.local_strict_account_match !== false;
    document.getElementById('cfg-use-local-override').checked = !!config.use_local_account_override;
    state.configLoaded = true;
  }

  // 扫描目录状态
  const sourcesEl = document.getElementById('sources-list');
  sourcesEl.innerHTML = (sources || []).map((s) => `
    <div class="source-row">
      <div style="min-width:0;flex:1">
        <div style="font-weight:600;color:var(--text)">${escapeHTML(s.label)}</div>
        <div class="source-path" title="${escapeHTML(s.path)}">${escapeHTML(s.path)}</div>
      </div>
      <span class="badge ${s.exists ? 'badge-ok' : 'badge-neutral'} num">
        ${s.exists ? `${s.file_count} 个会话` : '未发现目录'}
      </span>
    </div>
  `).join('');
}

function renderTeamSection(res) {
  const box = document.getElementById('team-section');
  const sub = document.getElementById('team-section-sub');
  if (!res.configured || !res.dashboard) {
    sub.textContent = '当前为纯本地模式';
    box.innerHTML = `
      <div class="card empty-state">
        尚未绑定远端拼车服务端。你可以在上方填写团队服务端地址与个人专属 Token，保存后即可在此同屏查看全队 4 人配额对比与 25% 均摊进度。
      </div>
    `;
    return;
  }

  const d = res.dashboard;
  sub.textContent = `全队 20x 已用 ${fmtUSD(d.team.total_cost_usd)} / ${fmtUSD(d.team.pool_cap_usd)}（${fmtPct(d.team.usage_pct_of_cap)}）`;
  const membersHTML = (d.members || []).map(renderMemberCardHTML).join('');
  box.innerHTML = `<div class="members-grid">${membersHTML}</div>`;
}

init();
