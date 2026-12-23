/**
 * 插件配置规范化、原子持久化（0600 权限）及双入口互通合并：
 * 1. 页面内填写 3 参数落盘到 config.json
 * 2. Magpie 插件 options（`magpie plugin options agy-quota '{...}'`）
 * 任意一处修改均立即生效且互不覆盖。
 */

import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { normalizeEmail } from './account.mjs';

export const DEFAULT_PORT = 3498;
export const DEFAULT_SCAN_INTERVAL_SEC = 10;
export const DEFAULT_SYNC_INTERVAL_SEC = 15;

/**
 * 规范化服务端地址：填裸域名自动补 https://，去除末尾斜杠。
 * @param {string} raw
 * @returns {string}
 */
export function normalizeServerUrl(raw) {
  let s = String(raw ?? '').trim();
  if (!s) return '';
  if (!/^https?:\/\//i.test(s)) {
    s = `https://${s}`;
  }
  s = s.replace(/\/+$/, '');
  try {
    const u = new URL(s);
    if (u.protocol !== 'http:' && u.protocol !== 'https:') {
      return '';
    }
    // 移除末尾多余斜杠（保留子路径，如 https://example.com/quota）
    const pathname = u.pathname.replace(/\/+$/, '');
    return `${u.protocol}//${u.host}${pathname}`;
  } catch {
    return '';
  }
}

/**
 * 规范化拼车码：去除所有空白并转大写。
 * @param {string} raw
 * @returns {string}
 */
export function normalizeCarpoolCode(raw) {
  return String(raw ?? '').replace(/\s+/g, '').toUpperCase();
}

/**
 * 脱敏展示拼车码，避免在页面或日志中明文泄露。
 * @param {string} code
 * @returns {string}
 */
export function maskCarpoolCode(code) {
  const norm = normalizeCarpoolCode(code);
  if (!norm) return '';
  if (norm.length <= 6) return `${norm.slice(0, 2)}••••`;
  return `${norm.slice(0, 4)}••••${norm.slice(-4)}`;
}

/**
 * 规范化同步间隔（秒）。
 */
export function normalizeSyncIntervalSec(raw) {
  const n = Number(raw);
  if (!Number.isFinite(n) || n < 5) return DEFAULT_SYNC_INTERVAL_SEC;
  return Math.min(3600, Math.floor(n));
}

/**
 * 规范化扫描间隔（秒）。
 */
export function normalizeScanIntervalSec(raw) {
  const n = Number(raw);
  if (!Number.isFinite(n) || n < 3) return DEFAULT_SCAN_INTERVAL_SEC;
  return Math.min(3600, Math.floor(n));
}

/**
 * 确定配置文件与状态文件存储路径。
 * - 若 Magpie 传入 input.directory（或显式 dataDir），落盘至 `<dir>/agy-quota/config.json` 与 `state.json`
 * - 否则回退至 `~/.agy-quota/magpie-plugin-config.json` 与 `~/.agy-quota/magpie-plugin-state.json`
 */
export function resolveStoragePaths(input = {}, options = {}) {
  const explicitDir = String(options.dataDir || process.env.AGY_QUOTA_MAGPIE_DATA_DIR || '').trim();
  if (explicitDir) {
    return {
      dataDir: explicitDir,
      configPath: path.join(explicitDir, 'config.json'),
      statePath: path.join(explicitDir, 'state.json'),
    };
  }
  const inputDir = String(input?.directory || '').trim();
  if (inputDir) {
    const dir = path.join(inputDir, 'agy-quota');
    return {
      dataDir: dir,
      configPath: path.join(dir, 'config.json'),
      statePath: path.join(dir, 'state.json'),
    };
  }
  const baseDir = path.join(os.homedir(), '.agy-quota');
  return {
    dataDir: baseDir,
    configPath: path.join(baseDir, 'magpie-plugin-config.json'),
    statePath: path.join(baseDir, 'magpie-plugin-state.json'),
  };
}

/**
 * 原子写入 JSON 文件并收紧权限至 0600。
 * @param {string} filePath
 * @param {any} data
 * @param {{ compact?: boolean }} [opts]
 */
