<script lang="ts">
  // Shared modal body for plugin details and install, update, upload, or version permission approval.
  import { Banner, Button, HStack, Icon, Image, ModalChrome, Text, VStack, Wrap, squircle, type IconName, type ModalButton } from '@fuckyouryan/fui'
  import PluginPermissionList from '../../../components/domain/PluginPermissionList.svelte'
  import { t } from '$lib/i18n.svelte'
  import { pluginPageHref } from '$lib/plugin-pages'
  import type { PermissionDiff } from '$lib/plugin-permissions'
  import { subsystemIcon } from '$lib/subsystems'
  import type { PluginPermissions, SurfacePage } from '$lib/types'

  let {
    permissions = null,
    diff = null,
    warning,
    error,
    description,
    author,
    license,
    source,
    sourceUrl,
    iconUrl,
    subsystems = [],
    pages = [],
    pluginId,
    confirmLabel,
    onConfirm,
    closeModal,
  }: {
    permissions?: PluginPermissions | null
    diff?: PermissionDiff | null
    warning?: string
    error?: string
    description?: string
    author?: string
    license?: string
    source?: string
    sourceUrl?: string
    iconUrl?: string
    subsystems?: string[]
    pages?: SurfacePage[]
    pluginId?: string
    /** omitted in read-only details mode: footer shows only Close */
    confirmLabel?: string
    onConfirm?: () => Promise<boolean>
    closeModal: () => void
  } = $props()

  let busy = $state(false)

  const metaItems = $derived.by(() => {
    const items: Array<{ text: string; title: string }> = []
    if (author) items.push({ text: author, title: t('plugins.author') })
    if (license) items.push({ text: license, title: t('plugins.license') })
    if (source) items.push({ text: source, title: sourceUrl || t('plugins.repository') })
    return items
  })

  const hasIdentity = $derived(Boolean(description || metaItems.length > 0))

  const buttons = $derived<ModalButton[]>(
    confirmLabel && onConfirm
      ? [
          { label: t('common.actions.cancel'), buttonStyle: 'neutral', disabled: busy, onclick: closeModal },
          { label: confirmLabel, buttonStyle: 'prominent', loading: busy, disabled: busy, onclick: () => void submit() },
        ]
      : [{ label: t('common.actions.close'), buttonStyle: 'neutral', onclick: closeModal }],
  )

  async function submit(): Promise<void> {
    if (busy || !onConfirm) return
    busy = true
    try {
      const shouldClose = await onConfirm()
      if (shouldClose) closeModal()
    } finally {
      busy = false
    }
  }

  function openPage(page: SurfacePage): void {
    if (!pluginId) return
    closeModal()
    window.location.hash = pluginPageHref(pluginId, page.id)
  }
</script>

<ModalChrome {buttons} />

<VStack spacing="group" controlSize="sm">
  {#if hasIdentity}
    <HStack spacing="group" valign="center" class="plugin-identity">
      {#if iconUrl}
        <Image
          src={iconUrl}
          width="var(--fui-size-icon-lg)"
          height="var(--fui-size-icon-lg)"
          fit="contain"
          radius="sm"
          fallbackIcon={subsystemIcon(subsystems)}
          style="--fui-icon-size: var(--fui-size-icon-lg); flex: none"
        />
      {:else}
        <span class="plugin-icon-fallback" {@attach squircle()} aria-hidden="true">
          <Icon name={subsystemIcon(subsystems)} size="lg" foregroundStyle="secondary" />
        </span>
      {/if}
      <div class="plugin-identity-text">
        <VStack spacing="tight">
          {#if description}
            <Text size="sm" foregroundStyle="secondary">{description}</Text>
          {/if}
          {#if metaItems.length > 0}
            <Wrap spacing="tight">
              {#each metaItems as item, index (`${item.title}:${item.text}`)}
                {#if index > 0}
                  <Text size="xs" foregroundStyle="tertiary" aria-hidden="true">&middot;</Text>
                {/if}
                <Text size="xs" foregroundStyle="tertiary" title={item.title}>{item.text}</Text>
              {/each}
            </Wrap>
          {/if}
        </VStack>
      </div>
    </HStack>
  {/if}

  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  {#if warning}
    <Banner tint="warning" text={warning} />
  {/if}

  {#if permissions}
    <PluginPermissionList
      hosts={permissions.hosts}
      unsafe={permissions.unsafe}
      docker={permissions.docker}
      libraries={permissions.libraries}
      {diff}
    />
  {/if}

  {#if pluginId && pages.length > 0}
    <VStack spacing="tight">
      <Text size="xs" weight="medium" foregroundStyle="secondary">{t('plugins.views')}</Text>
      <HStack wrap>
        {#each pages as page (page.id)}
          <Button
            buttonStyle="neutral"
            icon={page.icon ? { name: page.icon as IconName } : undefined}
            text={page.title}
            onclick={() => openPage(page)}
          />
        {/each}
      </HStack>
    </VStack>
  {/if}
</VStack>

<style>
  .plugin-identity-text {
    flex: 1 1 0;
    min-width: 0;
  }
  .plugin-icon-fallback {
    display: grid;
    place-items: center;
    flex-shrink: 0;
    width: var(--fui-size-icon-lg);
    height: var(--fui-size-icon-lg);
    border-radius: var(--fui-radius-sm);
    background: var(--fui-elev);
  }
</style>
