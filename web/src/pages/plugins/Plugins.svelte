<script lang="ts">
  import { api } from '$lib/api'
  import { createListResource } from '$lib/list-resource.svelte'
  import { Banner, Button, ContentUnavailable, FilePicker, FloatingView, Header, Picker, ProgressView, SearchField, Section, Swap, Toolbar, ToolbarItem, ToolbarSpacer, modal, toast } from '@fuckyouryan/fui'
  import PluginsTable from './components/PluginsTable.svelte'
  import PluginDetails from './components/PluginDetails.svelte'
  import ManageRepositoriesModal from './components/ManageRepositoriesModal.svelte'
  import { createPluginState } from './components/plugin-state.svelte'
  import { buildPluginRows, matchesRow, type PluginRow } from '$lib/plugin-search'
  import { getErrorMessage } from '$lib/errors'
  import type { Plugin, PluginRepo, PluginRepoEntry, PluginUpdate } from '$lib/types'
  import { t } from '$lib/i18n.svelte'

  export type PluginsTab = 'catalog' | 'installed' | 'updates'

  let {
    tab,
    ontabchange
  }: {
    /** unset: Updates while a compatible update is available, Catalog while nothing is installed, else Installed */
    tab?: PluginsTab
    ontabchange: (next: PluginsTab) => void
  } = $props()

  interface PluginsData {
    plugins: Plugin[]
    repos: PluginRepoEntry[]
    updates: PluginUpdate[]
    dockerConfigured: boolean | null
  }

  // Picked once from the first load, so updating the last plugin keeps the open tab.
  let defaultTab = $state<PluginsTab | null>(null)

  const resource = createListResource<PluginsData>(
    async () => {
      const [plugins, search, updateList, dockerConnection] = await Promise.all([
        api.plugins.list(),
        api.store.search().catch(() => ({ repos: [] })),
        api.store.updates().catch(() => ({ updates: [] })),
        api.docker.connection().catch(() => null),
      ])
      const data = {
        plugins: plugins ?? [],
        repos: search.repos ?? [],
        updates: updateList.updates ?? [],
        dockerConfigured: dockerConnection ? Boolean(dockerConnection.endpoint) : null,
      }
      const compatibleUpdateExists = data.updates.some(
        (u) => u.update_available && (u.compatibility?.compatible ?? true) && u.new_permissions !== null,
      )
      defaultTab ??= compatibleUpdateExists ? 'updates' : data.plugins.length === 0 ? 'catalog' : 'installed'
      return data
    },
    { plugins: [], repos: [], updates: [], dockerConfigured: null }
  )

  let query = $state('')
  let refreshing = $state(false)
  let details = $state<{ row: PluginRow; anchor: HTMLElement } | null>(null)

  // only the first load draws placeholders; a reload keeps the rows on screen
  let loading = $derived(resource.loading && resource.data.plugins.length === 0 && resource.data.repos.length === 0)
  let rows = $derived(buildPluginRows(resource.data.plugins, resource.data.repos, resource.data.updates))
  let view = $derived(tab ?? defaultTab ?? 'installed')
  let visibleRows = $derived(rows[view].filter((row) => matchesRow(row, query)))
  let failedRepos = $derived(resource.data.repos.filter((entry) => entry.error))

  function applySaved(plugin: Plugin): void {
    const i = resource.data.plugins.findIndex((p) => p.id === plugin.id)
    resource.data = {
      ...resource.data,
      plugins: i >= 0
        ? resource.data.plugins.map((p) => (p.id === plugin.id ? plugin : p))
        : [...resource.data.plugins, plugin],
      updates: resource.data.updates.filter((u) => u.plugin_id !== plugin.id)
    }
  }

  function applyRemoved(id: string): void {
    resource.data = {
      ...resource.data,
      plugins: resource.data.plugins.filter((p) => p.id !== id),
      updates: resource.data.updates.filter((u) => u.plugin_id !== id)
    }
  }

  async function refreshUpdates(): Promise<void> {
    const updateList = await api.store.updates().catch(() => ({ updates: [] as PluginUpdate[] }))
    resource.data = { ...resource.data, updates: updateList.updates ?? [] }
  }

  async function refreshRepos(): Promise<void> {
    if (refreshing) return
    refreshing = true
    try {
      await api.store.refresh()
      const [search, updateList] = await Promise.all([
        api.store.search(),
        api.store.updates().catch(() => ({ updates: [] as PluginUpdate[] }))
      ])
      resource.data = { ...resource.data, repos: search.repos ?? [], updates: updateList.updates ?? [] }
    } catch (e) {
      toast.error(getErrorMessage(e))
    } finally {
      refreshing = false
    }
  }

  function applyRepoAdded(repo: PluginRepo): void {
    if (resource.data.repos.some((e) => e.repo.id === repo.id)) return
    resource.data = { ...resource.data, repos: [...resource.data.repos, { repo, files: [], error: '' }] }
    // Load the new repository's index immediately; per-repo errors surface in entries.
    void refreshRepos()
  }

  function applyRepoRemoved(id: string): void {
    resource.data = { ...resource.data, repos: resource.data.repos.filter((e) => e.repo.id !== id) }
  }

  function openManageRepositories(): void {
    modal.open({
      title: t('plugins.repo.manage'),
      content: ManageRepositoriesModal,
      size: 'md',
      props: {
        repos: () => resource.data.repos,
        onAdded: applyRepoAdded,
        onRemoved: applyRepoRemoved,
        onSynced: () => void refreshRepos(),
      }
    })
  }

  const pluginState = createPluginState({
    onPluginSaved: applySaved,
    onPluginRemoved: applyRemoved,
    onUpdatesRefresh: refreshUpdates,
    onDockerConfigured: (configured) => {
      resource.data = { ...resource.data, dockerConfigured: configured }
    },
    findPlugin: (id) => resource.data.plugins.find((plugin) => plugin.id === id) ?? null,
    findUpdate: (id) => resource.data.updates.find((update) => update.plugin_id === id) ?? null
  })
