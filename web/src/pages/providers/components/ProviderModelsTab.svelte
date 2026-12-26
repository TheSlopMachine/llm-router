<script lang="ts">
  // Provider models tab: unified filters and catalog actions above the table, automation section below.
  import { onMount } from 'svelte'
  import {
    Banner, Button, Checkbox, ContentUnavailable, DeleteButton, Grid, HStack,
    Picker, SearchField, Section, Toggle, Toolbar, ToolbarItem, ToolbarSpacer,
    VStack, confirmAt,
  } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { hasFeature } from '$lib/capabilities'
  import { getErrorMessage } from '$lib/errors'
  import { filterByFields } from '$lib/filter'
  import { t, tx } from '$lib/i18n.svelte'
  import { openFormModal } from '$lib/modal-helpers'
  import { ModelChecks, isFailingModel, reportCheck, reportTest, type CheckTarget, type ProbeOutcome } from '$lib/model-checks.svelte'
  import { ModelSelection } from '$lib/model-selection.svelte'
  import { Persisted, oneOf } from '$lib/persisted.svelte'
  import { viewport } from '$lib/viewport.svelte'
  import type { MeterScopeState, Provider, ProviderMeter, ProviderModel, SurfaceMeter } from '$lib/types'
  import MeterBars from '../../../components/domain/MeterBars.svelte'
  import ModelCheckButton from '../../../components/domain/ModelCheckButton.svelte'
  import ModelCheckStatus from '../../../components/domain/ModelCheckStatus.svelte'
  import ModelFeatureFilter from '../../../components/domain/ModelFeatureFilter.svelte'
  import ModelRetestButton from '../../../components/domain/ModelRetestButton.svelte'
  import ModelSelectionBar from '../../../components/domain/ModelSelectionBar.svelte'
  import ModelsTable, { type ModelsTableModel } from '../../../components/domain/ModelsTable.svelte'
  import RankingNotice from '../../../components/domain/RankingNotice.svelte'
  import AddCustomModelModal from './AddCustomModelModal.svelte'

  let {
    provider = $bindable(),
    waitingText = '',
    initialModels,
    initialModelsError = '',
    initialVirtualEnabled = false,
    showSharedLimits = false,
    meters = [],
    metersError = '',
    overageMeters = [],
    onSaveOverage,
  }: {
    provider: Provider
    /** set while the provider's containers prepare: a failed discovery shows it instead of the error */
    waitingText?: string
    initialModels?: ProviderModel[] | null
    initialModelsError?: string
    initialVirtualEnabled?: boolean
    /** shown here only for keyless providers that have no Credentials tab */
    showSharedLimits?: boolean
    meters?: ProviderMeter[]
    metersError?: string
    overageMeters?: SurfaceMeter[]
    onSaveOverage?: (allowed: boolean) => Promise<void>
  } = $props()

  const providerId = $derived(provider.id)
  const networkBacked = $derived(provider.type_key === 'network')
  const isShared = (state: MeterScopeState): boolean => !state.credential_id

  let error = $state('')
  let models = $derived<ProviderModel[]>(initialModels ?? [])
  let modelsLoading = $derived(initialModels === undefined && !initialModelsError)
  let modelsError = $derived(initialModelsError)
  let discoveryFailed = $derived(Boolean(initialModelsError))
  let modelSearch = $state('')
  let importing = $state(false)

  type ModelFilter = 'all' | 'enabled' | 'disabled'
  const filterChoice = $derived(new Persisted<ModelFilter>(`llm-router:model-filter:${providerId}`, 'enabled', { parse: oneOf(['all', 'enabled', 'disabled'] as const) }))
  const checks = new ModelChecks()
  const selection = new ModelSelection()

  onMount(() => {
    if (initialModels !== undefined || initialModelsError) {
      checks.retainModels(providerId, models.map((model) => model.name))
    } else {
      void reloadModels()
    }
    return () => checks.cancel()
  })

  /** retries discovery: a key added to a credential-less provider, or containers that finished preparing */
  export function retryDiscovery(): void {
    void reloadModels()
  }

  // Writable deriveds: toggle writes override locally until the provider prop changes.
  let disableFailedModels = $derived(provider.config?.disable_failed_models === true)
  let autoSyncModels = $derived(provider.config?.models_auto_sync === true)
  let testImportedModels = $derived(provider.config?.test_imported_models === true)
  let sortModels = $derived(provider.config?.sort_models === true)
  let allowOverage = $derived(provider.config?.allow_overage === true)
  let virtualEnabled = $derived(initialVirtualEnabled)
  let switchingVirtual = $state(false)

  async function saveVirtualModels(next: boolean): Promise<void> {
    switchingVirtual = true
    error = ''
    try {
      await api.providers.setVirtualModelsEnabled(providerId, next)
      virtualEnabled = next
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      switchingVirtual = false
    }
  }

  async function saveAutomation(): Promise<void> {
    error = ''
    try {
      await api.providers.updateInstance(provider.id, {
        name: provider.name,
        config: {
          ...(provider.config ?? {}),
          disable_failed_models: disableFailedModels,
          models_auto_sync: autoSyncModels,
          test_imported_models: testImportedModels,
          sort_models: sortModels,
        },
      })
      const providers = await api.providers.list()
      provider = (providers as Provider[]).find((p) => p.id === providerId) ?? provider
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function saveSortModels(next: boolean): Promise<void> {
    sortModels = next
    await saveAutomation()
    await reloadModels()
  }

  const rows = $derived(models.map((m): ModelsTableModel => ({
    kind: 'model',
    id: m.name,
    fullId: `${providerId}/${m.name}`,
    name: m.display_name || m.name,
    contextWindow: m.context_window,
    maxTokens: m.max_tokens,
    inputModalities: m.input_modalities,
    outputModalities: m.output_modalities,
    capabilities: m.capabilities,
    disabled: m.disabled,
    custom: m.custom,
    pricing: m.pricing,
    priceSource: m.price_source,
    source: m,
  })))

  let featureFilter = $state<string[]>([])

  const filterCounts = $derived({
    all: models.length,
    enabled: models.filter((m) => !m.disabled).length,
    disabled: models.filter((m) => m.disabled).length,
  })

  const filteredRows = $derived.by(() => {
    if (checks.batchShown) return rows.filter((row) => checks.inBatch(providerId, row.id))
    let list = rows
    if (filterChoice.value === 'enabled') list = list.filter((row) => !row.disabled)
    if (filterChoice.value === 'disabled') list = list.filter((row) => row.disabled)
    if (featureFilter.length > 0) list = list.filter((row) => featureFilter.every((key) => hasFeature(row, key)))
    return filterByFields(list, modelSearch, (row) => [row.id, row.name])
  })

  async function saveModelsFilter(next: ModelFilter | 'testing'): Promise<void> {
    checks.batchShown = next === 'testing'
    if (next === 'testing') return
    filterChoice.value = next
    try {
      const routerConfig = await api.config.get()
      await api.config.update({ ...routerConfig, models_filter: next })
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function reloadModels(): Promise<void> {
    modelsLoading = true
    modelsError = ''
    discoveryFailed = false
    try {
      models = await api.models.forProvider(providerId)
      checks.retainModels(providerId, models.map((model) => model.name))
    } catch (e) {
      modelsError = `${t('models.discovery_failed')}: ${getErrorMessage(e)}`
      models = []
      discoveryFailed = true
    } finally {
      modelsLoading = false
    }
  }

  async function importModels(): Promise<void> {
    if (importing) return
    importing = true
    modelsError = ''
    try {
      const result = await api.models.import(providerId)
      models = result.models
      checks.rememberAll(providerId, result.checks)
      const tested = Object.values(result.checks)
      reportCheck(tested.length, tested.filter((check) => !check.ok).length, result.disabled.length)
    } catch (e) {
      modelsError = `${t('models.discovery_failed')}: ${getErrorMessage(e)}`
    } finally {
      importing = false
    }
  }

  async function toggleModel(m: ProviderModel, enabled: boolean): Promise<void> {
    try {
      await api.models.setOverride(providerId, m.name, { disabled: !enabled })
      await reloadModels()
    } catch (e) {
      modelsError = getErrorMessage(e)
    }
  }

  function targetOf(m: ProviderModel): CheckTarget {
    return {
      providerId,
      name: m.name,
      probeEndpoint: m.probe_endpoint,
      local: m.local,
      disabled: m.disabled,
      inputModalities: m.input_modalities,
      outputModalities: m.output_modalities,
    }
  }

  function applyProbe(target: CheckTarget, outcome: ProbeOutcome): void {
    if (outcome.writeError) modelsError = outcome.writeError
    const verified = outcome.verified
    if (verified) models = models.map((model) => (model.name === target.name ? { ...model, ...verified } : model))
  }

  async function testModel(m: ProviderModel): Promise<void> {
    const target = targetOf(m)
    const outcome = await checks.probe(target)
    applyProbe(target, outcome)
    let disabled = 0
    if (!outcome.result.ok && disableFailedModels && isFailingModel(outcome.result)) {
      try {
        await api.models.setOverride(providerId, m.name, { disabled: true })
        disabled = 1
        await reloadModels()
      } catch (e) {
        modelsError = getErrorMessage(e)
      }
    }
    reportTest(m.name, outcome.result, disabled)
  }

  async function testTargets(targets: CheckTarget[], picked: boolean): Promise<void> {
    const outcome = await checks.run(targets, { picked, onProbed: applyProbe })
    if (!outcome) return
    let disabledCount = 0
    if (!outcome.cancelled && disableFailedModels && outcome.failing.length > 0) {
      try {
        for (const target of outcome.failing) await api.models.setOverride(providerId, target.name, { disabled: true })
        disabledCount = outcome.failing.length
        await reloadModels()
      } catch (e) {
        modelsError = getErrorMessage(e)
      }
    }
    reportCheck(outcome.tested, outcome.failedCount, disabledCount)
  }

  let bulkBusy = $state(false)
  const allTargets = $derived(models.map(targetOf))
  const visibleKeys = $derived(filteredRows.map((row) => row.fullId ?? ''))
  const pickedModels = $derived(models.filter((m) => selection.has(`${providerId}/${m.name}`)))

  async function setSelectedDisabled(disabled: boolean): Promise<void> {
    if (bulkBusy || pickedModels.length === 0) return
    bulkBusy = true
    modelsError = ''
    try {
      for (const m of pickedModels) await api.models.setOverride(providerId, m.name, { disabled })
      await reloadModels()
    } catch (e) {
      modelsError = getErrorMessage(e)
    } finally {
      bulkBusy = false
    }
  }

  function openAddCustomModel(): void {
    openFormModal(AddCustomModelModal, { title: t('models.actions.add_custom'), size: 'md', props: { providerId }, onReload: () => void reloadModels() })
  }

  async function deleteCustomModel(m: ProviderModel, anchor: HTMLElement): Promise<void> {
    modelsError = ''
    try {
      const deleted = await confirmAt(anchor, {
        title: t('models.actions.delete_custom'),
        body: `${t('common.actions.remove')} "${m.name}" ${t('providers.models.delete_from')}`,
        busyLabel: t('common.actions.deleting'),
        run: () => api.models.deleteOverride(providerId, m.name),
      })
      if (deleted) await reloadModels()
    } catch (e) {
      modelsError = getErrorMessage(e)
    }
  }
</script>

{#snippet modelActions(m: ProviderModel)}
  <HStack>
    {#if m.local}
      <ModelCheckButton {checks} {providerId} name={m.name} onclick={() => void testModel(m)} />
    {/if}
    {#if m.custom}
      <DeleteButton label={t('models.actions.delete_custom')} onclick={(e) => void deleteCustomModel(m, e.currentTarget as HTMLElement)} />
    {/if}
    <Toggle checked={!m.disabled} ariaLabel={t('common.labels.enabled')} onchange={(next) => toggleModel(m, next)} />
  </HStack>
{/snippet}

{#if discoveryFailed && !modelsLoading && waitingText}
  {#if showSharedLimits}
    <Section title={t('meters.title')}>
      {#if metersError}
        <Banner tint="danger" text={metersError} />
      {/if}
      <MeterBars {meters} belongs={isShared} />
      {#if overageMeters.length > 0 && onSaveOverage}
        <Toggle
          checked={allowOverage}
          label={t('meters.overage.label')}
          onchange={(allowed) => { allowOverage = allowed; void onSaveOverage(allowed) }}
        />
      {/if}
    </Section>
  {/if}
  <Banner tint="info" text={tx('models.discovery_waiting.status', { detail: waitingText })} />
{:else if discoveryFailed && !modelsLoading}
  {#if showSharedLimits}
    <Section title={t('meters.title')}>
      {#if metersError}
        <Banner tint="danger" text={metersError} />
      {/if}
      <MeterBars {meters} belongs={isShared} />
      {#if overageMeters.length > 0 && onSaveOverage}
        <Toggle
          checked={allowOverage}
          label={t('meters.overage.label')}
          onchange={(allowed) => { allowOverage = allowed; void onSaveOverage(allowed) }}
        />
      {/if}
    </Section>
  {/if}
  <Banner tint="danger" text={modelsError} />
{:else}
  <VStack grow={!viewport.mobile} spacing="section" minHeight={viewport.mobile ? undefined : 'var(--app-section-min-h)'}>
    {#if showSharedLimits}
      <Section title={t('meters.title')}>
        {#if metersError}
          <Banner tint="danger" text={metersError} />
        {/if}
        <MeterBars {meters} belongs={isShared} />
        {#if overageMeters.length > 0 && onSaveOverage}
          <Toggle
            checked={allowOverage}
            label={t('meters.overage.label')}
            onchange={(allowed) => { allowOverage = allowed; void onSaveOverage(allowed) }}
          />
        {/if}
      </Section>
    {/if}

    <div class="table-region">
      {#if error}
        <Banner tint="danger" text={error} />
      {/if}
      {#if networkBacked}
        <Banner tint="info" text={t('providers.network.backed_hint')} />
      {/if}

      <Toolbar overflow="wrap">
        <Picker
          pickerStyle="segmented"
          value={checks.batchShown ? 'testing' : filterChoice.value}
          options={[
            ...(checks.testing ? [{ value: 'testing', label: t('models.filter.testing'), badge: checks.batchSize }] : []),
            { value: 'all', label: t('common.actions.all'), badge: filterCounts.all },
            { value: 'enabled', label: t('common.labels.enabled'), badge: filterCounts.enabled },
            { value: 'disabled', label: t('common.labels.disabled'), badge: filterCounts.disabled },
          ]}
          ariaLabel={t('models.filter.visibility')}
          onchange={(next) => void saveModelsFilter(next as ModelFilter | 'testing')}
        />
        {#if !networkBacked}
          <ToolbarSpacer />
          <ToolbarItem priority={2}>
            <Button
              icon={{ name: importing ? 'sync' : 'download' }}
              text={importing ? t('providers.detail.importing') : t('providers.detail.import_models')}
              onclick={importModels}
              disabled={importing}
            />
          </ToolbarItem>
          <ToolbarItem priority={1}>
            <ModelRetestButton {checks} targets={allTargets} onrun={(targets) => void testTargets(targets, false)} />
          </ToolbarItem>
          <ToolbarItem pinned>
            <Button buttonStyle="prominent" icon={{ name: 'add' }} text={t('models.actions.add_custom')} onclick={openAddCustomModel} />
          </ToolbarItem>
        {/if}
      </Toolbar>

      <SearchField bind:value={() => (checks.batchShown ? '' : modelSearch), (next) => { modelSearch = next; checks.batchShown = false }} placeholder={t('models.filter.placeholder')} />

      <ModelFeatureFilter embedded models={rows} bind:picked={() => (checks.batchShown ? [] : featureFilter), (next) => { featureFilter = next; checks.batchShown = false }} />

      {#if modelsError}
        <Banner tint="danger" text={modelsError} />
      {/if}

      <ModelsTable
        models={filteredRows}
        sortable
        showPrices
        lazy
        maxHeight={viewport.mobile ? '60vh' : undefined}
        loading={modelsLoading && models.length === 0}
        statusValue={(model) => checks.statusOrder(providerId, model.id)}
      >
        {#snippet select({ model })}
          <Checkbox checked={selection.has(model.fullId ?? '')} ariaLabel={t('models.bulk.select_row')} onchange={(next) => selection.set(model.fullId ?? '', next)} />
        {/snippet}
        {#snippet status({ model })}
          {@const m = model.source as ProviderModel}
          <ModelCheckStatus {checks} {providerId} name={m.name} local={m.local} nodes={m.nodes} />
        {/snippet}
        {#snippet actions({ model })}
          {@render modelActions(model.source as ProviderModel)}
        {/snippet}
        {#snippet empty()}
          {#if models.length === 0}
            <ContentUnavailable title={t('providers.models.empty')} />
          {:else}
            <ContentUnavailable title={t('providers.models.no_filter_match')} icon="search" />
          {/if}
        {/snippet}
      </ModelsTable>

      {#if selection.keys.length > 0}
        <ModelSelectionBar
          count={selection.keys.length}
          allSelected={selection.covers(visibleKeys)}
          canSelectAll={visibleKeys.length > 0}
          busy={bulkBusy}
          testing={checks.testing}
          onclear={() => selection.clear()}
          ontoggleall={() => selection.toggleAll(visibleKeys)}
          onenable={() => void setSelectedDisabled(false)}
          ondisable={() => void setSelectedDisabled(true)}
          ontest={() => void testTargets(checks.testing ? [] : pickedModels.map(targetOf), true)}
        />
      {/if}
    </div>

    <Section title={t('providers.detail.automation')}>
      <Grid min="lg" halign="start">
        {#if !networkBacked}
          <Toggle checked={disableFailedModels} label={t('providers.detail.disable_failing')} onchange={(next) => { disableFailedModels = next; void saveAutomation() }} />
          <Toggle checked={autoSyncModels} label={t('providers.detail.auto_sync')} onchange={(next) => { autoSyncModels = next; void saveAutomation() }} />
          <Toggle checked={testImportedModels} label={t('providers.detail.test_imported')} onchange={(next) => { testImportedModels = next; void saveAutomation() }} />
        {/if}
        <Toggle checked={sortModels} label={t('models.sort.auto.label')} onchange={(next) => void saveSortModels(next)} />
        <Toggle checked={virtualEnabled} disabled={switchingVirtual} label={t('providers.virtual.enable')} onchange={(next) => void saveVirtualModels(next)} />
      </Grid>
      <RankingNotice active={sortModels} />
    </Section>
  </VStack>
{/if}

<style>
  /* Hugs its content when short; shrinks to the remaining viewport height when overflowing. */
  .table-region {
    display: flex;
    flex-direction: column;
    gap: var(--fui-spacing-default);
    flex: 0 1 auto;
    min-width: 0;
    min-height: 0;
  }
  .table-region > :global(*) {
    flex-shrink: 0;
  }
</style>
