<script lang="ts">
  // What is left of the limits of one credential or of a whole provider: a bar per meter. A meter
  // with several scopes here (one per model) shows the one with the least left.
  import { HStack, LevelBar, RelativeTime, remainingTint, Spacer, Text, VStack } from '@fuckyouryan/fui'
  import { formatCount, formatMoney, formatPercent } from '$lib/format'
  import { t, tx } from '$lib/i18n.svelte'
  import { isBalance, unitTitle } from '$lib/meter'
  import type { MeterScopeState, ProviderMeter } from '$lib/types'

  let { meters, belongs }: {
    meters: ProviderMeter[]
    /** the scopes to show */
    belongs: (state: MeterScopeState) => boolean
  } = $props()

  const share = (state: MeterScopeState): number => (state.exhausted ? 0 : (state.fraction ?? 1))

  const rows = $derived(
    meters
      .filter((meter) => !meter.hidden)
      .flatMap((meter) => {
        const states = meter.scopes.filter(belongs).sort((a, b) => share(a) - share(b))
        return states.length === 0 ? [] : [{ meter, state: states[0] }]
      }),
  )

  function amount(meter: ProviderMeter, state: MeterScopeState): string {
    if (state.remaining !== undefined && meter.unit !== 'percent') {
      const format = (value: number): string => (isBalance(meter) ? formatMoney(value, meter.unit) : formatCount(value))
      const unit = isBalance(meter) ? '' : ` ${unitTitle(meter)}`
      if (state.limit === undefined) return tx('metrics.level.left.hint', { left: format(state.remaining) + unit })
      return state.remaining < 0
        ? tx('metrics.level.over.hint', { amount: format(-state.remaining), limit: format(state.limit) + unit })
        : tx('metrics.level.left_of.hint', { left: format(state.remaining), limit: format(state.limit) + unit })
    }
    if (state.fraction !== undefined) return tx('metrics.level.left.hint', { left: formatPercent(state.fraction * 100) })
    return state.exhausted ? t('meters.exhausted.status') : ''
  }

  const title = (meter: ProviderMeter, state: MeterScopeState): string =>
    [meter.title, state.model ?? state.group, state.exit].filter(Boolean).join(' · ')
</script>

{#if rows.length > 0}
  <VStack>
    {#each rows as { meter, state } (meter.key)}
      <VStack spacing="tight">
        <HStack spacing="tight" valign="center" wrap>
          <Text size="xs" title={meter.description || undefined}>{title(meter, state)}</Text>
          <Spacer />
          <Text size="xs" foregroundStyle={state.exhausted ? undefined : 'secondary'} tint={state.exhausted ? 'danger' : undefined}>
            {amount(meter, state)}{#if state.closed_until && state.closed_until !== state.resets_at}{' · '}{t('meters.opens.label')} <RelativeTime date={state.closed_until} />{:else if state.resets_at}{' · '}{t('meters.resets.label')} <RelativeTime date={state.resets_at} />{/if}
          </Text>
        </HStack>
        {#if state.fraction !== undefined || state.exhausted}
          <LevelBar percent={share(state) * 100} tint={remainingTint(share(state) * 100)} label={`${title(meter, state)}: ${amount(meter, state)}`} />
        {/if}
      </VStack>
    {/each}
  </VStack>
{/if}
