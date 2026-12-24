/**
 * agy-quota Magpie 页面插件主入口（kind: page）。
 * - 作为 Magpie 插件由 plugin-host 常驻拉起，自动响应 options 变更热重启
 * - 也支持 `node index.mjs` 独立启动调试与验证
 */

import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { Collector } from './src/collector.mjs';
import { DEFAULT_PORT, resolveStoragePaths } from './src/config.mjs';
import { startHttpServer } from './src/http-server.mjs';

let activeInstance = null;

/**
 * 启动 AGY Quota 本地微服务器与后台只读采集器。
 * @param {Record<string, any>} [input]
 * @param {Record<string, any>} [options]
 */
export async function startPluginServer(input = {}, options = {}) {
  // 同进程热重载时先释放旧实例，确保端口可立刻重用
  if (activeInstance) {
    try {
      await activeInstance.stop();
    } catch {
      // 忽略关闭旧实例异常
    }
    activeInstance = null;
  }

  const paths = resolveStoragePaths(input, options);
  const rawPort = options.port ?? process.env.PORT ?? DEFAULT_PORT;
  const port = Number.isFinite(Number(rawPort)) ? Number(rawPort) : DEFAULT_PORT;

  const collector = new Collector({
    configPath: paths.configPath,
    statePath: paths.statePath,
    options,
    defaultRoots: options.defaultRoots,
    appStoragePath: options.appStoragePath,
    useUTCLogs: options.useUTCLogs,
    fetchImpl: options.fetchImpl,
    nowFn: options.nowFn,
    officialQuotaRunner: options.officialQuotaRunner,
    officialQuotaIntervalMs: options.officialQuotaIntervalMs,
  });

  const httpHandle = await startHttpServer(collector, {
    host: options.host || '127.0.0.1',
    port,
    maxBindRetries: options.maxBindRetries,
    retryBaseMs: options.retryBaseMs,
    openExternalUrl: options.openExternalUrl,
  });

  if (options.disableBackground !== true) {
    collector.startBackground();
  }

  let closed = false;
  const stop = async () => {
    if (closed) return;
    closed = true;
    collector.stopBackground();
    await httpHandle.close();
    if (activeInstance === instance) {
      activeInstance = null;
    }
  };

  const instance = {
    id: 'agy-quota',
    port: httpHandle.port,
    url: httpHandle.url,
    authToken: httpHandle.authToken,
    collector,
    paths,
    stop,
    close: stop,
    dispose: stop,
  };

  activeInstance = instance;
  return instance;
}

const plugin = {
  id: 'agy-quota',
  async server(input = {}, options = {}) {
    return startPluginServer(input, options);
  },
};

export default plugin;

// 支持 `node index.mjs` 独立运行调试（不打印任何 Token 或拼车码明文）
const isDirectRun =
  typeof process !== 'undefined' &&
  Array.isArray(process.argv) &&
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);

if (isDirectRun) {
  const cliOptions = {
    port: process.env.PORT !== undefined ? Number(process.env.PORT) : DEFAULT_PORT,
    dataDir: process.env.AGY_QUOTA_MAGPIE_DATA_DIR || undefined,
    serverUrl: process.env.AGY_QUOTA_SERVER_URL || undefined,
    carpoolCode: process.env.AGY_QUOTA_CARPOOL_CODE || undefined,
    email: process.env.AGY_QUOTA_EMAIL || undefined,
    syncIntervalSec: process.env.AGY_QUOTA_SYNC_INTERVAL_SEC
      ? Number(process.env.AGY_QUOTA_SYNC_INTERVAL_SEC)
      : undefined,
    paused:
      process.env.AGY_QUOTA_PAUSED !== undefined
        ? process.env.AGY_QUOTA_PAUSED === '1' || process.env.AGY_QUOTA_PAUSED === 'true'
        : undefined,
  };

  startPluginServer({}, cliOptions)
    .then((inst) => {
      console.log(`[agy-quota-magpie] 已启动本地服务：${inst.url}`);
      const shutdown = async () => {
        await inst.stop();
        process.exit(0);
      };
      process.once('SIGINT', shutdown);
      process.once('SIGTERM', shutdown);
    })
    .catch((err) => {
      console.error(`[agy-quota-magpie] 启动失败: ${err?.message || err}`);
      process.exit(1);
    });
}
