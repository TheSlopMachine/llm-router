<script lang="ts">
  // What is left of one limit, a line for each of its scopes: a credential, a model, an exit. The
  // tightest scopes have a colour and a name; the others are thin neutral lines.
  import { CHART_NEUTRAL, CHART_TINTS, ChartFrame, ChartLegend, niceScale, scaleTicks, StepArea, VStack } from '@fuckyouryan/fui'
  import { formatPercent } from '$lib/format'
  import { t, tx } from '$lib/i18n.svelte'
  import type { MeterPoint } from '$lib/types'
  import type { BinRange } from './usage'

  let { labels, scopes, selected, onselect }: {
    labels: string[]
    /** the tightest first; the names differ */
    scopes: { name: string; points: MeterPoint[] }[]
    selected: BinRange | null
    onselect: (range: BinRange | null) => void
  } = $props()

  const scale = niceScale(0, 100, { intervals: 4 })
  const percent = (point: MeterPoint): number | null => (point.fraction === null ? null : point.fraction * 100)

  const named = $derived(scopes.slice(0, CHART_TINTS.length).map((scope, index) => ({ ...scope, tint: CHART_TINTS[index] })))
  const others = $derived(scopes.slice(CHART_TINTS.length).map((scope) => ({ ...scope, tint: CHART_NEUTRAL })))

  function tip(index: number) {
    return {
      title: labels[index],
      rows: named.map((scope) => {
        const value = percent(scope.points[index])
        return { label: scope.name, value: value === null ? '-' : formatPercent(value), tint: scope.tint }
      }),
    }
  }
</script>

<VStack>
  <ChartFrame
    label={t('metrics.level.remaining.label')}
    {labels}
    left={{ ticks: scaleTicks(scale, (value) => `${value}%`), title: tx('metrics.level.remaining_unit.label', { unit: '%' }) }}
    {tip}
    {selected}
    {onselect}
  >
    {#snippet children(plot)}
      <!-- the named lines are drawn last, over the others -->
      {#each [...others, ...named] as scope (scope.name)}
        <StepArea {plot} {scale} thin tint={scope.tint} levels={scope.points.map((point) => ({ value: percent(point) }))} />
      {/each}
    {/snippet}
  </ChartFrame>
  <ChartLegend series={[...named, ...(others.length > 0 ? [{ name: t('metrics.usage.other.label'), tint: CHART_NEUTRAL }] : [])]} />
</VStack>
