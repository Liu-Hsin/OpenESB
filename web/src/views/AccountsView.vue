<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { api } from '../api/client'
import { can, loadRoles } from '../api/auth'
import { toast } from '../api/toast'
import type { Account, AccountInput, RoleDescription, RoleKey } from '../api/types'
import { formatDate } from '../utils'

const accounts = ref<Account[]>([])
const roles = ref<RoleDescription[]>([])
const loading = ref(false)
const dialogOpen = ref(false)
const selected = ref<Account | null>(null)
const busy = ref(false)

const form = reactive<AccountInput>({
  username: '', display_name: '', role: 'viewer', enabled: true, password: '',
})

const isEditing = computed(() => selected.value !== null)
const roleOptions = computed(() => roles.value.length > 0
  ? roles.value
  : [{ key: 'admin' as RoleKey, label: '管理员', permissions: [] }])

function openForm(account: Account | null = null): void {
  selected.value = account
  Object.assign(form, account
    ? {
        username: account.username,
        display_name: account.display_name,
        role: account.role,
        enabled: account.enabled,
        password: '',
      }
    : { username: '', display_name: '', role: 'viewer', enabled: true, password: '' })
  dialogOpen.value = true
}

async function save(): Promise<void> {
  if (busy.value) return
  if (!form.username.trim()) {
    toast.error('请输入用户名')
    return
  }
  if (!isEditing.value && !form.password) {
    toast.error('请输入初始密码')
    return
  }
  busy.value = true
  try {
    const payload: AccountInput = { ...form, username: form.username.trim() }
    if (isEditing.value) await api.updateAccount(selected.value!.id, payload)
    else await api.createAccount(payload)
    toast.success(isEditing.value ? '账号已更新' : '账号已创建')
    dialogOpen.value = false
    await load()
  } catch {
    // The global API toast reports the backend error.
  } finally {
    busy.value = false
  }
}

async function toggle(account: Account): Promise<void> {
  try {
    // The update is a full replacement, so every field must be carried over.
    await api.updateAccount(account.id, {
      username: account.username,
      display_name: account.display_name,
      role: account.role,
      enabled: !account.enabled,
      password: '',
    })
    toast.success(account.enabled ? '账号已停用' : '账号已启用')
    await load()
  } catch {
    // The global API toast reports the backend error.
  }
}

async function remove(account: Account): Promise<void> {
  if (!window.confirm(`确定删除账号「${account.username}」吗？此操作不可撤销。`)) return
  try {
    await api.deleteAccount(account.id)
    toast.success('账号已删除')
    await load()
  } catch {
    // The global API toast reports the backend error.
  }
}

async function load(): Promise<void> {
  loading.value = true
  try {
    const [accountItems, roleItems] = await Promise.all([api.accounts(), loadRoles()])
    accounts.value = accountItems
    roles.value = roleItems
  } catch {
    // The global API toast reports the backend error.
  } finally {
    loading.value = false
  }
}

function permissionCount(role: RoleKey): number {
  return roles.value.find((item) => item.key === role)?.permissions.length ?? 0
}

onMounted(load)
</script>

