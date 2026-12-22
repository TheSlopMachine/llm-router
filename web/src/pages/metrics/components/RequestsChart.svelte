<script lang="ts">
  // Requests per bin, stacked by model, over the error rate of the bin.
  import { CHART_ERROR, CHART_NEUTRAL, ChartFrame, niceScale, OverlayColumns, scaleTicks, StackedBars, type Tint } from '@fuckyouryan/fui'
  import { formatCount, formatPercent } from '$lib/format'
  import { t, tx } from '$lib/i18n.svelte'
  import type { MetricsModelUsage } from '$lib/types'
  import { tipSeries, type BinRange } from './usage'

  // the least top of the error axis, in percent: a rare error stays a low column
  const LEAST_ERROR_AXIS = 10

  let { labels, bins, tints, tintOf, selected, onselect }: {
    labels: string[]
    /** the charted models of each bin */
    bins: MetricsModelUsage[][]
    /** the stacking order, first at the bottom; every other model stacks on top as one neutral series */
    tints: Map<string, Tint>
    tintOf: (model: string) => Tint
    selected: BinRange | null
    onselect: (range: BinRange | null) => void
  } = $props()

  const sum = (models: MetricsModelUsage[], field: 'requests' | 'errors'): number => models.reduce((total, model) => total + model[field], 0)

  const names = $derived([...tints.keys()])
  const points = $derived(
    bins.map((models) => {
      const requests = sum(models, 'requests')
      const errors = sum(models, 'errors')
      return {
        requests,
        errors,
        rate: requests === 0 ? 0 : (errors / requests) * 100,
        values: [
          ...names.map((name) => sum(models.filter((model) => model.model === name), 'requests')),
          sum(models.filter((model) => !tints.has(model.model)), 'requests'),
        ],
      }
    }),
  )
  const scale = $derived(niceScale(0, Math.max(...points.map((point) => point.requests)), { intervals: 2, integer: true }))
  const rateScale = $derived(niceScale(0, Math.max(LEAST_ERROR_AXIS, ...points.map((point) => point.rate)), { intervals: 2 }))

  function tip(index: number) {
    const point = points[index]
    return {
      title: labels[index],
      rows: [
        { label: t('metrics.usage.requests.label'), value: formatCount(point.requests) },
        { label: t('metrics.usage.error_rate.label'), value: `${formatPercent(point.rate)} (${formatCount(point.errors)})`, tint: point.errors > 0 ? CHART_ERROR : undefined },
      ],
      series: tipSeries(
        bins[index].map((model) => ({
          name: model.model, value: model.requests, note: model.errors > 0 ? tx('metrics.usage.failed.hint', { count: formatCount(model.errors) }) : undefined,
        })),
        tintOf,
        formatCount,
      ),
      note: t('metrics.usage.no_requests.hint'),
    }
  }
</script>

<ChartFrame
  label={t('metrics.usage.requests.label')}
  {labels}
  left={{ ticks: scaleTicks(scale, formatCount), title: t('metrics.usage.requests.label') }}
  right={{ ticks: scaleTicks(rateScale, (value) => `${value}%`), title: t('metrics.usage.error_rate.label'), tint: CHART_ERROR }}
  {tip}
  {selected}
  {onselect}
>
  {#snippet children(plot)}
    <OverlayColumns {plot} scale={rateScale} values={points.map((point) => point.rate)} />
    <StackedBars {plot} {scale} tints={[...tints.values(), CHART_NEUTRAL]} values={points.map((point) => point.values)} />
  {/snippet}
</ChartFrame>
