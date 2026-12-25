<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import flatpickr from 'flatpickr'
import { Mandarin } from 'flatpickr/dist/l10n/zh.js'
import 'flatpickr/dist/flatpickr.css'
import { api } from '../api/client'
import { toast } from '../api/toast'
import type { CallLog, EsbStatus, System } from '../api/types'
import { formatDate, statusClass, statusLabel, toUnixMillisecondsFromLocalInput } from '../utils'
import LogDetailDrawer from '../components/LogDetailDrawer.vue'

const route = useRoute()
const router = useRouter()
const logs = ref<CallLog[]>([])
const systems = ref<System[]>([])
const total = ref(0)
const loading = ref(false)
const selected = ref<CallLog | null>(null)
const drawerOpen = ref(false)
const page = ref(1)
const pageSize = 20
const rangeInput = ref<HTMLInputElement | null>(null)
let rangePicker: flatpickr.Instance | null = null
const filters = reactive({
  start_time: '', end_time: '', system_name: '', service_id: '', request_id: '', esb_status: '' as '' | EsbStatus,
})
const pages = () => Math.max(1, Math.ceil(total.value / pageSize))

async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await api.logs({
      start_time: toUnixMillisecondsFromLocalInput(filters.start_time),
      end_time: toUnixMillisecondsFromLocalInput(filters.end_time),
      system_name: filters.system_name || undefined,
      service_id: filters.service_id || undefined,
      request_id: filters.request_id || undefined,
      esb_status: filters.esb_status || undefined,
      page: page.value,
      page_size: pageSize,
    })
    logs.value = result.items
    total.value = result.total
  } finally {
    loading.value = false
  }
}

function search(): void {
  page.value = 1
  void load()
}

