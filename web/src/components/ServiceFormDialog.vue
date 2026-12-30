<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import type { AuthType, Service, ServiceInput, System } from '../api/types'

const props = defineProps<{ modelValue: boolean; service: Service | null; systems: System[] }>()
const emit = defineEmits<{ close: []; save: [input: ServiceInput] }>()
const busy = ref(false)
const urlError = ref('')
const ssrfWarning = ref('')
const jsonError = ref('')
const timeoutError = ref('')
const authError = ref('')
const headerError = ref('')
const form = reactive<ServiceInput>({
  system_id: 0, service_id: '', service_name: '', description: '', target_url: '',
  http_method: 'POST', timeout_ms: 10000, transform_rule_json: '',
  pass_through_headers: [], auth_type: 'none', auth_username: '', auth_header_name: '',
  auth_credential: '', enabled: true, allow_private_target: false,
})
const headerInput = ref('')

const authTypes: { value: AuthType; label: string }[] = [
  { value: 'none', label: '无鉴权' },
  { value: 'bearer', label: 'Bearer Token' },
  { value: 'basic', label: 'Basic 账号密码' },
  { value: 'api_key', label: 'API Key' },
  { value: 'custom_header', label: '自定义请求头' },
]

const needsCredential = computed(() => form.auth_type !== 'none')
const needsUsername = computed(() => form.auth_type === 'basic')
const needsHeaderName = computed(() => form.auth_type === 'api_key' || form.auth_type === 'custom_header')
const credentialHint = computed(() => {
  if (!props.service) return '凭据仅写不回显，保存后不再明文展示。'
  if (!props.service.auth_credential_set) return '尚未配置凭据，留空表示不修改。'
  return `已配置凭据（${props.service.auth_credential_mask || '********'}），留空表示保持不变。`
})

const curlExample = computed(() => {
  const system = props.systems.find((item) => item.id === form.system_id)
  const url = `${window.location.origin}/Esb/Service/${system?.system_code ?? '{系统标识}'}`
  return `curl -X ${form.http_method} '${url}' \\\n  -H 'X-ESB-System-Name: ${system?.system_code ?? '<系统标识>'}' \\\n  -H 'X-ESB-Request-Id: <unique-request-id>' \\\n  -H 'X-ESB-Service-Id: ${form.service_id || '<service_id>'}' \\\n  -H 'Content-Type: application/json' \\\n  -d '{}'`
})

watch(() => [props.modelValue, props.service, props.systems] as const, ([open, service, systems]) => {
  if (!open) return
  Object.assign(form, service
    ? {
        system_id: service.system_id, service_id: service.service_id, service_name: service.service_name,
        description: service.description, target_url: service.target_url, http_method: service.http_method,
        timeout_ms: service.timeout_ms, transform_rule_json: service.transform_rule_json,
        pass_through_headers: [...(service.pass_through_headers ?? [])],
        auth_type: service.auth_type || 'none', auth_username: service.auth_username,
        auth_header_name: service.auth_header_name, auth_credential: '',
        enabled: service.enabled, allow_private_target: service.allow_private_target,
      }
    : {
        system_id: systems[0]?.id ?? 0, service_id: '', service_name: '', description: '',
        target_url: '', http_method: 'POST', timeout_ms: 10000, transform_rule_json: '',
        pass_through_headers: [], auth_type: 'none', auth_username: '', auth_header_name: '',
        auth_credential: '', enabled: true, allow_private_target: false,
      })
  headerInput.value = ''
  busy.value = false
  urlError.value = ''
  jsonError.value = ''
  authError.value = ''
  headerError.value = ''
}, { immediate: true })

