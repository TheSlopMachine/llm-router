import { createContext } from 'svelte'
import type { ViewNode, ViewQuery, ViewRows } from '$lib/types'

/** What a rendered node needs from the view session that hosts it. */
export interface ViewHost {
  readonly busy: boolean
  readonly busyHandle: string
  /** True while the handle is running or queued to run. */
  isBusy(handle: string | undefined): boolean
  /** Display value of a bound path: the local edit, else the value of the last render. */
  value(bind: string): unknown
  /** Records a local edit. The edit travels with the next event; on_change sends one now. */
  edit(node: ViewNode, value: unknown, debounce?: boolean): void
  send(handle: string, event?: Record<string, unknown>): void
  rows(query: ViewQuery): Promise<ViewRows>
  /** Counts the reload effects of a loaded table, so the table loads again when it changes. */
  reloads(key: string): number
  readonly uploadBusy: boolean
  readonly uploadBind: string
  readonly uploadName: string
  readonly uploadRatio: number
  /** True when rendered inside a plugin ui.modal. */
  readonly inModal?: boolean
  /** Streams a ui.upload batch. The bytes never enter view state. */
  startUpload(node: ViewNode, files: File[]): Promise<void>
  cancelUpload(): void
}

export const [getViewHost, setViewHost] = createContext<ViewHost>()

const SAFE_EXTERNAL_PROTOCOLS = new Set(['http:', 'https:', 'mailto:'])
const CONTROL_CHAR_PATTERN = /[\u0000-\u001f\u007f]/

/** Returns the URL when it uses an allowed scheme (http, https, mailto). */
export function safeExternalUrl(value: string | undefined): string | null {
  if (!value || CONTROL_CHAR_PATTERN.test(value)) return null
  try {
    const parsed = new URL(value)
    return SAFE_EXTERNAL_PROTOCOLS.has(parsed.protocol) ? value : null
  } catch {
    return null
  }
}

/** Validates a ui.link target; non-external links may also target in-app hash routes. */
export function safeLinkUrl(value: string | undefined, external: boolean): string | null {
  if (!value || CONTROL_CHAR_PATTERN.test(value)) return null
  if (!external && value.startsWith('#/')) return value
  return safeExternalUrl(value)
}

