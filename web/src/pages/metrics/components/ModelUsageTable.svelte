<script lang="ts">
  import { CHART_NEUTRAL, Checkbox, ContentUnavailable, HStack, SeriesMark, Table, Text, VStack, type TableColumn, type TableSortDir, type Tint } from '@fuckyouryan/fui'
  import { formatCount, formatMoney, formatPercent } from '$lib/format'
  import { t, tx } from '$lib/i18n.svelte'
  import type { MetricsModelUsage } from '$lib/types'

  let { rows, tints, loading, picked, maxHeight, onpick }: {
    /** most requests first */
    rows: MetricsModelUsage[]
    /** the charted models and their tints; every other model is neutral */
    tints: Map<string, Tint>
    loading: boolean
    /** the models the charts show; none: all of them */
    picked: string[]
    maxHeight?: string
    onpick: (models: string[]) => void
  } = $props()

  const tableBounds = $derived(
    maxHeight !== undefined
      ? { lazy: true as const, maxHeight }
      : { lazy: true as const, grow: true as const },
  )

  const columns: TableColumn[] = [
    { key: 'select', title: '', contentWidth: 'var(--fui-checkbox-box)' },
    { key: 'model', title: t('metrics.usage.model.label'), width: '2fr', minWidth: 'var(--fui-table-col-2xl)', priority: 1, sortable: true },
    { key: 'share', title: t('metrics.usage.share.label'), minWidth: 'var(--fui-table-col-xs)', align: 'right', priority: 2, sortable: true },
    { key: 'requests', title: t('metrics.usage.requests.label'), minWidth: 'var(--fui-table-col-md)', align: 'right', priority: 1, sortable: true },
    { key: 'errors', title: t('metrics.usage.errors.label'), minWidth: 'var(--fui-table-col-sm)', align: 'right', priority: 1, sortable: true },
    { key: 'input', title: t('metrics.usage.input.label'), minWidth: 'var(--fui-table-col-sm)', align: 'right', priority: 2, sortable: true },
    { key: 'output', title: t('metrics.usage.output.label'), minWidth: 'var(--fui-table-col-sm)', align: 'right', priority: 2, sortable: true },
    { key: 'cost', title: t('metrics.usage.cost.label'), minWidth: 'var(--fui-table-col-xs)', align: 'right', priority: 1, sortable: true },
  ]

  let sortKey = $state<string | null>(null)
  let sortDir = $state<TableSortDir | null>(null)

  const totalRequests = $derived(rows.reduce((total, row) => total + row.requests, 0))
  const pickedRows = $derived(rows.filter((row) => picked.includes(row.model)).length)

  const share = (usage: MetricsModelUsage): string => formatPercent(totalRequests === 0 ? 0 : (usage.requests / totalRequests) * 100)
  const errorRate = (usage: MetricsModelUsage): number => (usage.requests === 0 ? 0 : (usage.errors / usage.requests) * 100)
  const cost = (usage: MetricsModelUsage): string => (usage.priced_requests === 0 ? '-' : formatMoney(usage.charge_usd))

  function sortValue(usage: MetricsModelUsage, key: string): number | string {
    switch (key) {
      case 'model':
        return usage.model
      case 'share':
      case 'requests':
        return usage.requests
      case 'errors':
        return errorRate(usage)
      case 'input':
        return usage.tokens_input
      case 'output':
        return usage.tokens_output
      case 'cost':
        return usage.priced_requests === 0 ? -1 : usage.charge_usd
      default:
        return ''
    }
  }

  function handleSort(key: string): void {
    if (sortKey === key) {
      if (sortDir === 'asc') sortDir = 'desc'
      else if (sortDir === 'desc') {
        sortKey = null
        sortDir = null
      } else {
        sortDir = 'asc'
      }
    } else {
      sortKey = key
      sortDir = 'asc'
    }
  }

  const sortedRows = $derived.by(() => {
    const key = sortKey
    const dir = sortDir
    if (!key || !dir) return rows
    const next = [...rows]
    next.sort((a, b) => {
      const av = sortValue(a, key)
      const bv = sortValue(b, key)
      const cmp = typeof av === 'number' && typeof bv === 'number'
        ? av - bv
        : String(av).localeCompare(String(bv), undefined, { sensitivity: 'base', numeric: true })
      return dir === 'asc' ? cmp : -cmp
    })
    return next
  })

  /** where the cost comes from; empty for a model without a price */
  function costDetail(usage: MetricsModelUsage): string {
    if (usage.priced_requests === 0) return ''
    const source = usage.estimated_requests === 0
      ? 'metrics.cost.reported.hint'
      : usage.reported_requests === 0 ? 'metrics.cost.estimated.hint' : 'metrics.cost.mixed.hint'
    return tx('metrics.cost.detail.hint', { value: formatMoney(usage.value_usd), source: t(source) })
  }

  /** a row the picked models leave out of the charts is quieter */
  const left = (usage: MetricsModelUsage): 'tertiary' | undefined => (picked.length > 0 && !picked.includes(usage.model) ? 'tertiary' : undefined)

  function toggle(model: string): void {
    onpick(picked.includes(model) ? picked.filter((other) => other !== model) : [...picked, model])
  }

  function toggleAll(on: boolean): void {
    const names = rows.map((row) => row.model)
    onpick(on ? [...new Set([...picked, ...names])] : picked.filter((model) => !names.includes(model)))
  }
