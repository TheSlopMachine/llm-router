<script lang="ts">
  import { onMount } from 'svelte'
  import {
    Banner, Button, Chip, ContentUnavailable, DeleteButton, Divider, FloatingView, HStack,
    Menu, Picker, RelativeTime, SearchField, Section, Spacer, Table, Text, Toggle, Toolbar,
    ToolbarItem, ToolbarSpacer, VStack, confirmAt, modal, toast,
    type IconName, type TableColumn,
  } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { filterByFields } from '$lib/filter'
  import { isAutoDisabled, isPluginDisabled } from '$lib/credential-state'
  import { formatDisableReason } from '$lib/format'
  import { t, tx, type TranslationKey } from '$lib/i18n.svelte'
  import { Persisted, oneOf } from '$lib/persisted.svelte'
  import { viewport } from '$lib/viewport.svelte'
  import type { Credential, MeterScopeState, Provider, ProviderMeter, SurfaceMeter, TestResult } from '$lib/types'
  import MeterBars from '../../../components/domain/MeterBars.svelte'
  import EditCredentialLabel from './EditCredentialLabel.svelte'
  import ProviderCredentialWizard from './ProviderCredentialWizard.svelte'

  let {
    provider = $bindable(),
    credentials = $bindable(),
    credentialsLoading = false,
    canSignInAgain = false,
    meters = [],
    metersError = '',
    hasSharedMeters = false,
    overageMeters = [],
    onReloadCredentials,
    onReloadMeters,
    onCredentialAdded,
    onSaveOverage,
    stacked = false,
  }: {
    provider: Provider
    credentials: Credential[]
    credentialsLoading?: boolean
    canSignInAgain?: boolean
    meters?: ProviderMeter[]
    metersError?: string
    hasSharedMeters?: boolean
    overageMeters?: SurfaceMeter[]
    onReloadCredentials: () => Promise<void>
    onReloadMeters: () => Promise<void>
    onCredentialAdded: () => void
    onSaveOverage: (allowed: boolean) => Promise<void>
    /** Stacks with other categories on a scrolling page instead of filling the viewport. */
    stacked?: boolean
  } = $props()

  let error = $state('')
  let credentialSearch = $state('')
  let credentialTestResults = $state<Record<string, TestResult | 'loading'>>({})
  const resultTimers = new Map<string, ReturnType<typeof setTimeout>>()
  let testingAllCreds = $state(false)
  let testAllCredsCancel = $state(false)
  let cardMenu = $state<{ cred: Credential; anchor: HTMLElement } | null>(null)

  type CredentialFilter = 'all' | 'enabled' | 'disabled'
  const filterChoice = $derived(new Persisted<CredentialFilter>(`llm-router:credential-filter:${provider.id}`, 'enabled', { parse: oneOf(['all', 'enabled', 'disabled'] as const) }))

  const filterCounts = $derived({
    all: credentials.length,
    enabled: credentials.filter((c) => !c.disabled).length,
    disabled: credentials.filter((c) => c.disabled).length,
  })

  const filteredCredentials = $derived.by(() => {
    let list = credentials
    if (filterChoice.value === 'enabled') list = list.filter((c) => !c.disabled)
    if (filterChoice.value === 'disabled') list = list.filter((c) => c.disabled)
    return filterByFields(list, credentialSearch, (c) => [
      c.label || t('common.labels.unnamed'),
      t(BILLING[c.billing]),
      c.status?.text,
      c.disabled_reason || undefined,
    ])
  })

  function toggleCardMenu(cred: Credential, anchor: HTMLElement): void {
    cardMenu = cardMenu?.cred.id === cred.id ? null : { cred, anchor }
  }

  // Writable deriveds: a toggle write overrides locally until the provider prop updates.
  let disableFailedCredentials = $derived(provider.config?.disable_failed_credentials === true)
  let allowOverage = $derived(provider.config?.allow_overage === true)

  const isShared = (state: MeterScopeState): boolean => !state.credential_id
  const showLimits = $derived(Boolean(metersError) || hasSharedMeters || overageMeters.length > 0)
  // Desktop shares the viewport between the table and Automation/Limits; mobile and stacked
  // scroll mode cap the table height so the page scrolls to the sections below.
  const boundedLayout = $derived(viewport.mobile || stacked)
  const tableBounds = $derived(
    boundedLayout
      ? { lazy: true as const, maxHeight: '60vh' }
      : { lazy: true as const, grow: true as const },
  )

  const credentialColumns: TableColumn[] = [
    { key: 'credential', title: '', width: '1fr', priority: 1 },
  ]

  const BILLING: Record<Credential['billing'], TranslationKey> = {
    metered: 'credentials.billing.metered.label',
    prepaid: 'credentials.billing.prepaid.label',
    free: 'credentials.billing.free.label',
    subscription: 'credentials.billing.subscription.label',
  }

  onMount(() => () => {
    testAllCredsCancel = true
    for (const timer of resultTimers.values()) clearTimeout(timer)
    resultTimers.clear()
  })

  function openAddCredential(): void {
    modal.open({
      title: tx('credentials.add_title', { name: provider.name }),
      content: ProviderCredentialWizard,
      severity: 'medium',
      size: 'md',
      props: {
        provider,
        onComplete: async () => {
          modal.close()
          await onReloadCredentials()
          onCredentialAdded()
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
          await onReloadCredentials()
        },
      },
    })
  }

  function openSignInAgain(cred: Credential): void {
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
          await onReloadCredentials()
        },
      },
    })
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
    error = ''
    try {
      await api.credentials.update(cred.id, { disabled: !enabled })
      await onReloadCredentials()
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
    error = ''
    try {
      await api.providers.updateInstance(provider.id, {
        name: provider.name,
        config: {
          ...(provider.config ?? {}),
          disable_failed_credentials: disableFailedCredentials,
        },
      })
      const providers = await api.providers.list()
      provider = (providers as Provider[]).find((p) => p.id === provider.id) ?? provider
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  function isFailingCredential(result: TestResult): boolean {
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
    void onReloadMeters()
    void onReloadCredentials()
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
      void onReloadMeters()
      await onReloadCredentials()
    } finally {
      testingAllCreds = false
      testAllCredsCancel = false
    }
  }

  function testIcon(result: TestResult | 'loading' | undefined, idleTitle: string): { icon: IconName; title: string } {
    if (!result) return { icon: 'network_check', title: idleTitle }
    if (result === 'loading') return { icon: 'progress_activity', title: t('credentials.testing') }
    if (result.ok) return { icon: 'check_circle', title: `OK · ${result.latency_ms}ms` }
    return { icon: 'error', title: result.error ?? t('common.state.failed') }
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

{#snippet credentialActions(cred: Credential)}
  {@const ti = testIcon(credentialTestResults[cred.id], t('credentials.test'))}
  <Button
    icon={{ name: ti.icon }}
    buttonStyle="text"
    disabled={credentialTestResults[cred.id] === 'loading'}
    ariaLabel={ti.title}
    title={ti.title}
    onclick={() => testCredential(cred)}
  />
  {#if canSignInAgain}
    <Button buttonStyle="text" icon={{ name: 'login' }} ariaLabel={t('credentials.sign_in_again')} title={t('credentials.sign_in_again')} onclick={() => openSignInAgain(cred)} />
  {/if}
  <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('credentials.edit')} title={t('credentials.edit')} onclick={() => openEditCredential(cred)} />
  <DeleteButton label={t('credentials.delete')} onclick={(e) => void deleteCredential(cred, e.currentTarget as HTMLElement)} />
  <Toggle checked={!cred.disabled} ariaLabel={t('common.labels.enabled')} onchange={(v) => toggleCredential(cred, v)} />
{/snippet}

<VStack grow={!boundedLayout} spacing="section" minHeight={boundedLayout ? undefined : 'var(--app-section-min-h)'}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <div class="table-region">
    <Toolbar overflow="wrap">
      <Picker
        pickerStyle="segmented"
        value={filterChoice.value}
        options={[
          { value: 'all', label: t('common.actions.all'), badge: filterCounts.all },
          { value: 'enabled', label: t('common.labels.enabled'), badge: filterCounts.enabled },
          { value: 'disabled', label: t('common.labels.disabled'), badge: filterCounts.disabled },
        ]}
        ariaLabel={t('credentials.filter.visibility')}
        onchange={(next) => { filterChoice.value = next as CredentialFilter }}
      />
      <ToolbarSpacer />
      <ToolbarItem priority={1}>
        <Button icon={{ name: testingAllCreds ? 'stop' : 'network_check', filled: testingAllCreds }} onclick={testAllCredentials}>
          {testingAllCreds ? t('credentials.testing') : t('credentials.test_all')}
        </Button>
      </ToolbarItem>
      <ToolbarItem pinned>
        <Button buttonStyle="prominent" onclick={openAddCredential} icon={{ name: 'add' }}>{t('credentials.add')}</Button>
      </ToolbarItem>
    </Toolbar>

    <SearchField bind:value={credentialSearch} placeholder={t('credentials.filter.placeholder')} />

    <Table
      columns={credentialColumns}
      rows={filteredCredentials}
      rowKey={(cred) => cred.id}
      loading={credentialsLoading}
      {...tableBounds}
      rowDisabled={(cred) => Boolean(cred.disabled)}
    >
      {#snippet card({ row })}
        {@const cred = row as Credential}
        <VStack spacing="default">
          <HStack valign="center">
            <VStack spacing="tight" grow>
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
            </VStack>
            <HStack valign="center" spacing="tight">
              <Button
                buttonStyle="text"
                icon={{ name: 'more_vert' }}
                ariaLabel={t('providers.detail.more_actions')}
                title={t('providers.detail.more_actions')}
                onclick={(e) => toggleCardMenu(cred, e.currentTarget as HTMLElement)}
              />
              <Toggle checked={!cred.disabled} ariaLabel={t('common.labels.enabled')} onchange={(v) => toggleCredential(cred, v)} />
            </HStack>
          </HStack>
          {@render credentialAlertsAndMeters(cred)}
        </VStack>
      {/snippet}
      {#snippet headerCell()}
        <HStack valign="center" width="full">
          <span>{t('common.labels.name')}</span>
          <Spacer />
          <span>{t('common.labels.actions')}</span>
        </HStack>
      {/snippet}
      {#snippet cell({ row })}
        {@const cred = row as Credential}
        <VStack spacing="default">
          <HStack valign="center">
            <HStack valign="center" wrap grow>
              <Text variant="value">{cred.label || t('common.labels.unnamed')}</Text>
              <Chip text={t(BILLING[cred.billing])} size="sm" tint="neutral" />
              {#if cred.status}
                <Text variant="caption" tint={cred.status.tint} title={cred.status.detail || undefined}>· {cred.status.text}</Text>
              {/if}
              {#if cred.is_expired}
                <Chip text={t('tokens.status.expired')} tint="danger" />
              {/if}
            </HStack>
            <HStack halign="end" valign="center" spacing="tight">{@render credentialActions(cred)}</HStack>
          </HStack>
          {@render credentialAlertsAndMeters(cred)}
        </VStack>
      {/snippet}
      {#snippet empty()}
        {#if credentials.length === 0}
          <ContentUnavailable title={t('credentials.empty')} caption={t('credentials.empty_desc')} />
        {:else}
          <ContentUnavailable title={t('credentials.no_filter_match')} icon="search" />
        {/if}
      {/snippet}
    </Table>
  </div>

  <Section title={t('providers.detail.automation')}>
    <Toggle
      checked={disableFailedCredentials}
      label={t('credentials.disable_failing')}
      onchange={(v) => { disableFailedCredentials = v; void saveCredAutomation().then(() => { if (v && !testingAllCreds) void testAllCredentials() }) }}
    />
  </Section>

  {#if showLimits}
    <Section title={t('meters.title')}>
      {#if metersError}
        <Banner tint="danger" text={metersError} />
      {/if}
      <MeterBars {meters} belongs={isShared} />
      {#if overageMeters.length > 0}
        <Toggle
          checked={allowOverage}
          label={t('meters.overage.label')}
          onchange={(allowed) => { allowOverage = allowed; void onSaveOverage(allowed) }}
        />
      {/if}
    </Section>
  {/if}
</VStack>

<FloatingView
  open={Boolean(cardMenu)}
  anchor={cardMenu?.anchor}
  role="menu"
  label={t('providers.detail.more_actions')}
  onclose={() => { cardMenu = null }}
>
  {#if cardMenu}
    {@const ti = testIcon(credentialTestResults[cardMenu.cred.id], t('credentials.test'))}
    <Menu>
      <Button
        text={t('credentials.test')}
        icon={{ name: ti.icon }}
        disabled={credentialTestResults[cardMenu.cred.id] === 'loading'}
        onclick={() => {
          const menu = cardMenu
          cardMenu = null
          if (menu) void testCredential(menu.cred)
        }}
      />
      {#if canSignInAgain}
        <Button
          text={t('credentials.sign_in_again')}
          icon={{ name: 'login' }}
          onclick={() => {
            const menu = cardMenu
            cardMenu = null
            if (menu) openSignInAgain(menu.cred)
          }}
        />
      {/if}
      <Button
        text={t('credentials.edit')}
        icon={{ name: 'edit' }}
        onclick={() => {
          const menu = cardMenu
          cardMenu = null
          if (menu) openEditCredential(menu.cred)
        }}
      />
      <Divider />
      <Button
        text={t('common.actions.delete')}
        icon={{ name: 'delete' }}
        role="destructive"
        onclick={() => {
          const menu = cardMenu
          cardMenu = null
          if (menu) void deleteCredential(menu.cred, menu.anchor)
        }}
      />
    </Menu>
  {/if}
</FloatingView>

<style>
  /* Hugs its content when short; shrinks to the remaining viewport height when overflowing. */
  .table-region {
    display: flex;
    flex-direction: column;
    gap: var(--fui-spacing-default);
    flex: 0 1 auto;
    min-width: 0;
    min-height: 0;
  }
  .table-region > :global(*) {
    flex-shrink: 0;
  }
</style>
