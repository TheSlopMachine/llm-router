<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from '$lib/api'
  import { t } from '$lib/i18n.svelte'
  import { getErrorMessage } from '$lib/errors'
  import { Button, Card, TextField, Banner, Header, Field, Form, List } from '@fuckyouryan/fui'
  import type { SectionStats } from '$lib/types'
  import UpdateCard from './UpdateCard.svelte'
  import AppearanceCard from './AppearanceCard.svelte'
  import BudgetsCard from './BudgetsCard.svelte'
  import CalendarCard from './CalendarCard.svelte'
  import ConnectionsCard from './ConnectionsCard.svelte'
  import PricesCard from './PricesCard.svelte'
  import DockerCard from './DockerCard.svelte'
  import DataCard from './DataCard.svelte'

  // Security
  let currentPassword = $state('')
  let newPassword = $state('')
  let confirmPassword = $state('')
  let passwordSaving = $state(false)
  let passwordError = $state('')
  let isPasswordFormValid = $derived(!!currentPassword && !!newPassword && !passwordSaving)

  // Data
  let sectionStats = $state<SectionStats[] | null>(null)
  let sectionStatsError = $state('')

  onMount(loadDataStats)

  async function loadDataStats(): Promise<void> {
    sectionStatsError = ''
    try {
      sectionStats = await api.data.stats()
    } catch (e) {
      sectionStatsError = getErrorMessage(e)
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

</script>

<Header title={t('settings.title')} subtitle={t('settings.subtitle')} />

<UpdateCard />

<AppearanceCard />

<CalendarCard />

<BudgetsCard />

<PricesCard />

<ConnectionsCard />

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

{#if sectionStatsError}
  <Banner tint="danger" text={sectionStatsError} />
{:else if sectionStats}
  <DataCard stats={sectionStats} onchanged={loadDataStats} />
{:else}
  <List loading />
{/if}