export function writeJsonAtomic(filePath, data, opts = {}) {
  const dir = path.dirname(filePath);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const tmpPath = `${filePath}.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2, 8)}.tmp`;
  const payload = opts.compact ? JSON.stringify(data) : `${JSON.stringify(data, null, 2)}\n`;
  fs.writeFileSync(tmpPath, payload, { encoding: 'utf8', mode: 0o600 });
  try {
    fs.chmodSync(tmpPath, 0o600);
  } catch {
    // Windows 等不支持 POSIX chmod 的平台忽略
  }
  fs.renameSync(tmpPath, filePath);
}

/**
 * 异步原子写入 JSON 文件并收紧权限至 0600，避免阻塞事件循环。
 * @param {string} filePath
 * @param {any} data
 * @param {{ compact?: boolean }} [opts]
 */
export async function writeJsonAtomicAsync(filePath, data, opts = {}) {
  const dir = path.dirname(filePath);
  await fs.promises.mkdir(dir, { recursive: true, mode: 0o700 });
  const tmpPath = `${filePath}.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2, 8)}.tmp`;
  const payload = opts.compact ? JSON.stringify(data) : `${JSON.stringify(data, null, 2)}\n`;
  await fs.promises.writeFile(tmpPath, payload, { encoding: 'utf8', mode: 0o600 });
  try {
    await fs.promises.chmod(tmpPath, 0o600);
  } catch {
    // Windows 等不支持 POSIX chmod 的平台忽略
  }
  await fs.promises.rename(tmpPath, filePath);
}

/**
 * 读取 JSON 文件，不存在或损坏时返回 fallback。
 */
export function readJsonSafe(filePath, fallback) {
  try {
    const raw = fs.readFileSync(filePath, 'utf8');
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === 'object' ? parsed : fallback;
  } catch {
    return fallback;
  }
}

/**
 * 异步读取 JSON 文件，不存在或损坏时返回 fallback。
 */
export async function readJsonSafeAsync(filePath, fallback) {
  try {
    const raw = await fs.promises.readFile(filePath, 'utf8');
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === 'object' ? parsed : fallback;
  } catch {
    return fallback;
  }
}

export function createDefaultConfig() {
  return {
    serverUrl: '',
    carpoolCode: '',
    email: '',
    syncIntervalSec: DEFAULT_SYNC_INTERVAL_SEC,
    scanIntervalSec: DEFAULT_SCAN_INTERVAL_SEC,
    paused: false,
    syncOfficialQuota: false,
    extraDirs: [],
    lastAppliedOptions: null,
    updatedAt: '',
  };
}

/**
 * 从磁盘加载配置并与 Magpie 传入的 options 互通合并：
 * - 若某个字段在 options 中相对上次已应用的 options 发生了变化（或首次加载且本地为空），以 options 为准；
 * - 若 options 未变化，则保留用户在插件页面中最新保存的值。
 */
