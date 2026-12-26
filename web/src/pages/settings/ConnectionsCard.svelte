<script lang="ts">
  // How the router connects without a proxy. A change saves at once.
  import { onMount } from 'svelte'
  import { Banner, Card, Toggle } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'

  let { initialIpv6, initialLoaded = false, initialError = '' }: {
    initialIpv6?: boolean
    initialLoaded?: boolean
    initialError?: string
  } = $props()

  let ipv6 = $derived(initialIpv6 ?? false)
  let loaded = $derived(initialLoaded)
  let saving = $state(false)
  let error = $derived(initialError)

  onMount(async () => {
    if (initialLoaded || initialError) return
    try {
      ipv6 = (await api.config.get()).direct_ipv6 === true
      loaded = true
    } catch (e) {
      error = getErrorMessage(e)
    }
  })

  async function save(direct_ipv6: boolean): Promise<void> {
    if (saving) return
    const previous = ipv6
    ipv6 = direct_ipv6
    saving = true
    error = ''
    try {
      await api.config.update({ ...(await api.config.get()), direct_ipv6 })
    } catch (e) {
      ipv6 = previous
      error = getErrorMessage(e)
    } finally {
      saving = false
    }
  }
</script>

<Card title={t('settings.connections.title')}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <Toggle
    checked={ipv6}
    label={t('settings.connections.ipv6.label')}
    disabled={!loaded || saving}
    onchange={(checked) => void save(checked)}
  />
</Card>
