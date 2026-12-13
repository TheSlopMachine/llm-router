<script lang="ts">
  // The permissions of a plugin: network hosts and, when it needs Docker, its
  // container limits. A diff marks what an update adds, removes, or changes.
  import { Banner, Chip, HStack, Text, VStack } from '@fuckyouryan/fui'
  import { t, tx } from '$lib/i18n.svelte'
  import type { DockerLimitField, PermissionDiff } from '$lib/plugin-permissions'
  import type { DockerDirectives } from '$lib/types'

  let { hosts, unsafe, docker, diff = null }: {
    hosts: string[]
    unsafe: boolean
    docker: DockerDirectives | null
    diff?: PermissionDiff | null
  } = $props()

  function limitChange(field: DockerLimitField) {
    return diff?.dockerDiff?.limitChanges.find((change) => change.field === field) ?? null
  }

  function formatLimit(key: 'plugins.permissions.memory.label' | 'plugins.permissions.cpu.label' | 'plugins.permissions.gpu.label' | 'plugins.permissions.container_limit.label', value: number, field: DockerLimitField): { text: string; changed: boolean } {
    const change = limitChange(field)
    if (change) {
      return {
        text: `${tx(key, { value: change.after })} (${tx('plugins.permissions.was_value', { value: change.before })})`,
        changed: true,
      }
    }
    return { text: tx(key, { value }), changed: false }
  }

  const showDocker = $derived(docker !== null || diff?.dockerStatus === 'removed')
</script>

{#if diff && !diff.hasChanges}
  <Text size="sm" foregroundStyle="secondary">{t('plugins.update.permissions_unchanged')}</Text>
{:else}
  <VStack>
    <VStack spacing="tight">
      <Text tag="h3" size="sm" weight="bold">{t('plugins.permissions.hosts.title')}</Text>
      {#if diff?.unsafeAdded}
        <Banner tint="danger" text={t('plugins.update.this_requests_unrestricted')} />
      {:else if unsafe}
        <div><Chip text={t('plugins.network.unrestricted')} tint="danger" size="sm" /></div>
      {:else}
        {#if diff?.unsafeRemoved}
          <Text size="xs" foregroundStyle="tertiary">- {t('plugins.network.unrestricted')}</Text>
        {/if}
        {#if hosts.length === 0 && (diff?.removed.length ?? 0) === 0}
          <Text size="sm" foregroundStyle="secondary">{t('plugins.network.none')}</Text>
        {:else}
          {#each hosts as host (host)}
            {#if diff?.added.includes(host)}
              <Text size="xs" mono tint="success">+ {host}</Text>
            {:else}
              <Text size="xs" mono foregroundStyle="secondary">{host}</Text>
            {/if}
          {/each}
        {/if}
      {/if}
      {#each diff?.removed ?? [] as host (host)}
        <Text size="xs" mono foregroundStyle="tertiary">- {host}</Text>
      {/each}
    </VStack>

    {#if showDocker}
      <VStack spacing="tight">
        <HStack spacing="tight" valign="center">
          <Text tag="h3" size="sm" weight="bold">{t('plugins.docker.label')}</Text>
          {#if diff?.dockerStatus === 'added'}
            <Chip text={t('plugins.permissions.added.status')} tint="warning" size="sm" />
          {:else if diff?.dockerStatus === 'removed'}
            <Chip text={t('plugins.permissions.removed.status')} tint="neutral" size="sm" />
          {:else if diff?.dockerStatus === 'changed'}
            <Chip text={t('plugins.permissions.changed.status')} tint="warning" size="sm" />
          {/if}
        </HStack>

        {#if diff?.dockerStatus === 'removed'}
          <Text size="sm" foregroundStyle="secondary">{t('plugins.permissions.docker_removed.desc')}</Text>
        {:else if docker}
          {@const memory = formatLimit('plugins.permissions.memory.label', docker.memory_limit_mb, 'memory_limit_mb')}
          {@const cpu = formatLimit('plugins.permissions.cpu.label', docker.cpu_limit, 'cpu_limit')}
          {@const containers = formatLimit('plugins.permissions.container_limit.label', docker.container_limit, 'container_limit')}
          {@const gpu = formatLimit('plugins.permissions.gpu.label', docker.gpu_limit, 'gpu_limit')}
          <Text size="sm" foregroundStyle="secondary">{t('plugins.permissions.docker.desc')}</Text>
          <Text size="sm" tint={memory.changed ? 'warning' : undefined}>{memory.text}</Text>
          <Text size="sm" tint={cpu.changed ? 'warning' : undefined}>{cpu.text}</Text>
          <Text size="sm" tint={containers.changed ? 'warning' : undefined}>{containers.text}</Text>
          {#if docker.gpu_limit > 0 || gpu.changed}
            <Text size="sm" tint={gpu.changed ? 'warning' : undefined}>{gpu.text}</Text>
          {/if}
          {#each diff?.dockerDiff?.addedImages ?? [] as image (image)}
            <Text size="xs" mono tint="success">+ {image}</Text>
          {/each}
          {#each diff?.dockerDiff?.removedImages ?? [] as image (image)}
            <Text size="xs" mono foregroundStyle="tertiary">- {image}</Text>
          {/each}
          {#each diff?.dockerDiff?.addedBuilds ?? [] as build (build)}
            <Text size="xs" mono tint="success">+ {build}</Text>
          {/each}
          {#each diff?.dockerDiff?.changedBuilds ?? [] as build (build)}
            <Text size="xs" mono tint="warning">~ {build}</Text>
          {/each}
          {#each diff?.dockerDiff?.removedBuilds ?? [] as build (build)}
            <Text size="xs" mono foregroundStyle="tertiary">- {build}</Text>
          {/each}
        {/if}
      </VStack>
    {/if}
  </VStack>
{/if}
