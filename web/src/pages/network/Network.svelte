<script lang="ts">
  import { Banner, ContentUnavailable, Header, ProgressView, VStack } from '@fuckyouryan/fui'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { createListResource } from '$lib/list-resource.svelte'
  import { openFormModal } from '$lib/modal-helpers'
  import { t } from '$lib/i18n.svelte'
  import type { Network } from '$lib/types'
  import NetworkSection from './components/NetworkSection.svelte'
  import CreateNetworkModal from './components/CreateNetworkModal.svelte'
  import JoinNetworkModal from './components/JoinNetworkModal.svelte'

  const resource = createListResource<Network[]>(() => api.networks.list(), [])

  // Link state changes on its own; a quiet reload keeps the tables in place.
  async function refresh(): Promise<void> {
    try {
      resource.data = await api.networks.list()
      resource.error = ''
    } catch (e) {
      resource.error = getErrorMessage(e)
    }
  }

  onMount(() => {
    const timer = setInterval(() => void refresh(), 5000)
    return () => clearInterval(timer)
  })

  function openCreate(): void {
    openFormModal(CreateNetworkModal, { title: t('network.create.title'), onReload: () => void refresh() })
  }

  function openJoin(): void {
    openFormModal(JoinNetworkModal, { title: t('network.join.title'), onReload: () => void refresh() })
  }
</script>

<Header
  title={t('network.title')}
  subtitle={t('network.subtitle')}
  actions={[{ id: 'join', text: t('network.actions.join'), icon: 'login', onclick: openJoin }]}
  primary={{ id: 'create', text: t('network.actions.create'), icon: 'add', onclick: openCreate }}
/>

{#if resource.error}
  <Banner tint="danger" text={resource.error} />
{/if}

{#if resource.loading && resource.data.length === 0}
  <ProgressView />
{:else if resource.data.length === 0}
  <ContentUnavailable icon="hub" title={t('network.empty.title')} caption={t('network.empty.desc')} />
{:else}
  <VStack spacing="section" grow>
    {#each resource.data as network (network.id)}
      <NetworkSection {network} onchanged={refresh} />
    {/each}
  </VStack>
{/if}
