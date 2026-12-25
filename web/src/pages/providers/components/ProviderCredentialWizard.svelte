<script lang="ts">
  import { Banner, Field, ModalChrome, Picker, ProgressView, Text, TextField, VStack } from '@fuckyouryan/fui'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import type { ModalButton, Provider, SurfaceMethod } from '$lib/types'
  import PluginView from '../../../components/domain/PluginView.svelte'
  import { t } from '$lib/i18n.svelte'

  let {
    provider,
    credentialId = '',
    onComplete,
    closeModal,
  }: {
    provider: Provider
    credentialId?: string
    onComplete: () => void
    closeModal: () => void
  } = $props()

  let loading = $state(true)
  let error = $state('')
  let methods = $state<SurfaceMethod[]>([])
  let selectedId = $state('')
  let label = $state('')
  let rawJson = $state('{}')
  let savingRaw = $state(false)

  const methodOptions = $derived(methods.map((method) => ({ value: method.id, label: method.label })))
  const selectedMethod = $derived(methods.find((method) => method.id === selectedId))

  // A plugin view declares its own footer: Cancel plus its trailing buttons.
  const footerButtons = $derived<ModalButton[] | undefined>(
    methods.length > 0
      ? undefined
      : [
          { label: t('common.actions.cancel'), onclick: closeModal },
          {
            label: savingRaw ? t('common.actions.saving') : t('common.actions.save'),
            buttonStyle: 'prominent',
            disabled: savingRaw || loading,
            onclick: () => void submitRaw(),
          },
        ],
  )

  onMount(async () => {
    try {
      const surface = await api.providers.surface(provider.id)
      const available = credentialId
        ? surface.credential_methods.filter((method) => method.reauth)
        : surface.credential_methods
      methods = available
      if (available.length > 0) {
        selectedId = available[0].id
      }
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      loading = false
    }
  })

  async function submitRaw(): Promise<void> {
    error = ''
    let parsed: Record<string, unknown>
    try {
      parsed = JSON.parse(rawJson) as Record<string, unknown>
    } catch {
      error = 'Invalid JSON'
      return
    }
    savingRaw = true
    try {
      await api.credentials.create({
        provider_id: provider.id,
        label: label.trim() || undefined,
        data: parsed,
      })
      onComplete()
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      savingRaw = false
    }
  }
</script>

<ModalChrome title={credentialId ? t('credentials.sign_in_again') : t('credentials.add')} buttons={footerButtons} />

<VStack spacing="group">
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}
  {#if loading}
    <ProgressView />
  {:else if selectedMethod}
    {#if methods.length > 1}
      <Picker
        pickerStyle="segmented"
        options={methodOptions}
        value={selectedId}
        onchange={(next) => {
          selectedId = next
        }}
      />
    {/if}
    {#if !credentialId}
      <Field label={t('common.labels.name')}>
        <TextField bind:value={label} placeholder={provider.name} />
      </Field>
    {/if}
    {#key selectedId}
      <PluginView
        request={{
          slot: 'credential',
          provider_id: provider.id,
          view: selectedMethod.view,
          credential_id: credentialId || undefined,
        }}
        label={label.trim()}
        onClose={onComplete}
        modalButtons={[{ label: t('common.actions.cancel'), buttonStyle: 'neutral', role: 'cancel', onclick: closeModal }]}
      />
    {/key}
  {:else}
    <Text foregroundStyle="secondary">{provider.name}</Text>
    <Field label={t('common.labels.name')}>
      <TextField bind:value={label} placeholder={provider.name} />
    </Field>
    <Field label="JSON">
      <TextField bind:value={rawJson} multiline rows={6} />
    </Field>
  {/if}
</VStack>
