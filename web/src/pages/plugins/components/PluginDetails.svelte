<script lang="ts">
  import { Banner, Button, HStack, Text, VStack, modal, type IconName } from '@fuckyouryan/fui'
  import PluginPermissionList from '../../../components/domain/PluginPermissionList.svelte'
  import PluginView from '../../../components/domain/PluginView.svelte'
  import { t } from '$lib/i18n.svelte'
  import { describeCompatibility, type PluginRow } from '$lib/plugin-search'
  import type { SurfacePage } from '$lib/types'

  let { row }: { row: PluginRow } = $props()

  const source = $derived(row.repo ? (row.repo.title || row.repo.id) : row.plugin?.origin.manual ? t('plugins.installed_manually') : '')

  function openPage(pluginId: string, page: SurfacePage): void {
    modal.open({
      title: page.title,
      content: PluginView,
      severity: 'low',
      size: 'lg',
      props: {
        request: { slot: 'plugin_page', plugin_id: pluginId, page: page.id, view: page.view },
        onClose: () => modal.close(),
        modalButtons: [{ label: t('common.actions.close'), buttonStyle: 'text', role: 'cancel', onclick: () => modal.close() }],
      },
    })
  }
</script>

{#snippet fact(label: string, value: string, mono = false)}
  <VStack spacing="tight">
    <Text size="xs" weight="medium" foregroundStyle="secondary">{label}</Text>
    <Text size="sm" {mono}>{value}</Text>
  </VStack>
{/snippet}

<VStack controlSize="sm">
  <Text weight="medium" size="md">{row.name}</Text>
  {#if row.incompatible && row.incompatibleDetail}
    <Banner tint="danger" text={describeCompatibility(row.incompatibleDetail)} />
  {:else if row.file?.error}
    <Banner tint="danger" text={row.file.error} />
  {/if}
  {#if row.description}<Text size="sm" foregroundStyle="secondary">{row.description}</Text>{/if}
  {#if row.author}{@render fact(t('plugins.author'), row.author)}{/if}
  {#if row.license}{@render fact(t('plugins.license'), row.license)}{/if}
  {#if source}{@render fact(t('plugins.repository'), source)}{/if}
  {#if row.repo}{@render fact(t('plugins.repo.url'), row.repo.url, true)}{/if}
  {#if row.permissions}
    <Text weight="medium" size="md">{t('plugins.permissions_requested')}</Text>
    <PluginPermissionList hosts={row.permissions.hosts} unsafe={row.permissions.unsafe} docker={row.permissions.docker} libraries={row.permissions.libraries} />
  {/if}
  {#if row.plugin && row.plugin.pages.length > 0}
    {@const plugin = row.plugin}
    <Text weight="medium" size="md">{t('plugins.views')}</Text>
    <HStack wrap>
      {#each plugin.pages as page (page.id)}
        <Button
          buttonStyle="neutral"
          icon={page.icon ? { name: page.icon as IconName } : undefined}
          text={page.title}
          onclick={() => openPage(plugin.id, page)}
        />
      {/each}
    </HStack>
  {/if}
</VStack>
