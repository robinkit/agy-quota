/**
 * 低频只读采集官方 `agy usage --json` 共享池配额快照（严格白名单字段，绝不触碰任何凭据文件）。
 */

import { execFile } from 'node:child_process';

const ALLOWED_BUCKETS = new Set(['gemini-weekly', 'gemini-5h', '3p-weekly', '3p-5h']);
const DEFAULT_TIMEOUT_MS = 10_000;

/**
 * 校验 bucket_id 是否在严格白名单内。
 * @param {string} bucketId
 */
export function isAllowedOfficialBucket(bucketId) {
  return ALLOWED_BUCKETS.has(String(bucketId ?? '').trim());
}

/**
 * 默认非阻塞只读执行 `agy usage --json`（10 秒超时；命令缺失或失败返回 null）。
 * @returns {Promise<string | null>}
 */
export function defaultOfficialQuotaRunner() {
  return new Promise((resolve) => {
    try {
      execFile(
        'agy',
        ['usage', '--json'],
        {
          timeout: DEFAULT_TIMEOUT_MS,
          maxBuffer: 512 * 1024,
          windowsHide: true,
        },
        (err, stdout) => {
          if (err || !stdout) {
            resolve(null);
            return;
          }
          resolve(String(stdout));
        },
      );
    } catch {
      resolve(null);
    }
  });
}

/**
 * 解析 `agy usage --json` 标准输出，严格仅提取白名单桶的数值与重置时间。
 * @param {string} raw
 * @param {number} [observedAtMs]
 */
export function parseOfficialQuotaJson(raw, observedAtMs = Date.now()) {
  const trimmed = String(raw ?? '').trim();
  if (!trimmed) return [];

  let parsed;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    return [];
  }
  if (!parsed || typeof parsed !== 'object') return [];
  if (String(parsed.status ?? '').trim().toUpperCase() !== 'SUCCESS') return [];

  const groups = parsed?.command?.data?.groups;
  if (!Array.isArray(groups)) return [];

  const obsIso = new Date(Number.isFinite(observedAtMs) ? observedAtMs : Date.now())
    .toISOString()
    .replace(/\.\d{3}Z$/, 'Z');

  const out = [];
  const seen = new Set();

  for (const group of groups) {
    const buckets = group?.buckets;
    if (!Array.isArray(buckets)) continue;
    for (const b of buckets) {
      if (!b || typeof b !== 'object') continue;
      const id = String(b.id ?? '').trim();
      if (!isAllowedOfficialBucket(id) || seen.has(id)) continue;

      const rf = Number(b.remaining_fraction);
      if (!Number.isFinite(rf) || rf < 0 || rf > 1) continue;

      let resetTime = '';
      if (b.reset_time !== undefined && b.reset_time !== null && String(b.reset_time).trim() !== '') {
        const ts = Date.parse(String(b.reset_time).trim());
        if (!Number.isFinite(ts)) continue;
        resetTime = new Date(ts).toISOString().replace(/\.\d{3}Z$/, 'Z');
      }

      seen.add(id);
      const item = {
        bucket_id: id,
        remaining_fraction: rf,
        observed_at: obsIso,
      };
      if (resetTime) {
        item.reset_time = resetTime;
      }
      out.push(item);
    }
  }
  return out;
}

/**
 * 执行一次只读官方配额采集；异常或命令缺失时静默返回空数组。
 * @param {() => Promise<string | null>} [runner]
 * @param {number} [nowMs]
 */
export async function collectOfficialQuotas(runner = defaultOfficialQuotaRunner, nowMs = Date.now()) {
  try {
    const raw = await runner();
    if (!raw) return [];
    return parseOfficialQuotaJson(raw, nowMs);
  } catch {
    return [];
  }
}
