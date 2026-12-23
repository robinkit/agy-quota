/**
 * 只读增量扫描本机 AGY / Orca 的 transcript.jsonl 文件。
 * 严格遵循隐私脱敏规则：
 * - session_hash 对 conversation_id 做 SHA-256 取前 16 位小写 hex（与 Go 版 agy-quota 100% 一致）
 * - 仅提取计费数值与脱敏限流标签，绝不保留对话正文、思维链、代码路径或原始错误正文。
 */

import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { inferPool, POOL_UNKNOWN } from './pricing.mjs';

/**
 * 返回跨平台默认 AGY / Orca 日志根目录列表。
 * @param {{ platform?: string, homeDir?: string, env?: Record<string, string | undefined> }} [opts]
 */
export function defaultSourceRoots(opts = {}) {
  const platform = opts.platform ?? process.platform;
  const home = opts.homeDir ?? os.homedir();
  const env = opts.env ?? process.env;
  const roots = [];

  if (home) {
    roots.push(
      {
        kind: 'agy_desktop',
        label: 'Antigravity 桌面端',
        path: path.join(home, '.gemini', 'antigravity', 'brain'),
      },
      {
        kind: 'agy_cli',
        label: 'Antigravity CLI',
        path: path.join(home, '.gemini', 'antigravity-cli', 'brain'),
      },
    );
  }

  let orcaPath = '';
  if (platform === 'win32') {
    const appData = env.APPDATA || (home ? path.join(home, 'AppData', 'Roaming') : '');
    if (appData) {
      orcaPath = path.join(appData, 'orca', 'agy-sessions');
    }
  } else if (platform === 'darwin') {
    if (home) {
      orcaPath = path.join(home, 'Library', 'Application Support', 'orca', 'agy-sessions');
    }
  } else {
    const xdgConfig = env.XDG_CONFIG_HOME || (home ? path.join(home, '.config') : '');
    if (xdgConfig) {
      orcaPath = path.join(xdgConfig, 'orca', 'agy-sessions');
    }
  }

  if (orcaPath) {
    roots.push({
      kind: 'orca_sessions',
      label: 'Orca 托管会话',
      path: orcaPath,
    });
  }

  return roots;
}

/**
 * 对 conversation_id 做本机 SHA-256 并截断为前 16 位小写十六进制字符串。
 * @param {string} conversationId
 * @returns {string}
 */
export function hashSessionId(conversationId) {
  return crypto
    .createHash('sha256')
    .update(String(conversationId ?? '').trim(), 'utf8')
    .digest('hex')
    .slice(0, 16);
}

/**
 * 从 transcript.jsonl 路径提取会话 ID（优先取 .system_generated 的上一级目录名）。
 * @param {string} filePath
 * @returns {string}
 */
export function extractConversationId(filePath) {
  const clean = path.normalize(String(filePath ?? ''));
  const parts = clean.split(/[\\/]+/).filter(Boolean);
  for (let i = parts.length - 1; i >= 1; i--) {
    if (parts[i] === '.system_generated' && parts[i - 1]) {
      return parts[i - 1];
    }
  }
  return path.basename(path.dirname(clean));
}

/**
 * 展开以 ~/ 或 ~\ 开头的用户主目录路径。
 * @param {string} p
 * @param {string} [homeDir]
 */
export function expandHome(p, homeDir = os.homedir()) {
  const raw = String(p ?? '').trim();
  if ((raw.startsWith('~/') || raw.startsWith('~\\')) && homeDir) {
    return path.join(homeDir, raw.slice(2));
  }
  return raw;
}

/**
 * 扫描默认目录与可选自定义目录，发现所有 transcript.jsonl 文件与目录状态。
 * @param {Array<{kind: string, label: string, path: string}>} roots
 * @param {string[]} [extraDirs]
 */
