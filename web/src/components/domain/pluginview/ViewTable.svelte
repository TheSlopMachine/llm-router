<script lang="ts">
  import { untrack } from 'svelte'
  import {
    Banner,
    Button,
    HStack,
    List,
    ListRow,
    ScrollProxy,
    SearchField,
    Table,
    Text,
    VStack,
    type IconName,
    type TableColumn,
    type TableSortDir,
  } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n'
  import { getErrorMessage } from '$lib/errors'
  import type { ViewNode, ViewRow } from '$lib/types'
  import { getViewHost, isNode } from './host'
  import ViewNodes from './ViewNodes.svelte'

  let { node }: { node: ViewNode } = $props()

  const host = getViewHost()

  const pageSize = 100
  // A loaded table scrolls inside this height and loads the next page near its end.
  const loadedHeight = '32rem'
  let requests = 0
  const scrollProxy = new ScrollProxy({
    onscroll: (proxy) => {
      if (!node.loader || loading || failure || loaded.length >= total) return
      if (proxy.remaining < proxy.viewportHeight) void load(loaded.length)
    },
  })

  let loaded = $state.raw<ViewRow[]>([])
  let total = $state(0)
  let loading = $state(false)
  let failure = $state('')
  let search = $state('')
  let sortKey = $state<string | null>(null)
  let sortDir = $state<TableSortDir | null>(null)

  const columns = $derived<TableColumn[]>(
    (Array.isArray(node.columns) ? node.columns : []).map((column) => ({
      key: column.key,
      title: column.title,
      width: column.width,
      sortable: column.sortable === true,
      align: column.align === 'end' ? 'right' : column.align === 'center' ? 'center' : 'left',
    })),
  )

  const tableScroll = $derived<{ lazy: true; maxHeight: string } | { lazy?: false }>(
    node.loader ? { lazy: true, maxHeight: loadedHeight } : {},
  )

  function cellText(value: unknown): string {
    return typeof value === 'string' || typeof value === 'number' ? String(value) : ''
  }

  // Static rows are filtered and sorted here; a loader does both on the server.
  const rows = $derived.by(() => {
    if (node.loader) return loaded
    const source = Array.isArray(node.rows) ? node.rows : []
    const needle = search.trim().toLowerCase()
    const filtered = needle
      ? source.filter((row) => Object.values(row).some((value) => cellText(value).toLowerCase().includes(needle)))
      : source
    if (!sortKey || !sortDir) return filtered
    const key = sortKey
    const sign = sortDir === 'asc' ? 1 : -1
    return [...filtered].sort((a, b) => sign * cellText(a[key]).localeCompare(cellText(b[key]), undefined, { numeric: true }))
  })

  function rowKey(row: ViewRow): string {
    const key = node.row_key ? row[node.row_key] : undefined
    if (typeof key === 'string' || typeof key === 'number') return String(key)
    return String(rows.indexOf(row))
  }

  async function load(offset: number): Promise<void> {
    if (!node.key) return
    const request = ++requests
    loading = true
    failure = ''
    try {
      const page = await host.rows({
        key: node.key,
        offset,
        limit: pageSize,
        sort: sortKey ?? undefined,
        direction: sortDir ?? undefined,
        search: search.trim() || undefined,
      })
      if (request !== requests) return
      // New rows start at the top.
      if (offset === 0) scrollProxy.scrollToEdge('top', false)
      loaded = offset === 0 ? page.rows : [...loaded, ...page.rows]
      total = page.total
    } catch (e) {
      if (request === requests) failure = getErrorMessage(e)
    } finally {
      if (request === requests) loading = false
    }
  }

  // Reload when the loader identity or query changes. A new node object from
  // the parent interval render is not a new query.
  const loadToken = $derived.by(() => {
    if (!node.loader || !node.key) return ''
    return `${node.key}\n${sortKey ?? ''}\n${sortDir ?? ''}\n${search}\n${host.reloads(node.key)}`
  })

  $effect(() => {
    if (!loadToken) return
    untrack(() => void load(0))
  })

  function sort(key: string): void {
    if (sortKey !== key) {
      sortKey = key
      sortDir = 'asc'
    } else if (sortDir === 'asc') {
      sortDir = 'desc'
    } else {
      sortKey = null
      sortDir = null
    }
  }

  function select(row: ViewRow): void {
    if (node.on_select) host.send(node.on_select, { key: rowKey(row) })
  }
</script>

{#snippet cellContent(value: unknown)}
  {#if isNode(value)}
    <ViewNodes nodes={[value]} />
  {:else}
    <Text text={cellText(value)} />
  {/if}
{/snippet}

{#snippet emptyContent()}
  <Text foregroundStyle="secondary" text={node.empty ?? ''} />
{/snippet}

<VStack spacing="tight">
  {#if node.search}
    <SearchField bind:value={search} placeholder={node.placeholder} />
  {/if}
  {#if failure}
    <Banner tint="danger" text={failure} />
  {/if}
  {#if node.type === 'table'}
    <Table
      {...tableScroll}
      proxy={node.loader ? scrollProxy : undefined}
      {columns}
      {rows}
      {rowKey}
      loading={loading && rows.length === 0}
      {sortKey}
      {sortDir}
      onsort={sort}
      onrowclick={node.on_select ? select : undefined}
      empty={node.empty ? emptyContent : undefined}
    >
      {#snippet cell({ column, row })}
        {@render cellContent(row[column.key])}
      {/snippet}
    </Table>
  {:else}
    <List
      maxHeight={node.loader ? loadedHeight : undefined}
      proxy={node.loader ? scrollProxy : undefined}
      items={rows}
      itemKey={rowKey}
      loading={loading && rows.length === 0}
      onselect={node.on_select ? select : undefined}
      empty={node.empty ? emptyContent : undefined}
    >
      {#snippet row(item)}
        {#if isNode(item)}
          <ViewNodes nodes={[item]} />
        {:else}
          <ListRow
            title={cellText(item.title)}
            subtitle={cellText(item.subtitle) || undefined}
            icon={typeof item.icon === 'string' ? (item.icon as IconName) : undefined}
          >
            {#snippet trailing()}
              {#if item.trailing !== undefined}
                {@render cellContent(item.trailing)}
              {/if}
            {/snippet}
          </ListRow>
        {/if}
      {/snippet}
    </List>
  {/if}
  {#if node.loader && loaded.length < total}
    <HStack halign="center">
      <Button buttonStyle="text" text={t('plugins.view.load_more')} loading={loading} onclick={() => void load(loaded.length)} />
    </HStack>
  {/if}
</VStack>
