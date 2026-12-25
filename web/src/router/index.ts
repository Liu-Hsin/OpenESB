import { createRouter, createWebHistory } from 'vue-router'
import DashboardView from '../views/DashboardView.vue'
import SystemsView from '../views/SystemsView.vue'
import ServicesView from '../views/ServicesView.vue'
import LogsView from '../views/LogsView.vue'

const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', redirect: '/dashboard' },
    { path: '/dashboard', component: DashboardView, meta: { title: '概览仪表盘' } },
    { path: '/systems', component: SystemsView, meta: { title: '系统管理' } },
    { path: '/services', component: ServicesView, meta: { title: '服务配置' } },
    { path: '/logs', component: LogsView, meta: { title: '调用日志' } },
    { path: '/:pathMatch(.*)*', redirect: '/dashboard' },
  ],
  scrollBehavior: () => ({ top: 0 }),
})

export default router