export function discoverTranscripts(roots = defaultSourceRoots(), extraDirs = []) {
  const allRoots = [...roots];
  for (const dir of extraDirs || []) {
    const expanded = expandHome(dir);
    if (!expanded) continue;
    allRoots.push({
      kind: 'extra_dir',
      label: '自定义目录',
      path: expanded,
    });
  }

  const seen = new Set();
  const files = [];
  const statuses = [];

  for (const root of allRoots) {
    const status = {
      kind: root.kind,
      label: root.label,
      path: root.path,
      exists: false,
      file_count: 0,
    };

    let stat;
    try {
      stat = fs.statSync(root.path);
    } catch {
      statuses.push(status);
      continue;
    }
    status.exists = true;

    if (!stat.isDirectory()) {
      if (path.basename(root.path).toLowerCase() === 'transcript.jsonl') {
        const clean = path.normalize(root.path);
        if (!seen.has(clean)) {
          seen.add(clean);
          files.push({
            sourceKind: root.kind,
            path: clean,
            size: stat.size,
            mtimeMs: stat.mtimeMs,
          });
          status.file_count = 1;
        }
      }
      statuses.push(status);
      continue;
    }

    const found = scanRootForTranscripts(root);
    for (const f of found) {
      const clean = path.normalize(f.path);
      if (seen.has(clean)) continue;
      seen.add(clean);
      files.push({ ...f, path: clean });
      status.file_count += 1;
    }
    statuses.push(status);
  }

  return { files, statuses };
}

function scanRootForTranscripts(root) {
  const found = [];

  if (root.kind === 'agy_desktop' || root.kind === 'agy_cli') {
    let entries;
    try {
      entries = fs.readdirSync(root.path, { withFileTypes: true });
    } catch {
      return found;
    }
    for (const entry of entries) {
      if (!entry.isDirectory()) continue;
      const candidate = path.join(root.path, entry.name, '.system_generated', 'logs', 'transcript.jsonl');
      try {
        const st = fs.statSync(candidate);
        if (!st.isDirectory()) {
          found.push({
            sourceKind: root.kind,
            path: candidate,
            size: st.size,
            mtimeMs: st.mtimeMs,
          });
        }
      } catch {
        // 忽略不存在或不可读文件
      }
    }
    return found;
  }

  if (root.kind === 'orca_sessions') {
    let sessions;
    try {
      sessions = fs.readdirSync(root.path, { withFileTypes: true });
    } catch {
      return found;
    }
    for (const sess of sessions) {
      if (!sess.isDirectory()) continue;
      const brainDir = path.join(root.path, sess.name, 'brain');
      let convs;
      try {
        convs = fs.readdirSync(brainDir, { withFileTypes: true });
      } catch {
        continue;
      }
      for (const conv of convs) {
        if (!conv.isDirectory()) continue;
        const candidate = path.join(brainDir, conv.name, '.system_generated', 'logs', 'transcript.jsonl');
        try {
          const st = fs.statSync(candidate);
          if (!st.isDirectory()) {
            found.push({
              sourceKind: root.kind,
              path: candidate,
              size: st.size,
              mtimeMs: st.mtimeMs,
            });
          }
        } catch {
          // 忽略
        }
      }
    }
    return found;
  }

  // extra_dir：递归查找 transcript.jsonl（跳过无关大目录）
  const stack = [root.path];
  while (stack.length > 0) {
    const dir = stack.pop();
    let entries;
    try {
      entries = fs.readdirSync(dir, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const entry of entries) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        if (entry.name === '.git' || entry.name === 'node_modules' || entry.name === 'vendor') {
          continue;
        }
        stack.push(full);
      } else if (entry.name.toLowerCase() === 'transcript.jsonl') {
        try {
          const st = fs.statSync(full);
          found.push({
            sourceKind: root.kind,
            path: full,
            size: st.size,
            mtimeMs: st.mtimeMs,
          });
        } catch {
          // 忽略
        }
      }
    }
  }
  return found;
}

/**
 * 按字节偏移量只读增量扫描单个 transcript.jsonl。
 * - 文件变小（截断/轮转）时自动归零重扫
 * - 未以换行符结尾且非完整 JSON 的尾部残行不推进偏移，等待下次写入完成
 * @param {string} filePath
 * @param {number} [startOffset=0]
 * @param {string} [lastModelHint='']
 */
