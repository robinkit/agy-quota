/**
 * 后台只读采集与静默同步引擎。
 * 负责：
 * - 定时增量扫描本机 3 个 AGY 目录（桌面端 / CLI / Orca）
 * - 纯只读账号归属识别与按个人 Google 邮箱严格过滤
 * - 3 参数就绪或变更时自动调用 POST /api/carpool/join 静默换取并缓存 device_token
 * - 断网缓存补传、多台电脑自动合并、代理拉取远端全队看板
 */

import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  AccountResolver,
  isValidEmail,
  maskEmail,
  matchesBoundAccounts,
  normalizeEmail,
} from './account.mjs';
import {
  loadAndMergeConfig,
  maskCarpoolCode,
  normalizeCarpoolCode,
  normalizeScanIntervalSec,
  normalizeServerUrl,
  normalizeSyncIntervalSec,
  readJsonSafe,
  saveConfig,
  writeJsonAtomic,
  writeJsonAtomicAsync,
} from './config.mjs';
import {
  calcCostUSD,
  POOL_ALL,
  POOL_CLAUDE_GPT,
  POOL_GEMINI,
  resolvePrice,
} from './pricing.mjs';
import {
  defaultSourceRoots,
  discoverTranscriptsAsync,
  scanFileIncrementalAsync,
  yieldEventLoop,
} from './scanner.mjs';
import {
  collectOfficialQuotas,
  defaultOfficialQuotaRunner,
  resolveAgyBinaryPath,
} from './official-quota.mjs';

const PKG_VERSION = (() => {
  try {
    const pkgPath = fileURLToPath(new URL('../../../package.json', import.meta.url));
    const pkg = JSON.parse(fs.readFileSync(pkgPath, 'utf8'));
    return String(pkg.version || '0.5.6');
  } catch {
    return '0.5.6';
  }
})();

const MAX_USAGE_BATCH = 200;
const MAX_RATE_LIMIT_BATCH = 50;
const MAX_SYNCED_HISTORY = 12000;
const SYNCED_RETENTION_MS = 35 * 24 * 3600 * 1000;
const HTTP_TIMEOUT_MS = 15000;
const DEFAULT_OFFICIAL_QUOTA_INTERVAL_MS = 30 * 60 * 1000;

function computeBindKey(serverUrl, carpoolCode, email) {
  if (!serverUrl || !carpoolCode || !email) return '';
  return crypto
    .createHash('sha256')
    .update(`${serverUrl}|${carpoolCode}|${email}`, 'utf8')
    .digest('hex')
    .slice(0, 24);
}

function maskToken(token) {
  const t = String(token ?? '').trim();
  if (!t) return '';
  if (t.length <= 12) return `${t}...`;
  return `${t.slice(0, 12)}...`;
}

function createEmptyState() {
  return {
    version: 1,
    auth: {
      deviceToken: '',
      tokenPrefix: '',
      carpoolName: '',
      memberName: '',
      memberEmail: '',
      memberRole: '',
      bindKey: '',
      strictAccountMatch: true,
      remoteConfigSyncedAt: '',
    },
    fileOffsets: {},
    usage: {},
    rateLimits: {},
  };
}

function round2(v) {
  return Math.round(v * 100) / 100;
}

function round4(v) {
  return Math.round(v * 10000) / 10000;
}

/**
 * 将官方配额桶快照格式化为简洁易读的中文提示（如「已同步官方余量：Gemini 剩 88% · Claude/GPT 剩 100%」）。
 * @param {Array<{ bucket_id?: string, remaining_fraction?: number }>} records
 * @returns {string}
 */
export function formatOfficialQuotaSummary(records) {
  if (!Array.isArray(records) || records.length === 0) {
    return '已同步官方余量';
  }
  const byId = new Map();
  for (const r of records) {
    if (!r || typeof r.bucket_id !== 'string') continue;
    const rf = Number(r.remaining_fraction);
    if (!Number.isFinite(rf)) continue;
    byId.set(r.bucket_id, Math.max(0, Math.min(100, Math.round(rf * 100))));
  }
  const parts = [];
  const geminiPct = byId.has('gemini-weekly') ? byId.get('gemini-weekly') : byId.get('gemini-5h');
  if (geminiPct !== undefined) {
    parts.push(`Gemini 剩 ${geminiPct}%`);
  }
  const claudePct = byId.has('3p-weekly') ? byId.get('3p-weekly') : byId.get('3p-5h');
  if (claudePct !== undefined) {
    parts.push(`Claude/GPT 剩 ${claudePct}%`);
  }
  return parts.length > 0 ? `已同步官方余量：${parts.join(' · ')}` : `已同步 ${records.length} 项官方余量`;
}

