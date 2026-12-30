import { createRouter, createWebHistory } from 'vue-router'
import DashboardView from '../views/DashboardView.vue'
import SystemsView from '../views/SystemsView.vue'
import ServicesView from '../views/ServicesView.vue'
import LogsView from '../views/LogsView.vue'
import AccountsView from '../views/AccountsView.vue'
import AdminAuditView from '../views/AdminAuditView.vue'
import LoginView from '../views/LoginView.vue'
import { can, currentUser, restoreSession } from '../api/auth'
import type { Permission } from '../api/types'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', redirect: '/dashboard' },
    { path: '/login', component: LoginView, meta: { title: '登录', public: true } },
    { path: '/dashboard', component: DashboardView, meta: { title: '概览仪表盘', permission: 'logs:read' } },
    { path: '/systems', component: SystemsView, meta: { title: '系统管理', permission: 'systems:read' } },
    { path: '/services', component: ServicesView, meta: { title: '服务配置', permission: 'services:read' } },
    { path: '/logs', component: LogsView, meta: { title: '调用日志', permission: 'logs:read' } },
    { path: '/accounts', component: AccountsView, meta: { title: '账号与权限', permission: 'accounts:read' } },
    { path: '/admin-audit', component: AdminAuditView, meta: { title: '管理审计', permission: 'accounts:read' } },
    { path: '/:pathMatch(.*)*', redirect: '/dashboard' },
  ],
  scrollBehavior: () => ({ top: 0 }),
})

/**
 * Guards every navigation.
 *
 * A visitor without a session is sent to the sign-in screen. A visitor
 * whose role does not grant the permission of the target route is sent to
 * the dashboard instead, because the backend would refuse the request
 * anyway.
 */
router.beforeEach(async (to) => {
  const isPublic = Boolean(to.meta.public)
  if (!currentUser.value) {
    await restoreSession()
  }
  if (!currentUser.value) {
    return isPublic ? true : { path: '/login', query: { redirect: to.fullPath } }
  }
  if (isPublic) {
    return { path: '/dashboard' }
  }
  const permission = to.meta.permission as Permission | undefined
  if (permission && !can(permission)) {
    return { path: '/dashboard' }
  }
  return true
})

export default router
