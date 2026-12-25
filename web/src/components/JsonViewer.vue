<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(defineProps<{
  value: unknown
  label?: string
}>(), { label: 'JSON' })

const displayValue = computed(() => {
  if (props.value === null || props.value === undefined || props.value === '') return '无内容'
  if (typeof props.value === 'string') {
    try {
      return JSON.stringify(JSON.parse(props.value), null, 2)
    } catch {
      return props.value
    }
  }
  return JSON.stringify(props.value, null, 2) ?? String(props.value)
})

const highlightedValue = computed(() => {
  const tokenPattern = /("(?:\\.|[^"\\])*"(?=\s*:)|"(?:\\.|[^"\\])*"|\b(?:true|false|null)\b|-?\b\d+(?:\.\d+)?(?:[eE][+-]?\d+)?\b)/g
  const escapeHtml = (value: string) => value.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;')
  let result = ''
  let previous = 0
  for (const match of displayValue.value.matchAll(tokenPattern)) {
    const token = match[0]
    const index = match.index
    result += escapeHtml(displayValue.value.slice(previous, index))
    const type = token.startsWith('"')
      ? (/^\s*:/.test(displayValue.value.slice(index + token.length)) ? 'key' : 'string')
      : /^(true|false|null)$/.test(token) ? 'literal' : 'number'
    result += `<span class="json-${type}">${escapeHtml(token)}</span>`
    previous = index + token.length
  }
  return result + escapeHtml(displayValue.value.slice(previous))
})
</script>

<template>
  <div class="json-viewer">
    <div class="json-heading">{{ label }} <span>JSON</span></div>
    <pre><code v-html="highlightedValue"></code></pre>
  </div>
</template>
