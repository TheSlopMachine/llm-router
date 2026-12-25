<script lang="ts">
  // Backup export: choose how secrets are protected, then download the archive.
  // Without providerIds it exports the full router backup (excluding cache and Docker);
  // with providerIds it exports only those providers with their plugins and proxy pools.
  import { Banner, ChoiceList, Field, Form, FormRow, ModalChrome, Text, TextField, reveal, toast, type ModalButton } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { downloadBlob } from '$lib/download'
  import { getErrorMessage } from '$lib/errors'
  import { t, tx } from '$lib/i18n.svelte'
  import type { BackupSecrets, SectionStats } from '$lib/types'
  import { sectionTitle } from './backup'

  let {
    stats = [],
    providerIds = [],
    closeModal,
  }: {
    stats?: SectionStats[]
    providerIds?: string[]
    closeModal: () => void
  } = $props()

  let secrets = $state<BackupSecrets>('router_key')
  let password = $state('')
  let passwordConfirm = $state('')
  let exporting = $state(false)
  let error = $state('')

  const scoped = $derived(providerIds.length > 0)
  const leftOut = $derived(
    secrets === 'none' && !scoped ? stats.filter((entry) => entry.needs_secrets) : []
  )
  const summary = $derived(
    scoped
      ? ''
      : stats
          .filter((entry) => !leftOut.includes(entry))
          .map((entry) => `${sectionTitle(entry.section)}: ${entry.count}`)
          .join('; ')
  )
  const passwordMismatch = $derived(secrets === 'password' && passwordConfirm !== '' && password !== passwordConfirm)
  const ready = $derived(secrets !== 'password' || (password !== '' && password === passwordConfirm))

  async function runExport(): Promise<void> {
    if (!ready || exporting) return
    exporting = true
    error = ''
    try {
      const { blob, fileName } = await api.data.exportBackup({
        provider_ids: scoped ? providerIds : undefined,
        secrets,
        password: secrets === 'password' ? password : undefined,
      })
      downloadBlob(fileName, blob)
      toast.success(t('data.export.success'))
      closeModal()
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      exporting = false
    }
  }

  const buttons = $derived<ModalButton[]>([
    { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal, disabled: exporting },
    { label: t('data.export.action'), buttonStyle: 'prominent', onclick: () => void runExport(), disabled: !ready || exporting, loading: exporting },
  ])
</script>

<ModalChrome title={t('data.export.title')} {buttons} />

<Form onsubmit={() => void runExport()}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}
  {#if summary}
    <Text variant="caption" foregroundStyle="secondary">{summary}</Text>
  {/if}
  <ChoiceList
    options={[
      { value: 'router_key', title: t('data.export.secrets_router_key.title'), hint: t('data.export.secrets_router_key.hint') },
      { value: 'password', title: t('data.export.secrets_password.title'), hint: t('data.export.secrets_password.hint') },
      { value: 'plain', title: t('data.export.secrets_plain.title'), hint: t('data.export.secrets_plain.hint') },
      { value: 'none', title: t('data.export.secrets_none.title'), hint: t('data.export.secrets_none.hint') },
    ]}
    bind:value={() => secrets, (next) => (secrets = next as BackupSecrets)}
    ariaLabel={t('data.export.title')}
  />
  {#if secrets === 'password'}
    <div transition:reveal>
      <FormRow>
        <Field label={t('data.backup.password.label')}>
          <TextField id="backup-password" bind:value={password} secure />
        </Field>
        <Field label={t('data.export.password_confirm.label')} error={passwordMismatch ? t('data.export.password_mismatch.error') : ''}>
          <TextField id="backup-password-confirm" bind:value={passwordConfirm} secure />
        </Field>
      </FormRow>
    </div>
  {/if}
  {#if leftOut.length > 0}
    <Banner tint="warning" text={tx('data.export.secrets_left_out.hint', { sections: leftOut.map((entry) => sectionTitle(entry.section)).join(', ') })} />
  {/if}
</Form>
