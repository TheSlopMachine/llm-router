<script lang="ts">
  // Modal body for approving permissions before installing, updating, or uploading one plugin.
  import { Banner, ModalChrome, Text, VStack } from '@fuckyouryan/fui'
  import PluginPermissionList from '../../../components/domain/PluginPermissionList.svelte'
  import { t } from '$lib/i18n.svelte'
  import type { PermissionDiff } from '$lib/plugin-permissions'
  import type { PluginPermissions } from '$lib/types'

  let {
    permissions,
    diff = null,
    warning,
    confirmLabel,
    onConfirm,
    closeModal,
  }: {
    permissions: PluginPermissions
    diff?: PermissionDiff | null
    warning?: string
    confirmLabel: string
    onConfirm: () => Promise<boolean>
    closeModal: () => void
  } = $props()

  let busy = $state(false)

  async function submit(): Promise<void> {
    if (busy) return
    busy = true
    try {
      const shouldClose = await onConfirm()
      if (shouldClose) closeModal()
    } finally {
      busy = false
    }
  }
</script>

<ModalChrome
  buttons={[
    { label: t('common.actions.cancel'), buttonStyle: 'neutral', disabled: busy, onclick: closeModal },
    { label: confirmLabel, buttonStyle: 'prominent', loading: busy, disabled: busy, onclick: () => void submit() },
  ]}
/>

<VStack spacing="group" controlSize="sm">
  {#if warning}
    <Banner tint="warning" text={warning} />
  {/if}
  <Text weight="medium" size="md">{t('plugins.permissions_requested')}</Text>
  <PluginPermissionList hosts={permissions.hosts} unsafe={permissions.unsafe} docker={permissions.docker} libraries={permissions.libraries} {diff} />
</VStack>
