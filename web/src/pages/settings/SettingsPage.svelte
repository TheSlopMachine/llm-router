<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { t } from '$lib/i18n.svelte'
  import { getErrorMessage } from '$lib/errors'
  import { Button, Card, TextField, Banner, Header, Field, Form, ProgressView, Swap } from '@fuckyouryan/fui'
  import type { Budget, ClearStats, DockerConnection, DockerRegistry, MetricsPeriod, OrphanCredential, Provider, RouterConfiguration, SectionStats, Token, UpdateStatus } from '$lib/types'
  import UpdateCard from './UpdateCard.svelte'
  import AppearanceCard from './AppearanceCard.svelte'
  import BudgetsCard from './BudgetsCard.svelte'
  import CalendarCard from './CalendarCard.svelte'
  import ConnectionsCard from './ConnectionsCard.svelte'
  import UploadsCard from './UploadsCard.svelte'
  import LoggingCard from './LoggingCard.svelte'
  import DockerCard from './DockerCard.svelte'
  import DataCard from './DataCard.svelte'

  let loading = $state(true)
  let updateStatus = $state.raw<UpdateStatus | null>(null)
  let updateError = $state('')
  let routerConfig = $state.raw<RouterConfiguration | null>(null)
  let configError = $state('')
  let serverPeriod = $state.raw<MetricsPeriod | null>(null)
  let budgetsData = $state.raw<{ budgets: Budget[]; providers: Provider[]; tokens: Token[] } | null>(null)
  let budgetsError = $state('')
  let dockerConnection = $state.raw<DockerConnection | null>(null)
  let dockerRegistries = $state.raw<DockerRegistry[]>([])
  let dockerError = $state('')
  let dataStats = $state.raw<SectionStats[] | null>(null)
  let dataClearStats = $state.raw<ClearStats[]>([])
  let dataOrphans = $state.raw<OrphanCredential[]>([])
  let dataError = $state('')

  onMount(async () => {
    const [updateRes, configRes, periodRes, budgetsRes, dockerRes, dataRes] = await Promise.allSettled([
      api.update.status(),
      api.config.get(),
      api.metrics.period({ period: 'day', offset: 0 }),
      Promise.all([api.budgets.list(), api.providers.list(), api.tokens.list()]),
      Promise.all([api.docker.connection(), api.docker.registries()]),
      Promise.all([api.data.stats(), api.data.clearStats(), api.data.listOrphanCredentials()]),
    ])
    if (updateRes.status === 'fulfilled') updateStatus = updateRes.value
    else updateError = getErrorMessage(updateRes.reason)
    if (configRes.status === 'fulfilled') routerConfig = configRes.value
    else configError = getErrorMessage(configRes.reason)
    if (periodRes.status === 'fulfilled') serverPeriod = periodRes.value
    if (budgetsRes.status === 'fulfilled') {
      const [budgets, providers, tokens] = budgetsRes.value
      budgetsData = { budgets, providers, tokens }
    } else {
      budgetsError = getErrorMessage(budgetsRes.reason)
    }
    if (dockerRes.status === 'fulfilled') {
      const [connection, registries] = dockerRes.value
      dockerConnection = connection
      dockerRegistries = registries
    } else {
      dockerError = getErrorMessage(dockerRes.reason)
    }
    if (dataRes.status === 'fulfilled') {
      const [stats, clearStats, orphans] = dataRes.value
      dataStats = stats
      dataClearStats = clearStats
      dataOrphans = orphans
    } else {
      dataError = getErrorMessage(dataRes.reason)
    }
    loading = false
  })

  // Security
  let currentPassword = $state('')
  let newPassword = $state('')
  let confirmPassword = $state('')
  let passwordSaving = $state(false)
  let passwordError = $state('')
  let isPasswordFormValid = $derived(!!currentPassword && !!newPassword && !passwordSaving)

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

</script>

<Header title={t('settings.title')} subtitle={t('settings.subtitle')} />

<Swap key={loading}>
{#if loading}
  <ProgressView />
{:else}
  <UpdateCard initialStatus={updateStatus} initialError={updateError} />

  <AppearanceCard />

  <CalendarCard initialConfig={routerConfig} initialPeriod={serverPeriod} initialError={configError} />

  <BudgetsCard initialData={budgetsData} initialError={budgetsError} />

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

  <ConnectionsCard initialIpv6={routerConfig?.direct_ipv6 === true} initialLoaded={routerConfig !== null} initialError={configError} />

  <UploadsCard initialConfig={routerConfig} initialError={configError} />

  <LoggingCard initialConfig={routerConfig} initialError={configError} />

  <DockerCard initialConnection={dockerConnection} initialRegistries={dockerRegistries} initialError={dockerError} />

  <DataCard initialStats={dataStats} initialClearStats={dataClearStats} initialOrphans={dataOrphans} initialError={dataError} />
{/if}
</Swap>