export function scanFileIncremental(filePath, startOffset = 0, lastModelHint = '') {
  const result = {
    newOffset: startOffset,
    truncated: false,
    lastModel: lastModelHint || '',
    usageRecords: [],
    rateLimits: [],
    linesProcessed: 0,
  };

  let fd;
  try {
    fd = fs.openSync(filePath, 'r');
    const stat = fs.fstatSync(fd);
    const size = stat.size;

    let offset = Number.isFinite(startOffset) && startOffset >= 0 ? Math.floor(startOffset) : 0;
    if (size < offset) {
      offset = 0;
      result.newOffset = 0;
      result.truncated = true;
    }
    if (size === offset) {
      return result;
    }

    const toRead = size - offset;
    const buf = Buffer.allocUnsafe(toRead);
    let totalRead = 0;
    while (totalRead < toRead) {
      const n = fs.readSync(fd, buf, totalRead, toRead - totalRead, offset + totalRead);
      if (n <= 0) break;
      totalRead += n;
    }
    const chunk = totalRead === toRead ? buf : buf.subarray(0, totalRead);

    const defaultConvId = extractConversationId(filePath);
    const defaultSessionHash = hashSessionId(defaultConvId);
    const fallbackDate = stat.mtime;

    let cursor = 0;
    let lastModel = lastModelHint || '';

    while (cursor < chunk.length) {
      const nlIdx = chunk.indexOf(0x0a, cursor);
      const hasNewline = nlIdx !== -1;
      const lineEnd = hasNewline ? nlIdx + 1 : chunk.length;
      const lineBuf = chunk.subarray(cursor, lineEnd);
      const trimmed = lineBuf.toString('utf8').trim();

      if (!hasNewline) {
        if (!trimmed) {
          break;
        }
        // 仅当末尾无换行符的残行本身是合法完整 JSON 时才解析并推进偏移
        try {
          JSON.parse(trimmed);
        } catch {
          break;
        }
      }

      offset += lineBuf.length;
      cursor = lineEnd;
      result.linesProcessed += 1;

      if (!trimmed) continue;

      let raw;
      try {
        raw = JSON.parse(trimmed);
      } catch {
        continue;
      }
      if (!raw || typeof raw !== 'object') continue;

      const convId = typeof raw.conversation_id === 'string' ? raw.conversation_id.trim() : '';
      const sessionHash = convId ? hashSessionId(convId) : defaultSessionHash;
      const stepIndex = Number.isInteger(raw.step_index) ? raw.step_index : Number.parseInt(raw.step_index, 10) || 0;
      const createdAt = normalizeTimestamp(raw.created_at, fallbackDate);

      if (raw.type === 'PLANNER_RESPONSE') {
        const model = typeof raw.model === 'string' ? raw.model.trim() : '';
        if (model) {
          lastModel = model;
        }
        const inputTokens = toNonNegInt(raw.input_tokens);
        const cacheReadTokens = toNonNegInt(raw.cache_read_tokens);
        const outputTokens = toNonNegInt(raw.output_tokens);

        if (model && (inputTokens > 0 || cacheReadTokens > 0 || outputTokens > 0)) {
          // 严格白名单字段，绝不携带正文、思维链、路径或其他字段
          result.usageRecords.push({
            session_hash: sessionHash,
            step_index: stepIndex,
            created_at: createdAt,
            model,
            input_tokens: inputTokens,
            cache_read_tokens: cacheReadTokens,
            output_tokens: outputTokens,
          });
        }
      } else if (raw.type === 'ERROR_MESSAGE' || raw.error != null || raw.error_code != null) {
        const classified = classifyRateLimit(raw.error_code, raw.error, raw.content);
        if (classified.matched) {
          let pool = classified.inferredPool;
          if (pool === POOL_UNKNOWN && lastModel) {
            pool = inferPool(lastModel);
          }
          if (!pool) pool = POOL_UNKNOWN;
          result.rateLimits.push({
            session_hash: sessionHash,
            step_index: stepIndex,
            created_at: createdAt,
            pool,
            error_category: classified.category,
          });
        }
      }
    }

    result.newOffset = offset;
    result.lastModel = lastModel;
    return result;
  } finally {
    if (fd !== undefined) {
      try {
        fs.closeSync(fd);
      } catch {
        // 忽略关闭异常
      }
    }
  }
}

const ASYNC_READ_CHUNK_BYTES = 512 * 1024;
const ASYNC_YIELD_LINE_BATCH = 200;
const ASYNC_YIELD_DIR_BATCH = 16;

/**
 * 主动让出一次事件循环，确保后台大目录/大日志扫描期间 HTTP 服务仍能毫秒级响应。
 */
export function yieldEventLoop() {
  return new Promise((resolve) => {
    if (typeof setImmediate === 'function') {
      setImmediate(resolve);
    } else {
      setTimeout(resolve, 0);
    }
  });
}

