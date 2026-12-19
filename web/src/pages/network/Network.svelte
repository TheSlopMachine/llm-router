<script lang="ts">
  import { Banner, Button, ContentUnavailable, Header, HStack, Picker, ProgressView, Section, TabPanel, Text, Toolbar, ToolbarItem } from '@fuckyouryan/fui'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { createListResource } from '$lib/list-resource.svelte'
  import { openFormModal } from '$lib/modal-helpers'
  import { n, t } from '$lib/i18n.svelte'
  import type { Network } from '$lib/types'
  import { leaveNetwork, openInvite } from './network'
  import NetworkPanel from './components/NetworkPanel.svelte'
  import CreateNetworkModal from './components/CreateNetworkModal.svelte'
  import JoinNetworkModal from './components/JoinNetworkModal.svelte'

  let { networkId, onselect }: {
    /** unset or unknown (a network just left): the first network */
    networkId?: string
    onselect: (networkId: string) => void
  } = $props()

  const resource = createListResource<Network[]>(() => api.networks.list(), [])

  let selected = $derived(resource.data.find((network) => network.id === networkId) ?? resource.data[0])

  // Link state changes on its own; a quiet reload keeps the tables in place.
  async function refresh(): Promise<void> {
    try {
      resource.data = await api.networks.list()
      resource.error = ''
    } catch (e) {
      resource.error = getErrorMessage(e)
    }
  }

  // A network made or joined here opens in its own tab.
  async function refreshAndOpenNew(): Promise<void> {
    const known = new Set(resource.data.map((network) => network.id))
    await refresh()
    const added = resource.data.find((network) => !known.has(network.id))
    if (added) onselect(added.id)
  }

  onMount(() => {
    const timer = setInterval(() => void refresh(), 5000)
    return () => clearInterval(timer)
  })

  function openCreate(): void {
    openFormModal(CreateNetworkModal, { title: t('network.create.title'), onReload: () => void refreshAndOpenNew() })
  }

  function openJoin(): void {
    openFormModal(JoinNetworkModal, { title: t('network.join.title'), onReload: () => void refreshAndOpenNew() })
  }

  function summary(network: Network): string {
    return `${n(network.members.length, 'units.node.one', 'units.node.many')} · ${n(network.model_count, 'units.model.one', 'units.model.many')}`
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
{:else if !selected}
  <ContentUnavailable icon="hub" title={t('network.empty.title')} caption={t('network.empty.desc')} />
{:else}
  <Section grow minHeight="var(--app-section-min-h)">
    <HStack>
      <!-- Segments while they fit, else a dropdown that hugs its label. The actions on the right keep their place. -->
      <div class="switcher">
        <Picker
          pickerStyle="segmented"
          autoWidth
          value={selected.id}
          onchange={onselect}
          options={resource.data.map((network) => ({ value: network.id, label: network.name, badge: network.members.length }))}
          ariaLabel={t('network.title')}
        />
      </div>
      <Toolbar overflow="menu" halign="end" moreLabel={t('providers.detail.more_actions')}>
        <Text variant="caption">{summary(selected)}</Text>
        {#if !selected.removed_by}
          <ToolbarItem priority={1}>
            <Button buttonStyle="text" icon={{ name: 'group_add' }} text={t('network.actions.invite')} onclick={() => openInvite(selected, refresh)} />
          </ToolbarItem>
        {/if}
        <ToolbarItem priority={2}>
          <Button buttonStyle="text" icon={{ name: 'logout' }} text={t('network.actions.leave')}
            onclick={(e) => void leaveNetwork(selected, e.currentTarget as HTMLElement, refresh)} />
        </ToolbarItem>
      </Toolbar>
    </HStack>

    <!-- every network stays mounted: switching back keeps its scroll position -->
    {#each resource.data as network (network.id)}
      <TabPanel active={network.id === selected.id}>
        <NetworkPanel {network} onchanged={refresh} />
      </TabPanel>
    {/each}
  </Section>
{/if}

<style>
  /* Takes the room the actions leave; the Picker inside decides between segments and a dropdown from it. */
  .switcher {
    display: flex;
    flex: 1 1 0;
    min-width: var(--fui-basis-sm);
  }
</style>
