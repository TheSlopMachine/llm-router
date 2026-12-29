<script lang="ts">
  // Body of a plugin ui.modal. Trailing buttons lift into ModalChrome, same as credential views.
  import { Banner, ModalChrome, VStack, type ModalButton, type StepperConfig } from '@fuckyouryan/fui'
  import { t } from '$lib/i18n.svelte'
  import type { ViewNode } from '$lib/types'
  import { setViewHost, splitFooter, type ViewHost } from './host'
  import ViewNodes from './ViewNodes.svelte'

  let {
    host,
    state,
  }: {
    host: ViewHost
    state: {
      title: string
      subtitle: string
      stepper: StepperConfig | null
      error: string
      nodes: ViewNode[]
      busy: boolean
      busyHandle: string
    }
  } = $props()

  setViewHost({
    get busy() {
      return host.busy
    },
    get busyHandle() {
      return host.busyHandle
    },
    value: (bind) => host.value(bind),
    edit: (node, value, debounce) => host.edit(node, value, debounce),
    send: (handle, event) => host.send(handle, event),
    rows: (query) => host.rows(query),
    reloads: (key) => host.reloads(key),
    get uploadBusy() {
      return host.uploadBusy
    },
    get uploadBind() {
      return host.uploadBind
    },
    get uploadName() {
      return host.uploadName
    },
    get uploadRatio() {
      return host.uploadRatio
    },
    inModal: true,
    startUpload: (node, files) => host.startUpload(node, files),
    cancelUpload: () => host.cancelUpload(),
  })

  const layout = $derived(splitFooter(state.nodes))

  // While a file upload streams inside the modal, Cancel replaces the footer
  // buttons (such as Back) and closing is locked until the upload ends or cancels.
  const footer = $derived<ModalButton[]>(
    host.uploadBusy
      ? [{
          label: t('common.actions.cancel'),
          buttonStyle: 'neutral',
          role: 'cancel',
          onclick: () => host.cancelUpload(),
        }]
      : layout.footer.map((node) => ({
          label: node.text ?? '',
          buttonStyle: node.style === 'primary' ? 'prominent' : node.style === 'plain' ? 'text' : 'neutral',
          role: node.tint === 'danger' ? 'destructive' : undefined,
          disabled: node.disabled === true || (Boolean(node.on_click) && state.busy && state.busyHandle === node.on_click),
          loading: Boolean(node.on_click) && state.busy && node.busy === true && state.busyHandle === node.on_click,
          onclick: () => {
            if (node.on_click) host.send(node.on_click)
          },
        })),
  )
</script>

<ModalChrome
  title={state.title}
  subtitle={state.subtitle}
  stepper={state.stepper}
  closable={!host.uploadBusy}
  buttons={footer}
/>
<VStack spacing="default">
  {#if state.error}
    <Banner tint="danger" text={state.error} />
  {/if}
  <ViewNodes nodes={layout.body} />
</VStack>
