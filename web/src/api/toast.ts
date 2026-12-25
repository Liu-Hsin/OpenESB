import { reactive } from 'vue'

export interface ToastMessage {
  id: number
  text: string
  tone: 'success' | 'error'
}

const state = reactive<{ messages: ToastMessage[] }>({ messages: [] })
let nextId = 0

function show(text: string, tone: ToastMessage['tone']): void {
  const id = ++nextId
  state.messages.push({ id, text, tone })
  window.setTimeout(() => dismiss(id), 4500)
}

function dismiss(id: number): void {
  state.messages = state.messages.filter((message) => message.id !== id)
}

export const toast = {
  state,
  success: (text: string) => show(text, 'success'),
  error: (text: string) => show(text, 'error'),
  dismiss,
}