/**
 * 异步非阻塞扫描默认目录与可选自定义目录，发现所有 transcript.jsonl 文件与目录状态。
 * @param {Array<{kind: string, label: string, path: string}>} roots
 * @param {string[]} [extraDirs]
 */
export async function discoverTranscriptsAsync(roots = defaultSourceRoots(), extraDirs = []) {
  const allRoots = [...roots];
  for (const dir of extraDirs || []) {
    const expanded = expandHome(dir);
    if (!expanded) continue;
    allRoots.push({
      kind: 'extra_dir',
      label: '自定义目录',
      path: expanded,
    });
  }

  const seen = new Set();
  const files = [];
  const statuses = [];

  for (const root of allRoots) {
    const status = {
      kind: root.kind,
      label: root.label,
      path: root.path,
      exists: false,
      file_count: 0,
    };

    let stat;
    try {
      stat = await fs.promises.stat(root.path);
    } catch {
      statuses.push(status);
      continue;
    }
    status.exists = true;

    if (!stat.isDirectory()) {
      if (path.basename(root.path).toLowerCase() === 'transcript.jsonl') {
        const clean = path.normalize(root.path);
        if (!seen.has(clean)) {
          seen.add(clean);
          files.push({
            sourceKind: root.kind,
            path: clean,
            size: stat.size,
            mtimeMs: stat.mtimeMs,
          });
          status.file_count = 1;
        }
      }
      statuses.push(status);
      continue;
    }

    const found = await scanRootForTranscriptsAsync(root);
    for (const f of found) {
      const clean = path.normalize(f.path);
      if (seen.has(clean)) continue;
      seen.add(clean);
      files.push({ ...f, path: clean });
      status.file_count += 1;
    }
    statuses.push(status);
    await yieldEventLoop();
  }

  return { files, statuses };
}

async function scanRootForTranscriptsAsync(root) {
  const found = [];

  if (root.kind === 'agy_desktop' || root.kind === 'agy_cli') {
    let entries;
    try {
      entries = await fs.promises.readdir(root.path, { withFileTypes: true });
    } catch {
      return found;
    }
    let checked = 0;
    for (const entry of entries) {
      if (!entry.isDirectory()) continue;
      const candidate = path.join(root.path, entry.name, '.system_generated', 'logs', 'transcript.jsonl');
      try {
        const st = await fs.promises.stat(candidate);
        if (!st.isDirectory()) {
          found.push({
            sourceKind: root.kind,
            path: candidate,
            size: st.size,
            mtimeMs: st.mtimeMs,
          });
        }
      } catch {
        // 忽略不存在或不可读文件
      }
      checked += 1;
      if (checked % ASYNC_YIELD_DIR_BATCH === 0) {
        await yieldEventLoop();
      }
    }
    return found;
  }

  if (root.kind === 'orca_sessions') {
    let sessions;
    try {
      sessions = await fs.promises.readdir(root.path, { withFileTypes: true });
    } catch {
      return found;
    }
    let checked = 0;
    for (const sess of sessions) {
      if (!sess.isDirectory()) continue;
      const brainDir = path.join(root.path, sess.name, 'brain');
      let convs;
      try {
        convs = await fs.promises.readdir(brainDir, { withFileTypes: true });
      } catch {
        continue;
      }
      for (const conv of convs) {
        if (!conv.isDirectory()) continue;
        const candidate = path.join(brainDir, conv.name, '.system_generated', 'logs', 'transcript.jsonl');
        try {
          const st = await fs.promises.stat(candidate);
          if (!st.isDirectory()) {
            found.push({
              sourceKind: root.kind,
              path: candidate,
              size: st.size,
              mtimeMs: st.mtimeMs,
            });
          }
        } catch {
          // 忽略
        }
        checked += 1;
        if (checked % ASYNC_YIELD_DIR_BATCH === 0) {
          await yieldEventLoop();
        }
      }
    }
    return found;
  }

  // extra_dir：异步递归查找 transcript.jsonl（跳过无关大目录）
  const stack = [root.path];
  let visited = 0;
  while (stack.length > 0) {
    const dir = stack.pop();
    let entries;
    try {
      entries = await fs.promises.readdir(dir, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const entry of entries) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        if (entry.name === '.git' || entry.name === 'node_modules' || entry.name === 'vendor') {
          continue;
        }
        stack.push(full);
      } else if (entry.name.toLowerCase() === 'transcript.jsonl') {
        try {
          const st = await fs.promises.stat(full);
          found.push({
            sourceKind: root.kind,
            path: full,
            size: st.size,
            mtimeMs: st.mtimeMs,
          });
        } catch {
          // 忽略
        }
      }
    }
    visited += 1;
    if (visited % ASYNC_YIELD_DIR_BATCH === 0) {
      await yieldEventLoop();
    }
  }
  return found;
}

