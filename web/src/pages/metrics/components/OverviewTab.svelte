<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import type { MetricsFilters, MetricsPeriod, MetricsUsage, Provider } from '$lib/types'
  import { t, tx, type TranslationKey } from '$lib/i18n.svelte'
  import { zoneTitle } from '$lib/period'
  import { Banner, Button, HStack, Picker, Section, SelectionBar, Text, VStack } from '@fuckyouryan/fui'
  import LiveToggle from '../../../components/LiveToggle.svelte'
  import MetricsFiltersCmp from './MetricsFilters.svelte'
  import ModelUsageTable from './ModelUsageTable.svelte'
  import UsageChart from './UsageChart.svelte'
  import { modelTints, totalUsage, type UsageMetric } from './usage'

  let filters = $state.raw<MetricsFilters>({ provider_id: '', model: '', period: 'hour', offset: 0 })

  let usage = $state.raw<MetricsUsage | null>(null)
  // The bounds of the last loaded period; they stay while another one loads.
  let bounds = $state.raw<MetricsPeriod | null>(null)
  let metric = $state<UsageMetric>('requests')
  // The picked chart slice as bin start times (ms): a refresh that shifts the bins keeps it.
  let selection = $state<{ from: number; to: number } | null>(null)
  let loading = $state(true)
  let providers = $state<Provider[]>([])
  let models = $state<string[]>([])
  // One slot per loader: a loader that succeeds clears its own failure only.
  type LoadSource = 'providers' | 'models' | 'activity' | 'metrics'
  const LOAD_ERROR_KEYS: Record<LoadSource, TranslationKey> = {
    providers: 'metrics.load_providers.error',
    models: 'metrics.load_models.error',
    activity: 'metrics.last_activity.error',
    metrics: 'metrics.load_data.error',
  }
  let loadErrors = $state<Record<LoadSource, string>>({ providers: '', models: '', activity: '', metrics: '' })
  function reportLoad(source: LoadSource, failure: unknown = null): void {
    loadErrors[source] = failure === null ? '' : `${t(LOAD_ERROR_KEYS[source])}: ${getErrorMessage(failure)}`
  }

  const METRICS: { value: UsageMetric; label: TranslationKey }[] = [
    { value: 'requests', label: 'metrics.usage.requests.label' },
    { value: 'tokens_input', label: 'metrics.usage.input_tokens.label' },
    { value: 'tokens_output', label: 'metrics.usage.output_tokens.label' },
    { value: 'errors', label: 'metrics.usage.errors.label' },
  ]

  // Live: a refresh every few seconds, skipped while hidden or while the previous one runs.
  const LIVE_INTERVAL = 5000
  let live = $state(true)
  // A past period does not change.
  const liveAvailable = $derived(filters.offset === 0)
  let pendingRequests = 0
  let refreshInterval: number | undefined
  let latestMetricsRequest = 0

  // A period the user picked stays; until then it follows the last activity.
  let periodPickedByUser = false

  onMount(() => {
    void (async () => {
      await loadProviders()
      await loadModels()
      await pickPeriodFromActivity()
      await loadMetrics()
    })()

    refreshInterval = window.setInterval(() => {
      if (live && liveAvailable && !document.hidden && pendingRequests === 0) void loadMetrics()
    }, LIVE_INTERVAL)

    return () => {
      if (refreshInterval !== undefined) clearInterval(refreshInterval)
    }
  })

  async function loadProviders() {
    try {
      const result = await api.providers.list()
      providers = result || []
      reportLoad('providers')
    } catch (err) {
      reportLoad('providers', err)
      providers = []
    }
  }

  async function loadModels() {
    try {
      const result = await api.metrics.models()
      models = result || []
      reportLoad('models')
    } catch (err) {
      reportLoad('models', err)
      models = []
    }
  }

  // Selects the shortest period holding the last request.
  async function pickPeriodFromActivity() {
    if (periodPickedByUser) return
    try {
      const { period, offset } = await api.metrics.lastActivity(filters)
      reportLoad('activity')
      if (!periodPickedByUser) filters = { ...filters, period, offset }
    } catch (err) {
      reportLoad('activity', err)
    }
  }

  async function loadMetrics() {
    const request = ++latestMetricsRequest
    pendingRequests++
    try {
      // Only the first load shows the loading state; refreshes replace data in place.
      if (usage === null) loading = true
      const result = await api.metrics.usage(filters)
      if (request !== latestMetricsRequest) return
      usage = result
      bounds = result
      reportLoad('metrics')
    } catch (err) {
      if (request !== latestMetricsRequest) return
      reportLoad('metrics', err)
      usage = null
    } finally {
      pendingRequests--
      if (request === latestMetricsRequest) loading = false
    }
  }

  // The period totals rank the models: their tints stay put while a slice is picked.
  const rangeTotals = $derived(usage === null ? [] : totalUsage(usage.bins))

  // Ticked models narrow the chart to themselves; none ticked charts every model.
  let pickedModels = $state<string[]>([])
  const charted = (model: string): boolean => pickedModels.length === 0 || pickedModels.includes(model)
  const chartUsage = $derived(
    usage === null || pickedModels.length === 0
      ? usage
      : { ...usage, bins: usage.bins.map((bin) => ({ ...bin, models: bin.models.filter((model) => charted(model.model)) })) },
  )
  const tints = $derived(modelTints(rangeTotals.filter((total) => charted(total.model))))

  function pickModel(model: string, on: boolean): void {
    pickedModels = on ? [...new Set([...pickedModels, model])] : pickedModels.filter((other) => other !== model)
  }

  function togglePickAll(): void {
    const names = tableRows.map((row) => row.model)
    pickedModels = allRowsPicked ? pickedModels.filter((name) => !names.includes(name)) : [...new Set([...pickedModels, ...names])]
  }

  const selectedBins = $derived.by(() => {
    const picked = selection
    if (usage === null || picked === null) return null
    const starts = usage.bins.map((bin) => Date.parse(bin.start))
    const from = starts.findIndex((start) => start >= picked.from)
    const to = starts.findLastIndex((start) => start <= picked.to)
    return from < 0 || to < from ? null : { from, to }
  })
  const tableRows = $derived(
    usage === null || selectedBins === null ? rangeTotals : totalUsage(usage.bins.slice(selectedBins.from, selectedBins.to + 1)),
  )
  const allRowsPicked = $derived(tableRows.length > 0 && tableRows.every((row) => pickedModels.includes(row.model)))

  function selectBins(range: { from: number; to: number } | null): void {
    selection = range === null || usage === null
      ? null
      : { from: Date.parse(usage.bins[range.from].start), to: Date.parse(usage.bins[range.to].start) }
  }

  async function handleFilterChange(change: Partial<MetricsFilters>) {
    filters = { ...filters, ...change }
    usage = null
    selection = null
    if (change.period !== undefined) {
      periodPickedByUser = true
    } else {
      // ticked models stay over a period change; another provider or model lists other models
      pickedModels = []
      await pickPeriodFromActivity()
    }
    await loadMetrics()
  }
