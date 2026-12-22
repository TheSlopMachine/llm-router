<script lang="ts">
  // The Cost and Usage charts: a status line with a picker of the budget, balance or limit to
  // follow, and its level over the period.
  import { CHART_NEUTRAL, ContentUnavailable, HStack, LevelBar, Picker, remainingTint, Skeleton, Text, VStack, type Tint } from '@fuckyouryan/fui'
  import { formatCount, formatMoney, formatPercent } from '$lib/format'
  import { locale, t, tx } from '$lib/i18n.svelte'
  import { periodMoment } from '$lib/period'
  import type { MeterScopeState, MetricsUsage, ProviderMeter, SpendMeasure } from '$lib/types'
  import { balanceLevel, budgetLevel, latestValue, shareLevel, spendLevel, type Level } from './level'
  import LevelChart from './LevelChart.svelte'
  import { isBalance, SPEND_ONLY, type LevelSource, type Overview } from './overview.svelte'
  import ScopesChart from './ScopesChart.svelte'
  import { totalUsage, type BinRange } from './usage'

  let { overview, usage, labels, tintOf, charted, selected, onselect }: {
    overview: Overview
    usage: MetricsUsage
    labels: string[]
    tintOf: (model: string) => Tint
    /** the picked models leave this one in the charts */
    charted: (model: string) => boolean
    selected: BinRange | null
    onselect: (range: BinRange | null) => void
  } = $props()

  const source = $derived(overview.source)
  const history = $derived(overview.history)
  const spendOnly = $derived(overview.view === 'cost' && source === null)
  const currency = $derived(source?.kind === 'meter' ? source.meter.unit : 'USD')
  const spending = $derived(overview.view === 'cost')

  const level = $derived.by<Level | null>(() => {
    if (spendOnly) return spendLevel(usage, overview.measure, charted)
    if (history === null) return null
    if ('spend' in history) return budgetLevel(history.spend)
    const points = history.meters.series[0]?.points ?? []
    return spending ? balanceLevel(points) : shareLevel(points)
  })
  const latest = $derived(level === null ? null : latestValue(level))
  const percentLeft = $derived(
    level === null || latest === null || level.limit === null || level.limit <= 0 ? null : Math.max(0, Math.min(100, (latest / level.limit) * 100)),
  )
  const tint = $derived<Tint>(level?.rising ? CHART_NEUTRAL : percentLeft === null ? 'success' : remainingTint(percentLeft))

  const format = (value: number): string => (spending ? formatMoney(value, currency) : formatPercent(value))
  // as many decimals as the distance between two ticks has; money has none or its cents
  const formatTick = (value: number, step: number): string => {
    const decimals = String(Number(step.toPrecision(6))).split('.')[1]?.length ?? 0
    return spending ? formatMoney(value, currency, decimals === 1 ? 2 : decimals) : `${value.toFixed(decimals)}%`
  }

  const status = $derived.by(() => {
    if (level === null || latest === null) return ''
    if (level.rising) return tx('metrics.level.spent.hint', { amount: format(latest) })
    if (!spending) return tx('metrics.level.percent.hint', { remaining: format(latest), used: format(100 - latest) })
    if (level.limit === null) return tx('metrics.level.left.hint', { left: format(latest) })
    return latest < 0
      ? tx('metrics.level.over.hint', { amount: format(-latest), limit: format(level.limit) })
      : tx('metrics.level.left_of.hint', { left: format(latest), limit: format(level.limit) })
  })

  /** the next reset of the source; a past period has none */
  const reset = $derived.by(() => {
    if (source === null || usage.offset !== 0) return ''
    const moments = source.kind === 'budget'
      ? [source.budget.period_end]
      : source.meter.scopes.map((scope) => scope.resets_at)
    const next = moments.filter((moment) => moment !== undefined && moment !== null).sort((a, b) => Date.parse(a) - Date.parse(b))[0]
    return next === undefined ? '' : tx('metrics.level.resets.hint', { date: periodMoment(usage, next, locale()) })
  })

  const unpriced = $derived.by(() => {
    if (!spendOnly) return ''
    const totals = totalUsage(usage.bins).filter((total) => charted(total.model))
    const requests = totals.reduce((sum, total) => sum + total.requests, 0)
    // a failed request has nothing to charge
    const missing = totals.reduce((sum, total) => sum + Math.max(0, total.requests - total.errors - total.priced_requests), 0)
    return missing === 0 ? '' : tx('metrics.cost.unpriced.hint', { unpriced: formatCount(missing), total: formatCount(requests) })
  })

  const providerName = (id: string): string => overview.providers.find((provider) => provider.id === id)?.name ?? id
  const sourceLabel = (entry: LevelSource): string =>
    entry.kind === 'budget' ? entry.budget.name : `${providerName(entry.meter.provider_id)}: ${entry.meter.title}`
  const options = $derived(
    spending
      ? [{ value: SPEND_ONLY, label: t('metrics.cost.spend_only.label') }, ...overview.costSources.map((entry) => ({ value: entry.key, label: sourceLabel(entry) }))]
      : overview.meterSources.map((entry) => ({ value: entry.key, label: sourceLabel(entry) })),
  )

  /** what a scope belongs to: the credential by its label, then the model, group and exit */
  function scopeName(state: MeterScopeState | undefined, key: string): string {
    if (state === undefined) return key
    const credential = overview.credentials.find((entry) => entry.id === state.credential_id)?.label ?? state.credential_id
    return [credential, state.model, state.group, state.exit].filter(Boolean).join(' / ') || key
  }

  function scopesOf(meter: ProviderMeter, series: { scope_key: string }[]): string[] {
    const names = series.map((entry) => scopeName(meter.scopes.find((scope) => scope.scope_key === entry.scope_key), entry.scope_key))
    // two credentials may share a label
    return names.map((name, index) => (names.indexOf(name) === index ? name : `${name} (${names.slice(0, index).filter((other) => other === name).length + 1})`))
  }

  const scopes = $derived.by(() => {
    if (!overview.split || source?.kind !== 'meter' || history === null || !('meters' in history)) return null
    const names = scopesOf(source.meter, history.meters.series)
    const lowest = (points: { fraction: number | null }[]): number => points.findLast((point) => point.fraction !== null)?.fraction ?? 1
    return history.meters.series
      .map((series, index) => ({ name: names[index], points: series.points }))
      .sort((a, b) => lowest(a.points) - lowest(b.points))
  })
