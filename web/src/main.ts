import { createApp } from 'vue'
import App from './App.vue'
import router from './router'
import { restoreSession } from './api/auth'
import './styles/main.css'

// The stored session is restored before the first navigation so that a
// reload does not bounce the user back to the sign-in screen.
restoreSession().finally(() => {
  createApp(App).use(router).mount('#app')
})
