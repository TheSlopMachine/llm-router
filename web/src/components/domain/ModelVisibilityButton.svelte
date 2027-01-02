<script lang="ts">
  // Toggles whether a model appears in API listings while keeping it routable.
  import { Button } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'

  let { hidden, buttonStyle, onclick }: {
    hidden: boolean
    buttonStyle?: 'text'
    onclick: () => void
  } = $props()

  const label = $derived(hidden ? t('models.actions.show_in_api') : t('models.actions.hide_from_api'))
</script>

<Button
  {buttonStyle}
  icon={{ name: hidden ? 'visibility_off' : 'visibility' }}
  title={label}
  ariaLabel={label}
  {onclick}
/>
