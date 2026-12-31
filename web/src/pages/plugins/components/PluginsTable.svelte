<script lang="ts">
  import type { Snippet } from 'svelte'
  import { Table, type TableColumn, Button, Chip, DeleteButton, FloatingView, HStack, Icon, List, ListRow, Text, VStack } from '@fuckyouryan/fui'
  import PluginPermissionList from '../../../components/domain/PluginPermissionList.svelte'
  import PluginToggle from './PluginToggle.svelte'
  import type { createPluginState } from './plugin-state.svelte'
  import { api } from '$lib/api'
  import { pluginPageHref } from '$lib/plugin-pages'
  import { describeCompatibility, describeUpdate, isVersionDowngrade, type PluginRow } from '$lib/plugin-search'
  import { subsystemIcon } from '$lib/subsystems'
  import type { APICompatibility, PluginVersion } from '$lib/types'
  import { viewport } from '$lib/viewport.svelte'
  import { t } from '$lib/i18n.svelte'

  let {
    rows,
    loading,
    dockerConfigured,
    pluginState,
    empty,
  }: {
    rows: PluginRow[]
    /** the first load is running: placeholder rows stand in for the plugins */
    loading: boolean
    /** null when Docker connection state could not be loaded */
    dockerConfigured: boolean | null
    pluginState: ReturnType<typeof createPluginState>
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
    return ver.error || ver.commit_message || undefined
  }

  function rowSource(row: PluginRow): string {
    if (row.repo) return row.repo.title || row.repo.id
    return row.plugin?.origin.manual ? t('plugins.installed_manually') : ''
  }

  function rowMetaLine(row: PluginRow): string {
    return [row.author, row.license, rowSource(row)].filter(Boolean).join(', ')
  }

  function rowError(row: PluginRow): string {
    if (row.incompatible && row.incompatibleDetail) return describeCompatibility(row.incompatibleDetail)
    return row.file?.error || ''
  }

  let versionsMenu = $state<{ row: PluginRow; anchor: HTMLElement } | null>(null)
  let detailsMenu = $state<{ row: PluginRow; anchor: HTMLElement } | null>(null)
  let downgradeConfirm = $state<{
    row: PluginRow
    anchor: HTMLElement
    repoId: string
    path: string
    ver: PluginVersion
  } | null>(null)

  function openVersions(row: PluginRow, anchor: HTMLElement): void {
    detailsMenu = null
    downgradeConfirm = null
    versionsMenu = { row, anchor }
    void loadVersions(row)
  }

  function openDetails(row: PluginRow, anchor: HTMLElement): void {
    versionsMenu = null
    downgradeConfirm = null
    detailsMenu = detailsMenu?.row.key === row.key ? null : { row, anchor }
  }

  async function requestInstall(row: PluginRow): Promise<void> {
    versionsMenu = null
    detailsMenu = null
    downgradeConfirm = null
    if (!(await pluginState.ensureDockerForInstall(row))) return
    await pluginState.install(row)
  }

  function selectVersion(row: PluginRow, loc: { repoId: string; path: string }, ver: PluginVersion, anchor: HTMLElement): void {
    if (ver.installed || ver.compatibility?.compatible === false || !ver.permissions) return
    const plugin = row.plugin
    if (!plugin) {
      void pluginState.installVersion(loc.repoId, loc.path, ver, null, false)
      return
    }
    const downgrade = Boolean(plugin.compatibility.compatible && isVersionDowngrade(plugin.version, ver.version))
    if (downgrade) {
      downgradeConfirm = { row, anchor, repoId: loc.repoId, path: loc.path, ver }
      return
    }
    void pluginState.installVersion(loc.repoId, loc.path, ver, plugin, false)
  }
</script>

