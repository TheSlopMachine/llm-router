<script lang="ts">
  import { Checkbox, ContentUnavailable, HStack, StatusDot, Table, Text, VStack, type TableColumn, type Tint } from '@fuckyouryan/fui'
  import { formatCount, formatPercent } from '$lib/format'
  import { t } from '$lib/i18n.svelte'
  import type { MetricsModelUsage } from '$lib/types'

  let { rows, tints, loading, picked, onpick }: {
    /** most requests first */
    rows: MetricsModelUsage[]
    /** the charted models and their tints; every other model is neutral */
    tints: Map<string, Tint>
    loading: boolean
    /** the models ticked for the chart */
    picked: string[]
    onpick: (model: string, on: boolean) => void
  } = $props()

  const columns: TableColumn[] = [
    { key: 'select', title: '', contentWidth: 'var(--fui-checkbox-box)' },
    { key: 'tint', title: '', contentWidth: 'var(--fui-ctl-tile-sm)', align: 'center' },
    { key: 'model', title: t('metrics.usage.model.label'), width: '2fr', priority: 1 },
    { key: 'share', title: t('metrics.usage.share.label'), align: 'right', priority: 2 },
    { key: 'requests', title: t('metrics.usage.requests.label'), align: 'right', priority: 1 },
    { key: 'errors', title: t('metrics.usage.errors.label'), align: 'right', priority: 1 },
    { key: 'input', title: t('metrics.usage.input.label'), align: 'right', priority: 2 },
    { key: 'output', title: t('metrics.usage.output.label'), align: 'right', priority: 2 },
  ]

  const totalRequests = $derived(rows.reduce((total, row) => total + row.requests, 0))

  // An error rate from 40% on is orange, from 70% on red.
  const ERROR_RATE_WARNING = 40
  const ERROR_RATE_DANGER = 70

  /** errors per request of a row, in percent */
  const errorRate = (row: MetricsModelUsage): number => (row.requests === 0 ? 0 : (row.errors / row.requests) * 100)

  function errorTint(rate: number): Tint | undefined {
    if (rate >= ERROR_RATE_DANGER) return 'danger'
    if (rate >= ERROR_RATE_WARNING) return 'orange'
    return undefined
  }
</script>

<Table
  {columns}
  {rows}
  rowKey={(row) => (row as MetricsModelUsage).model}
  {loading}
  lazy
  grow
>
  {#snippet cell({ column, row })}
    {@const usage = row as MetricsModelUsage}
    {#if column.key === 'select'}
      <Checkbox checked={picked.includes(usage.model)} ariaLabel={t('models.bulk.select_row')} onchange={(next) => onpick(usage.model, next)} />
    {:else if column.key === 'tint'}
      <StatusDot tint={tints.get(usage.model) ?? 'neutral'} />
    {:else if column.key === 'model'}
      <Text lineLimit={1}>{usage.model}</Text>
    {:else if column.key === 'share'}
      <Text>{formatPercent(totalRequests === 0 ? 0 : (usage.requests / totalRequests) * 100)}</Text>
    {:else if column.key === 'requests'}
      <Text>{formatCount(usage.requests)}</Text>
    {:else if column.key === 'errors'}
      {@const rate = errorRate(usage)}
      <Text tint={errorTint(rate)}>{formatPercent(rate)}</Text>
    {:else if column.key === 'input'}
      <Text>{formatCount(usage.tokens_input)}</Text>
    {:else}
      <Text>{formatCount(usage.tokens_output)}</Text>
    {/if}
  {/snippet}
  {#snippet card({ row })}
    {@const usage = row as MetricsModelUsage}
    {@const rate = errorRate(usage)}
    <HStack valign="center">
      <Checkbox checked={picked.includes(usage.model)} ariaLabel={t('models.bulk.select_row')} onchange={(next) => onpick(usage.model, next)} />
      <StatusDot tint={tints.get(usage.model) ?? 'neutral'} />
      <VStack spacing="tight" grow>
        <Text variant="value">{usage.model}</Text>
        <Text variant="caption">{t('metrics.usage.requests.label')}: {formatCount(usage.requests)}</Text>
        <Text variant="caption" tint={errorTint(rate)}>{t('metrics.usage.errors.label')}: {formatPercent(rate)}</Text>
      </VStack>
    </HStack>
  {/snippet}
  {#snippet empty()}
    <ContentUnavailable title={t('metrics.usage.empty')} />
  {/snippet}
</Table>
