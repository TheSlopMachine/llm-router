<script lang="ts">
  import { onDestroy, onMount } from 'svelte'
  import {
    Banner, ContentUnavailable, Header, ProgressView, VStack, modal,
    type HeaderAction, type IconName,
  } from '@fuckyouryan/fui'
  import PluginView from '../../components/domain/PluginView.svelte'
  import { tintOf } from '../../components/domain/pluginview/host'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'
  import { viewport } from '$lib/viewport.svelte'
  import {
    pluginPageHref,
    settingsHubHref,
    settingsPageHref,
    type PluginPageMatch,
  } from '$lib/plugin-pages'
  import type { Plugin, Provider, ProviderSurface, SurfaceSettingsPage, ViewNode, ViewOpenRequest } from '$lib/types'

  let { match }: { match: PluginPageMatch } = $props()

  let loading = $state(true)
  let error = $state('')
  let missing = $state(false)
  let title = $state('')
  let subtitle = $state('')
  let backLabel = $state('')
  let backHref = $state('')
  let request = $state<ViewOpenRequest | null>(null)
  let header = $state<ViewNode | null>(null)
  let settingsPages = $state<SurfaceSettingsPage[]>([])
  let pluginPages = $state<{ id: string }[]>([])
  let view: { send: (handle: string) => void } | undefined = $state()
  let viewGrow = $state(false)

  const pageTitle = $derived(header?.title || title)
  const pageSubtitle = $derived(header?.subtitle || subtitle)

  function headerActions(): HeaderAction[] {
    if (!header || !header.actions) return []
    return header.actions
      .filter((node) => node.visible !== false)
      .map((node, index) => ({
        id: node.key ? node.key : `action-${index}`,
        text: node.text || node.tooltip || '',
        icon: node.icon as IconName | undefined,
        iconOnly: Boolean(node.icon) && !node.text,
        disabled: node.disabled === true,
        tint: node.tint ? tintOf(node.tint) : undefined,
        onclick: () => {
          const handle = node.on_click
          if (!handle || !view) return
          if (node.confirm) {
            void modal.confirm({
              title: node.confirm,
              confirmRole: node.tint === 'danger' ? 'destructive' : 'default',
            }).then((confirmed) => {
              if (active && confirmed && view) view.send(handle)
            })
            return
          }
          view.send(handle)
        },
      }))
  }

  function navigate(page: string, params: Record<string, string>): void {
    if (match.host === 'settings_page' && match.providerId) {
      const declared = settingsPages.find((item) => item.id === page)
      if (!declared || declared.params.some((name) => !params[name])) {
        error = t('plugins.page.unknown')
        return
      }
      window.location.hash = settingsPageHref(match.providerId, page, declared.params, params)
      return
    }
    if (match.host === 'plugin_page' && match.pluginId) {
      if (!pluginPages.some((item) => item.id === page)) {
        error = t('plugins.page.unknown')
        return
      }
      window.location.hash = pluginPageHref(match.pluginId, page)
    }
  }

  function paramsOf(page: SurfaceSettingsPage, values: string[]): Record<string, string> | null {
    if (values.length !== page.params.length) return null
    const params: Record<string, string> = {}
    for (let index = 0; index < page.params.length; index++) {
      if (!values[index]) return null
      params[page.params[index]] = values[index]
    }
    return params
  }

  let active = true
  onDestroy(() => {
    active = false
  })

  onMount(async () => {
    try {
      if (match.host === 'settings_page' && match.providerId) {
        const [providers, surface] = await Promise.all([
          api.providers.list(),
          api.providers.surface(match.providerId),
        ])
        if (!active) return
        const provider = (providers as Provider[]).find((item) => item.id === match.providerId) || null
        const page = (surface as ProviderSurface).settings_pages.find((item) => item.id === match.pageId)
        if (!provider || !page) {
          missing = true
          return
        }
        const params = paramsOf(page, match.params)
        if (!params) {
          missing = true
          return
        }
        settingsPages = surface.settings_pages
        title = page.title
        subtitle = provider.name
        backLabel = t('settings.title')
        backHref = settingsHubHref(provider.id)
        request = {
          slot: 'settings_page',
          provider_id: provider.id,
          page: page.id,
          view: page.view,
          params,
        }
        return
      }
      if (match.host === 'plugin_page' && match.pluginId) {
        const plugin = await api.plugins.get(match.pluginId) as Plugin
        if (!active) return
        const page = plugin.pages.find((item) => item.id === match.pageId)
        if (!page) {
          missing = true
          return
        }
        pluginPages = plugin.pages
        title = page.title
        subtitle = plugin.display_name
        backLabel = t('plugins.title')
        backHref = '#/plugins'
        request = {
          slot: 'plugin_page',
          plugin_id: plugin.id,
          page: page.id,
          view: page.view,
        }
      }
    } catch (e) {
      if (active) error = getErrorMessage(e)
    } finally {
      if (active) loading = false
    }
  })
</script>

{#if loading}
  <ProgressView />
{:else if missing}
  <ContentUnavailable title={t('plugins.page.unknown')} />
{:else}
  <Header
    title={pageTitle}
    subtitle={pageSubtitle}
    back={{ label: backLabel, href: backHref }}
    actions={headerActions()}
  />
  <VStack grow={viewGrow && !viewport.mobile} minHeight={viewGrow && !viewport.mobile ? 'var(--app-section-min-h)' : undefined}>
    {#if error}
      <Banner tint="danger" text={error} />
    {/if}
    {#if request}
      <PluginView
        bind:this={view}
        {request}
        liftHeader
        parentHref={backHref}
        onHeader={(node) => { header = node }}
        onGrowChange={(next) => { viewGrow = next }}
        onNavigate={navigate}
      />
    {/if}
  </VStack>
{/if}