export class Collector {
  /**
   * @param {{
   *   configPath: string,
   *   statePath: string,
   *   options?: Record<string, any>,
   *   defaultRoots?: Array<{kind: string, label: string, path: string}>,
   *   appStoragePath?: string,
   *   useUTCLogs?: boolean,
   *   fetchImpl?: typeof fetch,
   *   nowFn?: () => number,
   * }} opts
   */
  constructor(opts) {
    this.configPath = opts.configPath;
    this.statePath = opts.statePath;
    this.defaultRoots = opts.defaultRoots ?? defaultSourceRoots();
    this.fetchImpl = opts.fetchImpl ?? globalThis.fetch.bind(globalThis);
    this.nowFn = opts.nowFn ?? (() => Date.now());
    this.officialQuotaRunner = opts.officialQuotaRunner ?? defaultOfficialQuotaRunner;
    this.officialQuotaIntervalMs =
      Number.isFinite(opts.officialQuotaIntervalMs) && opts.officialQuotaIntervalMs > 0
        ? opts.officialQuotaIntervalMs
        : DEFAULT_OFFICIAL_QUOTA_INTERVAL_MS;
    this._lastOfficialQuotaAttemptMs = 0;
    this._officialHasNewUsage = false;

    this.accountResolver = new AccountResolver({
      appStoragePath: opts.appStoragePath,
      useUTC: Boolean(opts.useUTCLogs),
    });

    this.config = loadAndMergeConfig(this.configPath, opts.options || {});
    this.state = this._loadState();

    // 若本次启动时 config 与上次 state.auth.bindKey 不同，说明 options 发生了变更，需重新评估队列与上车
    const currentKey = this._currentBindKey();
    if (this.state.auth.bindKey && currentKey && this.state.auth.bindKey !== currentKey) {
      this._resetAuthForRebind();
      this._reevaluateAccountFilterLocked();
      this._saveState();
    } else if (this.config.email && this.state.auth.memberEmail && this.config.email !== this.state.auth.memberEmail) {
      this._reevaluateAccountFilterLocked();
      this._saveState();
    }

    this.sourceStatuses = [];
    this.lastScanAt = '';
    this.lastSyncAt = '';
    this.lastSyncError = '';
    this.remoteConnected = false;
    this._lastResolverRefreshMs = 0;
    this._resolverRefreshPromise = null;

    this._scanTimer = null;
    this._syncTimer = null;
    this._stopped = false;
    this._opChain = Promise.resolve();
  }

  _enqueue(fn) {
    const next = this._opChain.then(fn, fn);
    this._opChain = next.catch(() => {});
    return next;
  }

  _loadState() {
    const raw = readJsonSafe(this.statePath, null);
    const base = createEmptyState();
    if (!raw || typeof raw !== 'object') return base;
    return {
      version: 1,
      auth: {
        ...base.auth,
        ...(raw.auth && typeof raw.auth === 'object' ? raw.auth : {}),
      },
      fileOffsets: raw.fileOffsets && typeof raw.fileOffsets === 'object' ? raw.fileOffsets : {},
      usage: raw.usage && typeof raw.usage === 'object' ? raw.usage : {},
      rateLimits: raw.rateLimits && typeof raw.rateLimits === 'object' ? raw.rateLimits : {},
    };
  }

  _saveState() {
    this._compactSyncedRecords();
    writeJsonAtomic(this.statePath, this.state, { compact: true });
  }

  async _saveStateAsync() {
    this._compactSyncedRecords();
    await writeJsonAtomicAsync(this.statePath, this.state, { compact: true });
  }

  _compactSyncedRecords() {
    const cutoffMs = this.nowFn() - SYNCED_RETENTION_MS;
    const syncedKeys = [];
    for (const [k, rec] of Object.entries(this.state.usage)) {
      if (!rec.synced) continue;
      const t = Date.parse(rec.created_at);
      if (Number.isFinite(t) && t < cutoffMs) {
        delete this.state.usage[k];
      } else {
        syncedKeys.push([k, Number.isFinite(t) ? t : 0]);
      }
    }
    if (syncedKeys.length > MAX_SYNCED_HISTORY) {
      syncedKeys.sort((a, b) => a[1] - b[1]);
      const dropCount = syncedKeys.length - MAX_SYNCED_HISTORY;
      for (let i = 0; i < dropCount; i++) {
        delete this.state.usage[syncedKeys[i][0]];
      }
    }
    for (const [k, rec] of Object.entries(this.state.rateLimits)) {
      if (!rec.synced) continue;
      const t = Date.parse(rec.created_at);
      if (Number.isFinite(t) && t < cutoffMs) {
        delete this.state.rateLimits[k];
      }
    }
  }

  _currentBindKey() {
    return computeBindKey(this.config.serverUrl, this.config.carpoolCode, this.config.email);
  }

  _effectiveBoundAccounts() {
    const target = normalizeEmail(this.config.email || this.state.auth.memberEmail);
    return target ? [target] : [];
  }

  _effectiveStrictMatch() {
    return this.state.auth.strictAccountMatch !== false;
  }

  _resetAuthForRebind() {
    this.state.auth.deviceToken = '';
    this.state.auth.tokenPrefix = '';
    this.state.auth.bindKey = '';
    this.state.auth.remoteConfigSyncedAt = '';
    this.remoteConnected = false;
  }

  /**
   * 启动后台定时扫描与静默同步循环。
   */
  startBackground() {
    this._stopped = false;
    this._restartTimers();

    // 启动后让出当前 tick，确保 HTTP 服务已就绪再执行首轮异步初始化（上车 -> 分片扫描 -> 同步）
    const kickoff = () => {
      if (this._stopped) return;
      this._enqueue(async () => {
        if (this._stopped) return;
        try {
          await this._ensureJoinedLocked();
        } catch (err) {
          this.lastSyncError = err?.message || String(err);
        }
        if (this._stopped) return;
        await this._scanLocked(false);
        if (this._stopped) return;
        try {
          await this._syncLocked();
        } catch (err) {
          this.lastSyncError = err?.message || String(err);
        }
      });
    };
    if (typeof setImmediate === 'function') {
      setImmediate(kickoff);
    } else {
      setTimeout(kickoff, 0);
    }
  }

  _restartTimers() {
    this.stopBackground();
    this._stopped = false;

    const scanMs = normalizeScanIntervalSec(this.config.scanIntervalSec) * 1000;
    const syncMs = normalizeSyncIntervalSec(this.config.syncIntervalSec) * 1000;

    this._scanTimer = setInterval(() => {
      if (this._stopped) return;
      this.scanOnce().catch(() => {});
    }, scanMs);
    this._scanTimer.unref?.();

    this._syncTimer = setInterval(() => {
      if (this._stopped) return;
      this.syncOnce().catch(() => {});
    }, syncMs);
    this._syncTimer.unref?.();
  }

