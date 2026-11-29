<script lang="ts">
  // The data card of the settings page: one row per section with its record count. Import and
  // Export open their wizards, a clearable row deletes its records, the footer clears them all.
  import { Button, Card, Chip, DeleteButton, List, ListRow, confirmAt, modal, toast, type HeaderAction } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'
  import type { BackupSection, SectionStats } from '$lib/types'
  import { sectionTitle } from './backup'
  import ExportWizard from './ExportWizard.svelte'
  import ImportWizard from './ImportWizard.svelte'

  let { stats, onchanged }: { stats: SectionStats[]; onchanged: () => Promise<void> } = $props()

  const clearable = $derived(stats.filter((entry) => entry.clearable && entry.count > 0))
  let clearingAll = $state(false)

  function openExport(): void {
    modal.open({ title: t('data.export.title'), size: 'md', content: ExportWizard, props: { stats } })
  }

  function openImport(): void {
    modal.open({ title: t('data.import.title'), size: 'md', content: ImportWizard, props: { onComplete: () => void onchanged() } })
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

  async function clearAll(): Promise<void> {
    if (clearingAll) return
    const confirmed = await modal.confirm({
      title: t('data.clear_all.action'),
      message: t('data.clear_all.desc'),
      confirmText: t('data.clear.action'),
      confirmRole: 'destructive',
    })
    if (!confirmed) return
    clearingAll = true
    try {
      for (const entry of clearable) await api.data.clearSection(entry.section)
      toast.success(t('data.clear.success'))
    } catch (e) {
      // a failed step leaves the earlier sections cleared: refresh anyway
      toast.error(getErrorMessage(e))
    } finally {
      clearingAll = false
    }
    await onchanged()
  }

  const actions = $derived<HeaderAction[]>([
    { id: 'import', text: t('data.import.action'), icon: 'upload', onclick: openImport },
    { id: 'export', text: t('data.export.action'), icon: 'download', buttonStyle: 'prominent', onclick: openExport },
  ])
</script>

{#snippet clearAllAction()}
  <Button tint="danger" icon={{ name: 'delete' }} disabled={clearable.length === 0 || clearingAll} loading={clearingAll} onclick={() => void clearAll()}>
    {t('data.clear_all.action')}
  </Button>
{/snippet}

<Card title={t('data.title')} {actions} footer={clearAllAction}>
  <List>
    {#each stats as entry (entry.section)}
      <ListRow title={sectionTitle(entry.section)}>
        {#snippet accessories()}<Chip text={String(entry.count)} />{/snippet}
        {#snippet trailing()}
          {#if entry.clearable}
            <DeleteButton label={t('data.clear.action')} disabled={entry.count === 0 || clearingAll} onclick={(e) => void clear(entry.section, e.currentTarget as HTMLElement)} />
          {/if}
        {/snippet}
      </ListRow>
    {/each}
  </List>
</Card>
