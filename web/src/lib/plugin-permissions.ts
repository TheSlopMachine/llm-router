// Formatting and grouping helpers for displaying plugin permissions.
import { formatBytes } from './format'
import type { DockerDirectives, PluginDockerManifest } from './types'

export interface LibraryApproval {
  version: string
  digest: string
  origin: string
}

export interface HostGroup {
  domain: string
  hosts: string[]
}

const SECOND_LEVEL_PUBLIC_LABELS = new Set(['ac', 'co', 'com', 'edu', 'gov', 'ne', 'net', 'or', 'org'])
const SHARED_HOST_SUFFIXES = new Set(['github.io', 'gitlab.io', 'netlify.app', 'pages.dev', 'vercel.app', 'workers.dev'])
const IPV4_PATTERN = /^\d{1,3}(?:\.\d{1,3}){3}$/

/** Reduces a hostname to its primary domain (`apis.google.com` -> `google.com`). */
export function primaryDomain(host: string): string {
  let normalized = host.trim().toLowerCase().replace(/^\*\./, '').replace(/\.$/, '')
  if (!normalized || normalized === '*') return normalized
  if (normalized.startsWith('[') || (normalized.match(/:/g)?.length ?? 0) > 1) return normalized
  const portIndex = normalized.indexOf(':')
  if (portIndex >= 0) normalized = normalized.slice(0, portIndex)
  if (IPV4_PATTERN.test(normalized)) return normalized
  const parts = normalized.split('.').filter(Boolean)
  if (parts.length <= 2) return parts.join('.')
  const lastTwo = parts.slice(-2).join('.')
  const last = parts[parts.length - 1]
  const secondLast = parts[parts.length - 2]
  if (SHARED_HOST_SUFFIXES.has(lastTwo) || (last.length === 2 && SECOND_LEVEL_PUBLIC_LABELS.has(secondLast))) {
    return parts.slice(-3).join('.')
  }
  return lastTwo
}

/** Groups hostnames under sorted primary domains, keeping exact sorted hosts for tooltips. */
export function groupHostsByDomain(hosts: string[]): HostGroup[] {
  const grouped = new Map<string, Set<string>>()
  for (const host of hosts) {
    const domain = primaryDomain(host)
    if (!domain) continue
    let entries = grouped.get(domain)
    if (!entries) {
      entries = new Set()
      grouped.set(domain, entries)
    }
    entries.add(host)
  }
  return [...grouped.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([domain, entries]) => ({ domain, hosts: [...entries].sort() }))
}

/** Parses backend library approval strings (`<version> <12-hex-digest> <origin>`). */
export function parseLibraryApproval(raw: string): LibraryApproval | null {
  const match = /^(\S+)\s+([0-9a-f]{12})(?:\s+(.*))?$/.exec(raw.trim())
  if (!match) return null
  return { version: match[1], digest: match[2], origin: match[3] ?? '' }
}

/** Formats Docker memory limits compactly (`3 GB`, `1.5 GB`, `512 MB`). */
export function formatMemoryLimit(bytes: number): string {
  const wholeUnit = bytes % (1024 ** 3) === 0 || (bytes < 1024 ** 3 && bytes % (1024 ** 2) === 0)
  return formatBytes(bytes, wholeUnit ? 0 : 1)
}

/** The Docker host policy keeps the 2.x directive form; the permission list shows the manifest form. */
export function manifestFromDirectives(directives: DockerDirectives): PluginDockerManifest {
  return {
    images: Object.fromEntries(directives.images.map((image) => [image, image])),
    builds: directives.builds,
    limits: {
      memory_bytes: directives.memory_limit_mb * 1024 * 1024,
      cpu: directives.cpu_limit,
      pids: directives.pids_limit,
      containers: directives.container_limit,
      gpus: directives.gpu_limit,
      shm_bytes: directives.shm_limit_mb * 1024 * 1024,
    },
  }
}
