<script lang="ts">
  // Hosts one plugin view session (docs/PLUGIN-API.md "Views"): opens it, sends events,
  // follows the render stream and runs the client side of timers and effects.
  import { onDestroy, onMount } from 'svelte'
  import { Banner, HStack, ModalChrome, ProgressView, VStack, toast, type ModalButton } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { errorCode, getErrorMessage } from '$lib/errors'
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
  let queue: { handle: string; event?: Record<string, unknown>; timer: boolean }[] = []
  let stream: EventSource | null = null
  let destroyed = false
  const debounces = new Map<string, ReturnType<typeof setTimeout>>()

  type Timer = { signature: string; handle: string; stop: () => void }
  const timers = new Map<string, Timer>()

  function walk(nodes: ViewNode[], path: string, visit: (node: ViewNode, id: string) => void): void {
    nodes.forEach((node, index) => {
      const id = node.key ? `${path}/${node.key}` : `${path}/${node.type}${index}`
      visit(node, id)
      walk((node.children ?? []).filter(isNode), id, visit)
      walk(node.actions ?? [], `${id}:actions`, visit)
    })
  }

  // A timer keeps its schedule while its node stays with the same settings. Handles change
  // with every render, so the timer reads the latest one when it fires.
  function syncTimers(nodes: ViewNode[]): void {
    const seen = new Set<string>()
    walk(nodes, '', (node, id) => {
      if (node.visible === false) return
      let signature = ''
      let handle = ''
      if (node.type === 'interval' && node.on_tick && typeof node.every_ms === 'number') {
        signature = `interval:${node.every_ms}`
        handle = node.on_tick
      } else if (node.type === 'timeout' && node.on_fire) {
        signature = `timeout:${node.after_ms ?? ''}:${node.at ?? ''}`
        handle = node.on_fire
      } else {
        return
      }
      seen.add(id)
      const existing = timers.get(id)
      if (existing && existing.signature === signature) {
        existing.handle = handle
        return
      }
      existing?.stop()
      const timer: Timer = { signature, handle, stop: () => {} }
      if (node.type === 'interval') {
        const every = node.every_ms as number
        const interval = setInterval(() => enqueue(timer.handle, undefined, true), every)
        timer.stop = () => clearInterval(interval)
        if (node.immediate) enqueue(handle, undefined, true)
      } else {
        const delay = typeof node.after_ms === 'number' ? node.after_ms : typeof node.at === 'number' ? node.at * 1000 - Date.now() : 0
        const timeout = setTimeout(() => enqueue(timer.handle, undefined, false), Math.max(0, delay))
        timer.stop = () => clearTimeout(timeout)
      }
      timers.set(id, timer)
    })
    for (const [id, timer] of timers) {
      if (!seen.has(id)) {
        timer.stop()
        timers.delete(id)
      }
    }
  }

  function stopTimers(): void {
    for (const timer of timers.values()) timer.stop()
    timers.clear()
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
          onClose?.()
          break
        default:
          error = `unknown view effect ${effect.kind}`
      }
    }
  }

  function applyRender(render: ViewRender): void {
    session = render.session
    revision = render.revision
    error = render.error ?? ''
    tree = render.tree
    const next: Record<string, unknown> = {}
    walk(render.tree, '', (node) => {
      if (node.bind && node.value !== undefined) next[node.bind] = node.value
    })
    values = { ...next, ...dirty }
    syncTimers(render.tree)
    applyEffects(render.effects)
  }

  function enqueue(handle: string, event: Record<string, unknown> | undefined, timer: boolean): void {
    if (destroyed || !session) return
    // A tick that comes due while an action runs is skipped (contract "No overlap").
    if (timer && busy) return
    // Every event carries all unsent values, so one queued values-only event is enough.
    if (handle === '' && queue.some((queued) => queued.handle === '')) return
    queue.push({ handle, event, timer })
    if (!busy) void drain()
  }

  async function drain(): Promise<void> {
    busy = true
    try {
      while (queue.length > 0 && !destroyed) {
        const next = queue.shift()!
        busyHandle = next.handle
        const sent = dirty
        dirty = {}
        try {
          const render = await api.views.event(session, {
            revision,
            handle: next.handle,
            values: sent,
            event: next.event,
            label: label || undefined,
          })
          if (!destroyed) applyRender(render)
        } catch (e) {
          if (destroyed) return
          dirty = { ...sent, ...dirty }
          if (next.timer && errorCode(e) === 'view_busy') continue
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
      enqueue(handle, event, false)
      return
    }
    debounces.set(
      bind,
      setTimeout(() => {
        debounces.delete(bind)
        enqueue(handle, event, false)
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
    send: (handle: string, event?: Record<string, unknown>) => enqueue(handle, event, false),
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
        if (node.on_click) enqueue(node.on_click, undefined, false)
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
    source.addEventListener('effects', (message) => {
      const effects = destroyed ? null : parseFrame<ViewEffect[]>(message)
      if (effects) applyEffects(effects)
    })
    source.addEventListener('closed', () => {
      source.close()
      stream = null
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
    stopTimers()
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
      <HStack spacing="tight" halign="end">
        <ViewNodes nodes={layout.footer} />
      </HStack>
    {/if}
  </VStack>
{/if}
