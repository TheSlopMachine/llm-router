<script lang="ts">
  import { onMount, tick } from 'svelte'
  import {
    Banner, Button, Checkbox, ContentUnavailable, HStack, Header, ProgressView, ScrollProxy, Table,
    Text, VStack, ZStack, modal, pop, toast, type HeaderAction, type TableColumn,
  } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { containerStatus, containerTarget } from '$lib/docker'
  import {
    DEFAULT_LOG_TAIL,
    MAX_LOG_BUFFER,
    compileLogSearch,
    formatDockerLogsText,
    logFileName,
    logLevelLabel,
    logLevelTint,
    matchesLevelFilter,
    mergeDockerLogLines,
    sinceIsoForPreset,
    toDockerLogLines,
    type DockerLogLevelFilter,
    type DockerLogLine,
    type DockerLogSincePreset,
  } from '$lib/docker-logs'
  import { getErrorMessage } from '$lib/errors'
  import { locale, t } from '$lib/i18n.svelte'
  import { periodZone } from '$lib/period'
  import { Persisted } from '$lib/persisted.svelte'
  import { RowSelection } from '$lib/row-selection.svelte'
  import { viewport } from '$lib/viewport.svelte'
  import type { DockerContainerStatus, DockerLogsQuery, Provider } from '$lib/types'
  import DockerLogDetail from './components/DockerLogDetail.svelte'
  import DockerLogSelectionBar from './components/DockerLogSelectionBar.svelte'
  import DockerLogToolbar from './components/DockerLogToolbar.svelte'

  let { providerId: routeProviderId, target: routeTarget }: { providerId: string; target: string } = $props()

  // This page mounts once per providerId and target (Dashboard Swap key), so freeze them
  // against teardown prop updates while navigating away.
  // svelte-ignore state_referenced_locally
  const providerId = routeProviderId
  // svelte-ignore state_referenced_locally
  const target = routeTarget

  const POLL_INTERVAL_MS = 2000
  const EDGE_SLACK = 8
  const AROUND_SPAN_MS = 30_000

  let provider = $state<Provider | null>(null)
  let pluginId = $state('')
  let container = $state.raw<DockerContainerStatus | null>(null)
  let timeZone = $state<string | undefined>(undefined)
  let initializing = $state(true)
  let notFound = $state(false)

  let level = $state<DockerLogLevelFilter>('all')
  let since = $state<DockerLogSincePreset>('all')
  let tail = $state(DEFAULT_LOG_TAIL)
  let exactWindow = $state.raw<{ since: string; until: string } | null>(null)
  let search = $state('')
  let caseSensitive = $state(false)
  let useRegex = $state(false)
  let live = $state(true)
  // At the bottom: new lines append directly. Scrolled away: they wait in `pending`.
  let follow = $state(true)

  const showTimestamps = new Persisted<boolean>('llmr_docker_logs_timestamps', true, {
    parse: (raw) => (raw === '1' ? true : raw === '0' ? false : undefined),
    serialize: (value) => (value ? '1' : '0'),
  })
  const wrapLines = new Persisted<boolean>('llmr_docker_logs_wrap', true, {
    parse: (raw) => (raw === '1' ? true : raw === '0' ? false : undefined),
    serialize: (value) => (value ? '1' : '0'),
  })

  let lines = $state.raw<DockerLogLine[]>([])
  let pending = $state.raw<DockerLogLine[]>([])
  let truncated = $state(false)
  let loading = $state(false)
  let acting = $state(false)
  let error = $state('')

  const selection = new RowSelection<number>()
  let nextLineId = 1
  let latestRequest = 0
  let polling = false
  let scrollFrame = 0

  const scrollProxy = new ScrollProxy({
    edge: EDGE_SLACK,
    onscroll: (proxy) => {
      const atBottom = proxy.atBottom
      follow = atBottom
      if (atBottom && pending.length > 0) showPending()
    },
  })

  const backHref = $derived(`#/providers/${encodeURIComponent(providerId)}/docker`)
  const containerRunning = $derived(container?.state === 'running')
  const liveAvailable = $derived(exactWindow === null && containerRunning)
  const statusInfo = $derived(container ? containerStatus(container) : null)

  const compiledSearch = $derived(compileLogSearch(search, { caseSensitive, regex: useRegex }))
  const visible = $derived.by(() => {
    if (level === 'all' && search === '') return lines
    return lines.filter((line) => matchesLevelFilter(line.level, level) && compiledSearch.matches(line.text))
  })
  const visibleIds = $derived(visible.map((line) => line.id))
  const pickedLines = $derived(lines.filter((line) => selection.has(line.id)))
  const hasClientFilter = $derived(level !== 'all' || search !== '')
  const hasAnyFilter = $derived(level !== 'all' || since !== 'all' || exactWindow !== null || search !== '')

  const filterCount = $derived(
    (level !== 'all' ? 1 : 0) +
      (since !== 'all' || exactWindow !== null ? 1 : 0) +
      (caseSensitive ? 1 : 0) +
      (useRegex ? 1 : 0),
  )

  const spansMultipleDays = $derived.by(() => {
    if (exactWindow !== null) return true
    if (since === '6h' || since === '24h' || since === 'all') {
      const first = lines[0]?.timestamp
      const last = lines.at(-1)?.timestamp
      if (!first || !last) return false
      return dayKey(first) !== dayKey(last)
    }
    return false
  })

  const dayFormatter = $derived(
    new Intl.DateTimeFormat(locale(), { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' }),
  )
  function dayKey(timestamp: string): string {
    return dayFormatter.format(new Date(timestamp))
  }

  const timeFormatter = $derived(
    new Intl.DateTimeFormat(locale(), {
      timeZone,
      ...(spansMultipleDays ? { month: 'short', day: 'numeric' } : {}),
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      fractionalSecondDigits: 3,
      hour12: false,
    }),
  )
  const windowFormatter = $derived(
    new Intl.DateTimeFormat(locale(), {
      timeZone,
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    }),
  )
  const windowLabel = $derived(
    exactWindow === null
      ? ''
      : `${windowFormatter.format(new Date(exactWindow.since))} - ${windowFormatter.format(new Date(exactWindow.until))}`,
  )

  function formatTime(timestamp: string): string {
    if (!timestamp) return ''
    return timeFormatter.format(new Date(timestamp))
  }

  const hasAnyLevel = $derived(lines.some((line) => line.level !== null))

  const columns = $derived.by<TableColumn[]>(() => {
    const items: TableColumn[] = [
      { key: 'select', title: '', contentWidth: 'var(--fui-checkbox-box)' },
    ]
    if (hasAnyLevel) {
      items.push({ key: 'level', contentWidth: 'var(--fui-ctl-tile-sm)' })
    }
    if (showTimestamps.value) {
      items.push({
        key: 'time',
        title: t('metrics.logs.column_time.label'),
        width: spansMultipleDays ? 'var(--fui-table-col-2xl)' : 'var(--fui-table-col-md)',
        minWidth: spansMultipleDays ? 'var(--fui-table-col-2xl)' : 'var(--fui-table-col-md)',
      })
    }
    items.push({ key: 'message', title: t('metrics.logs.column_message.label'), width: '1fr', minWidth: 'var(--fui-table-col-2xl)' })
    return items
  })

  const headerActions = $derived.by<HeaderAction[]>(() => {
    const actions: HeaderAction[] = [
      {
        id: 'download',
        text: t('common.actions.download'),
        icon: 'download',
        disabled: visible.length === 0,
        onclick: downloadLogs,
      },
    ]
    if (container && pluginId) {
      if (container.state === 'running') {
        actions.push(
          {
            id: 'restart',
            text: t('providers.docker.restart.action'),
            icon: 'restart_alt',
            disabled: acting,
            onclick: () => void runContainerAction(['stop', 'start']),
          },
          {
            id: 'stop',
            text: t('providers.docker.stop.action'),
            icon: 'stop',
            iconFilled: true,
            disabled: acting,
            onclick: () => void runContainerAction(['stop']),
          },
        )
      } else {
        actions.push({
          id: 'start',
          text: t('providers.docker.start.action'),
          icon: 'play_arrow',
          iconFilled: true,
          disabled: acting,
          onclick: () => void runContainerAction(['start']),
        })
      }
    }
    return actions
  })

  function buildQuery(overrideSince?: string): DockerLogsQuery {
    const query: DockerLogsQuery = { tail }
    if (exactWindow !== null) {
      query.since = exactWindow.since
      query.until = exactWindow.until
    } else if (overrideSince) {
      query.since = overrideSince
    } else {
      query.since = sinceIsoForPreset(since)
    }
    return query
  }

  function lastTimestampOf(source: ReadonlyArray<DockerLogLine>): string {
    for (let i = source.length - 1; i >= 0; i--) {
      if (source[i].timestamp) return source[i].timestamp
    }
    return ''
  }

  async function scrollToBottom(): Promise<void> {
    await tick()
    scrollProxy.scrollToEdge('bottom', false)
    if (scrollFrame) cancelAnimationFrame(scrollFrame)
    // Lazy rows measure after the initial scroll; nudge once so the viewport lands at the true end.
    scrollFrame = requestAnimationFrame(() => {
      scrollFrame = 0
      scrollProxy.scrollToEdge('bottom', false)
    })
  }

  function pruneSelection(): void {
    if (selection.size === 0) return
    selection.retain(new Set(lines.map((line) => line.id)))
  }

  function showPending(): void {
    if (pending.length > 0) {
      const combined = [...lines, ...pending]
      lines = combined.length > MAX_LOG_BUFFER ? combined.slice(combined.length - MAX_LOG_BUFFER) : combined
      pruneSelection()
    }
    pending = []
    follow = true
    void scrollToBottom()
  }

  async function loadDockerState(): Promise<void> {
    const dockerData = await api.docker.provider(providerId)
    pluginId = dockerData.plugin_id
    container = dockerData.view?.containers.find((item) => containerTarget(item) === target) ?? null
  }

  async function reload(): Promise<void> {
    if (!pluginId) return
    const request = ++latestRequest
    loading = true
    error = ''
    try {
      const result = await api.docker.logs(pluginId, target, buildQuery())
      if (request !== latestRequest) return
      const converted = toDockerLogLines(result.entries, nextLineId)
      nextLineId = converted.nextId
      lines = converted.lines
      pending = []
      truncated = result.truncated
      selection.clear()
      follow = true
      void scrollToBottom()
    } catch (err) {
      if (request === latestRequest) error = getErrorMessage(err)
    } finally {
      if (request === latestRequest) loading = false
    }
  }

  async function poll(): Promise<void> {
    if (!pluginId || !live || !liveAvailable || loading || polling || document.hidden) return
    polling = true
    const request = latestRequest
    const baseline = pending.length > 0 ? pending : lines
    const anchorTimestamp = lastTimestampOf(baseline)
    try {
      if (!anchorTimestamp) {
        polling = false
        await reload()
        return
      }
      const result = await api.docker.logs(pluginId, target, buildQuery(anchorTimestamp))
      if (request !== latestRequest) return
      error = ''
      if (result.truncated) {
        polling = false
        await reload()
        return
      }
      if (result.entries.length === 0) return
      const targetBuffer = follow ? lines : baseline
      const merged = mergeDockerLogLines(targetBuffer, result.entries, nextLineId, MAX_LOG_BUFFER)
      if (merged.added === 0) return
      nextLineId = merged.nextId
      if (follow) {
        lines = merged.lines
        pruneSelection()
        void scrollToBottom()
      } else {
        // When pending is empty we polled against `lines`, so keep only the newly added tail.
        pending = pending.length === 0 ? merged.lines.slice(merged.lines.length - merged.added) : merged.lines
      }
    } catch (err) {
      if (request === latestRequest) error = getErrorMessage(err)
    } finally {
      polling = false
    }
  }

  async function runContainerAction(actions: Array<'start' | 'stop'>): Promise<void> {
    if (!pluginId || acting) return
    acting = true
    error = ''
    try {
      for (const action of actions) {
        await api.docker.action(pluginId, action, target)
      }
      await loadDockerState()
      if (container?.state === 'running') {
        await reload()
      }
    } catch (err) {
      toast.error(getErrorMessage(err))
    } finally {
      acting = false
    }
  }

  function downloadLogs(): void {
    const text = formatDockerLogsText(visible, showTimestamps.value)
    const blob = new Blob([text], { type: 'text/plain;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = logFileName(target)
    document.body.appendChild(link)
    link.click()
    link.remove()
    URL.revokeObjectURL(url)
  }

  function setLive(next: boolean): void {
    live = next
    if (!next) return
    showPending()
    void poll()
  }

  function setSince(next: DockerLogSincePreset): void {
    exactWindow = null
    since = next
    void reload()
  }

  function setTail(next: number): void {
    tail = next
    void reload()
  }

  function clearWindow(): void {
    exactWindow = null
    void reload()
  }

  function clearFilters(): void {
    const needsReload = since !== 'all' || exactWindow !== null
    level = 'all'
    since = 'all'
    exactWindow = null
    search = ''
    caseSensitive = false
    useRegex = false
    if (needsReload) void reload()
  }

  function showAround(line: DockerLogLine): void {
    if (!line.timestamp) return
    const moment = Date.parse(line.timestamp)
    if (Number.isNaN(moment)) return
    exactWindow = {
      since: new Date(moment - AROUND_SPAN_MS).toISOString(),
      until: new Date(moment + AROUND_SPAN_MS).toISOString(),
    }
    level = 'all'
    search = ''
    void reload()
  }

  function openDetail(line: DockerLogLine): void {
    modal.open({
      title: t('providers.docker.logs.detail.title'),
      content: DockerLogDetail,
      size: 'md',
      severity: 'medium',
      props: { line, timeZone, onaround: showAround },
    })
  }

  function openFilters(): void {
    modal.open({ title: t('metrics.logs.filters.action'), size: 'md', contentSnippet: filtersBody })
  }

  onMount(() => {
    let active = true
    void (async () => {
      try {
        const [providers, dockerResult, periodResult] = await Promise.allSettled([
          api.providers.list(),
          api.docker.provider(providerId),
          api.metrics.period({ period: 'hour', offset: 0 }),
        ])
        if (!active) return
        if (providers.status === 'fulfilled') {
          provider = (providers.value as Provider[]).find((item) => item.id === providerId) ?? null
        }
        if (periodResult.status === 'fulfilled') {
          timeZone = periodZone(periodResult.value)
        }
        if (dockerResult.status === 'fulfilled') {
          pluginId = dockerResult.value.plugin_id
          container = dockerResult.value.view?.containers.find((item) => containerTarget(item) === target) ?? null
          if (!provider || !pluginId || !dockerResult.value.uses_docker) {
            notFound = true
          }
        } else {
          error = getErrorMessage(dockerResult.reason)
          if (!provider) notFound = true
        }
      } finally {
        if (active) initializing = false
      }
      if (active && !notFound && pluginId) {
        void reload()
      }
    })()

    const timer = window.setInterval(() => {
      if (!initializing && !notFound) void poll()
    }, POLL_INTERVAL_MS)
    return () => {
      active = false
      window.clearInterval(timer)
      if (scrollFrame) cancelAnimationFrame(scrollFrame)
    }
  })
</script>

{#snippet toolbar(part: 'full' | 'bar' | 'settings')}
  <DockerLogToolbar
    {part}
    {filterCount}
    {live}
    {liveAvailable}
    {level}
    {since}
    {tail}
    {windowLabel}
    showTimestamps={showTimestamps.value}
    wrapLines={wrapLines.value}
    {caseSensitive}
    {useRegex}
    regexError={compiledSearch.error}
    bind:search
    {loading}
    onlive={setLive}
    onlevel={(next) => { level = next }}
    onsince={setSince}
    ontail={setTail}
    onclearwindow={clearWindow}
    ontimestamps={(next) => { showTimestamps.value = next }}
    onwrap={(next) => { wrapLines.value = next }}
    oncasesensitive={(next) => { caseSensitive = next }}
    onregex={(next) => { useRegex = next }}
    onrefresh={() => void reload()}
    onfilters={openFilters}
  />
{/snippet}

{#snippet filtersBody()}
  {@render toolbar('settings')}
{/snippet}

{#snippet headerSubtitle()}
  {#if provider}
    <HStack spacing="tight" valign="center">
      <Text variant="subtitle">{provider.name}</Text>
      {#if statusInfo}
        <Text variant="subtitle" foregroundStyle="tertiary">·</Text>
        <Text size="sm" tint={statusInfo.tint} foregroundStyle={statusInfo.tint ? undefined : 'secondary'}>
          {statusInfo.label}
        </Text>
      {/if}
    </HStack>
  {/if}
{/snippet}

{#snippet levelMarker(line: DockerLogLine)}
  {#if line.level !== null}
    <ZStack
      width="var(--fui-ctl-tile-sm)"
      height="var(--fui-ctl-tile-sm)"
      radius="xs"
      background={logLevelTint(line.level)}
      role="img"
      aria-label={t(logLevelLabel(line.level))}
      title={t(logLevelLabel(line.level))}
    />
  {/if}
{/snippet}

{#if initializing}
  <ProgressView />
{:else if notFound}
  {#snippet backAction()}
    <Button buttonStyle="text" onclick={() => { window.location.hash = backHref }}>{t('providers.docker.title')}</Button>
  {/snippet}
  <ContentUnavailable title={t('providers.detail.not_found')} action={backAction} />
{:else}
  <Header
    title={target}
    subtitle={headerSubtitle}
    back={{ label: t('providers.docker.title'), href: backHref }}
    actions={headerActions}
  />

  <VStack spacing="group" grow minHeight="var(--app-section-min-h)">
    <VStack>
      {@render toolbar(viewport.mobile ? 'bar' : 'full')}

      {#if error}
        <Banner tint="danger" text={error} />
      {/if}
      {#if truncated}
        <Banner tint="warning" text={t('providers.docker.logs.truncated.hint')} />
      {/if}
    </VStack>

    <ZStack grow>
      <Table
        {columns}
        rows={visible}
        rowKey={(line) => line.id}
        proxy={scrollProxy}
        lazy
        grow
        loading={loading && lines.length === 0}
        onrowclick={openDetail}
      >
        {#snippet cell({ column, row })}
          {#if column.key === 'select'}
            <Checkbox
              checked={selection.has(row.id)}
              ariaLabel={t('providers.docker.logs.select_row.label')}
              onchange={(next) => selection.set(row.id, next)}
            />
          {:else if column.key === 'level'}
            {@render levelMarker(row)}
          {:else if column.key === 'time'}
            <Text size="xs" mono foregroundStyle="secondary" lineLimit={1}>{formatTime(row.timestamp)}</Text>
          {:else}
            <Text
              size="xs"
              mono
              whiteSpace={wrapLines.value ? 'pre-wrap' : 'pre'}
              lineLimit={wrapLines.value ? undefined : 1}
            >{row.text}</Text>
          {/if}
        {/snippet}
        {#snippet card({ row })}
          <VStack spacing="tight">
            <HStack spacing="tight" valign="center">
              <Checkbox
                checked={selection.has(row.id)}
                ariaLabel={t('providers.docker.logs.select_row.label')}
                onchange={(next) => selection.set(row.id, next)}
              />
              {@render levelMarker(row)}
              {#if showTimestamps.value && row.timestamp}
                <Text size="xs" mono foregroundStyle="secondary" lineLimit={1}>{formatTime(row.timestamp)}</Text>
              {/if}
            </HStack>
            <Text
              size="xs"
              mono
              whiteSpace={wrapLines.value ? 'pre-wrap' : 'pre'}
              lineLimit={wrapLines.value ? undefined : 1}
            >{row.text}</Text>
          </VStack>
        {/snippet}
        {#snippet empty()}
          {#if hasClientFilter && lines.length > 0}
            {#snippet clearAction()}
              <Button buttonStyle="neutral" text={t('metrics.logs.filters_clear.action')} onclick={clearFilters} />
            {/snippet}
            <ContentUnavailable title={t('common.empty.no_matches')} action={hasAnyFilter ? clearAction : undefined} />
          {:else}
            <ContentUnavailable title={t('providers.docker.logs.empty')} />
          {/if}
        {/snippet}
      </Table>

      {#if !follow || pending.length > 0}
        <VStack halign="center" valign="end" padding passthrough>
          <div class="float-shadow" transition:pop>
            <Button
              buttonStyle="prominent"
              size="sm"
              icon={{ name: 'keyboard_double_arrow_down' }}
              text={pending.length > 0 ? `${t('metrics.logs.jump_latest.action')} (${pending.length})` : t('metrics.logs.jump_latest.action')}
              onclick={showPending}
            />
          </div>
        </VStack>
      {/if}
    </ZStack>

    {#if pickedLines.length > 0}
      <DockerLogSelectionBar
        entries={pickedLines}
        includeTimestamp={showTimestamps.value}
        allSelected={selection.covers(visibleIds)}
        canSelectAll={visibleIds.length > 0}
        onclear={() => selection.clear()}
        ontoggleall={() => selection.toggleAll(visibleIds)}
      />
    {/if}
  </VStack>
{/if}

<style>
  .float-shadow {
    filter: var(--fui-filter-floating);
  }
</style>
