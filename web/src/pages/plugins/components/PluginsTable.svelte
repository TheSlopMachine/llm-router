<script lang="ts">
  import type { Snippet } from 'svelte'
  import { Table, type TableColumn, Button, Chip, DeleteButton, HStack, Icon, Image, Text, VStack } from '@fuckyouryan/fui'
  import PluginToggle from './PluginToggle.svelte'
  import type { createPluginState } from './plugin-state.svelte'
  import { describeCompatibility, type PluginRow } from '$lib/plugin-search'
  import { subsystemIcon } from '$lib/subsystems'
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
      {#if plugin.origin.manual}
        <Button buttonStyle="neutral" icon={{ name: 'upload_file' }} title={t('plugins.update_from_file')} ariaLabel={t('plugins.update_from_file')}
          onclick={(e) => pluginState.handleAction(plugin, 'update_file', e.currentTarget as HTMLElement)} />
      {/if}
      {#if row.update}
        {@const updating = pluginState.isUpdating(row.key)}
        <Button buttonStyle="neutral" icon={{ name: 'upgrade' }} title={t('common.actions.update')} ariaLabel={t('common.actions.update')}
          loading={updating} disabled={updating} onclick={() => pluginState.reviewOrApply(row)} />
      {/if}
      <DeleteButton onclick={(e) => pluginState.handleAction(plugin, 'delete', e.currentTarget as HTMLElement)} />
      <PluginToggle disabled={plugin.disabled} busy={pluginState.isToggling(plugin.id)} onchange={(enabled) => pluginState.togglePlugin(plugin, enabled)} />
    {:else if !row.incompatible}
      {@const installing = pluginState.isInstalling(row.key)}
      <Button
        buttonStyle="neutral"
        icon={{ name: 'download' }}
        text={viewport.narrow ? '' : (installing ? t('plugins.installing') : t('plugins.install'))}
        ariaLabel={t('plugins.install')}
        loading={installing}
        disabled={installing || !row.permissions}
        onclick={() => pluginState.reviewOrApply(row)}
      />
    {/if}
    <Button buttonStyle="text" icon={{ name: 'info' }} title={t('plugins.details')} ariaLabel={t('plugins.details')}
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
      {@render mark(plugin)}
      <VStack spacing="tight" grow>
        <Text size="md" weight="medium" lineLimit={1}>{plugin.name}</Text>
        {@render summary(plugin)}
      </VStack>
      {@render chips(plugin)}
      {@render actions(plugin)}
    </HStack>
  {/snippet}
  {#snippet card({ row })}
    {@const plugin = row as PluginRow}
    <HStack valign="center">
      {@render mark(plugin)}
      <VStack spacing="tight" grow>
        <Text variant="value">{plugin.name}</Text>
        {@render summary(plugin)}
      </VStack>
      {@render actions(plugin)}
    </HStack>
    {@render chips(plugin)}
  {/snippet}
</Table>
