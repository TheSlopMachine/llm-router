<script lang="ts">
  // Body of the Manage repositories modal. Rendered by the shared Modal shell.
  import { Banner, Button, Chip, DeleteButton, Field, HStack, List, ListRow, ModalChrome, Text, TextField, confirmAt } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t, n } from '$lib/i18n.svelte'
  import type { PluginRepo, PluginRepoEntry } from '$lib/types'

  let {
    repos,
    onAdded,
    onRemoved,
    closeModal,
  }: {
    /** read live: the page reloads the files of a repository that was just added */
    repos: () => PluginRepoEntry[]
    onAdded: (repo: PluginRepo) => void
    onRemoved: (id: string) => void
    closeModal: () => void
  } = $props()

  let url = $state('')
  let adding = $state(false)
  let error = $state('')

  async function add(): Promise<void> {
    if (!url.trim() || adding) return
    adding = true
    error = ''
    try {
      onAdded(await api.repos.addRepo(url.trim()))
      url = ''
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      adding = false
    }
  }

  async function remove(entry: PluginRepoEntry, anchor: HTMLElement): Promise<void> {
    error = ''
    try {
      const removed = await confirmAt(anchor, {
        title: t('plugins.repo.remove'),
        body: t('plugins.repo.remove_confirm'),
        confirmLabel: t('common.actions.remove'),
        busyLabel: t('common.actions.removing'),
        run: () => api.repos.remove(entry.repo.id),
      })
      if (removed) onRemoved(entry.repo.id)
    } catch (e) {
      error = getErrorMessage(e)
    }
  }
</script>

<ModalChrome buttons={[{ label: t('common.actions.close'), buttonStyle: 'neutral', onclick: closeModal }]} />

{#if error}
  <Banner tint="danger" text={error} />
{/if}

<Field label={t('plugins.repo.url_label')} hint={t('plugins.repo.url_hint')}>
  <HStack valign="center">
    <TextField bind:value={url} fill="md" placeholder="https://github.com/..." autocomplete="off" onkeydown={(e: KeyboardEvent) => { if (e.key === 'Enter') void add() }} />
    <Button buttonStyle="prominent" icon={{ name: 'add' }} text={t('common.actions.add')} disabled={!url.trim()} loading={adding} onclick={() => void add()} />
  </HStack>
</Field>

<List>
  {#each repos() as entry (entry.repo.id)}
    <ListRow title={entry.repo.title || entry.repo.id} subtitle={entry.repo.description || undefined}>
      {#snippet accessories()}
        {#if entry.repo.builtin}<Chip text={t('plugins.repo.builtin')} tint="neutral" size="sm" />{/if}
        <Chip text={n(entry.files.length, 'units.plugin.one', 'units.plugin.many')} tint="neutral" size="sm" />
      {/snippet}
      {#snippet trailing()}
        {#if !entry.repo.builtin}
          <DeleteButton size="sm" label={t('plugins.repo.remove')} onclick={(e) => void remove(entry, e.currentTarget as HTMLElement)} />
        {/if}
      {/snippet}
      <Text size="xs" mono foregroundStyle="secondary">{entry.repo.url}</Text>
      {#if entry.error}<Text size="sm" tint="danger">{entry.error}</Text>{/if}
    </ListRow>
  {/each}
</List>
