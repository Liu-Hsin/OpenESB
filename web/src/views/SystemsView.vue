<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { api } from '../api/client'
import { can } from '../api/auth'
import { toast } from '../api/toast'
import type { System, SystemInput } from '../api/types'
import { formatDate } from '../utils'
import SystemFormDialog from '../components/SystemFormDialog.vue'

const router = useRouter()
const systems = ref<System[]>([])
const loading = ref(false)
const dialogOpen = ref(false)
const selected = ref<System | null>(null)
const dialog = ref<InstanceType<typeof SystemFormDialog> | null>(null)

async function load(): Promise<void> {
  loading.value = true
  try {
    systems.value = await api.systems()
  } finally {
    loading.value = false
  }
}

function openForm(system: System | null = null): void {
  selected.value = system
  dialogOpen.value = true
}

async function save(input: SystemInput): Promise<void> {
  try {
    if (selected.value) await api.updateSystem(selected.value.id, input)
    else await api.createSystem(input)
    dialogOpen.value = false
    toast.success(selected.value ? '系统配置已更新' : '系统已创建')
    await load()
  } catch {
    dialog.value?.resetBusy()
  }
}

async function toggle(system: System): Promise<void> {
  try {
    await api.updateSystem(system.id, {
      system_code: system.system_code,
      description: system.description, enabled: !system.enabled,
    })
    toast.success(system.enabled ? '系统已停用' : '系统已启用')
    await load()
  } catch {
    // The global API toast reports the failure.
  }
}

async function remove(system: System): Promise<void> {
  if (!window.confirm(`确定删除系统「${system.system_code}」吗？此操作不可撤销。`)) return
  try {
    await api.deleteSystem(system.id)
    toast.success('系统已删除')
    await load()
  } catch {
    // The global API toast reports the failure, including HTTP 409.
  }
}

onMounted(load)
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div><p class="eyebrow">基础配置</p><h1>系统管理</h1><p class="page-description">维护接入系统身份与统一服务入口。</p></div>
      <button v-if="can('systems:write')" class="button primary" @click="openForm()">＋ 新增系统</button>
    </div>
    <div class="info-banner"><span class="info-icon">i</span><span>系统标识用于生成统一入口，也是请求头 <code>X-ESB-System-Name</code> 的取值；系统描述为选填说明。</span></div>
    <div class="panel">
      <div class="panel-heading"><div><h2>接入系统</h2><span class="muted">{{ systems.length }} 个系统</span></div><button class="button secondary small" :disabled="loading" @click="load"><span :class="{ 'spin-icon': loading }">↻</span> 刷新</button></div>
      <div class="table-wrap">
        <table>
          <thead><tr><th>系统 / 系统描述</th><th>统一入口</th><th>状态</th><th>更新时间</th><th class="align-right">操作</th></tr></thead>
          <tbody>
            <tr v-for="system in systems" :key="system.id">
              <td><strong>{{ system.system_code }}</strong><small class="cell-sub">{{ system.description || '—' }}</small></td>
              <td><code class="inline-code">/Esb/Service/{{ system.system_code }}</code></td>
              <td><span class="status-pill" :class="system.enabled ? 'success' : 'neutral'"><i></i>{{ system.enabled ? '已启用' : '已停用' }}</span></td>
              <td class="muted">{{ formatDate(system.updated_at) }}</td>
              <td class="align-right actions-cell"><button class="text-button" @click="router.push({ path: '/services', query: { system_id: system.id } })">服务</button><template v-if="can('systems:write')"><button class="text-button" @click="openForm(system)">编辑</button><button class="text-button" @click="toggle(system)">{{ system.enabled ? '停用' : '启用' }}</button><button class="text-button danger-text" @click="remove(system)">删除</button></template></td>
            </tr>
            <tr v-if="!loading && systems.length === 0"><td colspan="5"><div class="empty-state"><span class="empty-icon">▦</span><strong>还没有接入系统</strong><span>{{ can('systems:write') ? '新建一个系统，开始配置统一调用入口。' : '当前账号为只读权限，暂无接入系统。' }}</span><button v-if="can('systems:write')" class="button primary small" @click="openForm()">新增系统</button></div></td></tr>
            <tr v-if="loading && systems.length === 0"><td colspan="5"><div class="loading-panel"><span class="spinner"></span>正在加载系统配置…</div></td></tr>
          </tbody>
        </table>
      </div>
    </div>
    <SystemFormDialog ref="dialog" v-model="dialogOpen" :system="selected" @close="dialogOpen = false" @save="save" />
  </section>
</template>