export function loadAndMergeConfig(configPath, rawOptions = {}) {
  const stored = readJsonSafe(configPath, null);
  const cfg = {
    ...createDefaultConfig(),
    ...(stored || {}),
  };

  cfg.serverUrl = normalizeServerUrl(cfg.serverUrl);
  cfg.carpoolCode = normalizeCarpoolCode(cfg.carpoolCode);
  cfg.email = normalizeEmail(cfg.email);
  cfg.syncIntervalSec = normalizeSyncIntervalSec(cfg.syncIntervalSec);
  cfg.scanIntervalSec = normalizeScanIntervalSec(cfg.scanIntervalSec);
  cfg.paused = Boolean(cfg.paused);
  cfg.syncOfficialQuota = Boolean(cfg.syncOfficialQuota);
  cfg.extraDirs = Array.isArray(cfg.extraDirs)
    ? [...new Set(cfg.extraDirs.map((d) => String(d ?? '').trim()).filter(Boolean))]
    : [];

  const optSnap = {
    serverUrl: rawOptions.serverUrl !== undefined ? normalizeServerUrl(rawOptions.serverUrl) : '',
    carpoolCode: rawOptions.carpoolCode !== undefined ? normalizeCarpoolCode(rawOptions.carpoolCode) : '',
    email: rawOptions.email !== undefined ? normalizeEmail(rawOptions.email) : '',
    syncIntervalSec:
      rawOptions.syncIntervalSec !== undefined ? normalizeSyncIntervalSec(rawOptions.syncIntervalSec) : DEFAULT_SYNC_INTERVAL_SEC,
    paused: rawOptions.paused !== undefined ? Boolean(rawOptions.paused) : false,
    syncOfficialQuota: rawOptions.syncOfficialQuota !== undefined ? Boolean(rawOptions.syncOfficialQuota) : false,
  };

  const prevOpt = stored?.lastAppliedOptions || null;
  let dirty = !stored;

  const maybeApplyOption = (key, allowEmptyOverride = false) => {
    const incoming = optSnap[key];
    const hasExplicitInRaw = rawOptions[key] !== undefined;
    if (!hasExplicitInRaw) return;

    if (!prevOpt) {
      // 首次引入 options：非空字符串或显式布尔/数值在本地尚未配置时生效
      if (allowEmptyOverride) {
        if (stored == null || cfg[key] !== incoming) {
          cfg[key] = incoming;
          dirty = true;
        }
      } else if (incoming && cfg[key] !== incoming) {
        cfg[key] = incoming;
        dirty = true;
      }
      return;
    }

    // 仅当 Magpie options 本身相对上次记录发生变化时才覆盖，避免重启时冲掉页面刚保存的配置
    if (prevOpt[key] !== incoming) {
      if (allowEmptyOverride || incoming !== '') {
        cfg[key] = incoming;
        dirty = true;
      } else if (incoming === '' && prevOpt[key] !== '') {
        // 用户在 options 中显式清空了之前由 options 设置的值
        if (cfg[key] === prevOpt[key]) {
          cfg[key] = '';
          dirty = true;
        }
      }
    }
  };

  maybeApplyOption('serverUrl', false);
  maybeApplyOption('carpoolCode', false);
  maybeApplyOption('email', false);
  if (rawOptions.syncIntervalSec !== undefined && (!prevOpt || prevOpt.syncIntervalSec !== optSnap.syncIntervalSec)) {
    if (!stored || prevOpt) {
      cfg.syncIntervalSec = optSnap.syncIntervalSec;
      dirty = true;
    }
  }
  if (rawOptions.paused !== undefined && (!prevOpt || prevOpt.paused !== optSnap.paused)) {
    if (!stored || prevOpt) {
      cfg.paused = optSnap.paused;
      dirty = true;
    }
  }
  if (rawOptions.syncOfficialQuota !== undefined && (!prevOpt || prevOpt.syncOfficialQuota !== optSnap.syncOfficialQuota)) {
    if (!stored || prevOpt) {
      cfg.syncOfficialQuota = optSnap.syncOfficialQuota;
      dirty = true;
    }
  }

  const snapChanged = JSON.stringify(prevOpt) !== JSON.stringify(optSnap);
  if (snapChanged) {
    cfg.lastAppliedOptions = optSnap;
    dirty = true;
  }

  if (dirty) {
    cfg.updatedAt = new Date().toISOString();
    writeJsonAtomic(configPath, cfg);
  }

  return cfg;
}

/**
 * 保存配置到 config.json。
 */
export function saveConfig(configPath, cfg) {
  const next = {
    ...cfg,
    serverUrl: normalizeServerUrl(cfg.serverUrl),
    carpoolCode: normalizeCarpoolCode(cfg.carpoolCode),
    email: normalizeEmail(cfg.email),
    syncIntervalSec: normalizeSyncIntervalSec(cfg.syncIntervalSec),
    scanIntervalSec: normalizeScanIntervalSec(cfg.scanIntervalSec),
    paused: Boolean(cfg.paused),
    syncOfficialQuota: Boolean(cfg.syncOfficialQuota),
    extraDirs: Array.isArray(cfg.extraDirs)
      ? [...new Set(cfg.extraDirs.map((d) => String(d ?? '').trim()).filter(Boolean))]
      : [],
    updatedAt: new Date().toISOString(),
  };
  writeJsonAtomic(configPath, next);
  return next;
}
