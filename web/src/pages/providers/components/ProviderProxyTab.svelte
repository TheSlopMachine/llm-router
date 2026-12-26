<script lang="ts">
  import { Banner, Field, Form, FormRow, Picker, Section, Text, TextField, Toggle, VStack } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'
  import type { Provider, ProviderSurface, ProxyPool } from '$lib/types'
  import PluginView from '../../../components/domain/PluginView.svelte'

  let {
    provider = $bindable(),
    surface,
    poolOptions = [],
    poolsLoaded = false,
    allowAutoPool = true,
    active = false,
  }: {
    provider: Provider
    surface: ProviderSurface | null
    poolOptions: ProxyPool[]
    poolsLoaded: boolean
    allowAutoPool: boolean
    active: boolean
  } = $props()

  interface ProxyConfig {
    pool?: string
    countries?: string[]
    fallback?: string
    sticky_ttl_seconds?: number
  }

  function readProxy(p: Provider): ProxyConfig | null {
    return (p.config?.proxy ?? null) as ProxyConfig | null
  }

  // Writable deriveds stay in sync with provider config and still allow immediate local edits.
  let proxyEnabled = $derived(typeof readProxy(provider)?.pool === 'string' && readProxy(provider)?.pool !== '')
  let proxyPool = $derived(typeof readProxy(provider)?.pool === 'string' ? (readProxy(provider)?.pool ?? '') : '')
  let proxyCountries = $derived(Array.isArray(readProxy(provider)?.countries) ? (readProxy(provider)?.countries ?? []).join(', ') : '')
  let proxyFallback = $derived(typeof readProxy(provider)?.fallback === 'string' && readProxy(provider)?.fallback ? readProxy(provider)!.fallback! : 'fail')
  let proxyStickyTTL = $derived(typeof readProxy(provider)?.sticky_ttl_seconds === 'number' ? String(readProxy(provider)!.sticky_ttl_seconds) : '0')
  let savingProxy = $state(false)
  let error = $state('')

  const availablePoolOptions = $derived.by(() => [
    ...(allowAutoPool ? [{ value: 'auto', label: t('providers.detail.auto_pool') }] : []),
    ...poolOptions.map((p) => ({ value: p.id, label: p.name })),
  ])
  const autoPoolRejected = $derived(proxyEnabled && !allowAutoPool && proxyPool === 'auto')
  const noSelectablePools = $derived(!allowAutoPool && poolsLoaded && poolOptions.length === 0)

  function handleProxyToggle(enabled: boolean): void {
    if (enabled) {
      if (!allowAutoPool && (proxyPool === '' || proxyPool === 'auto')) {
        if (poolOptions.length === 0) return
        proxyPool = poolOptions[0].id
      } else if (allowAutoPool && proxyPool === '') {
        proxyPool = 'auto'
      }
    }
    proxyEnabled = enabled
    void saveProxyConfig()
  }

  async function saveProxyConfig(): Promise<void> {
    const selectedPool = proxyPool || (allowAutoPool ? 'auto' : poolOptions[0]?.id ?? '')
    if (proxyEnabled && !selectedPool) return
    savingProxy = true
    error = ''
    try {
      const next = { ...(provider.config ?? {}) } as Record<string, unknown>
      if (proxyEnabled) {
        const countries = proxyCountries
          .split(',')
          .map((c) => c.trim().toUpperCase())
          .filter((c) => c.length > 0)
        const ttl = Math.max(0, Math.floor(Number(proxyStickyTTL) || 0))
        const proxyConfig: Record<string, unknown> = {
          pool: selectedPool,
          fallback: proxyFallback || 'fail',
        }
        if (countries.length > 0) proxyConfig.countries = countries
        if (ttl > 0) proxyConfig.sticky_ttl_seconds = ttl
        next.proxy = proxyConfig
      } else {
        delete next.proxy
      }
      await api.providers.updateInstance(provider.id, { name: provider.name, config: next })
      const providers = await api.providers.list()
      provider = (providers as Provider[]).find((p) => p.id === provider.id) ?? provider
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      savingProxy = false
    }
  }
</script>

{#if error}
  <Banner tint="danger" text={error} />
{/if}

<Section>
  <VStack spacing="group">
    <Toggle
      checked={proxyEnabled}
      disabled={savingProxy || (!proxyEnabled && !allowAutoPool && (!poolsLoaded || poolOptions.length === 0))}
      label={t('providers.detail.route_pool')}
      onchange={handleProxyToggle}
    />
    {#if autoPoolRejected}
      <Banner tint="danger" text={t('providers.detail.auto_pool_rejected_active')} />
    {:else if !proxyEnabled && noSelectablePools}
      <Text variant="caption" foregroundStyle="secondary">{t('providers.detail.auto_pool_rejected_no_pools')}</Text>
    {/if}
    {#if proxyEnabled && availablePoolOptions.length > 0}
      <Form>
        <FormRow>
          <Field label={t('providers.detail.proxy_pool')} hint={!allowAutoPool ? t('providers.detail.auto_pool_not_allowed_hint') : ''}>
            <Picker
              bind:value={proxyPool}
              options={availablePoolOptions}
              ariaLabel={t('providers.detail.proxy_pool')}
              onchange={() => void saveProxyConfig()}
            />
          </Field>
          <Field label={t('providers.detail.proxy_fallback')}>
            <Picker
              bind:value={proxyFallback}
              options={[
                { value: 'fail', label: t('providers.detail.proxy_fallback_fail') },
                { value: 'direct', label: t('providers.detail.proxy_fallback_direct') },
              ]}
              ariaLabel={t('providers.detail.proxy_fallback')}
              onchange={() => void saveProxyConfig()}
            />
          </Field>
        </FormRow>
        <FormRow>
          <Field label={t('providers.detail.proxy_countries')}>
            <TextField
              bind:value={proxyCountries}
              placeholder={t('providers.detail.proxy_countries_placeholder')}
              ariaLabel={t('providers.detail.proxy_countries')}
              disabled={savingProxy}
              onchange={() => void saveProxyConfig()}
            />
          </Field>
          <Field label={t('providers.detail.proxy_sticky_ttl')}>
            <TextField
              bind:value={proxyStickyTTL}
              ariaLabel={t('providers.detail.proxy_sticky_ttl')}
              disabled={savingProxy}
              onchange={() => void saveProxyConfig()}
            />
          </Field>
        </FormRow>
      </Form>
    {/if}
  </VStack>
</Section>

{#if active && proxyEnabled && surface?.proxy_view}
  <Section>
    <PluginView request={{ slot: 'proxy', provider_id: provider.id, view: surface.proxy_view }} />
  </Section>
{/if}
