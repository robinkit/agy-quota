// 零外部依赖的 agy-quota 服务端 HTTP 客户端（支持注入式 Mock Transport 便于单测）。
import http from 'node:http'
import https from 'node:https'
import type {
  DashboardPool,
  DashboardResponse,
  DashboardWindow,
  MemberTelegramBindToken,
  MemberTelegramPrefsInput,
  MemberTelegramStatus,
  OfficialQuotaWire,
  UsageRecordWire
} from './protocol'

const MAX_RESPONSE_BYTES = 2 * 1024 * 1024
const DEFAULT_TIMEOUT_MS = 15_000

export interface HttpRequestSpec {
  method: 'GET' | 'POST' | 'PUT' | 'DELETE'
  url: string
  headers?: Record<string, string>
  body?: string
  timeoutMs?: number
}

export interface HttpResponseData {
  status: number
  body: string
}

export type HttpTransport = (req: HttpRequestSpec) => Promise<HttpResponseData>

export class ApiError extends Error {
  readonly status: number
  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

export interface JoinCarpoolResponse {
  carpool: {
    id: number
    name: string
    code_hint?: string
    strict_account_match: boolean
  }
  member: {
    id: number
    email: string
    name: string
    role: string
  }
  device_token: string
  reclaimed: boolean
}

export interface AgentConfigResponse {
  carpool_id: number
  carpool_name: string
  member_name: string
  member_email: string
  member_role: string
  bound_accounts: string[]
  bound_accounts_raw: string
  bound_accounts_configured: boolean
  strict_account_match: boolean
  updated_at: string
}

export interface IngestPayload {
  agent_version: string
  agent_os: string
  device_id?: string
  usage: UsageRecordWire[]
  official_quotas?: OfficialQuotaWire[]
  detected_account_match?: boolean
  matched_account_mask?: string
  filtered_count: number
  paused: boolean
}

export interface IngestResponse {
  ok: boolean
  carpool_name: string
  member_name: string
  member_email: string
  usage_inserted: number
  agent_config?: {
    member_email: string
    bound_accounts: string[]
    bound_accounts_configured: boolean
    strict_account_match: boolean
    updated_at: string
  }
}

/** 基于 node:http / node:https 的默认请求实现（含超时与响应体大小上限保护）。 */
export const defaultHttpTransport: HttpTransport = (reqSpec) => {
  return new Promise<HttpResponseData>((resolve, reject) => {
    let parsed: URL
    try {
      parsed = new URL(reqSpec.url)
    } catch {
      reject(new ApiError(400, `服务端地址格式无效：${reqSpec.url}`))
      return
    }

    const isHttps = parsed.protocol === 'https:'
    if (!isHttps && parsed.protocol !== 'http:') {
      reject(new ApiError(400, `不支持的协议：${parsed.protocol}`))
      return
    }

    const headers: Record<string, string | number> = {
      Accept: 'application/json',
      ...(reqSpec.headers ?? {})
    }
    const bodyBuf = reqSpec.body ? Buffer.from(reqSpec.body, 'utf8') : null
    if (bodyBuf) {
      headers['Content-Type'] = 'application/json; charset=utf-8'
      headers['Content-Length'] = bodyBuf.length
    }

    const mod = isHttps ? https : http
    const timeoutMs = reqSpec.timeoutMs ?? DEFAULT_TIMEOUT_MS
    let settled = false

    const finish = (fn: () => void) => {
      if (settled) return
      settled = true
      fn()
    }

    const req = mod.request(
      {
        protocol: parsed.protocol,
        hostname: parsed.hostname,
        port: parsed.port || (isHttps ? 443 : 80),
        path: `${parsed.pathname}${parsed.search}`,
        method: reqSpec.method,
        headers,
        timeout: timeoutMs
      },
      (res) => {
        const chunks: Uint8Array[] = []
        let totalBytes = 0
        res.on('data', (chunk) => {
          const buf = typeof chunk === 'string' ? Buffer.from(chunk, 'utf8') : chunk
          totalBytes += buf.length
          if (totalBytes > MAX_RESPONSE_BYTES) {
            res.destroy()
            finish(() => reject(new ApiError(502, '服务端响应体超过 2 MiB 上限')))
            return
          }
          chunks.push(buf)
        })
        res.on('end', () => {
          const text = Buffer.concat(chunks, totalBytes).toString('utf8')
          finish(() => resolve({ status: res.statusCode ?? 0, body: text }))
        })
        res.on('error', (err) => {
          finish(() => reject(new ApiError(0, `网络读取失败：${err.message}`)))
        })
      }
    )

    req.setTimeout(timeoutMs, () => {
      req.destroy()
      finish(() => reject(new ApiError(0, `请求超时（>${Math.round(timeoutMs / 1000)}s）`)))
    })
    req.on('error', (err) => {
      finish(() => reject(new ApiError(0, `连接服务端失败：${err.message}`)))
    })
    if (bodyBuf) {
      req.write(bodyBuf)
    }
    req.end()
  })
}

function parseJsonOrError<T>(resp: HttpResponseData, fallbackErr: string): T {
  let parsed: Record<string, unknown> | null = null
  if (resp.body.trim()) {
    try {
      parsed = JSON.parse(resp.body) as Record<string, unknown>
    } catch {
      parsed = null
    }
  }

  if (resp.status < 200 || resp.status >= 300) {
    const serverMsg = parsed && typeof parsed.error === 'string' ? parsed.error.trim() : ''
    throw new ApiError(
      resp.status,
      serverMsg || `${fallbackErr}（HTTP ${resp.status || '网络错误'}）`
    )
  }
  if (!parsed) {
    throw new ApiError(502, `${fallbackErr}：服务端返回非 JSON 响应`)
  }
  return parsed as unknown as T
}

/** 封装 agy-quota v0.4.1+ 服务端全部交互接口。 */
export class QuotaApiClient {
  private readonly transport: HttpTransport

