<script lang="ts">
  // Provider models tab: unified filters, account selector, and catalog actions above the table, toggles below.
  import { onMount } from 'svelte'
  import {
    Banner, Button, Checkbox, ContentUnavailable, DeleteButton, Grid, HStack,
    Picker, SearchField, Section, Toggle, Toolbar, ToolbarItem, ToolbarSpacer,
    VStack, confirmAt, type PickerOption,
  } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { hasFeature } from '$lib/capabilities'
  import { getErrorMessage } from '$lib/errors'
  import { filterByFields } from '$lib/filter'
  import { t, tx } from '$lib/i18n.svelte'
  import { openFormModal } from '$lib/modal-helpers'
  import { ModelChecks, isFailingModel, isSkippedResult, reportCheck, reportTest, statusOrder, type CheckTarget, type ProbeOutcome } from '$lib/model-checks.svelte'
  import { RowSelection } from '$lib/row-selection.svelte'
  import { Persisted } from '$lib/persisted.svelte'
  import { viewport } from '$lib/viewport.svelte'
  import type { Credential, MeterScopeState, Provider, ProviderMeter, ProviderModel, SurfaceMeter } from '$lib/types'
  import MeterBars from '../../../components/domain/MeterBars.svelte'
  import ModelCheckButton from '../../../components/domain/ModelCheckButton.svelte'
  import ModelCheckStatus from '../../../components/domain/ModelCheckStatus.svelte'
  import ModelFeatureFilter from '../../../components/domain/ModelFeatureFilter.svelte'
  import ModelRetestButton from '../../../components/domain/ModelRetestButton.svelte'
  import ModelSelectionBar from '../../../components/domain/ModelSelectionBar.svelte'
  import ModelVisibilityButton from '../../../components/domain/ModelVisibilityButton.svelte'
  import ModelsTable, { type ModelsTableModel } from '../../../components/domain/ModelsTable.svelte'
  import RankingNotice from '../../../components/domain/RankingNotice.svelte'
  import AddCustomModelModal from './AddCustomModelModal.svelte'

  let {
    provider = $bindable(),
    credentials = [],
    credentialsEnabled = true,
    waitingText = '',
    initialModels,
    initialModelsError = '',
    showSharedLimits = false,
    meters = [],
    metersError = '',
    overageMeters = [],
    onSaveOverage,
    onModelsChanged,
    stacked = false,
  }: {
    provider: Provider
    credentials?: Credential[]
    credentialsEnabled?: boolean
    /** set while the provider's containers prepare: a failed discovery shows it instead of the error */
    waitingText?: string
    initialModels?: ProviderModel[] | null
    initialModelsError?: string
    /** shown here only for keyless providers that have no Credentials tab */
    showSharedLimits?: boolean
    meters?: ProviderMeter[]
    metersError?: string
    overageMeters?: SurfaceMeter[]
    onSaveOverage?: (allowed: boolean) => Promise<void>
    onModelsChanged?: () => void
    /** Stacks with other categories on a scrolling page instead of filling the viewport. */
    stacked?: boolean
  } = $props()

  const boundedLayout = $derived(viewport.mobile || stacked)

  const providerId = $derived(provider.id)
  const networkBacked = $derived(provider.type_key === 'network')
  const showAccountPicker = $derived(credentialsEnabled && !networkBacked)
  const isShared = (state: MeterScopeState): boolean => !state.credential_id

  const accountChoice = $derived(new Persisted<string>(`llm-router:model-account:${providerId}`, '', { parse: (stored) => stored }))
  const effectiveAccount = $derived(
    showAccountPicker && accountChoice.value && credentials.some((cred) => cred.id === accountChoice.value)
      ? accountChoice.value
      : '',
  )

  const accountOptions = $derived<PickerOption[]>([
    { value: '', label: t('models.filter.all_accounts') },
    ...credentials.map((cred) => ({
      value: cred.id,
      label: cred.label || t('common.labels.unnamed'),
      ...(cred.disabled ? { badge: t('common.labels.disabled') } : {}),
    })),
  ])

  let error = $state('')
  let loadedModels = $state.raw<ProviderModel[] | null>(null)
  let modelsLoading = $state(false)
  let modelsError = $state('')
  let discoveryFailed = $state(false)
  let modelSearch = $state('')
  let importing = $state(false)
  let requestSequence = 0

  const models = $derived<ProviderModel[]>(loadedModels ?? (effectiveAccount === '' ? (initialModels ?? []) : []))
  const showingLoading = $derived(modelsLoading || (loadedModels === null && effectiveAccount === '' && initialModels === undefined && !initialModelsError))
  const effectiveError = $derived(modelsError || (loadedModels === null && effectiveAccount === '' ? initialModelsError : ''))
  const effectiveDiscoveryFailed = $derived(discoveryFailed || (loadedModels === null && effectiveAccount === '' && Boolean(initialModelsError)))

  type ModelFilter = 'all' | 'enabled' | 'disabled'
  let filter = $state<ModelFilter>('all')
  const checks = new ModelChecks()
  const selection = new RowSelection<string>()

  onMount(() => {
    if (effectiveAccount !== '') {
      void reloadModels({ peek: true })
    } else if (initialModels === undefined && !initialModelsError) {
      void reloadModels()
    }
    return () => checks.cancel()
  })

  /** retries discovery: a key added to a credential-less provider, or containers that finished preparing */
  export function retryDiscovery(): void {
    void reloadModels()
  }

  /** refreshes live statuses from cache without hitting upstream discovery */
  export function refreshStatuses(): void {
    if (modelsLoading || importing || checks.testing) return
    void reloadModels({ peek: true, silent: true })
  }

  // Writable deriveds: toggle writes override locally until the provider prop changes.
  let disableFailedModels = $derived(provider.config?.disable_failed_models === true)
  let autoSyncModels = $derived(provider.config?.models_auto_sync === true)
  let testImportedModels = $derived(provider.config?.test_imported_models === true)
  let sortModels = $derived(provider.config?.sort_models === true)
  let allowOverage = $derived(provider.config?.allow_overage === true)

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
    hidden: m.hidden,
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
    if (filter === 'enabled') list = list.filter((row) => !row.disabled)
    if (filter === 'disabled') list = list.filter((row) => row.disabled)
    if (featureFilter.length > 0) list = list.filter((row) => featureFilter.every((key) => hasFeature(row, key)))
    return filterByFields(list, modelSearch, (row) => [row.id, row.name])
  })

  async function selectAccount(next: string): Promise<void> {
    if (next === accountChoice.value && loadedModels !== null) return
    accountChoice.value = next
    selection.clear()
    checks.batchShown = false
    await reloadModels({ credentialId: next, peek: true })
  }

  function selectFilter(next: ModelFilter | 'testing'): void {
    checks.batchShown = next === 'testing'
    if (next !== 'testing') filter = next
  }

  async function reloadModels(options: { credentialId?: string; peek?: boolean; silent?: boolean } = {}): Promise<void> {
    const credentialId = options.credentialId !== undefined ? options.credentialId : effectiveAccount
    const sequence = ++requestSequence
    if (!options.silent) {
      modelsLoading = true
      modelsError = ''
      discoveryFailed = false
    }
    try {
      const next = await api.models.forProvider(providerId, {
        credentialId: credentialId || undefined,
        peek: options.peek,
      })
      if (sequence !== requestSequence) return
      loadedModels = next
      modelsError = ''
      discoveryFailed = false
    } catch (e) {
      if (sequence !== requestSequence) return
      if (!options.silent) {
        modelsError = `${t('models.discovery_failed')}: ${getErrorMessage(e)}`
        loadedModels = []
        discoveryFailed = true
      }
    } finally {
      if (sequence === requestSequence && !options.silent) modelsLoading = false
    }
    if (!options.silent) onModelsChanged?.()
  }

  async function importModels(): Promise<void> {
    if (importing) return
    importing = true
    modelsError = ''
    try {
      const result = await api.models.import(providerId)
      await reloadModels({ peek: true })
      const tested = Object.values(result.checks)
      const skippedCount = tested.filter((check) => isSkippedResult(check)).length
      const failedCount = tested.filter((check) => !check.ok && !isSkippedResult(check)).length
      reportCheck(tested.length, failedCount, result.disabled.length, skippedCount)
    } catch (e) {
      modelsError = `${t('models.discovery_failed')}: ${getErrorMessage(e)}`
    } finally {
      importing = false
    }
  }

  async function toggleModel(m: ProviderModel, enabled: boolean): Promise<void> {
    try {
      await api.models.setOverride(providerId, m.name, { disabled: !enabled })
      await reloadModels({ peek: true })
    } catch (e) {
      modelsError = getErrorMessage(e)
    }
  }

  async function toggleModelHidden(m: ProviderModel, hidden: boolean): Promise<void> {
    try {
      await api.models.setOverride(providerId, m.name, { hidden })
      await reloadModels({ peek: true })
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
      status: m.status,
    }
  }

  function applyProbe(target: CheckTarget, outcome: ProbeOutcome): void {
    if (outcome.writeError) modelsError = outcome.writeError
    const verified = outcome.verified
    if (verified && loadedModels) {
      loadedModels = loadedModels.map((model) => (model.name === target.name ? { ...model, ...verified } : model))
    }
  }

  async function testModel(m: ProviderModel): Promise<void> {
    const credentialId = effectiveAccount || undefined
    const target = targetOf(m)
    const outcome = await checks.probe(target, credentialId)
    applyProbe(target, outcome)
    let disabled = outcome.result.disabled ? 1 : 0
    if (!credentialId && !outcome.result.ok && disableFailedModels && isFailingModel(outcome.result)) {
      try {
        await api.models.setOverride(providerId, m.name, { disabled: true })
        disabled = 1
      } catch (e) {
        modelsError = getErrorMessage(e)
      }
    }
    await reloadModels({ peek: true, silent: true })
    reportTest(m.name, outcome.result, disabled)
  }

  async function testTargets(targets: CheckTarget[], picked: boolean): Promise<void> {
    const credentialId = effectiveAccount || undefined
    const outcome = await checks.run(targets, { picked, credentialId, onProbed: applyProbe })
    if (!outcome) return
    let disabledCount = outcome.disabledCount
    if (!credentialId && !outcome.cancelled && disableFailedModels && outcome.failing.length > 0) {
      try {
        for (const target of outcome.failing) await api.models.setOverride(providerId, target.name, { disabled: true })
        disabledCount = outcome.failing.length
      } catch (e) {
        modelsError = getErrorMessage(e)
      }
    }
    await reloadModels({ peek: true, silent: true })
    reportCheck(outcome.tested, outcome.failedCount, disabledCount, outcome.skippedCount)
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
      await reloadModels({ peek: true })
    } catch (e) {
      modelsError = getErrorMessage(e)
    } finally {
      bulkBusy = false
    }
  }

  function openAddCustomModel(): void {
    openFormModal(AddCustomModelModal, { title: t('models.actions.add_custom'), size: 'md', props: { providerId }, onReload: () => void reloadModels({ peek: true }) })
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
      if (deleted) await reloadModels({ peek: true })
    } catch (e) {
      modelsError = getErrorMessage(e)
    }
  }
