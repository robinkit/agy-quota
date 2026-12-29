// 注册 Orca CI ESM 解析钩子，配合 `node --experimental-strip-types --import ./scripts/orca-ci-register.mjs --test` 使用。
import { register } from 'node:module'

register('./orca-ci-loader.mjs', import.meta.url)
