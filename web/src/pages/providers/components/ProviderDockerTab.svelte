<script lang="ts">
  import { Banner, Button, ContentUnavailable, DeleteButton, Field, Form, HStack, RowText, Section, Slider, Table, Text, VStack, confirmAt, modal, toast, type TableColumn } from '@fuckyouryan/fui'
  import {
    CPU_LIMIT_STEP,
    bytesToMebibytes,
    containerStatus,
    containerTarget,
    cpuSliderMax,
    describeImage,
    formatCpuLimit,
    hostCapacityKnown,
    hostFitsMinimum,
    mebibytesToBytes,
    memorySliderMax,
    snapCpuLimit,
    snapMemoryLimit,
    stageHint,
    type DockerRow,
  } from '$lib/docker'
  import { getErrorMessage } from '$lib/errors'
  import { formatBytes } from '$lib/format'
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

  let cpuAnchor: HTMLDivElement | undefined = $state()
  let memoryAnchor: HTMLDivElement | undefined = $state()

  const limits = $derived(docker.limits)
  const capacityKnown = $derived(limits !== null && hostCapacityKnown(limits))
  const limitsEditable = $derived(
    limits !== null &&
      docker.configured &&
      !docker.savingLimits &&
      !docker.view?.error &&
      capacityKnown &&
      hostFitsMinimum(limits),
  )

  let cpuValue = $derived(limits ? limits.allocated.cpu : 0)
  let memoryValue = $derived(limits ? bytesToMebibytes(limits.allocated.memory_bytes) : 0)

  const cpuMin = $derived(limits ? limits.minimum.cpu : 0)
  const cpuMax = $derived(limits ? cpuSliderMax(limits) : 0)
  const memoryMin = $derived(limits ? bytesToMebibytes(limits.minimum.memory_bytes) : 0)
  const memoryMax = $derived(limits ? memorySliderMax(limits) : 0)

  const cpuHint = $derived.by(() => {
    const allocated = formatCpuLimit(cpuValue)
    if (!limits || !capacityKnown) return tx('providers.docker.limits.allocated.hint', { allocated })
    return tx('providers.docker.limits.capacity.hint', { allocated, capacity: formatCpuLimit(limits.maximum.cpu) })
  })
  const memoryHint = $derived.by(() => {
    const allocated = formatBytes(mebibytesToBytes(memoryValue))
    if (!limits || !capacityKnown) return tx('providers.docker.limits.allocated.hint', { allocated })
    return tx('providers.docker.limits.capacity.hint', { allocated, capacity: formatBytes(limits.maximum.memory_bytes) })
  })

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

  function revertLimits(): void {
    if (!limits) return
    cpuValue = limits.allocated.cpu
    memoryValue = bytesToMebibytes(limits.allocated.memory_bytes)
  }

  async function saveLimits(cpu: number, memoryBytes: number, anchor: HTMLElement): Promise<void> {
    const run = () => docker.saveLimits({ cpu, memory_bytes: memoryBytes })
    try {
      if (docker.containerRunning) {
        const confirmed = await confirmAt(anchor, {
          title: t('providers.docker.limits.apply.title'),
          body: t('providers.docker.limits.apply.desc'),
          confirmLabel: t('common.actions.save'),
          busyLabel: t('common.actions.saving'),
          run,
        })
        if (!confirmed) revertLimits()
        return
      }
      await run()
    } catch (e) {
      toast.error(getErrorMessage(e))
      revertLimits()
    }
  }

  function commitCpu(value: number): void {
    if (!limits || !cpuAnchor || !limitsEditable) return
    const cpu = snapCpuLimit(value, limits.minimum.cpu, limits.maximum.cpu)
    cpuValue = cpu
    if (cpu === limits.allocated.cpu) return
    void saveLimits(cpu, limits.allocated.memory_bytes, cpuAnchor)
  }

  function commitMemory(value: number): void {
    if (!limits || !memoryAnchor || !limitsEditable) return
    const minimum = bytesToMebibytes(limits.minimum.memory_bytes)
    const maximum = bytesToMebibytes(limits.maximum.memory_bytes)
    const memory = snapMemoryLimit(value, minimum, maximum)
    memoryValue = memory
    const memoryBytes =
      memory <= minimum ? limits.minimum.memory_bytes : memory >= maximum ? limits.maximum.memory_bytes : mebibytesToBytes(memory)
    if (memoryBytes === limits.allocated.memory_bytes) return
    void saveLimits(limits.allocated.cpu, memoryBytes, memoryAnchor)
  }
</script>

{#snippet dockerBanners()}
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
  {/if}
{/snippet}

{#if docker.limitsConfigurable && limits}
  <Section title={t('providers.docker.limits.title')}>
    {@render dockerBanners()}
    <Form>
      <Field label={t('providers.docker.limits.cpu.label')} hint={cpuHint}>
        <div bind:this={cpuAnchor}>
          <Slider
            bind:value={cpuValue}
            min={cpuMin}
            max={cpuMax}
            step={CPU_LIMIT_STEP}
            disabled={!limitsEditable}
            ariaLabel={t('providers.docker.limits.cpu.label')}
            onchange={commitCpu}
          />
        </div>
      </Field>
      <Field label={t('providers.docker.limits.memory.label')} hint={memoryHint}>
        <div bind:this={memoryAnchor}>
          <Slider
            bind:value={memoryValue}
            min={memoryMin}
            max={memoryMax}
            disabled={!limitsEditable}
            ariaLabel={t('providers.docker.limits.memory.label')}
            onchange={commitMemory}
          />
        </div>
      </Field>
    </Form>
  </Section>
{/if}

{#if !docker.limitsConfigurable || (docker.view && docker.configured && !docker.view.error)}
  <Section>
    {#if !docker.limitsConfigurable}
      {@render dockerBanners()}
    {/if}
    {#if docker.view}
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
{/if}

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
