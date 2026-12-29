// AGY Quota 右侧栏面板样式表：零外部依赖、原生适配 Orca 亮/暗双主题、对齐 Magpie 清爽卡片层次。

export const PANEL_CSS = `
:root {
  --aq-bg: var(--orca-background, #f5f7fb);
  --aq-fg: var(--orca-foreground, #0f172a);
  --aq-muted-fg: var(--orca-muted-foreground, #64748b);
  --aq-secondary-fg: #475569;
  --aq-card: var(--orca-card, #ffffff);
  --aq-surface: var(--orca-muted, #f1f5f9);
  --aq-track: #e2e8f0;
  --aq-border: var(--orca-border, #e5e8f0);
  --aq-border-strong: #cbd5e1;
  --aq-accent: #2563eb;
  --aq-accent-hover: #1d4ed8;
  --aq-accent-soft: rgba(37, 99, 235, 0.11);
  --aq-self-bg: linear-gradient(135deg, rgba(37, 99, 235, 0.07) 0%, rgba(37, 99, 235, 0.03) 100%);
  --aq-self-border: rgba(37, 99, 235, 0.24);
  --aq-claude: #7c3aed;
  --aq-claude-soft: rgba(124, 58, 237, 0.12);
  --aq-ok: #10b981;
  --aq-ok-text: #047857;
  --aq-ok-soft: rgba(16, 185, 129, 0.13);
  --aq-warn: #f59e0b;
  --aq-warn-text: #b45309;
  --aq-warn-soft: rgba(245, 158, 11, 0.15);
  --aq-err: #ef4444;
  --aq-err-text: #b91c1c;
  --aq-err-soft: rgba(239, 68, 68, 0.13);
  --aq-bench: #334155;
  --aq-shadow: 0 1px 2px rgba(15, 23, 42, 0.04), 0 3px 10px rgba(15, 23, 42, 0.03);
  --aq-font: var(--orca-font-sans, -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif);
  --aq-mono: var(--orca-font-mono, ui-monospace, SFMono-Regular, Menlo, Consolas, monospace);
}

html.dark {
  --aq-bg: var(--orca-background, #0f172a);
  --aq-fg: var(--orca-foreground, #f1f5f9);
  --aq-muted-fg: var(--orca-muted-foreground, #94a3b8);
  --aq-secondary-fg: #cbd5e1;
  --aq-card: var(--orca-card, #162033);
  --aq-surface: var(--orca-muted, #1e293b);
  --aq-track: #263449;
  --aq-border: var(--orca-border, #263449);
  --aq-border-strong: #3b4d68;
  --aq-accent: #60a5fa;
  --aq-accent-hover: #3b82f6;
  --aq-accent-soft: rgba(96, 165, 250, 0.16);
  --aq-self-bg: linear-gradient(135deg, rgba(59, 130, 246, 0.16) 0%, rgba(59, 130, 246, 0.06) 100%);
  --aq-self-border: rgba(96, 165, 250, 0.34);
  --aq-claude: #a78bfa;
  --aq-claude-soft: rgba(167, 139, 250, 0.18);
  --aq-ok: #34d399;
  --aq-ok-text: #6ee7b7;
  --aq-ok-soft: rgba(52, 211, 153, 0.16);
  --aq-warn: #fbbf24;
  --aq-warn-text: #fcd34d;
  --aq-warn-soft: rgba(251, 191, 36, 0.16);
  --aq-err: #f87171;
  --aq-err-text: #fca5a5;
  --aq-err-soft: rgba(248, 113, 113, 0.16);
  --aq-bench: #cbd5e1;
  --aq-shadow: 0 1px 3px rgba(0, 0, 0, 0.28);
}

* {
  box-sizing: border-box;
}

html, body {
  margin: 0;
  padding: 0;
  background: var(--aq-bg);
  color: var(--aq-fg);
  font-family: var(--aq-font);
  font-size: 13px;
  line-height: 1.45;
  overflow-x: hidden;
  -webkit-font-smoothing: antialiased;
}

button, input, select {
  font-family: inherit;
  font-size: inherit;
  color: inherit;
}

.aq-num {
  font-variant-numeric: tabular-nums;
}

.aq-app {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 8px 10px 14px;
  min-height: 100vh;
  max-width: 100%;
  container-type: inline-size;
}

/* 通用卡片 */
.aq-card {
  background: var(--aq-card);
  border: 1px solid var(--aq-border);
  border-radius: 11px;
  padding: 10px 12px;
  box-shadow: var(--aq-shadow);
  min-width: 0;
}

/* 极简 1 行顶栏 */
.aq-topbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 2px 1px;
  min-width: 0;
}

.aq-brand-wrap {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  flex: 1;
}

.aq-brand {
  font-size: 14px;
  font-weight: 750;
  letter-spacing: -0.015em;
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-header-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

/* 徽标 / 状态胶囊 */
.aq-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 170px;
  min-width: 0;
}

.aq-pill-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-pill-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
  flex-shrink: 0;
}

.aq-pill.tone-ok {
  color: var(--aq-ok-text);
  background: var(--aq-ok-soft);
}

.aq-pill.tone-warn {
  color: var(--aq-warn-text);
  background: var(--aq-warn-soft);
}

.aq-pill.tone-err {
  color: var(--aq-err-text);
  background: var(--aq-err-soft);
}

.aq-pill.tone-info {
  color: var(--aq-accent);
  background: var(--aq-accent-soft);
}

.aq-pill.tone-muted {
  color: var(--aq-muted-fg);
  background: var(--aq-surface);
}

/* 顶栏紧凑按钮 */
.aq-btn-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 27px;
  padding: 0 8px;
  border: 1px solid var(--aq-border);
  border-radius: 8px;
  background: var(--aq-card);
  color: var(--aq-fg);
  font-size: 11.5px;
  font-weight: 550;
  cursor: pointer;
  transition: background 0.14s ease, border-color 0.14s ease, opacity 0.14s ease;
  white-space: nowrap;
  box-shadow: 0 1px 1px rgba(15, 23, 42, 0.03);
}

.aq-btn-icon:hover:not(:disabled) {
  border-color: var(--aq-border-strong);
  background: var(--aq-surface);
}

.aq-btn-icon.is-active {
  border-color: var(--aq-accent);
  color: var(--aq-accent);
  background: var(--aq-accent-soft);
}

.aq-btn-icon:disabled {
  opacity: 0.55;
  cursor: default;
}

.aq-btn-icon svg {
  width: 13px;
  height: 13px;
  flex-shrink: 0;
}

.aq-spin {
  display: inline-flex;
  animation: aq-spin 0.85s linear infinite;
}

@keyframes aq-spin {
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
}

.aq-btn-primary {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 32px;
  padding: 0 14px;
  border: none;
  border-radius: 8px;
  background: var(--aq-accent);
  color: #ffffff;
  font-size: 12.5px;
  font-weight: 600;
  cursor: pointer;
  transition: background 0.14s ease, opacity 0.14s ease;
}

.aq-btn-primary:hover:not(:disabled) {
  background: var(--aq-accent-hover);
}

.aq-btn-primary:disabled {
  opacity: 0.6;
  cursor: default;
}

.aq-btn-ghost {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 5px;
  height: 30px;
  padding: 0 10px;
  border: 1px solid var(--aq-border);
  border-radius: 7px;
  background: transparent;
  color: var(--aq-fg);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.14s ease, border-color 0.14s ease;
}

.aq-btn-ghost:hover:not(:disabled) {
  background: var(--aq-surface);
  border-color: var(--aq-border-strong);
}

.aq-btn-ghost:disabled {
  opacity: 0.55;
  cursor: default;
}

.aq-btn-xs {
  height: 23px;
  padding: 0 8px;
  font-size: 11px;
  border-radius: 6px;
  white-space: nowrap;
  flex-shrink: 0;
}

/* 顶部异常/告警条（仅异常、暂停或账号不匹配时浮出，正常态零噪音） */
.aq-alert-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 6px 10px;
  border-radius: 9px;
  font-size: 11.5px;
  font-weight: 550;
  border: 1px solid transparent;
  min-width: 0;
}

.aq-alert-strip.tone-warn {
  background: var(--aq-warn-soft);
  color: var(--aq-warn-text);
}

.aq-alert-strip.tone-err {
  background: var(--aq-err-soft);
  color: var(--aq-err-text);
}

.aq-alert-strip-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.aq-alert-err {
  padding: 7px 9px;
  border-radius: 8px;
  background: var(--aq-err-soft);
  color: var(--aq-err-text);
  font-size: 11.5px;
  word-break: break-word;
}

.aq-notice {
  padding: 7px 10px;
  border-radius: 8px;
  font-size: 12px;
  font-weight: 500;
}

.aq-notice.tone-ok {
  background: var(--aq-ok-soft);
  color: var(--aq-ok-text);
}

.aq-notice.tone-err {
  background: var(--aq-err-soft);
  color: var(--aq-err-text);
}

/* 收纳在「配置」视图中的本机运维详情 */
.aq-ops-box {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-radius: 9px;
  background: var(--aq-surface);
  border: 1px solid var(--aq-border);
  margin-bottom: 10px;
}

.aq-identity-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}

.aq-identity-main {
  display: flex;
  flex-direction: column;
  gap: 1px;
  min-width: 0;
  flex: 1;
}

.aq-carpool-line {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.aq-carpool-name {
  font-size: 12.5px;
  font-weight: 650;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-member-line {
  font-size: 11px;
  color: var(--aq-muted-fg);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-match-strip {
  display: flex;
  align-items: center;
  padding: 4px 8px;
  border-radius: 7px;
  font-size: 11px;
  min-width: 0;
}

.aq-match-strip.tone-ok {
  background: var(--aq-ok-soft);
  color: var(--aq-ok-text);
}

.aq-match-strip.tone-warn {
  background: var(--aq-warn-soft);
  color: var(--aq-warn-text);
}

.aq-match-strip.tone-muted {
  background: var(--aq-card);
  color: var(--aq-muted-fg);
}

.aq-match-text {
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

.aq-sync-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 10.5px;
  color: var(--aq-muted-fg);
  flex-wrap: wrap;
}

/* 3 参数折叠配置表单 */
.aq-form {
  display: flex;
  flex-direction: column;
  gap: 9px;
}

.aq-form-title {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12.5px;
  font-weight: 700;
}

.aq-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.aq-field label {
  font-size: 11.5px;
  font-weight: 600;
  color: var(--aq-fg);
}

.aq-field-hint {
  font-size: 10.5px;
  color: var(--aq-muted-fg);
}

.aq-input {
  width: 100%;
  height: 31px;
  padding: 0 9px;
  border: 1px solid var(--aq-border);
  border-radius: 7px;
  background: var(--aq-bg);
  color: var(--aq-fg);
  font-size: 12.5px;
  outline: none;
  transition: border-color 0.14s ease, box-shadow 0.14s ease;
}

.aq-input:focus {
  border-color: var(--aq-accent);
  box-shadow: 0 0 0 2px var(--aq-accent-soft);
}

.aq-input-mono {
  font-family: var(--aq-mono);
}

.aq-form-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.aq-check-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--aq-fg);
  cursor: pointer;
  user-select: none;
}

.aq-check-label input[type="checkbox"] {
  accent-color: var(--aq-accent);
  margin: 0;
}

.aq-check-strong {
  font-weight: 600;
}

.aq-toggle-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 7px 9px;
  border-radius: 8px;
  background: var(--aq-surface);
  border: 1px solid var(--aq-border);
}

.aq-toggle-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}

.aq-interval-wrap {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 11.5px;
  color: var(--aq-muted-fg);
}

.aq-input-sm {
  width: 62px;
  height: 26px;
  padding: 0 6px;
  text-align: center;
}

.aq-form-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  padding-top: 2px;
}

.aq-form-actions .aq-btn-primary {
  flex: 1;
}

.aq-privacy-note {
  font-size: 11px;
  color: var(--aq-muted-fg);
  line-height: 1.4;
  padding-top: 4px;
  border-top: 1px dashed var(--aq-border);
}

/* 单排筛选条（时间窗 + 配额池 + 剩余/已用模式同一排，窄宽时优雅折行） */
.aq-filters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.aq-filters-right {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  max-width: 100%;
  min-width: 0;
}

.aq-seg {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 9px;
  background: var(--aq-card);
  border: 1px solid var(--aq-border);
  max-width: 100%;
  min-width: 0;
}

.aq-seg-btn {
  height: 24px;
  padding: 0 8px;
  border: 1px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--aq-muted-fg);
  font-size: 11.5px;
  font-weight: 550;
  cursor: pointer;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transition: background 0.14s ease, color 0.14s ease, border-color 0.14s ease;
}

.aq-seg-btn:hover:not(.is-active) {
  color: var(--aq-fg);
  background: var(--aq-surface);
}

.aq-seg-btn:focus-visible {
  outline: 2px solid var(--aq-accent);
  outline-offset: 2px;
}

.aq-seg-btn.is-active {
  background: var(--aq-accent-soft);
  color: var(--aq-accent);
  border-color: rgba(37, 99, 235, 0.2);
  font-weight: 650;
}

@media (max-width: 419px) {
  .aq-filters-right {
    width: 100%;
    justify-content: space-between;
  }

  .aq-seg {
    display: grid;
    width: 100%;
  }

  .aq-filters-right .aq-seg-3 {
    flex: 1 1 0;
    width: auto;
  }

  .aq-filters-right .aq-seg-2 {
    display: inline-flex;
    width: auto;
    flex-shrink: 0;
  }

  .aq-seg-4 {
    grid-template-columns: repeat(4, minmax(0, 1fr));
  }

  .aq-seg-3 {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .aq-seg-btn {
    padding: 0 6px;
  }
}

/* 第一视觉主体：共享池真实水位主卡 */
.aq-hero-card {
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 11px 13px;
}

.aq-hero-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}

.aq-hero-title-wrap {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.aq-pool-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}

.aq-pool-dot.tone-gemini { background: var(--aq-accent); }
.aq-pool-dot.tone-claude { background: var(--aq-claude); }

.aq-hero-title {
  font-size: 12.5px;
  font-weight: 700;
  color: var(--aq-fg);
  white-space: nowrap;
}

.aq-mini-pill {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 10px;
  font-weight: 600;
  white-space: nowrap;
}

.aq-mini-pill.tone-ok {
  background: var(--aq-ok-soft);
  color: var(--aq-ok-text);
}

.aq-mini-pill.tone-muted {
  background: var(--aq-surface);
  color: var(--aq-muted-fg);
}

.aq-hero-reset {
  font-size: 11px;
  color: var(--aq-muted-fg);
  font-family: var(--aq-mono);
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-hero-body {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}

.aq-hero-primary {
  display: flex;
  align-items: baseline;
  gap: 6px;
  min-width: 0;
}

.aq-hero-big {
  font-size: 25px;
  font-weight: 800;
  line-height: 1.08;
  letter-spacing: -0.025em;
  font-family: var(--aq-mono);
}

.aq-hero-big.tone-ok { color: var(--aq-fg); }
.aq-hero-big.tone-warn { color: var(--aq-warn-text); }
.aq-hero-big.tone-over { color: var(--aq-err-text); }

.aq-hero-big-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--aq-muted-fg);
  white-space: nowrap;
}

.aq-hero-caps {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-shrink: 0;
}

.aq-hero-cap-item {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 1px;
}

.aq-hero-cap-label {
  font-size: 10px;
  color: var(--aq-muted-fg);
  line-height: 1.2;
}

.aq-hero-cap-val {
  font-size: 12.5px;
  font-weight: 700;
  font-family: var(--aq-mono);
  color: var(--aq-fg);
  line-height: 1.25;
}

.aq-hero-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 11px;
  color: var(--aq-muted-fg);
  min-width: 0;
}

.aq-hero-foot-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}

/* Claude 独立紧凑副条 */
.aq-subpool-row {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 2px;
  padding-top: 8px;
  border-top: 1px solid var(--aq-border);
  font-size: 11px;
  min-width: 0;
}

.aq-subpool-name {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-weight: 600;
  color: var(--aq-secondary-fg);
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-subpool-bar-wrap {
  flex: 1;
  min-width: 36px;
}

.aq-subpool-val {
  font-family: var(--aq-mono);
  color: var(--aq-muted-fg);
  font-size: 10.5px;
  white-space: nowrap;
  flex-shrink: 0;
}

/* 进度条通用 */
.aq-bar-track {
  position: relative;
  width: 100%;
  height: 7px;
  border-radius: 999px;
  background: var(--aq-track);
  overflow: hidden;
}

.aq-bar-track.aq-bar-thin {
  height: 5px;
}

.aq-bar-track.has-benchmark {
  overflow: visible;
}

.aq-bar-fill {
  height: 100%;
  border-radius: 999px;
  transition: width 0.22s ease;
}

.aq-bar-fill.tone-ok { background: var(--aq-ok); }
.aq-bar-fill.tone-warn { background: var(--aq-warn); }
.aq-bar-fill.tone-over { background: var(--aq-err); }
.aq-bar-fill.tone-accent { background: var(--aq-accent); }
.aq-bar-fill.tone-claude { background: var(--aq-claude); }

.aq-benchmark {
  position: absolute;
  top: -2px;
  bottom: -2px;
  width: 2px;
  border-radius: 1px;
  background: var(--aq-bench);
  pointer-events: none;
}

/* 我的本周配额聚焦高亮条 */
.aq-self-focus {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  border-radius: 11px;
  background: var(--aq-self-bg);
  border: 1px solid var(--aq-self-border);
  box-shadow: var(--aq-shadow);
  min-width: 0;
}

.aq-self-left {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.aq-self-kicker-row {
  display: flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
}

.aq-self-kicker {
  font-size: 11px;
  font-weight: 700;
  color: var(--aq-accent);
  white-space: nowrap;
}

.aq-self-name {
  font-size: 11px;
  color: var(--aq-muted-fg);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-self-money {
  display: flex;
  align-items: baseline;
  gap: 5px;
  flex-wrap: wrap;
}

.aq-self-cost {
  font-size: 16px;
  font-weight: 800;
  font-family: var(--aq-mono);
  letter-spacing: -0.02em;
  color: var(--aq-fg);
}

.aq-self-cap {
  font-size: 11px;
  color: var(--aq-muted-fg);
  font-family: var(--aq-mono);
  white-space: nowrap;
}

.aq-self-ratios {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-shrink: 0;
}

.aq-self-metric {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 1px;
}

.aq-self-pct {
  font-size: 16px;
  font-weight: 800;
  font-family: var(--aq-mono);
  line-height: 1.1;
}

.aq-self-pct.tone-ok { color: var(--aq-ok-text); }
.aq-self-pct.tone-warn { color: var(--aq-warn-text); }
.aq-self-pct.tone-over { color: var(--aq-err-text); }
.aq-self-pct.tone-accent { color: var(--aq-accent); }

.aq-self-pct-label {
  font-size: 10px;
  color: var(--aq-muted-fg);
  white-space: nowrap;
}

.aq-self-sep {
  width: 1px;
  height: 26px;
  background: var(--aq-border-strong);
  opacity: 0.6;
}

/* 第二视觉主体：2x2 双列成员卡片 */
.aq-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 2px 2px 0;
}

.aq-section-title {
  font-size: 12px;
  font-weight: 700;
  color: var(--aq-secondary-fg);
}

.aq-member-list {
  display: grid;
  grid-template-columns: 1fr;
  gap: 8px;
}

@media (min-width: 460px) {
  .aq-member-list {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
  }
}

@container (min-width: 440px) {
  .aq-member-list {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 8px;
  }
}

.aq-member-card {
  background: var(--aq-card);
  border: 1px solid var(--aq-border);
  border-radius: 11px;
  padding: 9px 11px;
  box-shadow: var(--aq-shadow);
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.aq-member-card.is-self {
  border-color: var(--aq-accent);
  box-shadow: 0 0 0 1px var(--aq-accent-soft), var(--aq-shadow);
}

.aq-member-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  min-width: 0;
}

.aq-member-name-wrap {
  display: flex;
  align-items: center;
  gap: 5px;
  min-width: 0;
  flex: 1;
}

.aq-member-name {
  font-size: 13px;
  font-weight: 700;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-member-cost {
  font-family: var(--aq-mono);
  font-weight: 750;
  font-size: 13.5px;
  color: var(--aq-fg);
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-tag {
  display: inline-flex;
  align-items: center;
  padding: 1px 5px;
  border-radius: 5px;
  font-size: 10px;
  font-weight: 700;
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-tag-self {
  background: var(--aq-accent-soft);
  color: var(--aq-accent);
}

.aq-tag-captain {
  background: var(--aq-warn-soft);
  color: var(--aq-warn-text);
}

.aq-hb-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  flex-shrink: 0;
}

.aq-hb-dot.tone-ok { background: var(--aq-ok); }
.aq-hb-dot.tone-warn { background: var(--aq-warn); }
.aq-hb-dot.tone-muted { background: var(--aq-muted-fg); opacity: 0.55; }

/* 成员双比例条 */
.aq-ratio-block {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.aq-ratio-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: 11px;
  color: var(--aq-muted-fg);
  line-height: 1.25;
}

.aq-ratio-val {
  font-family: var(--aq-mono);
  font-weight: 700;
  font-size: 11.5px;
  white-space: nowrap;
}

.aq-ratio-val.tone-ok { color: var(--aq-ok-text); }
.aq-ratio-val.tone-warn { color: var(--aq-warn-text); }
.aq-ratio-val.tone-over { color: var(--aq-err-text); }
.aq-ratio-val.tone-accent { color: var(--aq-accent); }

.aq-member-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding-top: 2px;
  font-size: 10.5px;
  color: var(--aq-muted-fg);
  line-height: 1.25;
}

.aq-member-foot-item {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.aq-rule-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

.aq-rule-pill {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: 10px;
  font-weight: 600;
  font-family: var(--aq-mono);
  background: var(--aq-surface-2, rgba(148, 163, 184, 0.14));
  color: var(--aq-muted-fg);
}

.aq-rule-pill.tone-warn {
  background: rgba(245, 158, 11, 0.16);
  color: var(--aq-warn-text);
}

.aq-rule-pill.tone-over {
  background: rgba(239, 68, 68, 0.16);
  color: var(--aq-err-text);
}

.aq-tg-card {
  margin-top: 8px;
  padding: 9px 10px;
  border-radius: 9px;
  border: 1px solid var(--aq-border);
  background: var(--aq-bg);
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.aq-tg-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.aq-tg-title {
  font-size: 11.5px;
  font-weight: 700;
  color: var(--aq-fg);
}

.aq-tg-toggles {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 12px;
}

.aq-tg-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.aq-tg-token-box {
  padding: 7px 8px;
  border-radius: 7px;
  border: 1px dashed var(--aq-border-strong);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.aq-tg-cmd,
.aq-tg-link {
  font-family: var(--aq-mono);
  font-size: 11px;
  word-break: break-all;
}

.aq-tg-link {
  color: var(--aq-accent);
  text-decoration: none;
}

.aq-tg-link:hover {
  text-decoration: underline;
}

/* 空态 */
.aq-empty {
  text-align: center;
  padding: 18px 12px;
  color: var(--aq-muted-fg);
  font-size: 12px;
}

/* 底部外链按钮 */
.aq-footer-link {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  width: 100%;
  height: 33px;
  border: 1px solid var(--aq-border);
  border-radius: 10px;
  background: var(--aq-card);
  color: var(--aq-accent);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
  box-shadow: var(--aq-shadow);
  transition: background 0.14s ease, border-color 0.14s ease;
}

.aq-footer-link:hover {
  background: var(--aq-accent-soft);
  border-color: var(--aq-accent);
}

.aq-footer-link svg {
  width: 13px;
  height: 13px;
}
`
