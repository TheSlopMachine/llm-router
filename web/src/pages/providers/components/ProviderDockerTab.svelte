<script lang="ts">
  import { Banner, Button, ContentUnavailable, DeleteButton, HStack, RowText, Section, Table, Text, VStack, confirmAt, modal, type TableColumn } from '@fuckyouryan/fui'
  import { containerStatus, containerTarget, describeImage, stageHint, type DockerRow } from '$lib/docker'
  import { t, tx } from '$lib/i18n.svelte'
  import type { DockerContainerStatus } from '$lib/types'
  import DockerLogs from './DockerLogs.svelte'
  import type { ProviderDockerState } from './docker-state.svelte'

  let { docker }: { docker: ProviderDockerState } = $props()

  const columns: TableColumn[] = [
    { key: 'name', title: t('common.labels.name'), width: '1fr', priority: 1 },
    { key: 'status', title: t('common.labels.status'), width: '1fr', priority: 1 },
    { key: 'actions', title: t('common.labels.actions'), width: 'auto', align: 'right', priority: 1 },
  ]

  function remove(container: DockerContainerStatus, anchor: HTMLElement): void {
    void confirmAt(anchor, {
      title: t('providers.docker.delete.title'),
      body: `${t('misc.delete_confirm')} "${containerTarget(container)}"? ${t('common.undo.cannot_undo')}`,
      busyLabel: t('common.actions.deleting'),
      run: () => docker.act(container, ['remove']),
    })
  }

  function openLogs(container: DockerContainerStatus): void {
    const target = containerTarget(container)
    modal.open({
      title: tx('providers.docker.logs.title', { target }),
      content: DockerLogs,
      size: 'lg',
      severity: 'low',
      props: { pluginId: docker.pluginId, target },
    })
  }
</script>

{#snippet rowName(row: DockerRow)}
  <RowText title={row.name} subtitle={row.kind === 'image' ? t('providers.docker.image.label') : t('providers.docker.container.label')} lineLimit={1} />
{/snippet}

{#snippet rowStatus(row: DockerRow)}
  {#if row.kind === 'image'}
    <RowText title={describeImage(row.image)} subtitle={row.image.error} tint={row.image.state === 'failed' ? 'danger' : undefined} />
  {:else}
    {@const status = containerStatus(row.container)}
    <RowText title={status.label} subtitle={status.caption} tint={status.tint} />
  {/if}
{/snippet}

{#snippet rowActions(row: DockerRow)}
  {#if row.kind === 'container'}
    {@const container = row.container}
    <HStack halign="end">
      {#if container.state === 'running'}
        <Button buttonStyle="text" icon={{ name: 'restart_alt' }} ariaLabel={t('providers.docker.restart.action')} title={t('providers.docker.restart.action')} disabled={docker.acting} onclick={() => void docker.act(container, ['stop', 'start'])} />
        <Button buttonStyle="text" icon={{ name: 'stop', filled: true }} ariaLabel={t('providers.docker.stop.action')} title={t('providers.docker.stop.action')} disabled={docker.acting} onclick={() => void docker.act(container, ['stop'])} />
      {:else}
        <Button buttonStyle="text" icon={{ name: 'play_arrow' }} ariaLabel={t('providers.docker.start.action')} title={t('providers.docker.start.action')} disabled={docker.acting} onclick={() => void docker.act(container, ['start'])} />
      {/if}
      <Button buttonStyle="text" icon={{ name: 'article' }} ariaLabel={t('providers.docker.logs.action')} title={t('providers.docker.logs.action')} onclick={() => openLogs(container)} />
      <DeleteButton label={t('providers.docker.delete.title')} disabled={docker.acting} onclick={(e) => remove(container, e.currentTarget as HTMLElement)} />
    </HStack>
  {/if}
{/snippet}

<Section>
  {#if docker.error}
    <Banner tint="danger" text={docker.error} />
  {/if}
  {#if docker.view}
    {#if !docker.configured}
      <Banner tint="info" text={t('providers.docker.unconfigured.hint')} />
    {:else if docker.view.error}
      <Banner tint="warning" text={docker.view.error} />
      {#if docker.view.error_stage}
        <Text size="sm">{stageHint(docker.view.error_stage)}</Text>
      {/if}
    {/if}
    {#if docker.configured && !docker.view.error}
      <Table {columns} rows={docker.rows} rowKey={(row) => row.id}>
        {#snippet cell({ column, row })}
          {#if column.key === 'name'}
            {@render rowName(row)}
          {:else if column.key === 'status'}
            {@render rowStatus(row)}
          {:else}
            {@render rowActions(row)}
          {/if}
        {/snippet}
        {#snippet card({ row })}
          <HStack valign="center">
            <VStack grow>{@render rowName(row)}</VStack>
            {@render rowActions(row)}
          </HStack>
          {@render rowStatus(row)}
        {/snippet}
        {#snippet empty()}
          <ContentUnavailable title={t('providers.docker.containers.empty')} />
        {/snippet}
      </Table>
    {/if}
  {/if}
</Section>
