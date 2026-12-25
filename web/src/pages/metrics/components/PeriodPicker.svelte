<script module lang="ts">
  import type { PeriodName } from '$lib/types'

  export interface PeriodChoice {
    /** preset calendar period, or null for a custom range */
    period: PeriodName | null
    /** inclusive YYYY-MM-DD start date when period is null */
    from?: string
    /** inclusive YYYY-MM-DD end date when period is null */
    to?: string
    /** HH:MM start time when period is null */
    fromTime?: string
    /** HH:MM end time when period is null */
    toTime?: string
    /** API-ready start bound (YYYY-MM-DD for full days, RFC3339 otherwise) */
    fromISO?: string
    /** API-ready end bound (YYYY-MM-DD for full days, RFC3339 half-open otherwise) */
    toISO?: string
  }
</script>

<script lang="ts">
  import { Button, Divider, FloatingView, HStack, Spacer, Text, TextField, VStack } from '@fuckyouryan/fui'
  import { locale, t, type TranslationKey } from '$lib/i18n.svelte'
  import {
    DATE_DMY_REGEX,
    PERIODS,
    TIME_HHMM_REGEX,
    dateTimeToEpoch,
    formatDateDMY,
    parseDateDMY,
    parseTimeHHMM,
    periodDates,
    periodZone,
    presetRange,
    toISODate,
    toTimeHHMM,
    weekdayNumber,
    type PeriodPresetId,
  } from '$lib/period'
  import type { MetricsPeriod } from '$lib/types'
  import { viewport } from '$lib/viewport.svelte'

  const MAX_RANGE_MS = 5 * 366 * 24 * 3_600_000
  const CALENDAR_PRESETS = new Set<string>(['hour', 'day', 'week', 'month', 'year'])

  const PRESETS: ReadonlyArray<{ id: PeriodPresetId; label: TranslationKey }> = [
    { id: 'hour', label: 'metrics.period.hour.label' },
    { id: '3h', label: 'metrics.period.3h.label' },
    { id: '12h', label: 'metrics.period.12h.label' },
    { id: 'day', label: 'metrics.period.day.label' },
    { id: 'week', label: 'metrics.period.week.label' },
    { id: 'month', label: 'metrics.period.month.label' },
    { id: 'year', label: 'metrics.period.year.label' },
  ]

  let {
    period,
    offset = 0,
    from = '',
    to = '',
    fromTime = '',
    toTime = '',
    bounds,
    autoWidth = false,
    onchange,
  }: {
    period: PeriodName | null
    offset?: number
    from?: string
    to?: string
    fromTime?: string
    toTime?: string
    /** the loaded period, null before the first load */
    bounds: MetricsPeriod | null
    /** size trigger to its label instead of stretching to 100% width */
    autoWidth?: boolean
    onchange: (choice: PeriodChoice) => void
  } = $props()

  let open = $state(false)
  let anchorElement = $state<HTMLDivElement>()
  let draftPreset = $state<PeriodPresetId | null>(null)
  let draftFromDate = $state('')
  let draftFromTime = $state('00:00')
  let draftToDate = $state('')
  let draftToTime = $state('23:59')

  const timeZone = $derived(bounds === null ? undefined : periodZone(bounds))
  const weekStart = $derived(bounds === null ? 1 : weekdayNumber(bounds.week_start))

  function currentBoundsParts(): { fromDate: string; fromTime: string; toDate: string; toTime: string } {
    if (period !== null) {
      if (bounds !== null && bounds.period === period && bounds.offset === offset) {
        const startMs = Date.parse(bounds.from)
        const endMs = Math.max(startMs, Date.parse(bounds.to) - 1)
        return {
          fromDate: formatDateDMY(toISODate(startMs, timeZone)),
          fromTime: toTimeHHMM(startMs, timeZone),
          toDate: formatDateDMY(toISODate(endMs, timeZone)),
          toTime: toTimeHHMM(endMs, timeZone),
        }
      }
      return presetRange(period, bounds ? Date.parse(bounds.now) : Date.now(), timeZone, weekStart)
    }

    if (from && /^\d{4}-\d{2}-\d{2}$/.test(from)) {
      const endISO = to && /^\d{4}-\d{2}-\d{2}$/.test(to) ? to : from
      return {
        fromDate: formatDateDMY(from),
        fromTime: fromTime || '00:00',
        toDate: formatDateDMY(endISO),
        toTime: toTime || '23:59',
      }
    }

    if (from) {
      const startMs = Date.parse(from)
      const endRaw = to ? Date.parse(to) : startMs
      if (!Number.isNaN(startMs) && !Number.isNaN(endRaw)) {
        const endMs = Math.max(startMs, endRaw - 1)
        return {
          fromDate: formatDateDMY(toISODate(startMs, timeZone)),
          fromTime: toTimeHHMM(startMs, timeZone),
          toDate: formatDateDMY(toISODate(endMs, timeZone)),
          toTime: toTimeHHMM(endMs, timeZone),
        }
      }
    }

    if (bounds !== null) {
      const startMs = Date.parse(bounds.from)
      const endMs = Math.max(startMs, Date.parse(bounds.to) - 1)
      return {
        fromDate: formatDateDMY(toISODate(startMs, timeZone)),
        fromTime: toTimeHHMM(startMs, timeZone),
        toDate: formatDateDMY(toISODate(endMs, timeZone)),
        toTime: toTimeHHMM(endMs, timeZone),
      }
    }

    return presetRange('day', Date.now(), timeZone, weekStart)
  }

  function togglePopover(): void {
    if (open) {
      open = false
      return
    }
    const parts = currentBoundsParts()
    draftFromDate = parts.fromDate
    draftFromTime = parts.fromTime
    draftToDate = parts.toDate
    draftToTime = parts.toTime
    draftPreset = period !== null && offset === 0 ? period : null
    open = true
  }

  function applyPresetDraft(id: PeriodPresetId): void {
    const nowMs = bounds ? Date.parse(bounds.now) : Date.now()
    const range = presetRange(id, nowMs, timeZone, weekStart)
    draftFromDate = range.fromDate
    draftFromTime = range.fromTime
    draftToDate = range.toDate
    draftToTime = range.toTime
    draftPreset = id
  }

  function applyPresetNow(id: PeriodPresetId): void {
    applyPresetDraft(id)
    submit()
  }

  function markCustom(): void {
    draftPreset = null
  }

  const parsedFromDate = $derived(parseDateDMY(draftFromDate))
  const parsedToDate = $derived(parseDateDMY(draftToDate))
  const parsedFromTime = $derived(parseTimeHHMM(draftFromTime))
  const parsedToTime = $derived(parseTimeHHMM(draftToTime))

  const startEpoch = $derived(
    parsedFromDate && parsedFromTime ? dateTimeToEpoch(parsedFromDate, parsedFromTime, timeZone, false) : null,
  )
  const endEpoch = $derived(
    parsedToDate && parsedToTime ? dateTimeToEpoch(parsedToDate, parsedToTime, timeZone, true) : null,
  )

  const fieldsFilled = $derived(
    draftFromDate.trim() !== '' &&
      draftFromTime.trim() !== '' &&
      draftToDate.trim() !== '' &&
      draftToTime.trim() !== '',
  )

  const rangeError = $derived.by(() => {
    if (!fieldsFilled) return ''
    const dateRegex = new RegExp(DATE_DMY_REGEX)
    const syntaxOk =
      dateRegex.test(draftFromDate) &&
      dateRegex.test(draftToDate) &&
      parsedFromTime !== null &&
      parsedToTime !== null
    if (!syntaxOk) return ''
    if (parsedFromDate === null || parsedToDate === null) return t('metrics.period.invalid_date.error')
    if (startEpoch === null || endEpoch === null || startEpoch > endEpoch) return t('metrics.period.invalid_order.error')
    if (endEpoch - startEpoch > MAX_RANGE_MS) return t('metrics.period.too_long.error')
    return ''
  })

  const canApply = $derived(
    parsedFromDate !== null &&
      parsedToDate !== null &&
      parsedFromTime !== null &&
      parsedToTime !== null &&
      startEpoch !== null &&
      endEpoch !== null &&
      startEpoch <= endEpoch &&
      endEpoch - startEpoch <= MAX_RANGE_MS,
  )

  function submit(): void {
    if (
      !canApply ||
      parsedFromDate === null ||
      parsedToDate === null ||
      parsedFromTime === null ||
      parsedToTime === null ||
      startEpoch === null ||
      endEpoch === null
    ) {
      return
    }
    open = false
    if (draftPreset !== null && CALENDAR_PRESETS.has(draftPreset)) {
      onchange({ period: draftPreset as PeriodName })
      return
    }
    const fullDays = parsedFromTime === '00:00' && parsedToTime === '23:59'
    onchange({
      period: null,
      from: parsedFromDate,
      to: parsedToDate,
      fromTime: parsedFromTime,
      toTime: parsedToTime,
      fromISO: fullDays ? parsedFromDate : new Date(startEpoch).toISOString(),
      toISO: fullDays ? parsedToDate : new Date(endEpoch + 1).toISOString(),
    })
  }

  const triggerLabel = $derived.by(() => {
    if (period !== null && offset === 0) {
      const entry = PERIODS.find((candidate) => candidate.name === period)
      return entry ? t(entry.label) : period
    }
    if (period !== null && offset < 0) {
      return bounds !== null && bounds.period === period && bounds.offset === offset ? periodDates(bounds, locale()) : '...'
    }
    const parts = currentBoundsParts()
    if (!parts.fromDate) return t('metrics.period.label')
    const fullDays = parts.fromTime === '00:00' && parts.toTime === '23:59'
    if (parts.fromDate === parts.toDate) {
      return fullDays ? parts.fromDate : `${parts.fromDate} ${parts.fromTime} - ${parts.toTime}`
    }
    return fullDays
      ? `${parts.fromDate} - ${parts.toDate}`
      : `${parts.fromDate} ${parts.fromTime} - ${parts.toDate} ${parts.toTime}`
  })
