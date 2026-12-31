<script lang="ts">
  // Batch test button for models: takes new and failed models first, otherwise all eligible ones.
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
      ? t('credentials.testing')
      : plan.mode === 'new_or_failed'
        ? t('models.actions.test_new_or_failed')
        : t('models.actions.test_outdated'),
  )
</script>

<Button
  icon={{ name: checks.testing ? 'stop' : 'network_check', filled: checks.testing }}
  text={label}
  {disabled}
  onclick={() => onrun(checks.testing ? [] : plan.targets)}
/>