function processTranscriptLine(trimmed, ctx) {
  if (!trimmed) return;
  let raw;
  try {
    raw = JSON.parse(trimmed);
  } catch {
    return;
  }
  if (!raw || typeof raw !== 'object') return;

  const convId = typeof raw.conversation_id === 'string' ? raw.conversation_id.trim() : '';
  const sessionHash = convId ? hashSessionId(convId) : ctx.defaultSessionHash;
  const stepIndex = Number.isInteger(raw.step_index) ? raw.step_index : Number.parseInt(raw.step_index, 10) || 0;
  const createdAt = normalizeTimestamp(raw.created_at, ctx.fallbackDate);

  if (raw.type === 'PLANNER_RESPONSE') {
    const model = typeof raw.model === 'string' ? raw.model.trim() : '';
    if (model) {
      ctx.lastModel = model;
    }
    const inputTokens = toNonNegInt(raw.input_tokens);
    const cacheReadTokens = toNonNegInt(raw.cache_read_tokens);
    const outputTokens = toNonNegInt(raw.output_tokens);

    if (model && (inputTokens > 0 || cacheReadTokens > 0 || outputTokens > 0)) {
      // 严格白名单字段，绝不携带正文、思维链、路径或其他字段
      ctx.result.usageRecords.push({
        session_hash: sessionHash,
        step_index: stepIndex,
        created_at: createdAt,
        model,
        input_tokens: inputTokens,
        cache_read_tokens: cacheReadTokens,
        output_tokens: outputTokens,
      });
    }
  } else if (raw.type === 'ERROR_MESSAGE' || raw.error != null || raw.error_code != null) {
    const classified = classifyRateLimit(raw.error_code, raw.error, raw.content);
    if (classified.matched) {
      let pool = classified.inferredPool;
      if (pool === POOL_UNKNOWN && ctx.lastModel) {
        pool = inferPool(ctx.lastModel);
      }
      if (!pool) pool = POOL_UNKNOWN;
      ctx.result.rateLimits.push({
        session_hash: sessionHash,
        step_index: stepIndex,
        created_at: createdAt,
        pool,
        error_category: classified.category,
      });
    }
  }
}

/**
 * 异步分片增量扫描单个 transcript.jsonl：
 * - 使用 fs.promises 按 512 KiB 分片读取，每批处理约 200 行后主动让出事件循环
 * - 即使单个文件包含上万行 / 数十 MB，也不会阻塞同进程本地 HTTP 服务响应
 * @param {string} filePath
 * @param {number} [startOffset=0]
 * @param {string} [lastModelHint='']
 */
