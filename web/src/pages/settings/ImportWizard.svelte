<script lang="ts">
  // Backup import in three steps: the file (and its password), the review of what changes, the result.
  // Every review change asks the server for a new preview; the import itself applies the same plan.
  import { Banner, Button, Checkbox, ChoiceList, Field, FilePicker, Form, HStack, List, ListRow, ModalChrome, ProgressView, RelativeTime, Swap, Text, TextField, reveal, type ModalButton, type StepperConfig } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { errorCode, getErrorMessage } from '$lib/errors'
  import { t, tx, type TranslationKey } from '$lib/i18n.svelte'
  import type { BackupImportMode, BackupImportResult, BackupPreview, BackupSecrets, BackupSection, SectionStats } from '$lib/types'
  import { countsSummary, removedCount, sectionTitle, warningText } from './backup'

  let { stats, onComplete, closeModal }: { stats: SectionStats[]; onComplete: () => void; closeModal: () => void } = $props()

  type Step = 'file' | 'review' | 'done'
  const steps: Step[] = ['file', 'review', 'done']

  let step = $state<Step>('file')
  let file = $state<File | null>(null)
  let password = $state('')
  let needsPassword = $state(false)
  let checking = $state(false)
  let fileError = $state('')
  let preview = $state<BackupPreview | null>(null)
  let selected = $state<BackupSection[]>([])
  let mode = $state<BackupImportMode>('merge')
  let previewing = $state(false)
  let reviewError = $state('')
  let importing = $state(false)
  let result = $state<BackupImportResult | null>(null)

  const removing = $derived(preview && mode === 'restore' ? removedCount(preview.sections) : 0)
  /** the unchecked sections a checked one requires, each with the section requiring it: the import brings what it needs from them */
  const requiredBy = $derived(
    new Map(
      stats.flatMap((entry) =>
        selected.includes(entry.section) ? entry.requires.filter((required) => !selected.includes(required)).map((required) => [required, entry.section] as const) : []
      )
    )
  )

  const secretsStatus: Record<BackupSecrets, { key: TranslationKey; tint: 'success' | 'warning' | 'info' }> = {
    router_key: { key: 'data.import.secrets_router_key.status', tint: 'success' },
    password: { key: 'data.import.secrets_password.status', tint: 'success' },
    plain: { key: 'data.import.secrets_plain.status', tint: 'warning' },
    none: { key: 'data.import.secrets_none.status', tint: 'info' },
  }

  function pick(files: File[]): void {
    file = files[0] ?? null
    password = ''
    needsPassword = false
    void open()
  }

  /** reads the file: a preview of every section in merge mode */
  async function open(): Promise<void> {
    if (!file || checking) return
    checking = true
    fileError = ''
    try {
      const opened = await api.data.previewImport(file, password, { mode: 'merge' })
      preview = opened
      selected = opened.backup.sections
      mode = 'merge'
      step = 'review'
    } catch (e) {
      switch (errorCode(e)) {
        case 'backup_password_required':
          needsPassword = true
          break
        case 'backup_password_wrong':
          needsPassword = true
          fileError = t('data.import.password_wrong.error')
          break
        case 'backup_key_mismatch':
          fileError = t('data.import.key_mismatch.error')
          break
        default:
          fileError = getErrorMessage(e)
      }
    } finally {
      checking = false
    }
  }

  async function refresh(): Promise<void> {
    if (!file) return
    previewing = true
    reviewError = ''
    try {
      preview = await api.data.previewImport(file, password, { mode, sections: selected })
    } catch (e) {
      reviewError = getErrorMessage(e)
    } finally {
      previewing = false
    }
  }

  function toggle(section: BackupSection, on: boolean): void {
    selected = on ? [...selected, section] : selected.filter((entry) => entry !== section)
    if (selected.length > 0) void refresh()
  }

  function chooseMode(next: string): void {
    mode = next as BackupImportMode
    void refresh()
  }

  async function runImport(): Promise<void> {
    if (!file || importing || selected.length === 0) return
    importing = true
    reviewError = ''
    try {
      result = await api.data.importBackup(file, password, { mode, sections: selected })
      step = 'done'
      onComplete()
    } catch (e) {
      reviewError = getErrorMessage(e)
    } finally {
      importing = false
    }
  }

  function back(): void {
    step = 'file'
    preview = null
    file = null
    password = ''
    needsPassword = false
    fileError = ''
  }

  const stepper = $derived<StepperConfig>({
    current: steps.indexOf(step) + 1,
    total: steps.length,
    labels: [t('data.import.step_file.title'), t('data.import.step_review.title'), t('data.import.step_done.title')],
  })

  const buttons = $derived.by<ModalButton[]>(() => {
    switch (step) {
      case 'file':
        return [{ label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal }]
      case 'review':
        return [
          { label: t('common.actions.back'), buttonStyle: 'neutral', onclick: back, disabled: importing },
          {
            label: removing > 0 ? t('data.import.mode_restore.title') : t('data.import.action'),
            buttonStyle: 'prominent',
            role: removing > 0 ? 'destructive' : undefined,
            onclick: () => void runImport(),
            disabled: selected.length === 0 || previewing || importing,
            loading: importing,
          },
        ]
      case 'done':
        return [{ label: t('common.actions.done'), buttonStyle: 'prominent', onclick: closeModal }]
    }
  })
