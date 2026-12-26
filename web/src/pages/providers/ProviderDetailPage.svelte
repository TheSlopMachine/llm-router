<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from '../../lib/api'
  import { modal, toast, ContentUnavailable, ProgressView, RelativeTime, Button, Chip, DeleteButton, Field, Form, FormRow, HStack, Section, Swap, TextField, Toggle, Table, Text, VStack, Banner, Header, confirmAt, type TableColumn, Picker, type HeaderAction, type IconName } from '@fuckyouryan/fui'
  import { errorCode, getErrorMessage } from '../../lib/errors'
  import type { Credential, MeterScopeState, Provider, ProviderMeter, ProviderModel, ProviderSurface, ProviderVMGroup, ProxyPool, TestResult } from '../../lib/types'
  import MeterBars from '../../components/domain/MeterBars.svelte'
  import EditCredentialLabel from './components/EditCredentialLabel.svelte'
  import CustomProviderWizard from '../../components/wizards/CustomProviderWizard.svelte'
  import ProviderCredentialWizard from './components/ProviderCredentialWizard.svelte'
  import ModelsSection from './components/ModelsSection.svelte'
  import DockerSection from './components/DockerSection.svelte'
  import type { DockerSectionState } from '$lib/docker'
  import PluginView from '../../components/domain/PluginView.svelte'
  import ExportWizard from '../settings/ExportWizard.svelte'
  import { t, tx, type TranslationKey } from '$lib/i18n.svelte'
  import { isAutoDisabled, isPluginDisabled } from '$lib/credential-state'
  import { formatDisableReason, providerSubtitle } from '$lib/format'

  let { providerId }: { providerId: string } = $props()

  let provider = $state<Provider | null>(null)
  let loading = $state(true)
  let error = $state('')

  let credentials = $state<Credential[]>([])
  let credentialsLoading = $state(false)
  let credentialsLoaded = false
  let credentialTestResults = $state<Record<string, TestResult | 'loading'>>({})
  const resultTimers = new Map<string, ReturnType<typeof setTimeout>>()
  // Writable derived: a toggle write overrides until the provider changes.
  let disableFailedCredentials = $derived(provider?.config?.disable_failed_credentials === true)
  let testingAllCreds = $state(false)
  let testAllCredsCancel = $state(false)
  let credentialsEnabled = $state(true)

  // Discovery retries on credential add (a key added to a credential-less provider heals the
  // catalog without clicks) and when the plugin's containers finish preparing.
  let modelsSection = $state<ModelsSection>()

  // One line on the plugin's containers while they prepare, '' otherwise.
  let dockerWait = $state('')
  let dockerWasBusy = false
  let initialDocker = $state.raw<Awaited<ReturnType<typeof api.docker.provider>> | null>(null)
  let initialModels = $state.raw<ProviderModel[] | undefined>(undefined)
  let initialModelsError = $state('')
  let initialVirtual = $state.raw<{ enabled: boolean; groups: ProviderVMGroup[] } | null>(null)

  function onDockerState(state: DockerSectionState): void {
    dockerWait = state.busy ? state.waitText : ''
    if (dockerWasBusy && !state.busy) modelsSection?.retryDiscovery()
    dockerWasBusy = state.busy
  }

  let proxyEnabled = $state(false)
  let proxyPool = $state('')
  let proxyCountries = $state('')
  let proxyFallback = $state('fail')
  let proxyStickyTTL = $state('0')
  let poolOptions = $state<ProxyPool[]>([])
  let poolsLoaded = $state(false)
  let surface = $state.raw<ProviderSurface | null>(null)
  let proxiesEnabled = $state(false)
  let allowAutoPool = $state(true)
  let savingProxy = $state(false)
  let retryingMigration = $state(false)
  // The open plugin page; '' is the page's own content.
  let pageTab = $state('')

  const pageOptions = $derived([
    { value: '', label: t('providers.detail.overview') },
    ...(surface?.pages ?? []).map((page) => ({ value: page.id, label: page.title })),
  ])
  const openPage = $derived(surface?.pages.find((page) => page.id === pageTab))
  const canSignInAgain = $derived(surface?.credential_methods.some((method) => method.reauth) === true)

  const availablePoolOptions = $derived.by(() => [
    ...(allowAutoPool ? [{ value: 'auto', label: t('providers.detail.auto_pool') }] : []),
    ...poolOptions.map((p) => ({ value: p.id, label: p.name })),
  ])
  const autoPoolRejected = $derived(proxyEnabled && !allowAutoPool && proxyPool === 'auto')
  const noSelectablePools = $derived(!allowAutoPool && poolsLoaded && poolOptions.length === 0)

  const providerIdValue = $derived(provider?.id ?? '')


  const credentialColumns: TableColumn[] = [
    { key: 'name', title: t('common.labels.name'), width: '1fr', priority: 1 },
    { key: 'actions', title: t('common.labels.actions'), contentWidth: 'var(--fui-table-col-2xl)', align: 'right', priority: 1 },
  ]

  const BILLING: Record<Credential['billing'], TranslationKey> = {
    metered: 'credentials.billing.metered.label',
    prepaid: 'credentials.billing.prepaid.label',
    free: 'credentials.billing.free.label',
    subscription: 'credentials.billing.subscription.label',
  }

  // Limits and blocks change with every request, so they reload while the page is open.
  const LIMIT_REFRESH = 30_000
  let meters = $state.raw<ProviderMeter[]>([])
  let metersError = $state('')
  /** a limit of the whole provider, of a model for all credentials, or of an address */
  const isShared = (state: MeterScopeState): boolean => !state.credential_id
  const hasSharedMeters = $derived(meters.some((meter) => !meter.hidden && meter.scopes.some(isShared)))
  const overageMeters = $derived((surface?.meters ?? []).filter((meter) => meter.overage !== null))
  // Writable derived, like disableFailedCredentials.
  let allowOverage = $derived(provider?.config?.allow_overage === true)

  async function loadMeters(): Promise<void> {
    try {
      meters = await api.meters.list(providerId)
      metersError = ''
    } catch (e) {
      metersError = getErrorMessage(e)
    }
  }

  onMount(() => {
    const timer = setInterval(() => {
      void loadMeters()
      void loadCredentials()
    }, LIMIT_REFRESH)
    return () => clearInterval(timer)
  })

  async function saveOverage(allowed: boolean): Promise<void> {
    if (!provider) return
    allowOverage = allowed
    error = ''
    try {
      await api.providers.updateInstance(provider.id, { name: provider.name, config: { ...provider.config, allow_overage: allowed } })
      const providers = await api.providers.list()
      provider = providers.find((p) => p.id === providerId) ?? provider
    } catch (e) {
      allowOverage = !allowed
      error = getErrorMessage(e)
    }
    await loadMeters()
  }

  // The dashboard mounts this page once per provider id (its Swap key), so everything loads once
  // here. A refetch after a toggle replaces the provider object and keeps unsaved form edits.
  // A credential test run and its result flashes end with the page: no one is left to see them.
  onMount(() => () => {
    testAllCredsCancel = true
    for (const timer of resultTimers.values()) clearTimeout(timer)
    resultTimers.clear()
  })

  onMount(() => {
    void loadPage()
  })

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
      initializeProxyConfig()
      const currentId = provider.id
      const [, , , , dockerResult, modelsResult, virtualResult] = await Promise.allSettled([
        loadCapabilities(),
        reloadCredentials(),
        loadMeters(),
        loadPools(),
        api.docker.provider(currentId),
        api.models.forProvider(currentId),
        (async () => {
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
      if (dockerResult.status === 'fulfilled') initialDocker = dockerResult.value
      if (modelsResult.status === 'fulfilled') {
        initialModels = modelsResult.value
        initialModelsError = ''
      } else {
        initialModels = []
        initialModelsError = `${t('models.discovery_failed')}: ${getErrorMessage(modelsResult.reason)}`
      }
      if (virtualResult.status === 'fulfilled') initialVirtual = virtualResult.value
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      loading = false
    }
  }

  async function toggleProviderEnabled(enabled: boolean): Promise<void> {
    if (!provider) return
    error = ''
    try {
      await api.providers.updateInstance(provider.id, { name: provider.name, disabled: !enabled })
      const providers = await api.providers.list()
      provider = (providers as Provider[]).find((p) => p.id === providerId) ?? provider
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

  // the backup export of this provider, its plugin and its proxy pool
  function openExport(p: Provider): void {
    modal.open({ title: t('data.export.title'), size: 'md', content: ExportWizard, props: { providerIds: [p.id] } })
  }

  function detailActions(p: Provider): HeaderAction[] {
    const exportAction: HeaderAction = { id: 'export', text: t('data.export.action'), icon: 'download', onclick: () => void openExport(p) }
    const deleteAction: HeaderAction = { id: 'delete', text: t('common.actions.delete'), icon: 'delete', tint: 'danger', onclick: () => void confirmDeleteProvider() }
    // A network-backed provider goes once no node offers it any more.
    if (p.type_key === 'network') return p.network_nodes === 0 ? [exportAction, deleteAction] : [exportAction]
    if (p.is_ui_readonly) return [exportAction]
    return [
      { id: 'edit', text: t('common.actions.edit'), icon: 'edit', onclick: openEditProvider },
      exportAction,
      deleteAction,
    ]
  }

  function detailEnable(p: Provider): HeaderAction {
    return { id: 'enable', text: p.disabled ? t('common.labels.disabled') : t('common.labels.enabled'), icon: 'power_settings_new', iconOnly: true, selected: !p.disabled, onclick: () => void toggleProviderEnabled(Boolean(p.disabled)) }
  }

  let deletingProvider = $state(false)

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

  function sortCredentials(list: Credential[]): Credential[] {
    return [...list].sort((a, b) => {
      const oa = a.order ?? 0
      const ob = b.order ?? 0
      if ((oa > 0) !== (ob > 0)) return oa > 0 ? -1 : 1
      if (oa > 0 && ob > 0 && oa !== ob) return oa - ob
      return 0
    })
  }

  async function reloadCredentials(): Promise<void> {
    if (!credentialsLoaded) credentialsLoading = true
    await loadCredentials()
    credentialsLoaded = true
    credentialsLoading = false
  }

  async function loadCredentials(): Promise<void> {
    if (!providerIdValue) return
    try {
      const creds = await api.credentials.list()
      credentials = sortCredentials((creds as Credential[]).filter((c) => c.provider_id === providerIdValue))
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  function openAddCredential(): void {
    if (!provider) return
    modal.open({
      title: tx('credentials.add_title', { name: provider.name }),
      content: ProviderCredentialWizard,
      severity: 'medium',
      size: 'md',
      props: {
        provider,
        onComplete: async () => {
          modal.close()
          await reloadCredentials()
          modelsSection?.retryDiscovery()
        },
      },
    })
  }

  function openEditCredential(cred: Credential): void {
    modal.open({
      title: t('credentials.edit'),
      content: EditCredentialLabel,
      severity: 'medium',
      size: 'sm',
      props: {
        cred,
        onComplete: async () => {
          modal.close()
          await reloadCredentials()
        },
      },
    })
  }

  function openSignInAgain(cred: Credential): void {
    if (!provider) return
    modal.open({
      title: t('credentials.sign_in_again'),
      content: ProviderCredentialWizard,
      severity: 'medium',
      size: 'md',
      props: {
        provider,
        credentialId: cred.id,
        onComplete: async () => {
          modal.close()
          await reloadCredentials()
        },
      },
    })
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

  async function deleteCredential(cred: Credential, anchor: HTMLElement): Promise<void> {
    error = ''
    try {
      const deleted = await confirmAt(anchor, {
        title: t('credentials.delete'),
        body: `${t('misc.delete_confirm')} "${cred.label || t('common.labels.unnamed')}"? ${t('common.undo.cannot_undo')}`,
        busyLabel: t('common.actions.deleting'),
        run: () => api.credentials.delete(cred.id),
      })
      if (deleted) credentials = credentials.filter((c) => c.id !== cred.id)
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function toggleCredential(cred: Credential, enabled: boolean): Promise<void> {
    try {
      await api.credentials.update(cred.id, { disabled: !enabled })
      await reloadCredentials()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  function flashTimer(key: string, clear: () => void): void {
    const old = resultTimers.get(key)
    if (old) clearTimeout(old)
    resultTimers.set(key, setTimeout(() => {
      resultTimers.delete(key)
      clear()
    }, 3000))
  }

  async function saveCredAutomation(): Promise<void> {
    if (!provider) return
    error = ''
    try {
      // Patch only the automation field on top of whatever config the
      // server currently has -- never reconstruct the proxy/geo portion here.
      await api.providers.updateInstance(provider.id, {
        name: provider.name,
        config: {
          ...(provider.config ?? {}),
          disable_failed_credentials: disableFailedCredentials,
        },
      })
      const providers = await api.providers.list()
      provider = (providers as Provider[]).find((p) => p.id === providerIdValue) ?? provider
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  function isFailingCredential(result: TestResult): boolean {
    // Health verdicts only: the credential test runs check_health, so no
    // traffic codes can surface. Unknown stays enabled.
    return result.code === 'unhealthy'
  }

  async function probeCredential(cred: Credential): Promise<TestResult> {
    credentialTestResults = { ...credentialTestResults, [cred.id]: 'loading' }
    let result: TestResult
    try {
      result = await api.credentials.test(cred.id)
    } catch (e) {
      result = { ok: false, latency_ms: 0, error: getErrorMessage(e) }
    }
    credentialTestResults = { ...credentialTestResults, [cred.id]: result }
    return result
  }

  async function testCredential(cred: Credential): Promise<void> {
    const result = await probeCredential(cred)
    // A test can close or open the key.
    void loadMeters()
    void reloadCredentials()
    if (result.ok) toast.success(`"${cred.label || t('common.labels.unnamed')}" ${t('credentials.status.healthy')} · ${result.latency_ms}ms`)
    else toast.error(`"${cred.label || t('common.labels.unnamed')}" ${t('credentials.status.failed')}: ${result.error}`)
    flashTimer(`cred:${cred.id}`, () => {
      const next = { ...credentialTestResults }
      delete next[cred.id]
      credentialTestResults = next
    })
  }

  async function testAllCredentials(): Promise<void> {
    if (testingAllCreds) {
      testAllCredsCancel = true
      return
    }
    testingAllCreds = true
    testAllCredsCancel = false
    for (const key of [...resultTimers.keys()]) {
      if (key.startsWith('cred:')) {
        clearTimeout(resultTimers.get(key))
        resultTimers.delete(key)
      }
    }
    try {
      const failed: Credential[] = []
      for (const cred of credentials) {
        if (testAllCredsCancel) break
        if (cred.disabled) continue
        const result = await probeCredential(cred)
        if (!result.ok && isFailingCredential(result)) failed.push(cred)
      }
      if (!testAllCredsCancel && disableFailedCredentials) {
        for (const cred of failed) {
          await api.credentials.update(cred.id, { disabled: true })
        }
        if (failed.length > 0) {
          toast.success(`${failed.length} ${t('credentials.status.failing_disabled')}`)
        }
      }
      void loadMeters()
      await reloadCredentials()
    } finally {
      testingAllCreds = false
      testAllCredsCancel = false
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

  function testIcon(result: TestResult | 'loading' | undefined, idleTitle: string): { icon: IconName; title: string } {
    if (!result) return { icon: 'network_check', title: idleTitle }
    if (result === 'loading') return { icon: 'progress_activity', title: t('credentials.testing') }
    if (result.ok) return { icon: 'check_circle', title: `OK · ${result.latency_ms}ms` }
    return { icon: 'error', title: result.error ?? t('common.state.failed') }
  }

  function initializeProxyConfig(): void {
    const raw = (provider?.config?.proxy ?? null) as { pool?: string; countries?: string[]; fallback?: string; sticky_ttl_seconds?: number } | null
    const pool = typeof raw?.pool === 'string' ? raw.pool : ''
    proxyEnabled = pool !== ''
    proxyPool = pool
    proxyCountries = Array.isArray(raw?.countries) ? raw.countries.join(', ') : ''
    proxyFallback = typeof raw?.fallback === 'string' && raw.fallback ? raw.fallback : 'fail'
    proxyStickyTTL = typeof raw?.sticky_ttl_seconds === 'number' ? String(raw.sticky_ttl_seconds) : '0'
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
    if (!provider) return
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
      provider = (providers as Provider[]).find((p) => p.id === providerId) ?? provider
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      savingProxy = false
    }
  }
</script>

{#snippet credentialAlertsAndMeters(cred: Credential)}
  {#if isAutoDisabled(cred)}
    <Text variant="caption" tint="danger">{t('providers.detail.disabled_auto')}{formatDisableReason(cred.disabled_reason)}</Text>
  {:else if isPluginDisabled(cred)}
    <Text variant="caption" tint="danger">{t('providers.detail.disabled_by_plugin')}{formatDisableReason(cred.disabled_reason)}</Text>
  {/if}
  {#each cred.blocks as block (`${block.model}/${block.group}`)}
    <Text variant="caption" tint="warning">
      {[t('credentials.blocked.status'), block.model ?? block.group].filter(Boolean).join(' · ')}{#if block.reason}: {block.reason}{/if}{' · '}{t('meters.opens.label')} <RelativeTime date={block.until} />
    </Text>
  {/each}
  <MeterBars {meters} belongs={(state) => state.credential_id === cred.id} />
{/snippet}

{#snippet credentialState(cred: Credential)}
  {#if cred.status}
    <Text variant="caption" tint={cred.status.tint} title={cred.status.detail || undefined}>{cred.status.text}</Text>
  {/if}
  {@render credentialAlertsAndMeters(cred)}
{/snippet}

{#snippet credentialActions(cred: Credential)}
  {#if canSignInAgain}
    <Button buttonStyle="text" icon={{ name: 'login' }} ariaLabel={t('credentials.sign_in_again')} title={t('credentials.sign_in_again')} onclick={() => openSignInAgain(cred)} />
  {/if}
  <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('credentials.edit')} title={t('credentials.edit')} onclick={() => openEditCredential(cred)} />
  <DeleteButton label={t('credentials.delete')} onclick={(e) => void deleteCredential(cred, e.currentTarget as HTMLElement)} />
  <Toggle checked={!cred.disabled} ariaLabel={t('common.labels.enabled')} onchange={(v) => toggleCredential(cred, v)} />
{/snippet}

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
  {#if surface?.status}
    <Banner tint={surface.status.tint} text={[surface.status.text, surface.status.detail].filter(Boolean).join(' · ')} />
  {/if}
  {#if surface && surface.pending_delete_hooks > 0}
    <Banner tint="warning" text={tx('providers.detail.pending_delete_hooks', { count: String(surface.pending_delete_hooks) })} />
  {/if}

  {#if pageOptions.length > 1}
    <Picker pickerStyle="segmented" value={openPage?.id ?? ''} options={pageOptions} onchange={(next) => { pageTab = next }} ariaLabel={p.name} />
  {/if}

  {#if openPage}
    {#key openPage.id}
      <Section>
        <PluginView request={{ slot: 'page', provider_id: p.id, page: openPage.id, view: openPage.view }} />
      </Section>
    {/key}
  {:else}
  {#if credentialsEnabled}
    <Section title={t('credentials.title_plural')} count={credentials.length}>
      <HStack valign="center" wrap>
        <Button icon={{ name: testingAllCreds ? 'stop' : 'network_check', filled: testingAllCreds }} onclick={testAllCredentials}>
          {testingAllCreds ? t('credentials.testing') : t('credentials.test_all')}
        </Button>
        <Button buttonStyle="prominent" onclick={openAddCredential} icon={{ name: 'add' }}>{t('credentials.add')}</Button>
      </HStack>
      <Table
        columns={credentialColumns}
        rows={credentials}
        rowKey={(cred) => cred.id}
        loading={credentialsLoading}
        lazy
        maxHeight="50vh"
        rowDisabled={(cred) => Boolean(cred.disabled)}
      >
        {#snippet card({ row })}
          {@const cred = row as Credential}
          <VStack spacing="tight">
            <Text variant="value" lineLimit={1} title={cred.label || t('common.labels.unnamed')}>{cred.label || t('common.labels.unnamed')}</Text>
            <HStack spacing="tight" valign="center" wrap>
              <Text variant="caption">{t(BILLING[cred.billing])}</Text>
              {#if cred.status}
                <Text variant="caption" tint={cred.status.tint} title={cred.status.detail || undefined}>· {cred.status.text}</Text>
              {/if}
              {#if cred.is_expired}
                <Text variant="caption" tint="danger">· {t('tokens.status.expired')}</Text>
              {/if}
            </HStack>
            {@render credentialAlertsAndMeters(cred)}
            <HStack halign="end" valign="center" spacing="tight">{@render credentialActions(cred)}</HStack>
          </VStack>
        {/snippet}
        {#snippet cell({ column, row })}
          {@const cred = row as Credential}
          {#if column.key === 'name'}
            <VStack spacing="default">
              <HStack valign="center" wrap>
                <Text variant="value">{cred.label || t('common.labels.unnamed')}</Text>
                <Chip text={t(BILLING[cred.billing])} size="sm" tint="neutral" />
                {#if cred.is_expired}
                  <Chip text={t('tokens.status.expired')} tint="danger" />
                {/if}
              </HStack>
              {@render credentialState(cred)}
            </VStack>
          {:else}
            {@const ti = testIcon(credentialTestResults[cred.id], t('credentials.test'))}
            <HStack halign="end" spacing="tight">
              <Button
                icon={{ name: ti.icon }}
                buttonStyle="text"
                disabled={credentialTestResults[cred.id] === 'loading'}
                ariaLabel={ti.title}
                title={ti.title}
                onclick={() => testCredential(cred)}
              />
              {@render credentialActions(cred)}
            </HStack>
          {/if}
        {/snippet}
        {#snippet empty()}
          <ContentUnavailable title={t('credentials.empty')} caption={t('credentials.empty_desc')} />
        {/snippet}
      </Table>
      <Toggle
        checked={disableFailedCredentials}
        label={t('credentials.disable_failing')}
        onchange={(v) => { disableFailedCredentials = v; void saveCredAutomation().then(() => { if (v && !testingAllCreds) void testAllCredentials() }) }}
      />
    </Section>
  {/if}

  {#if metersError || hasSharedMeters || overageMeters.length > 0}
    <Section title={t('meters.title')}>
      {#if metersError}
        <Banner tint="danger" text={metersError} />
      {/if}
      <MeterBars {meters} belongs={isShared} />
      {#if overageMeters.length > 0}
        <Toggle
          checked={allowOverage}
          label={t('meters.overage.label')}
          onchange={(allowed) => void saveOverage(allowed)}
        />
      {/if}
    </Section>
  {/if}

  {#if proxiesEnabled}
    <Section title={t('proxy.title_singular')}>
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
            {#if savingProxy}
              <Text size="xs" foregroundStyle="secondary">{t('common.actions.saving')}</Text>
            {/if}
          </Form>
        {/if}
        {#if proxyEnabled && surface?.proxy_view}
          <PluginView
            request={{ slot: 'proxy', provider_id: provider.id, view: surface.proxy_view }}
          />
        {/if}
      </VStack>
    </Section>
  {/if}

  {#if surface?.settings_view}
    <Section title={t('providers.detail.plugin_settings')}>
      <PluginView
        request={{ slot: 'settings', provider_id: provider.id, view: surface.settings_view }}
      />
    </Section>
  {/if}

  <DockerSection providerId={provider.id} initial={initialDocker} onstate={onDockerState} />

  <ModelsSection
    bind:this={modelsSection}
    bind:provider={() => p, (next) => { provider = next }}
    waitingText={dockerWait}
    {initialModels}
    {initialModelsError}
    {initialVirtual}
  />
  {/if}
{/if}
</Swap>
