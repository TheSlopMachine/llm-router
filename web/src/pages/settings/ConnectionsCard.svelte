<script lang="ts">
  // How the router connects without a proxy. A change saves at once.
  import { onMount } from 'svelte'
  import { Banner, Card, Field, Toggle } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'

  let ipv6 = $state(false)
  let loaded = $state(false)
  let saving = $state(false)
  let error = $state('')

  onMount(async () => {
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

  <Field label={t('settings.connections.ipv6.label')} hint={t('settings.connections.ipv6.hint')}>
    <Toggle checked={ipv6} ariaLabel={t('settings.connections.ipv6.label')} disabled={!loaded || saving} onchange={(checked) => void save(checked)} />
  </Field>
</Card>
