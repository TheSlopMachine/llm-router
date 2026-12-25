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

export const DATE_DMY_REGEX = '^\\s*(0?[1-9]|[12]\\d|3[01])\\.(0?[1-9]|1[0-2])\\.(\\d{2}|\\d{4})\\s*$'
export const TIME_HHMM_REGEX = '^\\s*([01]?\\d|2[0-3]):[0-5]\\d\\s*$'

const DATE_DMY_RE = new RegExp(DATE_DMY_REGEX)
const TIME_HHMM_RE = new RegExp(TIME_HHMM_REGEX)

/** YYYY-MM-DD -> DD.MM.YYYY */
export function formatDateDMY(isoDate: string): string {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(isoDate)) return ''
  const [year, month, day] = isoDate.split('-')
  return `${day}.${month}.${year}`
}

/** D.M.YY or DD.MM.YYYY -> YYYY-MM-DD, or null when malformed or not a real calendar date */
export function parseDateDMY(text: string): string | null {
  const match = DATE_DMY_RE.exec(text)
  if (!match) return null
  const day = Number(match[1])
  const month = Number(match[2])
  const rawYear = Number(match[3])
  const year = match[3].length === 2 ? 2000 + rawYear : rawYear
  const check = new Date(Date.UTC(year, month - 1, day))
  if (check.getUTCFullYear() !== year || check.getUTCMonth() !== month - 1 || check.getUTCDate() !== day) {
    return null
  }
  return `${String(year).padStart(4, '0')}-${pad(month)}-${pad(day)}`
}

/** H:MM or HH:MM -> HH:MM, or null when malformed */
export function parseTimeHHMM(text: string): string | null {
  if (!TIME_HHMM_RE.test(text)) return null
  const [hourText, minuteText] = text.trim().split(':')
  return `${pad(Number(hourText))}:${minuteText}`
}

export type PeriodPresetId = PeriodName | '3h' | '12h'

/** computes DD.MM.YYYY + HH:MM bounds for a preset in the router time zone */
export function presetRange(
  preset: PeriodPresetId,
  nowMs: number,
  timeZone: string | undefined,
  weekStart: number,
): { fromDate: string; fromTime: string; toDate: string; toTime: string } {
  const iso = (d: Date): string => `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`
  const todayISO = toISODate(nowMs, timeZone)
  const [year, month, day] = todayISO.split('-').map(Number)
  const nowTime = toTimeHHMM(nowMs, timeZone)

  switch (preset) {
    case 'hour': {
      const hour = nowTime.slice(0, 2)
      return { fromDate: formatDateDMY(todayISO), fromTime: `${hour}:00`, toDate: formatDateDMY(todayISO), toTime: `${hour}:59` }
    }
    case '3h':
    case '12h': {
      const hours = preset === '3h' ? 3 : 12
      const startMs = nowMs - hours * 3_600_000
      return {
        fromDate: formatDateDMY(toISODate(startMs, timeZone)),
        fromTime: toTimeHHMM(startMs, timeZone),
        toDate: formatDateDMY(todayISO),
        toTime: nowTime,
      }
    }
    case 'day':
      return { fromDate: formatDateDMY(todayISO), fromTime: '00:00', toDate: formatDateDMY(todayISO), toTime: '23:59' }
    case 'week': {
      const normalized = ((weekStart % 7) + 7) % 7
      const todayDate = new Date(Date.UTC(year, month - 1, day))
      const back = (todayDate.getUTCDay() - normalized + 7) % 7
      const start = new Date(Date.UTC(year, month - 1, day - back))
      const end = new Date(Date.UTC(year, month - 1, day - back + 6))
      return { fromDate: formatDateDMY(iso(start)), fromTime: '00:00', toDate: formatDateDMY(iso(end)), toTime: '23:59' }
    }
    case 'month': {
      const start = new Date(Date.UTC(year, month - 1, 1))
      const end = new Date(Date.UTC(year, month, 0))
      return { fromDate: formatDateDMY(iso(start)), fromTime: '00:00', toDate: formatDateDMY(iso(end)), toTime: '23:59' }
    }
    case 'year':
      return { fromDate: `01.01.${year}`, fromTime: '00:00', toDate: `31.12.${year}`, toTime: '23:59' }
  }
}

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

/** weekday name to 0 (Sunday) .. 6 (Saturday) */
export function weekdayNumber(name: string): number {
  const days = ['sunday', 'monday', 'tuesday', 'wednesday', 'thursday', 'friday', 'saturday']
  const index = days.indexOf(name.toLowerCase())
  return index >= 0 ? index : 1
}

/** the dates of a period: "Dec 8, 14:00 - 15:00", "Dec 8 - 14, 2026", "November 2026" */
export function periodDates(period: MetricsPeriod, locale: string): string {
  const timeZone = periodZone(period)
  const from = new Date(period.from)
  const last = new Date(Date.parse(period.to) - 1)
  const format = (options: Intl.DateTimeFormatOptions) => new Intl.DateTimeFormat(locale, { timeZone, ...options })
  switch (period.period) {
    case 'hour':
      return format({ month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }).formatRange(from, new Date(period.to))
    case 'day':
      return format({ month: 'short', day: 'numeric', year: 'numeric' }).format(from)
    case 'week':
      // `to` is the first moment of the next week
      return format({ month: 'short', day: 'numeric', year: 'numeric' }).formatRange(from, last)
    case 'month':
      return format({ month: 'long', year: 'numeric' }).format(from)
    case 'year':
      return format({ year: 'numeric' }).format(from)
    case 'custom': {
      const fromDate = toISODate(period.from, timeZone)
      const toDate = toISODate(Date.parse(period.to) - 1, timeZone)
      return fromDate === toDate
        ? format({ month: 'short', day: 'numeric', year: 'numeric' }).format(from)
        : format({ month: 'short', day: 'numeric', year: 'numeric' }).formatRange(from, last)
    }
  }
}

/** YYYY-MM-DD of a moment in the given time zone */
export function toISODate(moment: string | number, timeZone: string | undefined): string {
  const ms = typeof moment === 'string' ? Date.parse(moment) : moment
  return new Date(ms + zoneOffset(ms, timeZone)).toISOString().slice(0, 10)
}

/** HH:MM of a moment in the given time zone */
export function toTimeHHMM(moment: string | number, timeZone: string | undefined): string {
  const ms = typeof moment === 'string' ? Date.parse(moment) : moment
  return new Date(ms + zoneOffset(ms, timeZone)).toISOString().slice(11, 16)
}

/** converts YYYY-MM-DD + HH:MM in a zone to an epoch ms timestamp */
export function dateTimeToEpoch(dateISO: string, timeHHMM: string, timeZone: string | undefined, endOfMinute = false): number | null {
  const suffix = endOfMinute ? ':59' : ':00'
  const epoch = fromDateTimeLocal(`${dateISO}T${timeHHMM || (endOfMinute ? '23:59' : '00:00')}${suffix}`, timeZone)
  return epoch === null ? null : endOfMinute ? epoch + 999 : epoch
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
