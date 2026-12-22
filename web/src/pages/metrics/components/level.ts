// A level over the bins of a period: what is left of a budget, a balance or a limit, or the running
// total of what was spent. The Cost and Usage charts draw it.
import { niceScale, type ChartScale } from '@fuckyouryan/fui'
import { t } from '$lib/i18n.svelte'
import type { MeterPoint, MetricsSpend, MetricsUsage, SpendMeasure } from '$lib/types'
import type { UsagePart } from './usage'

export interface LevelBin {
  /** at the end of the bin; null where it is unknown: before the first reading, after now */
  value: number | null
  used: number
  refill: number
  exhausted: boolean
  /** who used it, by model */
  parts: UsagePart[]
}

export interface Level {
  bins: LevelBin[]
  /** the full amount; null for a balance without one and for a running total */
  limit: number | null
  /** a running total that grows, instead of a remainder that falls */
  rising: boolean
}

export function budgetLevel(spend: MetricsSpend): Level {
  return {
    limit: spend.budget.amount_usd,
    rising: false,
    bins: spend.bins.map((bin) => ({
      value: bin.remaining_usd,
      used: bin.spent_usd,
      refill: bin.refill_usd,
      exhausted: bin.remaining_usd !== null && bin.remaining_usd <= 0,
      parts: bin.models.map((model) => ({ name: model.model, value: model.amount_usd })),
    })),
  }
}

/** the running total of what the charted models cost */
export function spendLevel(usage: MetricsUsage, measure: SpendMeasure, charted: (model: string) => boolean): Level {
  const now = Date.parse(usage.now)
  let total = 0
  return {
    limit: null,
    rising: true,
    bins: usage.bins.map((bin) => {
      const parts = bin.models
        .filter((model) => charted(model.model))
        .map((model) => ({ name: model.model, value: measure === 'charge' ? model.charge_usd : model.value_usd }))
      const used = parts.reduce((sum, part) => sum + part.value, 0)
      total += used
      return { value: Date.parse(bin.start) > now ? null : total, used, refill: 0, exhausted: false, parts }
    }),
  }
}

/** a balance in its currency */
export function balanceLevel(points: MeterPoint[]): Level {
  return {
    limit: points.findLast((point) => point.limit !== null)?.limit ?? null,
    rising: false,
    bins: points.map((point) => ({
      value: point.remaining,
      used: point.consumed.reduce((sum, entry) => sum + entry.amount, 0),
      refill: point.refill,
      exhausted: point.exhausted,
      parts: consumers(point, 1),
    })),
  }
}

/** a limit in percent. A meter that reports only its share has amounts without a limit: they split the drop. */
export function shareLevel(points: MeterPoint[]): Level {
  let previous: number | null = null
  return {
    limit: 100,
    rising: false,
    bins: points.map((point) => {
      const value = point.fraction === null ? null : point.fraction * 100
      const consumed = point.consumed.reduce((sum, entry) => sum + entry.amount, 0)
      const fall = value === null || previous === null ? 0 : Math.max(0, previous - value)
      previous = value
      if (point.limit !== null && point.limit > 0) {
        const share = 100 / point.limit
        return { value, used: consumed * share, refill: point.refill * share, exhausted: point.exhausted, parts: consumers(point, share) }
      }
      return { value, used: fall, refill: 0, exhausted: point.exhausted, parts: consumers(point, consumed > 0 ? fall / consumed : 0) }
    }),
  }
}

function consumers(point: MeterPoint, share: number): UsagePart[] {
  return point.consumed.map((entry) => ({ name: entry.model === '' ? t('metrics.level.outside.label') : entry.model, value: entry.amount * share }))
}

/** the last known value */
export function latestValue(level: Level): number | null {
  return level.bins.findLast((bin) => bin.value !== null)?.value ?? null
}

/** The scale of a level. A remainder that barely moved is drawn from above zero, so its steps show. */
export function levelScale(level: Level): ChartScale {
  const known = level.bins.filter((bin) => bin.value !== null)
  const values = known.flatMap((bin) => [bin.value as number, (bin.value as number) + (level.rising ? 0 : bin.used - bin.refill)])
  const most = Math.max(0, level.limit ?? 0, ...values)
  if (level.rising) return niceScale(0, most)
  const least = Math.min(most, ...values)
  if (least < 0) return niceScale(least, most)
  const bottom = least - (most - least) * 0.22
  return niceScale(bottom <= most * 0.18 || least === most ? 0 : bottom, most)
}
