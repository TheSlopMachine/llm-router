<script lang="ts">
  import { Banner, Field, Form, Label, ModalChrome, Text, TextField } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { t, tx } from '$lib/i18n.svelte'
  import type { Network } from '$lib/types'
  import { networkErrorMessage } from '../network'

  let { network, onComplete, closeModal }: { network: Network; onComplete: () => void | Promise<void>; closeModal: () => void } = $props()

  // Initial values only: the modal owns this component's lifetime.
  // svelte-ignore state_referenced_locally
  let nodeName = $state(network.node_name)
  // svelte-ignore state_referenced_locally
  let address = $state(network.public_address)
  let saving = $state(false)
  let saved = $state(false)
  let unreachable = $state('')
  let error = $state('')

  // A dial-back check needs a connected peer to dial from.
  let canCheck = $derived(network.members.some((member) => !member.local && member.connection !== 'offline'))

  async function save(): Promise<void> {
    if (saving || !nodeName.trim()) return
    saving = true
    error = ''
    unreachable = ''
    try {
      const changedAddress = address.trim() !== network.public_address
      await api.networks.update(network.id, { node_name: nodeName.trim(), public_address: address.trim() })
      saved = true
      if (changedAddress && address.trim() && canCheck) {
        const verdict = await api.networks.checkReachability(network.id)
        if (!verdict.reachable) {
          unreachable = verdict.reason ?? ''
          return
        }
      }
      await onComplete()
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      saving = false
    }
  }
</script>

<ModalChrome buttons={[
  { label: saved ? t('common.actions.close') : t('common.actions.cancel'), buttonStyle: 'neutral', onclick: () => void (saved ? onComplete() : closeModal()), disabled: saving },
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
    <TextField bind:value={address} placeholder={t('network.settings.address_placeholder')} oninput={() => { unreachable = '' }} />
  </Field>
  <Text variant="caption">{t('network.settings.address_desc')}</Text>
  {#if unreachable}
    <Label tint="danger" icon="error" text={tx('network.settings.unreachable', { reason: unreachable })} />
  {/if}
</Form>
