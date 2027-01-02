<script lang="ts">
  // Body of the Plugin settings modal (auto-update and repositories). Rendered by the shared Modal shell.
  import { onMount } from 'svelte'
  import { Banner, Button, Chip, DeleteButton, Field, HStack, List, ListRow, ModalChrome, RelativeTime, Text, TextField, Toggle, confirmAt } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t, n } from '$lib/i18n.svelte'
  import type { PluginRepo, PluginRepoEntry } from '$lib/types'

  let {
    repos,
    onAdded,
    onRemoved,
    onSynced,
    closeModal,
  }: {
    /** read live: the page reloads the files of a repository that was just added */
    repos: () => PluginRepoEntry[]
    onAdded: (repo: PluginRepo) => void
    onRemoved: (id: string) => void
    onSynced: () => void
    closeModal: () => void
  } = $props()

  let url = $state('')
  let adding = $state(false)
  let syncingIds = $state<string[]>([])
  let error = $state('')
  let autoUpdate = $state(false)
  let autoUpdateLoaded = $state(false)
  let savingAutoUpdate = $state(false)

  onMount(async () => {
    try {
      autoUpdate = (await api.config.get()).plugins_auto_update === true
      autoUpdateLoaded = true
    } catch (e) {
      error = getErrorMessage(e)
    }
  })

  async function saveAutoUpdate(plugins_auto_update: boolean): Promise<void> {
    if (savingAutoUpdate) return
    const previous = autoUpdate
    autoUpdate = plugins_auto_update
    savingAutoUpdate = true
    error = ''
    try {
      await api.config.update({ ...(await api.config.get()), plugins_auto_update })
    } catch (e) {
      autoUpdate = previous
      error = getErrorMessage(e)
    } finally {
      savingAutoUpdate = false
    }
  }

  async function syncRepo(id: string): Promise<void> {
    if (syncingIds.includes(id)) return
    syncingIds = [...syncingIds, id]
    error = ''
    try {
      await api.repos.sync(id)
      onSynced()
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      syncingIds = syncingIds.filter((item) => item !== id)
    }
  }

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

<Toggle
  checked={autoUpdate}
  label={t('plugins.auto_update.label')}
  disabled={!autoUpdateLoaded || savingAutoUpdate}
  onchange={(checked) => void saveAutoUpdate(checked)}
/>

<Field label={t('plugins.repo.url_label')} hint={t('plugins.repo.url_hint')}>
  <HStack valign="center">
    <TextField bind:value={url} fill="md" placeholder="https://github.com/..." autocomplete="off" onsubmit={() => void add()} />
    <Button buttonStyle="prominent" icon={{ name: 'add' }} text={t('common.actions.add')} disabled={!url.trim()} loading={adding} onclick={() => void add()} />
  </HStack>
</Field>

<List>
  {#each repos() as entry (entry.repo.id)}
    <ListRow title={entry.repo.title || entry.repo.id} subtitle={entry.repo.description || undefined}>
      {#snippet accessories()}
        {#if entry.repo.builtin}<Chip text={t('plugins.repo.builtin')} tint="neutral" size="sm" />{/if}
        <Chip text={entry.repo.kind === 'git' ? t('plugins.repo.kind_git') : t('plugins.repo.kind_index')} tint="neutral" size="sm" />
        <Chip text={n(entry.files.length, 'units.plugin.one', 'units.plugin.many')} tint="neutral" size="sm" />
      {/snippet}
      {#snippet trailing()}
        <Button
          buttonStyle="neutral"
          size="sm"
          icon={{ name: 'sync' }}
          title={t('plugins.repo.sync')}
          ariaLabel={t('plugins.repo.sync')}
          loading={syncingIds.includes(entry.repo.id)}
          disabled={syncingIds.includes(entry.repo.id)}
          onclick={() => void syncRepo(entry.repo.id)}
        />
        {#if !entry.repo.builtin}
          <DeleteButton size="sm" label={t('plugins.repo.remove')} onclick={(e) => void remove(entry, e.currentTarget as HTMLElement)} />
        {/if}
      {/snippet}
      <Text size="xs" mono foregroundStyle="secondary">{entry.repo.url}</Text>
      {#if entry.repo.synced_at}
        <Text size="xs" foregroundStyle="secondary">{t('plugins.repo.synced')}: <RelativeTime date={entry.repo.synced_at} /></Text>
      {/if}
      {#if entry.error}<Text size="sm" tint="danger">{entry.error}</Text>{/if}
    </ListRow>
  {/each}
</List>
