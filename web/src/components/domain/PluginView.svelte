<script lang="ts">
  // Hosts one plugin view session (docs/PLUGIN-API.md "Views"): opens it, sends events,
  // follows the render stream and runs the effects. Timers run on the server.
  import { onDestroy, onMount } from 'svelte'
  import { Banner, HStack, ModalChrome, ProgressView, VStack, modal, toast, type ModalButton, type ModalSize, type StepperConfig } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t, tx } from '$lib/i18n.svelte'
  import { viewport } from '$lib/viewport.svelte'
  import type { ViewEffect, ViewNode, ViewOpenRequest, ViewQuery, ViewRender, ViewRows } from '$lib/types'
  import { extractHeader, extractModal, isNode, setViewHost, splitFooter, treeHasGrow, treeHasModal, type ViewHost } from './pluginview/host'
  import { acceptList, acceptsFile, isAbortError, parseSize, stripUploadSecrets, treeHasUpload } from './pluginview/upload'
  import PluginModal from './pluginview/PluginModal.svelte'
  import ViewNodes from './pluginview/ViewNodes.svelte'

  let {
    request,
    label = '',
    onClose,
    modalButtons,
    liftHeader = false,
    onHeader,
    onNavigate,
    onGrowChange,
    parentHref = '',
  }: {
    request: ViewOpenRequest
    /** Credential label the host collects next to the view. */
    label?: string
    onClose?: () => void
    /** Set when the view fills a modal: the host's own buttons, such as Cancel. The view's
     *  trailing buttons join them in the modal footer. */
    modalButtons?: ModalButton[]
    /** Page hosts lift ui.header into the Scaffold bar. */
    liftHeader?: boolean
    onHeader?: (header: ViewNode | null) => void
    onNavigate?: (page: string, params: Record<string, string>) => void
    /** Reports when the rendered view contains a growing region for desktop vertical fill. */
    onGrowChange?: (grow: boolean) => void
    /** Page hosts go here when the view closes. */
    parentHref?: string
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
  let uploadBusy = $state(false)
  let uploadName = $state('')
  let uploadRatio = $state(0)
  // Action and crash banners stay until the next user action. Interval renders
  // arrive every couple of seconds and would otherwise wipe them.
  let holdError = false
  let uploadBind = ''
  let uploadCancelled = false
  let abortUpload: (() => void) | null = null
  // A per-file on_complete can drop the upload widget from the next tree. Keep
  // the last tree that still has it until the batch ends.
  let deferredRender: ViewRender | null = null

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
          if (parentHref) window.location.hash = parentHref
          else onClose?.()
          break
        case 'navigate': {
          const page = effect.page ?? ''
          if (!page || !onNavigate) {
            showError(`unknown view effect ${effect.kind}`)
            break
          }
          onNavigate(page, effect.params ?? {})
          break
        }
        default:
          showError(`unknown view effect ${effect.kind}`)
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

  function showError(message: string): void {
    error = message
    modalState.error = pluginModalOpen ? message : ''
    holdError = true
  }

  function clearHeldError(): void {
    error = ''
    modalState.error = ''
    holdError = false
  }

  function takeRenderError(render: ViewRender): void {
    const next = render.error ?? ''
    if (next) {
      showError(next)
      return
    }
    if (!holdError) error = ''
  }

  function applyTree(next: ViewNode[]): void {
    stripUploadSecrets(next)
    if (modalButtons && treeHasModal(next)) {
      showError('a credential view cannot open a modal')
      return
    }
    tree = next
    syncValues()
    const pulled = extractModal(next)
    if (liftHeader) onHeader?.(extractHeader(pulled.body).header)
    syncPluginModal(pulled.modal)
  }

  function applyRender(render: ViewRender): void {
    session = render.session
    if (render.crashed) {
      // A crash keeps the last tree.
      takeRenderError(render)
      return
    }
    if (render.revision > revision) {
      revision = render.revision
      takeRenderError(render)
      stripUploadSecrets(render.tree)
      if (uploadBusy && uploadBind && !treeHasUpload(render.tree, uploadBind)) {
        deferredRender = render
      } else {
        deferredRender = null
        applyTree(render.tree)
      }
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
    clearHeldError()
    queue.push({ handle, event })
    if (!busy) void drain()
  }

  async function drain(): Promise<void> {
    busy = true
    modalState.busy = true
    try {
      while (queue.length > 0 && !destroyed) {
        const next = queue.shift()!
        busyHandle = next.handle
        modalState.busyHandle = next.handle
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
          showError(getErrorMessage(e))
        }
      }
    } finally {
      busy = false
      busyHandle = ''
      modalState.busy = false
      modalState.busyHandle = ''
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

  const viewHost: ViewHost = {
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
    get uploadBusy() {
      return uploadBusy
    },
    get uploadName() {
      return uploadName
    },
    get uploadRatio() {
      return uploadRatio
    },
    startUpload,
    cancelUpload,
  }
  setViewHost(viewHost)

  const extracted = $derived(extractModal(tree))
  const headed = $derived(liftHeader ? extractHeader(extracted.body) : { body: extracted.body, header: null })
  const modalState = $state({
    title: '',
    subtitle: '',
    stepper: null as StepperConfig | null,
    error: '',
    nodes: [] as ViewNode[],
    busy: false,
    busyHandle: '',
  })
  let pluginModalOpen = $state(false)
  let closingModalFromTree = false
  let currentModalOnClose = ''

  function modalSize(value: string | undefined): ModalSize {
    return value === 'sm' || value === 'lg' || value === 'xl' ? value : 'md'
  }

  function modalStepper(value: ViewNode['stepper']): StepperConfig | null {
    if (!value || !Array.isArray(value.labels) || value.labels.length === 0) return null
    return { current: value.current, total: value.labels.length, labels: value.labels }
  }

  function syncPluginModal(node: ViewNode | null): void {
    modalState.title = node?.title ?? ''
    modalState.subtitle = node?.subtitle ?? ''
    modalState.stepper = modalStepper(node?.stepper)
    modalState.nodes = (node?.children ?? []).filter(isNode)
    modalState.busy = busy
    modalState.busyHandle = busyHandle
    currentModalOnClose = node?.on_close ?? ''
    if (node && !pluginModalOpen) {
      pluginModalOpen = true
      modalState.error = error
      modal.open({
        title: modalState.title,
        subtitle: modalState.subtitle || undefined,
        stepper: modalState.stepper,
        size: modalSize(node.size),
        severity: 'low',
        content: PluginModal,
        props: { host: viewHost, state: modalState },
        onClose: () => {
          pluginModalOpen = false
          modalState.error = ''
          if (closingModalFromTree) return
          if (currentModalOnClose) enqueue(currentModalOnClose)
        },
      })
      return
    }
    if (!node && pluginModalOpen) {
      closingModalFromTree = true
      modal.close()
      pluginModalOpen = false
      modalState.error = ''
      closingModalFromTree = false
    }
  }

  function cancelUpload(): void {
    uploadCancelled = true
    abortUpload?.()
  }

  async function startUpload(node: ViewNode, files: File[]): Promise<void> {
    const bind = node.bind
    if (!bind || files.length === 0 || uploadBusy || !session) return
    clearHeldError()
    const accept = acceptList(node.accept)
    const maximum = parseSize(node.max_size)
    for (const file of files) {
      if (accept && !acceptsFile(accept, file)) {
        showError(t('plugins.view.upload.not_allowed.error'))
        return
      }
      if (maximum !== null && file.size > maximum) {
        showError(tx('plugins.view.upload.too_large.error', { size: String(node.max_size) }))
        return
      }
    }
    uploadBusy = true
    uploadBind = bind
    uploadCancelled = false
    try {
      // on_complete runs once per file on the server. Keep this loop on the
      // session host so a tree change after file 1 cannot drop the rest.
      for (const file of files) {
        if (uploadCancelled || destroyed) break
        uploadName = file.name
        uploadRatio = 0
        const job = api.views.upload(session, bind, revision, file, (ratio) => {
          uploadRatio = ratio
        })
        abortUpload = job.abort
        const render = await job.promise
        abortUpload = null
        if (destroyed) return
        applyRender(render)
      }
    } catch (e) {
      if (!destroyed && !uploadCancelled && !isAbortError(e)) showError(getErrorMessage(e))
    } finally {
      abortUpload = null
      uploadBusy = false
      uploadBind = ''
      uploadName = ''
      uploadRatio = 0
      if (deferredRender) {
        const next = deferredRender
        deferredRender = null
        applyTree(next.tree)
      }
    }
  }

  // The trailing buttons of the tree go to the modal footer, or to a right-aligned row at the
  // end of a panel (docs/PLUGIN-API.md "Widget catalog").
  const layout = $derived(splitFooter(headed.body))
  const shouldGrow = $derived(!modalButtons && !viewport.mobile && treeHasGrow(layout.body))

  $effect(() => {
    onGrowChange?.(shouldGrow)
  })

  const footer = $derived<ModalButton[]>(
    layout.footer.map((node) => ({
      label: node.text ?? '',
      buttonStyle: node.style === 'primary' ? 'prominent' : node.style === 'plain' ? 'text' : 'neutral',
      role: node.tint === 'danger' ? 'destructive' : undefined,
      disabled: node.disabled === true || (busy && busyHandle === node.on_click),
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
      showError(getErrorMessage(e))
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
      if (!destroyed) showError(getErrorMessage(e))
    } finally {
      if (!destroyed) loading = false
    }
  })

  export function send(handle: string): void {
    enqueue(handle)
  }

  onDestroy(() => {
    destroyed = true
    cancelUpload()
    for (const pending of debounces.values()) clearTimeout(pending)
    debounces.clear()
    stream?.close()
    if (pluginModalOpen) {
      closingModalFromTree = true
      modal.close()
      pluginModalOpen = false
    }
    if (session) void api.views.close(session).catch(() => {})
  })
</script>

{#if modalButtons}
  <ModalChrome buttons={[...modalButtons, ...footer]} />
{/if}

{#if loading}
  <ProgressView />
{:else}
  <VStack spacing="default" grow={shouldGrow}>
    {#if error && !pluginModalOpen}
      <Banner tint="danger" text={error} />
    {/if}
    <ViewNodes nodes={layout.body} allowGrow={shouldGrow} />
    {#if !modalButtons && layout.footer.length > 0}
      <HStack halign="end">
        <ViewNodes nodes={layout.footer} />
      </HStack>
    {/if}
  </VStack>
{/if}
