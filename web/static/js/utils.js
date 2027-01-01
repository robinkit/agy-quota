export const DISPLAY_MODE_STORAGE_KEY = 'agy_quota_display_mode';

export function normalizeDisplayMode(raw) {
  return raw === 'used' ? 'used' : 'remaining';
}

export function loadDisplayMode(storage = typeof window !== 'undefined' ? window.localStorage : null) {
  try {
    return normalizeDisplayMode(storage?.getItem?.(DISPLAY_MODE_STORAGE_KEY));
  } catch {
    return 'remaining';
  }
}

export function saveDisplayMode(mode, storage = typeof window !== 'undefined' ? window.localStorage : null) {
  const norm = normalizeDisplayMode(mode);
  try {
    storage?.setItem?.(DISPLAY_MODE_STORAGE_KEY, norm);
  } catch {
    // 忽略受限环境存储异常
  }
  return norm;
}

export function fmtUSD(v) {
  const n = Number(v || 0);
  if (n >= 100) return '$' + n.toFixed(2);
  if (n >= 1) return '$' + n.toFixed(2);
  if (n > 0 && n < 0.01) return '$' + n.toFixed(4);
  return '$' + n.toFixed(2);
}

export function fmtTokens(n) {
  const v = Number(n || 0);
  if (v >= 1_000_000_000) return (v / 1_000_000_000).toFixed(2) + 'B';
  if (v >= 1_000_000) return (v / 1_000_000).toFixed(2) + 'M';
  if (v >= 1_000) return (v / 1_000).toFixed(1) + 'K';
  return String(v);
}

export function fmtPct(v) {
  return Number(v || 0).toFixed(1) + '%';
}

export function fmtTimeShort(iso) {
  if (!iso) return '从未';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (x) => String(x).padStart(2, '0');
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function fmtRelativeTime(iso) {
  if (!iso) return '从未同步';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
  if (diffSec < 60) return '刚刚';
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)} 分钟前`;
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)} 小时前`;
  return `${Math.floor(diffSec / 86400)} 天前`;
}

export function poolLabel(pool) {
  if (pool === 'gemini') return 'Gemini 池';
  if (pool === 'claude_gpt') return 'Claude & GPT 池';
  if (pool === 'all') return '全部池子';
  return '未识别池子';
}

export function poolBadgeClass(pool) {
  if (pool === 'gemini') return 'badge-gemini';
  if (pool === 'claude_gpt') return 'badge-claude';
  return 'badge-neutral';
}