/** Allows http(s) URLs and data:image/ URIs for ui.image. */
export function safeImageUrl(value: string | undefined): string | null {
  if (!value || CONTROL_CHAR_PATTERN.test(value)) return null
  if (/^data:image\//i.test(value)) return value
  try {
    const parsed = new URL(value)
    return parsed.protocol === 'https:' || parsed.protocol === 'http:' ? value : null
  } catch {
    return null
  }
}

export type Tint = 'neutral' | 'accent' | 'info' | 'success' | 'warning' | 'danger' | 'purple' | 'teal' | 'orange'

export function tintOf(value: string | undefined): Tint {
  switch (value) {
    case 'accent':
    case 'info':
    case 'success':
    case 'warning':
    case 'danger':
    case 'purple':
    case 'teal':
    case 'orange':
      return value
    default:
      return 'neutral'
  }
}

export interface ViewOption {
  value: string
  label: string
  hint?: string
  disabled?: boolean
}

/** Options come as strings, [value, label] pairs or { value, label, hint?, disabled? } objects. */
export function optionsOf(node: ViewNode): ViewOption[] {
  return (node.options ?? []).map((item) => {
    if (typeof item === 'string') return { value: item, label: item }
    if (Array.isArray(item)) return { value: item[0], label: item[1] }
    return { value: item.value, label: item.label, hint: item.hint, disabled: item.disabled }
  })
}

function liftable(node: ViewNode): boolean {
  return node.type === 'button' && node.visible !== false && !node.confirm
}

/** Moves the trailing buttons of a tree into a footer: buttons at the end of the root, or of a
 *  single root vstack, and an hstack of only buttons in that place. A button with a confirm
 *  dialog stays: the dialog anchors at the button. */
export function splitFooter(tree: ViewNode[]): { body: ViewNode[]; footer: ViewNode[] } {
  const wrapper = tree.length === 1 && tree[0].type === 'vstack' && tree[0].visible !== false && tree[0].disabled !== true ? tree[0] : null
  const nodes = wrapper ? (wrapper.children ?? []).filter(isNode) : tree
  const footer: ViewNode[] = []
  let end = nodes.length
  while (end > 0) {
    const last = nodes[end - 1]
    if (liftable(last)) {
      footer.unshift(last)
    } else if (
      last.type === 'hstack'
      && last.visible !== false
      && last.disabled !== true
      && (last.children ?? []).length > 0
      && (last.children ?? []).every((child) => isNode(child) && liftable(child))
    ) {
      footer.unshift(...(last.children as ViewNode[]))
    } else {
      break
    }
    end--
  }
  const rest = nodes.slice(0, end)
  return { body: wrapper ? (rest.length > 0 ? [{ ...wrapper, children: rest }] : []) : rest, footer }
}

export function isNode(value: unknown): value is ViewNode {
  return typeof value === 'object' && value !== null && !Array.isArray(value) && typeof (value as ViewNode).type === 'string'
}

export function walkViewNodes(nodes: ViewNode[], visit: (node: ViewNode) => void): void {
  for (const node of nodes) {
    visit(node)
    walkViewNodes((node.children ?? []).filter(isNode), visit)
    walkViewNodes(node.actions ?? [], visit)
    if (Array.isArray(node.rows)) {
      for (const row of node.rows) {
        if (isNode(row)) walkViewNodes([row], visit)
        else if (row && typeof row === 'object') walkViewNodes(Object.values(row).filter(isNode), visit)
      }
    }
  }
}

/** Pulls at most one visible ui.modal out of the tree. Presence means the modal is open. */
export function extractModal(tree: ViewNode[]): { body: ViewNode[]; modal: ViewNode | null } {
  let modal: ViewNode | null = null
  function strip(nodes: ViewNode[]): ViewNode[] {
    const next: ViewNode[] = []
    for (const node of nodes) {
      if (node.type === 'modal') {
        if (node.visible !== false) modal = node
        continue
      }
      next.push({
        ...node,
        // ui.menu stores plain ViewMenuItem entries (no type field) in children; keep them intact.
        children: node.type === 'menu'
          ? node.children
          : node.children ? strip(node.children.filter(isNode)) : node.children,
        actions: node.actions ? strip(node.actions) : node.actions,
      })
    }
    return next
  }
  return { body: strip(tree), modal }
}

/** Pulls ui.header out of a page tree. Back stays router-owned. */
export function extractHeader(tree: ViewNode[]): { body: ViewNode[]; header: ViewNode | null } {
  let header: ViewNode | null = null
  const body: ViewNode[] = []
  for (const node of tree) {
    if (node.type === 'header') {
      if (node.visible !== false) header = node
      continue
    }
    if (
      node.type === 'vstack'
      && node.visible !== false
      && (node.children ?? []).some((child) => isNode(child) && child.type === 'header')
    ) {
      const children = (node.children ?? []).filter(isNode)
      const kept: ViewNode[] = []
      for (const child of children) {
        if (child.type === 'header') {
          if (child.visible !== false) header = child
        } else {
          kept.push(child)
        }
      }
      body.push({ ...node, children: kept })
      continue
    }
    body.push(node)
  }
  return { body, header }
}

export function treeHasModal(tree: ViewNode[]): boolean {
  for (const node of tree) {
    if (node.visible === false) continue
    if (node.type === 'modal') return true
    if (node.children && treeHasModal(node.children.filter(isNode))) return true
    if (node.actions && treeHasModal(node.actions)) return true
  }
  return false
}

/** True when a non-modal subtree wants to fill remaining viewport height. */
export function treeHasGrow(nodes: ViewNode[]): boolean {
  for (const node of nodes) {
    if (
      node.visible === false
      || node.type === 'modal'
      || node.type === 'card'
      || node.type === 'scroll'
      || node.type === 'form'
      || node.type === 'hstack'
    ) {
      continue
    }
    if ((node.type === 'table' || node.type === 'list') && (node.grow === true || (node.loader === true && node.grow !== false))) {
      return true
    }
    if ((node.type === 'vstack' || node.type === 'section' || node.type === 'tabs' || node.type === 'tab') && node.grow === true) {
      return true
    }
    if (node.children && treeHasGrow(node.children.filter(isNode))) return true
  }
  return false
}
