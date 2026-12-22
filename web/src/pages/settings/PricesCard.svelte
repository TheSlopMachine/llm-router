<script lang="ts">
  // Where the prices and exchange rates behind the cost estimates come from.
  import { Banner, Card, List, ListRow, RelativeTime, Text } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { t, tx } from '$lib/i18n.svelte'
  import { formatCount } from '$lib/format'
  import { createListResource } from '$lib/list-resource.svelte'
  import type { DatasetStatus } from '$lib/types'

  const resource = createListResource<{ title: string; entries: string; status: DatasetStatus }[]>(
    async () => {
      const [catalog, rates] = await Promise.all([api.prices.catalog(), api.prices.exchangeRates()])
      return [
        { title: t('settings.prices.catalog.label'), entries: tx('settings.prices.models.hint', { count: formatCount(catalog.entries) }), status: catalog },
        { title: t('settings.prices.exchange_rates.label'), entries: tx('settings.prices.currencies.hint', { count: formatCount(rates.entries) }), status: rates },
      ]
    },
    [],
  )
</script>

<Card title={t('settings.prices.title')}>
  {#if resource.error}
    <Banner tint="danger" text={resource.error} />
  {:else if resource.loading}
    <List loading />
  {:else}
    <List>
      {#each resource.data as entry (entry.title)}
        <ListRow title={entry.title} subtitle={entry.status.source === 'none' ? undefined : entry.entries}>
          {#if entry.status.source === 'none'}
            <Text size="sm" tint="warning">{t('settings.prices.none.status')}</Text>
          {:else if entry.status.source === 'snapshot'}
            <Text size="xs" foregroundStyle="secondary">{t('settings.prices.snapshot.status')}</Text>
          {:else if entry.status.downloaded_at}
            <Text size="xs" foregroundStyle="secondary">{t('settings.prices.downloaded.status')} <RelativeTime date={entry.status.downloaded_at} /></Text>
          {/if}
          {#if entry.status.error}<Text size="xs" tint="danger">{entry.status.error}</Text>{/if}
        </ListRow>
      {/each}
    </List>
  {/if}
</Card>
