<script lang="ts">
  // Status cell of a model row: the last check, and the network nodes that offer the model.
  import { Label, RelativeTime, Text, VStack } from '@fuckyouryan/fui'
  import { failureReason, type ModelChecks } from '$lib/model-checks.svelte'
  import { t, tx, n } from '$lib/i18n.svelte'

  let { checks, providerId, name, local, nodes }: {
    checks: ModelChecks
    providerId: string
    name: string
    local: boolean
    nodes: number
  } = $props()

  const check = $derived(checks.record(providerId, name))
</script>

{#if checks.isRunning(providerId, name)}
  <Text size="sm" foregroundStyle="secondary">{t('credentials.testing')}</Text>
{:else if check}
  <VStack spacing="tight">
    {#if check.result.ok}
      <Label tint="success" text={`${check.result.latency_ms} ${t('models.status.ms')}`} />
    {:else}
      <Label tint="danger" text={failureReason(check.result)} title={failureReason(check.result)} />
    {/if}
    <Text size="xs" foregroundStyle="tertiary"><RelativeTime date={check.at} /></Text>
  </VStack>
{:else if nodes === 0}
  <Text size="sm" foregroundStyle="tertiary">—</Text>
{/if}
{#if nodes > 0}
  <Text size="xs" foregroundStyle="secondary">{local ? tx('providers.network.runs_here_and', { nodes: n(nodes, 'units.node.one', 'units.node.many') }) : n(nodes, 'units.node.one', 'units.node.many')}</Text>
{/if}
