<script lang="ts">
  // Backup export in two steps: what goes into the file, then how its secrets are kept.
  // With providerIds the wizard opens on the second step with those providers chosen.
  import { Banner, Checkbox, ChoiceList, Chip, Field, Form, FormRow, List, ListRow, ModalChrome, Swap, Text, TextField, reveal, toast, type ModalButton, type StepperConfig } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { downloadBlob } from '$lib/download'
  import { getErrorMessage } from '$lib/errors'
  import { t, tx } from '$lib/i18n.svelte'
  import type { BackupSecrets, BackupSection, SectionStats } from '$lib/types'
  import { sectionTitle } from './backup'

  let {
    stats,
    providerIds = [],
    closeModal,
  }: {
    stats: SectionStats[]
    providerIds?: string[]
    closeModal: () => void
  } = $props()

  type Step = 'content' | 'secrets'
  const steps: Step[] = ['content', 'secrets']

  // Initial values only: the modal owns this component's lifetime.
  // svelte-ignore state_referenced_locally
  const scoped = providerIds.length > 0
  let step = $state<Step>(scoped ? 'secrets' : 'content')
  let scope = $state<'all' | 'selected'>(scoped ? 'selected' : 'all')
  // svelte-ignore state_referenced_locally
  let checked = $state<BackupSection[]>(scoped ? ['providers'] : stats.map((entry) => entry.section))
  let secrets = $state<BackupSecrets>('router_key')
  let password = $state('')
  let passwordConfirm = $state('')
  let exporting = $state(false)
  let error = $state('')

  /** the sections a checked one requires, each with the section requiring it */
  const requiredBy = $derived(
    new Map(stats.flatMap((entry) => (checked.includes(entry.section) ? entry.requires.map((required) => [required, entry.section] as const) : [])))
  )
  const chosen = $derived(
    scope === 'all' ? stats.map((entry) => entry.section) : stats.map((entry) => entry.section).filter((section) => checked.includes(section) || requiredBy.has(section))
  )
  const leftOut = $derived(secrets === 'none' ? stats.filter((entry) => entry.needs_secrets && chosen.includes(entry.section)) : [])
  const summary = $derived(
    stats
      .filter((entry) => chosen.includes(entry.section) && !leftOut.includes(entry))
      .map((entry) => `${sectionTitle(entry.section)}: ${entry.count}`)
      .join('; ')
  )
  const passwordMismatch = $derived(secrets === 'password' && passwordConfirm !== '' && password !== passwordConfirm)
  const ready = $derived(chosen.length > 0 && (secrets !== 'password' || (password !== '' && password === passwordConfirm)))

  function toggle(section: BackupSection, on: boolean): void {
    checked = on ? [...checked, section] : checked.filter((entry) => entry !== section)
  }

  async function runExport(): Promise<void> {
    if (!ready || exporting) return
    exporting = true
    error = ''
    try {
      const { blob, fileName } = await api.data.exportBackup({
        sections: chosen,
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

  const stepper = $derived<StepperConfig>({
    current: steps.indexOf(step) + 1,
    total: steps.length,
    labels: [t('data.export.step_content.title'), t('data.export.step_secrets.title')],
  })

  const buttons = $derived<ModalButton[]>(
    step === 'content'
      ? [
          { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal },
          { label: t('common.actions.next'), buttonStyle: 'prominent', onclick: () => { step = 'secrets' }, disabled: chosen.length === 0 },
        ]
      : [
          { label: t('common.actions.back'), buttonStyle: 'neutral', onclick: () => { step = 'content' }, disabled: exporting },
          { label: t('data.export.action'), buttonStyle: 'prominent', onclick: () => void runExport(), disabled: !ready || exporting, loading: exporting },
        ]
  )
</script>

<ModalChrome title={t('data.export.title')} {stepper} {buttons} />

<Swap key={step}>
  {#if step === 'content'}
    <Form>
      <ChoiceList
        options={[
          { value: 'all', title: t('data.export.content_all.title'), hint: t('data.export.content_all.hint') },
          { value: 'selected', title: t('data.export.content_selected.title'), hint: t('data.export.content_selected.hint') },
        ]}
        bind:value={scope}
        ariaLabel={t('data.export.step_content.title')}
      />
      {#if scope === 'selected'}
        <div transition:reveal>
          <List>
            {#each stats as entry (entry.section)}
              {@const requiring = requiredBy.get(entry.section)}
              {@const required = requiring !== undefined && !checked.includes(entry.section)}
              <ListRow
                title={sectionTitle(entry.section)}
                subtitle={requiring !== undefined ? tx('data.backup.required.hint', { section: sectionTitle(requiring) }) : undefined}
              >
                {#snippet accessories()}<Chip text={String(entry.count)} />{/snippet}
                {#snippet trailing()}
                  <Checkbox
                    ariaLabel={sectionTitle(entry.section)}
                    checked={checked.includes(entry.section) || required}
                    disabled={required}
                    onchange={(on) => toggle(entry.section, on)}
                  />
                {/snippet}
              </ListRow>
            {/each}
          </List>
        </div>
      {/if}
    </Form>
  {:else}
    <Form>
      {#if error}
        <Banner tint="danger" text={error} />
      {/if}
      <Text variant="caption" foregroundStyle="secondary">{summary}</Text>
      <ChoiceList
        options={[
          { value: 'router_key', title: t('data.export.secrets_router_key.title'), hint: t('data.export.secrets_router_key.hint') },
          { value: 'password', title: t('data.export.secrets_password.title'), hint: t('data.export.secrets_password.hint') },
          { value: 'plain', title: t('data.export.secrets_plain.title'), hint: t('data.export.secrets_plain.hint') },
          { value: 'none', title: t('data.export.secrets_none.title'), hint: t('data.export.secrets_none.hint') },
        ]}
        bind:value={() => secrets, (next) => (secrets = next as BackupSecrets)}
        ariaLabel={t('data.export.step_secrets.title')}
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
        <div transition:reveal>
          <Banner tint="warning" text={tx('data.export.secrets_left_out.hint', { sections: leftOut.map((entry) => sectionTitle(entry.section)).join(', ') })} />
        </div>
      {/if}
    </Form>
  {/if}
</Swap>
