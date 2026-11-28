<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { t } from '$lib/i18n.svelte'
  import { getErrorMessage } from '$lib/errors'
  import { Button, Card, TextField, Banner, Header, ProgressView, Field, Form, toast, modal, CardGroup, type HeaderAction } from '@fuckyouryan/fui'
  import type { SubsystemStats } from '$lib/types'
  import AppearanceCard from './AppearanceCard.svelte'
  import DockerCard from './DockerCard.svelte'
  import DataSubsystemCard from './DataSubsystemCard.svelte'
  import { clearAllData, itemExports, type DataItem } from './data-items'

  // Security
  let currentPassword = $state('')
  let newPassword = $state('')
  let confirmPassword = $state('')
  let passwordSaving = $state(false)
  let passwordError = $state('')
  let isPasswordFormValid = $derived(!!currentPassword && !!newPassword && !passwordSaving)

  // Data Management
  let subsystemStatistics = $state<SubsystemStats | null>(null)
  let subsystemStatisticsLoading = $state(false)

  onMount(loadDataStats)

  async function loadDataStats(): Promise<void> {
    subsystemStatisticsLoading = true
    try {
      subsystemStatistics = await api.data.stats()
    } catch (e) {
      toast.error(getErrorMessage(e))
    } finally {
      subsystemStatisticsLoading = false
    }
  }

  async function updatePassword(): Promise<void> {
    if (passwordSaving) return
    passwordError = ''
    if (newPassword !== confirmPassword) {
      passwordError = t('settings.password.mismatch')
      return
    }
    passwordSaving = true
    try {
      await api.admin.changePassword(currentPassword, newPassword)
      // the cleared fields are the confirmation
      currentPassword = ''
      newPassword = ''
      confirmPassword = ''
    } catch (e) {
      passwordError = getErrorMessage(e)
    } finally {
      passwordSaving = false
    }
  }

  let clearingAll = $state(false)
  // bumped after a clear of every subsystem: the subsystem cards mount anew, so open item lists reload
  let subsystemCardsGeneration = $state(0)

  async function clearAll(): Promise<void> {
    if (clearingAll) return
    clearingAll = true
    try {
      if (!(await clearAllData())) return
      toast.success(t('data.clear.success'))
    } catch (e) {
      // a failed step leaves the earlier subsystems cleared: refresh anyway
      toast.error(getErrorMessage(e))
    } finally {
      clearingAll = false
    }
    subsystemCardsGeneration++
    await loadDataStats()
  }

  async function purgeProvider(provider: DataItem): Promise<boolean> {
    const confirmed = await modal.confirm({
      title: t('data.purge_provider'),
      message: t('data.purge_confirm'),
      confirmText: t('data.purge'),
      confirmRole: 'destructive'
    })
    if (!confirmed) return false
    await api.data.purgeProvider(provider.id)
    toast.success(t('providers.purge.success'))
    return true
  }

  const subsystems = $derived(subsystemStatistics ? [
    { key: 'providers', title: t('data.providers_credentials'), count: subsystemStatistics.providers },
    { key: 'virtual_models', title: t('data.virtual_models'), count: subsystemStatistics.virtual_models },
    { key: 'plugins', title: t('data.plugins_repos'), count: subsystemStatistics.plugins },
    { key: 'tokens', title: t('data.access_tokens'), count: subsystemStatistics.tokens },
    { key: 'proxy_pools', title: t('data.proxy_pools'), count: subsystemStatistics.proxy_pools },
    { key: 'proxies', title: t('data.proxies'), count: subsystemStatistics.proxies },
  ] : [])

  const dataActions = $derived<HeaderAction[]>([
    { id: 'clear-all', text: t('data.clear_all'), icon: 'delete', buttonStyle: 'prominent', tint: 'danger', disabled: clearingAll, onclick: () => void clearAll() },
  ])
</script>

<Header title={t('settings.title')} subtitle={t('settings.subtitle')} />

<AppearanceCard />

{#snippet changePasswordAction()}
  <Button buttonStyle="prominent" onclick={updatePassword} disabled={!isPasswordFormValid}>
    {passwordSaving ? t('common.actions.saving') : t('settings.password.change')}
  </Button>
{/snippet}
<Card title={t('settings.security')} footer={changePasswordAction}>
  {#if passwordError}
    <Banner tint="danger" text={passwordError} />
  {/if}

  <Form>
    <Field label={t('settings.password.current')}>
      <TextField id="current-password" bind:value={currentPassword} secure />
    </Field>

    <Field label={t('settings.password.new')}>
      <TextField id="new-password" bind:value={newPassword} secure />
    </Field>

    <Field label={t('settings.password.confirm')}>
      <TextField id="confirm-password" bind:value={confirmPassword} secure />
    </Field>
  </Form>
</Card>

<DockerCard />

{#if subsystemStatisticsLoading && !subsystemStatistics}
  <ProgressView />
{/if}
{#if subsystemStatistics}
  {#key subsystemCardsGeneration}
    <CardGroup title={t('data.management.title')} actions={dataActions}>
      {#each subsystems as subsystem (subsystem.key)}
        <DataSubsystemCard
          subsystem={subsystem.key}
          title={subsystem.title}
          count={subsystem.count}
          items={itemExports[subsystem.key]}
          purgeItem={subsystem.key === 'providers' ? purgeProvider : undefined}
          onchanged={loadDataStats}
        />
      {/each}
    </CardGroup>
  {/key}
{/if}

