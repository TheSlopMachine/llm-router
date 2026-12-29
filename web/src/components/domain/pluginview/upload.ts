import type { ViewNode } from '$lib/types'
import { isNode } from './host'

/** Native accept list used by the file picker and by the client check before upload. */
export function acceptList(accept: string | string[] | undefined): string {
  if (Array.isArray(accept)) return accept.filter((item) => item !== '').join(',')
  return accept ?? ''
}

/** Same rules as the FUI file picker: extension, MIME, or MIME group. */
export function acceptsFile(accept: string, file: { name: string; type: string }): boolean {
  const rules = accept.split(',').map((rule) => rule.trim().toLowerCase()).filter(Boolean)
  if (rules.length === 0) return true
  const name = file.name.toLowerCase()
  return rules.some((rule) =>
    rule.startsWith('.') ? name.endsWith(rule)
    : rule.endsWith('/*') ? file.type.startsWith(rule.slice(0, -1))
    : file.type === rule)
}

const sizeUnits: Record<string, number> = {
  '': 1,
  B: 1,
  KiB: 1 << 10,
  MiB: 1 << 20,
  GiB: 1 << 30,
  TiB: 1 << 40,
  KB: 1e3,
  MB: 1e6,
  GB: 1e9,
  TB: 1e12,
}

/** Byte count from a widget max_size: a number of bytes, or a size string such as 128GiB. */
export function parseSize(value: string | number | undefined): number | null {
  if (typeof value === 'number') return Number.isFinite(value) && value > 0 ? value : null
  if (typeof value !== 'string') return null
  const text = value.trim()
  let end = 0
  while (end < text.length && ((text[end] >= '0' && text[end] <= '9') || text[end] === '.')) end++
  if (end === 0) return null
  const amount = Number(text.slice(0, end))
  if (!Number.isFinite(amount) || amount <= 0) return null
  const unit = sizeUnits[text.slice(end).trim()]
  if (unit === undefined) return null
  return Math.floor(amount * unit)
}

function walk(nodes: ViewNode[], visit: (node: ViewNode) => void): void {
  for (const node of nodes) {
    visit(node)
    walk((node.children ?? []).filter(isNode), visit)
    walk(node.actions ?? [], visit)
  }
}

export function treeHasUpload(nodes: ViewNode[], bind: string): boolean {
  let found = false
  walk(nodes, (node) => {
    if (node.type === 'upload' && node.bind === bind) found = true
  })
  return found
}

/** Drop upload target secrets from the client tree. The browser never sends them. */
export function stripUploadSecrets(nodes: ViewNode[]): void {
  walk(nodes, (node) => {
    if (node.type !== 'upload' || !node.target) return
    const target = node.target as { headers?: unknown; authorization?: unknown }
    if ('headers' in target) delete target.headers
    if ('authorization' in target) delete target.authorization
  })
}

export function isAbortError(error: unknown): boolean {
  return (error instanceof DOMException && error.name === 'AbortError')
    || (error instanceof Error && error.name === 'AbortError')
}
