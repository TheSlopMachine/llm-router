<script lang="ts">
  import { Banner, Card, ContentUnavailable, Gauge, Grid, HStack, ProgressView, RowText, Section, Swap, Table, Text, type TableColumn, type Tint } from '@fuckyouryan/fui'
  import { containerStatus, containerTarget } from '$lib/docker'
  import { formatBytes, formatPercent } from '$lib/format'
  import { t, type TranslationKey } from '$lib/i18n.svelte'
  import { livePerformance } from '$lib/live-performance.svelte'
  import type { PerformanceBreakdown, PerformanceContainer, PerformanceHost } from '$lib/types'

  const snapshot = $derived(livePerformance.snapshot)

  const hosts = $derived<PerformanceHost[]>(snapshot?.hosts ?? [])

  type Resource = 'cpu' | 'memory' | 'storage'
  // The legend rounds sizes to whole units: "168.9 MB" in the tip font reads like "1689 MB".
  const wholeBytes = (value: number): string => formatBytes(value, 0)
  const RESOURCES: { key: Resource; label: TranslationKey; format: (value: number) => string }[] = [
    { key: 'cpu', label: 'metrics.performance.cpu.label', format: formatPercent },
    { key: 'memory', label: 'metrics.performance.memory.label', format: wholeBytes },
    { key: 'storage', label: 'metrics.performance.storage.label', format: wholeBytes },
  ]

  const PARTS: { key: 'router' | 'docker' | 'other'; label: TranslationKey; tint: Tint }[] = [
    { key: 'router', label: 'metrics.performance.router.label', tint: 'success' },
    { key: 'docker', label: 'metrics.performance.docker.label', tint: 'info' },
    { key: 'other', label: 'metrics.performance.other.label', tint: 'neutral' },
  ]

  /** the parts a host has: a Docker host on another machine runs no router, the router host lists Docker only when it runs there */
  function segments(host: PerformanceHost, breakdown: PerformanceBreakdown) {
    return PARTS
      .filter((part) => !(host.role === 'docker' && part.key === 'router'))
      .filter((part) => part.key !== 'docker' || host.has_docker)
      .map((part) => ({ name: t(part.label), value: breakdown[part.key], tint: part.tint }))
  }

  function used(breakdown: PerformanceBreakdown): string {
    if (breakdown.total <= 0) return ''
    return formatPercent(((breakdown.router + breakdown.docker + breakdown.other) / breakdown.total) * 100)
  }

  const columns: TableColumn[] = [
    { key: 'plugin', title: t('metrics.performance.plugin.label'), width: '1fr', minWidth: 'var(--fui-table-col-lg)', priority: 1 },
    { key: 'container', title: t('providers.docker.container.label'), width: '1fr', minWidth: 'var(--fui-table-col-xl)', priority: 1 },
    { key: 'status', title: t('common.labels.status'), width: '1fr', minWidth: 'var(--fui-table-col-lg)', priority: 2 },
    { key: 'cpu', title: t('metrics.performance.cpu.label'), minWidth: 'var(--fui-table-col-xs)', align: 'right', priority: 1 },
    { key: 'memory', title: t('metrics.performance.memory.label'), minWidth: 'var(--fui-table-col-sm)', align: 'right', priority: 2 },
    { key: 'storage', title: t('metrics.performance.storage.label'), minWidth: 'var(--fui-table-col-sm)', align: 'right', priority: 3 },
  ]

  function containerName(container: PerformanceContainer): string {
    return container.role === 'gateway' ? t('metrics.performance.gateway.label') : containerTarget(container)
  }
</script>

{#if livePerformance.error}<Banner tint="danger" text={`${t('metrics.performance.load.error')}: ${livePerformance.error}`} />{/if}

<Swap key={snapshot === null}>
{#if snapshot === null}
  {#if !livePerformance.error}
    <ProgressView />
  {/if}
{:else}
  {#each hosts as host (host.role)}
    <Section title={t(host.role === 'docker' ? 'metrics.performance.docker_host.title' : 'metrics.performance.router_host.title')}>
      <Grid min="sm" spacing="group">
        {#each RESOURCES as resource (resource.key)}
          <Card>
            <HStack halign="center">
              <Gauge
                label={t(resource.label)}
                segments={segments(host, host[resource.key])}
                max={host[resource.key].total}
                value={used(host[resource.key])}
                format={resource.format}
              />
            </HStack>
          </Card>
        {/each}
      </Grid>
    </Section>
  {/each}

  {#if snapshot.docker_configured}
    <!-- the section takes the height left in the page: the windowed table scrolls inside it -->
    <Section title={t('metrics.performance.containers.title')} count={snapshot.containers.length} grow minHeight="var(--app-section-min-h)">
      {#if snapshot.docker_error}
        <Banner tint="danger" text={`${t('metrics.performance.docker.error')}: ${snapshot.docker_error}`} />
      {/if}
      {#if snapshot.docker_host_error}
        <Banner tint="warning" text={`${t('metrics.performance.docker_host.error')}: ${snapshot.docker_host_error}`} />
      {/if}
      <Table
        {columns}
        rows={snapshot.containers}
        rowKey={(row) => `${(row as PerformanceContainer).plugin_id}/${(row as PerformanceContainer).role}/${containerTarget(row as PerformanceContainer)}`}
        lazy
        grow
      >
        {#snippet cell({ column, row })}
          {@const container = row as PerformanceContainer}
          {#if column.key === 'plugin'}
            <Text>{container.plugin_name}</Text>
          {:else if column.key === 'container'}
            <Text>{containerName(container)}</Text>
          {:else if column.key === 'status'}
            <!-- one line: every row keeps the same height -->
            {@const status = containerStatus(container)}
            <RowText title={status.label} tint={status.tint} />
          {:else if column.key === 'cpu'}
            <Text>{formatPercent(container.cpu_percent)}</Text>
          {:else if column.key === 'memory'}
            <Text>{formatBytes(container.memory_bytes)}</Text>
          {:else}
            <Text>{formatBytes(container.storage_bytes)}</Text>
          {/if}
        {/snippet}
        {#snippet card({ row })}
          {@const container = row as PerformanceContainer}
          {@const status = containerStatus(container)}
          <RowText title={`${container.plugin_name}: ${containerName(container)}`} subtitle={`${formatPercent(container.cpu_percent)}, ${formatBytes(container.memory_bytes)}`} />
          <RowText title={status.label} tint={status.tint} />
        {/snippet}
        {#snippet empty()}
          <ContentUnavailable title={t('metrics.performance.containers.empty')} />
        {/snippet}
      </Table>
    </Section>
  {/if}
{/if}
</Swap>