</script>

<Table {columns} rows={sortedRows} rowKey={(row) => (row as MetricsModelUsage).model} {loading} {...tableBounds} {sortKey} {sortDir} onsort={handleSort} onrowclick={(row) => toggle((row as MetricsModelUsage).model)}>
  {#snippet headerCell({ column })}
    {#if column.key === 'select' && rows.length > 0}
      <Checkbox
        checked={pickedRows === rows.length}
        indeterminate={pickedRows > 0 && pickedRows < rows.length}
        ariaLabel={t('common.actions.select_all')}
        onchange={toggleAll}
      />
    {/if}
  {/snippet}
  {#snippet cell({ column, row })}
    {@const usage = row as MetricsModelUsage}
    {#if column.key === 'select'}
      <Checkbox checked={picked.includes(usage.model)} ariaLabel={t('models.bulk.select_row')} onchange={() => toggle(usage.model)} />
    {:else if column.key === 'model'}
      <HStack spacing="tight" valign="center">
        <SeriesMark tint={tints.get(usage.model) ?? CHART_NEUTRAL} />
        <Text lineLimit={1} title={usage.model} foregroundStyle={left(usage)}>{usage.model}</Text>
      </HStack>
    {:else if column.key === 'share'}
      <Text mono foregroundStyle={left(usage) ?? 'secondary'}>{share(usage)}</Text>
    {:else if column.key === 'requests'}
      <Text mono foregroundStyle={left(usage)}>{formatCount(usage.requests)}</Text>
    {:else if column.key === 'errors'}
      <Text mono foregroundStyle="tertiary" tint={usage.errors > 0 ? 'danger' : undefined}>{formatPercent(errorRate(usage))}</Text>
    {:else if column.key === 'input'}
      <Text mono foregroundStyle={left(usage)}>{formatCount(usage.tokens_input)}</Text>
    {:else if column.key === 'output'}
      <Text mono foregroundStyle={left(usage)}>{formatCount(usage.tokens_output)}</Text>
    {:else}
      <Text mono foregroundStyle={left(usage)} title={costDetail(usage)}>{cost(usage)}</Text>
    {/if}
  {/snippet}
  {#snippet card({ row })}
    {@const usage = row as MetricsModelUsage}
    <HStack valign="center">
      <Checkbox checked={picked.includes(usage.model)} ariaLabel={t('models.bulk.select_row')} onchange={() => toggle(usage.model)} />
      <VStack spacing="tight" grow>
        <HStack valign="center">
          <Text variant="value" lineLimit={1} title={usage.model} foregroundStyle={left(usage)}>{usage.model}</Text>
          <SeriesMark tint={tints.get(usage.model) ?? CHART_NEUTRAL} />
        </HStack>
        <HStack spacing="tight" valign="center" wrap>
          <Text variant="caption" mono foregroundStyle={left(usage)}>{t('metrics.usage.requests.label')}: {formatCount(usage.requests)}</Text>
          <Text variant="caption" mono foregroundStyle={left(usage) ?? 'secondary'}>· {share(usage)}</Text>
          {#if usage.errors > 0}
            <Text variant="caption" mono tint="danger">· {t('metrics.usage.errors.label')}: {formatPercent(errorRate(usage))}</Text>
          {/if}
          {#if usage.priced_requests > 0}
            <Text variant="caption" mono foregroundStyle={left(usage)} title={costDetail(usage)}>· {cost(usage)}</Text>
          {/if}
        </HStack>
      </VStack>
    </HStack>
  {/snippet}
  {#snippet empty()}
    <ContentUnavailable title={t('metrics.usage.empty')} caption={t('metrics.usage.empty_desc')} />
  {/snippet}
</Table>
