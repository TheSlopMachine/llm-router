// Diffs the permissions requested by a plugin update against what the operator already approved.
import type { DockerDirectives, PluginPermissions } from './types'

export type DockerLimitField =
  | 'memory_limit_mb'
  | 'cpu_limit'
  | 'pids_limit'
  | 'container_limit'
  | 'gpu_limit'
  | 'shm_limit_mb'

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
  dockerStatus: 'unchanged' | 'added' | 'removed' | 'changed'
  dockerDiff: DockerPermissionDiff | null
}

const DOCKER_LIMIT_FIELDS: DockerLimitField[] = [
  'memory_limit_mb',
  'cpu_limit',
  'pids_limit',
  'container_limit',
  'gpu_limit',
  'shm_limit_mb',
]

function diffDocker(current: DockerDirectives, next: DockerDirectives): DockerPermissionDiff {
  const currentImages = new Set(current.images ?? [])
  const nextImages = new Set(next.images ?? [])
  const addedImages = (next.images ?? []).filter((image) => !currentImages.has(image))
  const removedImages = (current.images ?? []).filter((image) => !nextImages.has(image))

  const currentBuilds = current.builds ?? {}
  const nextBuilds = next.builds ?? {}
  const currentBuildKeys = new Set(Object.keys(currentBuilds))
  const nextBuildKeys = new Set(Object.keys(nextBuilds))
  const addedBuilds = Object.keys(nextBuilds).filter((key) => !currentBuildKeys.has(key))
  const removedBuilds = Object.keys(currentBuilds).filter((key) => !nextBuildKeys.has(key))
  const changedBuilds = Object.keys(nextBuilds).filter(
    (key) => currentBuildKeys.has(key) && JSON.stringify(currentBuilds[key]) !== JSON.stringify(nextBuilds[key]),
  )

  const limitChanges: DockerLimitChange[] = []
  for (const field of DOCKER_LIMIT_FIELDS) {
    if (current[field] !== next[field]) {
      limitChanges.push({ field, before: current[field], after: next[field] })
    }
  }

  return {
    addedImages,
    removedImages,
    addedBuilds,
    removedBuilds,
    changedBuilds,
    limitChanges,
  }
}

export function permissionsChanged(current: PluginPermissions, next: PluginPermissions): boolean {
  return current.digest !== next.digest
}

export function diffPermissions(current: PluginPermissions, next: PluginPermissions): PermissionDiff {
  const currentHosts = new Set(current.allow_hosts)
  const nextHosts = new Set(next.allow_hosts)
  const added = next.allow_hosts.filter((host) => !currentHosts.has(host))
  const removed = current.allow_hosts.filter((host) => !nextHosts.has(host))
  const unsafeAdded = !current.unsafe && next.unsafe
  const unsafeRemoved = current.unsafe && !next.unsafe

  let dockerStatus: PermissionDiff['dockerStatus'] = 'unchanged'
  let dockerDiff: DockerPermissionDiff | null = null
  if (!current.docker && next.docker) {
    dockerStatus = 'added'
  } else if (current.docker && !next.docker) {
    dockerStatus = 'removed'
  } else if (current.docker && next.docker) {
    const candidate = diffDocker(current.docker, next.docker)
    const anyDockerChange =
      candidate.addedImages.length > 0 ||
      candidate.removedImages.length > 0 ||
      candidate.addedBuilds.length > 0 ||
      candidate.removedBuilds.length > 0 ||
      candidate.changedBuilds.length > 0 ||
      candidate.limitChanges.length > 0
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
    dockerStatus !== 'unchanged'

  return {
    hasChanges,
    added,
    removed,
    unsafeAdded,
    unsafeRemoved,
    dockerStatus,
    dockerDiff,
  }
}
