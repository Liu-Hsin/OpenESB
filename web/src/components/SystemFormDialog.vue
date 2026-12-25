<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import type { System, SystemInput } from '../api/types'

const props = defineProps<{ modelValue: boolean; system: System | null }>()
const emit = defineEmits<{ close: []; save: [input: SystemInput] }>()
const busy = ref(false)
const form = reactive<SystemInput>({ system_code: '', system_name: '', description: '', enabled: true })
const preview = computed(() => `${window.location.origin}/Esb/Service/${form.system_code || '{system_code}'}`)

watch(() => [props.modelValue, props.system] as const, ([open, system]) => {
  if (!open) return
  Object.assign(form, system
    ? { system_code: system.system_code, system_name: system.system_name, description: system.description, enabled: system.enabled }
    : { system_code: '', system_name: '', description: '', enabled: true })
  busy.value = false
}, { immediate: true })

function submit(): void {
  if (busy.value) return
  busy.value = true
  emit('save', { ...form })
}

function resetBusy(): void {
  busy.value = false
}

defineExpose({ resetBusy })
</script>

<template>
  <div v-if="modelValue" class="modal-backdrop" @click.self="emit('close')">
    <form class="modal-card" @submit.prevent="submit">
      <div class="modal-heading">
        <div><p class="eyebrow">系统配置</p><h2>{{ system ? '编辑系统' : '新增系统' }}</h2></div>
        <button type="button" class="icon-button" aria-label="关闭" @click="emit('close')">×</button>
      </div>
      <label class="field"><span>系统简称 <b>*</b></span><input v-model.trim="form.system_code" required maxlength="64" placeholder="如 A" /></label>
      <label class="field"><span>系统名称 <b>*</b></span><input v-model.trim="form.system_name" required maxlength="128" placeholder="调用头 X-ESB-System-Name 对应值" /></label>
      <label class="field"><span>描述</span><textarea v-model.trim="form.description" rows="3" placeholder="填写系统用途或备注" /></label>
      <label class="switch-row"><input v-model="form.enabled" type="checkbox" /><span class="switch"></span><span>启用此系统</span></label>
      <div class="preview-box"><span>统一入口预览</span><code>{{ preview }}</code><small>必需请求头：X-ESB-System-Name、X-ESB-Request-Id、Service-Id</small></div>
      <div class="modal-actions"><button type="button" class="button secondary" @click="emit('close')">取消</button><button class="button primary" :disabled="busy">{{ busy ? '保存中…' : '保存系统' }}</button></div>
    </form>
  </div>
</template>
