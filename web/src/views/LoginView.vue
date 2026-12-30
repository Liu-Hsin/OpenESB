<script setup lang="ts">
import { ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { signIn } from '../api/auth'
import { ApiError } from '../api/client'

const route = useRoute()
const router = useRouter()

const username = ref('')
const password = ref('')
const busy = ref(false)
const error = ref('')

function redirectTarget(): string {
  const target = route.query.redirect
  return typeof target === 'string' && target.startsWith('/') && !target.startsWith('//') ? target : '/dashboard'
}

async function submit(): Promise<void> {
  if (busy.value) return
  if (!username.value.trim() || !password.value) {
    error.value = '请输入用户名与密码'
    return
  }
  busy.value = true
  error.value = ''
  try {
    await signIn(username.value.trim(), password.value)
    password.value = ''
    await router.replace(redirectTarget())
  } catch (cause) {
    error.value = cause instanceof ApiError ? cause.message : '登录失败，请稍后重试'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="login-screen">
    <form class="login-card" @submit.prevent="submit">
      <div class="login-brand">
        <span class="brand-mark">O</span>
        <div><strong>OpenESB</strong><small>管理控制台</small></div>
      </div>
      <p class="login-title">请登录以继续</p>
      <label class="field">
        <span>用户名</span>
        <input v-model.trim="username" autocomplete="username" placeholder="请输入用户名" autofocus />
      </label>
      <label class="field">
        <span>密码</span>
        <input v-model="password" type="password" autocomplete="current-password" placeholder="请输入密码" />
      </label>
      <small v-if="error" class="field-error login-error">{{ error }}</small>
      <button class="button primary login-button" type="submit" :disabled="busy">
        {{ busy ? '登录中…' : '登录' }}
      </button>
    </form>
  </div>
</template>

<style scoped>
.login-screen {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 100vh;
  padding: 24px;
  background: linear-gradient(160deg, #f5f7fb 0%, #eef2fa 60%, #e8eefb 100%);
}

.login-card {
  width: 100%;
  max-width: 380px;
  padding: 32px;
  border: 1px solid #e3e8f0;
  border-radius: 12px;
  background: #fff;
  box-shadow: 0 18px 48px rgba(31, 45, 79, 0.1);
}

.login-brand {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 26px;
}

.login-brand .brand-mark {
  display: grid;
  place-items: center;
  width: 40px;
  height: 40px;
  border-radius: 10px;
  color: #fff;
  background: linear-gradient(135deg, #5b7cf5, #8a6cf0);
  font-size: 19px;
  font-weight: 700;
}

.login-brand strong {
  display: block;
  color: #1f2d4f;
  font-size: 16px;
}

.login-brand small {
  display: block;
  margin-top: 2px;
  color: #78859b;
  font-size: 12px;
}

.login-title {
  margin: 0 0 18px;
  color: #35425a;
  font-size: 15px;
  font-weight: 600;
}

.login-error {
  display: block;
  margin-top: 12px;
}

.login-button {
  width: 100%;
  margin-top: 20px;
  justify-content: center;
}
</style>
