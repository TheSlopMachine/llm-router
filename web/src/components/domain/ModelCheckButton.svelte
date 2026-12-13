<script lang="ts">
  // Tests one model; the icon shows the last check.
  import { Button, type IconName } from '@fuckyouryan/fui'
  import type { ModelChecks } from '$lib/model-checks.svelte'
  import { t } from '$lib/i18n.svelte'

  let { checks, providerId, name, onclick }: {
    checks: ModelChecks
    providerId: string
    name: string
    onclick: () => void
  } = $props()

  const running = $derived(checks.isRunning(providerId, name))
  const shown = $derived.by((): { icon: IconName; title: string } => {
    if (running) return { icon: 'progress_activity', title: t('credentials.testing') }
    const result = checks.record(providerId, name)?.result
    if (!result) return { icon: 'network_check', title: t('models.actions.test') }
    if (result.ok) return { icon: 'check_circle', title: `OK · ${result.latency_ms}ms` }
    return { icon: 'error', title: result.error ?? t('common.state.failed') }
  })
</script>

<Button icon={{ name: shown.icon }} title={shown.title} ariaLabel={shown.title} disabled={running} {onclick} />
