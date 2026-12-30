import type {
  Account,
  AccountInput,
  AdminAuditPage,
  AdminAuditQuery,
  CallLog,
  ItemsResult,
  LogQuery,
  PageResult,
  Permission,
  RoleDescription,
  RoleKey,
  Service,
  ServiceInput,
  Session,
  System,
  SystemInput,
} from './types'
import { toast } from './toast'

export class ApiError extends Error {
  readonly status: number

  constructor(message: string, status: number) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

const API_BASE = ((import.meta as ImportMeta & { env?: Record<string, string | undefined> }).env?.VITE_API_BASE ?? '').replace(/\/$/, '')
const TOKEN_STORAGE_KEY = 'openesb.session'

/** The session token is kept in local storage so a reload keeps the user signed in. */
let authToken = readStoredToken()

function readStoredToken(): string {
  try {
    return window.localStorage.getItem(TOKEN_STORAGE_KEY) ?? ''
  } catch {
    return ''
  }
}

function storeToken(token: string): void {
  authToken = token
  try {
    if (token) window.localStorage.setItem(TOKEN_STORAGE_KEY, token)
    else window.localStorage.removeItem(TOKEN_STORAGE_KEY)
  } catch {
    // A browser that refuses storage still works for the current session.
  }
}

export function currentToken(): string {
  return authToken
}

export function clearToken(): void {
  storeToken('')
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const controller = new AbortController()
  const timeout = window.setTimeout(() => controller.abort(), 30_000)
  let response: Response
  let text: string
  try {
    const headers: Record<string, string> = {
      Accept: 'application/json',
      ...(init.body ? { 'Content-Type': 'application/json' } : {}),
      ...(init.headers as Record<string, string> | undefined),
    }
    if (authToken) headers.Authorization = `Bearer ${authToken}`
    response = await fetch(`${API_BASE}${path}`, { ...init, signal: controller.signal, headers })
    text = await response.text()
  } catch (error) {
    const message = error instanceof DOMException && error.name === 'AbortError'
      ? '请求超时，请稍后重试'
      : `网络请求失败：${error instanceof Error ? error.message : '未知错误'}`
    toast.error(message)
    throw new ApiError(message, 0)
  } finally {
    window.clearTimeout(timeout)
  }

  let payload: unknown
  if (text) {
    try {
      payload = JSON.parse(text)
    } catch {
      payload = text
    }
  }
  if (!response.ok) {
    const message = typeof payload === 'object' && payload !== null && 'message' in payload
      ? String(payload.message)
      : typeof payload === 'string' && payload
        ? payload
        : `请求失败（HTTP ${response.status}）`
    // A rejected session token must not keep the console in a broken state.
    if (response.status === 401 && authToken) clearToken()
    toast.error(message)
    throw new ApiError(message, response.status)
  }
  return payload as T
}

const json = (method: string, body?: unknown): RequestInit => ({
  method,
  ...(body === undefined ? {} : { body: JSON.stringify(body) }),
})

export const api = {
  async login(username: string, password: string): Promise<Session> {
    const session = await request<Session>('/api/auth/login', json('POST', { username, password }))
    storeToken(session.token ?? '')
    return session
  },
  async logout(): Promise<void> {
    try {
      await request<void>('/api/auth/logout', json('POST'))
    } finally {
      clearToken()
    }
  },
  session(): Promise<Session> {
    return request<Session>('/api/auth/session')
  },
  async roles(): Promise<RoleDescription[]> {
    return (await request<ItemsResult<RoleDescription>>('/api/auth/roles')).items
  },
  async accounts(): Promise<Account[]> {
    return (await request<ItemsResult<Account>>('/api/accounts')).items
  },
  createAccount(input: AccountInput): Promise<Account> {
    return request('/api/accounts', json('POST', input))
  },
  updateAccount(id: number, input: AccountInput): Promise<Account> {
    return request(`/api/accounts/${id}`, json('PUT', input))
  },
  deleteAccount(id: number): Promise<void> {
    return request(`/api/accounts/${id}`, json('DELETE'))
  },
  async systems(): Promise<System[]> {
    return (await request<ItemsResult<System>>('/api/systems')).items
  },
  createSystem(input: SystemInput): Promise<System> {
    return request('/api/systems', json('POST', input))
  },
  updateSystem(id: number, input: SystemInput): Promise<System> {
    return request(`/api/systems/${id}`, json('PUT', input))
  },
  deleteSystem(id: number): Promise<void> {
    return request(`/api/systems/${id}`, json('DELETE'))
  },
  async services(systemId?: number): Promise<Service[]> {
    const query = systemId === undefined ? '' : `?system_id=${encodeURIComponent(systemId)}`
    return (await request<ItemsResult<Service>>(`/api/services${query}`)).items
  },
  createService(input: ServiceInput): Promise<Service> {
    return request('/api/services', json('POST', input))
  },
  updateService(id: number, input: ServiceInput): Promise<Service> {
    return request(`/api/services/${id}`, json('PUT', input))
  },
  deleteService(id: number): Promise<void> {
    return request(`/api/services/${id}`, json('DELETE'))
  },
  logs(query: LogQuery): Promise<PageResult<CallLog>> {
    const params = new URLSearchParams()
    for (const [key, value] of Object.entries(query)) {
      if (value !== undefined && value !== '') params.set(key, String(value))
    }
    return request(`/api/logs?${params.toString()}`)
  },
  adminAudit(query: AdminAuditQuery): Promise<AdminAuditPage> {
    const params = new URLSearchParams()
    for (const [key, value] of Object.entries(query)) {
      if (value !== undefined && value !== '') params.set(key, String(value))
    }
    return request(`/api/admin-audit?${params.toString()}`)
  },
  log(id: number): Promise<CallLog> {
    return request(`/api/logs/${id}`)
  },
  retry(id: number): Promise<CallLog> {
    return request(`/api/logs/${id}/retry`, json('POST'))
  },
}

export type { Account, AccountInput, Permission, RoleKey, Session }
