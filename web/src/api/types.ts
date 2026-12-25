export interface System {
  id: number
  system_code: string
  system_name: string
  description: string
  enabled: boolean
  created_at: number
  updated_at: number
}

export interface SystemInput {
  system_code: string
  system_name: string
  description: string
  enabled: boolean
}

export interface Service {
  id: number
  system_id: number
  service_id: string
  service_name: string
  target_url: string
  http_method: string
  timeout_ms: number
  transform_rule_json: string
  enabled: boolean
  allow_private_target: boolean
  created_at: number
  updated_at: number
}

export type ServiceInput = Omit<Service, 'id' | 'created_at' | 'updated_at'>

export type EsbStatus = 'OK' | 'REJECTED' | 'UPSTREAM_ERROR' | 'TIMEOUT'

export interface CallLog {
  id: number
  request_id: string
  system_name: string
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
  system_name?: string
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

export interface ItemsResult<T> {
  items: T[]
}
