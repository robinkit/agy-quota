// 轻量 Orca 测试桩，仅用于在无 Orca 运行时的 CI Runner 上执行 plugins/orca/src/*.test.ts。
import assert from 'node:assert/strict'
import test from 'node:test'

export { assert, test }

export function mockHost(options = {}) {
  const capabilities = new Set(Array.isArray(options.capabilities) ? options.capabilities : [])
  const settings = { ...(options.settings || {}) }
  const storage = { ...(options.storage || {}) }
  const listeners = new Set()
  const hostCalls = []

  return {
    capabilities,
    settings,
    storage,
    listeners,
    hostCalls,
    data() {
      return {
        settings: { ...settings },
        storage: { ...storage }
      }
    }
  }
}

export async function mountWorker(mod, options = {}) {
  const host = options.host || mockHost()
  const panelHandlers = new Map()
  const commands = new Map()
  const postedEvents = []

  const orca = {
    settings: {
      async get() {
        return { ...host.settings }
      },
      async set(key, value) {
        host.settings[key] = value
        for (const fn of host.listeners) {
          fn({ key, value })
        }
      },
      onDidChange(listener) {
        host.listeners.add(listener)
        return {
          dispose() {
            host.listeners.delete(listener)
          }
        }
      }
    },
    storage: {
      async get(key) {
        return Object.prototype.hasOwnProperty.call(host.storage, key) ? host.storage[key] : undefined
      },
      async set(key, value) {
        host.storage[key] = value
      },
      async delete(key) {
        delete host.storage[key]
      }
    },
    panels: {
      handle(method, handler) {
        panelHandlers.set(method, handler)
        return {
          dispose() {
            panelHandlers.delete(method)
          }
        }
      },
      post(channel, payload) {
        postedEvents.push({ channel, payload })
      }
    },
    commands: {
      register(id, handler) {
        commands.set(id, handler)
        return {
          dispose() {
            commands.delete(id)
          }
        }
      }
    },
    host: {
      has(method) {
        return method === 'statusBar.update'
      },
      async call(method, payload) {
        host.hostCalls.push({ method, payload })
        return null
      }
    },
    log() {}
  }

  if (typeof mod?.default === 'function') {
    await mod.default(orca)
  }

  return {
    async request(method, input) {
      const handler = panelHandlers.get(method)
      if (!handler) {
        throw new Error(`No handler registered for ${method}`)
      }
      return handler(input)
    },
    async deactivate() {
      if (typeof mod?.deactivate === 'function') {
        await mod.deactivate()
      }
    }
  }
}
