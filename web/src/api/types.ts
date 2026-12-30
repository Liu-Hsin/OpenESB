export interface System {
  id: number
  system_code: string
  description: string
  enabled: boolean
  created_at: number
  updated_at: number
}

export interface SystemInput {
  system_code: string
  description: string
  enabled: boolean
}

/** Downstream authentication types the bus can apply. */
export type AuthType = 'none' | 'bearer' | 'basic' | 'api_key' | 'custom_header'

export interface Service {
  id: number
  system_id: number
  service_id: string
  service_name: string
  description: string
  target_url: string
  http_method: string
  timeout_ms: number
  transform_rule_json: string
  pass_through_headers: string[]
  auth_type: AuthType
  auth_username: string
  auth_header_name: string
  auth_credential_set: boolean
  auth_credential_mask: string
  enabled: boolean
  allow_private_target: boolean
  created_at: number
  updated_at: number
}

export interface ServiceInput {
  system_id: number
  service_id: string
  service_name: string
  description: string
  target_url: string
  http_method: string
  timeout_ms: number
  transform_rule_json: string
  pass_through_headers: string[]
  auth_type: AuthType
  auth_username: string
  auth_header_name: string
  /** Write-only. Leave empty to keep the stored credential unchanged. */
  auth_credential: string
  enabled: boolean
  allow_private_target: boolean
}

export type EsbStatus = 'OK' | 'REJECTED' | 'UPSTREAM_ERROR' | 'TIMEOUT'

export interface CallLog {
  id: number
  request_id: string
  system_code: string
  service_id: string
  src_path: string
  target_url: string
  http_method: string
  req_headers_json: Record<string, string>
  req_params_json: Record<string, string[]>
  req_body: string
  resp_headers_json: Record<string, string> | null
  resp_body: string
  resp_status: number
  esb_status: EsbStatus
  duration_ms: number
  error_msg: string
  retry_of_request_id: string | null
  attempt_no: number
  created_at: number | string
}

export interface LogQuery {
  start_time?: number
  end_time?: number
  system_code?: string
  service_id?: string
  request_id?: string
  esb_status?: EsbStatus
  page: number
  page_size: number
}

export interface PageResult<T> {
  items: T[]
  total: number
}

export interface AdminAuditEntry {
  id: number
  actor: string
  role: string
  action: string
  target_type: string
  target_id: string
  detail: string
  created_at: number
}

export interface AdminAuditQuery {
  page: number
  page_size: number
  actor?: string
  action?: string
  target_type?: string
  start_time?: number
  end_time?: number
  keyword?: string
}

export interface AdminAuditPage {
  items: AdminAuditEntry[]
  total: number
  page: number
  page_size: number
}

export interface ItemsResult<T> {
  items: T[]
}

/** Permission keys granted by a role. */
export type Permission =
  | 'logs:read'
  | 'logs:retry'
  | 'systems:read'
  | 'systems:write'
  | 'services:read'
  | 'services:write'
  | 'accounts:read'
  | 'accounts:write'

export type RoleKey = 'admin' | 'operator' | 'viewer'

export interface RoleDescription {
  key: RoleKey
  label: string
  permissions: Permission[]
}

export interface Account {
  id: number
  username: string
  display_name: string
  role: RoleKey
  role_label: string
  enabled: boolean
  created_at: number
  updated_at: number
}

export interface AccountInput {
  username: string
  display_name: string
  role: RoleKey
  enabled: boolean
  /** Write-only. Leave empty to keep the stored password unchanged. */
  password: string
}

export interface Session {
  authenticated: boolean
  username: string
  display_name: string
  role: RoleKey
  role_label: string
  permissions: Permission[]
  token?: string
  expires_at?: number
}
