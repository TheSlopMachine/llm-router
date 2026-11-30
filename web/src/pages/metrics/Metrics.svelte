<script lang="ts" module>
  export type MetricsTab = 'overview' | 'performance' | 'logs'
</script>

<script lang="ts">
  import { Header, Picker, Swap } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'
  import LogsTab from './components/LogsTab.svelte'
  import OverviewTab from './components/OverviewTab.svelte'
  import PerformanceTab from './components/PerformanceTab.svelte'

  let { tab = 'overview', ontabchange }: {
    tab?: MetricsTab
    ontabchange?: (next: MetricsTab) => void
  } = $props()
</script>

<Header title={t('metrics.title')} subtitle={t('metrics.subtitle')} />

<Picker
  pickerStyle="segmented"
  value={tab}
  onchange={(next) => ontabchange?.(next as MetricsTab)}
  options={[
    { value: 'overview', label: t('metrics.tab_overview.label') },
    { value: 'performance', label: t('metrics.tab_performance.label') },
    { value: 'logs', label: t('metrics.tab_logs.label') },
  ]}
  ariaLabel={t('metrics.title')}
/>

<!-- the tab takes the height left in the page: the log table scrolls inside it -->
<Swap key={tab}>
  {#if tab === 'logs'}
    <LogsTab />
  {:else if tab === 'performance'}
    <PerformanceTab />
  {:else}
    <OverviewTab />
  {/if}
</Swap>