</script>

{#if Object.values(loadErrors).some(Boolean)}
  <VStack>
    {#each Object.entries(loadErrors) as [source, message] (source)}
      {#if message}<Banner tint="danger" text={message} />{/if}
    {/each}
  </VStack>
{/if}

<VStack>
  <HStack spacing="group" valign="end" wrap>
    <VStack grow>
      <MetricsFiltersCmp {filters} {bounds} {providers} {models} onchange={(change) => void handleFilterChange(change)} />
    </VStack>
    <LiveToggle
      live={live && liveAvailable}
      disabled={!liveAvailable}
      onchange={(next) => {
        live = next
        if (live) void loadMetrics()
      }}
    />
  </HStack>
  {#if bounds !== null}
    <Text size="sm" foregroundStyle="secondary">{tx('metrics.period.zone.hint', { zone: zoneTitle(bounds) })}</Text>
  {/if}
</VStack>

<Section title={t('metrics.usage.title')}>
  {#snippet actions()}
    <Picker
      pickerStyle="segmented"
      value={metric}
      onchange={(next) => (metric = next as UsageMetric)}
      options={METRICS.map((option) => ({ value: option.value, label: t(option.label) }))}
      ariaLabel={t('metrics.usage.metric.label')}
    />
  {/snippet}
  <UsageChart usage={chartUsage} {loading} {tints} {metric} selected={selectedBins} onselect={selectBins} />
</Section>

<!-- the section takes the height left in the page: the windowed table scrolls inside it -->
<Section title={t('metrics.usage.models.title')} count={loading ? undefined : tableRows.length} grow minHeight="var(--app-section-min-h-compact)">
  {#snippet actions()}
    {#if selectedBins !== null}
      <Button text={t('metrics.usage.whole_range.action')} onclick={() => (selection = null)} />
    {/if}
  {/snippet}
  <ModelUsageTable rows={tableRows} {tints} {loading} picked={pickedModels} onpick={pickModel} />
  {#if pickedModels.length > 0}
    <SelectionBar text={`${t('models.bulk.count')}: ${pickedModels.length}`} onclear={() => (pickedModels = [])}>
      {#snippet actions()}
        <Button
          icon={{ name: allRowsPicked ? 'deselect' : 'select_all' }}
          text={allRowsPicked ? t('models.bulk.select_none') : t('common.actions.select_all')}
          onclick={togglePickAll}
        />
      {/snippet}
    </SelectionBar>
  {/if}
</Section>
