<script lang="ts">
  import { Banner, CodeBlock, Form, ModalChrome, ProgressView, RelativeTime, Text } from '@fuckyouryan/fui'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { t } from '$lib/i18n.svelte'
  import type { Network, NetworkInviteCreated } from '$lib/types'
  import { networkErrorMessage } from '../network'

  let { network, onComplete, closeModal }: { network: Network; onComplete: () => void | Promise<void>; closeModal: () => void } = $props()

  let created = $state.raw<NetworkInviteCreated | null>(null)
  let error = $state('')

  onMount(async () => {
    try {
      created = await api.networks.invite(network.id)
    } catch (e) {
      error = networkErrorMessage(e)
    }
  })
</script>

<ModalChrome buttons={[{ label: t('common.actions.done'), buttonStyle: 'prominent', onclick: () => void (created ? onComplete() : closeModal()) }]} />

{#if error}
  <Banner tint="danger" text={error} />
{:else if created}
  <Form>
    <CodeBlock text={created.code} />
    <Text size="sm" foregroundStyle="secondary">{t('network.invite.one_use')} {t('network.invite.expires')} <RelativeTime date={created.expires_at} /></Text>
    {#if created.unverified}
      <Banner tint="warning" text={t('network.invite.unverified')} />
    {/if}
  </Form>
{:else}
  <ProgressView />
{/if}
