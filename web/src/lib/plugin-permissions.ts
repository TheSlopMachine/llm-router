// Diffs the permissions requested by a plugin update against what the operator already approved.
import { formatBytes } from './format'
import type { DockerDirectives, PluginDockerManifest, PluginPermissions } from './types'

export type DockerLimitField = 'memory_bytes' | 'cpu' | 'pids' | 'containers' | 'gpus' | 'shm_bytes'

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

export interface DockerLimitChange {
  field: DockerLimitField
  before: number
  after: number
}

export interface DockerPermissionDiff {
  addedImages: string[]
  removedImages: string[]
  addedBuilds: string[]
  removedBuilds: string[]
  changedBuilds: string[]
  limitChanges: DockerLimitChange[]
}

export interface PermissionDiff {
  hasChanges: boolean
  added: string[]
  removed: string[]
  unsafeAdded: boolean
  unsafeRemoved: boolean
  /** library ids that are new or need another version range */
  librariesChanged: string[]
  dockerStatus: 'unchanged' | 'added' | 'removed' | 'changed'
  dockerDiff: DockerPermissionDiff | null
}

const DOCKER_LIMIT_FIELDS: DockerLimitField[] = ['memory_bytes', 'cpu', 'pids', 'containers', 'gpus', 'shm_bytes']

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

/** Image references, so a new pin of the same name counts as a change. */
function imageReferences(docker: PluginDockerManifest): string[] {
  return Object.values(docker.images)
}

function diffDocker(current: PluginDockerManifest, next: PluginDockerManifest): DockerPermissionDiff {
  const currentImages = new Set(imageReferences(current))
  const nextImages = new Set(imageReferences(next))
  const addedImages = imageReferences(next).filter((image) => !currentImages.has(image))
  const removedImages = imageReferences(current).filter((image) => !nextImages.has(image))

  const currentBuildKeys = new Set(Object.keys(current.builds))
  const nextBuildKeys = new Set(Object.keys(next.builds))
  const addedBuilds = Object.keys(next.builds).filter((key) => !currentBuildKeys.has(key))
  const removedBuilds = Object.keys(current.builds).filter((key) => !nextBuildKeys.has(key))
  const changedBuilds = Object.keys(next.builds).filter(
    (key) => currentBuildKeys.has(key) && JSON.stringify(current.builds[key]) !== JSON.stringify(next.builds[key]),
  )

  const limitChanges: DockerLimitChange[] = []
  for (const field of DOCKER_LIMIT_FIELDS) {
    if (current.limits[field] !== next.limits[field]) {
      limitChanges.push({ field, before: current.limits[field], after: next.limits[field] })
    }
  }

  return { addedImages, removedImages, addedBuilds, removedBuilds, changedBuilds, limitChanges }
}

export function permissionsChanged(current: PluginPermissions, next: PluginPermissions): boolean {
  return current.digest !== next.digest
}

export function diffPermissions(current: PluginPermissions, next: PluginPermissions): PermissionDiff {
  const currentHosts = new Set(current.hosts)
  const nextHosts = new Set(next.hosts)
  const added = next.hosts.filter((host) => !currentHosts.has(host))
  const removed = current.hosts.filter((host) => !nextHosts.has(host))
  const unsafeAdded = !current.unsafe && next.unsafe
  const unsafeRemoved = current.unsafe && !next.unsafe
  const librariesChanged = Object.keys(next.libraries).filter((id) => current.libraries[id] !== next.libraries[id])

  let dockerStatus: PermissionDiff['dockerStatus'] = 'unchanged'
  let dockerDiff: DockerPermissionDiff | null = null
  if (!current.docker && next.docker) {
    dockerStatus = 'added'
  } else if (current.docker && !next.docker) {
    dockerStatus = 'removed'
  } else if (current.docker && next.docker) {
    const candidate = diffDocker(current.docker, next.docker)
    const configurableChanged = Boolean(current.docker.limits.configurable) !== Boolean(next.docker.limits.configurable)
    const anyDockerChange =
      candidate.addedImages.length > 0 ||
      candidate.removedImages.length > 0 ||
      candidate.addedBuilds.length > 0 ||
      candidate.removedBuilds.length > 0 ||
      candidate.changedBuilds.length > 0 ||
      candidate.limitChanges.length > 0 ||
      configurableChanged
    if (anyDockerChange) {
      dockerStatus = 'changed'
      dockerDiff = candidate
    }
  }

  const hasChanges =
    added.length > 0 ||
    removed.length > 0 ||
    unsafeAdded ||
    unsafeRemoved ||
    librariesChanged.length > 0 ||
    dockerStatus !== 'unchanged'

  return { hasChanges, added, removed, unsafeAdded, unsafeRemoved, librariesChanged, dockerStatus, dockerDiff }
}
