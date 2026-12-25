<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import type { Service, ServiceInput, System } from '../api/types'

const props = defineProps<{ modelValue: boolean; service: Service | null; systems: System[] }>()
const emit = defineEmits<{ close: []; save: [input: ServiceInput] }>()
const busy = ref(false)
const urlError = ref('')
const ssrfWarning = ref('')
const jsonError = ref('')
const timeoutError = ref('')
const form = reactive<ServiceInput>({
  system_id: 0, service_id: '', service_name: '', target_url: '', http_method: 'POST',
  timeout_ms: 10000, transform_rule_json: '', enabled: true, allow_private_target: false,
})
const curlExample = computed(() => {
  const system = props.systems.find((item) => item.id === form.system_id)
  const url = `${window.location.origin}/Esb/Service/${system?.system_code ?? '{system_code}'}`
  return `curl -X ${form.http_method} '${url}' \\\n  -H 'X-ESB-System-Name: ${system?.system_name ?? '<system_name>'}' \\\n  -H 'X-ESB-Request-Id: <unique-request-id>' \\\n  -H 'Service-Id: ${form.service_id || '<service_id>'}' \\\n  -H 'Content-Type: application/json' \\\n  -d '{}'`
})

watch(() => [props.modelValue, props.service, props.systems] as const, ([open, service, systems]) => {
  if (!open) return
  Object.assign(form, service
    ? {
        system_id: service.system_id, service_id: service.service_id, service_name: service.service_name,
        target_url: service.target_url, http_method: service.http_method, timeout_ms: service.timeout_ms,
        transform_rule_json: service.transform_rule_json, enabled: service.enabled,
        allow_private_target: service.allow_private_target,
      }
    : {
        system_id: systems[0]?.id ?? 0, service_id: '', service_name: '', target_url: '',
        http_method: 'POST', timeout_ms: 10000, transform_rule_json: '', enabled: true,
        allow_private_target: false,
      })
  busy.value = false
  urlError.value = ''
  jsonError.value = ''
}, { immediate: true })

function validate(): boolean {
  urlError.value = ''
  ssrfWarning.value = ''
  jsonError.value = ''
  timeoutError.value = ''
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
  return !urlError.value && !jsonError.value && !timeoutError.value && form.system_id > 0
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
  emit('save', { ...form })
}

function resetBusy(): void {
  busy.value = false
}

defineExpose({ resetBusy })
</script>

<template>
  <div v-if="modelValue" class="modal-backdrop" @click.self="emit('close')">
    <form class="modal-card modal-wide" @submit.prevent="submit">
      <div class="modal-heading">
        <div><p class="eyebrow">路由与转换</p><h2>{{ service ? '编辑服务配置' : '新增服务配置' }}</h2></div>
        <button type="button" class="icon-button" aria-label="关闭" @click="emit('close')">×</button>
      </div>
      <div class="form-grid">
        <label class="field"><span>所属系统 <b>*</b></span><select v-model.number="form.system_id" required><option v-for="system in systems" :key="system.id" :value="system.id">{{ system.system_name }}（{{ system.system_code }}）</option></select></label>
        <label class="field"><span>服务编号 <b>*</b></span><input v-model.trim="form.service_id" required maxlength="128" placeholder="如 SVC_ORDER_CREATE" /></label>
        <label class="field"><span>服务名称</span><input v-model.trim="form.service_name" maxlength="128" placeholder="用于识别服务" /></label>
        <label class="field"><span>HTTP 方法 <b>*</b></span><select v-model="form.http_method"><option v-for="method in ['POST','GET','PUT','PATCH','DELETE']" :key="method">{{ method }}</option></select></label>
        <label class="field field-span"><span>目标接口地址 <b>*</b></span><input v-model.trim="form.target_url" type="url" required placeholder="https://api.example.com/orders" @blur="validate" /><small v-if="urlError" class="field-error">{{ urlError }}</small><small v-else-if="ssrfWarning" class="field-warning">{{ ssrfWarning }}</small></label>
        <label class="field"><span>超时（毫秒） <b>*</b></span><input v-model.number="form.timeout_ms" type="number" min="1" max="300000" required /><small v-if="timeoutError" class="field-error">{{ timeoutError }}</small></label>
        <label class="switch-row align-end"><input v-model="form.enabled" type="checkbox" /><span class="switch"></span><span>启用此服务</span></label>
        <label class="switch-row field-span"><input v-model="form.allow_private_target" type="checkbox" @change="validate" /><span class="switch"></span><span>允许此服务访问私有网段</span></label>
        <small class="field-warning field-span">仅放行 RFC1918 / IPv6 ULA 私有网段；localhost、链路本地、元数据及其他非公网目标仍会被拒绝。</small>
        <label class="field field-span"><span>转换规则 JSON <small>留空表示原样透传；仅支持 request_map / response_map 字符串映射</small></span><textarea v-model="form.transform_rule_json" rows="4" placeholder='{"request_map":{"source":"target"}}' @blur="validate" /><small v-if="jsonError" class="field-error">{{ jsonError }}</small></label>
      </div>
      <div class="example-box"><div class="section-label">调用示例</div><pre><code>{{ curlExample }}</code></pre></div>
      <div class="modal-actions"><button type="button" class="button secondary" @click="emit('close')">取消</button><button class="button primary" :disabled="busy || systems.length === 0">{{ busy ? '保存中…' : '保存配置' }}</button></div>
    </form>
  </div>
</template>
