<script lang="ts" module>
  export type ProviderTab =
    | 'credentials'
    | 'models'
    | 'virtual'
    | 'docker'
    | 'proxy'
    | 'settings'
    | `page:${string}`
</script>

<script lang="ts">
  import { onMount, tick } from 'svelte'
  import {
    Banner, Button, ContentUnavailable, HStack, Header, Picker, ProgressView,
    Section, Swap, TabPanel, Text, VStack, modal, toast, type HeaderAction,
  } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { errorCode, getErrorMessage } from '$lib/errors'
  import { providerSubtitle } from '$lib/format'
  import { t, tx } from '$lib/i18n.svelte'
  import type {
    Credential, MeterScopeState, Provider, ProviderMeter, ProviderModel,
    ProviderSurface, ProxyPool,
  } from '$lib/types'
  import { navigationMode } from '$lib/navigation.svelte'
  import { settingsPageHref } from '$lib/plugin-pages'
  import { viewport } from '$lib/viewport.svelte'
  import PluginView from '../../components/domain/PluginView.svelte'
  import CustomProviderWizard from '../../components/wizards/CustomProviderWizard.svelte'
  import ExportWizard from '../settings/ExportWizard.svelte'
  import { ProviderDockerState } from './components/docker-state.svelte'
  import ProviderCredentialsTab from './components/ProviderCredentialsTab.svelte'
  import ProviderDockerTab from './components/ProviderDockerTab.svelte'
  import ProviderModelsTab from './components/ProviderModelsTab.svelte'
  import ProviderProxyTab from './components/ProviderProxyTab.svelte'
  import ProviderVirtualModelsTab, { type InitialVirtualModels } from './components/ProviderVirtualModelsTab.svelte'

  let { providerId, tab, ontabchange }: {
    providerId: string
    tab?: ProviderTab
    ontabchange?: (next: ProviderTab) => void
  } = $props()

  let provider = $state<Provider | null>(null)
  let loading = $state(true)
  let error = $state('')
  let deletingProvider = $state(false)
  let retryingMigration = $state(false)

  let credentials = $state<Credential[]>([])
  let credentialsLoading = $state(false)
  let credentialsLoaded = false
  let credentialsEnabled = $state(true)

  let surface = $state.raw<ProviderSurface | null>(null)
  let proxiesEnabled = $state(false)
  let allowAutoPool = $state(true)
  let poolOptions = $state<ProxyPool[]>([])
  let poolsLoaded = $state(false)

  let initialModels = $state.raw<ProviderModel[] | undefined>(undefined)
  let initialModelsError = $state('')
  let initialVirtual = $state.raw<InitialVirtualModels | null>(null)
  let initialVirtualError = $state('')

  let modelsTab = $state<ProviderModelsTab>()
  let virtualTab = $state<ProviderVirtualModelsTab>()
  let settingsGrow = $state(false)
  let pageGrow = $state<Record<string, boolean>>({})

  // This page mounts once per providerId (Dashboard Swap key).
  // svelte-ignore state_referenced_locally
  const docker = new ProviderDockerState(providerId, () => modelsTab?.retryDiscovery())

  // Limits and blocks change with every request, so they reload while the page is open.
  const LIMIT_REFRESH = 30_000
  let meters = $state.raw<ProviderMeter[]>([])
  let metersError = $state('')
  const isShared = (state: MeterScopeState): boolean => !state.credential_id
  const hasSharedMeters = $derived(meters.some((meter) => !meter.hidden && meter.scopes.some(isShared)))
  const overageMeters = $derived((surface?.meters ?? []).filter((meter) => meter.overage !== null))
  const hasSharedLimitsBlock = $derived(Boolean(metersError) || hasSharedMeters || overageMeters.length > 0)

  const canSignInAgain = $derived(surface?.credential_methods.some((method) => method.reauth) === true)
  const isScroll = $derived(navigationMode.value === 'scroll')

  const tabOptions = $derived.by(() => {
    const items: { value: ProviderTab; label: string }[] = []
    if (credentialsEnabled) items.push({ value: 'credentials', label: t('credentials.title_plural') })
    items.push({ value: 'models', label: t('models.list.title') })
    items.push({ value: 'virtual', label: t('virtual.models_plural') })
    if (docker.usesDocker) items.push({ value: 'docker', label: t('providers.docker.title') })
    if (proxiesEnabled) items.push({ value: 'proxy', label: t('proxy.title_singular') })
    for (const page of surface?.pages ?? []) {
      items.push({ value: `page:${page.id}`, label: page.title })
    }
    if (surface?.settings_view) items.push({ value: 'settings', label: t('settings.title') })
    return items
  })

  function sectionId(id: ProviderTab): string {
    return `provider-section-${id.replace(':', '-')}`
  }

  function headingId(id: ProviderTab): string {
    return `provider-heading-${id.replace(':', '-')}`
  }

  const defaultTab = $derived<ProviderTab>(tabOptions[0]?.value ?? 'models')
  const activeTab = $derived<ProviderTab>(
    tab && tabOptions.some((option) => option.value === tab) ? tab : defaultTab
  )

  function selectTab(next: ProviderTab): void {
    ontabchange?.(next)
  }

  function sortCredentials(list: Credential[]): Credential[] {
    return [...list].sort((a, b) => {
      const oa = a.order ?? 0
      const ob = b.order ?? 0
      if ((oa > 0) !== (ob > 0)) return oa > 0 ? -1 : 1
      if (oa > 0 && ob > 0 && oa !== ob) return oa - ob
      return 0
    })
  }

  async function loadCredentials(): Promise<void> {
    if (!provider) return
    try {
      const creds = await api.credentials.list()
      credentials = sortCredentials((creds as Credential[]).filter((c) => c.provider_id === provider!.id))
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function reloadCredentials(): Promise<void> {
    if (!credentialsLoaded) credentialsLoading = true
    await loadCredentials()
    credentialsLoaded = true
    credentialsLoading = false
  }

  async function loadMeters(): Promise<void> {
    try {
      meters = await api.meters.list(providerId)
      metersError = ''
    } catch (e) {
      metersError = getErrorMessage(e)
    }
  }

  async function loadCapabilities(): Promise<void> {
    if (!provider) return
    try {
      const loaded = await api.providers.surface(provider.id)
      surface = loaded
      credentialsEnabled = loaded.credentials_enabled
      proxiesEnabled = loaded.proxies_enabled
      allowAutoPool = loaded.allow_auto_pool
    } catch (failure) {
      error = getErrorMessage(failure)
    }
  }

  async function loadPools(): Promise<void> {
    try {
      poolOptions = await api.proxies.pools.list()
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      poolsLoaded = true
    }
  }

  async function refreshProvider(): Promise<void> {
    try {
      const providers = await api.providers.list()
      provider = (providers as Provider[]).find((p) => p.id === providerId) ?? null
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function loadPage(): Promise<void> {
    loading = true
    error = ''
    try {
      const providers = await api.providers.list()
      provider = (providers as Provider[]).find((p) => p.id === providerId) ?? null
      if (!provider) return
      const currentId = provider.id
      const [, , , , dockerResult, modelsResult, virtualResult] = await Promise.allSettled([
        loadCapabilities(),
        reloadCredentials(),
        loadMeters(),
        loadPools(),
        api.docker.provider(currentId),
        api.models.forProvider(currentId),
        (async (): Promise<InitialVirtualModels> => {
          const [isEnabled, loaded] = await Promise.all([
            api.providers.virtualModelsEnabled(currentId),
            api.providers.virtualModels(currentId),
          ])
          const groups = isEnabled && loaded.some((group) => !group.virtual)
            ? await api.providers.syncVirtualModels(currentId)
            : loaded
          return { enabled: isEnabled, groups }
        })(),
      ])
      if (dockerResult.status === 'fulfilled') docker.apply(dockerResult.value)
      if (modelsResult.status === 'fulfilled') {
        initialModels = modelsResult.value
        initialModelsError = ''
      } else {
        initialModels = []
        initialModelsError = `${t('models.discovery_failed')}: ${getErrorMessage(modelsResult.reason)}`
      }
      if (virtualResult.status === 'fulfilled') {
        initialVirtual = virtualResult.value
        initialVirtualError = ''
      } else {
        initialVirtual = null
        initialVirtualError = getErrorMessage(virtualResult.reason)
      }
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      loading = false
    }
    if (provider && isScroll && tab && tabOptions.some((option) => option.value === tab)) {
      await tick()
      document.getElementById(sectionId(tab))?.scrollIntoView()
    }
  }

  onMount(() => {
    void loadPage()
    const stopDocker = docker.startPolling()
    const timer = window.setInterval(() => {
      if (document.hidden) return
      void loadMeters()
      if (credentialsEnabled) void loadCredentials()
      modelsTab?.refreshStatuses()
    }, LIMIT_REFRESH)
    return () => {
      stopDocker()
      window.clearInterval(timer)
    }
  })

  async function saveOverage(allowed: boolean): Promise<void> {
    if (!provider) return
    error = ''
    try {
      await api.providers.updateInstance(provider.id, { name: provider.name, config: { ...provider.config, allow_overage: allowed } })
      await refreshProvider()
    } catch (e) {
      error = getErrorMessage(e)
    }
    await loadMeters()
  }

  async function toggleProviderEnabled(enabled: boolean): Promise<void> {
    if (!provider) return
    error = ''
    try {
      await api.providers.updateInstance(provider.id, { name: provider.name, disabled: !enabled })
      await refreshProvider()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  function back(): void {
    window.location.hash = '#/providers'
  }

  function openEditProvider(): void {
    if (!provider) return
    modal.open({
      title: t('providers.detail.edit'),
      content: CustomProviderWizard,
      severity: 'medium',
      size: 'md',
      props: {
        editingProvider: provider,
        onComplete: async () => {
          modal.close()
          await refreshProvider()
        },
      },
    })
  }

  function openExport(p: Provider): void {
    modal.open({ title: t('data.export.title'), size: 'md', content: ExportWizard, props: { providerIds: [p.id] } })
  }

  function detailActions(p: Provider): HeaderAction[] {
    const exportAction: HeaderAction = { id: 'export', text: t('data.export.action'), icon: 'download', onclick: () => void openExport(p) }
    const deleteAction: HeaderAction = { id: 'delete', text: t('common.actions.delete'), icon: 'delete', tint: 'danger', onclick: () => void confirmDeleteProvider() }
    if (p.type_key === 'network') return p.network_nodes === 0 ? [exportAction, deleteAction] : [exportAction]
    if (p.is_ui_readonly) return [exportAction]
    return [
      { id: 'edit', text: t('common.actions.edit'), icon: 'edit', onclick: openEditProvider },
      exportAction,
      deleteAction,
    ]
  }

  function detailEnable(p: Provider): HeaderAction {
    return {
      id: 'enable',
      text: p.disabled ? t('common.labels.disabled') : t('common.labels.enabled'),
      icon: 'power_settings_new',
      iconOnly: true,
      selected: !p.disabled,
      onclick: () => void toggleProviderEnabled(Boolean(p.disabled)),
    }
  }

  async function confirmDeleteProvider(): Promise<void> {
    if (!provider || deletingProvider) return
    const confirmed = await modal.confirm({
      title: t('providers.detail.delete'),
      message: `${t('misc.delete_confirm')} "${provider.name}"? ${t('providers.detail.credentials_removed')}`,
      confirmText: t('common.actions.delete'),
      confirmRole: 'destructive',
    })
    if (!confirmed) return
    deletingProvider = true
    try {
      await api.providers.delete(provider.id)
      back()
    } catch (e) {
      error = errorCode(e) === 'provider_offered_by_network' ? t('providers.network.delete_offered') : getErrorMessage(e)
    } finally {
      deletingProvider = false
    }
  }

  async function retryMigration(): Promise<void> {
    if (!provider) return
    retryingMigration = true
    try {
      await api.providers.retryMigration(provider.id)
      await reloadCredentials()
    } catch (e) {
      toast.error(getErrorMessage(e))
    } finally {
      await loadCapabilities()
      retryingMigration = false
    }
  }
</script>

<Swap key={loading}>
{#if loading}
  <ProgressView />
{:else if !provider}
  {#snippet backAction()}
    <Button buttonStyle="text" onclick={back}>{t('providers.detail.back_to_providers')}</Button>
  {/snippet}
  <ContentUnavailable title={t('providers.detail.not_found')} action={backAction} />
{:else}
  {@const p = provider}
  <Header title={p.name} subtitle={providerSubtitle(p)} back={{ label: t('providers.list.title'), href: '#/providers' }} actions={detailActions(p)} primary={detailEnable(p)} />

  {#if error}
    <Banner tint="danger" text={error} />
  {/if}
  {#if surface?.migration_failure}
    <VStack>
      <Banner tint="danger" text={surface.migration_failure} />
      <HStack>
        <Button icon={{ name: 'refresh' }} loading={retryingMigration} onclick={() => void retryMigration()}>{t('providers.detail.migration_retry')}</Button>
      </HStack>
    </VStack>
  {:else if surface?.migrating}
    <Banner tint="info" text={t('providers.detail.migrating_text')} />
  {/if}
  {#if surface && surface.pending_delete_hooks > 0}
    <Banner tint="warning" text={tx('providers.detail.pending_delete_hooks', { count: String(surface.pending_delete_hooks) })} />
  {/if}

{#snippet categoryContent(id: ProviderTab, p: Provider)}
  {#if id === 'credentials'}
    <ProviderCredentialsTab
      bind:provider={() => p, (next) => { provider = next }}
      bind:credentials
      {credentialsLoading}
      {canSignInAgain}
      {meters}
      {metersError}
      {hasSharedMeters}
      {overageMeters}
      stacked={isScroll}
      onReloadCredentials={reloadCredentials}
      onReloadMeters={loadMeters}
      onCredentialAdded={() => modelsTab?.retryDiscovery()}
      onSaveOverage={saveOverage}
    />
  {:else if id === 'models'}
    <ProviderModelsTab
      bind:this={modelsTab}
      bind:provider={() => p, (next) => { provider = next }}
      {credentials}
      {credentialsEnabled}
      waitingText={docker.waitText}
      {initialModels}
      {initialModelsError}
      showSharedLimits={!credentialsEnabled && hasSharedLimitsBlock}
      {meters}
      {metersError}
      {overageMeters}
      stacked={isScroll}
      onSaveOverage={saveOverage}
      onModelsChanged={() => void virtualTab?.reload()}
    />
  {:else if id === 'virtual'}
    <ProviderVirtualModelsTab
      bind:this={virtualTab}
      providerId={p.id}
      initial={initialVirtual}
      initialError={initialVirtualError}
    />
  {:else if id === 'docker'}
    <ProviderDockerTab {docker} />
  {:else if id === 'proxy'}
    <ProviderProxyTab
      bind:provider={() => p, (next) => { provider = next }}
      {surface}
      {poolOptions}
      {poolsLoaded}
      {allowAutoPool}
      active={isScroll || activeTab === 'proxy'}
    />
  {:else if id === 'settings'}
    {#if surface?.settings_view && (isScroll || activeTab === 'settings')}
      {@const grows = settingsGrow && !viewport.mobile && !isScroll}
      <Section grow={grows} minHeight={grows ? 'var(--app-section-min-h)' : undefined}>
        <PluginView
          request={{ slot: 'settings', provider_id: p.id, view: surface.settings_view }}
          stacked={isScroll}
          onGrowChange={(next) => { settingsGrow = next }}
          onNavigate={(page, params) => {
            if (!surface) return
            const declared = surface.settings_pages.find((item) => item.id === page)
            if (!declared || declared.params.some((name) => !params[name])) {
              toast.error(t('plugins.page.unknown'))
              return
            }
            window.location.hash = settingsPageHref(p.id, page, declared.params, params)
          }}
        />
      </Section>
    {/if}
  {:else if id.startsWith('page:')}
    {@const pageId = id.slice(5)}
    {@const page = surface?.pages.find((item) => item.id === pageId)}
    {#if page && (isScroll || activeTab === id)}
      {@const grows = pageGrow[page.id] === true && !viewport.mobile && !isScroll}
      <Section grow={grows} minHeight={grows ? 'var(--app-section-min-h)' : undefined}>
        <PluginView
          request={{ slot: 'page', provider_id: p.id, page: page.id, view: page.view }}
          stacked={isScroll}
          onGrowChange={(next) => { pageGrow[page.id] = next }}
        />
      </Section>
    {/if}
  {/if}
{/snippet}

{#if isScroll}
  {#each tabOptions as option (option.value)}
    <section class="category" id={sectionId(option.value)} aria-labelledby={headingId(option.value)}>
      <VStack spacing="group">
        <Text id={headingId(option.value)} size="xl" weight="medium" tag="h2" text={option.label} />
        {@render categoryContent(option.value, p)}
      </VStack>
    </section>
  {/each}
{:else}
  <Picker
    pickerStyle="segmented"
    value={activeTab}
    options={tabOptions}
    onchange={(next) => selectTab(next as ProviderTab)}
    ariaLabel={p.name}
  />

  {#each tabOptions as option (option.value)}
    <TabPanel active={activeTab === option.value}>
      {@render categoryContent(option.value, p)}
    </TabPanel>
  {/each}
{/if}
{/if}
</Swap>

<style>
  /* Keeps the double section gap between top-level categories in Scroll mode without a divider line. */
  .category + .category {
    margin-top: var(--fui-spacing-section);
  }
</style>
