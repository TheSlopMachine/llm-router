// Display formatting helpers owned by lib, not by page markup.
import { locale } from './i18n/index'

/** a count in the UI locale, shortened from ten thousand on: 12345 as 12.3K */
export function formatCount(value: number): string {
  const compact = Math.abs(value) >= 10_000
  return new Intl.NumberFormat(locale(), compact ? { notation: 'compact', maximumFractionDigits: 1 } : {}).format(value)
}

export function formatDisableReason(reason: string | null | undefined): string {
  return reason ? `: ${reason}` : ''
}

export function formatLatency(ms: number | undefined): string {
  if (ms == null) return '—'
  if (ms < 1000) return `${Math.round(ms)}ms`
  return `${(ms / 1000).toFixed(1)}s`
}

export function formatNanoLatency(nanoseconds: number): string {
  return formatLatency(nanoseconds / 1_000_000)
}

/** a percent with one decimal */
export function formatPercent(value: number): string {
  return `${value.toFixed(1)}%`
}

/** byte counts as KB, MB or GB with `digits` decimals (one by default) */
export function formatBytes(bytes: number, digits = 1): string {
  if (bytes < 1024) return `${Math.round(bytes)} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let value = bytes / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit++
  }
  return `${value.toFixed(digits)} ${units[unit]}`
}