  stopBackground() {
    this._stopped = true;
    if (this._scanTimer) {
      clearInterval(this._scanTimer);
      this._scanTimer = null;
    }
    if (this._syncTimer) {
      clearInterval(this._syncTimer);
      this._syncTimer = null;
    }
  }

  /**
   * 外部配置更新入口（来自页面表单提交或测试调用）。
   * 任意 3 参数变更时自动换取新 device_token、重评本地过滤队列并立即扫描同步。
   */
  async updateConfig(patch = {}) {
    return this._enqueue(async () => {
      const prevEmail = this.config.email;
      const prevBindKey = this._currentBindKey();

      const nextServerUrl =
        patch.serverUrl !== undefined ? normalizeServerUrl(patch.serverUrl) : this.config.serverUrl;
      const rawCode =
        patch.carpoolCode !== undefined ? normalizeCarpoolCode(patch.carpoolCode) : '';
      // 若用户仅修改邮箱/域名且拼车码框留空，自动沿用同服务端已保存的拼车码
      const nextCarpoolCode =
        patch.carpoolCode !== undefined
          ? rawCode || (nextServerUrl === this.config.serverUrl ? this.config.carpoolCode : '')
          : this.config.carpoolCode;
      const nextEmail =
        patch.email !== undefined ? normalizeEmail(patch.email) : this.config.email;
      const nextSyncSec =
        patch.syncIntervalSec !== undefined
          ? normalizeSyncIntervalSec(patch.syncIntervalSec)
          : this.config.syncIntervalSec;
      const nextPaused =
        patch.paused !== undefined ? Boolean(patch.paused) : this.config.paused;
      const nextSyncOfficialQuota =
        patch.syncOfficialQuota !== undefined
          ? Boolean(patch.syncOfficialQuota)
          : Boolean(this.config.syncOfficialQuota);

      if (patch.serverUrl !== undefined && String(patch.serverUrl).trim() !== '' && !nextServerUrl) {
        throw createHttpError(400, '拼车服务端地址格式无效，请输入有效域名或 URL');
      }
      if (patch.email !== undefined && String(patch.email).trim() !== '' && !isValidEmail(nextEmail)) {
        throw createHttpError(400, '请填写有效的 Google 邮箱（例如 alice@gmail.com）');
      }

      const syncIntervalChanged = nextSyncSec !== this.config.syncIntervalSec;
      const officialEnabledNow = !this.config.syncOfficialQuota && nextSyncOfficialQuota;

      this.config = saveConfig(this.configPath, {
        ...this.config,
        serverUrl: nextServerUrl,
        carpoolCode: nextCarpoolCode,
        email: nextEmail,
        syncIntervalSec: nextSyncSec,
        paused: nextPaused,
        syncOfficialQuota: nextSyncOfficialQuota,
      });

      if (officialEnabledNow) {
        this._lastOfficialQuotaAttemptMs = 0;
      }

      const newBindKey = this._currentBindKey();
      const emailChanged = nextEmail !== prevEmail;
      const bindChanged = newBindKey !== prevBindKey;

      if (bindChanged) {
        this._resetAuthForRebind();
      }
      if (emailChanged) {
        this._reevaluateAccountFilterLocked();
      }
      await this._saveStateAsync();

      if (syncIntervalChanged && !this._stopped) {
        this._restartTimers();
      }

      let joinResult = null;
      let syncError = '';

      if (this.config.serverUrl && this.config.carpoolCode && this.config.email) {
        joinResult = await this._ensureJoinedLocked();
        await this._scanLocked(false);
        try {
          await this._syncLocked();
        } catch (err) {
          syncError = err?.message || String(err);
        }
      } else {
        await this._scanLocked(false);
      }

      return {
        ok: true,
        joined: Boolean(joinResult || this.state.auth.deviceToken),
        join: joinResult,
        syncError,
        status: this._buildStatusSnapshot(),
      };
    });
  }

  async togglePause(paused) {
    return this._enqueue(async () => {
      this.config = saveConfig(this.configPath, {
        ...this.config,
        paused: Boolean(paused),
      });
      if (this.config.serverUrl && this.state.auth.deviceToken) {
        try {
          await this._syncLocked();
        } catch (err) {
          this.lastSyncError = err?.message || String(err);
        }
      }
      return {
        ok: true,
        paused: this.config.paused,
        status: this._buildStatusSnapshot(),
      };
    });
  }

  async disconnect() {
    return this._enqueue(async () => {
      this.config = saveConfig(this.configPath, {
        ...this.config,
        carpoolCode: '',
      });
      this.state.auth = createEmptyState().auth;
      this.remoteConnected = false;
      this.lastSyncError = '';
      this._reevaluateAccountFilterLocked();
      await this._saveStateAsync();
      return { ok: true, status: this._buildStatusSnapshot() };
    });
  }

  async scanOnce() {
    return this._enqueue(async () => this._scanLocked(false));
  }

  async rescanAll() {
    return this._enqueue(async () => {
      this.accountResolver.clearCache();
      this.state.fileOffsets = {};
      const scanSummary = await this._scanLocked(true);
      this._reevaluateAccountFilterLocked();
      await this._saveStateAsync();
      let syncError = '';
      try {
        await this._syncLocked();
      } catch (err) {
        syncError = err?.message || String(err);
      }
      return {
        ok: !syncError,
        scanSummary,
        syncError,
        status: this._buildStatusSnapshot(),
      };
    });
  }

  async syncOnce() {
    return this._enqueue(async () => {
      const scanSummary = await this._scanLocked(false);
      let syncError = '';
      try {
        await this._syncLocked();
      } catch (err) {
        syncError = err?.message || String(err);
      }
      return {
        ok: !syncError,
        scanSummary,
        syncError,
        status: this._buildStatusSnapshot(),
      };
    });
  }