function addHeader(): void {
  const trimmed = headerInput.value.trim()
  if (!trimmed) return
  if (!/^[A-Za-z0-9!#$%&'*+.^_`|~-]+$/.test(trimmed)) {
    headerError.value = '请求头名称只能包含字母、数字与常见符号'
    return
  }
  if (/^x-esb-/i.test(trimmed)) {
    headerError.value = 'X-ESB- 开头的请求头由总线保留，不能透传'
    return
  }
  const exists = form.pass_through_headers.some((item) => item.toLowerCase() === trimmed.toLowerCase())
  if (!exists) form.pass_through_headers.push(trimmed)
  headerInput.value = ''
  headerError.value = ''
}

function removeHeader(name: string): void {
  form.pass_through_headers = form.pass_through_headers.filter((item) => item !== name)
}

function validate(): boolean {
  urlError.value = ''
  ssrfWarning.value = ''
  jsonError.value = ''
  timeoutError.value = ''
  authError.value = ''
  headerError.value = ''
  try {
    const url = new URL(form.target_url)
    if (url.protocol !== 'http:' && url.protocol !== 'https:') throw new Error()
    if (url.username || url.password) {
      urlError.value = '目标地址不能包含用户名或密码'
    } else {
      const host = url.hostname.toLowerCase().replace(/\.$/, '').replace(/^\[|\]$/g, '')
      if (isPrivateTargetHost(host)) {
        ssrfWarning.value = form.allow_private_target
          ? '此服务已获准访问私有网段；localhost、链路本地、元数据及其他非公网目标仍会被拒绝。'
          : '严格 SSRF 防护默认拒绝私有网段目标。确认授权后，可启用下方仅对此服务生效的访问选项。'
      } else if (isBlockedTargetHost(host)) {
        ssrfWarning.value = '目标地址属于 localhost、链路本地、元数据或其他非公网范围，严格 SSRF 防护会拒绝。'
      }
    }
  } catch {
    urlError.value = '请输入有效的 http 或 https 地址'
  }
  if (form.transform_rule_json.trim()) {
    try {
      const rule: unknown = JSON.parse(form.transform_rule_json)
      if (!isRecord(rule) || Object.keys(rule).some((key) => key !== 'request_map' && key !== 'response_map')) {
        throw new Error()
      }
      const requestMap = rule.request_map
      const responseMap = rule.response_map
      if ((requestMap !== undefined && !isStringMap(requestMap)) ||
          (responseMap !== undefined && !isStringMap(responseMap)) ||
          (!hasEntries(requestMap) && !hasEntries(responseMap))) {
        throw new Error()
      }
    } catch {
      jsonError.value = '仅支持非空 request_map / response_map 字符串映射，例如 {"request_map":{"source":"target"}}'
    }
  }
  if (!Number.isInteger(form.timeout_ms) || form.timeout_ms < 1 || form.timeout_ms > 300000) {
    timeoutError.value = '超时必须是 1–300000 之间的整数毫秒'
  }
  if (needsCredential.value && !form.auth_credential.trim() && !props.service?.auth_credential_set) {
    authError.value = '请填写下游鉴权凭据'
  }
  if (needsUsername.value && !form.auth_username.trim()) {
    authError.value = '请填写下游账号'
  }
  if (needsHeaderName.value && !form.auth_header_name.trim()) {
    authError.value = '请填写请求头名称'
  }
  return !urlError.value && !jsonError.value && !timeoutError.value && !authError.value
    && form.system_id > 0
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function isStringMap(value: unknown): value is Record<string, string> {
  return isRecord(value) && Object.values(value).every((item) => typeof item === 'string')
}

function hasEntries(value: unknown): boolean {
  return isRecord(value) && Object.keys(value).length > 0
}

function isBlockedTargetHost(host: string): boolean {
  if (host === 'localhost' || host.endsWith('.localhost') || host.endsWith('.local') ||
      host === 'metadata' || host === 'metadata.google.internal') {
    return true
  }

  const octets = host.split('.').map(Number)
  if (octets.length === 4 && octets.every((octet) => Number.isInteger(octet) && octet >= 0 && octet <= 255)) {
    const [first, second] = octets
    return first === 0 || first === 10 || first === 127 || first >= 224 ||
      (first === 169 && second === 254) ||
      (first === 172 && second >= 16 && second <= 31) ||
      (first === 192 && second === 168)
  }

  const ipv6 = host.toLowerCase()
  return ipv6 === '::' || ipv6 === '::1' ||
    /^(fc|fd)[0-9a-f]{0,2}:/i.test(ipv6) ||
    /^fe[89ab][0-9a-f]:/i.test(ipv6) ||
    /^ff[0-9a-f]{0,2}:/i.test(ipv6)
}

function isPrivateTargetHost(host: string): boolean {
  const octets = host.split('.').map(Number)
  if (octets.length === 4 && octets.every((octet) => Number.isInteger(octet) && octet >= 0 && octet <= 255)) {
    const [first, second] = octets
    return first === 10 || (first === 172 && second >= 16 && second <= 31) ||
      (first === 192 && second === 168)
  }
  return /^(fc|fd)[0-9a-f]{0,2}:/i.test(host)
}

function submit(): void {
  if (busy.value || !validate()) return
  busy.value = true
  emit('save', { ...form, pass_through_headers: [...form.pass_through_headers] })
}

function resetBusy(): void {
  busy.value = false
}

defineExpose({ resetBusy })
</script>

<template>
  <div v-if="modelValue" class="modal-backdrop" @click.self="emit('close')">
    <form class="modal-card modal-wide modal-form" @submit.prevent="submit">
      <div class="modal-heading">
        <div><p class="eyebrow">路由与转换</p><h2>{{ service ? '编辑服务配置' : '新增服务配置' }}</h2></div>
        <button type="button" class="icon-button" aria-label="关闭" @click="emit('close')">×</button>
      </div>
      <div class="modal-body">
        <div class="form-grid">
          <label class="field"><span>所属系统 <b>*</b></span><select v-model.number="form.system_id" required><option v-for="system in systems" :key="system.id" :value="system.id">{{ system.system_code }}<template v-if="system.description"> · {{ system.description }}</template></option></select></label>
          <label class="field"><span>服务编号 <b>*</b></span><input v-model.trim="form.service_id" required maxlength="128" placeholder="如 SVC_ORDER_CREATE" /></label>
          <label class="field"><span>服务名称</span><input v-model.trim="form.service_name" maxlength="128" placeholder="用于识别服务" /></label>
          <label class="field"><span>HTTP 方法 <b>*</b></span><select v-model="form.http_method"><option v-for="method in ['POST','GET','PUT','PATCH','DELETE']" :key="method">{{ method }}</option></select></label>
          <label class="field field-span"><span>服务描述</span><textarea v-model.trim="form.description" rows="2" maxlength="4096" placeholder="填写服务用途或备注（选填）" /></label>
          <label class="field field-span"><span>目标接口地址 <b>*</b></span><input v-model.trim="form.target_url" type="url" required placeholder="https://api.example.com/orders" @blur="validate" /><small v-if="urlError" class="field-error">{{ urlError }}</small><small v-else-if="ssrfWarning" class="field-warning">{{ ssrfWarning }}</small></label>
          <label class="field"><span>超时（毫秒） <b>*</b></span><input v-model.number="form.timeout_ms" type="number" min="1" max="300000" required /><small v-if="timeoutError" class="field-error">{{ timeoutError }}</small></label>
          <label class="switch-row align-end"><input v-model="form.enabled" type="checkbox" /><span class="switch"></span><span>启用此服务</span></label>
        </div>

        <div class="section-block">
          <div class="section-label">透传请求头</div>
          <p class="section-hint">列出允许原样转发至下游的请求头。留空表示沿用部署级默认规则。</p>
          <div class="header-list">
            <span v-for="name in form.pass_through_headers" :key="name" class="header-chip">
              {{ name }}
              <button type="button" class="header-chip-remove" aria-label="移除" @click="removeHeader(name)">×</button>
            </span>
            <span v-if="form.pass_through_headers.length === 0" class="header-empty">未指定</span>
          </div>
          <div class="header-input-row">
            <input v-model.trim="headerInput" placeholder="如 X-Tenant" @keydown.enter.prevent="addHeader" />
            <button type="button" class="button secondary small" @click="addHeader">添加</button>
          </div>
          <small v-if="headerError" class="field-error">{{ headerError }}</small>
        </div>

        <div class="section-block">
          <div class="section-label">下游鉴权</div>
          <p class="section-hint">总线访问目标系统时使用的凭据，由后端加密存储，不回显明文。</p>
          <div class="form-grid">
            <label class="field"><span>鉴权方式 <b>*</b></span><select v-model="form.auth_type" @change="authError = ''"><option v-for="item in authTypes" :key="item.value" :value="item.value">{{ item.label }}</option></select></label>
            <label v-if="needsUsername" class="field"><span>下游账号 <b>*</b></span><input v-model.trim="form.auth_username" maxlength="128" placeholder="Basic 认证用户名" /></label>
            <label v-if="needsHeaderName" class="field field-span"><span>请求头名称 <b>*</b></span><input v-model.trim="form.auth_header_name" maxlength="128" placeholder="如 X-Api-Key" /></label>
            <label v-if="needsCredential" class="field field-span">
              <span>凭据 <b>*</b></span>
              <input v-model="form.auth_credential" type="password" autocomplete="new-password" placeholder="留空表示保持原值不变" />
              <small class="field-hint">{{ credentialHint }}</small>
            </label>
            <small v-if="authError" class="field-error field-span">{{ authError }}</small>
          </div>
        </div>

        <div class="section-block">
          <div class="section-label">其他选项</div>
          <div class="form-grid">
            <label class="switch-row field-span"><input v-model="form.allow_private_target" type="checkbox" @change="validate" /><span class="switch"></span><span>允许此服务访问私有网段</span></label>
            <small class="field-warning field-span">仅放行 RFC1918 / IPv6 ULA 私有网段；localhost、链路本地、元数据及其他非公网目标仍会被拒绝。</small>
            <label class="field field-span"><span>转换规则 JSON <small>留空表示原样透传；仅支持 request_map / response_map 字符串映射</small></span><textarea v-model="form.transform_rule_json" rows="3" placeholder='{"request_map":{"source":"target"}}' @blur="validate" /><small v-if="jsonError" class="field-error">{{ jsonError }}</small></label>
          </div>
        </div>

        <details class="example-box">
          <summary class="section-label">调用示例 <small>点击展开</small></summary>
          <pre><code>{{ curlExample }}</code></pre>
        </details>
      </div>
      <div class="modal-actions"><button type="button" class="button secondary" @click="emit('close')">取消</button><button class="button primary" :disabled="busy || systems.length === 0">{{ busy ? '保存中…' : '保存配置' }}</button></div>
    </form>
  </div>
</template>

<style scoped>
.section-block {
  margin-top: 18px;
  padding-top: 16px;
  border-top: 1px solid #edf0f6;
}

.section-hint {
  margin: 4px 0 10px;
  color: #8a93a8;
  font-size: 11.5px;
}

.header-list {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  min-height: 30px;
  padding: 6px 8px;
  border: 1px solid #e3e8f0;
  border-radius: 6px;
  background: #fbfcfe;
}

.header-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 6px 2px 9px;
  border-radius: 11px;
  color: #3f5cc4;
  background: #eef2ff;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 11px;
}

.header-chip-remove {
  border: none;
  padding: 0 2px;
  color: #7d8ab5;
  background: transparent;
  font-size: 13px;
  line-height: 1;
  cursor: pointer;
}

.header-chip-remove:hover {
  color: #d1455b;
}

.header-empty {
  color: #a3abbd;
  font-size: 11.5px;
}

.header-input-row {
  display: flex;
  gap: 8px;
  margin-top: 8px;
}

.header-input-row input {
  flex: 1;
  min-height: 32px;
  padding: 6px 10px;
  border: 1px solid #e3e8f0;
  border-radius: 6px;
  outline: none;
  color: #34425a;
  font-size: 12.5px;
}

.header-input-row input:focus {
  border-color: #93a6f1;
  box-shadow: 0 0 0 3px rgba(98, 123, 236, 0.1);
}

.field-hint {
  margin-top: 5px;
  color: #8a93a8;
  font-size: 11px;
}
</style>
