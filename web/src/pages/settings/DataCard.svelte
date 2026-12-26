<script lang="ts">
  // Settings Data card: full backup import/export, orphaned credentials from removed plugins,
  // and rebuildable cache cleanup.
  import { onMount } from 'svelte'
  import { Banner, Button, Card, DeleteButton, Field, Form, HStack, RelativeTime, Table, Text, confirmAt, modal, toast, type TableColumn } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t, tx } from '$lib/i18n.svelte'
  import type { OrphanCredential, SectionStats } from '$lib/types'
  import ExportWizard from './ExportWizard.svelte'
  import ImportWizard from './ImportWizard.svelte'

  let { initialStats, initialOrphans, initialError = '' }: {
    initialStats?: SectionStats[] | null
    initialOrphans?: OrphanCredential[]
    initialError?: string
  } = $props()

  let stats = $derived<SectionStats[] | null>(initialStats ?? null)
  let orphans = $derived<OrphanCredential[]>(initialOrphans ?? [])
  let loading = $derived(initialStats === undefined && !initialError)
  let error = $derived(initialError)

  const orphanColumns = $derived<TableColumn[]>([
    { key: 'provider', title: t('data.orphans.credentials.provider.label'), width: '1fr', priority: 1 },
    { key: 'label', title: t('data.orphans.credentials.label.label'), width: '1fr', priority: 1 },
    { key: 'last_used', title: t('data.orphans.credentials.last_used.label'), width: '140px', priority: 2 },
    { key: 'actions', contentWidth: 'var(--fui-ctl-tile-sm)', align: 'right', priority: 1 },
  ])

  onMount(() => {
    if (initialStats === undefined && !initialError) void load()
  })

  async function load(): Promise<void> {
    error = ''
    try {
      const [nextStats, nextOrphans] = await Promise.all([api.data.stats(), api.data.listOrphanCredentials()])
      stats = nextStats
      orphans = nextOrphans
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      loading = false
    }
  }

  function openExport(): void {
    modal.open({ title: t('data.export.title'), size: 'md', content: ExportWizard, props: { stats: stats ?? [] } })
  }

  function openImport(): void {
    modal.open({ title: t('data.import.title'), size: 'md', content: ImportWizard, props: { onComplete: () => void load() } })
  }

  async function deleteOrphan(orphan: OrphanCredential, anchor: HTMLElement): Promise<void> {
    try {
      const deleted = await confirmAt(anchor, {
        title: t('data.orphans.credentials.delete.title'),
        body: tx('data.orphans.credentials.delete.desc', { label: orphan.label || orphan.id, provider: orphan.provider_id }),
        confirmLabel: t('common.actions.delete'),
        run: () => api.data.deleteOrphanCredential(orphan.id),
      })
      if (!deleted) return
      toast.success(t('data.orphans.credentials.deleted'))
      await load()
    } catch (e) {
      toast.error(getErrorMessage(e))
    }
  }

  async function clearCache(anchor: HTMLElement): Promise<void> {
    try {
      const cleared = await confirmAt(anchor, {
        title: t('data.cache.clear.action'),
        body: t('data.cache.clear.desc'),
        confirmLabel: t('data.cache.clear.action'),
        run: () => api.data.clearCache(),
      })
      if (!cleared) return
      toast.success(t('data.cache.clear.success'))
    } catch (e) {
      toast.error(getErrorMessage(e))
    }
  }
</script>

<Card title={t('data.title')}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <Form>
    <Field label={t('data.backup.title')}>
      <HStack>
        <Button buttonStyle="neutral" icon={{ name: 'upload' }} text={t('data.import.action')} onclick={openImport} />
        <Button buttonStyle="prominent" icon={{ name: 'download' }} text={t('data.export.action')} onclick={openExport} disabled={loading} />
      </HStack>
    </Field>

    {#if orphans.length > 0}
      <Field label={t('data.orphans.title')}>
        <Table lazy maxHeight="260px" columns={orphanColumns} rows={orphans} rowKey={(row: OrphanCredential) => row.id}>
          {#snippet cell({ column, row })}
            {#if column.key === 'provider'}
              <Text mono size="sm">{row.provider_id}</Text>
            {:else if column.key === 'label'}
              <Text size="sm">{row.label || row.id}</Text>
            {:else if column.key === 'last_used'}
              <Text size="sm" foregroundStyle="secondary">
                {#if row.last_used_at}
                  <RelativeTime date={row.last_used_at} />
                {:else}
                  {t('data.orphans.credentials.never.label')}
                {/if}
              </Text>
            {:else}
              <DeleteButton label={t('common.actions.delete')} onclick={(e) => void deleteOrphan(row, e.currentTarget as HTMLElement)} />
            {/if}
          {/snippet}
        </Table>
      </Field>
    {/if}

    <Field label={t('data.cache.title')}>
      <HStack>
        <Button buttonStyle="neutral" role="destructive" icon={{ name: 'delete' }} text={t('data.cache.clear.action')} onclick={(e) => void clearCache(e.currentTarget as HTMLElement)} />
      </HStack>
    </Field>
  </Form>
</Card>
