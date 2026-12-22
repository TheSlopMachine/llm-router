<script lang="ts">
  import { Field, FormRow, Picker } from '@fuckyouryan/fui'
  import type { MetricsFilters, MetricsPeriod, Provider } from '$lib/types'
  import { t } from '$lib/i18n.svelte'
  import PeriodPicker from './PeriodPicker.svelte'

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
    <PeriodPicker period={filters.period} offset={filters.offset} {bounds} onchange={(period, offset) => onchange({ period, offset })} />
  </Field>

  <Field label={t('models.list.title')}>
    <Picker
      picked={pickedModels}
      options={modelOptions}
      placeholder={t('models.list.all')}
      ariaLabel={t('models.list.title')}
      onpick={onpickmodels}
    />
  </Field>
</FormRow>
