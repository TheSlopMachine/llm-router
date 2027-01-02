<script lang="ts">
  import ModelsTable from '../../components/domain/ModelsTable.svelte'
  import type { ModelsTableModel } from '../../components/domain/ModelsTable.svelte'
  import ModelCheckButton from '../../components/domain/ModelCheckButton.svelte'
  import ModelCheckStatus from '../../components/domain/ModelCheckStatus.svelte'
  import ModelFeatureFilter from '../../components/domain/ModelFeatureFilter.svelte'
  import ModelRetestButton from '../../components/domain/ModelRetestButton.svelte'
  import ModelSelectionBar from '../../components/domain/ModelSelectionBar.svelte'
  import ModelVisibilityButton from '../../components/domain/ModelVisibilityButton.svelte'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import type { AvailableModel, Provider, VirtualModel } from '$lib/types'
  import { t, tx } from '$lib/i18n.svelte'
  import { Button, Checkbox, ContentUnavailable, DeleteButton, HStack, Picker, ProgressView, SearchField, Section, Swap, Toggle, Banner, Header, confirmAt } from '@fuckyouryan/fui'
  import { hasFeature } from '$lib/capabilities'
  import { ModelChecks, isFailingModel, reportCheck, reportTest, statusOrder, type CheckTarget, type ProbeOutcome } from '$lib/model-checks.svelte'
  import { RowSelection } from '$lib/row-selection.svelte'
  import { rankModels, matchesVirtualModel } from '$lib/model-search'
  import { unionMembers as unionIds, minPositive, maxPositive } from '$lib/model-aggregates'
  import { setPendingClone } from '$lib/virtual-clone'
  import { Persisted, oneOf } from '$lib/persisted.svelte'

  // Which models the table lists: real or virtual ones (kept in this browser), and all,
  // enabled, or disabled for the current visit.
  type ModelKind = 'real' | 'virtual'
  type ModelStatus = 'all' | 'enabled' | 'disabled'
  const kindChoice = new Persisted<ModelKind>('llm-router:models-kind', 'real', { parse: oneOf(['real', 'virtual'] as const) })
  let status = $state<ModelStatus>('all')

  const checks = new ModelChecks()
  const selection = new RowSelection<string>()
  // Filters: modalities and capabilities; a model must match every picked one.
  let featureFilter = $state<string[]>([])

  // The two kinds offer other filters and rows to pick, so a switch starts clean.
  function selectKind(next: ModelKind): void {
    kindChoice.value = next
    featureFilter = []
    selection.clear()
  }

  function selectStatus(next: ModelStatus | 'testing'): void {
    checks.batchShown = next === 'testing'
    if (next !== 'testing') status = next
  }

  // replaced as a whole on load, never mutated: raw state keeps the rows out of deep proxies
  let allModels = $state.raw<AvailableModel[]>([])
  let virtualModels = $state.raw<VirtualModel[]>([])
  let disableFailedProviders = $state.raw<Set<string>>(new Set())
  let loading = $state(true)
  let error = $state('')
  let query = $state('')
  let kind = $derived(kindChoice.value)
  // A running check lists its own models and sets the filters aside until it ends.
  const batchShown = $derived(kind === 'real' && checks.batchShown)
  const shownQuery = $derived(batchShown ? '' : query)
  const shownFeatures = $derived(batchShown ? [] : featureFilter)

  let isEmptyCatalog = $derived(allModels.length + virtualModels.length === 0)

  const toRealRow = (model: AvailableModel): ModelsTableModel => ({
    kind: 'model',
    id: model.model_name,
    fullId: model.full_model_id,
    name: model.display_name,
    providerId: model.provider_id,
    providerName: model.provider_name,
    contextWindow: model.context_window,
    maxTokens: model.max_tokens,
    inputModalities: model.input_modalities,
    outputModalities: model.output_modalities,
    capabilities: model.capabilities,
    disabled: model.disabled,
    hidden: model.hidden,
    custom: model.custom,
    pricing: model.pricing,
    priceSource: model.price_source,
    source: model,
  })

  // Every row before the search, so the filter chips do not follow what the search leaves.
  const allRealRows = $derived(allModels.map(toRealRow))

  let realRows = $derived.by((): ModelsTableModel[] =>
    rankModels(allModels, shownQuery)
      .sort((a, b) => {
        if (a.category !== b.category) return a.category - b.category
        if (a.category === 2 && a.score !== b.score) return b.score - a.score
        if (a.provider_name !== b.provider_name) return a.provider_name.localeCompare(b.provider_name)
        if (a.display_name !== b.display_name) return a.display_name.localeCompare(b.display_name)
        return a.full_model_id.localeCompare(b.full_model_id)
      })
      .map(toRealRow),
  )

  const candidateById = $derived(new Map(allModels.map((m) => [m.full_model_id, m])))

  // A virtual model shows the union of its members' modalities and capabilities, the
  // largest context window and the smallest output limit.
  const allVirtualRows = $derived.by((): ModelsTableModel[] =>
    virtualModels.map((vm) => {
      const memberIds = (vm.models ?? []).map((entry) => entry.model_id)
      const members = memberIds.map((id) => candidateById.get(id))
      const union = (pick: (m: AvailableModel | undefined) => string[] | undefined): string[] =>
        unionIds(memberIds, (id) => pick(candidateById.get(id)))
      return {
        kind: 'virtual',
        id: vm.id,
        fullId: `virtual/${vm.id}`,
        description: vm.description || '—',
        contextWindow: maxPositive(members.map((m) => m?.context_window)) || undefined,
        maxTokens: minPositive(members.map((m) => m?.max_tokens)) || undefined,
        inputModalities: union((m) => m?.input_modalities),
        outputModalities: union((m) => m?.output_modalities),
        capabilities: union((m) => m?.capabilities),
        disabled: vm.disabled,
        hidden: vm.hidden,
        source: vm,
      }
    }),
  )
  const virtualRows = $derived(allVirtualRows.filter((row) => matchesVirtualModel(row.source as VirtualModel, query)))

  const matchesStatus = (row: ModelsTableModel, wanted: ModelStatus): boolean =>
    wanted === 'all' || (wanted === 'disabled') === Boolean(row.disabled)

  const tableModels = $derived(
    (kind === 'real' ? realRows : virtualRows)
      .filter((row) => (batchShown ? checks.inBatch(row.providerId ?? '', row.id) : matchesStatus(row, status)))
      .filter((row) => shownFeatures.every((key) => hasFeature(row, key))),
  )

  // The pickers count what each choice lists, before the search: the status counts are the
  // selected kind's.
  const kindCounts = $derived({ real: allModels.length, virtual: virtualModels.length })
  const kindSource = $derived<{ disabled?: boolean }[]>(kind === 'real' ? allModels : virtualModels)
  const statusCounts = $derived({
    all: kindSource.length,
    enabled: kindSource.filter((model) => !model.disabled).length,
    disabled: kindSource.filter((model) => model.disabled).length,
  })

  onMount(() => {
    void load()
    return () => checks.cancel()
  })

  // The lists load apart: a failing one leaves the others listed and shows its error.
  async function load() {
    const [models, virtual, providers] = await Promise.allSettled([
      api.models.available({ includeDisabled: true }),
      api.virtualModels.list(),
      api.providers.list(),
    ])
    const failures: string[] = []
    if (models.status === 'fulfilled') {
      allModels = models.value
    } else {
      failures.push(getErrorMessage(models.reason))
    }
    if (virtual.status === 'fulfilled') virtualModels = Array.isArray(virtual.value) ? (virtual.value as VirtualModel[]) : []
    else failures.push(getErrorMessage(virtual.reason))
    if (providers.status === 'fulfilled') {
      disableFailedProviders = new Set(
        (providers.value as Provider[])
          .filter((p) => p.config?.disable_failed_models === true)
          .map((p) => p.id),
      )
    } else {
      failures.push(getErrorMessage(providers.reason))
    }
    error = failures.join('\n')
    loading = false
  }

  async function toggleModel(model: AvailableModel, enabled: boolean): Promise<void> {
    try {
      await api.models.setOverride(model.provider_id, model.model_name, { disabled: !enabled })
      await load()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function toggleModelHidden(model: AvailableModel, hidden: boolean): Promise<void> {
    try {
      await api.models.setOverride(model.provider_id, model.model_name, { hidden })
      await load()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  function targetOf(model: AvailableModel): CheckTarget {
    return {
      providerId: model.provider_id,
      name: model.model_name,
      probeEndpoint: model.probe_endpoint,
      local: model.local,
      disabled: model.disabled,
      inputModalities: model.input_modalities,
      outputModalities: model.output_modalities,
      status: model.status,
    }
  }

  // The list shows the modalities a probe stored.
  function applyProbe(target: CheckTarget, outcome: ProbeOutcome): void {
    if (outcome.writeError) error = outcome.writeError
    const verified = outcome.verified
    if (!verified) return
    allModels = allModels.map((model) => (model.provider_id === target.providerId && model.model_name === target.name ? { ...model, ...verified } : model))
  }

  async function testModel(model: AvailableModel): Promise<void> {
    const target = targetOf(model)
    const outcome = await checks.probe(target)
    applyProbe(target, outcome)
    let disabled = 0
    if (!outcome.result.ok && disableFailedProviders.has(model.provider_id) && isFailingModel(outcome.result)) {
      try {
        await api.models.setOverride(model.provider_id, model.model_name, { disabled: true })
        disabled = 1
      } catch (e) {
        error = getErrorMessage(e)
      }
    }
    await load()
    reportTest(model.full_model_id, outcome.result, disabled)
  }

  async function testTargets(targets: CheckTarget[], picked: boolean): Promise<void> {
    const outcome = await checks.run(targets, { picked, onProbed: applyProbe })
    if (!outcome) return
    let disabledCount = 0
    const failing = outcome.failing.filter((target) => disableFailedProviders.has(target.providerId))
    if (!outcome.cancelled && failing.length > 0) {
      try {
        for (const target of failing) await api.models.setOverride(target.providerId, target.name, { disabled: true })
        disabledCount = failing.length
      } catch (e) {
        error = getErrorMessage(e)
      }
    }
    await load()
    reportCheck(outcome.tested, outcome.failedCount, disabledCount, outcome.skippedCount)
  }

  const visibleRealModels = $derived(kind === 'real' ? tableModels.map((row) => row.source as AvailableModel) : [])
  const visibleRealTargets = $derived(visibleRealModels.map(targetOf))
  const visibleKeys = $derived(tableModels.map((row) => row.fullId ?? ''))
  const pickedModels = $derived(allModels.filter((model) => selection.has(model.full_model_id)))
  let bulkBusy = $state(false)

  async function setPickedDisabled(disabled: boolean): Promise<void> {
    if (bulkBusy || pickedModels.length === 0) return
    bulkBusy = true
    error = ''
    try {
      for (const model of pickedModels) await api.models.setOverride(model.provider_id, model.model_name, { disabled })
      await load()
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      bulkBusy = false
    }
  }

  async function deleteCustomModel(model: AvailableModel, anchor: HTMLElement): Promise<void> {
    error = ''
    try {
      const deleted = await confirmAt(anchor, {
        title: t('models.actions.delete_custom'),
        body: `${t('common.actions.remove')} "${model.model_name}" ${t('providers.models.delete_from')}`,
        busyLabel: t('common.actions.deleting'),
        run: () => api.models.deleteOverride(model.provider_id, model.model_name),
      })
      if (deleted) await load()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function toggleVirtualModel(vm: VirtualModel, enabled: boolean): Promise<void> {
    try {
      await api.virtualModels.update(vm.id, { ...vm, disabled: !enabled })
      await load()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function toggleVirtualModelHidden(vm: VirtualModel, hidden: boolean): Promise<void> {
    try {
      await api.virtualModels.update(vm.id, { ...vm, hidden })
      await load()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  function openNewVirtualModel(): void {
    window.location.hash = '#/virtual/new'
  }

  function openEditVirtualModel(vm: VirtualModel): void {
    window.location.hash = `#/virtual/${vm.id}`
  }

  function cloneVirtualModel(vm: VirtualModel): void {
    setPendingClone({
      name: tx('common.clone.name', { name: vm.name }),
      description: vm.description ?? '',
      instruction: vm.instruction ?? '',
      models: (vm.models ?? []).map((entry) => entry.model_id),
      autoSort: vm.auto_sort,
    })
    window.location.hash = '#/virtual/new'
  }

  // provider-managed virtual models follow their provider: no edit, no delete
  const isEditableVirtualModel = (vm: VirtualModel): boolean => !vm.managed_by

  async function deleteVirtualModel(vm: VirtualModel, anchor: HTMLElement): Promise<void> {
    error = ''
    try {
      const deleted = await confirmAt(anchor, {
        title: t('virtual.delete_title'),
        body: `${t('misc.delete_confirm')} "${vm.name}"? ${t('common.undo.cannot_undo')}`,
        busyLabel: t('common.actions.deleting'),
        run: () => api.virtualModels.delete(vm.id),
      })
      if (deleted) await load()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }
</script>

<Header
  title={t('models.list.title')}
  subtitle={t('models.list.subtitle')}
  primary={{ id: 'new', text: t('virtual.actions.new_model'), icon: 'add', onclick: openNewVirtualModel }}
/>

{#snippet selectCell({ model }: { model: ModelsTableModel })}
  <Checkbox checked={selection.has(model.fullId ?? '')} ariaLabel={t('models.bulk.select_row')} onchange={(next) => selection.set(model.fullId ?? '', next)} />
{/snippet}

{#snippet statusCell({ model }: { model: ModelsTableModel })}
  {@const source = model.source as AvailableModel}
  <ModelCheckStatus {checks} providerId={source.provider_id} name={source.model_name} status={source.status} local={source.local} nodes={source.nodes} />
{/snippet}

<Swap key={loading}>
{#if loading}
  <ProgressView />
{:else}
{#if error}
  <Banner tint="danger" text={error} />
{/if}

<ModelFeatureFilter models={kind === 'real' ? allRealRows : allVirtualRows} bind:picked={() => shownFeatures, (next) => { featureFilter = next; checks.batchShown = false }} />

<Section grow>
  <HStack wrap valign="center">
    <Picker
      pickerStyle="segmented"
      value={kind}
      options={[
        { value: 'real', label: t('models.kind.real.label'), badge: kindCounts.real },
        { value: 'virtual', label: t('models.kind.virtual.label'), badge: kindCounts.virtual },
      ]}
      ariaLabel={t('models.kind.title')}
      onchange={(next) => selectKind(next as ModelKind)}
    />
    <Picker
      pickerStyle="segmented"
      value={batchShown ? 'testing' : status}
      options={[
        ...(kind === 'real' && checks.testing ? [{ value: 'testing', label: t('models.filter.testing'), badge: checks.batchSize }] : []),
        { value: 'all', label: t('common.actions.all'), badge: statusCounts.all },
        { value: 'enabled', label: t('common.labels.enabled'), badge: statusCounts.enabled },
        { value: 'disabled', label: t('common.labels.disabled'), badge: statusCounts.disabled },
      ]}
      ariaLabel={t('models.filter.visibility')}
      onchange={(next) => selectStatus(next as ModelStatus | 'testing')}
    />
    {#if kind === 'real'}
      <ModelRetestButton {checks} targets={visibleRealTargets} onrun={(targets) => void testTargets(targets, false)} />
    {/if}
  </HStack>
  <SearchField bind:value={() => shownQuery, (next) => { query = next; checks.batchShown = false }} placeholder={t('models.search.placeholder')} />

  <ModelsTable
    models={tableModels}
    sortable
    showPrices={kind === 'real'}
    showProviderLink
    lazy
    {loading}
    select={kind === 'real' ? selectCell : undefined}
    status={kind === 'real' ? statusCell : undefined}
    statusValue={(model) => statusOrder((model.source as AvailableModel).status)}
  >
    {#snippet actions({ model })}
      {#if model.kind === 'virtual'}
        {@const vm = model.source as VirtualModel}
        <HStack valign="center" halign="end">
          <Button buttonStyle="text" icon={{ name: 'content_copy' }} ariaLabel={t('tokens.actions.clone')} title={t('tokens.actions.clone')} onclick={() => cloneVirtualModel(vm)} />
          {#if isEditableVirtualModel(vm)}
            <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('common.actions.edit')} title={t('common.actions.edit')} onclick={() => openEditVirtualModel(vm)} />
            <DeleteButton onclick={(e) => void deleteVirtualModel(vm, e.currentTarget as HTMLElement)} />
          {/if}
          <ModelVisibilityButton hidden={Boolean(vm.hidden)} buttonStyle="text" onclick={() => void toggleVirtualModelHidden(vm, !vm.hidden)} />
          <Toggle checked={!vm.disabled} ariaLabel={t('common.labels.enabled')} onchange={(enabled) => void toggleVirtualModel(vm, enabled)} />
        </HStack>
      {:else}
        {@const realModel = model.source as AvailableModel}
        <HStack valign="center" halign="end">
          {#if realModel.local}
            <ModelCheckButton {checks} providerId={realModel.provider_id} name={realModel.model_name} status={realModel.status} onclick={() => void testModel(realModel)} />
          {/if}
          {#if realModel.custom}
            <DeleteButton label={t('models.actions.delete_custom')} onclick={(e) => void deleteCustomModel(realModel, e.currentTarget as HTMLElement)} />
          {/if}
          <ModelVisibilityButton hidden={realModel.hidden} onclick={() => void toggleModelHidden(realModel, !realModel.hidden)} />
          <Toggle checked={!realModel.disabled} ariaLabel={t('common.labels.enabled')} onchange={(enabled) => void toggleModel(realModel, enabled)} />
        </HStack>
      {/if}
    {/snippet}
    {#snippet empty()}
      {#snippet createVirtualModelAction()}
        <Button buttonStyle="prominent" icon={{ name: 'add' }} onclick={openNewVirtualModel}>{t('virtual.create.first')}</Button>
      {/snippet}
      {#if isEmptyCatalog}
        <ContentUnavailable title={t('models.list.empty_configure_first')} caption={t('models.list.empty_configure_first_desc')} icon="cloud" />
      {:else if kind === 'virtual' && virtualModels.length === 0}
        <ContentUnavailable title={t('virtual.list.empty')} icon="robot" action={createVirtualModelAction} />
      {:else}
        <ContentUnavailable title={t('models.list.no_match')} icon="search" />
      {/if}
    {/snippet}
  </ModelsTable>
  {#if kind === 'real' && selection.size > 0}
    <ModelSelectionBar
      count={selection.size}
      allSelected={selection.covers(visibleKeys)}
      canSelectAll={visibleKeys.length > 0}
      busy={bulkBusy}
      testing={checks.testing}
      onclear={() => selection.clear()}
      ontoggleall={() => selection.toggleAll(visibleKeys)}
      onenable={() => void setPickedDisabled(false)}
      ondisable={() => void setPickedDisabled(true)}
      ontest={() => void testTargets(pickedModels.map(targetOf), true)}
    />
  {/if}
</Section>
{/if}
</Swap>
