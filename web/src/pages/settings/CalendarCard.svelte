<script lang="ts">
  // The calendar of the router: its periods apply to every viewer. A choice saves at once.
  import { onMount } from 'svelte'
  import { Banner, Card, Field, Picker } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { locale, t } from '$lib/i18n.svelte'

  const WEEKDAYS = ['monday', 'tuesday', 'wednesday', 'thursday', 'friday', 'saturday', 'sunday'] as const
  // 2024-01-01 was a Monday.
  const FIRST_MONDAY = Date.UTC(2024, 0, 1)
  const DAY = 86_400_000

  let timeZone = $state('')
  let weekStart = $state('')
  let loaded = $state(false)
  let saving = $state(false)
  let error = $state('')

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

  function apply(stored: { time_zone?: string; week_start?: string }): void {
    timeZone = stored.time_zone ?? ''
    weekStart = stored.week_start ?? 'monday'
  }

  onMount(async () => {
    try {
      apply(await api.config.get())
      loaded = true
    } catch (e) {
      error = getErrorMessage(e)
    }
  })

  async function save(change: { time_zone?: string; week_start?: string }): Promise<void> {
    if (saving) return
    saving = true
    error = ''
    try {
      const configuration = { ...(await api.config.get()), ...change }
      await api.config.update(configuration)
      apply(configuration)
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

  <Field label={t('settings.calendar.time_zone.label')} hint={t('settings.calendar.time_zone.hint')}>
    <Picker value={timeZone} options={zoneOptions} disabled={!loaded || saving} onchange={(time_zone) => void save({ time_zone })} />
  </Field>

  <Field label={t('settings.calendar.week_start.label')}>
    <Picker value={weekStart} options={weekdayOptions} disabled={!loaded || saving} onchange={(week_start) => void save({ week_start })} />
  </Field>
</Card>
