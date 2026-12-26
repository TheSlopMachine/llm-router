<script lang="ts">
  // The provider's models: discovery, filters, checks, bulk actions, custom models, and the
  // provider's virtual models below them.
  import { onMount } from 'svelte'
  import ModelsTable from '../../../components/domain/ModelsTable.svelte'
  import ModelCheckButton from '../../../components/domain/ModelCheckButton.svelte'
  import ModelCheckStatus from '../../../components/domain/ModelCheckStatus.svelte'
  import ModelFeatureFilter from '../../../components/domain/ModelFeatureFilter.svelte'
  import ModelRetestButton from '../../../components/domain/ModelRetestButton.svelte'
  import ModelSelectionBar from '../../../components/domain/ModelSelectionBar.svelte'
  import RankingNotice from '../../../components/domain/RankingNotice.svelte'
  import ProviderVirtualModels from './ProviderVirtualModels.svelte'
  import AddCustomModelModal from './AddCustomModelModal.svelte'
  import { Button, DeleteButton, Section, HStack, VStack, Toggle, Checkbox, Picker, SearchField, Toolbar, ToolbarItem, Banner, ContentUnavailable, confirmAt } from '@fuckyouryan/fui'
  import { t, tx } from '$lib/i18n.svelte'
  import { getErrorMessage } from '$lib/errors'
  import { hasFeature } from '$lib/capabilities'
  import { filterByFields } from '$lib/filter'
  import { openFormModal } from '$lib/modal-helpers'
  import { ModelChecks, isFailingModel, reportCheck, reportTest, type CheckTarget, type ProbeOutcome } from '$lib/model-checks.svelte'
  import { ModelSelection } from '$lib/model-selection.svelte'
  import { Persisted, oneOf } from '$lib/persisted.svelte'
  import type { Provider, ProviderModel } from '$lib/types'
  import { api } from '$lib/api'
  import type { ModelsTableModel } from '../../../components/domain/ModelsTable.svelte'

  let { provider = $bindable(), waitingText = '', initialModels, initialModelsError = '', initialVirtual }: {
    provider: Provider
    /** set while the provider's containers prepare: a failed discovery shows it instead of the error */
    waitingText?: string
    initialModels?: ProviderModel[] | null
    initialModelsError?: string
    initialVirtual?: { enabled: boolean; groups: import('$lib/types').ProviderVMGroup[] } | null
  } = $props()
  const providerId = $derived(provider.id)
  // A network-backed provider has no upstream of its own: nothing to import, check or automate.
  const networkBacked = $derived(provider.type_key === 'network')

  let error = $state('')
  let models = $derived<ProviderModel[]>(initialModels ?? [])
  let modelsLoading = $derived(initialModels === undefined && !initialModelsError)
  let modelsError = $derived(initialModelsError)
  // Discovery failure is tracked separately from action errors: only a failed catalog load hides
  // the model sections. Failed toggles, tests and imports write modelsError alone.
  let discoveryFailed = $derived(Boolean(initialModelsError))
  let modelSearch = $state('')
  let importing = $state(false)
  let virtualModels = $state<ProviderVirtualModels>()

  type ModelFilter = 'all' | 'enabled' | 'disabled'
  // The page mounts once per provider; the store follows the provider id all the same.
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

  // Writable deriveds: the toggle writes override locally until the provider prop changes, then
  // the saved config wins again.
  let disableFailedModels = $derived(provider.config?.disable_failed_models === true)
  let autoSyncModels = $derived(provider.config?.models_auto_sync === true)
  let testImportedModels = $derived(provider.config?.test_imported_models === true)
  let sortModels = $derived(provider.config?.sort_models === true)

  async function saveAutomation(): Promise<void> {
    error = ''
    try {
      // Patch only the automation fields on top of the saved config.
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
    // the order of the list and of the virtual model members follows the switch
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

  // Filters: modalities and capabilities; a model must match every picked one.
  let featureFilter = $state<string[]>([])

  const filterCounts = $derived({
    all: models.length,
    enabled: models.filter((m) => !m.disabled).length,
    disabled: models.filter((m) => m.disabled).length,
  })

  // A running check lists its own models and sets the filters aside until it ends.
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
    // Group composition follows the list above.
    void virtualModels?.reload()
  }

  async function importModels(): Promise<void> {
    if (importing) return
    importing = true
    modelsError = ''
    try {
      const result = await api.models.import(providerId)
      models = result.models
      void virtualModels?.reload()
      checks.rememberAll(providerId, result.checks)
      const tested = Object.values(result.checks)
      reportCheck(tested.length, tested.filter((check) => !check.ok).length, result.disabled.length)
    } catch (e) {
      // the previous list stays on screen; only the reason is added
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

  // The list shows the modalities a probe stored.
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

  // Selection: a checkbox per row; picking any row brings up the bulk action bar.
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
  <Banner tint="info" text={tx('models.discovery_waiting.status', { detail: waitingText })} />
{:else if discoveryFailed && !modelsLoading}
  <Banner tint="danger" text={modelsError} />
{:else}
  <Section title={t('models.list.available')}>
    {#if error}
      <Banner tint="danger" text={error} />
    {/if}
    {#if networkBacked}
      <Banner tint="info" text={t('providers.network.backed_hint')} />
    {/if}

    <VStack spacing="group">
      <Toolbar overflow="wrap">
        <Picker pickerStyle="segmented"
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
        {/if}
      </Toolbar>

      <VStack>
        {#if !networkBacked}
          <Toggle checked={disableFailedModels} label={t('providers.detail.disable_failing')} onchange={(next) => { disableFailedModels = next; void saveAutomation() }} />
          <Toggle checked={autoSyncModels} label={t('providers.detail.auto_sync')} onchange={(next) => { autoSyncModels = next; void saveAutomation() }} />
          <Toggle checked={testImportedModels} label={t('providers.detail.test_imported')} onchange={(next) => { testImportedModels = next; void saveAutomation() }} />
        {/if}
        <Toggle checked={sortModels} label={t('models.sort.auto.label')} onchange={(next) => void saveSortModels(next)} />
      </VStack>
    </VStack>
    <RankingNotice active={sortModels} />
  </Section>

  <ModelFeatureFilter models={rows} bind:picked={() => (checks.batchShown ? [] : featureFilter), (next) => { featureFilter = next; checks.batchShown = false }} />

  <!-- the search sits right over the table it narrows -->
  <Section>
    <HStack valign="center">
      <SearchField bind:value={() => (checks.batchShown ? '' : modelSearch), (next) => { modelSearch = next; checks.batchShown = false }} placeholder={t('models.filter.placeholder')} fill="sm" />
      {#if !networkBacked}
        <Button buttonStyle="prominent" icon={{ name: 'add' }} text={t('models.actions.add_custom')} onclick={openAddCustomModel} />
      {/if}
    </HStack>

    {#if modelsError}
      <Banner tint="danger" text={modelsError} />
    {/if}
    <ModelsTable
      models={filteredRows}
      sortable
      showPrices
      lazy
      maxHeight="70vh"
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
  </Section>

  <ProviderVirtualModels bind:this={virtualModels} {providerId} initial={initialVirtual} onerror={(message) => { error = message }} />
{/if}
