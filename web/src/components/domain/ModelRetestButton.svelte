<script lang="ts">
  // Batch re-test button for models: retries failed models first, then outdated ones, skipping
  // models checked within the cooldown window.
  import { Button } from '@fuckyouryan/fui'
  import type { CheckTarget, ModelChecks } from '$lib/model-checks.svelte'
  import { t } from '$lib/i18n.svelte'

  let { checks, targets, onrun }: {
    checks: ModelChecks
    targets: CheckTarget[]
    onrun: (targets: CheckTarget[]) => void
  } = $props()

  const plan = $derived(checks.batchPlan(targets))
  const disabled = $derived(!checks.testing && plan.targets.length === 0)
  const label = $derived(
    checks.testing
      ? t('credentials.testing_click_cancel')
      : plan.mode === 'failed'
        ? t('models.actions.retest_failed')
        : t('models.actions.retest_outdated'),
  )
  const title = $derived(disabled && plan.hasEligible ? t('models.test.recently_checked_hint') : undefined)
</script>

<Button
  icon={{ name: checks.testing ? 'stop' : 'network_check' }}
  text={label}
  {title}
  {disabled}
  onclick={() => onrun(checks.testing ? [] : plan.targets)}
/>
