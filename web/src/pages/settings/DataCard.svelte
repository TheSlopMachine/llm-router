<script lang="ts">
  // The data card of the settings page: one row per section with its record count. Import and
  // Export open their wizards, a clearable row deletes its records.
  import { Card, Chip, DeleteButton, List, ListRow, confirmAt, modal, toast, type HeaderAction } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'
  import type { BackupSection, SectionStats } from '$lib/types'
  import { sectionTitle } from './backup'
  import ExportWizard from './ExportWizard.svelte'
  import ImportWizard from './ImportWizard.svelte'

  let { stats, onchanged }: { stats: SectionStats[]; onchanged: () => Promise<void> } = $props()

  function openExport(): void {
    modal.open({ title: t('data.export.title'), size: 'md', content: ExportWizard, props: { stats } })
  }

  function openImport(): void {
    modal.open({ title: t('data.import.title'), size: 'md', content: ImportWizard, props: { stats, onComplete: () => void onchanged() } })
  }

  async function clear(section: BackupSection, anchor: HTMLElement): Promise<void> {
    try {
      const cleared = await confirmAt(anchor, {
        title: sectionTitle(section),
        body: t('data.clear.desc'),
        confirmLabel: t('data.clear.action'),
        run: () => api.data.clearSection(section),
      })
      if (!cleared) return
      toast.success(t('data.clear.success'))
    } catch (e) {
      toast.error(getErrorMessage(e))
    }
    await onchanged()
  }

  const actions = $derived<HeaderAction[]>([
    { id: 'import', text: t('data.import.action'), icon: 'upload', onclick: openImport },
    { id: 'export', text: t('data.export.action'), icon: 'download', buttonStyle: 'prominent', onclick: openExport },
  ])
</script>

<Card title={t('data.title')} {actions}>
  <List>
    {#each stats as entry (entry.section)}
      <ListRow title={sectionTitle(entry.section)}>
        {#snippet accessories()}<Chip text={String(entry.count)} />{/snippet}
        {#snippet trailing()}
          {#if entry.clearable}
            <DeleteButton label={t('data.clear.action')} disabled={entry.count === 0} onclick={(e) => void clear(entry.section, e.currentTarget as HTMLElement)} />
          {/if}
        {/snippet}
      </ListRow>
    {/each}
  </List>
</Card>
