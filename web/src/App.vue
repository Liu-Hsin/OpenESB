<script setup lang="ts">
import { computed, watch } from 'vue'
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router'
import { can, currentUser, signOut } from './api/auth'
import { toast } from './api/toast'
import type { Permission } from './api/types'

const route = useRoute()
const router = useRouter()
const title = computed(() => String(route.meta.title ?? '管理台'))
const isPublic = computed(() => Boolean(route.meta.public))
const user = currentUser

watch(user, (next) => {
  if (!next && !isPublic.value) {
    void router.replace({ path: '/login', query: { redirect: route.fullPath } })
  }
})

const navigation = [
  { to: '/dashboard', label: '概览仪表盘', icon: '◫', permission: 'logs:read' as Permission },
  { to: '/systems', label: '系统管理', icon: '▦', permission: 'systems:read' as Permission },
  { to: '/services', label: '服务配置', icon: '⌘', permission: 'services:read' as Permission },
  { to: '/logs', label: '调用日志', icon: '≋', permission: 'logs:read' as Permission },
  { to: '/accounts', label: '账号与权限', icon: '◍', permission: 'accounts:read' as Permission },
  { to: '/admin-audit', label: '管理审计', icon: '☰', permission: 'accounts:read' as Permission },
]

const visibleNavigation = computed(() => navigation.filter((item) => can(item.permission)))

const avatarText = computed(() => {
  const name = user.value?.display_name || user.value?.username || ''
  return name ? name.slice(0, 2).toUpperCase() : '—'
})

async function handleSignOut(): Promise<void> {
  try {
    await signOut()
  } catch {
    // The global API toast reports the backend error.
  }
}
</script>

<template>
  <RouterView v-if="isPublic" />
  <div v-else class="app-shell">
    <aside class="sidebar">
      <RouterLink class="brand" to="/dashboard">
        <span class="brand-mark">O</span>
        <span><strong>OpenESB</strong><small>管理控制台</small></span>
      </RouterLink>
      <div class="nav-caption">工作空间</div>
      <nav class="navigation" aria-label="主导航">
        <RouterLink v-for="item in visibleNavigation" :key="item.to" :to="item.to" class="nav-item">
          <span class="nav-icon">{{ item.icon }}</span>
          <span>{{ item.label }}</span>
        </RouterLink>
      </nav>
      <div class="sidebar-footer">
        <span class="status-dot"></span>
        <span>管理服务</span>
        <span class="status-live">在线</span>
      </div>
    </aside>
    <main class="main-area">
      <header class="topbar">
        <div class="breadcrumb">OpenESB <span>/</span> <strong>{{ title }}</strong></div>
        <div class="topbar-right">
          <span class="user-role">{{ user?.role_label || '未登录' }}</span>
          <span class="avatar">{{ avatarText }}</span>
          <span>{{ user?.display_name || user?.username || '运维管理' }}</span>
          <button class="text-button topbar-signout" @click="handleSignOut">退出</button>
        </div>
      </header>
      <div class="view-container"><RouterView /></div>
    </main>
  </div>
  <div class="toast-stack" aria-live="polite">
    <div v-for="message in toast.state.messages" :key="message.id" class="toast" :class="message.tone">
      <span>{{ message.tone === 'success' ? '✓' : '!' }}</span>
      <span>{{ message.text }}</span>
      <button class="toast-close" aria-label="关闭" @click="toast.dismiss(message.id)">×</button>
    </div>
  </div>
</template>

<style scoped>
.user-role {
  padding: 2px 8px;
  border-radius: 10px;
  color: #3f5cc4;
  background: #eef2ff;
  font-size: 11px;
  font-weight: 600;
}

.topbar-signout {
  margin-left: 4px;
}
</style>
