<script lang="ts">
  import { Field, FormRow, Picker } from '@fuckyouryan/fui'
  import type { MetricsFilters, MetricsPeriod, Provider } from '$lib/types'
  import { t } from '$lib/i18n.svelte'
  import PeriodPicker, { type PeriodChoice } from './PeriodPicker.svelte'

  let { filters, bounds, providers, models, pickedModels, onchange, onpickmodels }: {
    filters: MetricsFilters
    /** the loaded period, null before the first load */
    bounds: MetricsPeriod | null
    providers: Provider[]
    /** the models used in the period, busiest first */
    models: string[]
    pickedModels: string[]
    onchange: (change: Partial<MetricsFilters>) => void
    onpickmodels: (models: string[]) => void
  } = $props()

  const providerOptions = $derived([
    { value: '', label: t('metrics.filters.all_providers.label') },
    ...providers.map((provider) => ({ value: provider.id, label: provider.name })),
  ])
  // a picked model that has no use in the period stays listed, so it can be unpicked
  const modelOptions = $derived([...new Set([...models, ...pickedModels])].map((model) => ({ value: model, label: model })))

  function changePeriod(choice: PeriodChoice): void {
    if (choice.period !== null) {
      onchange({ period: choice.period, offset: 0, from: undefined, to: undefined })
    } else {
      onchange({ period: undefined, offset: undefined, from: choice.fromISO ?? choice.from, to: choice.toISO ?? choice.to })
    }
  }
</script>

<FormRow>
  <Field label={t('providers.detail.title')}>
    <Picker
      value={filters.provider_id}
      options={providerOptions}
      ariaLabel={t('providers.detail.title')}
      onchange={(provider_id) => onchange({ provider_id })}
    />
  </Field>

  <Field label={t('metrics.period.label')}>
    <PeriodPicker
      period={filters.from ? null : (filters.period ?? 'day')}
      offset={filters.offset ?? 0}
      from={filters.from ?? ''}
      to={filters.to ?? ''}
      {bounds}
      onchange={changePeriod}
    />
  </Field>

  <Field label={t('models.list.title')}>
    <Picker
      picked={pickedModels}
      options={modelOptions}
      placeholder={t('models.list.all')}
      ariaLabel={t('models.list.title')}
      searchable
      onpick={onpickmodels}
    />
  </Field>
</FormRow>
