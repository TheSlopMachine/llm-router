<script lang="ts">
  // Tests one model; the icon shows its current status.
  import { Button, type IconName } from '@fuckyouryan/fui'
  import type { ModelChecks } from '$lib/model-checks.svelte'
  import { t } from '$lib/i18n.svelte'
  import type { ModelAccountStatus } from '$lib/types'

  let { checks, providerId, name, status, onclick }: {
    checks: ModelChecks
    providerId: string
    name: string
    status: ModelAccountStatus
    onclick: () => void
  } = $props()

  const running = $derived(checks.isRunning(providerId, name))
  const shown = $derived.by((): { icon: IconName; title: string } => {
    if (running) return { icon: 'progress_activity', title: t('credentials.testing') }
    if (status.state === 'unchecked') return { icon: 'network_check', title: t('models.actions.test') }
    if (status.state === 'healthy') return { icon: 'check_circle', title: `OK · ${status.latency_ms ?? 0}ms` }
    if (status.state === 'skipped') return { icon: 'remove_circle_outline', title: status.error || status.summary || t('models.status.skipped') }
    return { icon: 'error', title: status.error || status.summary || t('common.state.failed') }
  })
</script>

<Button icon={{ name: shown.icon }} title={shown.title} ariaLabel={shown.title} disabled={running} {onclick} />