</script>

<ModalChrome title={t('data.import.title')} {stepper} {buttons} />

<Swap key={step}>
  {#if step === 'file'}
    <Form onsubmit={() => void open()}>
      {#if fileError}
        <Banner tint="danger" text={fileError} />
      {/if}
      {#if checking}
        <ProgressView />
      {:else}
        <FilePicker variant="dropzone" accept=".zip,application/zip" label={file?.name ?? t('data.import.file.label')} onpick={pick} />
      {/if}
      {#if needsPassword}
        <div transition:reveal>
          <Field label={t('data.backup.password.label')} hint={t('data.import.password_required.hint')}>
            <HStack valign="center">
              <TextField id="backup-import-password" bind:value={password} secure />
              <Button buttonStyle="prominent" disabled={!password || checking} loading={checking} onclick={() => void open()}>{t('data.import.unlock.action')}</Button>
            </HStack>
          </Field>
        </div>
      {/if}
    </Form>
  {:else if step === 'review' && preview}
    <Form>
      <Banner tint={secretsStatus[preview.backup.secrets].tint} text={t(secretsStatus[preview.backup.secrets].key)} />
      <Text variant="caption" foregroundStyle="secondary">
        {tx('data.import.source.desc', { version: preview.backup.router_version })}, <RelativeTime date={preview.backup.created_at} />
      </Text>
      {#if reviewError}
        <Banner tint="danger" text={reviewError} />
      {/if}
      <List loading={previewing}>
        {#each preview.backup.sections as section (section)}
          {@const counts = preview.sections.find((entry) => entry.section === section)}
          {@const requiring = requiredBy.get(section)}
          {@const summary = counts && (selected.includes(section) || requiring) ? countsSummary(counts) : undefined}
          <ListRow
            title={sectionTitle(section)}
            subtitle={requiring ? `${tx('data.backup.required.hint', { section: sectionTitle(requiring) })}. ${summary ?? ''}` : summary}
          >
            {#snippet trailing()}
              <Checkbox
                ariaLabel={sectionTitle(section)}
                checked={selected.includes(section) || requiring !== undefined}
                disabled={requiring !== undefined || previewing || importing}
                onchange={(on) => toggle(section, on)}
              />
            {/snippet}
          </ListRow>
        {/each}
      </List>
      {#each preview.warnings as warning, index (index)}
        <Banner tint="warning" text={warningText(warning)} />
      {/each}
      <ChoiceList
        options={[
          { value: 'merge', title: t('data.import.mode_merge.title'), hint: t('data.import.mode_merge.hint') },
          { value: 'restore', title: t('data.import.mode_restore.title'), hint: t('data.import.mode_restore.hint') },
        ]}
        value={mode}
        disabled={previewing || importing}
        ariaLabel={t('data.import.mode_merge.title')}
        onchange={chooseMode}
      />
      {#if removing > 0}
        <div transition:reveal>
          <Banner tint="danger" text={tx('data.import.restore_confirm.desc', { count: removing })} />
        </div>
      {/if}
    </Form>
  {:else if step === 'done' && result}
    <Form>
      {#if result.failure}
        <Banner tint="danger" text={tx('data.import.failed.desc', { item: result.failure.item || sectionTitle(result.failure.section), error: result.failure.error })} />
      {:else}
        <Banner tint="success" text={t('data.import.done.title')} />
      {/if}
      <List>
        {#each result.sections as counts (counts.section)}
          <ListRow title={sectionTitle(counts.section)} subtitle={countsSummary(counts)} />
        {/each}
      </List>
    </Form>
  {/if}
</Swap>