</script>

{#snippet presetButtons()}
  {#each PRESETS as preset (preset.id)}
    <Button
      size="sm"
      buttonStyle="text"
      align={viewport.mobile ? 'center' : 'start'}
      selected={draftPreset === preset.id ? true : undefined}
      text={t(preset.label)}
      width={viewport.mobile ? undefined : 'full'}
      onclick={() => applyPresetDraft(preset.id)}
      ondblclick={() => applyPresetNow(preset.id)}
    />
  {/each}
{/snippet}

{#snippet rangeFields()}
  <VStack spacing="group" controlSize="sm">
    <VStack spacing="default">
      <Text variant="label">{t('metrics.period.start.label')}</Text>
      <HStack spacing="default">
        <TextField
          width="var(--app-period-date-w)"
          bind:value={draftFromDate}
          placeholder="DD.MM.YYYY"
          regex={DATE_DMY_REGEX}
          ariaLabel={t('metrics.period.start_date.label')}
          onchange={markCustom}
          oninput={markCustom}
          onsubmit={() => { if (canApply) submit() }}
        />
        <TextField
          width="var(--app-period-time-w)"
          bind:value={draftFromTime}
          placeholder="HH:MM"
          regex={TIME_HHMM_REGEX}
          ariaLabel={t('metrics.period.start_time.label')}
          onchange={markCustom}
          oninput={markCustom}
          onsubmit={() => { if (canApply) submit() }}
        />
      </HStack>
    </VStack>

    <VStack spacing="default">
      <Text variant="label">{t('metrics.period.end.label')}</Text>
      <HStack spacing="default">
        <TextField
          width="var(--app-period-date-w)"
          bind:value={draftToDate}
          placeholder="DD.MM.YYYY"
          regex={DATE_DMY_REGEX}
          ariaLabel={t('metrics.period.end_date.label')}
          onchange={markCustom}
          oninput={markCustom}
          onsubmit={() => { if (canApply) submit() }}
        />
        <TextField
          width="var(--app-period-time-w)"
          bind:value={draftToTime}
          placeholder="HH:MM"
          regex={TIME_HHMM_REGEX}
          ariaLabel={t('metrics.period.end_time.label')}
          onchange={markCustom}
          oninput={markCustom}
          onsubmit={() => { if (canApply) submit() }}
        />
      </HStack>
    </VStack>

    <Spacer />

    <HStack valign="center">
      {#if rangeError}
        <Text variant="caption" tint="danger">{rangeError}</Text>
      {/if}
      <Spacer />
      <Button
        buttonStyle="prominent"
        text={t('fui.apply')}
        disabled={!canApply}
        onclick={submit}
      />
    </HStack>
  </VStack>
{/snippet}

<Button
  bind:element={anchorElement}
  buttonStyle="neutral"
  width={autoWidth ? undefined : 'full'}
  align={autoWidth ? 'center' : 'start'}
  maxWidth="full"
  icon={{ name: 'calendar_today' }}
  ariaLabel={t('metrics.period.label')}
  onclick={togglePopover}
>
  <Text lineLimit={1} trim text={triggerLabel} />
</Button>

<FloatingView bind:open anchor={anchorElement} align="start" label={t('metrics.period.label')}>
  {#snippet children()}
    {#if viewport.mobile}
      <VStack spacing="default">
        <HStack spacing="tight" wrap>
          {@render presetButtons()}
        </HStack>
        <Divider />
        {@render rangeFields()}
      </VStack>
    {:else}
      <HStack spacing="default" valign="stretch">
        <VStack spacing="tight" minWidth="var(--app-period-presets-min-w)">
          {@render presetButtons()}
        </VStack>
        <Divider axis="v" />
        {@render rangeFields()}
      </HStack>
    {/if}
  {/snippet}
</FloatingView>
