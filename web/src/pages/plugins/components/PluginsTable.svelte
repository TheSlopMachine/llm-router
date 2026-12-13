<script lang="ts">
  import type { Snippet } from 'svelte'
  import { Table, type TableColumn, Button, Chip, DeleteButton, FloatingView, HStack, Icon, Image, ProgressView, SplitButton, type SplitButtonItem, Text, VStack } from '@fuckyouryan/fui'
  import PluginToggle from './PluginToggle.svelte'
  import type { createPluginState } from './plugin-state.svelte'
  import { api } from '$lib/api'
  import { describeCompatibility, type PluginRow } from '$lib/plugin-search'
  import { subsystemIcon } from '$lib/subsystems'
  import type { PluginVersion } from '$lib/types'
  import { viewport } from '$lib/viewport.svelte'
  import { t } from '$lib/i18n.svelte'

  let {
    rows,
    loading,
    pluginState,
    ondetails,
    empty,
  }: {
    rows: PluginRow[]
    /** the first load is running: placeholder rows stand in for the plugins */
    loading: boolean
    pluginState: ReturnType<typeof createPluginState>
    ondetails: (row: PluginRow, anchor: HTMLElement) => void
    empty: Snippet<[]>
  } = $props()

  // One column: the text takes the width the chips and buttons leave, and they sit against each other.
  const columns = $derived<TableColumn[]>([{ key: 'plugin', title: t('plugins.title') }])

  let versionCache = $state<Record<string, PluginVersion[]>>({})
  let loadingVersions = $state<Record<string, boolean>>({})

  function repoLocation(row: PluginRow): { repoId: string; path: string } | null {
    if (row.repo?.kind !== 'git') return null
    if (row.file) return { repoId: row.file.repo_id, path: row.file.path }
    if (row.plugin && !row.plugin.origin.manual && row.plugin.origin.repo_id && row.plugin.origin.path) {
      return { repoId: row.plugin.origin.repo_id, path: row.plugin.origin.path }
    }
    return null
  }

  async function loadCompatibleVersions(row: PluginRow): Promise<void> {
    const loc = repoLocation(row)
    if (!loc) return
    const cacheKey = `${loc.repoId}:${loc.path}`
    if (loadingVersions[cacheKey]) return
    loadingVersions = { ...loadingVersions, [cacheKey]: true }
    try {
      const res = await api.repos.versions(loc.repoId, loc.path)
      const compatible = (res.versions ?? []).filter(
        (ver) => ver.compatibility?.compatible !== false && ver.permissions !== null,
      )
      versionCache = { ...versionCache, [cacheKey]: compatible }
    } catch {
      versionCache = { ...versionCache, [cacheKey]: [] }
    } finally {
      loadingVersions = { ...loadingVersions, [cacheKey]: false }
    }
  }

  function versionItems(row: PluginRow): SplitButtonItem[] {
    const loc = repoLocation(row)
    if (!loc) return []
    const cacheKey = `${loc.repoId}:${loc.path}`
    const versions = versionCache[cacheKey] ?? []
    return versions.map((ver) => ({
      id: ver.commit,
      label: `v${ver.version || '?'}`,
      detail: ver.commit.slice(0, 7),
      badge: ver.installed ? t('plugins.version_current') : undefined,
      selected: ver.installed,
      disabled: ver.installed,
      onclick: () => pluginState.reviewOrInstallVersion(loc.repoId, loc.path, ver, row.plugin),
    }))
  }

  function isLoadingVersions(row: PluginRow): boolean {
    const loc = repoLocation(row)
    if (!loc) return false
    return Boolean(loadingVersions[`${loc.repoId}:${loc.path}`])
  }

  let versionsMenu = $state<{ row: PluginRow; anchor: HTMLElement } | null>(null)

  function openVersions(row: PluginRow, anchor: HTMLElement): void {
    versionsMenu = { row, anchor }
    void loadCompatibleVersions(row)
  }
</script>