<template>
  <section class="page">
    <div class="page-heading">
      <div>
        <p class="eyebrow">权限管理</p>
        <h1>账号与权限</h1>
        <p class="page-description">维护管理台账号，并通过预置角色分配操作权限。</p>
      </div>
      <button v-if="can('accounts:write')" class="button primary" @click="openForm()">＋ 新增账号</button>
    </div>

    <div class="info-banner">
      <span class="info-icon">i</span>
      <span>
        角色为预置角色，权限点由后端统一维护。修改账号角色或停用账号会立即撤销该账号的登录会话。
      </span>
    </div>

    <div class="role-grid">
      <article v-for="role in roleOptions" :key="role.key" class="role-card">
        <div class="role-head">
          <strong>{{ role.label }}</strong>
          <code>{{ role.key }}</code>
        </div>
        <p class="role-count">{{ role.permissions.length }} 项权限</p>
        <ul class="role-permissions">
          <li v-for="permission in role.permissions" :key="permission">{{ permission }}</li>
        </ul>
      </article>
    </div>

    <div class="panel">
      <div class="panel-heading">
        <div><h2>账号列表</h2><span class="muted">{{ accounts.length }} 个账号</span></div>
        <button class="button secondary small" :disabled="loading" @click="load">
          <span :class="{ 'spin-icon': loading }">↻</span> 刷新
        </button>
      </div>
      <div class="table-wrap">
        <table>
          <thead>
            <tr>
              <th>用户名</th><th>显示名称</th><th>角色</th><th>权限数</th>
              <th>状态</th><th>更新时间</th><th class="align-right">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="account in accounts" :key="account.id">
              <td><strong>{{ account.username }}</strong></td>
              <td>{{ account.display_name || '—' }}</td>
              <td><span class="role-pill">{{ account.role_label }}</span></td>
              <td>{{ permissionCount(account.role) }}</td>
              <td>
                <span class="status-pill" :class="account.enabled ? 'success' : 'neutral'">
                  <i></i>{{ account.enabled ? '已启用' : '已停用' }}
                </span>
              </td>
              <td class="muted">{{ formatDate(account.updated_at) }}</td>
              <td class="align-right actions-cell">
                <template v-if="can('accounts:write')">
                  <button class="text-button" @click="openForm(account)">编辑</button>
                  <button class="text-button" @click="toggle(account)">{{ account.enabled ? '停用' : '启用' }}</button>
                  <button class="text-button danger-text" @click="remove(account)">删除</button>
                </template>
                <span v-else class="muted">只读</span>
              </td>
            </tr>
            <tr v-if="!loading && accounts.length === 0">
              <td colspan="7">
                <div class="empty-state">
                  <span class="empty-icon">◍</span>
                  <strong>还没有账号</strong>
                  <span>{{ can('accounts:write') ? '新建一个账号，开始分配操作权限。' : '当前账号为只读权限，暂无账号数据。' }}</span>
                  <button v-if="can('accounts:write')" class="button primary small" @click="openForm()">新增账号</button>
                </div>
              </td>
            </tr>
            <tr v-if="loading && accounts.length === 0">
              <td colspan="7"><div class="loading-panel"><span class="spinner"></span>正在加载账号列表…</div></td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <div v-if="dialogOpen" class="modal-backdrop" @click.self="dialogOpen = false">
      <form class="modal-card" @submit.prevent="save">
        <div class="modal-heading">
          <div><p class="eyebrow">账号配置</p><h2>{{ isEditing ? '编辑账号' : '新增账号' }}</h2></div>
          <button type="button" class="icon-button" aria-label="关闭" @click="dialogOpen = false">×</button>
        </div>
        <label class="field">
          <span>用户名 <b>*</b></span>
          <input v-model.trim="form.username" required maxlength="64" placeholder="用于登录管理台" />
        </label>
        <label class="field">
          <span>显示名称</span>
          <input v-model.trim="form.display_name" maxlength="128" placeholder="展示给其他运维人员" />
        </label>
        <label class="field">
          <span>角色 <b>*</b></span>
          <select v-model="form.role">
            <option v-for="role in roleOptions" :key="role.key" :value="role.key">
              {{ role.label }}（{{ role.key }}）
            </option>
          </select>
        </label>
        <label class="field">
          <span>{{ isEditing ? '重置密码' : '初始密码' }} <b v-if="!isEditing">*</b></span>
          <input v-model="form.password" type="password" autocomplete="new-password"
            :required="!isEditing" placeholder="留空表示不修改" />
          <small v-if="isEditing" class="field-hint">留空表示保持原密码不变</small>
        </label>
        <label class="switch-row"><input v-model="form.enabled" type="checkbox" /><span class="switch"></span><span>启用此账号</span></label>
        <div class="modal-actions">
          <button type="button" class="button secondary" @click="dialogOpen = false">取消</button>
          <button class="button primary" :disabled="busy">{{ busy ? '保存中…' : '保存账号' }}</button>
        </div>
      </form>
    </div>
  </section>
</template>

<style scoped>
.role-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
  gap: 14px;
  margin-bottom: 18px;
}

.role-card {
  padding: 16px 18px;
  border: 1px solid #e3e8f0;
  border-radius: 10px;
  background: #fff;
}

.role-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
}

.role-head strong {
  color: #1f2d4f;
  font-size: 14px;
}

.role-head code {
  color: #8a93a8;
  font-size: 11px;
}

.role-count {
  margin: 8px 0 10px;
  color: #5a6a90;
  font-size: 12px;
}

.role-permissions {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.role-permissions li {
  padding: 2px 7px;
  border-radius: 4px;
  color: #5a6a90;
  background: #f2f5ff;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 10.5px;
}

.role-pill {
  padding: 3px 9px;
  border-radius: 11px;
  color: #3f5cc4;
  background: #eef2ff;
  font-size: 11.5px;
  font-weight: 600;
}

.field-hint {
  margin-top: 5px;
  color: #8a93a8;
  font-size: 11px;
}
</style>
