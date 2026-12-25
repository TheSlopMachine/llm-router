<script lang="ts" module>
  export type LogColumn = 'level' | 'time' | 'message' | 'attributes'
</script>

<script lang="ts">
  import { Text, ZStack } from '@fuckyouryan/fui'
  import { severityName, severityTint } from '$lib/events'
  import type { EventEntry } from '$lib/types'

  let { column, entry, formatTime }: {
    column: LogColumn
    entry: EventEntry
    formatTime: (timestamp: string) => string
  } = $props()

  const summary = $derived(
    entry.keys.map((pair) => (pair.value === null ? pair.key : `${pair.key}=${pair.value}`)).join(' '),
  )
</script>

{#if column === 'level'}
  <ZStack
    width="var(--fui-ctl-tile-sm)"
    height="var(--fui-ctl-tile-sm)"
    radius="xs"
    background={severityTint(entry.severity)}
    role="img"
    aria-label={severityName(entry.severity)}
    title={severityName(entry.severity)}
  />
{:else if column === 'time'}
  <Text size="xs" mono foregroundStyle="secondary" lineLimit={1}>{formatTime(entry.timestamp)}</Text>
{:else if column === 'message'}
  <Text size="sm" lineLimit={1}>{entry.message}</Text>
{:else}
  <Text size="xs" mono foregroundStyle="tertiary" lineLimit={1} title={summary}>{summary}</Text>
{/if}
