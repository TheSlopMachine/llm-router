<script lang="ts">
  // The update page: it waits while the router stops, updates and starts again. Requests fail
  // while the router is down; the page keeps asking until the result of this update arrives.
  // App imports it with the login page, so nothing loads from the router while it is down.
  import { onMount } from 'svelte'
  import { Banner, Button, Label, ProgressView, Swap, Text, VStack } from '@fuckyouryan/fui'
  import { api } from '../lib/api'
  import { getErrorMessage } from '../lib/errors'
  import { t } from '../lib/i18n.svelte'
  import { outcomeText, resultSince, routerDown } from '../lib/update'
  import type { UpdateResult, UpdateStarted } from '../lib/types'

  let { started, ondone }: { started: UpdateStarted; ondone: () => void } = $props()

  /** How often the page asks for the result. */
  const pollInterval = 2000
  /**
   * How long a running server may report pending=false with no new result before
   * the page stops waiting. Covers the brief gap between server start and the
   * updater writing result.json without hanging until deadline if the updater
   * died or the server was restarted manually.
   */
  const missingResultGrace = 10_000

  let result = $state<UpdateResult | null>(null)
  let manager = $state('')
  /** A failed request to a running router. Polling goes on. */
  let error = $state('')
  /** The update ended without reporting a result. */
  let expired = $state(false)

  const stage = $derived(result ? result.outcome : expired ? 'expired' : 'running')

  onMount(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    let stopped = false
    let missingResultSince: number | null = null
    const deadline = Date.parse(started.deadline)
    async function poll(): Promise<void> {
      try {
        const status = await api.update.status()
        manager = status.manager
        result = resultSince(status, started.requested)
        error = ''
        if (!result) {
          if (status.pending) missingResultSince = null
          else if (missingResultSince === null) missingResultSince = Date.now()
        }
      } catch (e) {
        if (routerDown(e)) missingResultSince = null
        else error = getErrorMessage(e)
      }
      if (result || stopped) return
      const now = Date.now()
      if (now >= deadline || (missingResultSince !== null && now - missingResultSince >= missingResultGrace)) {
        expired = true
        return
      }
      timer = setTimeout(poll, pollInterval)
    }
    void poll()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  })
</script>

<div class="update-page">
  <VStack spacing="section" width="full" maxWidth="var(--app-auth-max-w)" halign="center">
    <Text tag="h1" size="2xl" weight="medium">llm-router</Text>
    <Swap key={stage}>
      {#if result}
        <VStack halign="center">
          {#if result.outcome === 'failed'}
            <Banner tint="danger" text={outcomeText(result, manager)} />
          {:else}
            <Label tint={result.outcome === 'updated' ? 'success' : 'info'} size="md" text={outcomeText(result, manager)} />
          {/if}
          <Button buttonStyle="prominent" text={t('settings.update.open_dashboard.action')} onclick={ondone} />
        </VStack>
      {:else if expired}
        <VStack halign="center">
          <Banner tint="danger" text={t('settings.update.no_result.error')} />
          <Button buttonStyle="prominent" text={t('settings.update.open_dashboard.action')} onclick={ondone} />
        </VStack>
      {:else}
        <VStack halign="center">
          <ProgressView label={t('settings.update.running.status')} />
          {#if error}
            <Banner tint="danger" text={error} />
          {/if}
        </VStack>
      {/if}
    </Swap>
  </VStack>
</div>

<style>
  .update-page {
    min-height: 100vh;
    min-height: 100dvh;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: var(--fui-spacing-section);
    background: var(--fui-color-background);
  }
</style>
