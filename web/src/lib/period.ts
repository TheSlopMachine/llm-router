// Calendar periods of the metrics views. The router computes every bound; this file only names
// and formats them in the router time zone.
import type { TranslationKey } from './i18n/types'
import type { MetricsPeriod, PeriodName } from './types'

export const PERIODS: ReadonlyArray<{ name: PeriodName; label: TranslationKey }> = [
  { name: 'hour', label: 'metrics.period.hour.label' },
  { name: 'day', label: 'metrics.period.day.label' },
  { name: 'week', label: 'metrics.period.week.label' },
  { name: 'month', label: 'metrics.period.month.label' },
  { name: 'year', label: 'metrics.period.year.label' },
]

const pad = (value: number): string => String(value).padStart(2, '0')

/** a zone without a known name as its distance from UTC: "+02:00" */
function fixedZone(period: MetricsPeriod): string {
  const minutes = Math.round(Math.abs(period.utc_offset_seconds) / 60)
  return `${period.utc_offset_seconds < 0 ? '-' : '+'}${pad(Math.floor(minutes / 60))}:${pad(minutes % 60)}`
}

/** the router zone for Intl; undefined is the browser's */
export function periodZone(period: MetricsPeriod): string | undefined {
  if (period.time_zone !== 'Local') return period.time_zone
  // A browser zone that agrees with the router also knows its clock changes; a fixed distance does not.
  if (zoneOffset(Date.parse(period.from), undefined) === period.utc_offset_seconds * 1000) return undefined
  return fixedZone(period)
}

/** the router zone as text: "Europe/Berlin" or "UTC+02:00" */
export function zoneTitle(period: MetricsPeriod): string {
  return period.time_zone === 'Local' ? `UTC${fixedZone(period)}` : period.time_zone
}

/** the dates of a period: "Dec 8, 14:00 - 15:00", "Dec 8 - 14, 2026", "November 2026" */
export function periodDates(period: MetricsPeriod, locale: string): string {
  const timeZone = periodZone(period)
  const from = new Date(period.from)
  const format = (options: Intl.DateTimeFormatOptions) => new Intl.DateTimeFormat(locale, { timeZone, ...options })
  switch (period.period) {
    case 'hour':
      return format({ month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }).formatRange(from, new Date(period.to))
    case 'day':
      return format({ month: 'short', day: 'numeric', year: 'numeric' }).format(from)
    case 'week':
      // `to` is the first moment of the next week
      return format({ month: 'short', day: 'numeric', year: 'numeric' }).formatRange(from, new Date(Date.parse(period.to) - 1))
    case 'month':
      return format({ month: 'long', year: 'numeric' }).format(from)
    case 'year':
      return format({ year: 'numeric' }).format(from)
  }
}

/** the start of a bin: a bin of a day needs no clock, a bin inside a day no date */
export function binStart(period: MetricsPeriod, locale: string): (start: string) => string {
  const dated = period.bin_width === '4h' || period.bin_width === '1d'
  const formatter = new Intl.DateTimeFormat(locale, {
    timeZone: periodZone(period),
    ...(dated ? { month: 'short', day: 'numeric' } : {}),
    ...(period.bin_width === '1d' ? {} : { hour: '2-digit', minute: '2-digit', hour12: false }),
  })
  return (start) => formatter.format(new Date(start))
}

/** a moment in the router time zone: "Dec 23, 14:00" */
export function periodMoment(period: MetricsPeriod, moment: string, locale: string): string {
  return new Intl.DateTimeFormat(locale, {
    timeZone: periodZone(period), month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false,
  }).format(new Date(moment))
}

/** the distance of a zone from UTC at a moment, in ms; without a zone, the browser's */
function zoneOffset(moment: number, timeZone: string | undefined): number {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric',
  }).formatToParts(moment)
  const value = (type: Intl.DateTimeFormatPartTypes): number => Number(parts.find((part) => part.type === type)?.value)
  const local = Date.UTC(value('year'), value('month') - 1, value('day'), value('hour'), value('minute'), value('second'))
  return local - Math.floor(moment / 1000) * 1000
}

/** the <input type="datetime-local"> value of a moment in a zone */
export function toDateTimeLocal(moment: number, timeZone: string | undefined): string {
  return new Date(moment + zoneOffset(moment, timeZone)).toISOString().slice(0, 19)
}

/** the moment of an <input type="datetime-local"> value in a zone, null when it is empty or invalid */
export function fromDateTimeLocal(text: string, timeZone: string | undefined): number | null {
  const local = Date.parse(`${text}Z`)
  if (Number.isNaN(local)) return null
  // The offset depends on the moment itself: the second pass corrects a guess across a clock change.
  const guess = local - zoneOffset(local, timeZone)
  return local - zoneOffset(guess, timeZone)
}
