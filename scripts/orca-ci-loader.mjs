// Node ESM 解析钩子：在 CI 中将 `orca/testing` 映射至本地兼容桩，并补全相对 TS 导入后缀。
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const SHIM_URL = new URL('./orca-testing-shim.mjs', import.meta.url).href

export async function resolve(specifier, context, nextResolve) {
  if (specifier === 'orca/testing') {
    return { url: SHIM_URL, shortCircuit: true }
  }

  if (
    (specifier.startsWith('./') || specifier.startsWith('../')) &&
    context.parentURL &&
    context.parentURL.startsWith('file:') &&
    !path.extname(specifier)
  ) {
    const parentDir = path.dirname(fileURLToPath(context.parentURL))
    const tsCandidate = path.resolve(parentDir, `${specifier}.ts`)
    if (fs.existsSync(tsCandidate)) {
      return { url: pathToFileURL(tsCandidate).href, shortCircuit: true }
    }
  }

  return nextResolve(specifier, context)
}