{#snippet chips(row: PluginRow)}
  {#if row.incompatible || (row.permissions?.docker && dockerConfigured === false)}
    <HStack spacing="tight" valign="center">
      {#if row.incompatible}
        <Chip text={compatibilityLabel(row.incompatibleDetail)} tint="danger" size="sm" />
      {/if}
      {#if row.permissions?.docker && dockerConfigured === false}<Chip text={t('plugins.docker.needed')} tint="warning" size="sm" />{/if}
    </HStack>
  {/if}
{/snippet}

{#snippet actions(row: PluginRow)}
  <HStack valign="center" halign="end">
    {#if row.plugin}
      {@const plugin = row.plugin}
      {#if row.update}
        {@const updating = pluginState.isUpdating(row.key)}
        <Button buttonStyle="neutral" icon={{ name: 'upgrade' }} title={t('common.actions.update')} ariaLabel={t('common.actions.update')}
          loading={updating} disabled={updating} onclick={() => void pluginState.updatePlugin(row)} />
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
        onclick={() => void requestInstall(row)}
      />
    {/if}
  </HStack>
{/snippet}

{#snippet pluginRow(plugin: PluginRow, inlineChips: boolean)}
  {#snippet accessories()}
    {#if plugin.version}
      <Text size="sm" foregroundStyle="secondary">{plugin.update ? describeUpdate(plugin.update) : `v${plugin.version}`}</Text>
    {/if}
    <Button buttonStyle="text" size="sm" bleed icon={{ name: 'info' }} title={t('plugins.details')} ariaLabel={t('plugins.details')}
      onclick={(e) => openDetails(plugin, e.currentTarget as HTMLElement)} />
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
  padding="tight"
  onclose={() => { versionsMenu = null }}
  label={t('plugins.versions')}
>
  {#snippet children({ close })}
    {#if versionsMenu}
      {@const currentRow = versionsMenu.row}
      {@const currentAnchor = versionsMenu.anchor}
      {@const versions = versionList(currentRow)}
      <List
        items={versions}
        itemKey={(ver) => ver.commit}
        selection={versions.find((ver) => ver.installed)?.commit}
        disabled={versionDisabled}
        maxHeight="40vh"
        elev={false}
        dividers={false}
        loading={isLoadingVersions(currentRow)}
        skeletonRows={3}
        ariaLabel={t('plugins.versions')}
        onselect={(ver) => {
          if (ver.installed) return
          const loc = repoLocation(currentRow)
          if (!loc) return
          close()
          selectVersion(currentRow, loc, ver, currentAnchor)
        }}
      >
        {#snippet row(ver)}
          <span class="version-row" title={versionTitle(ver)}>
            <HStack valign="center">
              <Text size="sm" mono weight="medium">v{ver.version}</Text>
              <Text size="xs" mono foregroundStyle="tertiary">{ver.commit.slice(0, 7)}</Text>
              {#if ver.installed}
                <Chip text={t('plugins.version_current')} tint="accent" size="sm" />
              {:else if ver.compatibility && !ver.compatibility.compatible}
                <Chip text={compatibilityLabel(ver.compatibility)} tint="danger" size="sm" />
              {/if}
            </HStack>
          </span>
        {/snippet}
        {#snippet empty()}
          <Text size="sm" foregroundStyle="secondary">{t('plugins.versions.empty')}</Text>
        {/snippet}
      </List>
    {/if}
  {/snippet}
</FloatingView>

<FloatingView
  open={Boolean(downgradeConfirm)}
  anchor={downgradeConfirm?.anchor}
  width="sm"
  onclose={() => { downgradeConfirm = null }}
  label={t('plugins.rollback')}
>
  {#snippet children({ close })}
    {#if downgradeConfirm}
      <VStack spacing="default">
        <VStack spacing="tight">
          <Text size="sm" weight="medium">{t('plugins.rollback')}</Text>
          <Text size="xs" foregroundStyle="secondary">{t('plugins.downgrade.warning')}</Text>
        </VStack>
        <HStack spacing="tight" halign="end">
          <Button buttonStyle="text" text={t('common.actions.no')} onclick={close} />
          <Button
            buttonStyle="prominent"
            text={t('common.actions.yes')}
            onclick={() => {
              const pending = downgradeConfirm
              close()
              if (pending) {
                void pluginState.installVersion(pending.repoId, pending.path, pending.ver, pending.row.plugin, true)
              }
            }}
          />
        </HStack>
      </VStack>
    {/if}
  {/snippet}
</FloatingView>

<FloatingView
  open={Boolean(detailsMenu)}
  anchor={detailsMenu?.anchor}
  width="sm"
  align="start"
  onclose={() => { detailsMenu = null }}
  label={t('plugins.details')}
>
  {#snippet children({ close })}
    {#if detailsMenu}
      {@const current = detailsMenu.row}
      {@const error = rowError(current)}
      {@const meta = rowMetaLine(current)}
      <VStack spacing="default">
        {#if current.description || meta}
          <VStack spacing="tight">
            {#if current.description}
              <Text size="xs" foregroundStyle="secondary">{current.description}</Text>
            {/if}
            {#if meta}
              <Text size="xs" foregroundStyle="tertiary">{meta}</Text>
            {/if}
          </VStack>
        {/if}

        {#if error}
          <Text size="xs" tint="danger">{error}</Text>
        {/if}

        {#if current.permissions}
          <PluginPermissionList
            hosts={current.permissions.hosts}
            unsafe={current.permissions.unsafe}
            docker={current.permissions.docker}
            libraries={current.permissions.libraries}
          />
        {/if}

        {#if current.plugin && current.plugin.pages.length > 0}
          {@const pluginId = current.plugin.id}
          <VStack spacing="tight">
            <HStack spacing="tight" valign="center">
              <Icon name="open_in_new" size="sm" foregroundStyle="secondary" />
              <Text size="xs" weight="medium">{t('plugins.views')}</Text>
            </HStack>
            <HStack spacing="tight" wrap>
              {#each current.plugin.pages as page (page.id)}
                <Button
                  buttonStyle="text"
                  size="sm"
                  bleed
                  text={page.title}
                  onclick={() => {
                    close()
                    window.location.hash = pluginPageHref(pluginId, page.id)
                  }}
                />
              {/each}
            </HStack>
          </VStack>
        {/if}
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