export function escapeHTML(str) {
  return String(str ?? '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export async function apiFetch(url, options = {}) {
  const opts = {
    credentials: 'same-origin',
    ...options,
    headers: {
      'Content-Type': 'application/json',
      'X-Requested-With': 'agy-quota',
      ...(options.headers || {}),
    },
  };
  const resp = await fetch(url, opts);
  let data = null;
  try {
    data = await resp.json();
  } catch {
    data = {};
  }
  if (!resp.ok) {
    const err = new Error(data?.error || `请求失败 (${resp.status})`);
    err.status = resp.status;
    err.data = data;
    throw err;
  }
  return data;
}

export function showToast(msg, isError = false) {
  let box = document.getElementById('toast-container');
  if (!box) {
    box = document.createElement('div');
    box.id = 'toast-container';
    box.className = 'toast-container';
    document.body.appendChild(box);
  }
  const el = document.createElement('div');
  el.className = 'toast' + (isError ? ' toast-error' : '');
  el.textContent = msg;
  box.appendChild(el);
  setTimeout(() => {
    el.remove();
  }, 3200);
}

export function renderHeartbeatBadge(status, lastAt) {
  if (status === 'online') {
    return `<span class="badge badge-ok" title="最后心跳: ${escapeHTML(fmtTimeShort(lastAt))}"><span class="dot dot-ok"></span>在线</span>`;
  }
  if (status === 'recent') {
    return `<span class="badge badge-neutral" title="最后心跳: ${escapeHTML(fmtTimeShort(lastAt))}"><span class="dot dot-ok"></span>${escapeHTML(fmtRelativeTime(lastAt))}</span>`;
  }
  if (status === 'offline_warn') {
    return `<span class="badge badge-warn" title="最后心跳: ${escapeHTML(fmtTimeShort(lastAt))}"><span class="dot dot-warn"></span>离线超 24h · 检查采集器</span>`;
  }
  return `<span class="badge badge-neutral"><span class="dot dot-neutral"></span>未连接采集器</span>`;
}

export function renderQuotaStatusBadge(status, pct) {
  const p = Number(pct || 0);
  if (status === 'over' || p >= 95) {
    return `<span class="badge badge-danger num">接近/超额 (${fmtPct(p)})</span>`;
  }
  if (status === 'warn' || p >= 75) {
    return `<span class="badge badge-warn num">偏高警戒 (${fmtPct(p)})</span>`;
  }
  return `<span class="badge badge-ok num">健康 (${fmtPct(p)})</span>`;
}

export function renderAccountMatchBadge(m) {
  const st = m?.account_match_status || '';
  const filtered = Number(m?.filtered_count || 0);
  const filterHint = filtered > 0 ? ` · 本机已过滤 ${filtered} 笔其他账号` : '';
  if (st === 'matched') {
    const maskHint = m.account_masked ? `匹配账号：${m.account_masked}` : '已匹配拼车账号';
    return `<span class="badge badge-ok" title="${escapeHTML(maskHint + filterHint)}">已匹配</span>`;
  }
  if (st === 'mismatched') {
    return `<span class="badge badge-warn" title="${escapeHTML('当前识别到非绑定账号，已自动跳过上报' + filterHint)}">非拼车号</span>`;
  }
  if (st === 'paused') {
    return `<span class="badge badge-warn" title="成员当前已手动暂停上报（个人号模式）">已暂停</span>`;
  }
  return '';
}

export function roleLabel(role) {
  switch (role) {
    case 'owner': return '站长';
    case 'captain': return '车主';
    case 'member': return '乘客';
    case 'viewer': return '只读队友';
    default: return '成员';
  }
}

export function renderMemberCardHTML(m, opts = {}) {
  const displayMode = normalizeDisplayMode(opts.displayMode);
  const isRemaining = displayMode === 'remaining';
  const hasEff = typeof m.effective_cap_usd === 'number' && Number.isFinite(m.effective_cap_usd) && m.effective_cap_usd > 0;
  const effCap = hasEff ? m.effective_cap_usd : Number(m.quota_cap_usd || 0);
  const refCap =
    typeof m.reference_cap_usd === 'number' && Number.isFinite(m.reference_cap_usd) && m.reference_cap_usd > 0
      ? m.reference_cap_usd
      : Number(m.quota_cap_usd || 0);
  const isCalibrated = m.effective_cap_source === 'calibrated' && hasEff;
  const costUsd = Number(m.cost_usd || 0);
  const effPct =
    typeof m.effective_used_pct === 'number' && Number.isFinite(m.effective_used_pct)
      ? m.effective_used_pct
      : effCap > 0
        ? (costUsd / effCap) * 100
        : Number(m.quota_usage_pct || 0);
  const isPureStat = opts.window === '30d' || effCap <= 0;
  const isOver = !isPureStat && effPct >= 100;
  const overPct = isPureStat ? 0 : Math.max(0, effPct - 100);
  const remPct = isPureStat ? 100 : Math.min(100, Math.max(0, 100 - effPct));
  const remUsd = isPureStat ? 0 : Math.max(0, effCap - costUsd);
  const effectiveStatus = isPureStat
    ? 'ok'
    : effPct >= 95 || m.quota_status === 'over'
      ? 'over'
      : effPct >= 75 || m.quota_status === 'warn'
        ? 'warn'
        : 'ok';
  const fillCls = effectiveStatus === 'over' ? 'fill-danger' : effectiveStatus === 'warn' ? 'fill-warn' : 'fill-ok';
  const quotaBarWidth = isPureStat ? 0 : (isRemaining ? (isOver ? 0 : remPct) : Math.min(100, Math.max(0, effPct)));
  const teamShareWidth = Math.min(100, Math.max(0, Number(m.team_share_pct || 0)));
  const benchPct = Math.min(96, Math.max(4, Number(m.share_pct || 25)));
  const emailDisplay = m.email || m.email_mask || '';
  const deviceCount = Number(m.device_count || 0);
  const capHTML = isPureStat
    ? '<div class="member-cap num">月度纯统计</div><div class="member-cap-ref">不设默认 30d 限额</div>'
    : isCalibrated
      ? `<div class="member-cap num" title="按官方实时校准反推满池均摊">实测均摊 ≈ ${fmtUSD(effCap)}</div><div class="member-cap-ref num">参考 ${fmtUSD(refCap)}</div>`
      : `<div class="member-cap num">参考均摊 ${fmtUSD(effCap)}</div>`;
  const personalProgressLabel = isPureStat
    ? '30 天累计消费'
    : isRemaining
      ? (isCalibrated ? '个人实测剩余额度' : '个人参考剩余额度')
      : (isCalibrated ? '个人实测额度已用' : '个人参考额度已用');
  let personalStatusBadgeHTML = '';
  if (isPureStat) {
    personalStatusBadgeHTML = `<span class="badge badge-neutral num">仅统计 · ${fmtUSD(costUsd)}</span>`;
  } else if (isRemaining) {
    if (isOver) {
      personalStatusBadgeHTML = `<span class="badge badge-danger num">已超额 +${fmtPct(overPct)}</span>`;
    } else if (effectiveStatus === 'over') {
      personalStatusBadgeHTML = `<span class="badge badge-danger num">告急 · 剩 ${fmtPct(remPct)} (${fmtUSD(remUsd)})</span>`;
    } else if (effectiveStatus === 'warn') {
      personalStatusBadgeHTML = `<span class="badge badge-warn num">偏低 · 剩 ${fmtPct(remPct)} (${fmtUSD(remUsd)})</span>`;
    } else {
      personalStatusBadgeHTML = `<span class="badge badge-ok num">剩 ${fmtPct(remPct)} (${fmtUSD(remUsd)})</span>`;
    }
  } else {
    personalStatusBadgeHTML = renderQuotaStatusBadge(effectiveStatus, effPct);
  }
  const editSelfBtn = (opts.allowEditSelf && m.is_self)
    ? '<button class="btn btn-sm btn-inline-edit" data-edit-self-name="1" type="button">改备注</button>'
    : '';
  const adjUsd = Number(m.manual_adjustment_usd || 0);
  const adjBadgeHTML = Math.abs(adjUsd) >= 0.005
    ? `<span class="badge badge-neutral num" title="含站长手动用量校准净额">校准 ${adjUsd > 0 ? '+' : '-'}${fmtUSD(Math.abs(adjUsd))}</span>`
    : '';
  const tgBadgeHTML = m.tg_bound
    ? '<span class="badge badge-ok" title="已绑定个人 Telegram 监控推送">TG</span>'
    : '';
  const ruleStatuses = Array.isArray(m.rule_statuses) ? m.rule_statuses : [];
  const rulesHTML = ruleStatuses.length > 0
    ? `<div class="member-rules-strip">${ruleStatuses.slice(0, 4).map((rs) => {
        const st = String(rs.status || 'ok').toLowerCase();
        const cls = st === 'critical' ? 'badge-danger' : st === 'warn' ? 'badge-warn' : 'badge-neutral';
        const topTip = Array.isArray(rs.top_models) && rs.top_models.length
          ? ' · 主力: ' + rs.top_models.map((tm) => `${tm.model}(${Math.round(Number(tm.share_pct || 0))}%)`).join(', ')
          : '';
        const tip = `${rs.name}: 已用 ${fmtUSD(rs.spent_usd)} / ${fmtUSD(rs.base_usd)} (${fmtPct(rs.used_pct)})${topTip}`;
        return `<span class="badge ${cls} num" title="${escapeHTML(tip)}">${escapeHTML(rs.name)} ${fmtPct(rs.used_pct)}</span>`;
      }).join('')}</div>`
    : '';
  const modelsHTML = (m.models && m.models.length > 0)
    ? m.models.slice(0, 4).map((md) => `
      <span class="model-chip">
        <span class="dot ${md.pool === 'claude_gpt' ? 'dot-warn' : 'dot-ok'}" style="background:${md.pool === 'claude_gpt' ? 'var(--claude)' : 'var(--gemini)'}"></span>
        <span class="model-chip-name" title="${escapeHTML(md.model)}">${escapeHTML(md.model)}</span>
        <strong class="num">${fmtUSD(md.cost_usd)}</strong>
        ${md.unconfigured ? '<span class="badge badge-warn" style="padding:1px 5px;font-size:10px">未配价</span>' : ''}
      </span>
    `).join('')
    : '<span class="card-subtitle">本窗口暂无调用记录</span>';

  return `
    <article class="card member-card${m.is_self ? ' member-card-self' : ''}">
      <div class="member-top">
        <div class="member-ident">
          <div class="member-name-row">
            <span class="member-name">${escapeHTML(m.name)}</span>
            ${m.is_self ? '<span class="badge badge-ok">我</span>' : ''}
            ${m.role === 'captain' ? '<span class="badge badge-gemini">车主</span>' : ''}
            ${!m.enabled ? '<span class="badge badge-danger">已禁用</span>' : ''}
            ${tgBadgeHTML}
            ${adjBadgeHTML}
            ${renderHeartbeatBadge(m.heartbeat_status, m.last_heartbeat_at)}
            ${renderAccountMatchBadge(m)}
            ${editSelfBtn}
          </div>
          ${m.note ? `<div class="card-subtitle" style="margin-top:2px">${escapeHTML(m.note)}</div>` : ''}
          ${emailDisplay ? `<div class="member-email-line"><span class="account-email-code">${escapeHTML(emailDisplay)}</span>${deviceCount > 0 ? `<span class="badge badge-neutral">${deviceCount} 台设备</span>` : ''}</div>` : ''}
          <div class="card-subtitle" style="margin-top:4px">
            均摊基准 ${fmtPct(m.share_pct)}${m.agent_os ? ' · ' + escapeHTML(m.agent_os) : ''}${Number(m.filtered_count || 0) > 0 ? ` · 已跳过 ${Number(m.filtered_count)} 笔其他账号` : ''}
          </div>
        </div>
        <div class="member-cost-box">
          <div class="member-cost num">${fmtUSD(m.cost_usd)}</div>
          ${capHTML}
        </div>
      </div>

      <div class="progress-wrap" style="margin-top:2px">
        <div class="progress-meta">
          <span>${personalProgressLabel}</span>
          ${personalStatusBadgeHTML}
        </div>
        <div class="progress-track">
          <div class="progress-fill ${fillCls}" style="width:${quotaBarWidth}%"></div>
        </div>
      </div>

      <div class="progress-wrap" style="margin-top:8px">
        <div class="progress-meta">
          <span>占全队总消耗比例</span>
          <strong class="num">${fmtPct(m.team_share_pct)}</strong>
        </div>
        <div class="progress-track has-benchmark">
          <div class="progress-fill fill-primary" style="width:${teamShareWidth}%"></div>
          <div class="benchmark-line" style="left:${benchPct}%" data-label="基准 ${Math.round(m.share_pct)}%"></div>
        </div>
      </div>

      <div class="token-strip">
        <div>
          <div class="token-cell-label">输入 Token</div>
          <div class="token-cell-val num">${fmtTokens(m.input_tokens)}</div>
        </div>
        <div>
          <div class="token-cell-label">缓存读取</div>
          <div class="token-cell-val num">${fmtTokens(m.cache_read_tokens)} (${Math.round(m.cache_hit_rate)}%)</div>
        </div>
        <div>
          <div class="token-cell-label">输出 Token</div>
          <div class="token-cell-val num">${fmtTokens(m.output_tokens)}</div>
        </div>
        <div>
          <div class="token-cell-label">调用次数</div>
          <div class="token-cell-val num">${m.event_count} 次</div>
        </div>
      </div>

      ${rulesHTML}
      <div class="model-chips">${modelsHTML}</div>
    </article>
  `;
}
