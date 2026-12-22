<script lang="ts">
  import { Field, FormRow, Picker } from '@fuckyouryan/fui'
  import type { MetricsFilters, MetricsPeriod, Provider } from '$lib/types'
  import { t } from '$lib/i18n.svelte'
  import PeriodPicker from './PeriodPicker.svelte'

  let {
    filters,
    bounds,
    providers = [],
    models = [],
    onchange
  }: {
    filters: MetricsFilters
    /** the loaded period, null before the first load */
    bounds: MetricsPeriod | null
    providers: Provider[]
    models: string[]
    onchange: (change: Partial<MetricsFilters>) => void
  } = $props()

  let providerOptions = $derived([
    { value: '', label: t('providers.list.title') },
    ...providers.map((p: Provider) => ({ value: p.id, label: p.name }))
  ])

  let modelOptions = $derived([
    { value: '', label: t('models.list.all') },
    ...models.map((m: string) => ({ value: m, label: m }))
  ])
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
      value={filters.model}
      options={modelOptions}
      ariaLabel={t('models.list.title')}
      onchange={(model) => onchange({ model })}
    />
  </Field>
</FormRow>
