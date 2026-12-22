<script lang="ts">
  import { onMount, tick } from 'svelte'
  import {
    Banner, Button, Card, ContentUnavailable, HStack, Section, Table, Text, VStack, ZStack, modal, reveal,
    type TableColumn,
  } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import {
    FACET_KEYS, facetGroups, isoOrUndefined, matchesSearch,
    mergeEntries, observedValues, selectableKeys, withFilter, type RangeBounds,
  } from '$lib/events'
  import { locale, t } from '$lib/i18n.svelte'
  import { fromDateTimeLocal, periodZone, toDateTimeLocal } from '$lib/period'
  import { viewport } from '$lib/viewport.svelte'
  import type { EventEntry, EventKeyFilter, MetricsPeriod, PeriodName } from '$lib/types'
  import LogDetail from './LogDetail.svelte'
  import LogFacets from './LogFacets.svelte'
  import LogFilterBuilder from './LogFilterBuilder.svelte'
  import LogCell, { type LogColumn } from './LogCell.svelte'
  import LogToolbar from './LogToolbar.svelte'

  const PAGE_SIZE = 1000
  const LIVE_PAGE_SIZE = 500
  const BUFFER_CAP = 20000
  const POLL_INTERVAL = 2000
  // Scrolled this close to the top, the table follows new events.
  const FOLLOW_SLACK = 4
  const VALUE_OPTIONS_LIMIT = 200
  // Events around a picked one: this many ms on each side.
  const AROUND_SPAN = 30_000

  const DEFAULT_SEVERITY = 1
  const DEFAULT_PERIOD: PeriodName = 'day'
  let severity = $state(DEFAULT_SEVERITY)
  // null: the custom range
  let period = $state<PeriodName | null>(DEFAULT_PERIOD)
  let offset = $state(0)
  // The last loaded period. A custom range keeps it for the time zone.
  let bounds = $state.raw<MetricsPeriod | null>(null)
  let customStart = $state('')
  let customEnd = $state('')
  let filters = $state.raw<EventKeyFilter[]>([])
  let search = $state('')
  let live = $state(true)
  // At the top: new events are shown as they arrive. Scrolled away: they wait in `pending`.
  let follow = $state(true)
  let entries = $state.raw<EventEntry[]>([])
  let pending = $state.raw<EventEntry[]>([])
  let loading = $state(true)
  let loadingOlder = $state(false)
  let olderAvailable = $state(false)
  let error = $state('')
  let facetsOpen = $state(false)

  let latestRequest = 0
  // When the loaded period ends, on the browser's clock.
  let periodEnd = Infinity
  let polling = false
  // The table body; known from its first scroll event (until then it is at the top).
  let scroller: HTMLElement | null = null

  const timeZone = $derived(bounds === null ? undefined : periodZone(bounds))
  // The current period is open: new events belong to it. Bounds are inclusive.
  const range = $derived.by<RangeBounds>(() => {
    if (period === null) return { start: fromDateTimeLocal(customStart, timeZone), end: fromDateTimeLocal(customEnd, timeZone) }
    if (bounds === null) return { start: null, end: null }
    return { start: Date.parse(bounds.from), end: offset === 0 ? null : Date.parse(bounds.to) - 1 }
  })
  const liveAvailable = $derived(period === null ? range.end === null : offset === 0)
  const needle = $derived(search.trim())
  const visible = $derived(needle === '' ? entries : entries.filter((entry) => matchesSearch(entry, needle)))
  const keys = $derived(selectableKeys(entries))
  const facets = $derived(facetGroups(entries, FACET_KEYS, 8))

  // Phones: range, severity, the key filter builder and the facets move into a modal; the page
  // keeps live, search, the active filter chips and the table.
  const filterCount = $derived(
    (period !== DEFAULT_PERIOD || offset !== 0 ? 1 : 0) + (severity !== DEFAULT_SEVERITY ? 1 : 0) + filters.length,
  )

  function openFilters(): void {
    modal.open({ title: t('metrics.logs.filters.action'), size: 'md', contentSnippet: filtersBody })
  }

  // Rows carry a date too once the range can span midnight.
  const longRange = $derived(period === null || (period !== 'hour' && period !== 'day'))

  const timeFormatter = $derived(
    new Intl.DateTimeFormat(locale(), {
      timeZone,
      ...(longRange ? { month: 'short', day: 'numeric' } : {}),
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      fractionalSecondDigits: 3,
      hour12: false,
    }),
  )
  function formatTime(timestamp: string): string {
    return timeFormatter.format(new Date(timestamp))
  }

  const columns = $derived<TableColumn[]>([
    { key: 'level', contentWidth: 'var(--fui-ctl-tile-sm)' },
    {
      key: 'time',
      title: t('metrics.logs.column_time.label'),
      width: longRange ? 'var(--fui-table-col-2xl)' : 'var(--fui-table-col-md)',
    },
    { key: 'message', title: t('metrics.logs.column_message.label'), width: '1fr' },
    { key: 'attributes', title: t('metrics.logs.detail_keys.title'), width: '2fr', priority: 2 },
  ])

  async function scrollToTop(): Promise<void> {
    await tick()
    scroller?.scrollTo({ top: 0 })
  }

  function showPending(): void {
    if (pending.length > 0) entries = mergeEntries(entries, pending, BUFFER_CAP)
    pending = []
    void scrollToTop()
  }

  // Scroll events do not bubble: the wrapper catches the table body's in the capture phase.
  function onTableScroll(event: Event): void {
    if (!(event.target instanceof HTMLElement)) return
    scroller = event.target
    follow = scroller.scrollTop <= FOLLOW_SLACK
    if (follow && pending.length > 0) showPending()
  }

  async function reload(): Promise<void> {
    const request = ++latestRequest
    loading = true
    error = ''
    try {
      if (period !== null) {
        const loaded = await api.metrics.period(period, offset)
        if (request !== latestRequest) return
        bounds = loaded
        periodEnd = Date.now() + Date.parse(loaded.to) - Date.parse(loaded.now)
      }
      const result = await api.events.list({
        severity,
        start: isoOrUndefined(range.start),
        end: isoOrUndefined(range.end),
        limit: PAGE_SIZE,
        filters,
      })
      if (request !== latestRequest) return
      entries = mergeEntries([], result, BUFFER_CAP)
      pending = []
      olderAvailable = result.length >= PAGE_SIZE
      follow = true
      void scrollToTop()
    } catch (err) {
      if (request === latestRequest) error = getErrorMessage(err)
    } finally {
      if (request === latestRequest) loading = false
    }
  }

  // New events only: the next request starts at the newest loaded timestamp (inclusive).
  async function poll(): Promise<void> {
    if (!live || !liveAvailable || loading || polling || document.hidden) return
    // The next period began. A reader scrolled into the old one stays there.
    if (period !== null && follow && Date.now() >= periodEnd) {
      await reload()
      return
    }
    polling = true
    const request = latestRequest
    try {
      const newest = pending[0] ?? entries[0]
      const result = await api.events.list({
        severity,
        start: newest === undefined ? isoOrUndefined(range.start) : newest.timestamp,
        limit: LIVE_PAGE_SIZE,
        filters,
      })
      if (request !== latestRequest) return
      error = ''
      if (result.length >= LIVE_PAGE_SIZE) {
        // A burst larger than one page: the middle is unreachable, so start over from the newest.
        polling = false
        await reload()
        return
      }
      const fresh = result.filter((entry) => newest === undefined || entry.id > newest.id)
      if (fresh.length === 0) return
      if (follow) {
        entries = mergeEntries(entries, fresh, BUFFER_CAP)
        void scrollToTop()
      } else {
        // Rows inserted above the reader would push the rows in view down.
        pending = mergeEntries(pending, fresh, BUFFER_CAP)
      }
    } catch (err) {
      if (request === latestRequest) error = getErrorMessage(err)
    } finally {
      polling = false
    }
  }

  async function loadOlder(): Promise<void> {
    const oldest = entries.at(-1)
    if (oldest === undefined || loadingOlder) return
    loadingOlder = true
    const request = latestRequest
    try {
      // `end` is inclusive, so the oldest loaded entry comes back too and is dropped below.
      const result = await api.events.list({
        severity,
        start: isoOrUndefined(range.start),
        end: oldest.timestamp,
        limit: PAGE_SIZE,
        filters,
      })
      if (request !== latestRequest) return
      const older = result.filter((entry) => entry.id < oldest.id)
      olderAvailable = result.length >= PAGE_SIZE
      // Older events go below the loaded ones: the rows in view stay put.
      entries = mergeEntries(entries, older, BUFFER_CAP)
    } catch (err) {
      error = getErrorMessage(err)
    } finally {
      loadingOlder = false
    }
  }

  function setLive(next: boolean): void {
    live = next
    if (!next) return
    showPending()
    void poll()
  }

  function setSeverity(next: number): void {
    severity = next
    void reload()
  }

  function setPeriod(nextPeriod: PeriodName, nextOffset: number): void {
    period = nextPeriod
    offset = nextOffset
    void reload()
  }

  function setCustomRange(): void {
    period = null
    if (customStart === '') {
      customStart = toDateTimeLocal(Date.now() - 3_600_000, timeZone)
      customEnd = ''
    }
    void reload()
  }

  function applyFilters(next: EventKeyFilter[]): void {
    filters = next
    void reload()
  }

  function addFilter(key: string, value: string, exclude: boolean): void {
    applyFilters(withFilter(filters, { key, value, exclude }))
  }

  function showAround(entry: EventEntry): void {
    const moment = Date.parse(entry.timestamp)
    customStart = toDateTimeLocal(moment - AROUND_SPAN, timeZone)
    customEnd = toDateTimeLocal(moment + AROUND_SPAN, timeZone)
    period = null
    severity = 0
    filters = []
    void reload()
  }

  function openDetail(entry: EventEntry): void {
    modal.open({
      title: t('metrics.logs.detail.title'),
      content: LogDetail,
      size: 'md',
      severity: 'medium',
      props: {
        entry,
        timeZone,
        onfilter: (key: string, value: string) => addFilter(key, value, false),
        onexclude: (key: string, value: string) => addFilter(key, value, true),
        onaround: showAround,
      },
    })
  }

  onMount(() => {
    void reload()
    const timer = window.setInterval(() => void poll(), POLL_INTERVAL)
    return () => window.clearInterval(timer)
  })
