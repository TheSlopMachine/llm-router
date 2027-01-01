<script lang="ts">
  // Status cell of a model row: account-scoped or aggregated availability, plus network nodes.
  import { Label, RelativeTime, Text, VStack } from '@fuckyouryan/fui'
  import { failureReason, type ModelChecks } from '$lib/model-checks.svelte'
  import { t, tb, tx, n } from '$lib/i18n.svelte'
  import type { ModelAccountStatus } from '$lib/types'

  let { checks, providerId, name, status, local, nodes }: {
    checks: ModelChecks
    providerId: string
    name: string
    status: ModelAccountStatus
    local: boolean
    nodes: number
  } = $props()

  const showAccountFraction = $derived(
    (status.total_accounts ?? 0) > 1 && (status.available_accounts ?? 0) < (status.total_accounts ?? 0),
  )

  const accountCaption = $derived(
    tx('models.status.accounts_available', {
      available: status.available_accounts ?? 0,
      total: status.total_accounts ?? 0,
    }),
  )

  const breakdownTitle = $derived.by(() => {
    const parts: string[] = []
    if ((status.available_accounts ?? 0) > 0) parts.push(`${status.available_accounts} ${t('credentials.status.healthy')}`)
    if ((status.unavailable_accounts ?? 0) > 0) parts.push(`${status.unavailable_accounts} ${t('models.status.unavailable').toLowerCase()}`)
    if ((status.limited_accounts ?? 0) > 0) parts.push(`${status.limited_accounts} ${t('models.status.limited').toLowerCase()}`)
    return parts.join(' · ')
  })

  function reasonOf(fallback: string): string {
    const text = status.summary ? tb(status.summary) : (status.error || fallback)
    return text
  }

  function fullTitle(text: string): string {
    const details = [text]
    if (status.error && status.error !== text) details.push(status.error)
    if ((status.total_accounts ?? 0) > 1 && breakdownTitle) details.push(breakdownTitle)
    return details.join(' · ')
  }
</script>

{#if checks.isRunning(providerId, name)}
  <Text size="sm" foregroundStyle="secondary">{t('credentials.testing')}</Text>
{:else if status.state === 'healthy'}
  <VStack spacing="tight">
    <Label tint="success" text={`${status.latency_ms ?? 0} ${t('models.status.ms')}`} title={breakdownTitle || undefined} />
    <Text size="xs" foregroundStyle="tertiary" title={breakdownTitle || undefined}>
      {#if status.checked_at}<RelativeTime date={status.checked_at} />{/if}{#if showAccountFraction}{' · '}{accountCaption}{/if}
    </Text>
  </VStack>
{:else if status.state === 'unavailable'}
  {@const label = reasonOf(t('models.status.unavailable'))}
  <VStack spacing="tight">
    <Label tint="danger" text={label} title={fullTitle(label)} />
    <Text size="xs" foregroundStyle="tertiary" title={breakdownTitle || undefined}>
      {#if status.until}{t('meters.opens.label')} <RelativeTime date={status.until} />{:else if status.checked_at}<RelativeTime date={status.checked_at} />{/if}
    </Text>
  </VStack>
{:else if status.state === 'limited'}
  {@const label = reasonOf(t('models.status.limited'))}
  <VStack spacing="tight">
    <Label tint="warning" text={label} title={fullTitle(label)} />
    <Text size="xs" foregroundStyle="tertiary" title={breakdownTitle || undefined}>
      {#if status.until}{t('meters.opens.label')} <RelativeTime date={status.until} />{:else if status.checked_at}<RelativeTime date={status.checked_at} />{/if}
    </Text>
  </VStack>
{:else if status.state === 'skipped'}
  {@const label = reasonOf(t('models.status.skipped'))}
  <VStack spacing="tight">
    <Label icon="remove_circle_outline" tint="neutral" text={label} title={fullTitle(label)} />
    {#if status.checked_at}
      <Text size="xs" foregroundStyle="tertiary"><RelativeTime date={status.checked_at} /></Text>
    {/if}
  </VStack>
{:else if status.state === 'failed'}
  {@const label = failureReason({ ok: false, latency_ms: status.latency_ms ?? 0, error: status.error, summary: status.summary, code: status.code })}
  <VStack spacing="tight">
    <Label tint="danger" text={label} title={fullTitle(label)} />
    {#if status.checked_at}
      <Text size="xs" foregroundStyle="tertiary"><RelativeTime date={status.checked_at} /></Text>
    {/if}
  </VStack>
{:else if nodes === 0}
  <VStack spacing="tight">
    <Text size="sm" foregroundStyle="tertiary">—</Text>
    {#if showAccountFraction && ((status.unavailable_accounts ?? 0) > 0 || (status.limited_accounts ?? 0) > 0)}
      <Text size="xs" foregroundStyle="tertiary" title={breakdownTitle || undefined}>{accountCaption}</Text>
    {/if}
  </VStack>
{/if}
{#if nodes > 0}
  <Text size="xs" foregroundStyle="secondary">{local ? tx('providers.network.runs_here_and', { nodes: n(nodes, 'units.node.one', 'units.node.many') }) : n(nodes, 'units.node.one', 'units.node.many')}</Text>
{/if}