export async function scanFileIncrementalAsync(filePath, startOffset = 0, lastModelHint = '') {
  const result = {
    newOffset: startOffset,
    truncated: false,
    lastModel: lastModelHint || '',
    usageRecords: [],
    rateLimits: [],
    linesProcessed: 0,
  };

  let handle;
  try {
    handle = await fs.promises.open(filePath, 'r');
    const stat = await handle.stat();
    const size = stat.size;

    let offset = Number.isFinite(startOffset) && startOffset >= 0 ? Math.floor(startOffset) : 0;
    if (size < offset) {
      offset = 0;
      result.newOffset = 0;
      result.truncated = true;
    }
    if (size === offset) {
      return result;
    }

    const defaultConvId = extractConversationId(filePath);
    const ctx = {
      defaultSessionHash: hashSessionId(defaultConvId),
      fallbackDate: stat.mtime,
      lastModel: lastModelHint || '',
      result,
    };

    const readBuf = Buffer.allocUnsafe(Math.min(ASYNC_READ_CHUNK_BYTES, Math.max(4096, size - offset)));
    let readPos = offset;
    let carry = Buffer.alloc(0);
    let linesSinceYield = 0;

    while (readPos < size) {
      const want = Math.min(readBuf.length, size - readPos);
      const { bytesRead } = await handle.read(readBuf, 0, want, readPos);
      if (bytesRead <= 0) break;
      readPos += bytesRead;

      const slice = readBuf.subarray(0, bytesRead);
      const combined = carry.length > 0 ? Buffer.concat([carry, slice]) : slice;

      let cursor = 0;
      while (cursor < combined.length) {
        const nlIdx = combined.indexOf(0x0a, cursor);
        if (nlIdx === -1) break;
        const lineEnd = nlIdx + 1;
        const lineBuf = combined.subarray(cursor, lineEnd);
        const trimmed = lineBuf.toString('utf8').trim();

        offset += lineBuf.length;
        cursor = lineEnd;
        result.linesProcessed += 1;
        processTranscriptLine(trimmed, ctx);

        linesSinceYield += 1;
        if (linesSinceYield >= ASYNC_YIELD_LINE_BATCH) {
          linesSinceYield = 0;
          await yieldEventLoop();
        }
      }

      carry = cursor < combined.length ? Buffer.from(combined.subarray(cursor)) : Buffer.alloc(0);
      if (readPos < size) {
        linesSinceYield = 0;
        await yieldEventLoop();
      }
    }

    // 处理末尾无换行符的残行：仅当本身为合法完整 JSON 时解析并推进偏移
    if (carry.length > 0) {
      const trimmed = carry.toString('utf8').trim();
      if (trimmed) {
        let validTail = false;
        try {
          JSON.parse(trimmed);
          validTail = true;
        } catch {
          validTail = false;
        }
        if (validTail) {
          offset += carry.length;
          result.linesProcessed += 1;
          processTranscriptLine(trimmed, ctx);
        }
      }
    }

    result.newOffset = offset;
    result.lastModel = ctx.lastModel;
    return result;
  } finally {
    if (handle) {
      try {
        await handle.close();
      } catch {
        // 忽略关闭异常
      }
    }
  }
}

/**
 * 仅在内存中将错误信息分类为固定脱敏标签，绝不保留或返回任何原始错误正文。
 */
export function classifyRateLimit(errorCode, errField, content) {
  const parts = [];
  if (errorCode != null) {
    parts.push(typeof errorCode === 'object' ? JSON.stringify(errorCode) : String(errorCode));
  }
  if (errField != null) {
    parts.push(typeof errField === 'object' ? JSON.stringify(errField) : String(errField));
  }
  if (typeof content === 'string' && content.length > 0) {
    parts.push(content.length > 2048 ? content.slice(0, 2048) : content);
  }
  const haystack = parts.join(' ').toLowerCase();
  if (!haystack) {
    return { category: '', inferredPool: POOL_UNKNOWN, matched: false };
  }

  let category = '';
  if (haystack.includes('resource_exhausted')) {
    category = 'resource_exhausted';
  } else if (haystack.includes('429')) {
    category = 'http_429';
  } else if (haystack.includes('limit exceeded')) {
    category = 'limit_exceeded';
  } else if (haystack.includes('rate limit') || haystack.includes('rate_limit')) {
    category = 'rate_limit';
  } else if (haystack.includes('quota')) {
    category = 'quota_exceeded';
  } else {
    return { category: '', inferredPool: POOL_UNKNOWN, matched: false };
  }

  return {
    category,
    inferredPool: inferPool(haystack),
    matched: true,
  };
}

/**
 * 统一将时间戳转为 UTC RFC3339（无小数秒，与 Go time.RFC3339 一致）。
 * @param {string} raw
 * @param {Date} [fallback]
 * @returns {string}
 */
export function normalizeTimestamp(raw, fallback) {
  const s = typeof raw === 'string' ? raw.trim() : '';
  if (s) {
    const candidate = /^\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}$/.test(s)
      ? s.replace(/\s+/, 'T') + 'Z'
      : s;
    const ms = Date.parse(candidate);
    if (!Number.isNaN(ms)) {
      return toRFC3339Seconds(new Date(ms));
    }
  }
  if (fallback instanceof Date && !Number.isNaN(fallback.getTime())) {
    return toRFC3339Seconds(fallback);
  }
  return toRFC3339Seconds(new Date());
}

function toRFC3339Seconds(d) {
  return d.toISOString().replace(/\.\d{3}Z$/, 'Z');
}

function toNonNegInt(v) {
  const n = Number(v);
  if (!Number.isFinite(n) || n <= 0) return 0;
  return Math.floor(n);
}
