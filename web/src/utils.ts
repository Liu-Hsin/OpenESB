export function formatDate(value: number | string | null | undefined): string {
  if (value === null || value === undefined || value === '') return '—'
  let date: Date
  if (typeof value === 'number' || /^\d+$/.test(value)) {
    const numeric = Number(value)
    date = new Date(numeric < 100_000_000_000 ? numeric * 1000 : numeric)
  } else {
    date = new Date(value)
  }
  if (Number.isNaN(date.getTime())) return String(value)
  return new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'medium' }).format(date)
}

export function toUnixMillisecondsFromLocalInput(value: string): number | undefined {
  if (!value) return undefined
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? undefined : date.getTime()
}

export function statusLabel(status: string): string {
  return {
    OK: '成功',
    REJECTED: '已拒绝',
    UPSTREAM_ERROR: '上游错误',
    TIMEOUT: '超时',
  }[status] ?? status
}

export function statusClass(status: string): string {
  if (status === 'OK') return 'success'
  if (status === 'REJECTED') return 'neutral'
  return 'danger'
}
