// Model usage of the metrics overview: totals over bins, and the tint of each charted model.
import { CHART_NEUTRAL, CHART_TINTS, type ChartTipContent, type Tint } from '@fuckyouryan/fui'
import { n } from '$lib/i18n.svelte'
import type { MetricsModelUsage, MetricsUsageBin } from '$lib/types'

/** A tooltip names this many models, largest first, and sums the rest in one line. */
const TIP_MODELS = 5

/** picked bins of a chart, both ends included */
export type BinRange = { from: number; to: number }

/** the usage of each model summed over the bins, most requests first */
export function totalUsage(bins: MetricsUsageBin[]): MetricsModelUsage[] {
  const totals = new Map<string, MetricsModelUsage>()
  for (const bin of bins) {
    for (const usage of bin.models) {
      const total = totals.get(usage.model)
      totals.set(usage.model, total === undefined ? usage : addUsage(total, usage))
    }
  }
  return [...totals.values()].sort((a, b) => b.requests - a.requests || a.model.localeCompare(b.model))
}

function addUsage(total: MetricsModelUsage, usage: MetricsModelUsage): MetricsModelUsage {
  return {
    model: total.model,
    requests: total.requests + usage.requests,
    errors: total.errors + usage.errors,
    tokens_input: total.tokens_input + usage.tokens_input,
    tokens_output: total.tokens_output + usage.tokens_output,
    tokens_cached_input: total.tokens_cached_input + usage.tokens_cached_input,
    tokens_cache_write: total.tokens_cache_write + usage.tokens_cache_write,
    tokens_reasoning: total.tokens_reasoning + usage.tokens_reasoning,
    value_usd: total.value_usd + usage.value_usd,
    charge_usd: total.charge_usd + usage.charge_usd,
    overage_usd: total.overage_usd + usage.overage_usd,
    priced_requests: total.priced_requests + usage.priced_requests,
    estimated_requests: total.estimated_requests + usage.estimated_requests,
    reported_requests: total.reported_requests + usage.reported_requests,
  }
}

/** The tints of the charted models: the busiest ones, busiest first. A picked model outside them
 *  takes a colour no picked model has; a busy model that is not picked keeps its own while it is
 *  free. Every model without an entry is neutral. */
export function modelTints(totals: MetricsModelUsage[], picked: string[]): Map<string, Tint> {
  const busiest = new Map(totals.slice(0, CHART_TINTS.length).map((usage, index) => [usage.model, CHART_TINTS[index]]))
  if (picked.length === 0) return busiest
  const kept = new Map([...busiest].filter(([model]) => picked.includes(model)))
  const free = CHART_TINTS.filter((tint) => ![...kept.values()].includes(tint))
  const added = totals
    .filter((usage) => picked.includes(usage.model) && !kept.has(usage.model))
    .slice(0, free.length)
    .map((usage, index): [string, Tint] => [usage.model, free[index]])
  const taken = new Set(added.map(([, tint]) => tint))
  return new Map([...[...busiest].filter(([model, tint]) => kept.has(model) || !taken.has(tint)), ...added])
}

export interface UsagePart {
  name: string
  value: number
  note?: string
}

/** the breakdown of a tooltip: the largest parts by name, the rest as one line */
export function tipSeries(parts: UsagePart[], tintOf: (model: string) => Tint, format: (value: number) => string): NonNullable<ChartTipContent['series']> {
  const ranked = parts.filter((part) => part.value > 0).sort((a, b) => b.value - a.value)
  const rest = ranked.slice(TIP_MODELS)
  const series = ranked.slice(0, TIP_MODELS).map((part) => ({ name: part.name, value: format(part.value), tint: tintOf(part.name), note: part.note }))
  if (rest.length === 0) return series
  const others = rest.reduce((total, part) => total + part.value, 0)
  return [...series, { name: n(rest.length, 'metrics.usage.more.one', 'metrics.usage.more.many'), value: format(others), tint: CHART_NEUTRAL, note: undefined }]
}
