<script module lang="ts">
  import type { Snippet } from 'svelte'
  import type { ModelPricing, PriceSource } from '$lib/types'

  export interface ModelsTableModel {
    kind: 'model' | 'virtual'
    id: string
    fullId?: string
    name?: string
    description?: string
    providerId?: string
    providerName?: string
    contextWindow?: number
    maxTokens?: number
    inputModalities?: string[]
    outputModalities?: string[]
    capabilities?: string[]
    disabled?: boolean
    hidden?: boolean
    custom?: boolean
    pricing?: ModelPricing
    priceSource?: PriceSource
    source?: unknown
  }

  export type ModelsTableActions = Snippet<[{ model: ModelsTableModel }]>
</script>

<script lang="ts">
  import { Table, type TableColumn, type TableSortDir, Chip, Icon, VStack, HStack, RowText, Text, CopyButton } from '@fuckyouryan/fui'
  import { isSortActive } from '$lib/ui-helpers'
  import { CAPABILITY_META, hasModalities, hasCapabilities } from '../../lib/capabilities'
  import { priceHint, priceText } from '$lib/price'
  import { resolveModelId } from '../../lib/token-scope'
  import ModalitiesFlow from './ModalitiesFlow.svelte'
  import { t } from '../../lib/i18n.svelte'

  let {
    models,
    readonly = false,
    sortable = false,
    draggable = false,
    showProviderLink = false,
    showPrices = false,
    loading = false,
    skeletonRows = 5,
    onreorder,
    actions,
    headerActions,
    select,
    status,
    statusValue,
    empty,
    lazy = false,
    maxHeight,
  }: {
    models: ModelsTableModel[]
    readonly?: boolean
    sortable?: boolean
    draggable?: boolean
    showProviderLink?: boolean
    showPrices?: boolean
    loading?: boolean
    skeletonRows?: number
    /** only the rows in view exist; the table scrolls inside maxHeight, or inside the height left in its column without it */
    lazy?: boolean
    maxHeight?: string
    onreorder?: (from: number, to: number) => void
    actions?: ModelsTableActions
    /** optional header control for the actions column (e.g. a select-all checkbox) */
    headerActions?: Snippet<[]>
    /** leading selection cell (a checkbox) */
    select?: ModelsTableActions
    /** status cell (last check); sorted by statusValue */
    status?: ModelsTableActions
    statusValue?: (model: ModelsTableModel) => number | string
    empty?: Snippet<[]>
  } = $props()

  // A lazy table measures its first row: every row holds the same lines (longer texts truncate,
  // the chip grids hold two rows at most).
  const windowing = $derived(
    !lazy ? {} : maxHeight !== undefined
      ? { lazy: true as const, maxHeight }
      : { lazy: true as const, grow: true as const },
  )

  let sortKey = $state<string | null>(null)
  let sortDir = $state<TableSortDir | null>(null)

  // Responsive collapse order as the table narrows (FUI Table switches to cards below 640px):
  // full -> hide price -> hide status -> merge modalities + capabilities -> merge with context -> cards.
  // null until the first layout.
  type LayoutMode = 'full' | 'no-price' | 'no-status' | 'merged-features' | 'merged-all'
  const SCROLLBAR_ALLOWANCE = 16
  const SELECT_TRACK_WIDTH = 36 // var(--fui-checkbox-box) + outer/inner cell padding
  const COL_MIN = {
    model: 200,
    modelCompact: 160,
    context: 100,
    price: 110,
    modalities: 120,
    capabilities: 120,
    status: 130,
    actionsReal: 160,
    actionsVirtual: 196,
    features: 210,
    ctxfeatures: 160,
  } as const

  const hasVirtualRows = $derived(models.some((model) => model.kind === 'virtual'))
  const actionsMinWidth = $derived(hasVirtualRows ? COL_MIN.actionsVirtual : COL_MIN.actionsReal)
  const actionsContentWidth = $derived(
    hasVirtualRows
      ? '4 * var(--fui-ctl-sm) + var(--fui-switch-sm-w) + 4 * var(--fui-spacing-default)'
      : '3 * var(--fui-ctl-sm) + var(--fui-switch-sm-w) + 3 * var(--fui-spacing-default)',
  )

  let tableWidth = $state<number | null>(null)

  function minWidthFor(layoutMode: LayoutMode): number {
    const hasStatus = Boolean(status) && (layoutMode === 'full' || layoutMode === 'no-price')
    const middle =
      layoutMode === 'full'
        ? COL_MIN.context + (showPrices ? COL_MIN.price : 0) + COL_MIN.modalities + COL_MIN.capabilities
        : layoutMode === 'no-price' || layoutMode === 'no-status'
          ? COL_MIN.context + COL_MIN.modalities + COL_MIN.capabilities
          : layoutMode === 'merged-features'
            ? COL_MIN.context + COL_MIN.features
            : COL_MIN.ctxfeatures
    const modelMin = layoutMode === 'merged-all' ? COL_MIN.modelCompact : COL_MIN.model
    return (select ? SELECT_TRACK_WIDTH : 0)
      + modelMin
      + middle
      + (hasStatus ? COL_MIN.status : 0)
      + (!readonly ? actionsMinWidth : 0)
      + SCROLLBAR_ALLOWANCE
  }

  const mode = $derived.by((): LayoutMode => {
    const w = tableWidth
    if (w == null || w >= minWidthFor('full')) return 'full'
    if (showPrices && w >= minWidthFor('no-price')) return 'no-price'
    if (status && w >= minWidthFor('no-status')) return 'no-status'
    if (w >= minWidthFor('merged-features')) return 'merged-features'
    return 'merged-all'
  })

  const showStatusColumn = $derived(Boolean(status) && (mode === 'full' || mode === 'no-price'))

  function modeColumns(layoutMode: LayoutMode, readonly: boolean, sortable: boolean): TableColumn[] {
    const contextCol: TableColumn = { key: 'context', title: t('models.context.title'), width: '0.9fr', minWidth: `${COL_MIN.context}px`, sortable }
    const priceCol: TableColumn = { key: 'price', title: t('models.price.title'), width: '1.1fr', minWidth: `${COL_MIN.price}px`, sortable }
    const modalitiesCol: TableColumn = { key: 'modalities', title: t('models.modalities.title'), width: '1.2fr', minWidth: `${COL_MIN.modalities}px`, sortable, align: 'center' }
    const capabilitiesCol: TableColumn = { key: 'capabilities', title: t('models.capabilities.title'), width: readonly ? '1.1fr' : '1.2fr', minWidth: `${COL_MIN.capabilities}px`, sortable, align: 'left' }

    if (layoutMode === 'full') return [contextCol, ...(showPrices ? [priceCol] : []), modalitiesCol, capabilitiesCol]
    if (layoutMode === 'no-price' || layoutMode === 'no-status') return [contextCol, modalitiesCol, capabilitiesCol]
    if (layoutMode === 'merged-features') {
      return [
        contextCol,
        { key: 'features', title: t('models.modalities_capabilities'), width: '2fr', minWidth: `${COL_MIN.features}px`, sortable, align: 'left' },
      ]
    }
    return [{ key: 'ctxfeatures', title: t('common.labels.details'), width: '2.1fr', minWidth: `${COL_MIN.ctxfeatures}px`, sortable, align: 'left' }]
  }

  const columns = $derived<TableColumn[]>([
    ...(select ? [{ key: 'select', title: '', contentWidth: 'var(--fui-checkbox-box)' }] : []),
    {
      key: 'model',
      title: t('models.list.title'),
      width: readonly ? '3.6fr' : '3.2fr',
      minWidth: `${mode === 'merged-all' ? COL_MIN.modelCompact : COL_MIN.model}px`,
      sortable,
    },
    ...modeColumns(mode, readonly, sortable),
    ...(showStatusColumn ? [{ key: 'status', title: t('models.status.title'), width: '1.2fr', minWidth: `${COL_MIN.status}px`, sortable }] : []),
    ...(!readonly ? [{ key: 'actions', title: '', contentWidth: actionsContentWidth, align: 'right' as const }] : []),
  ])

  const sortedModels = $derived.by(() => {
    const key = sortKey
    const dir = sortDir
    if (!isSortActive(sortable, key, dir) || !key || !dir) return models

    const next = [...models]
    next.sort((a, b) => {
      const av = sortValue(a, key)
      const bv = sortValue(b, key)
      const result = compare(av, bv)
      return dir === 'asc' ? result : -result
    })
    return next
  })

  function sortValue(model: ModelsTableModel, key: string): number | string {
    switch (key) {
      case 'model':
        return model.kind === 'virtual' ? model.id : (model.name || model.id)
      case 'context':
      case 'ctxfeatures':
        return model.contextWindow ?? 0
      case 'price':
        // unpriced models stay apart from free ones
        return model.pricing?.input ?? model.pricing?.output ?? -1
      case 'modalities':
      case 'features':
        return `${model.inputModalities?.join(',') ?? ''}|${model.outputModalities?.join(',') ?? ''}`
      case 'capabilities':
        return (model.capabilities ?? []).join(',')
      case 'status':
        return statusValue ? statusValue(model) : ''
      default:
        return ''
    }
  }

  function compare(a: number | string, b: number | string): number {
    if (typeof a === 'number' && typeof b === 'number') return a - b
    return String(a).localeCompare(String(b), undefined, { sensitivity: 'base', numeric: true })
  }

  function handleSort(key: string): void {
    if (!sortable) return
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

  function fullId(model: ModelsTableModel): string {
    return resolveModelId(model)
  }

  function showProviderNameLink(model: ModelsTableModel): boolean {
    return showProviderLink && !!model.providerId && !!model.providerName
  }
</script>

{#snippet ctxBlock({ model }: { model: ModelsTableModel })}
  <!-- one line, "context / output"; the column title names the pair, the tooltip spells it out -->
  {#if model.contextWindow || model.maxTokens}
    <Text
      size="sm"
      foregroundStyle="secondary"
      lineLimit={1}
      title={`${t('models.context.window_up_to')} ${(model.contextWindow ?? 0).toLocaleString()} ${t('models.context.input_tokens')} · ${t('models.output.max_up_to')} ${(model.maxTokens ?? 0).toLocaleString()} ${t('models.output.tokens_per_response')}`}
    >
      {model.contextWindow ? `${(model.contextWindow / 1000).toFixed(0)}k` : '—'} / {model.maxTokens ? `${(model.maxTokens / 1000).toFixed(0)}k` : '—'}
    </Text>
  {:else}
    <Text size="sm" foregroundStyle="tertiary">—</Text>
  {/if}
{/snippet}

{#snippet priceBlock({ model }: { model: ModelsTableModel })}
  {#if model.pricing && model.priceSource}
    <Text size="sm" foregroundStyle="secondary" lineLimit={1} title={priceHint(model.pricing, model.priceSource)}>{priceText(model.pricing) || '—'}</Text>
  {:else}
    <Text size="sm" foregroundStyle="tertiary">—</Text>
  {/if}
{/snippet}

{#snippet modsBlock({ model }: { model: ModelsTableModel }, size: 'sm' | 'lg' = 'sm', direction: 'vertical' | 'horizontal' = 'vertical')}
  <ModalitiesFlow
    modalities={{ input: model.inputModalities, output: model.outputModalities }}
    chipsDirection={direction}
    size={size}
  />
  {#if !hasModalities(model)}
    <Text size="sm" foregroundStyle="tertiary">—</Text>
  {/if}
{/snippet}

{#snippet capsBlock({ model }: { model: ModelsTableModel }, size: 'sm' | 'lg' = 'sm')}
  <div class="cap-grid">
    {#each model.capabilities ?? [] as cap}
      {@const capability = CAPABILITY_META[cap]}
      <Chip
        icon={capability?.icon ?? 'help_outline'}
        text=""
        tint={capability?.chipTint ?? 'neutral'}
        title={capability ? t(capability.hint) : cap}
        size={size}
      />
    {/each}
    {#if model.custom}
      <Chip icon="tune" text="" tint="teal" title={t('models.custom.lowercase')} size={size} />
    {/if}
    {#if !hasCapabilities(model)}
      <Text size="sm" foregroundStyle="tertiary">—</Text>
    {/if}
  </div>
{/snippet}

<Table
    bind:measuredWidth={tableWidth}
    {...windowing}
    {columns}
    rows={sortedModels}
    rowKey={(model) => (model as ModelsTableModel).fullId ?? `${(model as ModelsTableModel).kind}:${(model as ModelsTableModel).id}`}
    {loading}
    {skeletonRows}
    {draggable}
    onreorder={onreorder}
    {sortKey}
    {sortDir}
    onsort={handleSort}
    rowDisabled={(model) => {
      const item = model as ModelsTableModel
      return Boolean(item.disabled || item.hidden)
    }}
    empty={empty}
  >
    {#snippet headerCell({ column })}
      {#if column.key === 'actions' && headerActions}{@render headerActions()}{/if}
    {/snippet}
    {#snippet cell({ column, row })}
      {@const model = row as ModelsTableModel}
      {#if column.key === 'model'}
        {@const lineLimit = lazy ? 1 : undefined}
        {#if model.kind === 'virtual'}
          {#snippet virtualCopy()}
            <CopyButton bleed iconSize="md" text={fullId(model)} title={t('models.actions.copy_id')} ariaLabel={t('models.actions.copy_id')} />
          {/snippet}
          <RowText title={`virtual/${model.id}`} mono {lineLimit} subtitle={model.description || '—'} accessories={virtualCopy} />
        {:else}
          <RowText title={model.name || model.id} {lineLimit}>
            <HStack spacing="tight" valign="center">
              <Text mono size="sm" {lineLimit}>{fullId(model)}</Text>
              <CopyButton bleed iconSize="sm" text={fullId(model)} title={t('models.actions.copy_id')} ariaLabel={t('models.actions.copy_id')} />
            </HStack>
            {#if showProviderNameLink(model)}
              <HStack spacing="none">
                <a class="provider-link" href={`#/providers/${model.providerId}`}>
                  <Text size="sm" {lineLimit}>{model.providerName}</Text>
                  <Icon name="chevron_right" size="sm" />
                </a>
              </HStack>
            {/if}
          </RowText>
        {/if}
      {:else if column.key === 'context'}
        {@render ctxBlock({ model })}
      {:else if column.key === 'price'}
        {@render priceBlock({ model })}
      {:else if column.key === 'modalities'}
        {@render modsBlock({ model })}
      {:else if column.key === 'capabilities'}
        {@render capsBlock({ model })}
      {:else if column.key === 'features'}
        <VStack spacing="tight" halign="start">
          {#if hasModalities(model)}
            <ModalitiesFlow
              modalities={{ input: model.inputModalities, output: model.outputModalities }}
              chipsDirection="horizontal"
              size="sm"
            />
          {/if}
          {#if hasCapabilities(model)}
            {@render capsBlock({ model }, 'sm')}
          {/if}
          {#if !hasModalities(model) && !hasCapabilities(model)}
            <Text size="sm" foregroundStyle="tertiary">—</Text>
          {/if}
        </VStack>
      {:else if column.key === 'ctxfeatures'}
        <VStack spacing="tight" halign="start">
          {@render ctxBlock({ model })}
          {#if hasModalities(model)}
            <ModalitiesFlow
              modalities={{ input: model.inputModalities, output: model.outputModalities }}
              chipsDirection="horizontal"
              size="sm"
            />
          {/if}
          {#if hasCapabilities(model)}
            {@render capsBlock({ model }, 'sm')}
          {/if}
        </VStack>
      {:else if column.key === 'actions'}
        <HStack halign="end">
          {#if actions}{@render actions({ model })}{/if}
        </HStack>
      {:else if column.key === 'select'}
        {#if select}{@render select({ model })}{/if}
      {:else if column.key === 'status'}
        {#if status}{@render status({ model })}{/if}
      {/if}
    {/snippet}
    {#snippet card({ row })}
      {@const model = row as ModelsTableModel}
      <HStack valign="center">
        {#if select}{@render select({ model })}{/if}
        <VStack spacing="tight" grow>
          <Text variant="value">{model.kind === 'virtual' ? `virtual/${model.id}` : model.name || model.id}</Text>
          {#if model.kind === 'virtual'}
            <Text variant="caption">{model.description || '—'}</Text>
          {:else}
            <Text variant="caption" mono>{fullId(model)}</Text>
          {/if}
          <HStack wrap>
            {#if model.contextWindow || model.maxTokens}<Text variant="caption">{model.contextWindow ? `${(model.contextWindow / 1000).toFixed(0)}k` : '—'} / {model.maxTokens ? `${(model.maxTokens / 1000).toFixed(0)}k` : '—'}</Text>{/if}
            {#if showPrices && priceText(model.pricing)}<Text variant="caption">{priceText(model.pricing)}</Text>{/if}
            {#if (model.capabilities ?? []).length > 0}<Text variant="caption">{(model.capabilities ?? []).join(', ')}</Text>{/if}
          </HStack>
          {#if status}{@render status({ model })}{/if}
        </VStack>
        {#if actions}<HStack>{@render actions({ model })}</HStack>{/if}
      </HStack>
    {/snippet}
  </Table>

<style>
  /* two rows at most; more chips add columns */
  .cap-grid {
    display: grid;
    grid-auto-flow: column;
    grid-template-rows: repeat(2, auto);
    gap: var(--fui-spacing-tight);
    justify-content: start;
    align-items: center;
  }
  /* in-app navigation row, not a text link: no underline, the cell's text colour */
  .provider-link {
    display: inline-flex;
    align-items: center;
    max-width: 100%;
    min-width: 0;
    color: inherit;
    text-decoration: none;
  }
</style>