</script>

{#snippet modelActions(m: ProviderModel)}
  <HStack>
    {#if m.local}
      <ModelCheckButton {checks} {providerId} name={m.name} status={m.status} onclick={() => void testModel(m)} />
    {/if}
    {#if m.custom}
      <DeleteButton label={t('models.actions.delete_custom')} onclick={(e) => void deleteCustomModel(m, e.currentTarget as HTMLElement)} />
    {/if}
    <ModelVisibilityButton hidden={m.hidden} onclick={() => void toggleModelHidden(m, !m.hidden)} />
    <Toggle checked={!m.disabled} ariaLabel={t('common.labels.enabled')} onchange={(next) => toggleModel(m, next)} />
  </HStack>
{/snippet}

{#if effectiveDiscoveryFailed && !showingLoading && waitingText}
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
{:else if effectiveDiscoveryFailed && !showingLoading}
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
  <Banner tint="danger" text={effectiveError} />
{:else}
  <VStack grow={!boundedLayout} spacing="group" minHeight={boundedLayout ? undefined : 'var(--app-section-min-h)'}>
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
          value={checks.batchShown ? 'testing' : filter}
          options={[
            ...(checks.testing ? [{ value: 'testing', label: t('models.filter.testing'), badge: checks.batchSize }] : []),
            { value: 'all', label: t('common.actions.all'), badge: filterCounts.all },
            { value: 'enabled', label: t('common.labels.enabled'), badge: filterCounts.enabled },
            { value: 'disabled', label: t('common.labels.disabled'), badge: filterCounts.disabled },
          ]}
          ariaLabel={t('models.filter.visibility')}
          onchange={(next) => selectFilter(next as ModelFilter | 'testing')}
        />
        {#if showAccountPicker}
          <Picker
            pickerStyle="menu"
            autoWidth
            searchThreshold={8}
            value={effectiveAccount}
            options={accountOptions}
            ariaLabel={t('models.filter.account')}
            onchange={(next) => void selectAccount(next)}
          />
        {/if}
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

      {#if effectiveError}
        <Banner tint="danger" text={effectiveError} />
      {/if}

      <ModelsTable
        models={filteredRows}
        sortable
        showPrices
        lazy
        maxHeight={boundedLayout ? '60vh' : undefined}
        loading={showingLoading && models.length === 0}
        statusValue={(model) => statusOrder((model.source as ProviderModel).status)}
      >
        {#snippet select({ model })}
          <Checkbox checked={selection.has(model.fullId ?? '')} ariaLabel={t('models.bulk.select_row')} onchange={(next) => selection.set(model.fullId ?? '', next)} />
        {/snippet}
        {#snippet status({ model })}
          {@const m = model.source as ProviderModel}
          <ModelCheckStatus {checks} {providerId} name={m.name} status={m.status} local={m.local} nodes={m.nodes} />
        {/snippet}
        {#snippet actions({ model })}
          {@render modelActions(model.source as ProviderModel)}
        {/snippet}
        {#snippet empty()}
          {#if models.length === 0}
            <ContentUnavailable title={effectiveAccount !== '' ? t('providers.models.account_empty') : t('providers.models.empty')} />
          {:else}
            <ContentUnavailable title={t('providers.models.no_filter_match')} icon="search" />
          {/if}
        {/snippet}
      </ModelsTable>

      {#if selection.size > 0}
        <ModelSelectionBar
          count={selection.size}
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

    <Section>
      <Grid min="lg" halign="start">
        {#if !networkBacked}
          <Toggle checked={disableFailedModels} label={t('providers.detail.disable_failing')} onchange={(next) => { disableFailedModels = next; void saveAutomation() }} />
          <Toggle checked={autoSyncModels} label={t('providers.detail.auto_sync')} onchange={(next) => { autoSyncModels = next; void saveAutomation() }} />
          <Toggle checked={testImportedModels} label={t('providers.detail.test_imported')} onchange={(next) => { testImportedModels = next; void saveAutomation() }} />
        {/if}
        <Toggle checked={sortModels} label={t('models.sort.auto.label')} onchange={(next) => void saveSortModels(next)} />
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
