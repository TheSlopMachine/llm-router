<script lang="ts">
  import { Banner, Checkbox, Field, Form, ModalChrome, Picker, ProgressView, SearchField, Text, TextField, Toggle, VStack, type PickerOption } from '@fuckyouryan/fui'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { t } from '$lib/i18n.svelte'
  import type { Network, NetworkShare, Provider } from '$lib/types'
  import { networkErrorMessage, shareableType } from '../network'

  let { network, editingShare = null, onComplete, closeModal }: {
    network: Network
    editingShare?: NetworkShare | null
    onComplete: () => void | Promise<void>
    closeModal: () => void
  } = $props()

  interface KeyOption {
    id: string
    label: string
  }

  // Initial values only: the modal owns this component's lifetime.
  // svelte-ignore state_referenced_locally
  let providerId = $state(editingShare?.provider_id ?? '')
  // svelte-ignore state_referenced_locally
  let allModels = $state(editingShare?.all_models ?? true)
  // svelte-ignore state_referenced_locally
  let pickedModels = $state<string[]>(editingShare?.models ?? [])
  // svelte-ignore state_referenced_locally
  let allKeys = $state(editingShare?.all_credentials ?? true)
  // svelte-ignore state_referenced_locally
  let pickedKeys = $state<string[]>(editingShare?.credential_ids ?? [])
  // svelte-ignore state_referenced_locally
  let limit = $state(editingShare && editingShare.max_concurrent > 0 ? String(editingShare.max_concurrent) : '')

  let providers = $state.raw<Provider[]>([])
  let credentials = $state.raw<Array<{ id: string; provider_id: string; label: string }>>([])
  let modelNames = $state.raw<string[]>([])
  let search = $state('')
  let loading = $state(true)
  let loadingModels = $state(false)
  let saving = $state(false)
  let error = $state('')

  let sharedProviders = $derived(new Set(network.shares.map((share) => share.provider_id)))
  let providerOptions = $derived<PickerOption[]>(
    providers
      .filter((provider) => shareableType(provider.type_key) && !provider.is_ui_hidden && !provider.disabled)
      .filter((provider) => provider.id === editingShare?.provider_id || !sharedProviders.has(provider.id))
      .map((provider) => ({ value: provider.id, label: provider.name }))
  )
  let keyOptions = $derived<KeyOption[]>(credentials.filter((credential) => credential.provider_id === providerId).map((credential) => ({ id: credential.id, label: credential.label || credential.id })))
  let visibleModels = $derived(modelNames.filter((name) => name.toLowerCase().includes(search.trim().toLowerCase())))
  let limitValue = $derived(limit.trim() === '' ? 0 : Number(limit))
  let limitValid = $derived(Number.isInteger(limitValue) && limitValue >= 0)
  let valid = $derived(
    providerId !== '' && limitValid && (allModels || pickedModels.length > 0) && (allKeys || keyOptions.length === 0 || pickedKeys.length > 0)
  )

  async function loadModels(id: string): Promise<void> {
    modelNames = []
    if (!id) return
    loadingModels = true
    try {
      const models = await api.models.forProvider(id)
      // Only this router's own models can be shared: the ones peers offer are theirs.
      if (providerId === id) modelNames = models.filter((model) => model.local).map((model) => model.name)
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      loadingModels = false
    }
  }

  onMount(async () => {
    try {
      const [providerList, credentialList] = await Promise.all([api.providers.list(), api.credentials.list()])
      providers = providerList
      credentials = credentialList as Array<{ id: string; provider_id: string; label: string }>
      if (!providerId && providerOptions.length > 0) providerId = providerOptions[0].value
      await loadModels(providerId)
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      loading = false
    }
  })

  function selectProvider(id: string): void {
    pickedModels = []
    pickedKeys = []
    void loadModels(id)
  }

  function toggleIn(list: string[], value: string, on: boolean): string[] {
    return on ? [...list.filter((item) => item !== value), value] : list.filter((item) => item !== value)
  }

  async function save(): Promise<void> {
    if (!valid || saving) return
    saving = true
    error = ''
    const payload = {
      provider_id: providerId,
      all_models: allModels,
      models: allModels ? [] : pickedModels,
      all_credentials: allKeys,
      credential_ids: allKeys ? [] : pickedKeys,
      max_concurrent: limitValue,
    }
    try {
      if (editingShare) await api.networks.updateShare(network.id, editingShare.id, payload)
      else await api.networks.share(network.id, payload)
      await onComplete()
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      saving = false
    }
  }
</script>

<ModalChrome buttons={[
  { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal, disabled: saving },
  { label: saving ? t('common.actions.saving') : t('common.actions.save'), buttonStyle: 'prominent', onclick: save, disabled: saving || !valid },
]} />

{#if error}
  <Banner tint="danger" text={error} />
{/if}
{#if loading}
  <ProgressView />
{:else if providerOptions.length === 0}
  <Text foregroundStyle="secondary">{t('network.share.no_providers')}</Text>
{:else}
  <Form>
    <Field label={t('network.share.provider_label')}>
      <Picker bind:value={providerId} options={providerOptions} disabled={Boolean(editingShare)} onchange={selectProvider} />
    </Field>
    <Field label={t('network.share.models_label')}>
      <VStack spacing="tight">
        <Toggle bind:checked={allModels} label={t('network.share.all_models')} />
        {#if !allModels}
          {#if loadingModels}
            <ProgressView />
          {:else if modelNames.length === 0}
            <Text size="sm" foregroundStyle="secondary">{t('network.share.no_models')}</Text>
          {:else}
            <SearchField bind:value={search} placeholder={t('network.share.search_placeholder')} />
            <div class="choices">
              {#each visibleModels as name (name)}
                <Checkbox checked={pickedModels.includes(name)} label={name} onchange={(on: boolean) => { pickedModels = toggleIn(pickedModels, name, on) }} />
              {/each}
            </div>
          {/if}
        {/if}
      </VStack>
    </Field>
    {#if keyOptions.length > 0}
      <Field label={t('network.share.keys_label')}>
        <VStack spacing="tight">
          <Toggle bind:checked={allKeys} label={t('network.share.all_keys')} />
          {#if !allKeys}
            {#each keyOptions as option (option.id)}
              <Checkbox checked={pickedKeys.includes(option.id)} label={option.label} onchange={(on: boolean) => { pickedKeys = toggleIn(pickedKeys, option.id, on) }} />
            {/each}
          {/if}
        </VStack>
      </Field>
    {/if}
    <Field label={t('network.share.limit_label')}>
      <TextField bind:value={limit} placeholder={t('network.share.limit_placeholder')} />
    </Field>
  </Form>
{/if}

<style>
  .choices {
    display: flex;
    flex-direction: column;
    max-height: var(--app-modal-list-height);
    overflow-y: auto;
  }
</style>
