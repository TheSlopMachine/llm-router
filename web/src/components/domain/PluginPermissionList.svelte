<script lang="ts">
  // Plugin permissions grouped by category: network, Docker limits, and libraries.
  // A diff marks what an update adds, removes, or changes.
  import type { Snippet } from 'svelte'
  import { Banner, Chip, HStack, Icon, List, Text, VStack, Wrap, squircle, tintWash, type IconName, type Tint } from '@fuckyouryan/fui'
  import { n, t, tx } from '$lib/i18n.svelte'
  import { formatMemoryLimit, groupHostsByDomain, parseLibraryApproval, type DockerLimitField, type HostGroup, type PermissionDiff } from '$lib/plugin-permissions'
  import type { PluginDockerManifest } from '$lib/types'

  let {
    hosts,
    unsafe,
    docker,
    libraries = {},
    diff = null,
    grouped = true,
  }: {
    hosts: string[]
    unsafe: boolean
    docker: PluginDockerManifest | null
    /** library id to approval string (`<version> <digest> <origin>`) or version range */
    libraries?: Record<string, string>
    diff?: PermissionDiff | null
    /** true wraps categories in an elevated List with dividers and icon badges */
    grouped?: boolean
  } = $props()

  function limitChange(field: DockerLimitField) {
    return diff?.dockerDiff?.limitChanges.find((change) => change.field === field) ?? null
  }

  function formatLimitValue(field: DockerLimitField, value: number): string {
    return field === 'memory_bytes' || field === 'shm_bytes' ? formatMemoryLimit(value) : String(value)
  }

  function formatLimit(
    field: DockerLimitField,
    value: number,
    format: (shown: string) => string,
  ): { text: string; changed: boolean } {
    const change = limitChange(field)
    if (change) {
      return {
        text: `${format(formatLimitValue(field, change.after))} (${tx('plugins.permissions.was_value', { value: formatLimitValue(field, change.before) })})`,
        changed: true,
      }
    }
    return { text: format(formatLimitValue(field, value)), changed: false }
  }

  const libraryIds = $derived(Object.keys(libraries).sort())
  const isUnrestricted = $derived(Boolean(diff?.unsafeAdded || unsafe))
  const addedHosts = $derived(diff?.added ?? [])
  const unchangedHosts = $derived(diff ? hosts.filter((host) => !addedHosts.includes(host)) : hosts)
  const hostGroups = $derived(groupHostsByDomain(unchangedHosts))
  const removedHosts = $derived(diff?.removed ?? [])
  const showUnsafeRemoved = $derived(Boolean(diff?.unsafeRemoved))
  const showNetworkRow = $derived(!isUnrestricted || removedHosts.length > 0)
  const showDockerRow = $derived(docker !== null || diff?.dockerStatus === 'removed')
  const showLibrariesRow = $derived(libraryIds.length > 0)
  const hasRows = $derived(showNetworkRow || showDockerRow || showLibrariesRow)
  const dockerTint = $derived<Tint>(
    diff?.dockerStatus === 'added' || diff?.dockerStatus === 'changed' ? 'warning' : 'neutral',
  )

  function groupTooltip(group: HostGroup): string {
    return group.hosts.length === 1 && group.hosts[0] === group.domain ? '' : group.hosts.join('\n')
  }
</script>