{#snippet mark(row: PluginRow)}
  {#if row.iconUrl}
    <Image src={row.iconUrl} width="var(--fui-size-icon-lg)" height="var(--fui-size-icon-lg)" fit="contain" radius="sm"
      fallbackIcon={subsystemIcon(row.subsystems)} style="--fui-icon-size: var(--fui-size-icon-lg); flex: none" />
  {:else}
    <Icon name={subsystemIcon(row.subsystems)} />
  {/if}
{/snippet}

{#snippet summary(row: PluginRow)}
  {#if row.file?.error}
    <Text size="sm" tint="danger" lineLimit={1}>{row.file.error}</Text>
  {:else}
    <Text size="sm" foregroundStyle="secondary" lineLimit={1}>{row.description || '-'}</Text>
  {/if}
{/snippet}

{#snippet chips(row: PluginRow)}
  <HStack spacing="tight" valign="center">
    {#if row.incompatible && row.incompatibleDetail}
      <Chip text={t('plugins.incompatible.status')} tint="warning" size="sm" title={describeCompatibility(row.incompatibleDetail)} />
    {/if}
    {#if row.permissions?.docker}<Chip text={t('plugins.docker.label')} tint="warning" size="sm" />{/if}
    {#if row.permissions?.unsafe}<Chip text={t('plugins.network.unrestricted')} tint="danger" size="sm" />{/if}
    {#if row.version}
      <Chip text={row.update ? `v${row.version} -> v${row.update.latest}` : `v${row.version}`} tint="accent" size="sm" />
    {/if}
  </HStack>
{/snippet}

{#snippet actions(row: PluginRow)}
  <HStack valign="center" halign="end">
    {#if row.plugin}
      {@const plugin = row.plugin}
      {#if row.update}
        {@const updating = pluginState.isUpdating(row.key)}
        <Button buttonStyle="neutral" icon={{ name: 'upgrade' }} title={t('common.actions.update')} ariaLabel={t('common.actions.update')}
          loading={updating} disabled={updating} onclick={() => pluginState.reviewOrApply(row)} />
      {/if}
      <DeleteButton label={t('plugins.uninstall')} onclick={(e) => pluginState.handleAction(plugin, 'delete', e.currentTarget as HTMLElement)} />
      {#if plugin.origin.manual}
        <Button buttonStyle="neutral" icon={{ name: 'upload_file' }} title={t('plugins.update_from_file')} ariaLabel={t('plugins.update_from_file')}
          onclick={(e) => pluginState.handleAction(plugin, 'update_file', e.currentTarget as HTMLElement)} />
      {:else}
        <Button buttonStyle="neutral" icon={{ name: 'history' }} title={t('plugins.versions')} ariaLabel={t('plugins.versions')}
          disabled={!repoLocation(row)} onclick={(e) => openVersions(row, e.currentTarget as HTMLElement)} />
      {/if}
      <PluginToggle disabled={plugin.disabled} busy={pluginState.isToggling(plugin.id)} onchange={(enabled) => pluginState.togglePlugin(plugin, enabled)} />
    {:else if !row.incompatible}
      {@const installing = pluginState.isInstalling(row.key)}
      <SplitButton
        buttonStyle="neutral"
        icon={{ name: 'download' }}
        text={viewport.narrow ? '' : (installing ? t('plugins.installing') : t('plugins.install'))}
        ariaLabel={t('plugins.install')}
        menuAriaLabel={t('plugins.versions')}
        loading={installing}
        disabled={installing || !row.permissions}
        hasMenu
        menuDisabled={!repoLocation(row)}
        items={versionItems(row)}
        menuLoading={isLoadingVersions(row)}
        onMenuOpen={() => loadCompatibleVersions(row)}
        onclick={() => pluginState.reviewOrApply(row)}
      />
    {/if}
  </HStack>
{/snippet}

{#snippet nameLine(row: PluginRow, card: boolean)}
  <HStack valign="center" spacing="tight">
    {#if card}
      <Text variant="value">{row.name}</Text>
    {:else}
      <Text size="md" weight="medium" lineLimit={1}>{row.name}</Text>
    {/if}
    <Button buttonStyle="text" size="sm" icon={{ name: 'info' }} title={t('plugins.details')} ariaLabel={t('plugins.details')}
      onclick={(e) => ondetails(row, e.currentTarget as HTMLElement)} />
  </HStack>
{/snippet}

<Table
  {columns}
  {rows}
  rowKey={(row) => (row as PluginRow).key}
  {loading}
  lazy
  grow
  rowClass={(row) => ((row as PluginRow).plugin?.disabled ? 'row-off' : '')}
  {empty}
>
  {#snippet cell({ row })}
    {@const plugin = row as PluginRow}
    <!-- the cell is a column that hugs its content: the row takes the cell's width and the text the row's -->
    <HStack valign="center" width="100%">
      <HStack valign="center" grow style="gap: var(--fui-content-margin)">
        {@render mark(plugin)}
        <VStack spacing="tight" grow>
          {@render nameLine(plugin, false)}
          {@render summary(plugin)}
        </VStack>
      </HStack>
      {@render chips(plugin)}
      {@render actions(plugin)}
    </HStack>
  {/snippet}
  {#snippet card({ row })}
    {@const plugin = row as PluginRow}
    <HStack valign="center">
      <HStack valign="center" grow style="gap: var(--fui-content-margin)">
        {@render mark(plugin)}
        <VStack spacing="tight" grow>
          {@render nameLine(plugin, true)}
          {@render summary(plugin)}
          {@render chips(plugin)}
        </VStack>
      </HStack>
      {@render actions(plugin)}
    </HStack>
  {/snippet}
</Table>

<FloatingView
  open={Boolean(versionsMenu)}
  anchor={versionsMenu?.anchor}
  width="sm"
  role="menu"
  onclose={() => { versionsMenu = null }}
  label={t('plugins.versions')}
>
  {#snippet children({ close })}
    {#if versionsMenu}
      {@const row = versionsMenu.row}
      {@const items = versionItems(row)}
      {#if isLoadingVersions(row)}
        <HStack halign="center"><ProgressView size="sm" /></HStack>
      {:else if items.length === 0}
        <Text size="sm" foregroundStyle="secondary">{t('plugins.versions')}</Text>
      {:else}
        <VStack spacing="tight">
          {#each items as item (item.id)}
            <Button buttonStyle="text" text={item.badge ? `${item.label} ${item.detail} (${item.badge})` : `${item.label} ${item.detail}`}
              disabled={item.disabled} onclick={() => { close(); item.onclick() }} />
          {/each}
        </VStack>
      {/if}
    {/if}
  {/snippet}
</FloatingView>
