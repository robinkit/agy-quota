// AGY Quota 右侧栏面板样式表：零外部依赖、原生适配 Orca 亮/暗双主题、清爽紧凑卡片风。

export const PANEL_CSS = `
:root {
  --aq-bg: var(--orca-background, #f6f7f9);
  --aq-fg: var(--orca-foreground, #18181b);
  --aq-muted-fg: var(--orca-muted-foreground, #71717a);
  --aq-card: var(--orca-card, #ffffff);
  --aq-surface: var(--orca-muted, #f3f4f6);
  --aq-border: var(--orca-border, #e4e4e7);
  --aq-border-strong: #d4d4d8;
  --aq-accent: #2563eb;
  --aq-accent-hover: #1d4ed8;
  --aq-accent-soft: rgba(37, 99, 235, 0.1);
  --aq-ok: #16a34a;
  --aq-ok-soft: rgba(22, 163, 74, 0.12);
  --aq-warn: #d97706;
  --aq-warn-soft: rgba(217, 119, 6, 0.14);
  --aq-err: #dc2626;
  --aq-err-soft: rgba(220, 38, 38, 0.12);
  --aq-shadow: 0 1px 2px rgba(15, 23, 42, 0.05);
  --aq-font: var(--orca-font-sans, -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif);
  --aq-mono: var(--orca-font-mono, ui-monospace, SFMono-Regular, Menlo, Consolas, monospace);
}

html.dark {
  --aq-border-strong: rgba(255, 255, 255, 0.16);
  --aq-accent: #60a5fa;
  --aq-accent-hover: #3b82f6;
  --aq-accent-soft: rgba(96, 165, 250, 0.16);
  --aq-ok: #4ade80;
  --aq-ok-soft: rgba(74, 222, 128, 0.16);
  --aq-warn: #fbbf24;
  --aq-warn-soft: rgba(251, 191, 36, 0.16);
  --aq-err: #f87171;
  --aq-err-soft: rgba(248, 113, 113, 0.16);
  --aq-shadow: 0 1px 3px rgba(0, 0, 0, 0.3);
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
  border-radius: 9px;
  padding: 8px 10px;
  box-shadow: var(--aq-shadow);
  min-width: 0;
}

/* 顶栏 */
.aq-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  min-width: 0;
}

.aq-brand-wrap {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
}

.aq-brand {
  font-size: 14px;
  font-weight: 700;
  letter-spacing: -0.01em;
  white-space: nowrap;
}

.aq-header-actions {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

/* 徽标 / 胶囊 */
.aq-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-pill-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
}

.aq-pill.tone-ok {
  color: var(--aq-ok);
  background: var(--aq-ok-soft);
}

.aq-pill.tone-warn {
  color: var(--aq-warn);
  background: var(--aq-warn-soft);
}

.aq-pill.tone-err {
  color: var(--aq-err);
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

/* 按钮 */
.aq-btn-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 28px;
  padding: 0 8px;
  border: 1px solid var(--aq-border);
  border-radius: 7px;
  background: var(--aq-surface);
  color: var(--aq-fg);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.14s ease, border-color 0.14s ease, opacity 0.14s ease;
  white-space: nowrap;
}

.aq-btn-icon:hover:not(:disabled) {
  border-color: var(--aq-border-strong);
  background: var(--aq-card);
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
  width: 14px;
  height: 14px;
  flex-shrink: 0;
}

.aq-spin {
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
  height: 24px;
  padding: 0 8px;
  font-size: 11px;
  border-radius: 6px;
  white-space: nowrap;
  flex-shrink: 0;
}

/* 顶部身份与匹配摘要 */
.aq-identity-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 6px;
  padding-top: 6px;
  border-top: 1px solid var(--aq-border);
  min-width: 0;
}

.aq-identity-main {
  display: flex;
  flex-direction: column;
  gap: 2px;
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
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-member-line {
  font-size: 11.5px;
  color: var(--aq-muted-fg);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-match-strip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  margin-top: 6px;
  padding: 4px 8px;
  border-radius: 7px;
  font-size: 11.5px;
  min-width: 0;
}

.aq-match-strip.tone-ok {
  background: var(--aq-ok-soft);
  color: var(--aq-ok);
}

.aq-match-strip.tone-warn {
  background: var(--aq-warn-soft);
  color: var(--aq-warn);
}

.aq-match-strip.tone-muted {
  background: var(--aq-surface);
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
  margin-top: 5px;
  font-size: 11px;
  color: var(--aq-muted-fg);
  flex-wrap: wrap;
}

.aq-alert-err {
  margin-top: 8px;
  padding: 7px 9px;
  border-radius: 7px;
  background: var(--aq-err-soft);
  color: var(--aq-err);
  font-size: 11.5px;
  word-break: break-word;
}

.aq-notice {
  padding: 7px 10px;
  border-radius: 8px;
  font-size: 12px;
  font-weight: 500;
  border: 1px solid transparent;
}

.aq-notice.tone-ok {
  background: var(--aq-ok-soft);
  color: var(--aq-ok);
}

.aq-notice.tone-err {
  background: var(--aq-err-soft);
  color: var(--aq-err);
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
  height: 32px;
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
  width: 64px;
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

/* 筛选条（时间窗 + 配额池：常规右侧栏单行并排，窄屏优雅折行） */
.aq-filters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 8px;
}

.aq-seg {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 8px;
  background: var(--aq-surface);
  border: 1px solid var(--aq-border);
  max-width: 100%;
  min-width: 0;
}

.aq-seg-btn {
  height: 24px;
  padding: 0 9px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--aq-muted-fg);
  font-size: 11.5px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  transition: background 0.14s ease, color 0.14s ease, box-shadow 0.14s ease;
}

@media (max-width: 479px) {
  .aq-seg {
    display: grid;
    width: 100%;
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

.aq-seg-btn:hover {
  color: var(--aq-fg);
}

.aq-seg-btn.is-active {
  background: var(--aq-card);
  color: var(--aq-fg);
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.08);
}

/* 总池子概览卡 */
.aq-overview-top {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
}

.aq-overview-title {
  font-size: 11.5px;
  color: var(--aq-muted-fg);
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-cost-row {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
  margin-top: 4px;
}

.aq-cost-big {
  font-size: 20px;
  font-weight: 700;
  font-family: var(--aq-mono);
  letter-spacing: -0.02em;
}

.aq-cost-cap {
  font-size: 12px;
  color: var(--aq-muted-fg);
  font-family: var(--aq-mono);
  margin-left: 5px;
}

.aq-pct-badge {
  font-size: 12px;
  font-weight: 700;
  font-family: var(--aq-mono);
  padding: 2px 7px;
  border-radius: 999px;
}

.aq-pct-badge.tone-ok {
  color: var(--aq-accent);
  background: var(--aq-accent-soft);
}

.aq-pct-badge.tone-warn {
  color: var(--aq-warn);
  background: var(--aq-warn-soft);
}

.aq-pct-badge.tone-over {
  color: var(--aq-err);
  background: var(--aq-err-soft);
}

/* 进度条 */
.aq-bar-track {
  width: 100%;
  height: 7px;
  border-radius: 999px;
  background: var(--aq-surface);
  overflow: hidden;
  margin-top: 7px;
}

.aq-bar-fill {
  height: 100%;
  border-radius: 999px;
  transition: width 0.22s ease;
}

.aq-bar-fill.tone-ok {
  background: var(--aq-accent);
}

.aq-bar-fill.tone-warn {
  background: var(--aq-warn);
}

.aq-bar-fill.tone-over {
  background: var(--aq-err);
}

.aq-kpi-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 6px;
  margin-top: 9px;
}

.aq-kpi-box {
  padding: 6px 7px;
  border-radius: 7px;
  background: var(--aq-surface);
  min-width: 0;
}

.aq-kpi-label {
  font-size: 10.5px;
  color: var(--aq-muted-fg);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.aq-kpi-val {
  font-size: 12.5px;
  font-weight: 700;
  font-family: var(--aq-mono);
  margin-top: 1px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.aq-pool-split {
  display: grid;
  grid-template-columns: 1fr;
  gap: 8px;
  margin-top: 7px;
  padding-top: 7px;
  border-top: 1px solid var(--aq-border);
}

@media (min-width: 480px) {
  .aq-pool-split {
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 10px;
  }
}

.aq-pool-mini-dual {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 4px;
  margin-top: 3px;
  font-family: var(--aq-mono);
  font-size: 10px;
  color: var(--aq-muted-fg);
  flex-wrap: wrap;
}

.aq-pool-mini {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.aq-pool-mini-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 4px;
  font-size: 11px;
}

.aq-pool-mini-name {
  color: var(--aq-muted-fg);
  font-weight: 600;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.aq-pool-mini-val {
  font-family: var(--aq-mono);
  font-weight: 700;
  font-size: 11px;
  white-space: nowrap;
}

.aq-pool-mini-sub {
  font-family: var(--aq-mono);
  font-size: 10.5px;
  color: var(--aq-muted-fg);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* 成员均摊卡片列表 */
.aq-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 0 2px;
}

.aq-section-title {
  font-size: 12px;
  font-weight: 700;
  color: var(--aq-muted-fg);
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
  border-radius: 9px;
  padding: 8px 9px;
  box-shadow: var(--aq-shadow);
  min-width: 0;
  display: flex;
  flex-direction: column;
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
  font-size: 12.5px;
  font-weight: 700;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.aq-tag {
  display: inline-flex;
  align-items: center;
  padding: 1px 5px;
  border-radius: 4px;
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
  color: var(--aq-warn);
}

.aq-hb {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 10.5px;
  font-weight: 600;
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-hb.tone-ok { color: var(--aq-ok); }
.aq-hb.tone-warn { color: var(--aq-warn); }
.aq-hb.tone-muted { color: var(--aq-muted-fg); }

.aq-hb-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
}

.aq-member-metrics {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 6px;
  margin-top: 5px;
  font-size: 11.5px;
  min-width: 0;
}

.aq-member-money {
  display: inline-flex;
  align-items: baseline;
  gap: 3px;
  min-width: 0;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.aq-member-cost {
  font-family: var(--aq-mono);
  font-weight: 700;
  font-size: 12.5px;
}

.aq-member-cap {
  font-family: var(--aq-mono);
  color: var(--aq-muted-fg);
  font-size: 10.5px;
}

.aq-member-pct {
  font-family: var(--aq-mono);
  font-weight: 700;
  font-size: 11.5px;
  white-space: nowrap;
  flex-shrink: 0;
}

.aq-bar-track-sm {
  height: 6px;
  margin-top: 5px;
}

.aq-member-pct.tone-ok { color: var(--aq-ok); }
.aq-member-pct.tone-warn { color: var(--aq-warn); }
.aq-member-pct.tone-over { color: var(--aq-err); }

.aq-member-sub {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin-top: 5px;
  font-size: 10.5px;
  color: var(--aq-muted-fg);
  line-height: 1.3;
}

.aq-member-sub-item {
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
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
  height: 34px;
  border: 1px solid var(--aq-border);
  border-radius: 9px;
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
