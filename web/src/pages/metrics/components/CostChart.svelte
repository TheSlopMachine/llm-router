<script lang="ts">
  // Spend per bin, stacked by model in currency units.
  import { CHART_NEUTRAL, ChartFrame, niceScale, scaleTicks, StackedBars, type Tint } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'
  import type { Level } from './level'
  import { tipSeries, type BinRange } from './usage'

  let { labels, level, title, tint, tints, tintOf, format, formatTick, selected, onselect }: {
    labels: string[]
    level: Level
    /** names the axis */
    title: string
    tint: Tint
    /** stacking order, first at the bottom; other models share a neutral cap */
    tints: Map<string, Tint>
    tintOf: (model: string) => Tint
    format: (value: number) => string
    formatTick: (value: number, step: number) => string
    selected: BinRange | null
    onselect: (range: BinRange | null) => void
  } = $props()

  const names = $derived([...tints.keys()])
  const points = $derived(
    level.bins.map((bin) => {
      const known = new Map<string, number>()
      let other = 0
      for (const part of bin.parts) {
        if (tints.has(part.name)) known.set(part.name, (known.get(part.name) ?? 0) + part.value)
        else other += part.value
      }
      const values = [...names.map((name) => known.get(name) ?? 0), other]
      // Fall back to the bin total when a token budget has no per-model breakdown.
      if (bin.parts.length === 0 && bin.used > 0) values[values.length - 1] = bin.used
      return { spent: bin.used, remaining: bin.value, parts: bin.parts, values }
    }),
  )
  const scale = $derived(niceScale(0, Math.max(0, ...points.map((point) => point.spent)), { intervals: 3 }))

  function tip(index: number) {
    const point = points[index]
    return {
      title: labels[index],
      rows: [
        { label: t('metrics.level.spent.label'), value: format(point.spent) },
        ...(level.rising || point.remaining === null
          ? []
          : [{ label: t('metrics.level.remaining.label'), value: format(point.remaining), tint }]),
      ],
      series: tipSeries(point.parts, tintOf, format),
      note: point.spent > 0 ? undefined : t('metrics.level.no_spend.hint'),
    }
  }
</script>

<ChartFrame
  label={title}
  grow
  {labels}
  left={{ ticks: scaleTicks(scale, (value) => formatTick(value, scale.ticks[1] - scale.ticks[0])), title }}
  {tip}
  {selected}
  {onselect}
>
  {#snippet children(plot)}
    <StackedBars {plot} {scale} tints={[...tints.values(), CHART_NEUTRAL]} values={points.map((point) => point.values)} />
  {/snippet}
</ChartFrame>
