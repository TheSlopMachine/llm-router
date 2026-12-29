import { createContext } from 'svelte'
import type { ViewNode, ViewQuery, ViewRows } from '$lib/types'

/** What a rendered node needs from the view session that hosts it. */
export interface ViewHost {
  readonly busy: boolean
  readonly busyHandle: string
  /** Display value of a bound path: the local edit, else the value of the last render. */
  value(bind: string): unknown
  /** Records a local edit. The edit travels with the next event; on_change sends one now. */
  edit(node: ViewNode, value: unknown, debounce?: boolean): void
  send(handle: string, event?: Record<string, unknown>): void
  rows(query: ViewQuery): Promise<ViewRows>
  /** Counts the reload effects of a loaded table, so the table loads again when it changes. */
  reloads(key: string): number
  readonly uploadBusy: boolean
  readonly uploadName: string
  readonly uploadRatio: number
  /** Streams a ui.upload batch. The bytes never enter view state. */
  startUpload(node: ViewNode, files: File[]): Promise<void>
  cancelUpload(): void
}

export const [getViewHost, setViewHost] = createContext<ViewHost>()

export type Tint = 'neutral' | 'accent' | 'info' | 'success' | 'warning' | 'danger'

export function tintOf(value: string | undefined): Tint {
  switch (value) {
    case 'accent':
    case 'info':
    case 'success':
    case 'warning':
    case 'danger':
      return value
    default:
      return 'neutral'
  }
}

export interface ViewOption {
  value: string
  label: string
}

/** Options come as strings, [value, label] pairs or { value, label } objects. */
export function optionsOf(node: ViewNode): ViewOption[] {
  return (node.options ?? []).map((item) => {
    if (typeof item === 'string') return { value: item, label: item }
    if (Array.isArray(item)) return { value: item[0], label: item[1] }
    return { value: item.value, label: item.label }
  })
}

function liftable(node: ViewNode): boolean {
  return node.type === 'button' && node.visible !== false && !node.confirm
}

/** Moves the trailing buttons of a tree into a footer: buttons at the end of the root, or of a
 *  single root vstack, and an hstack of only buttons in that place. A button with a confirm
 *  dialog stays: the dialog anchors at the button. */
export function splitFooter(tree: ViewNode[]): { body: ViewNode[]; footer: ViewNode[] } {
  const wrapper = tree.length === 1 && tree[0].type === 'vstack' ? tree[0] : null
  const nodes = wrapper ? (wrapper.children ?? []).filter(isNode) : tree
  const footer: ViewNode[] = []
  let end = nodes.length
  while (end > 0) {
    const last = nodes[end - 1]
    if (liftable(last)) {
      footer.unshift(last)
    } else if (last.type === 'hstack' && (last.children ?? []).length > 0 && (last.children ?? []).every((child) => isNode(child) && liftable(child))) {
      footer.unshift(...(last.children as ViewNode[]))
    } else {
      break
    }
    end--
  }
  const rest = nodes.slice(0, end)
  return { body: wrapper ? [{ ...wrapper, children: rest }] : rest, footer }
}

export function isNode(value: unknown): value is ViewNode {
  return typeof value === 'object' && value !== null && !Array.isArray(value) && typeof (value as ViewNode).type === 'string'
}
