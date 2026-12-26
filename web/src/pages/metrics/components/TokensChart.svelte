<script lang="ts">
  // Input tokens over the middle line and output tokens under it, each on its own scale: input is
  // many times larger. The cached part of the input is the paler one, next to the line.
  import { CHART_TINTS, ChartFrame, MirroredBars, mirroredTicks, niceScale } from '@fuckyouryan/fui'
  import { formatCount, formatPercent } from '$lib/format'
  import { t } from '$lib/i18n.svelte'
  import type { MetricsModelUsage } from '$lib/types'
  import type { BinRange } from './usage'

  const [INPUT, OUTPUT] = CHART_TINTS
  const CACHED = `color-mix(in oklab, ${INPUT} 45%, var(--fui-surface))`

  let { labels, bins, selected, onselect }: {
    labels: string[]
    /** the charted models of each bin */
    bins: MetricsModelUsage[][]
    selected: BinRange | null
    onselect: (range: BinRange | null) => void
  } = $props()

  const points = $derived(
    bins.map((models) => ({
      input: models.reduce((total, model) => total + model.tokens_input, 0),
      cached: models.reduce((total, model) => total + model.tokens_cached_input, 0),
      output: models.reduce((total, model) => total + model.tokens_output, 0),
    })),
  )
  const up = $derived(niceScale(0, Math.max(...points.map((point) => point.input)), { intervals: 2, integer: true }))
  const down = $derived(niceScale(0, Math.max(...points.map((point) => point.output)), { intervals: 2, integer: true }))

  function tip(index: number) {
    const { input, cached, output } = points[index]
    return {
      title: labels[index],
      rows: [
        { label: t('metrics.usage.input.label'), value: formatCount(input), tint: INPUT },
        { label: t('metrics.usage.cached_input.label'), value: input === 0 ? '-' : formatPercent((cached / input) * 100) },
        { label: t('metrics.usage.output.label'), value: formatCount(output), tint: OUTPUT },
        { label: t('metrics.usage.total.label'), value: formatCount(input + output) },
        { label: t('metrics.usage.ratio.label'), value: output === 0 ? '-' : `${(input / output).toFixed(1)}:1` },
      ],
    }
  }
</script>

<ChartFrame
  label={t('metrics.usage.tokens.label')}
  grow
  {labels}
  left={{
    ticks: mirroredTicks(up, down, formatCount),
    title: t('metrics.usage.input.label'), tint: INPUT,
    footTitle: t('metrics.usage.output.label'), footTint: OUTPUT,
  }}
  {tip}
  {selected}
  {onselect}
>
  {#snippet children(plot)}
    <MirroredBars
      {plot}
      up={{ scale: up, tints: [CACHED, INPUT], values: points.map((point) => [point.cached, point.input - point.cached]) }}
      down={{ scale: down, tints: [OUTPUT], values: points.map((point) => [point.output]) }}
    />
  {/snippet}
</ChartFrame>