  /**
   * 手动触发单次只读 `agy usage --json` 官方余量查询并立即上报至服务端（不受 30 分钟节流限制，仍严格执行防串号邮箱校验）。
   */
  async syncOfficialQuotaOnce() {
    return this._enqueue(async () => {
      const { serverUrl, carpoolCode, email } = this.config;
      if (!serverUrl || !isValidEmail(email)) {
        throw createHttpError(400, '尚未完成拼车连接配置，请先前往「连接配置」保存服务端域名与邮箱');
      }
      if (!this.state.auth.deviceToken) {
        if (carpoolCode) {
          await this._ensureJoinedLocked();
        }
        if (!this.state.auth.deviceToken) {
          throw createHttpError(400, '尚未成功加入车队，请先在「连接配置」中保存拼车码并上车');
        }
      }

      await this.accountResolver.refreshAsync(this.defaultRoots, this.config.extraDirs || []);
      this._lastResolverRefreshMs = this.nowFn();
      const boundAccounts = this._effectiveBoundAccounts();
      if (boundAccounts.length === 0) {
        throw createHttpError(400, '未配置个人绑定邮箱，无法校验本机 agy CLI 账号归属');
      }

      // 采集前防串号快检
      const preCli = this.accountResolver.cliAccountEmail();
      if (preCli && !matchesBoundAccounts(preCli, boundAccounts, true)) {
        throw createHttpError(
          400,
          `当前本机 agy CLI 登录账号与绑定邮箱（${boundAccounts[0]}）不一致，为防串号已取消同步`,
        );
      }

      const nowMs = this.nowFn();
      const usingDefaultRunner = this.officialQuotaRunner === defaultOfficialQuotaRunner;
      if (usingDefaultRunner && !resolveAgyBinaryPath()) {
        throw createHttpError(400, '未在本机找到 agy CLI，请先安装并登录 agy 后再试');
      }

      const records = await collectOfficialQuotas(this.officialQuotaRunner, nowMs);
      if (!records || records.length === 0) {
        throw createHttpError(502, '未能获取到有效的官方余量数据，请确认本机 agy CLI 已登录且网络正常');
      }

      // 采集后刷新 CLI 认证日志，严格要求活跃 CLI 账号与绑定邮箱一致才允许上报
      await this.accountResolver.refreshAsync(this.defaultRoots, this.config.extraDirs || []);
      this._lastResolverRefreshMs = this.nowFn();
      const postCli = this.accountResolver.cliAccountEmail();
      if (!postCli || !matchesBoundAccounts(postCli, boundAccounts, true)) {
        throw createHttpError(
          400,
          `未检测到与绑定邮箱（${boundAccounts[0]}）一致的本机 agy CLI 登录账号，为防串号已取消上报`,
        );
      }

      const detected = this.accountResolver.currentAccount();
      const strict = this._effectiveStrictMatch();
      const stats = this._getSyncStats();
      const meta = {
        paused: Boolean(this.config.paused),
        filtered_count: stats.account_filtered_usage,
        official_quotas: records,
      };
      const matched = matchesBoundAccounts(detected.email, boundAccounts, strict);
      meta.detected_account_match = matched;
      if (matched && detected.email) {
        meta.matched_account_mask = maskEmail(detected.email);
      }

      let okResp;
      try {
        okResp = await this._postIngest([], [], meta);
      } catch (err) {
        if (err?.status === 401 && carpoolCode && isValidEmail(email)) {
          this._resetAuthForRebind();
          await this._ensureJoinedLocked();
          okResp = await this._postIngest([], [], meta);
        } else {
          throw err;
        }
      }

      this._lastOfficialQuotaAttemptMs = nowMs;
      this._officialHasNewUsage = false;
      this._handleIngestSuccess(okResp);
      await this._saveStateAsync();

      return {
        ok: true,
        message: formatOfficialQuotaSummary(records),
        officialQuotas: records,
        status: this._buildStatusSnapshot(),
      };
    });
  }

  async ensureJoined() {
    return this._enqueue(async () => this._ensureJoinedLocked());
  }

  async _ensureJoinedLocked() {
    const { serverUrl, carpoolCode, email } = this.config;
    if (!serverUrl || !carpoolCode || !isValidEmail(email)) {
      return null;
    }

    const bindKey = this._currentBindKey();
    if (this.state.auth.deviceToken && this.state.auth.bindKey === bindKey) {
      return null;
    }

    const res = await this._httpJson('POST', `${serverUrl}/api/carpool/join`, {
      body: {
        code: carpoolCode,
        email,
        client: 'magpie-plugin',
      },
    });

    const deviceToken = String(res?.device_token || res?.token || '').trim();
    if (!deviceToken) {
      throw createHttpError(502, '服务端返回的设备凭据格式异常');
    }

    const boundEmail = normalizeEmail(res?.member?.email || email);
    const strict = res?.carpool?.strict_account_match !== undefined
      ? Boolean(res.carpool.strict_account_match)
      : true;

    const prevMemberEmail = this.state.auth.memberEmail;
    const prevStrict = this.state.auth.strictAccountMatch;

    this.state.auth = {
      deviceToken,
      tokenPrefix: maskToken(deviceToken),
      carpoolName: String(res?.carpool?.name || ''),
      memberName: String(res?.member?.name || ''),
      memberEmail: boundEmail,
      memberRole: String(res?.member?.role || ''),
      bindKey,
      strictAccountMatch: strict,
      remoteConfigSyncedAt: new Date(this.nowFn()).toISOString(),
    };
    this.remoteConnected = true;
    this.lastSyncError = '';

    if (prevMemberEmail !== boundEmail || prevStrict !== strict) {
      this._reevaluateAccountFilterLocked();
    }
    await this._saveStateAsync();

    return {
      carpool_name: this.state.auth.carpoolName,
      member_name: this.state.auth.memberName,
      member_email: boundEmail,
      member_role: this.state.auth.memberRole,
      device_token_prefix: this.state.auth.tokenPrefix,
      reclaimed: Boolean(res?.reclaimed),
    };
  }

