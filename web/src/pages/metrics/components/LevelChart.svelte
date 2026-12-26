<script lang="ts">
  // What is left of a budget, a balance or a limit, bin by bin, or the running total of the spend.
  import { ChartFrame, scaleTicks, StepArea, type Tint } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'
  import { latestValue, levelScale, type Level } from './level'
  import { tipSeries, type BinRange } from './usage'

  let { labels, level, title, tint, tintOf, format, formatTick, spending, selected, onselect }: {
    labels: string[]
    level: Level
    /** names the axis */
    title: string
    tint: Tint
    tintOf: (model: string) => Tint
    format: (value: number) => string
    /** a tick label, given the distance between two ticks */
    formatTick: (value: number, step: number) => string
    /** the level is money, not units of a limit */
    spending: boolean
    selected: BinRange | null
    onselect: (range: BinRange | null) => void
  } = $props()

  const scale = $derived(levelScale(level))
  const refills = $derived(level.bins.some((bin) => bin.refill > 0))
  const latest = $derived(latestValue(level))
  // the used amounts summed up to and with each bin
  const totals = $derived.by(() => {
    let total = 0
    return level.bins.map((bin) => (total += bin.used))
  })

  function tip(index: number) {
    const bin = level.bins[index]
    const known = bin.value !== null
    const amount = (value: number): string => (known ? format(value) : '-')
    return {
      title: labels[index],
      rows: [
        ...(level.rising ? [] : [{ label: t('metrics.level.remaining.label'), value: bin.value === null ? '-' : format(bin.value), tint }]),
        { label: t(spending ? 'metrics.level.spent.label' : 'metrics.level.used.label'), value: amount(bin.used) },
        ...(refills ? [{ label: t('metrics.level.refill.label'), value: bin.refill > 0 ? `+${format(bin.refill)}` : '-' }] : []),
        { label: t(spending ? 'metrics.level.total_spent.label' : 'metrics.level.total_used.label'), value: amount(totals[index]) },
      ],
      series: tipSeries(bin.parts, tintOf, format),
      note: bin.used > 0 ? undefined : t(spending ? 'metrics.level.no_spend.hint' : 'metrics.level.no_use.hint'),
    }
  }
</script>

<ChartFrame
  label={title}
  grow
  {labels}
  left={{ ticks: scaleTicks(scale, (value) => formatTick(value, scale.ticks[1] - scale.ticks[0])), title, tint: level.rising ? undefined : tint }}
  right={latest === null ? undefined : { ticks: [{ at: Math.max(0, Math.min(1, (latest - scale.min) / (scale.max - scale.min))), label: format(latest) }], tint }}
  {tip}
  {selected}
  {onselect}
>
  {#snippet children(plot)}
    <StepArea
      {plot}
      {scale}
      {tint}
      rising={level.rising}
      levels={level.bins.map((bin) => ({ ...bin, parts: bin.parts.map((part) => ({ tint: tintOf(part.name), value: part.value })) }))}
    />
  {/snippet}
</ChartFrame>
