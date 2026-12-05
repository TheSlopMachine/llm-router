<script lang="ts">
  // Warns when automatic sorting is on but the router has no model ranking to sort by.
  import { onMount } from 'svelte'
  import { Banner } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { tx } from '$lib/i18n.svelte'
  import type { RankingStatus } from '$lib/types'

  let { active }: { active: boolean } = $props()

  let status = $state<RankingStatus | null>(null)
  let loadError = $state('')

  onMount(async () => {
    try {
      status = await api.models.ranking()
    } catch (e) {
      loadError = getErrorMessage(e)
    }
  })
</script>

{#if active && loadError}
  <Banner tint="danger" text={loadError} />
{:else if active && status?.source === 'none'}
  <Banner tint="warning" text={tx('models.ranking.unavailable.error', { detail: status.error ?? '' })} />
{/if}
