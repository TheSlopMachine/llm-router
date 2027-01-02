<script lang="ts">
  // Provider virtual models tab: table of per-endpoint groups with individual toggles.
  import { onMount } from 'svelte'
  import {
    Banner, ContentUnavailable, CopyButton, HStack, RowText, Table, Text, Toggle, VStack, toast,
    type TableColumn,
  } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t, type TranslationKey } from '$lib/i18n.svelte'
  import type { ProviderVMGroup, VirtualModel } from '$lib/types'
  import ModelVisibilityButton from '../../../components/domain/ModelVisibilityButton.svelte'

  let { providerId, initial, initialError = '' }: {
    providerId: string
    initial?: ProviderVMGroup[] | null
    initialError?: string
  } = $props()

  const ENDPOINTS: Record<string, { path: string; hint: TranslationKey }> = {
    chat: { path: '/v1/chat/completions', hint: 'models.endpoints.text_chat' },
    transcription: { path: '/v1/audio/transcriptions', hint: 'models.endpoints.speech_to_text' },
    speech: { path: '/v1/audio/speech', hint: 'models.endpoints.text_to_speech' },
    images: { path: '/v1/images/generations', hint: 'models.endpoints.image_gen' },
    embeddings: { path: '/v1/embeddings', hint: 'models.endpoints.text_embeddings' },
    videos: { path: '/v1/videos', hint: 'models.endpoints.video_gen' },
  }

  const columns: TableColumn[] = [
    { key: 'vm', title: t('virtual.model'), width: '1.4fr', minWidth: 'var(--fui-table-col-xl)', priority: 1 },
    { key: 'endpoint', title: t('providers.models.endpoint'), width: '1.2fr', minWidth: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'toggle', contentWidth: 'var(--fui-ctl-sm) + var(--fui-switch-sm-w) + var(--fui-spacing-default)', align: 'right', priority: 1 },
  ]

  let groups = $derived<ProviderVMGroup[]>(initial ?? [])
  let error = $derived(initialError)
  // Managed records are ensured once per provider view: the toggle needs a record, and sync is
  // idempotent and cache-only.
  let syncEnsured = false

  onMount(() => {
    if (!initial && !initialError) void reload()
  })

  /** reloads the groups; their members follow the provider's model list */
  export async function reload(): Promise<void> {
    error = ''
    try {
      const loaded = await api.providers.virtualModels(providerId)
      if (loaded.some((group) => !group.virtual) && !syncEnsured) {
        syncEnsured = true
        groups = await api.providers.syncVirtualModels(providerId)
      } else {
        groups = loaded
      }
    } catch (e) {
      groups = []
      error = getErrorMessage(e)
    }
  }

  async function toggle(virtualModel: VirtualModel, next: boolean): Promise<void> {
    try {
      await api.virtualModels.update(virtualModel.id, { ...virtualModel, disabled: !next })
      await reload()
    } catch (e) {
      toast.error(getErrorMessage(e))
    }
  }

  async function toggleHidden(virtualModel: VirtualModel, hidden: boolean): Promise<void> {
    try {
      await api.virtualModels.update(virtualModel.id, { ...virtualModel, hidden })
      await reload()
    } catch (e) {
      toast.error(getErrorMessage(e))
    }
  }

  const endpointOf = (group: ProviderVMGroup): { path: string; hint: TranslationKey } =>
    ENDPOINTS[group.endpoint] ?? { path: group.endpoint, hint: group.label as TranslationKey }
</script>

{#snippet virtualToggle(group: ProviderVMGroup)}
  {#if group.virtual}
    {@const virtualModel = group.virtual}
    <HStack valign="center" halign="end">
      <ModelVisibilityButton hidden={Boolean(virtualModel.hidden)} buttonStyle="text" onclick={() => void toggleHidden(virtualModel, !virtualModel.hidden)} />
      <Toggle checked={!virtualModel.disabled} ariaLabel={t('common.labels.enabled')} onchange={(next) => void toggle(virtualModel, next)} />
    </HStack>
  {/if}
{/snippet}

<VStack spacing="section">
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <Table
    {columns}
    rows={groups}
    rowKey={(group) => group.endpoint}
    rowDisabled={(group) => Boolean(group.virtual?.disabled || group.virtual?.hidden)}
  >
    {#snippet cell({ column, row })}
      {@const group = row as ProviderVMGroup}
      {#if column.key === 'vm'}
        {#if group.virtual}
          <RowText title={group.virtual.name}>
            <HStack spacing="tight" valign="center">
              <Text mono size="sm">virtual/{group.virtual.id}</Text>
              <CopyButton bleed iconSize="sm" text={`virtual/${group.virtual.id}`} title={t('models.actions.copy_id')} ariaLabel={t('models.actions.copy_id')} />
            </HStack>
          </RowText>
        {:else}
          <Text foregroundStyle="tertiary">—</Text>
        {/if}
      {:else if column.key === 'endpoint'}
        {@const endpoint = endpointOf(group)}
        <Text size="sm" foregroundStyle="secondary" title={t(endpoint.hint)}>{endpoint.path}</Text>
      {:else}
        {@render virtualToggle(group)}
      {/if}
    {/snippet}
    {#snippet card({ row })}
      {@const group = row as ProviderVMGroup}
      <HStack valign="center">
        <VStack spacing="tight" grow>
          {#if group.virtual}
            <Text variant="value">{group.virtual.name}</Text>
            <Text variant="caption" mono>virtual/{group.virtual.id}</Text>
          {:else}
            <Text foregroundStyle="tertiary">—</Text>
          {/if}
        </VStack>
        {@render virtualToggle(group)}
      </HStack>
      <Text variant="caption">{endpointOf(group).path}</Text>
    {/snippet}
    {#snippet empty()}
      <ContentUnavailable title={t('providers.models.no_endpoint_groups')} />
    {/snippet}
  </Table>
</VStack>
