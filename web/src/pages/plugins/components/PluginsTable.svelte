<script lang="ts">
  import type { Snippet } from 'svelte'
  import { Table, type TableColumn, Button, Chip, DeleteButton, FloatingView, HStack, List, ListRow, RowText, Text, VStack } from '@fuckyouryan/fui'
  import PluginToggle from './PluginToggle.svelte'
  import type { createPluginState } from './plugin-state.svelte'
  import { api } from '$lib/api'
  import { describeCompatibility, describeUpdate, type PluginRow } from '$lib/plugin-search'
  import { subsystemIcon } from '$lib/subsystems'
  import type { APICompatibility, PluginVersion } from '$lib/types'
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

  async function loadVersions(row: PluginRow): Promise<void> {
    const loc = repoLocation(row)
    if (!loc) return
    const cacheKey = `${loc.repoId}:${loc.path}`
    if (loadingVersions[cacheKey]) return
    loadingVersions = { ...loadingVersions, [cacheKey]: true }
    try {
      const res = await api.repos.versions(loc.repoId, loc.path)
      const loaded = (res.versions ?? []).filter((ver) => ver.version !== '')
      versionCache = { ...versionCache, [cacheKey]: loaded }
    } catch {
      versionCache = { ...versionCache, [cacheKey]: [] }
    } finally {
      loadingVersions = { ...loadingVersions, [cacheKey]: false }
    }
  }

  function versionList(row: PluginRow): PluginVersion[] {
    const loc = repoLocation(row)
    if (!loc) return []
    return versionCache[`${loc.repoId}:${loc.path}`] ?? []
  }

  function isLoadingVersions(row: PluginRow): boolean {
    const loc = repoLocation(row)
    if (!loc) return false
    return Boolean(loadingVersions[`${loc.repoId}:${loc.path}`])
  }

  function compatibilityLabel(detail: APICompatibility | null | undefined): string {
    return detail?.reason === 'too_old' ? t('plugins.outdated.status') : t('plugins.incompatible.status')
  }

  function versionDisabled(ver: PluginVersion): boolean {
    return ver.compatibility?.compatible === false || ver.permissions === null
  }

  function versionTitle(ver: PluginVersion): string | undefined {
    if (ver.compatibility && !ver.compatibility.compatible) return describeCompatibility(ver.compatibility)
    return ver.error || undefined
  }

  let versionsMenu = $state<{ row: PluginRow; anchor: HTMLElement } | null>(null)

  function openVersions(row: PluginRow, anchor: HTMLElement): void {
    versionsMenu = { row, anchor }
    void loadVersions(row)
  }
</script>

{#snippet chips(row: PluginRow)}
  <HStack spacing="tight" valign="center">
    {#if row.incompatible}
      <Chip text={compatibilityLabel(row.incompatibleDetail)} tint="danger" size="sm" />
    {/if}
    {#if row.permissions?.docker}<Chip text={t('plugins.docker.label')} tint="warning" size="sm" />{/if}
    {#if row.permissions?.unsafe}<Chip text={t('plugins.network.unrestricted')} tint="danger" size="sm" />{/if}
    {#if row.version}
      <Chip text={row.update ? describeUpdate(row.update) : `v${row.version}`} tint="accent" size="sm" />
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
      <PluginToggle disabled={plugin.disabled} busy={pluginState.isToggling(plugin.id)} locked={row.incompatible}
        onchange={(enabled) => pluginState.togglePlugin(plugin, enabled)} />
    {:else if !row.incompatible && row.permissions}
      {@const installing = pluginState.isInstalling(row.key)}
      <Button
        buttonStyle="neutral"
        icon={{ name: 'download' }}
        text={viewport.narrow ? '' : (installing ? t('plugins.installing') : t('plugins.install'))}
        ariaLabel={t('plugins.install')}
        loading={installing}
        disabled={installing}
        onclick={() => pluginState.reviewOrApply(row)}
      />
    {/if}
  </HStack>
{/snippet}

{#snippet pluginRow(plugin: PluginRow, inlineChips: boolean)}
  {#snippet accessories()}
    <Button buttonStyle="text" size="sm" icon={{ name: 'info' }} title={t('plugins.details')} ariaLabel={t('plugins.details')}
      onclick={(e) => ondetails(plugin, e.currentTarget as HTMLElement)} />
    {#if inlineChips}{@render chips(plugin)}{/if}
  {/snippet}
  {#snippet trailing()}
    {#if !inlineChips}{@render chips(plugin)}{/if}
    {@render actions(plugin)}
  {/snippet}
  <ListRow
    title={plugin.name}
    subtitle={plugin.description || '-'}
    image={plugin.iconUrl || undefined}
    icon={subsystemIcon(plugin.subsystems)}
    {accessories}
    {trailing}
  />
{/snippet}

<Table
  {columns}
  {rows}
  rowKey={(row) => (row as PluginRow).key}
  {loading}
  lazy
  grow
  rowDisabled={(row) => Boolean((row as PluginRow).plugin?.disabled)}
  {empty}
>
  {#snippet cell({ row })}
    {@render pluginRow(row as PluginRow, false)}
  {/snippet}
  {#snippet card({ row })}
    {@render pluginRow(row as PluginRow, true)}
  {/snippet}
</Table>

<FloatingView
  open={Boolean(versionsMenu)}
  anchor={versionsMenu?.anchor}
  width="md"
  onclose={() => { versionsMenu = null }}
  label={t('plugins.versions')}
>
  {#snippet children({ close })}
    {#if versionsMenu}
      {@const currentRow = versionsMenu.row}
      {@const versions = versionList(currentRow)}
      <VStack spacing="tight">
        <Text size="sm" weight="medium">{t('plugins.versions')}</Text>
        <List
          items={versions}
          itemKey={(ver) => ver.commit}
          selection={versions.find((ver) => ver.installed)?.commit}
          disabled={versionDisabled}
          maxHeight="50vh"
          dividers
          loading={isLoadingVersions(currentRow)}
          skeletonRows={3}
          ariaLabel={t('plugins.versions')}
          onselect={(ver) => {
            if (ver.installed) return
            const loc = repoLocation(currentRow)
            if (!loc) return
            close()
            pluginState.reviewOrInstallVersion(loc.repoId, loc.path, ver, currentRow.plugin)
          }}
        >
          {#snippet row(ver)}
            <span class="version-row" title={versionTitle(ver)}>
              <RowText
                title={`v${ver.version}`}
                subtitle={ver.commit_message || undefined}
              >
                {#snippet accessories()}
                  <Text size="xs" mono foregroundStyle="tertiary">{ver.commit.slice(0, 7)}</Text>
                  {#if ver.installed}
                    <Chip text={t('plugins.version_current')} tint="accent" size="sm" />
                  {:else if ver.compatibility && !ver.compatibility.compatible}
                    <Chip text={compatibilityLabel(ver.compatibility)} tint="danger" size="sm" />
                  {/if}
                {/snippet}
              </RowText>
            </span>
          {/snippet}
          {#snippet empty()}
            <Text size="sm" foregroundStyle="secondary">{t('plugins.versions.empty')}</Text>
          {/snippet}
        </List>
      </VStack>
    {/if}
  {/snippet}
</FloatingView>

<style>
  .version-row {
    display: flex;
    width: 100%;
    min-width: 0;
  }
</style>
