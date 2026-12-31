<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { Banner, Button, ContentUnavailable, FilePicker, Header, Picker, ProgressView, SearchField, Section, Swap, Toolbar, ToolbarItem, modal, toast } from '@fuckyouryan/fui'
  import PluginsTable from './components/PluginsTable.svelte'
  import ManageRepositoriesModal from './components/ManageRepositoriesModal.svelte'
  import { createPluginState } from './components/plugin-state.svelte'
  import { buildPluginRows, matchesRow } from '$lib/plugin-search'
  import { getErrorMessage } from '$lib/errors'
  import type { Plugin, PluginRepo, PluginRepoEntry, PluginUpdate } from '$lib/types'
  import { t } from '$lib/i18n.svelte'

  export type PluginsTab = 'catalog' | 'installed' | 'updates'

  let {
    tab,
    ontabchange
  }: {
    /** unset: Updates when a compatible update is available, else Catalog */
    tab?: PluginsTab
    ontabchange: (next: PluginsTab) => void
  } = $props()

  let plugins = $state<Plugin[]>([])
  let repos = $state<PluginRepoEntry[]>([])
  let updates = $state<PluginUpdate[]>([])
  let dockerConfigured = $state<boolean | null>(null)
  let pluginsLoading = $state(true)
  let storeLoading = $state(true)
  let pluginsError = $state('')
  let storeError = $state('')

  // Picked once before the picker mounts so the tab appears selected without animating.
  let defaultTab = $state<PluginsTab | null>(null)

  async function loadLocal(): Promise<void> {
    pluginsError = ''
    try {
      const [installedPlugins, dockerConnection] = await Promise.all([
        api.plugins.list(),
        api.docker.connection().catch(() => null),
      ])
      plugins = installedPlugins ?? []
      dockerConfigured = dockerConnection ? Boolean(dockerConnection.endpoint) : null
    } catch (e) {
      pluginsError = getErrorMessage(e)
    } finally {
      pluginsLoading = false
    }
  }

  async function loadStore(): Promise<void> {
    storeLoading = true
    storeError = ''
    try {
      const [search, updateList] = await Promise.all([
        api.store.search(),
        api.store.updates().catch(() => ({ updates: [] as PluginUpdate[] })),
      ])
      const loadedUpdates = updateList.updates ?? []
      repos = search.repos ?? []
      updates = loadedUpdates
      const compatibleUpdateExists = loadedUpdates.some(
        (u) => u.update_available && (u.compatibility?.compatible ?? true) && u.new_permissions !== null,
      )
      defaultTab ??= compatibleUpdateExists ? 'updates' : 'catalog'
    } catch (e) {
      storeError = getErrorMessage(e)
    } finally {
      defaultTab ??= 'catalog'
      storeLoading = false
    }
  }

  onMount(() => {
    void loadLocal()
    void loadStore()
  })

  let query = $state('')
  let refreshing = $state(false)

  let rows = $derived(buildPluginRows(plugins, repos, updates))
  let view = $derived(tab ?? defaultTab ?? 'catalog')
  let visibleRows = $derived(rows[view].filter((row) => matchesRow(row, query)))
  let pageLoading = $derived(pluginsLoading || (!tab && defaultTab === null && storeLoading))
  let tableLoading = $derived(view !== 'installed' && storeLoading && visibleRows.length === 0)
  let failedRepos = $derived(repos.filter((entry) => entry.error))

  function applySaved(plugin: Plugin): void {
    const i = plugins.findIndex((p) => p.id === plugin.id)
    plugins = i >= 0
      ? plugins.map((p) => (p.id === plugin.id ? plugin : p))
      : [...plugins, plugin]
    updates = updates.filter((u) => u.plugin_id !== plugin.id)
  }

  function applyRemoved(id: string): void {
    plugins = plugins.filter((p) => p.id !== id)
    updates = updates.filter((u) => u.plugin_id !== id)
  }

  async function refreshUpdates(): Promise<void> {
    const updateList = await api.store.updates().catch(() => ({ updates: [] as PluginUpdate[] }))
    updates = updateList.updates ?? []
  }

  async function refreshRepos(): Promise<void> {
    if (refreshing || storeLoading) return
    refreshing = true
    storeError = ''
    try {
      await api.store.refresh()
      const [search, updateList] = await Promise.all([
        api.store.search(),
        api.store.updates().catch(() => ({ updates: [] as PluginUpdate[] }))
      ])
      repos = search.repos ?? []
      updates = updateList.updates ?? []
    } catch (e) {
      toast.error(getErrorMessage(e))
    } finally {
      refreshing = false
    }
  }

  function applyRepoAdded(repo: PluginRepo): void {
    if (repos.some((e) => e.repo.id === repo.id)) return
    repos = [...repos, { repo, files: [], error: '' }]
    // Load the new repository's index immediately; per-repo errors surface in entries.
    void refreshRepos()
  }

  function applyRepoRemoved(id: string): void {
    repos = repos.filter((e) => e.repo.id !== id)
  }

  function openManageRepositories(): void {
    modal.open({
      title: t('plugins.repo.manage'),
      content: ManageRepositoriesModal,
      size: 'md',
      props: {
        repos: () => repos,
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
      dockerConfigured = configured
    },
    findPlugin: (id) => plugins.find((plugin) => plugin.id === id) ?? null,
    findUpdate: (id) => updates.find((update) => update.plugin_id === id) ?? null
  })
</script>

<Header title={t('plugins.title')} subtitle={t('plugins.manage_desc')} />

{#snippet empty()}
  {#if query.trim() && rows[view].length > 0}
    <ContentUnavailable title={t('plugins.catalog.no_match')} icon="search" />
  {:else if view === 'catalog'}
    {#if repos.length === 0}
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

<Swap key={pageLoading}>
{#if pageLoading}
  <ProgressView />
{:else if pluginsError && plugins.length === 0 && repos.length === 0}
  <Banner tint="danger" text={pluginsError} />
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
      {#if view === 'catalog'}
        <ToolbarItem priority={1}>
          <Button buttonStyle="prominent" icon={{ name: 'source' }} text={t('plugins.repo.manage')} onclick={openManageRepositories} />
        </ToolbarItem>
        <ToolbarItem priority={2}>
          <Button
            buttonStyle="neutral"
            icon={{ name: 'sync' }}
            text={refreshing || storeLoading ? t('plugins.repo.refreshing') : t('plugins.repo.refresh')}
            disabled={refreshing || storeLoading}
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

    {#if view !== 'installed' && storeError}
      <Banner tint="danger" text={storeError} />
    {/if}

    {#if view === 'catalog'}
      {#each failedRepos as entry (entry.repo.id)}
        <Banner tint="danger" text={`${entry.repo.title || entry.repo.id}: ${entry.error}`} />
      {/each}
    {/if}

    <PluginsTable rows={visibleRows} loading={tableLoading} {dockerConfigured} {pluginState} {empty} />
  </Section>
{/if}
</Swap>