  async _pullRemoteConfigLocked() {
    const serverUrl = this.config.serverUrl;
    const token = this.state.auth.deviceToken;
    if (!serverUrl || !token) return;

    const res = await this._httpJson('GET', `${serverUrl}/api/agent/config`, { token });
    const prevEmail = this.state.auth.memberEmail;
    const prevStrict = this.state.auth.strictAccountMatch;

    if (typeof res?.carpool_name === 'string' && res.carpool_name) {
      this.state.auth.carpoolName = res.carpool_name;
    }
    if (typeof res?.member_name === 'string' && res.member_name) {
      this.state.auth.memberName = res.member_name;
    }
    if (typeof res?.member_email === 'string' && res.member_email) {
      this.state.auth.memberEmail = normalizeEmail(res.member_email);
    }
    if (typeof res?.strict_account_match === 'boolean') {
      this.state.auth.strictAccountMatch = res.strict_account_match;
    }
    this.state.auth.remoteConfigSyncedAt = new Date(this.nowFn()).toISOString();

    if (prevEmail !== this.state.auth.memberEmail || prevStrict !== this.state.auth.strictAccountMatch) {
      this._reevaluateAccountFilterLocked();
    }
    await this._saveStateAsync();
  }

  async _scanLocked(backfillAccount) {
    const extraDirs = this.config.extraDirs || [];
    const paused = Boolean(this.config.paused);
    const boundAccounts = this._effectiveBoundAccounts();
    const strict = this._effectiveStrictMatch();

    await this.accountResolver.refreshAsync(this.defaultRoots, extraDirs);
    this._lastResolverRefreshMs = this.nowFn();
    const { files, statuses } = await discoverTranscriptsAsync(this.defaultRoots, extraDirs);

    const summary = {
      files_discovered: files.length,
      files_updated: 0,
      usage_added: 0,
      rate_limits_added: 0,
      usage_included: 0,
      usage_filtered: 0,
    };

    let stateDirty = false;

    for (const file of files) {
      if (this._stopped) break;
      const prev = this.state.fileOffsets[file.path] || { offset: 0, lastModel: '' };
      if (!backfillAccount && file.size === prev.offset) {
        continue;
      }

      const startOffset = backfillAccount ? 0 : prev.offset;
      const lastModelHint = backfillAccount ? '' : prev.lastModel;

      let scanned;
      try {
        scanned = await scanFileIncrementalAsync(file.path, startOffset, lastModelHint);
      } catch {
        continue;
      }

      summary.files_updated += 1;

      for (const rec of scanned.usageRecords) {
        const accountEmail = this.accountResolver.resolveAccount(file.sourceKind, file.path, rec.created_at);
        const matched = matchesBoundAccounts(accountEmail, boundAccounts, strict);
        if (matched) summary.usage_included += 1;
        else summary.usage_filtered += 1;

        const key = `${rec.session_hash}:${rec.step_index}`;
        const existing = this.state.usage[key];
        if (!existing) {
          this.state.usage[key] = {
            ...rec,
            account_email: accountEmail,
            synced: false,
            account_filtered: !matched,
            paused_skipped: paused,
          };
          summary.usage_added += 1;
          stateDirty = true;
        } else if (backfillAccount && !existing.synced) {
          existing.account_email = accountEmail;
          existing.account_filtered = !matched;
          stateDirty = true;
        }
      }

      for (const rl of scanned.rateLimits) {
        const accountEmail = this.accountResolver.resolveAccount(file.sourceKind, file.path, rl.created_at);
        const matched = matchesBoundAccounts(accountEmail, boundAccounts, strict);
        const key = `${rl.session_hash}:${rl.step_index}:${rl.error_category}`;
        const existing = this.state.rateLimits[key];
        if (!existing) {
          this.state.rateLimits[key] = {
            ...rl,
            account_email: accountEmail,
            synced: false,
            account_filtered: !matched,
            paused_skipped: paused,
          };
          summary.rate_limits_added += 1;
          stateDirty = true;
        } else if (backfillAccount && !existing.synced) {
          existing.account_email = accountEmail;
          existing.account_filtered = !matched;
          stateDirty = true;
        }
      }

      this.state.fileOffsets[file.path] = {
        offset: scanned.newOffset,
        lastModel: scanned.lastModel,
      };
      stateDirty = true;
      await yieldEventLoop();
    }

    this.sourceStatuses = statuses;
    this.lastScanAt = new Date(this.nowFn()).toISOString();
    if (summary.usage_included > 0 || summary.usage_added > 0) {
      this._officialHasNewUsage = true;
    }

    if (stateDirty) {
      await this._saveStateAsync();
    }
    return summary;
  }

  _reevaluateAccountFilterLocked() {
    const boundAccounts = this._effectiveBoundAccounts();
    const strict = this._effectiveStrictMatch();

    let included = 0;
    let filtered = 0;

    for (const rec of Object.values(this.state.usage)) {
      if (rec.synced) continue;
      const ok = matchesBoundAccounts(rec.account_email || '', boundAccounts, strict);
      rec.account_filtered = !ok;
      if (ok) included += 1;
      else filtered += 1;
    }

    for (const rl of Object.values(this.state.rateLimits)) {
      if (rl.synced) continue;
      const ok = matchesBoundAccounts(rl.account_email || '', boundAccounts, strict);
      rl.account_filtered = !ok;
    }

    return { included, filtered };
  }

