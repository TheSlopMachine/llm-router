<script lang="ts">
  // Bulk actions over the picked model rows.
  import { Button, SelectionBar } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'

  let { count, allSelected, canSelectAll, busy, testing, onclear, ontoggleall, onenable, ondisable, ontest }: {
    count: number
    /** every visible row is picked */
    allSelected: boolean
    canSelectAll: boolean
    busy: boolean
    testing: boolean
    onclear: () => void
    ontoggleall: () => void
    onenable: () => void
    ondisable: () => void
    /** starts the check of the picked models, or cancels the one that runs */
    ontest: () => void
  } = $props()
</script>

<SelectionBar text={`${t('models.bulk.count')}: ${count}`} {onclear}>
  {#snippet actions()}
    <Button
      icon={{ name: allSelected ? 'deselect' : 'select_all' }}
      text={allSelected ? t('models.bulk.select_none') : t('common.actions.select_all')}
      disabled={!canSelectAll}
      onclick={ontoggleall}
    />
    <Button icon={{ name: 'toggle_on' }} text={t('models.bulk.enable')} disabled={busy} onclick={onenable} />
    <Button icon={{ name: 'toggle_off' }} text={t('models.bulk.disable')} disabled={busy} onclick={ondisable} />
    <Button
      icon={{ name: testing ? 'stop' : 'network_check', filled: testing }}
      text={testing ? t('credentials.testing') : t('models.bulk.test')}
      onclick={ontest}
    />
  {/snippet}
</SelectionBar>
