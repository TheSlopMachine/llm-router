<script lang="ts">
  import { Banner, CodeBlock, Field, Form, ModalChrome, RelativeTime, Text, Toggle } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { t } from '$lib/i18n.svelte'
  import type { Network, NetworkInviteCreated } from '$lib/types'
  import { networkErrorMessage } from '../network'

  let { network, onComplete, closeModal }: { network: Network; onComplete: () => void | Promise<void>; closeModal: () => void } = $props()

  let singleUse = $state(true)
  let creating = $state(false)
  let created = $state.raw<NetworkInviteCreated | null>(null)
  let error = $state('')

  async function create(): Promise<void> {
    if (creating) return
    creating = true
    error = ''
    try {
      created = await api.networks.invite(network.id, singleUse)
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      creating = false
    }
  }
</script>

{#if created}
  <ModalChrome buttons={[{ label: t('common.actions.done'), buttonStyle: 'prominent', onclick: () => void onComplete() }]} />
{:else}
  <ModalChrome buttons={[
    { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal, disabled: creating },
    { label: creating ? t('common.actions.creating') : t('network.invite.create'), buttonStyle: 'prominent', onclick: create, disabled: creating },
  ]} />
{/if}

{#if error}
  <Banner tint="danger" text={error} />
{/if}
<Form>
  {#if created}
    <Field label={t('network.invite.code_label')}>
      <CodeBlock text={created.code} />
    </Field>
    <Text size="sm" foregroundStyle="secondary">{t('network.invite.expires')} <RelativeTime date={created.expires_at} /></Text>
    {#if created.unverified}
      <Banner tint="warning" text={t('network.invite.unverified')} />
    {/if}
  {:else}
    <Toggle bind:checked={singleUse} label={t('network.invite.single_use')} />
  {/if}
</Form>
