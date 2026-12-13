<script lang="ts">
  import { Banner, Text, VStack } from '@fuckyouryan/fui'
  import PluginPermissionList from '../../../components/domain/PluginPermissionList.svelte'
  import { t } from '$lib/i18n.svelte'
  import { describeCompatibility, type PluginRow } from '$lib/plugin-search'

  let { row }: { row: PluginRow } = $props()

  const source = $derived(row.repo ? (row.repo.title || row.repo.id) : row.plugin?.origin.manual ? t('plugins.installed_manually') : '')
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
    <Banner tint="warning" text={describeCompatibility(row.incompatibleDetail)} />
  {/if}
  {#if row.description}<Text size="sm" foregroundStyle="secondary">{row.description}</Text>{/if}
  {#if row.author}{@render fact(t('plugins.author'), row.author)}{/if}
  {#if row.license}{@render fact(t('plugins.license'), row.license)}{/if}
  {#if source}{@render fact(t('plugins.repository'), source)}{/if}
  {#if row.repo}{@render fact(t('plugins.repo.url'), row.repo.url, true)}{/if}
  {#if row.permissions}
    <Text weight="medium" size="md">{t('plugins.permissions_requested')}</Text>
    <PluginPermissionList hosts={row.permissions.allow_hosts} unsafe={row.permissions.unsafe} docker={row.permissions.docker} />
  {/if}
</VStack>
