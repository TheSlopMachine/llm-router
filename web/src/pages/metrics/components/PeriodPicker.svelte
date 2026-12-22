<script lang="ts">
  import { Button, HStack, Picker } from '@fuckyouryan/fui'
  import { locale, t } from '$lib/i18n.svelte'
  import { PERIODS, periodDates } from '$lib/period'
  import type { MetricsPeriod, PeriodName } from '$lib/types'

  const CUSTOM = 'custom'

  let { period, offset, bounds, onchange, oncustom }: {
    /** null: a custom range outside the periods */
    period: PeriodName | null
    /** 0 is the current period, -1 the one before */
    offset: number
    /** the loaded period, null before the first load */
    bounds: MetricsPeriod | null
    onchange: (period: PeriodName, offset: number) => void
    /** adds the choice of a custom range */
    oncustom?: () => void
  } = $props()

  // A past period is named by its dates; they are unknown until it loads.
  const shownDates = $derived(
    bounds !== null && bounds.period === period && bounds.offset === offset ? periodDates(bounds, locale()) : '...',
  )
  const options = $derived([
    ...PERIODS.map((entry) => ({ value: entry.name as string, label: entry.name === period && offset < 0 ? shownDates : t(entry.label) })),
    ...(oncustom === undefined ? [] : [{ value: CUSTOM, label: t('metrics.logs.range_custom.label') }]),
  ])

  function pick(next: string): void {
    if (next === CUSTOM) oncustom?.()
    else onchange(next as PeriodName, 0)
  }
</script>

<HStack valign="center" spacing="tight">
  {#if period !== null}
    <Button
      icon={{ name: 'chevron_left' }}
      title={t('metrics.period.previous.action')}
      ariaLabel={t('metrics.period.previous.action')}
      onclick={() => onchange(period, offset - 1)}
    />
  {/if}
  <Picker value={period ?? CUSTOM} {options} onchange={pick} ariaLabel={t('metrics.period.label')} fill="sm" />
  {#if period !== null}
    <Button
      icon={{ name: 'chevron_right' }}
      title={t('metrics.period.next.action')}
      ariaLabel={t('metrics.period.next.action')}
      disabled={offset === 0}
      onclick={() => onchange(period, offset + 1)}
    />
    {#if offset < 0}
      <Button text={t('metrics.period.now.action')} onclick={() => onchange(period, 0)} />
    {/if}
  {/if}
</HStack>
