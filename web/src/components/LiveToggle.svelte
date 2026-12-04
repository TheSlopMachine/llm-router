<script lang="ts">
  import { Button } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'

  let {
    live,
    disabled = false,
    iconOnly = false,
    onchange,
  }: {
    live: boolean
    /** true when live updates cannot run, e.g. the range has a fixed end */
    disabled?: boolean
    iconOnly?: boolean
    onchange: (next: boolean) => void
  } = $props()

  const label = $derived(live ? t('metrics.live.action') : t('metrics.live.paused.action'))
</script>

<Button
  buttonStyle={live ? 'prominent' : 'neutral'}
  icon={{ name: live ? 'sensors' : 'pause' }}
  text={iconOnly ? undefined : label}
  title={iconOnly ? label : undefined}
  ariaLabel={iconOnly ? label : undefined}
  {disabled}
  onclick={() => onchange(!live)}
/>
