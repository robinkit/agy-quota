/**
 * 跨端逐字节一致的匿名机器指纹计算（与 Go agent 及 Orca 插件严格对齐）。
 * 仅对归一化后的四元组计算单向 SHA-256 前 16 位十六进制，绝不上传任何明文主机名、用户名或目录路径。
 */

import crypto from 'node:crypto';
import os from 'node:os';

/**
 * 将平台标识统一映射为 Go 风格标准 OS 名称（win32 -> windows）。
 * @param {string} osName
 * @returns {string}
 */
export function normalizeDeviceOS(osName) {
  const s = String(osName ?? '').trim().toLowerCase();
  if (s === 'win32') return 'windows';
  return s;
}

/**
 * 将架构标识统一映射为 Go 风格标准架构名称（x64 -> amd64，ia32 -> 386）。
 * @param {string} arch
 * @returns {string}
 */
export function normalizeDeviceArch(arch) {
  const s = String(arch ?? '').trim().toLowerCase();
  if (s === 'x64') return 'amd64';
  if (s === 'ia32') return '386';
  return s;
}

/**
 * 归一化用户主目录路径（统一正斜杠、去除末尾多余斜杠并转小写）。
 * @param {string} homeDir
 * @returns {string}
 */
export function normalizeDeviceHome(homeDir) {
  return String(homeDir ?? '')
    .trim()
    .replace(/\\/g, '/')
    .replace(/\/+$/, '')
    .toLowerCase();
}

/**
 * 基于归一化四元组计算 16 位小写十六进制匿名机器指纹。
 * @param {string} hostname
 * @param {string} osName
 * @param {string} arch
 * @param {string} homeDir
 * @returns {string}
 */
export function computeDeviceIDFromParts(hostname, osName, arch, homeDir) {
  const normHost = String(hostname ?? '').trim().toLowerCase();
  const stdOS = normalizeDeviceOS(osName);
  const stdArch = normalizeDeviceArch(arch);
  const normHome = normalizeDeviceHome(homeDir);
  const raw = `${normHost}|${stdOS}|${stdArch}|${normHome}`;
  return crypto.createHash('sha256').update(raw, 'utf8').digest('hex').slice(0, 16);
}

/**
 * 读取当前本机信息并计算 16 位匿名 device_id。
 * @returns {string}
 */
export function computeDeviceID() {
  let host = '';
  let home = '';
  try {
    host = os.hostname();
  } catch {
    host = '';
  }
  try {
    home = os.homedir();
  } catch {
    home = '';
  }
  return computeDeviceIDFromParts(host, process.platform, process.arch, home);
}