  async _syncLocked() {
    const { serverUrl, carpoolCode, email } = this.config;
    if (!serverUrl) {
      this.remoteConnected = false;
      this.lastSyncError = '';
      return;
    }

    // 3 参数就绪但尚未换取 Token（或配置已变），先静默上车
    if (!this.state.auth.deviceToken && carpoolCode && isValidEmail(email)) {
      await this._ensureJoinedLocked();
    }

    if (!this.state.auth.deviceToken) {
      this.remoteConnected = false;
      return;
    }

    // 1. 拉取远端严格过滤策略；若 Token 失效（401）且有拼车码则自动重绑一次
    try {
      await this._pullRemoteConfigLocked();
    } catch (err) {
      if (err?.status === 401 && carpoolCode && isValidEmail(email)) {
        this._resetAuthForRebind();
        await this._ensureJoinedLocked();
        await this._pullRemoteConfigLocked();
      } else {
        this.remoteConnected = false;
        this.lastSyncError = err?.message || String(err);
        throw err;
      }
    }

    // 2. 刷新当前本机识别到的 AGY 登录邮箱并构建严格脱敏的心跳元数据
    await this.accountResolver.refreshAsync(this.defaultRoots, this.config.extraDirs || []);
    this._lastResolverRefreshMs = this.nowFn();
    const detected = this.accountResolver.currentAccount();
    const boundAccounts = this._effectiveBoundAccounts();
    const strict = this._effectiveStrictMatch();
    const paused = Boolean(this.config.paused);

    const buildHeartbeatMeta = () => {
      const stats = this._getSyncStats();
      const meta = {
        paused,
        filtered_count: stats.account_filtered_usage,
      };
      if (boundAccounts.length > 0) {
        const matched = matchesBoundAccounts(detected.email, boundAccounts, strict);
        meta.detected_account_match = matched;
        // 仅在匹配拼车邮箱时才上报脱敏邮箱，绝不泄露其他私人邮箱
        if (matched && detected.email) {
          meta.matched_account_mask = maskEmail(detected.email);
        }
      }
      return meta;
    };

    // 3. 暂停模式仅发空心跳告知“已暂停”，绝不上传用量
    if (paused) {
      const okResp = await this._postIngest([], [], buildHeartbeatMeta());
      this._handleIngestSuccess(okResp);
      return;
    }

    // 3.5. 低频只读采集官方 `agy usage --json` 共享池快照（每 5 分钟及首次同步时，防串号保护）
    const officialQuotas = await this._collectOfficialQuotasIfDueLocked(boundAccounts);

    // 4. 分批幂等上传待同步记录，并在序列化前再次按白名单二次防御校验
    let sentAny = false;
    while (true) {
      const pendingUsageEntries = [];
      const pendingRlEntries = [];

      for (const [key, rec] of Object.entries(this.state.usage)) {
        if (rec.synced || rec.account_filtered || rec.paused_skipped) continue;
        pendingUsageEntries.push([key, rec]);
        if (pendingUsageEntries.length >= MAX_USAGE_BATCH) break;
      }
      for (const [key, rec] of Object.entries(this.state.rateLimits)) {
        if (rec.synced || rec.account_filtered || rec.paused_skipped) continue;
        pendingRlEntries.push([key, rec]);
        if (pendingRlEntries.length >= MAX_RATE_LIMIT_BATCH) break;
      }

      if (pendingUsageEntries.length === 0 && pendingRlEntries.length === 0 && sentAny) {
        break;
      }

      const usagePayload = [];
      const usageKeys = [];
      let newlyFiltered = false;

      for (const [key, rec] of pendingUsageEntries) {
        if (!matchesBoundAccounts(rec.account_email || '', boundAccounts, strict)) {
          rec.account_filtered = true;
          newlyFiltered = true;
          continue;
        }
        // 严格仅上传 7 个脱敏计费字段，绝不包含 account_email / 正文 / 路径
        usagePayload.push({
          session_hash: rec.session_hash,
          step_index: rec.step_index,
          created_at: rec.created_at,
          model: rec.model,
          input_tokens: rec.input_tokens,
          cache_read_tokens: rec.cache_read_tokens,
          output_tokens: rec.output_tokens,
        });
        usageKeys.push(key);
      }

      const rlPayload = [];
      const rlKeys = [];
      for (const [key, rec] of pendingRlEntries) {
        if (!matchesBoundAccounts(rec.account_email || '', boundAccounts, strict)) {
          rec.account_filtered = true;
          newlyFiltered = true;
          continue;
        }
        // 严格仅上传 5 个脱敏限流字段
        rlPayload.push({
          session_hash: rec.session_hash,
          step_index: rec.step_index,
          created_at: rec.created_at,
          pool: rec.pool,
          error_category: rec.error_category,
        });
        rlKeys.push(key);
      }

      if (newlyFiltered) {
        await this._saveStateAsync();
      }

      const meta = buildHeartbeatMeta();
      if (!sentAny && officialQuotas.length > 0) {
        meta.official_quotas = officialQuotas;
      }

      const okResp = await this._postIngest(usagePayload, rlPayload, meta);

      for (const k of usageKeys) {
        if (this.state.usage[k]) this.state.usage[k].synced = true;
      }
      for (const k of rlKeys) {
        if (this.state.rateLimits[k]) this.state.rateLimits[k].synced = true;
      }
      this._handleIngestSuccess(okResp);
      await this._saveStateAsync();

      sentAny = true;
      if (pendingUsageEntries.length < MAX_USAGE_BATCH && pendingRlEntries.length < MAX_RATE_LIMIT_BATCH) {
        break;
      }
    }
  }

  _handleIngestSuccess(resp) {
    this.remoteConnected = true;
    this.lastSyncAt = new Date(this.nowFn()).toISOString();
    this.lastSyncError = '';
    if (typeof resp?.member_name === 'string' && resp.member_name) {
      this.state.auth.memberName = resp.member_name;
    }
    if (typeof resp?.carpool_name === 'string' && resp.carpool_name) {
      this.state.auth.carpoolName = resp.carpool_name;
    }
    if (typeof resp?.agent_config?.strict_account_match === 'boolean') {
      this.state.auth.strictAccountMatch = resp.agent_config.strict_account_match;
    }
  }

