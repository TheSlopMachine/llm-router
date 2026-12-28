<script lang="ts">
  // Hosts one plugin view session (docs/PLUGIN-API.md "Views"): opens it, sends events,
  // follows the render stream and runs the effects. Timers run on the server.
  import { onDestroy, onMount } from 'svelte'
  import { Banner, HStack, ModalChrome, ProgressView, VStack, toast, type ModalButton } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import type { ViewEffect, ViewNode, ViewOpenRequest, ViewQuery, ViewRender, ViewRows } from '$lib/types'
  import { isNode, setViewHost, splitFooter } from './pluginview/host'
  import ViewNodes from './pluginview/ViewNodes.svelte'

  let {
    request,
    label = '',
    onClose,
    modalButtons,
  }: {
    request: ViewOpenRequest
    /** Credential label the host collects next to the view. */
    label?: string
    onClose?: () => void
    /** Set when the view fills a modal: the host's own buttons, such as Cancel. The view's
     *  trailing buttons join them in the modal footer. */
    modalButtons?: ModalButton[]
  } = $props()

  let session = ''
  let revision = 0
  let tree = $state.raw<ViewNode[]>([])
  let values = $state<Record<string, unknown>>({})
  let error = $state('')
  let loading = $state(true)
  let busy = $state(false)
  let busyHandle = $state('')
  let reloadCounts = $state<Record<string, number>>({})

  // Edits not sent yet. They travel with the next event, then the render returns them.
  let dirty: Record<string, unknown> = {}
  // Edits of the running event. A render of a timer that arrives meanwhile does not have them.
  let sending: Record<string, unknown> = {}
  let queue: { handle: string; event?: Record<string, unknown> }[] = []
  // A render arrives twice, as the answer and on the stream. Its effects run once.
  const effectRevisions = new Set<number>()
  let stream: EventSource | null = null
  let destroyed = false
  const debounces = new Map<string, ReturnType<typeof setTimeout>>()

  function walk(nodes: ViewNode[], visit: (node: ViewNode) => void): void {
    for (const node of nodes) {
      visit(node)
      walk((node.children ?? []).filter(isNode), visit)
      walk(node.actions ?? [], visit)
    }
  }

  function applyEffects(effects: ViewEffect[]): void {
    for (const effect of effects) {
      switch (effect.kind) {
        case 'toast': {
          const text = effect.text ?? ''
          if (effect.tint === 'danger') toast.error(text)
          else if (effect.tint === 'warning') toast.warning(text)
          else if (effect.tint === 'success') toast.success(text)
          else toast.info(text)
          break
        }
        case 'open':
          window.open(effect.url, '_blank', 'noopener,noreferrer')
          break
        case 'reload': {
          const key = effect.table ?? ''
          reloadCounts = { ...reloadCounts, [key]: (reloadCounts[key] ?? 0) + 1 }
          break
        }
        case 'close':
          // The server has closed the session already.
          session = ''
          onClose?.()
          break
        default:
          error = `unknown view effect ${effect.kind}`
      }
    }
  }

  function syncValues(): void {
    const next: Record<string, unknown> = {}
    walk(tree, (node) => {
      if (!node.bind) return
      if (node.value !== undefined) next[node.bind] = node.value
      // The server never echoes secret values back, so keep what the user typed
      // while the secret node stays in the tree instead of wiping other secret fields.
      else if (node.type === 'secret' && values[node.bind] !== undefined) next[node.bind] = values[node.bind]
    })
    values = { ...next, ...sending, ...dirty }
  }

  function applyRender(render: ViewRender): void {
    session = render.session
    if (render.crashed) {
      // A crash keeps the last tree.
      error = render.error ?? ''
      return
    }
    if (render.revision > revision) {
      revision = render.revision
      error = render.error ?? ''
      tree = render.tree
      syncValues()
    }
    if (render.effects.length > 0 && !effectRevisions.has(render.revision)) {
      effectRevisions.add(render.revision)
      applyEffects(render.effects)
    }
  }

  function enqueue(handle: string, event?: Record<string, unknown>): void {
    if (destroyed || !session) return
    // Every event carries all unsent values, so one queued values-only event is enough.
    if (handle === '' && queue.some((queued) => queued.handle === '')) return
    queue.push({ handle, event })
    if (!busy) void drain()
  }

  async function drain(): Promise<void> {
    busy = true
    try {
      while (queue.length > 0 && !destroyed) {
        const next = queue.shift()!
        busyHandle = next.handle
        sending = dirty
        dirty = {}
        try {
          const render = await api.views.event(session, {
            revision,
            handle: next.handle,
            values: sending,
            event: next.event,
            label: label || undefined,
          })
          if (destroyed) return
          sending = {}
          applyRender(render)
          syncValues()
        } catch (e) {
          if (destroyed) return
          dirty = { ...sending, ...dirty }
          sending = {}
          error = getErrorMessage(e)
        }
      }
    } finally {
      busy = false
      busyHandle = ''
    }
  }

  function edit(node: ViewNode, value: unknown, debounce = false): void {
    const bind = node.bind
    if (!bind) return
    values = { ...values, [bind]: value }
    dirty = { ...dirty, [bind]: value }
    // Without on_change the value goes alone (empty handle), so the view renders with it.
    const handle = node.on_change ?? ''
    const event = handle === '' ? undefined : node.type === 'search' ? { query: value } : { value }
    const pending = debounces.get(bind)
    if (pending) clearTimeout(pending)
    if (!debounce) {
      enqueue(handle, event)
      return
    }
    debounces.set(
      bind,
      setTimeout(() => {
        debounces.delete(bind)
        enqueue(handle, event)
      }, 300),
    )
  }

  setViewHost({
    get busy() {
      return busy
    },
    get busyHandle() {
      return busyHandle
    },
    value: (bind: string) => values[bind],
    edit,
    send: enqueue,
    rows: (query: ViewQuery): Promise<ViewRows> => api.views.data(session, query),
    reloads: (key: string) => reloadCounts[key] ?? 0,
  })

  // The trailing buttons of the tree go to the modal footer, or to a right-aligned row at the
  // end of a panel (docs/PLUGIN-API.md "Widget catalog").
  const layout = $derived(splitFooter(tree))

  const footer = $derived<ModalButton[]>(
    layout.footer.map((node) => ({
      label: node.text ?? '',
      buttonStyle: node.style === 'primary' ? 'prominent' : node.style === 'plain' ? 'text' : 'neutral',
      role: node.tint === 'danger' ? 'destructive' : undefined,
      disabled: busy || node.disabled === true,
      loading: busy && node.busy === true && busyHandle === node.on_click,
      onclick: () => {
        if (node.on_click) enqueue(node.on_click)
      },
    })),
  )

  function parseFrame<T>(message: Event): T | null {
    try {
      return JSON.parse((message as MessageEvent<string>).data) as T
    } catch (e) {
      error = getErrorMessage(e)
      return null
    }
  }

  function openStream(sessionId: string): void {
    const source = new EventSource(api.views.streamUrl(sessionId))
    source.addEventListener('render', (message) => {
      const render = destroyed ? null : parseFrame<ViewRender>(message)
      if (render) applyRender(render)
    })
    source.addEventListener('closed', () => {
      source.close()
      stream = null
      session = ''
      if (!destroyed) onClose?.()
    })
    stream = source
  }

  onMount(async () => {
    try {
      const render = await api.views.open(request)
      if (destroyed) {
        void api.views.close(render.session).catch(() => {})
        return
      }
      applyRender(render)
      openStream(render.session)
    } catch (e) {
      if (!destroyed) error = getErrorMessage(e)
    } finally {
      if (!destroyed) loading = false
    }
  })

  onDestroy(() => {
    destroyed = true
    for (const pending of debounces.values()) clearTimeout(pending)
    debounces.clear()
    stream?.close()
    if (session) void api.views.close(session).catch(() => {})
  })
</script>

{#if modalButtons}
  <ModalChrome buttons={[...modalButtons, ...footer]} />
{/if}

{#if loading}
  <ProgressView />
{:else}
  <VStack spacing="default">
    {#if error}
      <Banner tint="danger" text={error} />
    {/if}
    <ViewNodes nodes={layout.body} />
    {#if !modalButtons && layout.footer.length > 0}
      <HStack halign="end">
        <ViewNodes nodes={layout.footer} />
      </HStack>
    {/if}
  </VStack>
{/if}
