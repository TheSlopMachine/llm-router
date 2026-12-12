<script lang="ts">
  import { Banner, Button, Field, Form, HStack, Label, ModalChrome, Text, TextField } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { t, tx } from '$lib/i18n.svelte'
  import type { Network, NetworkReachability } from '$lib/types'
  import { networkErrorMessage } from '../network'

  let { network, onComplete, closeModal }: { network: Network; onComplete: () => void | Promise<void>; closeModal: () => void } = $props()

  // Initial values only: the modal owns this component's lifetime.
  // svelte-ignore state_referenced_locally
  let nodeName = $state(network.node_name)
  // svelte-ignore state_referenced_locally
  let address = $state(network.public_address)
  let saving = $state(false)
  let checking = $state(false)
  let verdict = $state.raw<NetworkReachability | null>(null)
  let error = $state('')

  async function persist(): Promise<boolean> {
    try {
      await api.networks.update(network.id, { node_name: nodeName.trim(), public_address: address.trim() })
      return true
    } catch (e) {
      error = networkErrorMessage(e)
      return false
    }
  }

  async function save(): Promise<void> {
    if (saving || !nodeName.trim()) return
    saving = true
    error = ''
    try {
      if (await persist()) await onComplete()
    } finally {
      saving = false
    }
  }

  async function check(): Promise<void> {
    if (checking || !address.trim()) return
    checking = true
    error = ''
    verdict = null
    try {
      if (await persist()) verdict = await api.networks.checkReachability(network.id)
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      checking = false
    }
  }
</script>

<ModalChrome buttons={[
  { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal, disabled: saving },
  { label: saving ? t('common.actions.saving') : t('common.actions.save'), buttonStyle: 'prominent', onclick: save, disabled: saving || !nodeName.trim() },
]} />

{#if error}
  <Banner tint="danger" text={error} />
{/if}
<Form>
  <Field label={t('network.node_name.label')}>
    <TextField bind:value={nodeName} placeholder={t('network.node_name.placeholder')} />
  </Field>
  <Field label={t('network.settings.address_label')}>
    <HStack valign="center">
      <TextField bind:value={address} placeholder={t('network.settings.address_placeholder')} oninput={() => { verdict = null }} />
      <Button text={checking ? t('network.settings.checking') : t('network.settings.check')} disabled={checking || !address.trim()} onclick={() => void check()} />
    </HStack>
  </Field>
  <Text variant="caption">{t('network.settings.address_desc')}</Text>
  {#if verdict?.reachable}
    <Label tint="success" icon="check_circle" text={tx('network.settings.reachable', { name: verdict.checker ?? '' })} />
  {:else if verdict}
    <Label tint="danger" icon="error" text={tx('network.settings.unreachable', { reason: verdict.reason ?? '' })} />
  {/if}
</Form>
