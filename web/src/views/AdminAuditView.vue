<script setup lang="ts">
import { onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import flatpickr from 'flatpickr'
import { Mandarin } from 'flatpickr/dist/l10n/zh.js'
import 'flatpickr/dist/flatpickr.css'
import { api } from '../api/client'
import type { AdminAuditEntry } from '../api/types'
import { formatDate, toUnixMillisecondsFromLocalInput } from '../utils'

const entries = ref<AdminAuditEntry[]>([])
const total = ref(0)
const loading = ref(false)
const page = ref(1)
const pageSize = ref(20)
const expandedId = ref<number | null>(null)
const rangeInput = ref<HTMLInputElement | null>(null)
let rangePicker: flatpickr.Instance | null = null

const filters = reactive({
  actor: '',
  action: '',
  target_type: '',
  keyword: '',
  start_time: '',
  end_time: '',
})

const actionOptions = [
  { value: '', label: '全部动作' },
  { value: 'auth.login.success', label: '登录成功 (auth.login.success)' },
  { value: 'auth.login.failure', label: '登录失败 (auth.login.failure)' },
  { value: 'auth.logout', label: '登出 (auth.logout)' },
  { value: 'account.create', label: '创建账号 (account.create)' },
  { value: 'account.update', label: '更新账号 (account.update)' },
  { value: 'account.delete', label: '删除账号 (account.delete)' },
  { value: 'system.create', label: '创建系统 (system.create)' },
  { value: 'system.update', label: '更新系统 (system.update)' },
  { value: 'system.delete', label: '删除系统 (system.delete)' },
  { value: 'service.create', label: '创建服务 (service.create)' },
  { value: 'service.update', label: '更新服务 (service.update)' },
  { value: 'service.delete', label: '删除服务 (service.delete)' },
  { value: 'log.retry', label: '手动重试 (log.retry)' },
]

const pages = () => Math.max(1, Math.ceil(total.value / pageSize.value))

async function load(): Promise<void> {
  loading.value = true
  try {
    const result = await api.adminAudit({
      page: page.value,
      page_size: pageSize.value,
      actor: filters.actor || undefined,
      action: filters.action || undefined,
      target_type: filters.target_type || undefined,
      keyword: filters.keyword || undefined,
      start_time: toUnixMillisecondsFromLocalInput(filters.start_time),
      end_time: toUnixMillisecondsFromLocalInput(filters.end_time),
    })
    entries.value = result.items ?? []
    total.value = result.total
  } finally {
    loading.value = false
  }
}

function search(): void {
  page.value = 1
  expandedId.value = null
  void load()
}

function resetFilters(): void {
  Object.assign(filters, { actor: '', action: '', target_type: '', keyword: '', start_time: '', end_time: '' })
  rangePicker?.clear()
  search()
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
    onChange(selectedDates) {
      if (selectedDates.length === 1) {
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

function roleLabel(role: string): string {
  if (role === 'admin') return '管理员'
  if (role === 'operator') return '运维'
  if (role === 'viewer') return '只读'
  return role || '—'
}

function actionLabel(action: string): string {
  const found = actionOptions.find((item) => item.value === action)
  return found && found.value ? found.label.split(' (')[0] : action
}

function actionClass(action: string): string {
  if (action === 'auth.login.failure') return 'status-danger'
  if (action === 'auth.login.success') return 'status-ok'
  return ''
}

function formatDetail(detail: string): string {
  if (!detail) return '（无详情）'
  try {
    return JSON.stringify(JSON.parse(detail), null, 2)
  } catch {
    return detail
  }
}

function toggleExpand(id: number): void {
  expandedId.value = expandedId.value === id ? null : id
}

function changePage(next: number): void {
  if (next < 1 || next > pages() || loading.value) return
  page.value = next
  void load()
}

function changePageSize(): void {
  search()
}

onMounted(() => {
  void load()
  initRangePicker()
})

onBeforeUnmount(() => {
  rangePicker?.destroy()
  rangePicker = null
})
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div>
        <p class="eyebrow">安全与合规</p>
        <h1>管理审计</h1>
        <p class="page-description">查询管理员登录成功/失败、登出及配置变更等管理操作记录（仅管理员可见）。</p>
      </div>
      <button class="button secondary" :disabled="loading" @click="load">↻ 刷新列表</button>
    </div>

    <form class="panel filter-panel" @submit.prevent="search">
      <div class="filter-grid admin-audit-filter-grid">
        <label class="field"><span>操作人</span><input v-model.trim="filters.actor" placeholder="用户名 / actor" /></label>
        <label class="field"><span>动作</span>
          <select v-model="filters.action">
            <option v-for="opt in actionOptions" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
          </select>
        </label>
        <label class="field"><span>对象类型</span>
          <select v-model="filters.target_type">
            <option value="">全部类型</option>
            <option value="session">session（会话）</option>
            <option value="account">account（账号）</option>
            <option value="system">system（系统）</option>
            <option value="service">service（服务）</option>
            <option value="call_log">call_log（调用日志）</option>
          </select>
        </label>
        <label class="field"><span>关键字</span><input v-model.trim="filters.keyword" placeholder="匹配详情或对象 ID" /></label>
        <div class="filter-submit audit-range-field">
          <input ref="rangeInput" class="range-input" placeholder="开始 — 结束时间" />
          <div class="range-presets">
            <button type="button" class="preset-chip" @click="applyRange(1)">近 1 小时</button>
            <button type="button" class="preset-chip" @click="applyRange(24)">近 24 小时</button>
            <button type="button" class="preset-chip" @click="applyRange('today')">今天</button>
          </div>
          <div class="filter-actions">
            <button class="button primary" :disabled="loading">查询</button>
            <button type="button" class="button secondary" @click="resetFilters">重置</button>
          </div>
        </div>
      </div>
    </form>

    <div class="panel">
      <div class="panel-heading">
        <div><h2>管理审计记录</h2><span class="muted">共 {{ total.toLocaleString() }} 条记录</span></div>
        <label class="page-size-select small-muted">每页
          <select v-model.number="pageSize" :disabled="loading" @change="changePageSize">
            <option :value="20">20</option>
            <option :value="50">50</option>
            <option :value="100">100</option>
          </select>
          条
        </label>
      </div>
      <div class="table-wrap">
        <table class="logs-table">
          <thead>
            <tr><th>时间</th><th>操作人</th><th>角色</th><th>动作</th><th>对象类型 / ID</th><th>详情</th><th></th></tr>
          </thead>
          <tbody>
            <template v-for="entry in entries" :key="entry.id">
              <tr class="clickable-row" @click="toggleExpand(entry.id)">
                <td class="nowrap">{{ formatDate(entry.created_at) }}</td>
                <td><strong>{{ entry.actor || '—' }}</strong></td>
                <td>{{ roleLabel(entry.role) }}</td>
                <td><span class="status-pill" :class="actionClass(entry.action)">{{ actionLabel(entry.action) }}</span><small class="cell-sub">{{ entry.action }}</small></td>
                <td>{{ entry.target_type || '—' }}<small class="cell-sub">{{ entry.target_id || '—' }}</small></td>
                <td><span class="detail-preview">{{ entry.detail || '—' }}</span></td>
                <td><button class="text-button" @click.stop="toggleExpand(entry.id)">{{ expandedId === entry.id ? '收起' : '详情' }}</button></td>
              </tr>
              <tr v-if="expandedId === entry.id" class="detail-expand-row">
                <td colspan="7">
                  <pre class="detail-full"><code>{{ formatDetail(entry.detail) }}</code></pre>
                </td>
              </tr>
            </template>
            <tr v-if="!loading && entries.length === 0">
              <td colspan="7"><div class="empty-state"><span class="empty-icon">☰</span><strong>没有找到管理审计记录</strong><span>调整筛选条件后重新查询。</span></div></td>
            </tr>
            <tr v-if="loading && entries.length === 0">
              <td colspan="7"><div class="loading-panel"><span class="spinner"></span>正在查询管理审计记录…</div></td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="pagination">
        <span>第 {{ page }} / {{ pages() }} 页</span>
        <div>
          <button class="button secondary small" :disabled="page <= 1 || loading" @click="changePage(page - 1)">上一页</button>
          <button class="button secondary small" :disabled="page >= pages() || loading" @click="changePage(page + 1)">下一页</button>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.admin-audit-filter-grid {
  grid-template-columns: repeat(4, minmax(140px, 1fr));
}

.audit-range-field {
  grid-column: 1 / -1;
}

.detail-preview {
  display: inline-block;
  max-width: 280px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  vertical-align: middle;
}

.detail-full {
  margin: 0;
  padding: 12px 16px;
  background: #f8fafc;
  border-radius: 8px;
  font-size: 12px;
  line-height: 1.6;
  white-space: pre-wrap;
  word-break: break-word;
}

.page-size-select select {
  margin: 0 6px;
  padding: 4px 8px;
  border: 1px solid #dbe2ee;
  border-radius: 6px;
}

.status-ok {
  color: #15803d;
  background: #dcfce7;
}

.status-danger {
  color: #b91c1c;
  background: #fee2e2;
}
</style>