function toLocalInput(date: Date): string {
  const pad = (value: number): string => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function applyRange(hours: number | 'today'): void {
  const end = new Date()
  const start = new Date(end)
  if (hours === 'today') start.setHours(0, 0, 0, 0)
  else start.setHours(start.getHours() - hours)
  filters.start_time = toLocalInput(start)
  filters.end_time = toLocalInput(end)
  rangePicker?.setDate([start, end], false)
  search()
}

function initRangePicker(): void {
  if (!rangeInput.value) return
  rangePicker = flatpickr(rangeInput.value, {
    mode: 'range',
    locale: Mandarin,
    enableTime: true,
    time_24hr: true,
    dateFormat: 'Y-m-d H:i',
    minuteIncrement: 1,
    maxDate: 'today',
    onChange(selectedDates) {
      if (selectedDates.length === 1) {
        // 区间模式选第一个日期后等待第二个，先只记录开始时间。
        filters.start_time = toLocalInput(selectedDates[0])
        filters.end_time = ''
        return
      }
      if (selectedDates.length === 2) {
        filters.start_time = toLocalInput(selectedDates[0])
        filters.end_time = toLocalInput(selectedDates[1])
      }
    },
    onClose(selectedDates) {
      if (selectedDates.length === 2) search()
    },
  }) as unknown as flatpickr.Instance
}

function showDetail(log: CallLog): void {
  selected.value = log
  drawerOpen.value = true
}

async function retry(log: CallLog): Promise<void> {
  const confirmed = window.confirm('重试将按原始请求再次调用目标接口，可能产生重复业务副作用，是否继续？')
  if (!confirmed) return
  try {
    const created = await api.retry(log.id)
    toast.success(`重试已提交，新 Request ID：${created.request_id}`)
    filters.request_id = created.request_id
    page.value = 1
    await load()
    selected.value = created
    drawerOpen.value = true
    await router.replace({ query: { ...route.query, request_id: created.request_id } })
  } catch {
    // The global API toast reports the backend error.
  }
}

function changePage(next: number): void {
  if (next < 1 || next > pages() || loading.value) return
  page.value = next
  void load()
}

onMounted(async () => {
  try {
    systems.value = await api.systems()
    if (typeof route.query.request_id === 'string') filters.request_id = route.query.request_id
  } finally {
    await load()
    initRangePicker()
  }
})
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div><p class="eyebrow">审计与追踪</p><h1>调用日志</h1><p class="page-description">查询同步调用记录，查看完整请求响应报文并对失败调用进行手动重试。</p></div>
      <button class="button secondary" :disabled="loading" @click="load">↻ 刷新列表</button>
    </div>
    <form class="panel filter-panel" @submit.prevent="search">
      <div class="filter-grid">
        <label class="field field-span range-field"><span>调用时间范围 <small>选择区间后自动查询；点击已选区间可清除</small></span><input ref="rangeInput" placeholder="选择开始 — 结束时间" /></label>
        <label class="field"><span>系统名称</span><select v-model="filters.system_name"><option value="">全部系统</option><option v-for="system in systems" :key="system.id" :value="system.system_name">{{ system.system_name }}</option></select></label>
        <label class="field"><span>服务编号</span><input v-model.trim="filters.service_id" placeholder="输入服务编号" /></label>
        <label class="field"><span>Request ID</span><input v-model.trim="filters.request_id" placeholder="输入请求标识" /></label>
        <label class="field"><span>调用状态</span><select v-model="filters.esb_status"><option value="">全部状态</option><option value="OK">成功</option><option value="REJECTED">已拒绝</option><option value="UPSTREAM_ERROR">上游错误</option><option value="TIMEOUT">超时</option></select></label>
        <div class="filter-submit"><div class="range-presets"><span class="range-caption">快捷范围</span><button type="button" class="preset-chip" @click="applyRange(1)">近 1 小时</button><button type="button" class="preset-chip" @click="applyRange(24)">近 24 小时</button><button type="button" class="preset-chip" @click="applyRange('today')">今天</button></div><button class="button primary" :disabled="loading">查询日志</button><button type="button" class="button secondary" @click="Object.assign(filters, { start_time: '', end_time: '', system_name: '', service_id: '', request_id: '', esb_status: '' }); rangePicker?.clear(); search()">重置</button></div>
      </div>
    </form>
    <div class="panel">
      <div class="panel-heading"><div><h2>调用记录</h2><span class="muted">共 {{ total.toLocaleString() }} 条记录</span></div><span class="small-muted">每页 {{ pageSize }} 条</span></div>
      <div class="table-wrap">
        <table class="logs-table">
          <thead><tr><th>调用时间</th><th>Request ID</th><th>系统 / 服务</th><th>目标地址</th><th>状态</th><th>HTTP</th><th>耗时</th><th>重试</th><th></th></tr></thead>
          <tbody>
            <tr v-for="log in logs" :key="log.id" class="clickable-row" @click="showDetail(log)">
              <td class="nowrap">{{ formatDate(log.created_at) }}</td>
              <td><code class="request-code">{{ log.request_id }}</code></td>
              <td><strong>{{ log.system_name }}</strong><small class="cell-sub">{{ log.service_id }}</small></td>
              <td><span class="target-cell" :title="log.target_url">{{ log.target_url }}</span></td>
              <td><span class="status-pill" :class="statusClass(log.esb_status)">{{ statusLabel(log.esb_status) }}</span></td>
              <td>{{ log.resp_status || '—' }}</td>
              <td>{{ log.duration_ms }} ms</td>
              <td>{{ log.attempt_no > 1 ? `第 ${log.attempt_no} 次` : '—' }}</td>
              <td><button class="text-button" @click.stop="showDetail(log)">详情 →</button></td>
            </tr>
            <tr v-if="!loading && logs.length === 0"><td colspan="9"><div class="empty-state"><span class="empty-icon">≋</span><strong>没有找到调用记录</strong><span>调整筛选条件后重新查询。</span></div></td></tr>
            <tr v-if="loading && logs.length === 0"><td colspan="9"><div class="loading-panel"><span class="spinner"></span>正在查询调用日志…</div></td></tr>
          </tbody>
        </table>
      </div>
      <div class="pagination"><span>第 {{ page }} / {{ pages() }} 页</span><div><button class="button secondary small" :disabled="page <= 1 || loading" @click="changePage(page - 1)">上一页</button><button class="button secondary small" :disabled="page >= pages() || loading" @click="changePage(page + 1)">下一页</button></div></div>
    </div>
    <LogDetailDrawer v-model="drawerOpen" :log="selected" @close="drawerOpen = false" @retry="retry" />
  </section>
</template>
