<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { api } from '../api/client'
import { can } from '../api/auth'
import { toast } from '../api/toast'
import type { Service, ServiceInput, System } from '../api/types'
import { formatDate } from '../utils'
import ServiceFormDialog from '../components/ServiceFormDialog.vue'

const route = useRoute()
const systems = ref<System[]>([])
const services = ref<Service[]>([])
const filter = ref('')
const loading = ref(false)
const dialogOpen = ref(false)
const selected = ref<Service | null>(null)
const dialog = ref<InstanceType<typeof ServiceFormDialog> | null>(null)
const systemMap = computed(() => new Map(systems.value.map((system) => [system.id, system])))

async function load(): Promise<void> {
  loading.value = true
  try {
    const [systemItems, serviceItems] = await Promise.all([
      api.systems(),
      api.services(filter.value ? Number(filter.value) : undefined),
    ])
    systems.value = systemItems
    services.value = serviceItems
  } finally {
    loading.value = false
  }
}

watch(() => route.query.system_id, (id) => {
  if (id) filter.value = String(id)
})
watch(filter, () => { void load() })

function openForm(service: Service | null = null): void {
  selected.value = service
  dialogOpen.value = true
}

async function save(input: ServiceInput): Promise<void> {
  try {
    if (selected.value) await api.updateService(selected.value.id, input)
    else await api.createService(input)
    dialogOpen.value = false
    toast.success(selected.value ? '服务配置已更新' : '服务配置已创建')
    await load()
  } catch {
    dialog.value?.resetBusy()
  }
}

async function toggle(service: Service): Promise<void> {
  try {
    // The update is a full replacement, so every field must be carried over.
    await api.updateService(service.id, {
      system_id: service.system_id, service_id: service.service_id, service_name: service.service_name,
      description: service.description,
      target_url: service.target_url, http_method: service.http_method, timeout_ms: service.timeout_ms,
      transform_rule_json: service.transform_rule_json,
      pass_through_headers: [...(service.pass_through_headers ?? [])],
      auth_type: service.auth_type, auth_username: service.auth_username,
      auth_header_name: service.auth_header_name, auth_credential: '',
      enabled: !service.enabled,
      allow_private_target: service.allow_private_target,
    })
    toast.success(service.enabled ? '服务已停用' : '服务已启用')
    await load()
  } catch {
    // The global API toast reports the failure.
  }
}

/** Renders the downstream authentication of a service for the table. */
function authLabel(service: Service): string {
  switch (service.auth_type) {
    case 'bearer': return 'Bearer'
    case 'basic': return 'Basic'
    case 'api_key': return 'API Key'
    case 'custom_header': return service.auth_header_name || '自定义头'
    default: return '无'
  }
}

async function remove(service: Service): Promise<void> {
  if (!window.confirm(`确定删除服务「${service.service_id}」吗？此操作不可撤销。`)) return
  try {
    await api.deleteService(service.id)
    toast.success('服务配置已删除')
    await load()
  } catch {
    // The global API toast reports the failure.
  }
}

onMounted(async () => {
  if (route.query.system_id) filter.value = String(route.query.system_id)
  await load()
})
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div><p class="eyebrow">路由配置</p><h1>服务配置</h1><p class="page-description">将系统服务编号映射到目标接口，配置超时与可选报文转换。</p></div>
      <button v-if="can('services:write')" class="button primary" :disabled="systems.length === 0" @click="openForm()">＋ 新增服务</button>
    </div>
    <div class="panel">
      <div class="panel-heading"><div><h2>服务路由</h2><span class="muted">{{ services.length }} 条配置</span></div><div class="toolbar"><select v-model="filter" class="filter-select"><option value="">全部系统</option><option v-for="system in systems" :key="system.id" :value="String(system.id)">{{ system.system_code }}<template v-if="system.description"> · {{ system.description }}</template></option></select><button class="button secondary small" :disabled="loading" @click="load">↻ 刷新</button></div></div>
      <div class="table-wrap">
        <table>
          <thead><tr><th>所属系统</th><th>服务编号 / 名称</th><th>目标地址</th><th>方法</th><th>下游鉴权</th><th>超时</th><th>状态</th><th>更新时间</th><th class="align-right">操作</th></tr></thead>
          <tbody>
            <tr v-for="service in services" :key="service.id">
              <td><strong>{{ systemMap.get(service.system_id)?.system_code ?? `#${service.system_id}` }}</strong><small class="cell-sub">{{ systemMap.get(service.system_id)?.description || '—' }}</small></td>
              <td><strong>{{ service.service_id }}</strong><small class="cell-sub">{{ service.service_name || service.description || '未命名服务' }}</small></td>
              <td><span class="target-cell" :title="service.target_url">{{ service.target_url }}</span></td>
              <td><span class="method-pill">{{ service.http_method }}</span></td>
              <td><span class="auth-pill" :class="service.auth_type === 'none' ? 'neutral' : 'active'">{{ authLabel(service) }}</span></td>
              <td>{{ service.timeout_ms }} ms</td>
              <td><span class="status-pill" :class="service.enabled ? 'success' : 'neutral'"><i></i>{{ service.enabled ? '已启用' : '已停用' }}</span></td>
              <td class="muted">{{ formatDate(service.updated_at) }}</td>
              <td class="align-right actions-cell"><template v-if="can('services:write')"><button class="text-button" @click="openForm(service)">编辑</button><button class="text-button" @click="toggle(service)">{{ service.enabled ? '停用' : '启用' }}</button><button class="text-button danger-text" @click="remove(service)">删除</button></template><span v-else class="muted">只读</span></td>
            </tr>
            <tr v-if="!loading && services.length === 0"><td colspan="9"><div class="empty-state"><span class="empty-icon">⌘</span><strong>{{ systems.length ? '没有匹配的服务配置' : '请先创建接入系统' }}</strong><span>{{ systems.length ? (can('services:write') ? '选择其他系统或新建服务配置。' : '当前筛选条件下没有服务配置。') : (can('systems:write') ? '服务路由需要绑定到一个已登记的系统。' : '服务路由需要绑定到已登记的系统。') }}</span><button v-if="systems.length && can('services:write')" class="button primary small" @click="openForm()">新增服务</button></div></td></tr>
            <tr v-if="loading && services.length === 0"><td colspan="9"><div class="loading-panel"><span class="spinner"></span>正在加载服务配置…</div></td></tr>
          </tbody>
        </table>
      </div>
    </div>
    <ServiceFormDialog ref="dialog" v-model="dialogOpen" :service="selected" :systems="systems" @close="dialogOpen = false" @save="save" />
  </section>
</template>

<style scoped>
.auth-pill {
  padding: 3px 9px;
  border-radius: 11px;
  font-size: 11.5px;
  font-weight: 600;
}

.auth-pill.neutral {
  color: #7a869c;
  background: #f1f3f8;
}

.auth-pill.active {
  color: #3f5cc4;
  background: #eef2ff;
}
</style>
