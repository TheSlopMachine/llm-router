<script lang="ts">
  // Modal body for reviewing and approving permission changes during Update all.
  import { Banner, Checkbox, HStack, List, ListRow, ModalChrome, Spacer, Text, VStack } from '@fuckyouryan/fui'
  import PluginPermissionList from '../../../components/domain/PluginPermissionList.svelte'
  import { n, t, tx } from '$lib/i18n.svelte'
  import type { PermissionDiff } from '$lib/plugin-permissions'
  import { describeUpdate } from '$lib/plugin-search'
  import { subsystemIcon } from '$lib/subsystems'
  import type { Plugin, PluginPermissions, PluginUpdate } from '$lib/types'

  export interface BatchPermissionChangeItem {
    plugin: Plugin
    update: PluginUpdate
    permissions: PluginPermissions
    diff: PermissionDiff
  }

  export interface BatchUnchangedItem {
    plugin: Plugin
    update: PluginUpdate
  }

  let {
    unchanged,
    changed,
    onApply,
    closeModal,
  }: {
    unchanged: BatchUnchangedItem[]
    changed: BatchPermissionChangeItem[]
    onApply: (approvedChanged: BatchPermissionChangeItem[]) => Promise<void>
    closeModal: () => void
  } = $props()

  let selectedIds = $state<string[]>([])
  let submitting = $state(false)

  const allSelected = $derived(changed.length > 0 && selectedIds.length === changed.length)
  const totalCount = $derived(unchanged.length + selectedIds.length)

  function togglePlugin(id: string, checked: boolean): void {
    if (checked) {
      if (!selectedIds.includes(id)) selectedIds = [...selectedIds, id]
    } else {
      selectedIds = selectedIds.filter((item) => item !== id)
    }
  }

  function toggleAll(checked: boolean): void {
    selectedIds = checked ? changed.map((item) => item.plugin.id) : []
  }

  async function submit(): Promise<void> {
    if (submitting || totalCount === 0) return
    submitting = true
    try {
      const approved = changed.filter((item) => selectedIds.includes(item.plugin.id))
      closeModal()
      await onApply(approved)
    } finally {
      submitting = false
    }
  }
</script>

<ModalChrome
  buttons={[
    { label: t('common.actions.cancel'), buttonStyle: 'neutral', disabled: submitting, onclick: closeModal },
    {
      label: tx('plugins.update_all.apply', { count: totalCount }),
      buttonStyle: 'prominent',
      loading: submitting,
      disabled: submitting || totalCount === 0,
      onclick: () => void submit(),
    },
  ]}
/>

<VStack spacing="group">
  {#if unchanged.length > 0}
    <Banner
      tint="info"
      text={tx('plugins.update_all.unchanged_summary', { plugins: n(unchanged.length, 'units.plugin.one', 'units.plugin.many') })}
    />
  {/if}

  <HStack valign="center">
    <Text size="sm" foregroundStyle="secondary">{t('plugins.update_all.review.desc')}</Text>
    <Spacer />
    {#if changed.length > 1}
      <Checkbox
        checked={allSelected}
        label={t('plugins.update_all.select_all')}
        disabled={submitting}
        onchange={toggleAll}
      />
    {/if}
  </HStack>

  <List>
    {#each changed as item (item.plugin.id)}
      <ListRow
        title={item.plugin.display_name}
        subtitle={describeUpdate(item.update)}
        image={item.plugin.icon_url || undefined}
        icon={subsystemIcon(item.plugin.subsystems)}
      >
        {#snippet trailing()}
          <Checkbox
            checked={selectedIds.includes(item.plugin.id)}
            ariaLabel={item.plugin.display_name}
            disabled={submitting}
            onchange={(checked) => togglePlugin(item.plugin.id, checked)}
          />
        {/snippet}
        <PluginPermissionList
          hosts={item.permissions.hosts}
          unsafe={item.permissions.unsafe}
          docker={item.permissions.docker}
          libraries={item.permissions.libraries}
          diff={item.diff}
          grouped={false}
        />
      </ListRow>
    {/each}
  </List>
</VStack>
