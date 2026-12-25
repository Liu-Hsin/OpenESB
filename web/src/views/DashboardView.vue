<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { api } from '../api/client'
import type { CallLog } from '../api/types'
import { formatDate, statusClass, statusLabel, toIsoFromLocalInput, toLocalDateTimeInput } from '../utils'

const logs = ref<CallLog[]>([])
const total24h = ref(0)
const totalAll = ref(0)
const loading = ref(false)
const errors = ref<string[]>([])
const sampleSize = 200
const successCount = computed(() => logs.value.filter((log) => log.esb_status === 'OK').length)
const failedCount = computed(() => logs.value.filter((log) => log.esb_status !== 'OK').length)
const successRate = computed(() => logs.value.length ? Math.round(successCount.value / logs.value.length * 1000) / 10 : 0)
const avgDuration = computed(() => logs.value.length ? Math.round(logs.value.reduce((sum, log) => sum + log.duration_ms, 0) / logs.value.length) : 0)
const distribution = computed(() => ([
  { key: 'OK', label: '成功', color: 'var(--green)', count: logs.value.filter((log) => log.esb_status === 'OK').length },
  { key: 'REJECTED', label: '已拒绝', color: 'var(--slate)', count: logs.value.filter((log) => log.esb_status === 'REJECTED').length },
  { key: 'UPSTREAM_ERROR', label: '上游错误', color: 'var(--red)', count: logs.value.filter((log) => log.esb_status === 'UPSTREAM_ERROR').length },
  { key: 'TIMEOUT', label: '超时', color: 'var(--orange)', count: logs.value.filter((log) => log.esb_status === 'TIMEOUT').length },
]))
const trend = computed(() => {
  const now = Date.now()
  const buckets = Array.from({ length: 24 }, (_, index) => {
    const start = now - (23 - index) * 60 * 60 * 1000
    return { label: new Date(start).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' }), total: 0, errors: 0 }
  })
  for (const log of logs.value) {
    const time = typeof log.created_at === 'number' ? log.created_at : /^\d+$/.test(log.created_at) ? Number(log.created_at) : new Date(log.created_at).getTime()
    const timestamp = time < 100_000_000_000 ? time * 1000 : time
    const age = now - timestamp
    const bucket = 23 - Math.floor(age / (60 * 60 * 1000))
    if (bucket >= 0 && bucket < buckets.length) {
      buckets[bucket].total += 1
      if (log.esb_status !== 'OK') buckets[bucket].errors += 1
    }
  }
  return buckets
})
const maxTrend = computed(() => Math.max(1, ...trend.value.map((point) => point.total)))

async function load(): Promise<void> {
  loading.value = true
  errors.value = []
  const end = new Date()
  const start = new Date(end.getTime() - 24 * 60 * 60 * 1000)
  try {
    const [recent, all] = await Promise.all([
      api.logs({ start_time: toIsoFromLocalInput(toLocalDateTimeInput(start)), end_time: toIsoFromLocalInput(toLocalDateTimeInput(end)), page: 1, page_size: sampleSize }),
      api.logs({ page: 1, page_size: 1 }),
    ])
    logs.value = recent.items
    total24h.value = recent.total
    totalAll.value = all.total
  } catch (error) {
    errors.value.push(error instanceof Error ? error.message : '仪表盘数据加载失败')
  } finally {
    loading.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div><p class="eyebrow">运行概况</p><h1>概览仪表盘</h1><p class="page-description">系统调用状态与近期运行表现一览。</p></div>
      <button class="button secondary" :disabled="loading" @click="load"><span :class="{ 'spin-icon': loading }">↻</span> 刷新数据</button>
    </div>
    <div v-if="errors.length" class="info-banner error-banner"><span class="info-icon">!</span><span>{{ errors.join('；') }}</span></div>
    <div class="stats-grid">
      <article class="stat-card"><div class="stat-top"><span>累计调用</span><span class="stat-icon blue-icon">↗</span></div><strong>{{ totalAll.toLocaleString() }}</strong><small>全部审计记录</small></article>
      <article class="stat-card"><div class="stat-top"><span>近 24 小时调用</span><span class="stat-icon purple-icon">◷</span></div><strong>{{ total24h.toLocaleString() }}</strong><small>与上游调用总量</small></article>
      <article class="stat-card"><div class="stat-top"><span>近 24 小时成功率</span><span class="stat-icon green-icon">✓</span></div><strong>{{ successRate }}<em>%</em></strong><small>基于已加载的 {{ logs.length }} 条记录</small></article>
      <article class="stat-card"><div class="stat-top"><span>近 24 小时平均耗时</span><span class="stat-icon orange-icon">⌁</span></div><strong>{{ avgDuration }}<em>ms</em></strong><small>失败记录 {{ failedCount }} 条（已加载样本）</small></article>
    </div>
    <div class="dashboard-grid">
      <section class="panel chart-panel">
        <div class="panel-heading"><div><h2>近 24 小时调用趋势</h2><span class="muted">按小时统计 · 已加载 {{ logs.length }} / {{ total24h }} 条</span></div><span class="chart-legend"><i></i>调用量 <i class="legend-error"></i>失败</span></div>
        <div class="trend-chart">
          <div class="chart-y-labels"><span>{{ maxTrend }}</span><span>{{ Math.ceil(maxTrend / 2) }}</span><span>0</span></div>
          <div class="chart-bars">
            <div v-for="(point, index) in trend" :key="point.label" class="bar-group" :title="`${point.label} — ${point.total} 次调用，${point.errors} 次失败`">
              <div class="bar-track"><div class="bar-total" :style="{ height: `${point.total / maxTrend * 100}%` }"></div><div class="bar-error" :style="{ height: `${point.errors / maxTrend * 100}%` }"></div></div>
              <span v-if="index % 4 === 0" class="bar-label">{{ point.label }}</span>
            </div>
          </div>
        </div>
      </section>
      <section class="panel distribution-panel">
        <div class="panel-heading"><div><h2>状态分布</h2><span class="muted">已加载的近 24 小时调用</span></div></div>
        <div class="distribution-total"><strong>{{ logs.length.toLocaleString() }}</strong><span>条样本</span></div>
        <div class="distribution-list">
          <div v-for="item in distribution" :key="item.key" class="distribution-row">
            <span class="distribution-name"><i :style="{ background: item.color }"></i>{{ item.label }}</span><strong>{{ item.count }}</strong><div class="distribution-track"><span :style="{ width: `${logs.length ? item.count / logs.length * 100 : 0}%`, background: item.color }"></span></div>
          </div>
        </div>
      </section>
    </div>
    <section class="panel recent-panel">
      <div class="panel-heading"><div><h2>最近调用</h2><span class="muted">最新审计记录</span></div><RouterLink class="text-link" to="/logs">查看全部日志 →</RouterLink></div>
      <div class="table-wrap">
        <table>
          <thead><tr><th>时间</th><th>Request ID</th><th>系统 / 服务</th><th>状态</th><th>耗时</th><th>HTTP</th></tr></thead>
          <tbody>
            <tr v-for="log in logs.slice(0, 6)" :key="log.id">
              <td class="nowrap">{{ formatDate(log.created_at) }}</td><td><code class="request-code">{{ log.request_id }}</code></td><td><strong>{{ log.system_name }}</strong><small class="cell-sub">{{ log.service_id }}</small></td><td><span class="status-pill" :class="statusClass(log.esb_status)">{{ statusLabel(log.esb_status) }}</span></td><td>{{ log.duration_ms }} ms</td><td>{{ log.resp_status || '—' }}</td>
            </tr>
            <tr v-if="!loading && logs.length === 0"><td colspan="6"><div class="empty-state compact-empty"><strong>暂无近 24 小时调用记录</strong><span>有新调用后，统计数据会显示在这里。</span></div></td></tr>
            <tr v-if="loading && logs.length === 0"><td colspan="6"><div class="loading-panel"><span class="spinner"></span>正在加载运行统计…</div></td></tr>
          </tbody>
        </table>
      </div>
    </section>
    <p class="dashboard-note">成功率、平均耗时和状态分布根据最多 {{ sampleSize }} 条近期记录计算；当近 24 小时记录超过该数量时，图表和比率反映当前样本而非全量。</p>
  </section>
</template>