  async _collectOfficialQuotasIfDueLocked(boundAccounts) {
    // 默认关闭（对 Google 0 次额外请求）；仅在用户显式开启 syncOfficialQuota=true 时才于首次或有新增本地用量时低频（≥30m）采集
    if (!this.config.syncOfficialQuota) {
      return [];
    }
    if (!Array.isArray(boundAccounts) || boundAccounts.length === 0) {
      return [];
    }
    const nowMs = this.nowFn();
    const isFirst = !this._lastOfficialQuotaAttemptMs;
    if (!isFirst) {
      if (nowMs - this._lastOfficialQuotaAttemptMs < this.officialQuotaIntervalMs) {
        return [];
      }
      if (!this._officialHasNewUsage) {
        return [];
      }
    }
    this._lastOfficialQuotaAttemptMs = nowMs;
    this._officialHasNewUsage = false;

    // 防串号快检：若已检测到 CLI 账号且与绑定邮箱不一致，直接跳过
    const preCli = this.accountResolver.cliAccountEmail();
    if (preCli && !matchesBoundAccounts(preCli, boundAccounts, true)) {
      return [];
    }

    const records = await collectOfficialQuotas(this.officialQuotaRunner, nowMs);
    if (!records || records.length === 0) {
      return [];
    }

    // 采集后再次刷新 CLI 认证日志，严格要求检测到的活跃 CLI 账号与绑定邮箱一致才允许上报
    await this.accountResolver.refreshAsync(this.defaultRoots, this.config.extraDirs || []);
    this._lastResolverRefreshMs = this.nowFn();
    const postCli = this.accountResolver.cliAccountEmail();
    if (!postCli || !matchesBoundAccounts(postCli, boundAccounts, true)) {
      return [];
    }
    return records;
  }

  async _postIngest(usage, rateLimits, meta) {
    const payload = {
      agent_version: `magpie-plugin/${PKG_VERSION}`,
      agent_os: `${process.platform}/${process.arch}`,
      usage,
      rate_limits: rateLimits,
      filtered_count: meta.filtered_count,
      paused: meta.paused,
    };
    if (Array.isArray(meta.official_quotas) && meta.official_quotas.length > 0) {
      payload.official_quotas = meta.official_quotas;
    }
    if (meta.detected_account_match !== undefined) {
      payload.detected_account_match = meta.detected_account_match;
    }
    if (meta.matched_account_mask) {
      payload.matched_account_mask = meta.matched_account_mask;
    }

    try {
      return await this._httpJson('POST', `${this.config.serverUrl}/api/ingest`, {
        token: this.state.auth.deviceToken,
        body: payload,
      });
    } catch (err) {
      this.remoteConnected = false;
      this.lastSyncError = err?.message || String(err);
      throw err;
    }
  }

  /**
   * 后端代理拉取远端全队看板（规避浏览器跨域 CORS 问题）。
   * @param {string} [windowParam='7d']
   * @param {string} [poolParam='all']
   */
  async fetchDashboard(windowParam = '7d', poolParam = 'all') {
    const serverUrl = this.config.serverUrl;
    const token = this.state.auth.deviceToken;
    if (!serverUrl || !token) {
      return {
        configured: false,
        serverUrl,
      };
    }

    const validWindows = new Set(['5h', '7d', 'today', '30d']);
    const validPools = new Set([POOL_ALL, POOL_GEMINI, POOL_CLAUDE_GPT]);
    const w = validWindows.has(windowParam) ? windowParam : '7d';
    const p = validPools.has(poolParam) ? poolParam : POOL_ALL;

    const url = `${serverUrl}/api/dashboard?window=${encodeURIComponent(w)}&pool=${encodeURIComponent(p)}`;
    const dashboard = await this._httpJson('GET', url, { token });
    return {
      configured: true,
      serverUrl,
      dashboard,
    };
  }

