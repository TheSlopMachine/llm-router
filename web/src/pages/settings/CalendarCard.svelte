<script lang="ts">
  // The calendar of the router: its periods apply to every viewer. A choice saves at once.
  import { onMount } from 'svelte'
  import { Banner, Card, Field, Form, Picker, Text } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { locale, t } from '$lib/i18n.svelte'
  import { periodZone, zoneTitle } from '$lib/period'
  import type { MetricsPeriod } from '$lib/types'

  const WEEKDAYS = ['monday', 'tuesday', 'wednesday', 'thursday', 'friday', 'saturday', 'sunday'] as const
  // 2024-01-01 was a Monday.
  const FIRST_MONDAY = Date.UTC(2024, 0, 1)
  const DAY = 86_400_000

  let { initialConfig, initialPeriod, initialError = '' }: {
    initialConfig?: { time_zone?: string; week_start?: string } | null
    initialPeriod?: MetricsPeriod | null
    initialError?: string
  } = $props()

  let timeZone = $derived(initialConfig?.time_zone ?? '')
  let weekStart = $derived(initialConfig ? (initialConfig.week_start ?? 'monday') : '')
  let loaded = $derived(initialConfig !== undefined && initialConfig !== null)
  let saving = $state(false)
  let error = $derived(initialError)
  let serverPeriod = $derived<MetricsPeriod | null>(initialPeriod ?? null)
  let clockOffsetMs = $derived(initialPeriod ? Date.parse(initialPeriod.now) - Date.now() : 0)
  let tickMs = $state(Date.now())

  const zones = Intl.supportedValuesOf('timeZone')
  const zoneOptions = $derived([
    { value: '', label: t('settings.calendar.host_zone.label') },
    // a stored zone may use a name this browser does not list
    ...[...new Set([...zones, 'UTC', ...(timeZone === '' ? [] : [timeZone])])].sort().map((zone) => ({ value: zone, label: zone })),
  ])
  const weekdayOptions = $derived.by(() => {
    const formatter = new Intl.DateTimeFormat(locale(), { weekday: 'long', timeZone: 'UTC' })
    return WEEKDAYS.map((name, index) => ({ value: name, label: formatter.format(FIRST_MONDAY + index * DAY) }))
  })

  const serverTimeText = $derived.by(() => {
    if (serverPeriod === null) return ''
    const formatted = new Intl.DateTimeFormat(locale(), {
      timeZone: periodZone(serverPeriod),
      year: 'numeric',
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    }).format(new Date(tickMs + clockOffsetMs))
    return `${formatted} · ${zoneTitle(serverPeriod)}`
  })

  function apply(stored: { time_zone?: string; week_start?: string }): void {
    timeZone = stored.time_zone ?? ''
    weekStart = stored.week_start ?? 'monday'
  }

  async function refreshClock(): Promise<void> {
    try {
      const period = await api.metrics.period({ period: 'day', offset: 0 })
      serverPeriod = period
      clockOffsetMs = Date.parse(period.now) - Date.now()
      tickMs = Date.now()
    } catch {
      // keep existing clock reading if the probe fails
    }
  }

  onMount(() => {
    if (initialConfig === undefined && !initialError) {
      void (async () => {
        try {
          apply(await api.config.get())
          loaded = true
        } catch (e) {
          error = getErrorMessage(e)
        }
        await refreshClock()
      })()
    } else if (initialPeriod === undefined) {
      void refreshClock()
    }
    const timer = window.setInterval(() => {
      tickMs = Date.now()
    }, 1000)
    return () => window.clearInterval(timer)
  })

  async function save(change: { time_zone?: string; week_start?: string }): Promise<void> {
    if (saving) return
    saving = true
    error = ''
    try {
      const configuration = { ...(await api.config.get()), ...change }
      await api.config.update(configuration)
      apply(configuration)
      await refreshClock()
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      saving = false
    }
  }
</script>

<Card title={t('settings.calendar.title')}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <Form>
    {#if serverTimeText}
      <Field label={t('settings.calendar.server_time.label')}>
        <Text mono foregroundStyle="secondary">{serverTimeText}</Text>
      </Field>
    {/if}

    <Field label={t('settings.calendar.time_zone.label')} hint={t('settings.calendar.time_zone.hint')}>
      <Picker value={timeZone} options={zoneOptions} disabled={!loaded || saving} onchange={(time_zone) => void save({ time_zone })} />
    </Field>

    <Field label={t('settings.calendar.week_start.label')}>
      <Picker value={weekStart} options={weekdayOptions} disabled={!loaded || saving} onchange={(week_start) => void save({ week_start })} />
    </Field>
  </Form>
</Card>