</script>

{#snippet toolbar(part: 'full' | 'bar' | 'settings')}
  <LogToolbar
    {part}
    {filterCount}
    {live}
    {liveAvailable}
    {severity}
    {period}
    {offset}
    {bounds}
    bind:customStart
    bind:customEnd
    bind:search
    {loading}
    onlive={setLive}
    onseverity={setSeverity}
    onperiod={setPeriod}
    oncustomrange={setCustomRange}
    onrefresh={() => void reload()}
    onfilters={openFilters}
  />
{/snippet}

{#snippet filterBuilder(part: 'all' | 'chips')}
  <LogFilterBuilder {part} {filters} {keys} valuesFor={(key) => observedValues(entries, key, VALUE_OPTIONS_LIMIT)} onchange={applyFilters} />
{/snippet}

<!-- the phone filters modal: closes over this tab's state, so it stays live while open -->
{#snippet filtersBody()}
  {@render toolbar('settings')}
  {@render filterBuilder('all')}
  {#if facets.length > 0}
    <VStack>
      <Text variant="label">{t('metrics.logs.facets.title')}</Text>
      <LogFacets groups={facets} onfilter={(key, value) => addFilter(key, value, false)} />
    </VStack>
  {/if}
{/snippet}

<Section grow minHeight="var(--app-section-min-h)">
  {#if viewport.mobile}
    {@render toolbar('bar')}
    {#if filters.length > 0}{@render filterBuilder('chips')}{/if}
  {:else}
    {@render toolbar('full')}
    {@render filterBuilder('all')}
  {/if}

  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  {#if facets.length > 0 && !viewport.mobile}
    <Card collapsible title={t('metrics.logs.facets.title')} bind:open={facetsOpen}>
      <LogFacets groups={facets} onfilter={(key, value) => addFilter(key, value, false)} />
    </Card>
  {/if}

  {#if olderAvailable}
    <div transition:reveal>
      <HStack valign="center" halign="end">
        <Button
          buttonStyle="neutral"
          size="sm"
          icon={{ name: 'arrow_downward' }}
          text={t('metrics.logs.load_older.action')}
          loading={loadingOlder}
          onclick={() => void loadOlder()}
        />
      </HStack>
    </div>
  {/if}

  <!-- the remaining height of the page; the table body scrolls inside it -->
  <VStack grow onscrollcapture={onTableScroll}>
    <ZStack grow>
      <Table
        {columns}
        rows={visible}
        rowKey={(entry) => entry.id}
        lazy
        grow
        loading={loading && entries.length === 0}
        onrowclick={openDetail}
      >
        {#snippet cell({ column, row })}
          <LogCell column={column.key as LogColumn} entry={row} {formatTime} />
        {/snippet}
        {#snippet empty()}
          <ContentUnavailable title={t('metrics.logs.empty.title')} />
        {/snippet}
      </Table>
      <!-- floats over the table while the view is scrolled away from the newest entries -->
      <div class="jump-latest" class:shown={!follow} inert={follow}>
        <Button
          buttonStyle="prominent"
          size="sm"
          icon={{ name: 'keyboard_double_arrow_up' }}
          text={t('metrics.logs.jump_latest.action')}
          onclick={showPending}
        />
      </div>
    </ZStack>
  </VStack>
</Section>

<style>
  .jump-latest {
    display: flex;
    justify-content: center;
    align-items: flex-end;
    padding: var(--fui-content-margin);
    pointer-events: none;
    filter: var(--fui-filter-floating);
    opacity: 0;
    transform: translateY(var(--fui-spacing-default));
    transition:
      opacity var(--fui-dur-base) ease,
      transform var(--fui-dur-base) var(--fui-ease-standard);
  }
  .jump-latest.shown {
    opacity: 1;
    transform: none;
  }
  .jump-latest.shown > :global(*) {
    pointer-events: auto;
  }
  @media (prefers-reduced-motion: reduce) {
    .jump-latest { transition: none; }
  }
</style>

