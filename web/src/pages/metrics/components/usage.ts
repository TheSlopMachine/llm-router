// Model usage of the metrics overview: totals over bins and the tint of each charted model.
import type { Tint } from '@fuckyouryan/fui'
import type { MetricsModelUsage, MetricsUsageBin } from '$lib/types'

/** a summed field of a model's usage that the chart can stack */
export type UsageMetric = 'requests' | 'tokens_input' | 'tokens_output' | 'errors'

/** the tints of the busiest models, busiest first; every other model is neutral. Not accent:
 *  the accent is a user setting and may match one of these. */
const MODEL_TINTS: Tint[] = ['info', 'teal', 'purple', 'orange', 'success']

/** the usage of each model summed over the bins, most requests first */
export function totalUsage(bins: MetricsUsageBin[]): MetricsModelUsage[] {
  const totals = new Map<string, MetricsModelUsage>()
  for (const bin of bins) {
    for (const usage of bin.models) {
      const total = totals.get(usage.model)
      if (total === undefined) {
        totals.set(usage.model, { ...usage })
        continue
      }
      total.requests += usage.requests
      total.errors += usage.errors
      total.tokens_input += usage.tokens_input
      total.tokens_output += usage.tokens_output
    }
  }
  return [...totals.values()].sort((a, b) => b.requests - a.requests || a.model.localeCompare(b.model))
}

/** the tint of each of the busiest models in `totals`, in their order */
export function modelTints(totals: MetricsModelUsage[]): Map<string, Tint> {
  return new Map(totals.slice(0, MODEL_TINTS.length).map((usage, index) => [usage.model, MODEL_TINTS[index]]))
}
