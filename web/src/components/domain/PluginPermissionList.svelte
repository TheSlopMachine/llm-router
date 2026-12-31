<script lang="ts">
  // Flat informational summary of a plugin's permissions: small icon + heading,
  // followed on the next line by compact plain text with no chips or containers.
  import { HStack, Icon, Text, VStack } from '@fuckyouryan/fui'
  import { n, t, tx } from '$lib/i18n.svelte'
  import { formatMemoryLimit, groupHostsByDomain, parseLibraryApproval, type HostGroup } from '$lib/plugin-permissions'
  import type { PluginDockerManifest } from '$lib/types'

  let {
    hosts,
    unsafe,
    docker,
    libraries = {},
  }: {
    hosts: string[]
    unsafe: boolean
    docker: PluginDockerManifest | null
    /** library id to approval string (`<version> <digest> <origin>`) or version range */
    libraries?: Record<string, string>
  } = $props()

  const libraryIds = $derived(Object.keys(libraries).sort())
  const hostGroups = $derived(groupHostsByDomain(hosts))

  function groupTooltip(group: HostGroup): string {
    return group.hosts.length === 1 && group.hosts[0] === group.domain ? '' : group.hosts.join('\n')
  }

  function dockerSummary(manifest: PluginDockerManifest): string {
    const memoryKey = manifest.limits.configurable === true ? 'plugins.permissions.memory_floor.label' : 'plugins.permissions.memory.label'
    const cpuKey = manifest.limits.configurable === true ? 'plugins.permissions.cpu_floor.label' : 'plugins.permissions.cpu.label'
    const parts = [
      tx(memoryKey, { value: formatMemoryLimit(manifest.limits.memory_bytes) }),
      tx(cpuKey, { value: String(manifest.limits.cpu) }),
      n(manifest.limits.containers, 'units.container.one', 'units.container.many'),
    ]
    if (manifest.limits.gpus > 0) {
      parts.push(tx('plugins.permissions.gpu.label', { value: String(manifest.limits.gpus) }))
    }
    return parts.join(', ')
  }

  function libraryLabel(id: string, raw: string): string {
    const parsed = parseLibraryApproval(raw)
    return `${id} ${parsed ? `v${parsed.version}` : raw}`
  }
</script>

<VStack spacing="default">
  <VStack spacing="tight">
    <HStack spacing="tight" valign="center">
      <Icon name="public" size="sm" foregroundStyle="secondary" />
      <Text size="xs" weight="medium">{t('plugins.permissions.hosts.title')}</Text>
    </HStack>
    {#if unsafe}
      <Text size="xs" tint="danger">{t('plugins.network.unrestricted')}</Text>
    {:else if hostGroups.length === 0}
      <Text size="xs" foregroundStyle="secondary">{t('plugins.network.none')}</Text>
    {:else}
      <Text size="xs" mono foregroundStyle="secondary">
        {#each hostGroups as group, index (group.domain)}{#if index > 0}{', '}{/if}<span title={groupTooltip(group)}>{group.domain}</span>{/each}
      </Text>
    {/if}
  </VStack>

  {#if docker}
    <VStack spacing="tight">
      <HStack spacing="tight" valign="center">
        <Icon name="deployed_code" size="sm" foregroundStyle="secondary" />
        <Text size="xs" weight="medium">{t('plugins.docker.label')}</Text>
      </HStack>
      <Text size="xs" foregroundStyle="secondary">{dockerSummary(docker)}</Text>
    </VStack>
  {/if}

  {#if libraryIds.length > 0}
    <VStack spacing="tight">
      <HStack spacing="tight" valign="center">
        <Icon name="layers" size="sm" foregroundStyle="secondary" />
        <Text size="xs" weight="medium">{t('plugins.permissions.libraries.title')}</Text>
      </HStack>
      <Text size="xs" mono foregroundStyle="secondary">
        {#each libraryIds as id, index (id)}{#if index > 0}{', '}{/if}<span title={libraries[id]}>{libraryLabel(id, libraries[id])}</span>{/each}
      </Text>
    </VStack>
  {/if}
</VStack>
