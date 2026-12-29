<script lang="ts">
  import { onDestroy, untrack } from 'svelte'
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
  import { viewport } from '$lib/viewport.svelte'
  import type { ViewColumn, ViewNode, ViewRow } from '$lib/types'
  import { getViewHost, isNode } from './host'
  import { stripUploadSecrets } from './upload'
  import ViewNodes from './ViewNodes.svelte'

  let { node, allowGrow = false }: { node: ViewNode; allowGrow?: boolean } = $props()

  const host = getViewHost()

  const pageSize = 100
  // Fallback height when a loaded table cannot grow to fill the page (modals, opt-out).
  const loadedHeight = '32rem'
  let requests = 0
  let destroyed = false
  let searchTimer: ReturnType<typeof setTimeout> | null = null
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
  let appliedSearch = $state('')
  let sortKey = $state<string | null>(null)
  let sortDir = $state<TableSortDir | null>(null)

  function onSearchInput(value: string): void {
    search = value
    if (!node.loader || value === '') {
      if (searchTimer) {
        clearTimeout(searchTimer)
        searchTimer = null
      }
      appliedSearch = value
      return
    }
    if (searchTimer) clearTimeout(searchTimer)
    searchTimer = setTimeout(() => {
      searchTimer = null
      appliedSearch = value
    }, 300)
  }

  onDestroy(() => {
    destroyed = true
    requests++
    if (searchTimer) {
      clearTimeout(searchTimer)
      searchTimer = null
    }
  })

  // A loaded table renders its header and body as separate CSS grids, so an
  // intrinsic width (auto, min-content, max-content, fit-content) resolves
  // differently in each grid and shifts headers out of line with cells.
  function isIntrinsicWidth(width: string | undefined): boolean {
    if (!width) return false
    const value = width.trim().toLowerCase()
    return value === 'auto'
      || value === 'min-content'
      || value === 'max-content'
      || value === 'fit-content'
      || value.startsWith('fit-content(')
  }

  const rawColumns = $derived<ViewColumn[]>(Array.isArray(node.columns) ? node.columns : [])

  const columns = $derived<TableColumn[]>(
    rawColumns.map((column) => {
      const actions = column.key === 'actions'
      const width = node.loader
        ? (isIntrinsicWidth(column.width) ? undefined : column.width)
        : (column.width ?? (actions ? 'auto' : undefined))
      const priority = column.priority === 2 || column.priority === 3 ? column.priority : undefined
      const minWidth = typeof column.min_width === 'string' && column.min_width.trim() ? column.min_width : undefined
      return {
        key: column.key,
        title: column.title,
        width,
        minWidth,
        priority,
        sortable: column.sortable === true,
        align: column.align === 'end' || (actions && !column.align)
          ? 'right'
          : column.align === 'center' ? 'center' : 'left',
      }
    }),
  )

  const primaryColumn = $derived(rawColumns.find((column) => column.key !== 'actions') ?? null)
  const actionsColumn = $derived(rawColumns.find((column) => column.key === 'actions') ?? null)
  const detailColumns = $derived(rawColumns.filter((column) => column !== primaryColumn && column !== actionsColumn))

  const fillsHeight = $derived(
    allowGrow && !host.inModal && !viewport.mobile && (node.grow === true || (node.loader === true && node.grow !== false)),
  )

  const tableScroll = $derived<{ lazy: true; grow: true } | { lazy: true; maxHeight: string } | { lazy?: false; grow?: boolean }>(
    node.loader
      ? (host.inModal
        ? { lazy: true, maxHeight: loadedHeight }
        : viewport.mobile
          ? { lazy: true, maxHeight: '60vh' }
          : fillsHeight
            ? { lazy: true, grow: true }
            : { lazy: true, maxHeight: loadedHeight })
      : fillsHeight
        ? { lazy: false, grow: true }
        : {},
  )

  const listMaxHeight = $derived(
    node.loader
      ? (host.inModal
        ? loadedHeight
        : viewport.mobile
          ? '60vh'
          : fillsHeight
            ? undefined
            : loadedHeight)
      : undefined,
  )

  function cellText(value: unknown): string {
    return typeof value === 'string' || typeof value === 'number' ? String(value) : ''
  }

  function searchText(value: unknown): string {
    if (typeof value === 'string' || typeof value === 'number') return String(value)
    if (isNode(value)) {
      if (typeof value.text === 'string') return value.text
      if (typeof value.label === 'string') return value.label
      if (typeof value.title === 'string') return value.title
    }
    return ''
  }

  function isEmptyValue(value: unknown): boolean {
    if (value === undefined || value === null) return true
    if (typeof value === 'string' || typeof value === 'number') {
      const valueText = String(value).trim()
      return valueText === '' || valueText === '—' || valueText === '-'
    }
    if (isNode(value) && value.type === 'text') {
      const valueText = (value.text ?? '').trim()
      return valueText === '' || valueText === '—' || valueText === '-'
    }
    if (isNode(value) && value.type === 'modalities') {
      return (value.input?.length ?? 0) === 0 && (value.output?.length ?? 0) === 0
    }
    return false
  }

  function cardMeta(row: ViewRow): string[] {
    const items: string[] = []
    for (const column of detailColumns) {
      const value = row[column.key]
      if (isNode(value) || isEmptyValue(value)) continue
      const text = cellText(value).trim()
      items.push(column.title ? `${column.title}: ${text}` : text)
    }
    return items
  }

  function cardNodes(row: ViewRow): ViewNode[] {
    const items: ViewNode[] = []
    for (const column of detailColumns) {
      const value = row[column.key]
      if (!isNode(value) || isEmptyValue(value)) continue
      items.push(value)
    }
    return items
  }

  // Static rows are filtered and sorted here; a loader does both on the server.
  const rows = $derived.by(() => {
    if (node.loader) return loaded
    const source = Array.isArray(node.rows) ? node.rows : []
    const needle = appliedSearch.trim().toLowerCase()
    const filtered = needle
      ? source.filter((row) => Object.values(row).some((value) => searchText(value).toLowerCase().includes(needle)))
      : source
    if (!sortKey || !sortDir) return filtered
    const key = sortKey
    const sign = sortDir === 'asc' ? 1 : -1
    return [...filtered].sort((a, b) => sign * searchText(a[key]).localeCompare(searchText(b[key]), undefined, { numeric: true }))
  })

  const rowIndices = $derived.by(() => {
    const map = new Map<ViewRow, number>()
    if (node.row_key) return map
    for (let index = 0; index < rows.length; index++) map.set(rows[index], index)
    return map
  })

  function rowKey(row: ViewRow): string {
    const key = node.row_key ? row[node.row_key] : undefined
    if (typeof key === 'string' || typeof key === 'number') return String(key)
    return String(rowIndices.get(row) ?? 0)
  }

  async function load(offset: number, keepScroll = false): Promise<void> {
    if (!node.key || destroyed) return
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
        search: appliedSearch.trim() || undefined,
      })
      if (destroyed || request !== requests) return
      stripUploadSecrets(page.rows.flatMap((row) => Object.values(row).filter(isNode)))
      // Query changes start at the top. view:reload keeps the current scroll.
      if (offset === 0 && !keepScroll) scrollProxy.scrollToEdge('top', false)
      loaded = offset === 0 ? page.rows : [...loaded, ...page.rows]
      total = offset > 0 && page.rows.length === 0 ? loaded.length : page.total
    } catch (e) {
      if (!destroyed && request === requests) failure = getErrorMessage(e)
    } finally {
      if (!destroyed && request === requests) loading = false
    }
  }

  // Reload when the loader identity or query changes. A new node object from
  // the parent interval render is not a new query.
  const queryToken = $derived.by(() => {
    if (!node.loader || !node.key) return ''
    return `${node.key}\n${sortKey ?? ''}\n${sortDir ?? ''}\n${appliedSearch}`
  })
  const reloadCount = $derived(node.loader && node.key ? host.reloads(node.key) : 0)
  let lastQuery = ''

  $effect(() => {
    if (!queryToken) return
    const query = queryToken
    const reloads = reloadCount
    untrack(() => {
      const queryChanged = query !== lastQuery
      lastQuery = query
      void reloads
      void load(0, !queryChanged)
    })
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

<div class="table-region" class:fills={fillsHeight} title={node.tooltip}>
  {#if node.search}
    <SearchField bind:value={() => search, onSearchInput} placeholder={node.placeholder} />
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
      {#snippet card({ row })}
        {@const meta = cardMeta(row)}
        {@const nodes = cardNodes(row)}
        {@const statusNodes = nodes.filter((item) => item.type === 'status')}
        {@const otherNodes = nodes.filter((item) => item.type !== 'status')}
        <HStack valign="center" spacing="default">
          <VStack spacing="tight" grow>
            <div class="card-primary">
              {#if primaryColumn}
                {@const primaryValue = row[primaryColumn.key]}
                {#if isNode(primaryValue)}
                  <ViewNodes nodes={[primaryValue]} />
                {:else}
                  <Text variant="value" text={cellText(primaryValue)} />
                {/if}
              {/if}
            </div>
            {#if meta.length > 0}
              <HStack wrap spacing="default" valign="center">
                {#each meta as item, index (`${rowKey(row)}-meta-${index}`)}
                  <Text variant="caption" text={item} />
                {/each}
              </HStack>
            {/if}
            {#if otherNodes.length > 0}
              <HStack wrap spacing="default" valign="center">
                <ViewNodes nodes={otherNodes} />
              </HStack>
            {/if}
            {#if statusNodes.length > 0}
              <HStack wrap spacing="default" valign="center">
                <ViewNodes nodes={statusNodes} />
              </HStack>
            {/if}
          </VStack>
          {#if actionsColumn && !isEmptyValue(row[actionsColumn.key])}
            <HStack spacing="tight" valign="center">
              {@render cellContent(row[actionsColumn.key])}
            </HStack>
          {/if}
        </HStack>
      {/snippet}
    </Table>
  {:else}
    <List
      maxHeight={listMaxHeight}
      grow={fillsHeight || undefined}
      style={fillsHeight ? 'flex: 0 1 auto; min-height: 0' : undefined}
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
              {#if item.trailing !== undefined && item.trailing !== null}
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
</div>

<style>
  .table-region {
    display: flex;
    flex-direction: column;
    gap: var(--fui-spacing-tight);
    min-width: 0;
  }
  /* Hugs shorter content and shrinks to the remaining viewport height when overflowing. */
  .table-region.fills {
    flex: 0 1 auto;
    min-height: 0;
  }
  .table-region.fills > :global(*) {
    flex-shrink: 0;
  }
  .card-primary {
    min-width: 0;
    overflow-wrap: anywhere;
  }
</style>
