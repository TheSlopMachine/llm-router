<script lang="ts">
  import ModalitiesFlow from '../../components/domain/ModalitiesFlow.svelte'
  import { Button, Chip, HStack, Card, List, Text, TextField, VStack, Banner, Header, ContentUnavailable, ProgressView, Picker, Field, Form, DeleteButton, Swap, Toggle } from '@fuckyouryan/fui'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { errorCode, getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'
  import { CAPABILITY_META } from '$lib/capabilities'
  import type { VirtualModel, AvailableModel } from '$lib/types'
  import { takePendingClone } from '$lib/virtual-clone'
  import { intersectMembers, minPositive, maxPositive } from '$lib/model-aggregates'
  import { orderByRank } from '$lib/model-rank'
  import RankingNotice from '../../components/domain/RankingNotice.svelte'

  let { vmId = null }: { vmId: string | null } = $props()

  let vm = $state<VirtualModel | undefined>(undefined)
  let loading = $state(true)
  let error = $state('')

  let name = $state('')
  let description = $state('')
  let instruction = $state('')
  let models = $state<string[]>([])
  // On by default: members follow the model ranking and cannot be dragged.
  let autoSort = $state(true)

  let availableModels = $state<AvailableModel[]>([])
  let modelsLoadState = $state<'loading' | 'loaded' | 'empty' | 'error'>('loading')
  let saving = $state(false)
  let formError = $state('')

  const byId = $derived(new Map(availableModels.map((m) => [m.full_model_id, m])))
  // Modalities ride the available payload: keyed by full model id.
  let modalityMap = $derived<Record<string, { input?: string[]; output?: string[] }>>(
    Object.fromEntries(
      availableModels.map((m) => [m.full_model_id, { input: m.input_modalities, output: m.output_modalities }])
    )
  )

  // The dashboard mounts this page once per virtual model id (its Swap key), so it loads once here.
  onMount(() => {
    void (async () => {
      loading = true
      await Promise.all([loadAvailableModels(), loadVirtualModel()])
      loading = false
    })()
  })

  async function loadVirtualModel() {
    error = ''
    vm = undefined
    if (!vmId) {
      resetForm()
      return
    }
    try {
      const fetched = (await api.virtualModels.get(vmId)) as VirtualModel
      vm = fetched
      hydrate(fetched)
    } catch (e: unknown) {
      error = getErrorMessage(e)
    }
  }

  function resetForm(): void {
    const clone = vmId ? null : takePendingClone()
    if (clone) {
      name = clone.name
      description = clone.description
      instruction = clone.instruction
      autoSort = clone.autoSort
      models = ranked([...clone.models])
      return
    }
    name = ''
    description = ''
    instruction = ''
    autoSort = true
    models = []
  }

  function hydrate(v: VirtualModel): void {
    name = v.name ?? ''
    description = v.description ?? ''
    instruction = v.instruction ?? ''
    autoSort = v.auto_sort
    // Dedupe defensively: the keyed list below crashes on duplicate keys,
    // and the backend rejects duplicates on save.
    models = [...new Set((v.models ?? []).map((m: { model_id: string }) => m.model_id))]
  }

  /** the ids in rank order while automatic sorting is on */
  function ranked(ids: string[]): string[] {
    return autoSort ? orderByRank(ids, (id) => byId.get(id)?.rank) : ids
  }

  function setAutoSort(next: boolean): void {
    autoSort = next
    models = ranked(models)
  }

  function backToList() {
    window.location.hash = '#/models'
  }

  async function loadAvailableModels() {
    try {
      availableModels = await api.models.available()
      modelsLoadState = availableModels.length === 0 ? 'empty' : 'loaded'
      // ranks arrive with the available models: a clone loaded before them sorts now
      models = ranked(models)
    } catch (e: unknown) {
      formError = getErrorMessage(e)
      modelsLoadState = 'error'
      availableModels = []
    }
  }

  async function save() {
    if (!canSave || saving) return
    saving = true
    formError = ''
    try {
      const payload = {
        name: name.trim(),
        description: description.trim(),
        instruction,
        models: models.map((model_id) => ({ model_id })),
        auto_sort: autoSort,
        hidden: vm?.hidden,
        version: vm?.version || 0,
      }
      if (vm) await api.virtualModels.update(vm.id, payload)
      else await api.virtualModels.create(payload)
      backToList()
    } catch (e: unknown) {
      const code = errorCode(e)
      if (code === 'concurrent_update') formError = t('virtual.errors.modified_elsewhere')
      else if (code === 'already_exists') formError = t('virtual.errors.duplicate_name')
      else formError = getErrorMessage(e)
      saving = false
    }
  }

  function addModel() {
    // Never duplicate: the keyed list crashes on duplicate keys and the
    // backend rejects duplicates on save.
    const next = availableModels.map((m) => m.full_model_id).find((id) => id && !models.includes(id))
    if (next === undefined) {
      formError = t('virtual.all_models_in_list')
      return
    }
    formError = ''
    models = ranked([...models, next])
  }
  function removeModel(index: number) {
    models = models.filter((_, i) => i !== index)
  }
  function setModel(index: number, id: string) {
    if (id && models.some((m, i) => i !== index && m === id)) {
      formError = t('virtual.model_already_in_list')
      return
    }
    formError = ''
    const next = [...models]
    next[index] = id
    models = ranked(next)
  }

  // Keyed entries for List (unique even while new slots are empty).
  let modelEntries = $derived(models.map((id, index) => ({ id, key: id || `empty-${index}` })))

  function reorderModels(from: number, to: number): void {
    if (!canDrag || from === to) return
    const next = [...models]
    const [moved] = next.splice(from, 1)
    next.splice(to, 0, moved)
    models = next
  }

  function modelInfoOf(id: string): AvailableModel | undefined {
    return byId.get(id)
  }

  // Aggregated preview: capabilities and modalities = intersection,
  // context = largest window, output = smallest limit.
  let aggregates = $derived.by(() => {
    const found = models.map(modelInfoOf).filter((m): m is AvailableModel => !!m)
    if (found.length === 0) return { caps: [] as string[], inMods: [] as string[], outMods: [] as string[], context: 0, output: 0 }
    const count = new Map<string, number>()
    for (const m of found) for (const c of m.capabilities ?? []) count.set(c, (count.get(c) ?? 0) + 1)
    const caps = [...count.entries()].filter(([, n]) => n === found.length).map(([c]) => c).sort()
    return {
      caps,
      inMods: intersectMembers(models, (id) => modalityMap[id]?.input),
      outMods: intersectMembers(models, (id) => modalityMap[id]?.output),
      context: maxPositive(found.map((m) => m.context_window)),
      output: minPositive(found.map((m) => m.max_tokens))
    }
  })

  let modelOptions = $derived(availableModels.map((m) => ({ value: m.full_model_id, label: m.full_model_id })))
  let canSave = $derived(name.trim() !== '' && models.length > 0 && models.every((id) => id !== ''))
  let isManaged = $derived(!!vm?.managed_by)
  let isEditable = $derived(!vm?.managed_by)
  let canDrag = $derived(isEditable && !autoSort)
  let saveLabel = $derived(saving ? t('common.actions.saving') : vm ? t('common.actions.save') : t('virtual.create.title'))
</script>

  <Header title={vmId ? t('virtual.edit.title') : t('virtual.create.title')} back={{ label: t('models.list.title'), href: '#/models' }} subtitle={t('virtual.fallthrough.desc')} />

  <Swap key={loading}>
  {#if error}
    <Banner tint="danger" text={error} />
  {:else if loading}
    <ProgressView />
  {:else}
    {#if formError}
      <Banner tint="danger" text={formError} />
    {/if}

    {#if isManaged}
      <Text foregroundStyle="secondary" size="sm">{t('virtual.managed_by_provider')}</Text>
    {/if}

    <Card title={t('virtual.basic_info')}>
      <Form>
        <Field label="ID" required>
          <TextField id="vm-name" bind:value={name} placeholder={t('virtual.model')} disabled={isManaged} />
        </Field>
        <Field label={t('virtual.description_for_decision')}>
          <TextField maxRows={10} id="vm-description" bind:value={description} placeholder={t('virtual.description_example')} minRows={2} disabled={isManaged} />
        </Field>
        <Field label={t('virtual.instruction_label')}>
          <TextField maxRows={10} id="vm-instruction" bind:value={instruction} placeholder={t('virtual.general_instructions')} minRows={4} disabled={isManaged} />
        </Field>
      </Form>
    </Card>

    <Card title={t('models.list.title')}>
      {#if isEditable}
        <Toggle checked={autoSort} label={t('models.sort.auto.label')} onchange={setAutoSort} />
        <RankingNotice active={autoSort} />
      {/if}
      {#if modelsLoadState === 'loading'}
        <ProgressView />
      {:else if modelsLoadState === 'error'}
        <VStack halign="center">
          <Banner tint="danger" text={t('models.list.failed_load')} />
          <Button text={t('common.actions.reload')} onclick={loadAvailableModels} />
        </VStack>
      {:else if models.length === 0}
        {#if modelsLoadState === 'empty'}
          <ContentUnavailable title={t('models.list.empty_configure_first')} caption={t('models.list.empty_configure_first_desc')} />
        {:else if isEditable}
          <HStack halign="end">
            <Button text={t('models.actions.add')} icon={{ name: 'add' }} onclick={addModel} />
          </HStack>
        {/if}
      {:else}
        <List items={modelEntries} itemKey={(entry) => entry.key} draggable={canDrag} onreorder={reorderModels}>
          {#snippet row(entry, i)}
            {@const id = entry.id}
            <VStack spacing="tight">
              <HStack valign="center">
                <Text size="sm" foregroundStyle="secondary" align="center">{i + 1}</Text>
                <Picker grow minWidth="var(--app-vmedit-name-min)" value={id} options={modelOptions} searchable={true} placeholder={t('models.select.placeholder')} onchange={(v) => setModel(i, v)} disabled={isManaged} />
                <DeleteButton label={t('virtual.remove_model')} onclick={() => removeModel(i)} disabled={isManaged} />
              </HStack>
              <!-- three groups (modalities, capabilities, limits) apart; chips tight inside a group -->
              <HStack spacing="group" wrap valign="center">
                <ModalitiesFlow modalities={{ input: modalityMap[id]?.input, output: modalityMap[id]?.output }} chipsDirection="horizontal" />
                {#if (modelInfoOf(id)?.capabilities ?? []).length > 0}
                  <HStack spacing="tight" wrap valign="center">
                    {#each modelInfoOf(id)?.capabilities ?? [] as cap}
                      {@const capability = CAPABILITY_META[cap]}
                      {#if capability}
                        <Chip icon={capability.icon} tint={capability.chipTint} size="md" title={t(capability.hint)} />
                      {:else}
                        <Chip text={cap} size="md" title={cap} />
                      {/if}
                    {/each}
                  </HStack>
                {/if}
                {#if modelInfoOf(id)?.rank}
                  <Text size="sm" foregroundStyle="secondary" title={t('models.ranking.rank.label')}>#{modelInfoOf(id)!.rank}</Text>
                {/if}
                {#if modelInfoOf(id)?.context_window || modelInfoOf(id)?.max_tokens}
                  <VStack spacing="none">
                    {#if modelInfoOf(id)?.context_window}<Text size="sm" foregroundStyle="secondary">{(modelInfoOf(id)!.context_window! / 1000).toFixed(0)}k ctx</Text>{/if}
                    {#if modelInfoOf(id)?.max_tokens}<Text size="sm" foregroundStyle="secondary">{(modelInfoOf(id)!.max_tokens! / 1000).toFixed(0)}k out</Text>{/if}
                  </VStack>
                {/if}
              </HStack>
            </VStack>
          {/snippet}
        </List>
        {#if isEditable}
          <HStack halign="end">
            <Button text={t('models.actions.add')} icon={{ name: 'add' }} onclick={addModel} />
          </HStack>
        {/if}
        <HStack spacing="group" wrap valign="center">
          <Text size="sm" weight="medium" foregroundStyle="secondary">{t('virtual.capabilities')}</Text>
          <ModalitiesFlow modalities={{ input: aggregates.inMods, output: aggregates.outMods }} chipsDirection="horizontal" />
          <HStack spacing="tight" wrap valign="center">
            {#if aggregates.caps.length > 0}
              {#each aggregates.caps as cap}
                {@const capability = CAPABILITY_META[cap]}
                {#if capability}
                  <Chip icon={capability.icon} size="md" tint={capability.chipTint} title={t(capability.hint)} />
                {:else}
                  <Chip text={cap} title={cap} />
                {/if}
              {/each}
            {:else}
              <Text foregroundStyle="tertiary" size="sm">—</Text>
            {/if}
          </HStack>
          {#if aggregates.context > 0 || aggregates.output > 0}
            <HStack valign="center">
              {#if aggregates.context > 0}
                <Text size="sm" foregroundStyle="secondary" title={t('virtual.largest_context')}>{(aggregates.context / 1000).toFixed(0)}k ctx</Text>
              {/if}
              {#if aggregates.output > 0}
                <Text size="sm" foregroundStyle="secondary" title={t('virtual.smallest_output')}>{(aggregates.output / 1000).toFixed(0)}k out</Text>
              {/if}
            </HStack>
          {/if}
        </HStack>
      {/if}
    </Card>

    {#if isEditable}
    <HStack halign="end">
      <Button text={t('common.actions.cancel')} buttonStyle="text" onclick={backToList} disabled={saving} />
      <Button
        text={saveLabel}
        buttonStyle="prominent"
        disabled={!canSave || saving}
        onclick={save}
      />
    </HStack>
    {/if}
  {/if}
  </Swap>