  constructor(transport: HttpTransport = defaultHttpTransport) {
    this.transport = transport
  }

  /** 通过 3 参数（服务端地址 + 拼车码 + 成员邮箱）静默换取独立 device_token。 */
  async joinCarpool(
    serverUrl: string,
    code: string,
    email: string,
    deviceId?: string
  ): Promise<JoinCarpoolResponse> {
    const bodyObj: Record<string, string> = {
      code,
      email,
      client: 'orca-plugin',
      client_type: 'orca'
    }
    if (deviceId && deviceId.trim()) {
      bodyObj.device_id = deviceId.trim()
    }
    const resp = await this.transport({
      method: 'POST',
      url: `${serverUrl}/api/carpool/join`,
      body: JSON.stringify(bodyObj)
    })
    const data = parseJsonOrError<JoinCarpoolResponse>(resp, '自动上车失败')
    if (!data.device_token || !data.device_token.trim()) {
      throw new ApiError(502, '服务端未返回有效的 device_token')
    }
    return data
  }

  /** 拉取服务端车队过滤开关与成员备注信息。 */
  async fetchAgentConfig(serverUrl: string, token: string): Promise<AgentConfigResponse> {
    const resp = await this.transport({
      method: 'GET',
      url: `${serverUrl}/api/agent/config`,
      headers: { Authorization: `Bearer ${token}` }
    })
    return parseJsonOrError<AgentConfigResponse>(resp, '拉取车队配置失败')
  }

  /** 批量幂等上报脱敏后的用量记录、官方配额快照与心跳状态。 */
  async postIngest(
    serverUrl: string,
    token: string,
    payload: IngestPayload
  ): Promise<IngestResponse> {
    const resp = await this.transport({
      method: 'POST',
      url: `${serverUrl}/api/ingest`,
      headers: { Authorization: `Bearer ${token}` },
      body: JSON.stringify(payload)
    })
    return parseJsonOrError<IngestResponse>(resp, '上报配额数据失败')
  }

  /** 拉取服务端全队配额看板（使用 Bearer device_token 鉴权）。 */
  async fetchDashboard(
    serverUrl: string,
    token: string,
    window: DashboardWindow,
    pool: DashboardPool
  ): Promise<DashboardResponse> {
    const qs = `window=${encodeURIComponent(window)}&pool=${encodeURIComponent(pool)}`
    const resp = await this.transport({
      method: 'GET',
      url: `${serverUrl}/api/dashboard?${qs}`,
      headers: { Authorization: `Bearer ${token}` }
    })
    return parseJsonOrError<DashboardResponse>(resp, '加载全队看板失败')
  }

  async getMemberTelegram(serverUrl: string, token: string): Promise<MemberTelegramStatus> {
    const resp = await this.transport({
      method: 'GET',
      url: `${serverUrl}/api/member/telegram`,
      headers: { Authorization: `Bearer ${token}` }
    })
    return parseJsonOrError<MemberTelegramStatus>(resp, '读取个人 Telegram 状态失败')
  }

  async createMemberTelegramBindToken(
    serverUrl: string,
    token: string
  ): Promise<MemberTelegramBindToken> {
    const resp = await this.transport({
      method: 'POST',
      url: `${serverUrl}/api/member/telegram/bind-token`,
      headers: { Authorization: `Bearer ${token}` },
      body: '{}'
    })
    return parseJsonOrError<MemberTelegramBindToken>(resp, '生成 Telegram 绑定码失败')
  }

  async updateMemberTelegramPrefs(
    serverUrl: string,
    token: string,
    prefs: MemberTelegramPrefsInput
  ): Promise<MemberTelegramStatus> {
    const resp = await this.transport({
      method: 'PUT',
      url: `${serverUrl}/api/member/telegram/prefs`,
      headers: { Authorization: `Bearer ${token}` },
      body: JSON.stringify(prefs)
    })
    return parseJsonOrError<MemberTelegramStatus>(resp, '更新个人 Telegram 偏好失败')
  }

  async unbindMemberTelegram(serverUrl: string, token: string): Promise<{ ok: boolean; bound: boolean }> {
    const resp = await this.transport({
      method: 'DELETE',
      url: `${serverUrl}/api/member/telegram`,
      headers: { Authorization: `Bearer ${token}` }
    })
    return parseJsonOrError<{ ok: boolean; bound: boolean }>(resp, '解绑个人 Telegram 失败')
  }
}