{#snippet category(icon: IconName, tint: Tint, title: string, accessory: Snippet | null, body: Snippet)}
  <!-- Outer block keeps List's `.lst > * { display: block }` rule from overriding HStack's flex layout. -->
  <div class="perm-row">
    <HStack spacing={grouped ? 'group' : 'default'} valign="center">
      {#if grouped}
        <span class="perm-badge" style:background={tintWash(tint)} {@attach squircle()} aria-hidden="true">
          <Icon name={icon} size="lg" {tint} />
        </span>
      {:else}
        <span class="perm-glyph" aria-hidden="true">
          <Icon name={icon} size="md" {tint} />
        </span>
      {/if}
      <div class="perm-body">
        <VStack spacing="tight">
          <HStack spacing="tight" valign="center" wrap>
            <Text size="sm" weight="medium">{title}</Text>
            {#if accessory}{@render accessory()}{/if}
          </HStack>
          {@render body()}
        </VStack>
      </div>
    </HStack>
  </div>
{/snippet}

{#snippet dockerStatusChip()}
  {#if diff?.dockerStatus === 'added'}
    <Chip text={t('plugins.permissions.added.status')} tint="warning" size="sm" />
  {:else if diff?.dockerStatus === 'removed'}
    <Chip text={t('plugins.permissions.removed.status')} tint="neutral" size="sm" />
  {:else if diff?.dockerStatus === 'changed'}
    <Chip text={t('plugins.permissions.changed.status')} tint="warning" size="sm" />
  {/if}
{/snippet}

{#snippet rows()}
  {#if showNetworkRow}
    {#snippet networkBody()}
      {#if !isUnrestricted && hosts.length === 0 && removedHosts.length === 0 && !showUnsafeRemoved}
        <Text size="sm" foregroundStyle="secondary">{t('plugins.network.none')}</Text>
      {:else}
        <Wrap spacing="tight">
          {#if !isUnrestricted}
            {#if showUnsafeRemoved}
              <Chip text={`- ${t('plugins.network.unrestricted')}`} size="sm" tint="neutral" class="perm-removed" />
            {/if}
            {#each hostGroups as group (group.domain)}
              <Chip text={group.domain} title={groupTooltip(group)} size="sm" class="perm-mono" />
            {/each}
            {#each addedHosts as host (host)}
              <Chip text={`+ ${host}`} size="sm" tint="success" class="perm-mono" />
            {/each}
          {/if}
          {#each removedHosts as host (host)}
            <Chip text={`- ${host}`} size="sm" tint="neutral" class="perm-mono perm-removed" />
          {/each}
        </Wrap>
      {/if}
    {/snippet}
    {@render category('public', 'accent', t('plugins.permissions.hosts.title'), null, networkBody)}
  {/if}

  {#if showDockerRow}
    {#snippet dockerBody()}
      {#if diff?.dockerStatus === 'removed'}
        <Text size="sm" foregroundStyle="secondary">{t('plugins.permissions.docker_removed.desc')}</Text>
      {:else if docker}
        {@const memoryKey = docker.limits.configurable === true ? 'plugins.permissions.memory_floor.label' : 'plugins.permissions.memory.label'}
        {@const cpuKey = docker.limits.configurable === true ? 'plugins.permissions.cpu_floor.label' : 'plugins.permissions.cpu.label'}
        {@const memory = formatLimit('memory_bytes', docker.limits.memory_bytes, (value) => tx(memoryKey, { value }))}
        {@const cpu = formatLimit('cpu', docker.limits.cpu, (value) => tx(cpuKey, { value }))}
        {@const containers = formatLimit('containers', docker.limits.containers, (value) => n(Number(value), 'units.container.one', 'units.container.many'))}
        {@const gpu = formatLimit('gpus', docker.limits.gpus, (value) => tx('plugins.permissions.gpu.label', { value }))}
        {@const pidsChange = limitChange('pids')}
        {@const shmChange = limitChange('shm_bytes')}
        {@const imageDiffs = Boolean(
          diff?.dockerDiff && (
            diff.dockerDiff.addedImages.length > 0 ||
            diff.dockerDiff.removedImages.length > 0 ||
            diff.dockerDiff.addedBuilds.length > 0 ||
            diff.dockerDiff.changedBuilds.length > 0 ||
            diff.dockerDiff.removedBuilds.length > 0
          )
        )}
        <VStack spacing="tight">
          <Wrap spacing="tight">
            <Chip text={memory.text} size="sm" tint={memory.changed ? 'warning' : undefined} />
            <Chip text={cpu.text} size="sm" tint={cpu.changed ? 'warning' : undefined} />
            <Chip text={containers.text} size="sm" tint={containers.changed ? 'warning' : undefined} />
            {#if docker.limits.gpus > 0 || gpu.changed}
              <Chip text={gpu.text} size="sm" tint={gpu.changed ? 'warning' : undefined} />
            {/if}
            {#if shmChange}
              {@const shm = formatLimit('shm_bytes', docker.limits.shm_bytes, (value) => tx('plugins.permissions.shm.label', { value }))}
              <Chip text={shm.text} size="sm" tint="warning" />
            {/if}
            {#if pidsChange}
              {@const pids = formatLimit('pids', docker.limits.pids, (value) => tx('plugins.permissions.pids.label', { value }))}
              <Chip text={pids.text} size="sm" tint="warning" />
            {/if}
          </Wrap>
          {#if imageDiffs && diff?.dockerDiff}
            <Wrap spacing="tight">
              {#each diff.dockerDiff.addedImages as image (image)}
                <Chip text={`+ ${image}`} size="sm" tint="success" class="perm-mono" />
              {/each}
              {#each diff.dockerDiff.removedImages as image (image)}
                <Chip text={`- ${image}`} size="sm" tint="neutral" class="perm-mono perm-removed" />
              {/each}
              {#each diff.dockerDiff.addedBuilds as build (build)}
                <Chip text={`+ ${build}`} size="sm" tint="success" class="perm-mono" />
              {/each}
              {#each diff.dockerDiff.changedBuilds as build (build)}
                <Chip text={`~ ${build}`} size="sm" tint="warning" class="perm-mono" />
              {/each}
              {#each diff.dockerDiff.removedBuilds as build (build)}
                <Chip text={`- ${build}`} size="sm" tint="neutral" class="perm-mono perm-removed" />
              {/each}
            </Wrap>
          {/if}
        </VStack>
      {/if}
    {/snippet}
    {@render category('deployed_code', dockerTint, t('plugins.docker.label'), dockerStatusChip, dockerBody)}
  {/if}

  {#if showLibrariesRow}
    {#snippet librariesBody()}
      <Wrap spacing="tight">
        {#each libraryIds as id (id)}
          {@const raw = libraries[id]}
          {@const parsed = parseLibraryApproval(raw)}
          {@const changed = Boolean(diff?.librariesChanged.includes(id))}
          <span class="perm-lib" title={raw}>
            <Text size="sm" mono tint={changed ? 'success' : undefined}>{changed ? `+ ${id}` : id}</Text>
            <Text size="xs" foregroundStyle="secondary">{parsed ? `v${parsed.version}` : raw}</Text>
          </span>
        {/each}
      </Wrap>
    {/snippet}
    {@render category('layers', 'neutral', t('plugins.permissions.libraries.title'), null, librariesBody)}
  {/if}
{/snippet}

<div class="perm-list">
  {#if diff && !diff.hasChanges}
    <Text size="sm" foregroundStyle="secondary">{t('plugins.update.permissions_unchanged')}</Text>
  {:else}
    <VStack spacing="default">
      {#if isUnrestricted}
        <Banner
          tint="danger"
          text={diff?.unsafeAdded ? t('plugins.update.this_requests_unrestricted') : t('plugins.network.unrestricted_desc')}
        />
      {/if}
      {#if hasRows}
        {#if grouped}
          <VStack spacing="tight">
            <Text size="xs" weight="medium" foregroundStyle="secondary">{t('plugins.permissions.title')}</Text>
            <List>{@render rows()}</List>
          </VStack>
        {:else}
          <VStack spacing="default">{@render rows()}</VStack>
        {/if}
      {/if}
    </VStack>
  {/if}
</div>

<style>
  .perm-list {
    min-width: 0;
  }
  .perm-badge {
    display: grid;
    place-items: center;
    flex-shrink: 0;
    width: var(--fui-size-icon-lg);
    height: var(--fui-size-icon-lg);
    border-radius: var(--fui-radius-sm);
  }
  .perm-glyph {
    display: grid;
    place-items: center;
    flex-shrink: 0;
  }
  .perm-body {
    flex: 1 1 0;
    min-width: 0;
  }
  .perm-lib {
    display: inline-flex;
    align-items: baseline;
    column-gap: var(--fui-spacing-tight);
    min-width: 0;
    max-width: 100%;
    overflow-wrap: anywhere;
  }
  .perm-list :global(.perm-mono) {
    font-family: var(--fui-font-mono);
  }
  .perm-list :global(.perm-removed) {
    opacity: var(--fui-opacity-dim);
  }
</style>
