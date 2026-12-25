<script lang="ts">
  import { Button, HStack, Picker, SearchField, Spacer, VStack } from '@fuckyouryan/fui'
  import { SEVERITY_LEVELS } from '$lib/events'
  import { t } from '$lib/i18n.svelte'
  import type { MetricsPeriod, PeriodName } from '$lib/types'
  import LiveToggle from '../../../components/LiveToggle.svelte'
  import PeriodPicker, { type PeriodChoice } from './PeriodPicker.svelte'

  let {
    part = 'full',
    filterCount = 0,
    live,
    liveAvailable,
    severity,
    period,
    offset,
    from,
    to,
    fromTime,
    toTime,
    bounds,
    search = $bindable(''),
    loading,
    onlive,
    onseverity,
    onperiod,
    onrefresh,
    onfilters,
  }: {
    /** full: everything (wide screens); bar: live, search and the filters button (phones);
     *  settings: range, severity and refresh (the phone filters modal) */
    part?: 'full' | 'bar' | 'settings'
    /** shown on the filters button of the bar */
    filterCount?: number
    onfilters?: () => void
    live: boolean
    /** false while the range has a fixed end: nothing new can arrive */
    liveAvailable: boolean
    severity: number
    /** null: the custom range */
    period: PeriodName | null
    offset: number
    from: string
    to: string
    fromTime: string
    toTime: string
    bounds: MetricsPeriod | null
    search?: string
    loading: boolean
    onlive: (next: boolean) => void
    onseverity: (next: number) => void
    onperiod: (choice: PeriodChoice) => void
    onrefresh: () => void
  } = $props()

  const severityOptions = $derived(
    SEVERITY_LEVELS.map((entry) => ({ value: String(entry.level), label: t(entry.label) })),
  )
</script>

{#snippet liveButton(iconOnly: boolean)}
  <LiveToggle live={live && liveAvailable} disabled={!liveAvailable} {iconOnly} onchange={onlive} />
{/snippet}

{#if part === 'bar'}
  <HStack valign="center">
    {@render liveButton(true)}
    <SearchField bind:value={search} placeholder={t('metrics.logs.search.placeholder')} fill="sm" />
    <Button
      buttonStyle={filterCount > 0 ? 'prominent' : 'neutral'}
      icon={{ name: 'filter_list' }}
      text={filterCount > 0 ? `${filterCount}` : undefined}
      title={t('metrics.logs.filters.action')}
      ariaLabel={t('metrics.logs.filters.action')}
      onclick={() => onfilters?.()}
    />
  </HStack>
{:else}
<VStack>
  <HStack valign="center" wrap>
    <Picker
      pickerStyle="segmented"
      value={String(severity)}
      options={severityOptions}
      onchange={(next) => onseverity(Number(next))}
      ariaLabel={t('metrics.logs.severity.label')}
    />
    <PeriodPicker {period} {offset} {from} {to} {fromTime} {toTime} {bounds} autoWidth={part === 'full'} onchange={onperiod} />
    <Spacer />
    <Button
      buttonStyle="neutral"
      icon={{ name: 'refresh' }}
      title={t('common.actions.refresh')}
      ariaLabel={t('common.actions.refresh')}
      disabled={loading}
      onclick={onrefresh}
    />
    {#if part === 'full'}{@render liveButton(false)}{/if}
  </HStack>

  {#if part === 'full'}
    <SearchField bind:value={search} placeholder={t('metrics.logs.search.placeholder')} />
  {/if}
</VStack>
{/if}
