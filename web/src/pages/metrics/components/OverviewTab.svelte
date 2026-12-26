<script lang="ts">
  import { onMount } from 'svelte'
  import { Banner, Button, Card, CHART_NEUTRAL, ContentUnavailable, HStack, Picker, Section, VStack, type Tint } from '@fuckyouryan/fui'
  import { locale, t, tx, type TranslationKey } from '$lib/i18n.svelte'
  import { binStart } from '$lib/period'
  import { viewport } from '$lib/viewport.svelte'
  import type { MetricsFilters } from '$lib/types'
  import LiveToggle from '../../../components/LiveToggle.svelte'
  import LevelView from './LevelView.svelte'
  import MetricsFiltersRow from './MetricsFilters.svelte'
  import ModelUsageTable from './ModelUsageTable.svelte'
  import { Overview, type UsageView } from './overview.svelte'
  import RequestsChart from './RequestsChart.svelte'
  import TokensChart from './TokensChart.svelte'
  import { modelTints, totalUsage, type BinRange } from './usage'

  const LIVE_INTERVAL = 10_000

  const VIEWS: { value: UsageView; label: TranslationKey }[] = [
    { value: 'requests', label: 'metrics.usage.requests.label' },
    { value: 'tokens', label: 'metrics.usage.tokens.label' },
    { value: 'usage', label: 'metrics.usage.limits.label' },
    { value: 'cost', label: 'metrics.usage.cost.label' },
  ]

  const overview = new Overview()
  let live = $state(true)
  // A past period or finished custom range does not change.
  const liveAvailable = $derived(
    overview.filters.from !== undefined
      ? overview.bounds !== null && Date.parse(overview.bounds.to) > Date.parse(overview.bounds.now)
      : (overview.filters.offset ?? 0) === 0,
  )

  onMount(() => {
    void overview.refresh()
    const timer = window.setInterval(() => {
      if (live && liveAvailable && !document.hidden) void overview.refresh({ live: true })
    }, LIVE_INTERVAL)
    return () => clearInterval(timer)
  })

  const usage = $derived(overview.usage)
  // The period totals rank the models: their tints stay put while a slice is picked.
  const periodTotals = $derived(usage === null ? [] : totalUsage(usage.bins))

  // Picked models narrow the charts to themselves; none picked charts every model.
  let pickedModels = $state.raw<string[]>([])
  const charted = (model: string): boolean => pickedModels.length === 0 || pickedModels.includes(model)
  const tints = $derived(modelTints(periodTotals, pickedModels))
  const chartedTints = $derived(new Map([...tints].filter(([model]) => charted(model))))
  const tintOf = (model: string): Tint => chartedTints.get(model) ?? CHART_NEUTRAL

  const labels = $derived.by(() => {
    if (usage === null) return []
    const format = binStart(usage, locale())
    return usage.bins.map((bin) => (bin.approximate ? tx('metrics.usage.approximate.label', { start: format(bin.start) }) : format(bin.start)))
  })
  const chartedBins = $derived(usage === null ? [] : usage.bins.map((bin) => bin.models.filter((model) => charted(model.model))))
  const hasRequests = $derived(chartedBins.some((models) => models.length > 0))

  // The picked chart slice as bin start times (ms): a refresh that shifts the bins keeps it.
  let selection = $state.raw<{ from: number; to: number } | null>(null)
  const selectedBins = $derived.by<BinRange | null>(() => {
    const picked = selection
    if (usage === null || picked === null) return null
    const starts = usage.bins.map((bin) => Date.parse(bin.start))
    const from = starts.findIndex((start) => start >= picked.from)
    const to = starts.findLastIndex((start) => start <= picked.to)
    return from < 0 || to < from ? null : { from, to }
  })
  const tableRows = $derived(
    usage === null || selectedBins === null ? periodTotals : totalUsage(usage.bins.slice(selectedBins.from, selectedBins.to + 1)),
  )

  function selectBins(range: BinRange | null): void {
    selection = range === null || usage === null
      ? null
      : { from: Date.parse(usage.bins[range.from].start), to: Date.parse(usage.bins[range.to].start) }
  }

  function changeFilters(change: Partial<MetricsFilters>): void {
    selection = null
    // picked models stay over a period change; another provider has other models
    if (change.provider_id !== undefined) pickedModels = []
    void overview.filter(change)
  }

  const loading = $derived(usage === null && !overview.error)
</script>

{#if overview.error}
  <HStack valign="center">
    <VStack grow><Banner tint="danger" text={overview.error} /></VStack>
    <Button text={t('metrics.load.retry.action')} icon={{ name: 'refresh' }} onclick={() => void overview.refresh()} />
  </HStack>
{/if}

<HStack spacing="group" valign="end" wrap>
  <VStack grow>
    <MetricsFiltersRow
      filters={overview.filters}
      bounds={overview.bounds}
      providers={overview.providers}
      models={periodTotals.map((total) => total.model)}
      {pickedModels}
      onchange={changeFilters}
      onpickmodels={(models) => (pickedModels = models)}
    />
  </VStack>
  <LiveToggle
    live={live && liveAvailable}
    disabled={!liveAvailable}
    onchange={(next) => {
      live = next
      if (live) void overview.refresh()
    }}
  />
</HStack>

<Section title={t('metrics.usage.title')}>
  {#snippet actions()}
    <Picker
      pickerStyle="segmented"
      value={overview.view}
      onchange={(next) => void overview.show(next as UsageView)}
      options={VIEWS.map((view) => ({ value: view.value, label: t(view.label) }))}
      ariaLabel={t('metrics.usage.view.label')}
    />
  {/snippet}
  <Card>
    <VStack height="var(--app-usage-chart-h)" spacing="group">
      {#if usage === null}
        <!-- empty at fixed height while loading or after an error -->
      {:else if overview.view === 'cost' || overview.view === 'usage'}
        <LevelView {overview} {usage} {labels} tints={chartedTints} {tintOf} {charted} selected={selectedBins} onselect={selectBins} />
      {:else if !hasRequests}
        <VStack grow valign="center">
          <ContentUnavailable title={t('metrics.usage.empty')} caption={t('metrics.usage.empty_desc')} />
        </VStack>
      {:else if overview.view === 'requests'}
        <RequestsChart {labels} bins={chartedBins} tints={chartedTints} {tintOf} selected={selectedBins} onselect={selectBins} />
      {:else}
        <TokensChart {labels} bins={chartedBins} selected={selectedBins} onselect={selectBins} />
      {/if}
    </VStack>
  </Card>
</Section>

<!-- desktop: takes the height left in the page; mobile: 60vh so the list shows more than two cards -->
<Section
  title={t('metrics.usage.models.title')}
  count={usage === null ? undefined : tableRows.length}
  grow={!viewport.mobile}
  minHeight={viewport.mobile ? undefined : 'var(--app-section-min-h-compact)'}
>
  {#snippet actions()}
    {#if pickedModels.length > 0}
      <Button text={t('metrics.usage.reset_models.action')} onclick={() => (pickedModels = [])} />
    {/if}
    {#if selectedBins !== null}
      <Button text={t('metrics.usage.whole_range.action')} onclick={() => (selection = null)} />
    {/if}
  {/snippet}
  <ModelUsageTable
    rows={tableRows}
    {tints}
    {loading}
    picked={pickedModels}
    maxHeight={viewport.mobile ? '60vh' : undefined}
    onpick={(models) => (pickedModels = models)}
  />
</Section>
