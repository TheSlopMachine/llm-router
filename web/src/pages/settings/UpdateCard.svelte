<script lang="ts">
  // The update card of the settings page: the running version, the latest one and Update. A
  // confirmed update switches to the update page, which waits for the router to come back.
  import { onMount } from 'svelte'
  import { Banner, Button, Card, Chip, List, ListRow, Text, confirmAt, toast } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t, tx } from '$lib/i18n.svelte'
  import { blockHint, outcomeText, showUpdatePage } from '$lib/update'
  import type { UpdateStarted, UpdateStatus } from '$lib/types'

  let { initialStatus, initialError = '' }: {
    initialStatus?: UpdateStatus | null
    initialError?: string
  } = $props()

  let status = $derived<UpdateStatus | null>(initialStatus ?? null)
  let error = $derived(initialError)

  const hint = $derived(status ? blockHint(status) : '')
  const failed = $derived(status && !status.pending && status.last?.outcome === 'failed' ? status.last : null)
  const updatable = $derived(!!status && status.available && !status.blocked && !status.pending)
  const subtitle = $derived(
    !status ? ''
      : status.pending ? t('settings.update.running.status')
      : status.available ? tx('settings.update.available.status', { version: status.latest })
      : status.latest_error ? ''
      : status.blocked === 'development' ? tx('settings.update.latest.status', { version: status.latest })
      : t('settings.update.up_to_date.status'),
  )

  onMount(() => {
    if (initialStatus === undefined && !initialError) void load()
  })

  async function load(): Promise<void> {
    error = ''
    try {
      status = await api.update.status()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function update(anchor: HTMLElement): Promise<void> {
    if (!status) return
    let started: UpdateStarted | null = null
    try {
      await confirmAt(anchor, {
        title: tx('settings.update.confirm.title', { version: status.latest }),
        body: t('settings.update.confirm.desc'),
        confirmLabel: t('common.actions.update'),
        run: async () => {
          started = await api.update.start()
        },
      })
      if (started) showUpdatePage(started)
    } catch (e) {
      toast.error(getErrorMessage(e))
      await load()
    }
  }
</script>

{#snippet updateAction()}
  <Button
    buttonStyle="prominent"
    text={t('common.actions.update')}
    loading={status?.pending}
    disabled={!updatable}
    onclick={(e: MouseEvent) => void update(e.currentTarget as HTMLElement)}
  />
{/snippet}
<Card title={t('settings.update.title')} footer={updateAction}>
  {#if error}
    <Banner tint="danger" text={error} />
  {:else if status}
    {#if failed}
      <Banner tint="danger" text={outcomeText(failed, status.manager)} />
    {/if}
    {#if status.latest_error}
      <Banner tint="warning" text={tx('settings.update.check_failed.error', { error: status.latest_error })} />
    {/if}
    <List>
      <ListRow title={tx('settings.update.version.label', { version: status.current })} {subtitle}>
        {#snippet accessories()}
          {#if status?.manager}<Chip text={status.manager} />{/if}
        {/snippet}
        {#if hint}
          <Text size="sm" foregroundStyle="secondary">{hint}</Text>
        {/if}
      </ListRow>
    </List>
  {/if}
</Card>
