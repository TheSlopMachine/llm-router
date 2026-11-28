<script lang="ts">
  import { HStack, Text, Table, Chip, ContentUnavailable, Section, Banner, type TableColumn } from '@fuckyouryan/fui'
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { formatNanoLatency as formatLatency } from '$lib/format'
  import type { Proxy } from '$lib/types'
  import { t } from '$lib/i18n.svelte'

  // The pool can hold thousands of proxies: the table is lazy and renders only the rows in view.
  let proxies = $state.raw<Proxy[]>([])
  let loading = $state(true)
  let error = $state('')

  const columns: TableColumn[] = [
    { key: 'url', title: t('proxy.url'), width: '1fr', priority: 1 },
    { key: 'latency', title: t('proxy.latency'), width: 'var(--fui-table-col-sm)', align: 'right', priority: 2 },
    { key: 'score', title: t('proxy.score'), width: 'var(--fui-table-col-xs)', align: 'right', priority: 2 },
  ]

  onMount(async () => {
    try {
      proxies = await api.proxies.list()
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      loading = false
    }
  })
</script>

<!-- the rest of the page; the table body scrolls inside it -->
<Section title={t('proxy.pool.healthy')} count={loading ? undefined : proxies.length} grow minHeight="var(--app-section-min-h)">
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}
  <Table {columns} rows={proxies} rowKey={(proxy) => (proxy as Proxy).id} {loading} lazy grow>
    {#snippet cell({ column, row })}
      {@const proxy = row as Proxy}
      {#if column.key === 'url'}
        <HStack spacing="tight" valign="center">
          {#if proxy.location}<Chip text={proxy.location} size="sm" />{/if}
          <Text variant="value" mono lineLimit={1}>{proxy.url}</Text>
        </HStack>
      {:else if column.key === 'latency'}
        <Text size="sm">{formatLatency(proxy.latency)}</Text>
      {:else if column.key === 'score'}
        <Text size="sm">{proxy.score.toFixed(2)}</Text>
      {/if}
    {/snippet}
    {#snippet card({ row })}
      {@const proxy = row as Proxy}
      <HStack spacing="tight" valign="center">
        {#if proxy.location}<Chip text={proxy.location} size="sm" />{/if}
        <Text variant="value" mono lineLimit={1}>{proxy.url}</Text>
      </HStack>
      <Text variant="caption">{t('proxy.latency')}: {formatLatency(proxy.latency)} · {t('proxy.score')}: {proxy.score.toFixed(2)}</Text>
    {/snippet}
    {#snippet empty()}
      <ContentUnavailable title={t('proxy.pool.empty')} />
    {/snippet}
  </Table>
</Section>
