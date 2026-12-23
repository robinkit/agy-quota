/**
 * 纯只读解析本机 AGY / Orca 明文认证日志时间线与桌面端 app_storage.json。
 * 绝不触碰任何 token / refresh_token / keyring / 对话正文。
 * 与 agy-quota Go 版 internal/scanner/account.go 算法保持一致。
 */

import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { expandHome, yieldEventLoop } from './scanner.mjs';

const RE_FILENAME_DATE = /(20\d{2})(\d{2})(\d{2})/;
const RE_GLOG_PREFIX = /^[IWEF](\d{2})(\d{2})\s+(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?\s+/;
const RE_APPLY_AUTH = /applyAuthResult:\s*email=([^\s,;]+)/;
const RE_OAUTH_SUCCESS = /authenticated successfully as\s+([^\s,;)\]]+)/;

/**
 * 统一将邮箱转为小写并去除首尾空白。
 * @param {string} email
 */
export function normalizeEmail(email) {
  return String(email ?? '').trim().toLowerCase();
}

/**
 * 校验邮箱格式是否合法（与 Go 版 scanner.IsValidEmail 一致）。
 * @param {string} raw
 */
export function isValidEmail(raw) {
  const e = normalizeEmail(raw);
  if (e.length < 5 || e.length > 254) return false;
  const partsAt = e.split('@');
  if (partsAt.length !== 2) return false;
  const [local, domain] = partsAt;
  if (!local || domain.length < 3) return false;
  if (/[\s<>"'\\]/.test(e)) return false;
  if (local.startsWith('.') || local.endsWith('.')) return false;
  if (!domain.includes('.') || domain.startsWith('.') || domain.endsWith('.') || domain.startsWith('-') || domain.endsWith('-')) {
    return false;
  }
  const labels = domain.split('.');
  if (labels.length < 2 || labels[labels.length - 1].length < 2) return false;
  for (const label of labels) {
    if (!label) return false;
  }
  return true;
}

/**
 * 粗略判断是否像邮箱（用于日志提取）。
 * @param {string} s
 */
function looksLikeEmail(s) {
  if (!s || s.length < 5 || s.length > 254) return false;
  const at = s.indexOf('@');
  if (at <= 0 || at >= s.length - 3) return false;
  const domain = s.slice(at + 1);
  return domain.includes('.') && !/[\s<>"'\\]/.test(s);
}

/**
 * 将邮箱脱敏为如 al***@gmail.com 格式。
 * @param {string} email
 */
export function maskEmail(email) {
  const e = normalizeEmail(email);
  if (!e) return '';
  const idx = e.indexOf('@');
  if (idx <= 0) {
    return e.length <= 2 ? `${e}***` : `${e.slice(0, 2)}***`;
  }
  const local = e.slice(0, idx);
  const domain = e.slice(idx);
  if (local.length <= 1) return `${local}***${domain}`;
  if (local.length <= 3) return `${local.slice(0, 1)}***${domain}`;
  return `${local.slice(0, 2)}***${domain}`;
}

/**
 * 判断某条记录归属邮箱是否匹配绑定白名单。
 * - boundAccounts 为空时全部放行
 * - strict=true 时，空邮箱（未识别）跳过；strict=false 时仅跳过明确属于其他邮箱的记录
 * @param {string} accountEmail
 * @param {string[]} boundAccounts
 * @param {boolean} [strict=true]
 */
export function matchesBoundAccounts(accountEmail, boundAccounts, strict = true) {
  if (!Array.isArray(boundAccounts) || boundAccounts.length === 0) {
    return true;
  }
  const email = normalizeEmail(accountEmail);
  if (!email) {
    return !strict;
  }
  for (const b of boundAccounts) {
    if (email === normalizeEmail(b)) {
      return true;
    }
  }
  return false;
}

/**
 * 返回跨平台 Antigravity 桌面端 app_storage.json 默认路径。
 */
export function defaultAppStoragePath(opts = {}) {
  const platform = opts.platform ?? process.platform;
  const home = opts.homeDir ?? os.homedir();
  const env = opts.env ?? process.env;

  if (platform === 'win32') {
    const appData = env.APPDATA || (home ? path.join(home, 'AppData', 'Roaming') : '');
    return appData ? path.join(appData, 'Antigravity', 'app_storage.json') : '';
  }
  if (platform === 'darwin') {
    return home ? path.join(home, 'Library', 'Application Support', 'Antigravity', 'app_storage.json') : '';
  }
  const xdgConfig = env.XDG_CONFIG_HOME || (home ? path.join(home, '.config') : '');
  return xdgConfig ? path.join(xdgConfig, 'Antigravity', 'app_storage.json') : '';
}

/**
 * 只读解析 Antigravity 桌面端 app_storage.json 中的明文字段 agy.onboarding.lastLoginUsername。
 * @param {string} filePath
 * @returns {string}
 */
export function readDesktopAppStorageEmail(filePath) {
  if (!filePath) return '';
  let raw;
  try {
    raw = fs.readFileSync(filePath, 'utf8');
  } catch {
    return '';
  }
  let obj;
  try {
    obj = JSON.parse(raw);
  } catch {
    return '';
  }
  if (!obj || typeof obj !== 'object') return '';
  const val = obj['agy.onboarding.lastLoginUsername'];
  if (typeof val !== 'string') return '';
  const email = normalizeEmail(val);
  return looksLikeEmail(email) ? email : '';
}

/**
 * 异步只读解析 Antigravity 桌面端 app_storage.json 中的明文字段 agy.onboarding.lastLoginUsername。
 * @param {string} filePath
 * @returns {Promise<string>}
 */
export async function readDesktopAppStorageEmailAsync(filePath) {
  if (!filePath) return '';
  let raw;
  try {
    raw = await fs.promises.readFile(filePath, 'utf8');
  } catch {
    return '';
  }
  let obj;
  try {
    obj = JSON.parse(raw);
  } catch {
    return '';
  }
  if (!obj || typeof obj !== 'object') return '';
  const val = obj['agy.onboarding.lastLoginUsername'];
  if (typeof val !== 'string') return '';
  const email = normalizeEmail(val);
  return looksLikeEmail(email) ? email : '';
}

function isTargetAuthLogName(name) {
  const lower = String(name ?? '').toLowerCase();
  if (!lower.endsWith('.log')) return false;
  return (
    lower.startsWith('acp-server-') ||
    lower.startsWith('acp-login-') ||
    lower.startsWith('cli-') ||
    lower === 'cli.log'
  );
}

function inferYearFromFilenameOrModTime(baseName, modTimeMs, useUTC = false) {
  const m = RE_FILENAME_DATE.exec(baseName);
  if (m) {
    const y = Number.parseInt(m[1], 10);
    if (y >= 2020 && y <= 2100) return y;
  }
  const d = Number.isFinite(modTimeMs) && modTimeMs > 0 ? new Date(modTimeMs) : new Date();
  return useUTC ? d.getUTCFullYear() : d.getFullYear();
}

/**
 * 解析单行 glog 认证日志，提取 { atMs, email }。
 * @param {string} line
 * @param {number} baseYear
 * @param {number} modTimeMs
 * @param {{ useUTC?: boolean }} [opts]
 */
export function parseAuthLogLine(line, baseYear, modTimeMs, opts = {}) {
  let email = '';
  let m = RE_APPLY_AUTH.exec(line);
  if (m && m[1]) {
    email = normalizeEmail(m[1]);
  } else {
    m = RE_OAUTH_SUCCESS.exec(line);
    if (m && m[1]) {
      email = normalizeEmail(m[1]);
    }
  }
  if (!looksLikeEmail(email)) return null;

  const gm = RE_GLOG_PREFIX.exec(line);
  if (!gm) {
    if (Number.isFinite(modTimeMs) && modTimeMs > 0) {
      return { atMs: modTimeMs, email };
    }
    return null;
  }

  const month = Number.parseInt(gm[1], 10);
  const day = Number.parseInt(gm[2], 10);
  const hour = Number.parseInt(gm[3], 10);
  const minute = Number.parseInt(gm[4], 10);
  const second = Number.parseInt(gm[5], 10);
  let ms = 0;
  if (gm[6]) {
    ms = Number.parseInt(gm[6].slice(0, 3).padEnd(3, '0'), 10) || 0;
  }

  const buildMs = (yr) =>
    opts.useUTC
      ? Date.UTC(yr, month - 1, day, hour, minute, second, ms)
      : new Date(yr, month - 1, day, hour, minute, second, ms).getTime();

  let atMs = buildMs(baseYear);
  // 处理跨年日志（例如 12 月 31 日的日志在次年 1 月 1 日写完）
  if (Number.isFinite(modTimeMs) && modTimeMs > 0 && atMs - modTimeMs > 48 * 3600 * 1000) {
    atMs = buildMs(baseYear - 1);
  }
  return { atMs, email };
}

/**
 * 只读扫描单个 glog 日志文件，提取按时间排序去重的账号认证时间线。
 * @param {string} filePath
 * @param {number} [modTimeMs]
 * @param {{ useUTC?: boolean }} [opts]
 */
export function parseAuthLogFile(filePath, modTimeMs, opts = {}) {
  let content;
  try {
    content = fs.readFileSync(filePath, 'utf8');
  } catch {
    return [];
  }
  const baseYear = inferYearFromFilenameOrModTime(path.basename(filePath), modTimeMs, opts.useUTC);
  const windows = [];
  const lines = content.split(/\r?\n/);

  for (const line of lines) {
    // 快速关键词预过滤，跳过绝大部分无关日志行
    if (!line.includes('applyAuthResult:') && !line.includes('authenticated successfully as ')) {
      continue;
    }
    const win = parseAuthLogLine(line, baseYear, modTimeMs, opts);
    if (win) {
      windows.push(win);
    }
  }
  return sortAndCompactWindows(windows);
}

/**
 * 异步只读扫描单个 glog 日志文件，提取按时间排序去重的账号认证时间线。
 * @param {string} filePath
 * @param {number} [modTimeMs]
 * @param {{ useUTC?: boolean }} [opts]
 */
export async function parseAuthLogFileAsync(filePath, modTimeMs, opts = {}) {
  let content;
  try {
    content = await fs.promises.readFile(filePath, 'utf8');
  } catch {
    return [];
  }
  const baseYear = inferYearFromFilenameOrModTime(path.basename(filePath), modTimeMs, opts.useUTC);
  const windows = [];
  const lines = content.split(/\r?\n/);

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (!line.includes('applyAuthResult:') && !line.includes('authenticated successfully as ')) {
      continue;
    }
    const win = parseAuthLogLine(line, baseYear, modTimeMs, opts);
    if (win) {
      windows.push(win);
    }
  }
  return sortAndCompactWindows(windows);
}

export function sortAndCompactWindows(list) {
  if (!Array.isArray(list) || list.length === 0) return [];
  const sorted = [...list].sort((a, b) => {
    if (a.atMs !== b.atMs) return a.atMs - b.atMs;
    return a.email.localeCompare(b.email);
  });
  const out = [];
  for (const w of sorted) {
    if (out.length > 0) {
      const prev = out[out.length - 1];
      // 2 秒内同邮箱重复事件合并去重
      if (prev.email === w.email && w.atMs - prev.atMs <= 2000) {
        continue;
      }
    }
    out.push(w);
  }
  return out;
}

function findLatestWindowAtOrBefore(timeline, targetMs) {
  if (!Array.isArray(timeline) || timeline.length === 0) return null;
  let lo = 0;
  let hi = timeline.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (timeline[mid].atMs > targetMs) {
      hi = mid;
    } else {
      lo = mid + 1;
    }
  }
  return lo > 0 ? timeline[lo - 1] : null;
}

function inferAuthRootForTranscript(transcriptPath, rootTimelines) {
  const clean = path.normalize(transcriptPath);
  let cur = path.dirname(clean);
  for (let i = 0; i < 8; i++) {
    if (path.basename(cur).toLowerCase() === 'brain') {
      const parent = path.normalize(path.dirname(cur));
      if (rootTimelines.has(parent)) {
        return parent;
      }
      break;
    }
    const next = path.dirname(cur);
    if (next === cur) break;
    cur = next;
  }

  cur = path.dirname(clean);
  for (let i = 0; i < 8; i++) {
    const norm = path.normalize(cur);
    if (rootTimelines.has(norm)) {
      return norm;
    }
    const next = path.dirname(cur);
    if (next === cur) break;
    cur = next;
  }
  return '';
}

/**
 * 纯只读本地账号时间线解析器。
 */
export class AccountResolver {
  /**
   * @param {{ appStoragePath?: string, useUTC?: boolean }} [opts]
   */
  constructor(opts = {}) {
    this.appStoragePath = opts.appStoragePath !== undefined
      ? String(opts.appStoragePath).trim()
      : defaultAppStoragePath();
    this.useUTC = Boolean(opts.useUTC);

    /** @type {Map<string, { size: number, mtimeMs: number, windows: Array<{atMs: number, email: string}> }>} */
    this.fileCache = new Map();
    /** @type {Map<string, Array<{atMs: number, email: string}>>} */
    this.rootTimelines = new Map();
    this.cliTimeline = [];
    this.globalTimeline = [];
    this.desktopHistory = [];
    this.desktopEmail = '';
    this.desktopModTimeMs = -1;
    this.desktopFileSize = -1;
    this.currentAccountInfo = { email: '', masked: '', source: 'none' };
  }

  clearCache() {
    this.fileCache.clear();
    this.desktopModTimeMs = -1;
    this.desktopFileSize = -1;
  }

  refresh(defaultRoots = [], extraDirs = []) {
    this._refreshDesktopStorage();

    const rootTimelines = new Map();
    const cliList = [];
    const globalList = [];
    let latestLogWin = null;
    let latestLogSource = '';

    for (const root of defaultRoots) {
      if (root.kind === 'orca_sessions') {
        let entries;
        try {
          entries = fs.readdirSync(root.path, { withFileTypes: true });
        } catch {
          continue;
        }
        for (const e of entries) {
          if (!e.isDirectory()) continue;
          const sessDir = path.normalize(path.join(root.path, e.name));
          const wins = this._scanAuthLogsInRoot(sessDir);
          if (wins.length > 0) {
            rootTimelines.set(sessDir, wins);
            globalList.push(...wins);
            const last = wins[wins.length - 1];
            if (!latestLogWin || last.atMs > latestLogWin.atMs) {
              latestLogWin = last;
              latestLogSource = 'orca_log';
            }
          }
        }
      } else if (root.kind === 'agy_cli') {
        let cliRoot = root.path;
        if (path.basename(cliRoot).toLowerCase() === 'brain') {
          cliRoot = path.dirname(cliRoot);
        }
        cliRoot = path.normalize(cliRoot);
        const wins = this._scanAuthLogsInRoot(cliRoot);
        if (wins.length > 0) {
          rootTimelines.set(cliRoot, wins);
          cliList.push(...wins);
          globalList.push(...wins);
          const last = wins[wins.length - 1];
          if (!latestLogWin || last.atMs > latestLogWin.atMs) {
            latestLogWin = last;
            latestLogSource = 'cli_log';
          }
        }
      }
    }

    for (const rawDir of extraDirs || []) {
      const expanded = expandHome(rawDir);
      if (!expanded) continue;
      const cleanDir = path.normalize(expanded);
      const wins = this._scanAuthLogsInRoot(cleanDir);
      if (wins.length > 0) {
        rootTimelines.set(cleanDir, wins);
        globalList.push(...wins);
        const last = wins[wins.length - 1];
        if (!latestLogWin || last.atMs > latestLogWin.atMs) {
          latestLogWin = last;
          latestLogSource = 'extra_log';
        }
      }
      let entries;
      try {
        entries = fs.readdirSync(cleanDir, { withFileTypes: true });
      } catch {
        continue;
      }
      for (const e of entries) {
        if (!e.isDirectory()) continue;
        const sub = path.normalize(path.join(cleanDir, e.name));
        const subWins = this._scanAuthLogsInRoot(sub);
        if (subWins.length > 0) {
          rootTimelines.set(sub, subWins);
          globalList.push(...subWins);
          const last = subWins[subWins.length - 1];
          if (!latestLogWin || last.atMs > latestLogWin.atMs) {
            latestLogWin = last;
            latestLogSource = 'extra_log';
          }
        }
      }
    }

    this.rootTimelines = rootTimelines;
    this.cliTimeline = sortAndCompactWindows(cliList);
    this.globalTimeline = sortAndCompactWindows(globalList);
    this.currentAccountInfo = this._computeCurrentAccount(latestLogWin, latestLogSource);
  }

  /**
   * 异步非阻塞刷新本机 AGY / Orca 明文认证时间线，按批次让出事件循环。
   */
  async refreshAsync(defaultRoots = [], extraDirs = []) {
    await this._refreshDesktopStorageAsync();

    const rootTimelines = new Map();
    const cliList = [];
    const globalList = [];
    let latestLogWin = null;
    let latestLogSource = '';

    for (const root of defaultRoots) {
      if (root.kind === 'orca_sessions') {
        let entries;
        try {
          entries = await fs.promises.readdir(root.path, { withFileTypes: true });
        } catch {
          continue;
        }
        for (const e of entries) {
          if (!e.isDirectory()) continue;
          const sessDir = path.normalize(path.join(root.path, e.name));
          const wins = await this._scanAuthLogsInRootAsync(sessDir);
          if (wins.length > 0) {
            rootTimelines.set(sessDir, wins);
            globalList.push(...wins);
            const last = wins[wins.length - 1];
            if (!latestLogWin || last.atMs > latestLogWin.atMs) {
              latestLogWin = last;
              latestLogSource = 'orca_log';
            }
          }
          await yieldEventLoop();
        }
      } else if (root.kind === 'agy_cli') {
        let cliRoot = root.path;
        if (path.basename(cliRoot).toLowerCase() === 'brain') {
          cliRoot = path.dirname(cliRoot);
        }
        cliRoot = path.normalize(cliRoot);
        const wins = await this._scanAuthLogsInRootAsync(cliRoot);
        if (wins.length > 0) {
          rootTimelines.set(cliRoot, wins);
          cliList.push(...wins);
          globalList.push(...wins);
          const last = wins[wins.length - 1];
          if (!latestLogWin || last.atMs > latestLogWin.atMs) {
            latestLogWin = last;
            latestLogSource = 'cli_log';
          }
        }
      }
    }

    for (const rawDir of extraDirs || []) {
      const expanded = expandHome(rawDir);
      if (!expanded) continue;
      const cleanDir = path.normalize(expanded);
      const wins = await this._scanAuthLogsInRootAsync(cleanDir);
      if (wins.length > 0) {
        rootTimelines.set(cleanDir, wins);
        globalList.push(...wins);
        const last = wins[wins.length - 1];
        if (!latestLogWin || last.atMs > latestLogWin.atMs) {
          latestLogWin = last;
          latestLogSource = 'extra_log';
        }
      }
      let entries;
      try {
        entries = await fs.promises.readdir(cleanDir, { withFileTypes: true });
      } catch {
        continue;
      }
      for (const e of entries) {
        if (!e.isDirectory()) continue;
        const sub = path.normalize(path.join(cleanDir, e.name));
        const subWins = await this._scanAuthLogsInRootAsync(sub);
        if (subWins.length > 0) {
          rootTimelines.set(sub, subWins);
          globalList.push(...subWins);
          const last = subWins[subWins.length - 1];
          if (!latestLogWin || last.atMs > latestLogWin.atMs) {
            latestLogWin = last;
            latestLogSource = 'extra_log';
          }
        }
        await yieldEventLoop();
      }
    }

    this.rootTimelines = rootTimelines;
    this.cliTimeline = sortAndCompactWindows(cliList);
    this.globalTimeline = sortAndCompactWindows(globalList);
    this.currentAccountInfo = this._computeCurrentAccount(latestLogWin, latestLogSource);
  }

  currentAccount() {
    return { ...this.currentAccountInfo };
  }

  /**
   * 返回从 AGY CLI 日志时间线识别到的最新活跃 CLI 登录邮箱（防串号保护）。
   * @returns {string}
   */
  cliAccountEmail() {
    if (!this.cliTimeline || this.cliTimeline.length === 0) return '';
    return this.cliTimeline[this.cliTimeline.length - 1].email || '';
  }

  /**
   * 推断某条记录的归属 Google 邮箱。
   * @param {string} sourceKind
   * @param {string} transcriptPath
   * @param {string|number|Date} recordTime
   * @returns {string}
   */
  resolveAccount(sourceKind, transcriptPath, recordTime) {
    let targetMs;
    if (recordTime instanceof Date) {
      targetMs = recordTime.getTime();
    } else if (typeof recordTime === 'number') {
      targetMs = recordTime;
    } else {
      targetMs = Date.parse(String(recordTime ?? ''));
    }
    if (!Number.isFinite(targetMs)) {
      targetMs = Date.now();
    }

    // 1. 所属根目录独立时间线（每个 Orca 会话目录独立、CLI 独立）
    const rootDir = inferAuthRootForTranscript(transcriptPath, this.rootTimelines);
    if (rootDir) {
      const tl = this.rootTimelines.get(rootDir);
      const win = findLatestWindowAtOrBefore(tl, targetMs);
      if (win?.email) return win.email;
    }

    // 2. 桌面端目录：优先按时间线匹配，否则回退 app_storage.json
    if (sourceKind === 'agy_desktop') {
      let best = findLatestWindowAtOrBefore(this.globalTimeline, targetMs);
      const dWin = findLatestWindowAtOrBefore(this.desktopHistory, targetMs);
      if (dWin && (!best || dWin.atMs >= best.atMs)) {
        best = dWin;
      }
      if (best?.email) return best.email;
      return this.desktopEmail;
    }

    // 3. 回退全局认证时间线
    const globalWin = findLatestWindowAtOrBefore(this.globalTimeline, targetMs);
    if (globalWin?.email) return globalWin.email;

    // 4. 最近 30 分钟内的实时记录回退桌面端当前登录邮箱
    const ageMs = Date.now() - targetMs;
    if (this.desktopEmail && ageMs <= 30 * 60 * 1000 && ageMs >= -5 * 60 * 1000) {
      return this.desktopEmail;
    }

    return '';
  }

  _refreshDesktopStorage() {
    if (!this.appStoragePath) return;
    let st;
    try {
      st = fs.statSync(this.appStoragePath);
    } catch {
      return;
    }
    if (st.mtimeMs === this.desktopModTimeMs && st.size === this.desktopFileSize) {
      return;
    }
    const email = readDesktopAppStorageEmail(this.appStoragePath);
    this.desktopModTimeMs = st.mtimeMs;
    this.desktopFileSize = st.size;
    if (email) {
      const changed = this.desktopEmail !== email;
      this.desktopEmail = email;
      if (changed) {
        this.desktopHistory = sortAndCompactWindows([
          ...this.desktopHistory,
          { atMs: st.mtimeMs, email },
        ]);
      }
    }
  }

  _scanAuthLogsInRoot(rootDir) {
    const all = [];

    const cliLog = path.join(rootDir, 'cli.log');
    all.push(...this._parseLogFileCached(cliLog));

    const logDir = path.join(rootDir, 'log');
    let entries;
    try {
      entries = fs.readdirSync(logDir, { withFileTypes: true });
    } catch {
      return sortAndCompactWindows(all);
    }
    for (const e of entries) {
      if (e.isDirectory()) continue;
      if (!isTargetAuthLogName(e.name)) continue;
      all.push(...this._parseLogFileCached(path.join(logDir, e.name)));
    }
    return sortAndCompactWindows(all);
  }

  _parseLogFileCached(filePath) {
    let st;
    try {
      st = fs.statSync(filePath);
    } catch {
      return [];
    }
    if (st.isDirectory() || st.size === 0) return [];
    const cached = this.fileCache.get(filePath);
    if (cached && cached.size === st.size && cached.mtimeMs === st.mtimeMs) {
      return cached.windows;
    }
    const windows = parseAuthLogFile(filePath, st.mtimeMs, { useUTC: this.useUTC });
    this.fileCache.set(filePath, {
      size: st.size,
      mtimeMs: st.mtimeMs,
      windows,
    });
    return windows;
  }

  async _refreshDesktopStorageAsync() {
    if (!this.appStoragePath) return;
    let st;
    try {
      st = await fs.promises.stat(this.appStoragePath);
    } catch {
      return;
    }
    if (st.mtimeMs === this.desktopModTimeMs && st.size === this.desktopFileSize) {
      return;
    }
    const email = await readDesktopAppStorageEmailAsync(this.appStoragePath);
    this.desktopModTimeMs = st.mtimeMs;
    this.desktopFileSize = st.size;
    if (email) {
      const changed = this.desktopEmail !== email;
      this.desktopEmail = email;
      if (changed) {
        this.desktopHistory = sortAndCompactWindows([
          ...this.desktopHistory,
          { atMs: st.mtimeMs, email },
        ]);
      }
    }
  }

  async _scanAuthLogsInRootAsync(rootDir) {
    const all = [];

    const cliLog = path.join(rootDir, 'cli.log');
    all.push(...(await this._parseLogFileCachedAsync(cliLog)));

    const logDir = path.join(rootDir, 'log');
    let entries;
    try {
      entries = await fs.promises.readdir(logDir, { withFileTypes: true });
    } catch {
      return sortAndCompactWindows(all);
    }
    let processed = 0;
    for (const e of entries) {
      if (e.isDirectory()) continue;
      if (!isTargetAuthLogName(e.name)) continue;
      all.push(...(await this._parseLogFileCachedAsync(path.join(logDir, e.name))));
      processed += 1;
      if (processed % 8 === 0) {
        await yieldEventLoop();
      }
    }
    return sortAndCompactWindows(all);
  }

  async _parseLogFileCachedAsync(filePath) {
    let st;
    try {
      st = await fs.promises.stat(filePath);
    } catch {
      return [];
    }
    if (st.isDirectory() || st.size === 0) return [];
    const cached = this.fileCache.get(filePath);
    if (cached && cached.size === st.size && cached.mtimeMs === st.mtimeMs) {
      return cached.windows;
    }
    const windows = await parseAuthLogFileAsync(filePath, st.mtimeMs, { useUTC: this.useUTC });
    this.fileCache.set(filePath, {
      size: st.size,
      mtimeMs: st.mtimeMs,
      windows,
    });
    return windows;
  }

  _computeCurrentAccount(latestLogWin, latestLogSource) {
    const hasDesktop = Boolean(this.desktopEmail);
    const hasLog = Boolean(latestLogWin?.email);

    if (hasDesktop && hasLog) {
      if (this.desktopModTimeMs >= latestLogWin.atMs || this.desktopEmail === latestLogWin.email) {
        return {
          email: this.desktopEmail,
          masked: maskEmail(this.desktopEmail),
          source: 'desktop_app_storage',
        };
      }
      return {
        email: latestLogWin.email,
        masked: maskEmail(latestLogWin.email),
        source: latestLogSource,
      };
    }
    if (hasDesktop) {
      return {
        email: this.desktopEmail,
        masked: maskEmail(this.desktopEmail),
        source: 'desktop_app_storage',
      };
    }
    if (hasLog) {
      return {
        email: latestLogWin.email,
        masked: maskEmail(latestLogWin.email),
        source: latestLogSource,
      };
    }
    return { email: '', masked: '', source: 'none' };
  }
}