  async _httpJson(method, url, { token, body } = {}) {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), HTTP_TIMEOUT_MS);
    timer.unref?.();

    const headers = { Accept: 'application/json' };
    if (token) headers.Authorization = `Bearer ${token}`;
    if (body !== undefined) headers['Content-Type'] = 'application/json';

    let resp;
    try {
      resp = await this.fetchImpl(url, {
        method,
        headers,
        body: body !== undefined ? JSON.stringify(body) : undefined,
        signal: controller.signal,
      });
    } catch (err) {
      const msg = err?.name === 'AbortError' ? '请求远端服务端超时' : `连接远端服务端失败: ${err?.message || err}`;
      throw createHttpError(502, msg);
    } finally {
      clearTimeout(timer);
    }

    const text = await resp.text();
    let parsed = null;
    try {
      parsed = text ? JSON.parse(text) : {};
    } catch {
      parsed = {};
    }

    if (!resp.ok) {
      const errMsg = parsed?.error || `远端服务端返回状态码 ${resp.status}`;
      throw createHttpError(resp.status, errMsg);
    }
    return parsed;
  }

  _getSyncStats() {
    let totalUsage = 0;
    let includedUsage = 0;
    let syncedUsage = 0;
    let pendingUsage = 0;
    let accountFilteredUsage = 0;
    let pausedSkippedUsage = 0;

    for (const rec of Object.values(this.state.usage)) {
      totalUsage += 1;
      if (rec.account_filtered) {
        accountFilteredUsage += 1;
      } else if (rec.paused_skipped) {
        pausedSkippedUsage += 1;
      } else {
        includedUsage += 1;
        if (rec.synced) syncedUsage += 1;
        else pendingUsage += 1;
      }
    }

    let pendingRateLimits = 0;
    for (const rl of Object.values(this.state.rateLimits)) {
      if (!rl.synced && !rl.account_filtered && !rl.paused_skipped) {
        pendingRateLimits += 1;
      }
    }

    return {
      total_usage: totalUsage,
      included_usage: includedUsage,
      synced_usage: syncedUsage,
      pending_usage: pendingUsage,
      account_filtered_usage: accountFilteredUsage,
      paused_skipped_usage: pausedSkippedUsage,
      pending_rate_limits: pendingRateLimits,
    };
  }

  _computeLocalSummary(windowParam = '7d', poolParam = 'all') {
    const nowMs = this.nowFn();
    let startMs;
    if (windowParam === '5h') {
      startMs = nowMs - 5 * 3600 * 1000;
    } else if (windowParam === 'today') {
      const d = new Date(nowMs);
      d.setHours(0, 0, 0, 0);
      startMs = d.getTime();
    } else if (windowParam === '30d') {
      startMs = nowMs - 30 * 24 * 3600 * 1000;
    } else {
      startMs = nowMs - 7 * 24 * 3600 * 1000;
    }

    let totalCost = 0;
    let geminiCost = 0;
    let claudeCost = 0;
    let inputTokens = 0;
    let cacheReadTokens = 0;
    let outputTokens = 0;
    let eventCount = 0;

    for (const rec of Object.values(this.state.usage)) {
      if (rec.account_filtered) continue;
      const t = Date.parse(rec.created_at);
      if (Number.isFinite(t) && (t < startMs || t > nowMs + 60000)) continue;

      const price = resolvePrice(rec.model);
      const cost = calcCostUSD(rec.input_tokens, rec.cache_read_tokens, rec.output_tokens, price);
      if (price.pool === POOL_CLAUDE_GPT) claudeCost += cost;
      else geminiCost += cost;

      if (poolParam !== POOL_ALL && price.pool !== poolParam) continue;
      totalCost += cost;
      inputTokens += rec.input_tokens;
      cacheReadTokens += rec.cache_read_tokens;
      outputTokens += rec.output_tokens;
      eventCount += 1;
    }

    const cacheHitRate =
      inputTokens + cacheReadTokens > 0
        ? round2((cacheReadTokens / (inputTokens + cacheReadTokens)) * 100)
        : 0;

    return {
      total_cost_usd: round4(totalCost),
      gemini_cost_usd: round4(geminiCost),
      claude_gpt_cost_usd: round4(claudeCost),
      input_tokens: inputTokens,
      cache_read_tokens: cacheReadTokens,
      output_tokens: outputTokens,
      cache_hit_rate: cacheHitRate,
      event_count: eventCount,
    };
  }

  _triggerBackgroundResolverRefresh() {
    if (this._stopped || this._resolverRefreshPromise) return;
    this._lastResolverRefreshMs = this.nowFn();
    this._resolverRefreshPromise = this.accountResolver
      .refreshAsync(this.defaultRoots, this.config.extraDirs || [])
      .catch(() => {})
      .finally(() => {
        this._resolverRefreshPromise = null;
      });
  }

  getStatus(windowParam = '7d', poolParam = 'all') {
    const now = this.nowFn();
    // 绝不在 /api/status 路径上同步扫盘，仅在后台异步触发单次去重刷新，保证接口毫秒级返回
    if (now - this._lastResolverRefreshMs >= 5000) {
      this._triggerBackgroundResolverRefresh();
    }
    return this._buildStatusSnapshot(windowParam, poolParam);
  }

  _buildStatusSnapshot(windowParam = '7d', poolParam = 'all') {
    const detected = this.accountResolver.currentAccount();
    const boundAccounts = this._effectiveBoundAccounts();
    const strict = this._effectiveStrictMatch();
    const configured = Boolean(this.config.serverUrl && this.config.email && (this.config.carpoolCode || this.state.auth.deviceToken));

    let matchStatus = 'unconfigured';
    if (this.config.paused) {
      matchStatus = 'paused';
    } else if (boundAccounts.length > 0) {
      matchStatus = matchesBoundAccounts(detected.email, boundAccounts, strict) ? 'matched' : 'mismatched';
    }

    const syncStats = this._getSyncStats();
    const localSummary = this._computeLocalSummary(windowParam, poolParam);

    return {
      plugin_id: 'agy-quota',
      version: PKG_VERSION,
      os: `${process.platform}/${process.arch}`,
      configured,
      config: {
        serverUrl: this.config.serverUrl,
        hasCarpoolCode: Boolean(this.config.carpoolCode),
        carpoolCodeMasked: maskCarpoolCode(this.config.carpoolCode),
        email: this.config.email,
        syncIntervalSec: this.config.syncIntervalSec,
        paused: this.config.paused,
        syncOfficialQuota: Boolean(this.config.syncOfficialQuota),
      },
      auth: {
        hasToken: Boolean(this.state.auth.deviceToken),
        tokenPrefix: this.state.auth.tokenPrefix,
        carpoolName: this.state.auth.carpoolName,
        memberName: this.state.auth.memberName,
        memberEmail: this.state.auth.memberEmail,
        memberRole: this.state.auth.memberRole,
        strictAccountMatch: strict,
      },
      runtime: {
        remoteConnected: this.remoteConnected,
        lastScanAt: this.lastScanAt,
        lastSyncAt: this.lastSyncAt,
        lastSyncError: this.lastSyncError,
      },
      accountStatus: {
        detectedEmail: detected.email,
        detectedMask: detected.masked,
        detectedSource: detected.source,
        matchStatus,
        strictAccountMatch: strict,
        boundEmail: boundAccounts[0] || '',
      },
      sources: this.sourceStatuses,
      syncStats,
      localSummary,
    };
  }
}

function createHttpError(status, message) {
  const err = new Error(message);
  err.status = status;
  return err;
}

export { PKG_VERSION };
