<script lang="ts">
  import { Toggle } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'

  let {
    disabled,
    busy = false,
    locked = false,
    onchange
  }: {
    disabled: boolean
    busy?: boolean
    locked?: boolean
    /** resolves false when the plugin keeps its state */
    onchange: (enabled: boolean) => Promise<boolean>
  } = $props()

  // The switch flips on click; a refused change puts it back to the stored state.
  let enabled = $derived(!disabled)

  async function toggle(next: boolean): Promise<void> {
    if (!(await onchange(next))) enabled = !disabled
  }
</script>

<Toggle bind:checked={enabled} disabled={busy || locked} ariaLabel={t('plugins.toggle_active')} onchange={(next) => void toggle(next)} />
