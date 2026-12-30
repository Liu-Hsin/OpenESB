<script setup lang="ts">
import { ref, watch } from 'vue'
import { VueDatePicker } from '@vuepic/vue-datepicker'
import '@vuepic/vue-datepicker/dist/main.css'
import { zhCN } from 'date-fns/locale'

type RangeValue = [string, string]

const props = defineProps<{ modelValue: RangeValue }>()
const emit = defineEmits<{ 'update:modelValue': [value: RangeValue]; change: [] }>()

function parseLocal(value: string): Date | null {
  if (!value) return null
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? null : date
}

function pad(value: number): string {
  return String(value).padStart(2, '0')
}

function formatLocal(date: Date): string {
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function toDates(value: RangeValue): Date[] | null {
  const start = parseLocal(value[0])
  const end = parseLocal(value[1])
  return start && end ? [start, end] : null
}

const internal = ref<Date[] | null>(toDates(props.modelValue))

watch(
  () => props.modelValue,
  (value) => {
    const next = toDates(value)
    if (next === null && internal.value === null) return
    if (
      next &&
      internal.value &&
      internal.value.length === next.length &&
      internal.value[0].getTime() === next[0].getTime() &&
      internal.value[1].getTime() === next[1].getTime()
    ) {
      return
    }
    internal.value = next
  },
)

watch(internal, (value) => {
  if (!value || value.length === 0) {
    if (props.modelValue[0] || props.modelValue[1]) {
      emit('update:modelValue', ['', ''])
      emit('change')
    }
    return
  }
  if (value.length < 2) return
  const next: RangeValue = [formatLocal(value[0]), formatLocal(value[1])]
  if (next[0] === props.modelValue[0] && next[1] === props.modelValue[1]) return
  emit('update:modelValue', next)
  emit('change')
})
</script>

<template>
  <div class="range-picker">
    <VueDatePicker
      v-model="internal"
      range
      :enable-time-picker="true"
      :time-config="{ enableSeconds: false, is24: true, minutesIncrement: 1, hoursIncrement: 1 }"
      :multi-calendars="true"
      :auto-apply="false"
      :clearable="false"
      :locale="zhCN"
      :formats="{ input: 'yyyy-MM-dd HH:mm' }"
      :text-input="{ rangeSeparator: ' 至 ' }"
      placeholder="开始 — 结束时间"
      :action-row="{ selectBtnLabel: '查询', cancelBtnLabel: '取消' }"
    />
  </div>
</template>
