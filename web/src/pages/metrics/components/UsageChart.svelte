<script lang="ts">
  import { Card, HStack, Histogram, ProgressView, StatusDot, Text, VStack, Wrap, type Tint } from '@fuckyouryan/fui'
  import { formatCount } from '$lib/format'
  import { locale, n, t, tx } from '$lib/i18n.svelte'
  import { periodZone } from '$lib/period'
  import type { MetricsModelUsage, MetricsUsage } from '$lib/types'
  import type { UsageMetric } from './usage'

  // The tip of a bin names this many models, busiest first, and sums the rest in one line.
  const TIP_MODELS = 5

  type Range = { from: number; to: number }

  let { usage, loading, tints, metric, selected, onselect }: {
    /** null while loading or after a failed load */
    usage: MetricsUsage | null
    loading: boolean
    /** the charted models and their tints; every other model stacks as one neutral series */
    tints: Map<string, Tint>
    metric: UsageMetric
    /** the picked bin range */
    selected: Range | null
    onselect: (range: Range | null) => void
  } = $props()

  // A bin of a day needs no clock, a bin inside a day no date.
  const formatter = $derived(
    new Intl.DateTimeFormat(locale(), {
      timeZone: usage === null ? undefined : periodZone(usage),
      ...(usage?.bin_width === '4h' || usage?.bin_width === '1d' ? { month: 'short', day: 'numeric' } : {}),
      ...(usage?.bin_width === '1d' ? {} : { hour: '2-digit', minute: '2-digit', hour12: false }),
    }),
  )

  const usageBins = $derived(usage === null ? [] : usage.bins)
  const outside = (model: MetricsModelUsage): boolean => !tints.has(model.model)
  const hasOther = $derived(usageBins.some((bin) => bin.models.some((model) => outside(model) && model[metric] > 0)))
  const series = $derived([
    ...[...tints].map(([model, tint]) => ({ name: model, tint })),
    ...(hasOther ? [{ name: t('metrics.usage.other.label'), tint: 'neutral' as Tint }] : []),
  ])

  const sum = (models: MetricsModelUsage[]): number => models.reduce((total, model) => total + model[metric], 0)

  const bins = $derived(
    usageBins.map((bin) => {
      const values = [...tints.keys()].map((name) => sum(bin.models.filter((model) => model.model === name)))
      if (hasOther) values.push(sum(bin.models.filter(outside)))
      const ranked = bin.models.filter((model) => model[metric] > 0).sort((a, b) => b[metric] - a[metric])
      const rest = ranked.slice(TIP_MODELS)
      const tip = ranked.slice(0, TIP_MODELS).map((model) => ({ name: model.model, tint: tints.get(model.model) ?? 'neutral', value: model[metric] }))
      if (rest.length > 0) {
        tip.push({ name: n(rest.length, 'metrics.usage.more.one', 'metrics.usage.more.many'), tint: 'neutral', value: sum(rest) })
      }
      const start = formatter.format(new Date(bin.start))
      return { label: bin.approximate ? tx('metrics.usage.approximate.label', { start }) : start, values, tip }
    }),
  )
  const hasData = $derived(bins.some((bin) => bin.values.some((value) => value > 0)))
</script>

<!-- one height for loading, empty and filled: the page below never jumps -->
<Card>
  <VStack minHeight="var(--app-usage-chart-min-h)" valign={usage === null ? 'center' : 'start'}>
    {#if usage === null}
      <!-- a failed load leaves the card empty: its banner says why -->
      {#if loading}<HStack halign="center"><ProgressView /></HStack>{/if}
    {:else}
      <Histogram {bins} {series} height={180} locale={locale()} format={formatCount} label={t('metrics.usage.title')} {selected} {onselect} />
      {#if hasData}
        <Wrap spacing="group">
          {#each series as entry (entry.name)}
            <HStack spacing="tight">
              <StatusDot tint={entry.tint} />
              <Text size="xs" foregroundStyle="secondary">{entry.name}</Text>
            </HStack>
          {/each}
        </Wrap>
      {:else}
        <Text size="xs" foregroundStyle="secondary">{t('metrics.usage.empty')}</Text>
      {/if}
    {/if}
  </VStack>
</Card>