</script>

<Header title={t('plugins.title')} subtitle={t('plugins.manage_desc')} />

{#snippet empty()}
  {#if query.trim() && rows[view].length > 0}
    <ContentUnavailable title={t('plugins.catalog.no_match')} icon="search" />
  {:else if view === 'catalog'}
    {#if resource.data.repos.length === 0}
      {#snippet manageAction()}
        <Button buttonStyle="prominent" icon={{ name: 'source' }} onclick={openManageRepositories}>{t('plugins.repo.manage')}</Button>
      {/snippet}
      <ContentUnavailable icon="download" title={t('plugins.repo.empty')} caption={t('plugins.repo.add_short')} action={manageAction} />
    {:else}
      <ContentUnavailable icon="extension" title={t('plugins.catalog.empty')} />
    {/if}
  {:else if view === 'installed'}
    {#snippet browseCatalogAction()}
      <Button buttonStyle="prominent" icon={{ name: 'download' }} onclick={() => ontabchange('catalog')}>{t('plugins.installed.browse_catalog')}</Button>
    {/snippet}
    <ContentUnavailable icon="extension" title={t('plugins.installed.empty')} caption={t('plugins.installed.browse')} action={browseCatalogAction} />
  {:else}
    <ContentUnavailable icon="upgrade" title={t('plugins.updates.empty')} />
  {/if}
{/snippet}

<Swap key={loading}>
{#if loading}
  <ProgressView />
{:else if resource.error && resource.data.plugins.length === 0 && resource.data.repos.length === 0}
  <Banner tint="danger" text={resource.error} />
{:else}
  <Section grow>
    <Toolbar overflow="menu" moreLabel={t('providers.detail.more_actions')}>
      <Picker
        pickerStyle="segmented"
        value={view}
        onchange={(next) => ontabchange(next as PluginsTab)}
        options={[
          { value: 'catalog', label: t('plugins.tabs.catalog'), badge: rows.catalog.length },
          { value: 'installed', label: t('plugins.tabs.installed'), badge: rows.installed.length },
          { value: 'updates', label: t('plugins.tabs.updates'), badge: rows.updates.length }
        ]}
        ariaLabel={t('plugins.views')}
      />
      <ToolbarItem pinned fill="md">
        <SearchField bind:value={query} placeholder={t('plugins.search')} />
      </ToolbarItem>
      <ToolbarSpacer />
      {#if view === 'catalog'}
        <ToolbarItem priority={1}>
          <Button buttonStyle="prominent" icon={{ name: 'source' }} text={t('plugins.repo.manage')} onclick={openManageRepositories} />
        </ToolbarItem>
        <ToolbarItem priority={2}>
          <Button
            buttonStyle="neutral"
            icon={{ name: 'sync' }}
            text={refreshing ? t('plugins.repo.refreshing') : t('plugins.repo.refresh')}
            disabled={refreshing}
            onclick={() => void refreshRepos()}
            ariaLabel={t('plugins.repo.refresh')}
          />
        </ToolbarItem>
      {:else if view === 'installed'}
        <FilePicker
          accept=".lua"
          label={t('plugins.upload_file')}
          buttonText={t('upload.file')}
          icon="upload_file"
          hideFileName
          disabled={pluginState.installingFile}
          onpick={(files) => { void pluginState.reviewFile(files[0], null) }}
        />
      {:else}
        <ToolbarItem priority={1}>
          <Button
            buttonStyle="prominent"
            icon={{ name: 'upgrade' }}
            text={pluginState.updatingAll ? t('plugins.updating') : `${t('plugins.update_all')} (${rows.updates.length})`}
            disabled={pluginState.updatingAll || rows.updates.length === 0}
            onclick={() => pluginState.updateAll(rows.updates)}
          />
        </ToolbarItem>
      {/if}
    </Toolbar>

    {#if view === 'catalog'}
      {#each failedRepos as entry (entry.repo.id)}
        <Banner tint="danger" text={`${entry.repo.title || entry.repo.id}: ${entry.error}`} />
      {/each}
    {/if}

    <PluginsTable rows={visibleRows} {loading} dockerConfigured={resource.data.dockerConfigured} {pluginState} ondetails={(row, anchor) => { details = { row, anchor } }} {empty} />
  </Section>

  <FloatingView
    open={Boolean(details)}
    anchor={details?.anchor}
    width="md"
    onclose={() => { details = null }}
    label={t('plugins.details')}
  >
    {#snippet children()}
      {#if details}<PluginDetails row={details.row} />{/if}
    {/snippet}
  </FloatingView>
{/if}
</Swap>
