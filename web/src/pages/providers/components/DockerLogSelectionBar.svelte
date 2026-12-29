<script lang="ts">
  // Bulk actions over selected container log lines.
  import { onDestroy } from 'svelte'
  import { Button, SelectionBar, toast } from '@fuckyouryan/fui'
  import { copyText } from '$lib/clipboard'
  import { formatDockerLogsText, type DockerLogLine } from '$lib/docker-logs'
  import { t } from '$lib/i18n.svelte'

  let {
    entries,
    includeTimestamp,
    allSelected,
    canSelectAll,
    onclear,
    ontoggleall,
  }: {
    entries: DockerLogLine[]
    includeTimestamp: boolean
    allSelected: boolean
    canSelectAll: boolean
    onclear: () => void
    ontoggleall: () => void
  } = $props()

  let copied = $state(false)
  let copyTimer: number | undefined

  onDestroy(() => {
    if (copyTimer !== undefined) window.clearTimeout(copyTimer)
  })

  async function copy(): Promise<void> {
    if (entries.length === 0) return
    const text = formatDockerLogsText(entries, includeTimestamp)
    const ok = await copyText(text)
    if (!ok) {
      toast.error(t('fui.copy_failed'))
      return
    }
    copied = true
    if (copyTimer !== undefined) window.clearTimeout(copyTimer)
    copyTimer = window.setTimeout(() => {
      copied = false
    }, 1500)
  }
</script>

<SelectionBar text={`${t('metrics.logs.selected.label')}: ${entries.length}`} {onclear}>
  {#snippet actions()}
    <Button
      icon={{ name: allSelected ? 'deselect' : 'select_all' }}
      text={allSelected ? t('metrics.logs.select_none.action') : t('common.actions.select_all')}
      disabled={!canSelectAll}
      onclick={ontoggleall}
    />
    <Button
      icon={{ name: copied ? 'check' : 'content_copy' }}
      text={copied ? t('common.actions.copied') : t('common.actions.copy')}
      onclick={() => void copy()}
    />
  {/snippet}
</SelectionBar>
