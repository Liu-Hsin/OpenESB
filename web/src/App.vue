<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'
import { toast } from './api/toast'

const route = useRoute()
const title = computed(() => String(route.meta.title ?? '管理台'))
const navigation = [
  { to: '/dashboard', label: '概览仪表盘', icon: '◫' },
  { to: '/systems', label: '系统管理', icon: '▦' },
  { to: '/services', label: '服务配置', icon: '⌘' },
  { to: '/logs', label: '调用日志', icon: '≋' },
]
</script>

<template>
  <div class="app-shell">
    <aside class="sidebar">
      <RouterLink class="brand" to="/dashboard">
        <span class="brand-mark">O</span>
        <span><strong>OpenESB</strong><small>管理控制台</small></span>
      </RouterLink>
      <div class="nav-caption">工作空间</div>
      <nav class="navigation" aria-label="主导航">
        <RouterLink v-for="item in navigation" :key="item.to" :to="item.to" class="nav-item">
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
        <div class="topbar-right"><span class="avatar">ES</span><span>运维管理</span></div>
      </header>
      <div class="view-container"><RouterView /></div>
    </main>
    <div class="toast-stack" aria-live="polite">
      <div v-for="message in toast.state.messages" :key="message.id" class="toast" :class="message.tone">
        <span>{{ message.tone === 'success' ? '✓' : '!' }}</span>
        <span>{{ message.text }}</span>
        <button class="toast-close" aria-label="关闭" @click="toast.dismiss(message.id)">×</button>
      </div>
    </div>
  </div>
</template>