</script>

{#if !overview.sourcesLoaded}
  <Skeleton height="var(--app-usage-chart-h)" />
{:else if !spendOnly && source === null}
  <VStack minHeight="var(--app-usage-chart-h)" valign="center">
    <ContentUnavailable title={t('metrics.meter.empty')} />
  </VStack>
{:else}
  <VStack>
    <HStack valign="center" wrap>
      <VStack spacing="tight" grow>
        {#if scopes === null}<Text weight="medium">{status}</Text>{/if}
        {#if reset}<Text size="xs" foregroundStyle="secondary">{reset}</Text>{/if}
      </VStack>
      <HStack valign="center" wrap>
        {#if spendOnly}
          <Picker
            pickerStyle="segmented"
            size="sm"
            value={overview.measure}
            options={[{ value: 'charge', label: t('metrics.cost.charge.label') }, { value: 'value', label: t('metrics.cost.value.label') }]}
            ariaLabel={t('metrics.cost.measure.label')}
            onchange={(next) => (overview.measure = next as SpendMeasure)}
          />
        {:else if overview.splittable}
          <Picker
            pickerStyle="segmented"
            size="sm"
            value={overview.each ? 'each' : 'pooled'}
            options={[{ value: 'pooled', label: t('metrics.meter.pooled.label') }, { value: 'each', label: t('metrics.meter.each.label') }]}
            ariaLabel={t('metrics.meter.aggregate.label')}
            onchange={(next) => void overview.splitScopes(next === 'each')}
          />
        {/if}
        <!-- also with one choice: it names what the chart follows -->
        {#if options.length > 1 || !spending}
          <Picker
            size="sm"
            autoWidth
            value={source?.key ?? SPEND_ONLY}
            {options}
            ariaLabel={t(spending ? 'metrics.cost.source.label' : 'metrics.meter.source.label')}
            onchange={(key) => void overview.pickSource(key)}
          />
        {/if}
      </HStack>
    </HStack>
    {#if percentLeft !== null && scopes === null}<LevelBar percent={percentLeft} {tint} label={status} />{/if}
  </VStack>
  {#if !spendOnly && history === null}
    <Skeleton height="var(--app-usage-chart-h)" />
  {:else if scopes !== null}
    <ScopesChart {labels} {scopes} {selected} {onselect} />
  {:else if level !== null && latest !== null}
    <LevelChart
      {labels}
      {level}
      title={level.rising ? t('metrics.level.total_spent.label') : tx('metrics.level.remaining_unit.label', { unit: spending ? currency : '%' })}
      {tint}
      {tintOf}
      {format}
      {formatTick}
      {spending}
      {selected}
      {onselect}
    />
  {:else}
    <VStack minHeight="var(--app-usage-chart-h)" valign="center">
      <ContentUnavailable title={t('metrics.usage.empty')} />
    </VStack>
  {/if}
  {#if unpriced}<Text size="xs" foregroundStyle="secondary">{unpriced}</Text>{/if}
{/if}
