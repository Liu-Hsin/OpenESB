<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { api } from '../api/client'
import { can } from '../api/auth'
import { toast } from '../api/toast'
import type { CallLog } from '../api/types'
import { formatDate, statusClass, statusLabel } from '../utils'
import JsonViewer from './JsonViewer.vue'

const props = defineProps<{ modelValue: boolean; log: CallLog | null }>()
const emit = defineEmits<{ close: []; retry: [log: CallLog] }>()
const detail = ref<CallLog | null>(null)
const loading = ref(false)
const selectedTab = ref<'request' | 'response'>('request')
const bodyLimit = 3000
// viewer 账号的详情响应按后端白名单脱敏，不包含 req_body / resp_body，
// 这里统一兜底为空串，避免在模板和 computed 中读取 undefined 的属性导致渲染崩溃。
const reqBody = computed(() => detail.value?.req_body ?? '')
const respBody = computed(() => detail.value?.resp_body ?? '')
const requestLong = computed(() => reqBody.value.length > bodyLimit)
const responseLong = computed(() => respBody.value.length > bodyLimit)
const requestExpanded = ref(false)
const responseExpanded = ref(false)

watch(() => [props.modelValue, props.log?.id] as const, async ([open, id]) => {
  detail.value = props.log
  requestExpanded.value = false
  responseExpanded.value = false
  if (!open || id === undefined) return
  loading.value = true
  try {
    detail.value = await api.log(id)
  } finally {
    loading.value = false
  }
})

async function copyText(value: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(value)
  } catch {
    try {
      const area = document.createElement('textarea')
      area.value = value
      area.style.position = 'fixed'
      area.style.opacity = '0'
      document.body.append(area)
      area.select()
      const copied = document.execCommand('copy')
      area.remove()
      if (!copied) throw new Error('浏览器拒绝复制剪贴板内容')
    } catch (error) {
      toast.error(`复制失败：${error instanceof Error ? error.message : '剪贴板不可用'}`)
    }
  }
}
</script>

<template>
  <Transition name="drawer">
    <div v-if="modelValue" class="drawer-backdrop" @click.self="emit('close')">
      <aside class="detail-drawer" aria-label="调用详情">
        <header class="drawer-header">
          <div><p class="eyebrow">审计记录 #{{ log?.id }}</p><h2>调用详情</h2></div>
          <button class="icon-button" aria-label="关闭" @click="emit('close')">×</button>
        </header>
        <div v-if="loading" class="loading-panel"><span class="spinner"></span>正在加载完整报文…</div>
        <template v-else-if="detail">
          <div class="drawer-scroll">
            <section class="detail-summary">
              <span class="status-pill" :class="statusClass(detail.esb_status)">{{ statusLabel(detail.esb_status) }}</span>
              <span>{{ formatDate(detail.created_at) }}</span>
              <span>{{ detail.duration_ms }} ms</span>
            </section>
            <section class="detail-section">
              <h3>基本信息</h3>
              <dl class="detail-grid">
                <div><dt>Request ID</dt><dd class="mono">{{ detail.request_id || '—' }}</dd></div>
                <div><dt>系统名称</dt><dd>{{ detail.system_code || '—' }}</dd></div>
                <div><dt>服务编号</dt><dd>{{ detail.service_id || '—' }}</dd></div>
                <div><dt>HTTP 方法 / 响应状态</dt><dd>{{ detail.http_method }} / {{ detail.resp_status || '—' }}</dd></div>
                <div><dt>尝试次数</dt><dd>{{ detail.attempt_no }}</dd></div>
                <div><dt>重试来源</dt><dd class="mono">{{ detail.retry_of_request_id || '—' }}</dd></div>
                <div class="full"><dt>请求路径</dt><dd class="mono wrap">{{ detail.src_path || '—' }}</dd></div>
                <div class="full"><dt>目标地址</dt><dd class="mono wrap">{{ detail.target_url || '—' }}</dd></div>
                <div v-if="detail.error_msg" class="full"><dt>错误原因</dt><dd class="error-copy">{{ detail.error_msg }}</dd></div>
              </dl>
            </section>
            <div class="detail-tabs"><button :class="{ active: selectedTab === 'request' }" @click="selectedTab = 'request'">请求</button><button :class="{ active: selectedTab === 'response' }" @click="selectedTab = 'response'">响应</button></div>
            <section v-if="selectedTab === 'request'" class="detail-section payload-section payload-columns">
              <div class="payload-col">
                <JsonViewer :value="detail.req_headers_json" label="请求头" />
              </div>
              <div class="payload-col">
                <JsonViewer :value="detail.req_params_json" label="请求参数" />
                <div class="body-panel">
                  <div class="json-heading">请求报文 <span>{{ requestLong ? `${reqBody.length} 字符` : reqBody ? 'TEXT / BASE64' : '—' }}</span><button class="text-button" @click="copyText(reqBody)">复制</button></div>
                  <pre><code>{{ requestLong && !requestExpanded ? `${reqBody.slice(0, bodyLimit)}\n…（内容已折叠）` : reqBody || '无内容' }}</code></pre>
                  <button v-if="requestLong" class="text-button expand-button" @click="requestExpanded = !requestExpanded">{{ requestExpanded ? '收起' : '展开全部' }}</button>
                </div>
              </div>
            </section>
            <section v-else class="detail-section payload-section payload-columns">
              <div class="payload-col">
                <JsonViewer :value="detail.resp_headers_json" label="响应头" />
              </div>
              <div class="payload-col">
                <div class="body-panel">
                  <div class="json-heading">响应报文 <span>{{ responseLong ? `${respBody.length} 字符` : respBody ? 'TEXT / BASE64' : '—' }}</span><button class="text-button" @click="copyText(respBody)">复制</button></div>
                  <pre><code>{{ responseLong && !responseExpanded ? `${respBody.slice(0, bodyLimit)}\n…（内容已折叠）` : respBody || '无内容' }}</code></pre>
                  <button v-if="responseLong" class="text-button expand-button" @click="responseExpanded = !responseExpanded">{{ responseExpanded ? '收起' : '展开全部' }}</button>
                </div>
              </div>
            </section>
          </div>
          <footer class="drawer-footer">
            <button class="button secondary" @click="emit('close')">关闭</button>
            <button v-if="detail.esb_status !== 'OK' && can('logs:retry')" class="button danger-button" @click="emit('retry', detail)">手动重试</button>
          </footer>
        </template>
      </aside>
    </div>
  </Transition>
</template>
