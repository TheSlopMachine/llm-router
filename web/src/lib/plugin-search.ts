// Plugin table rows and their search. Single owner for the catalog / installed / updates row model,
// compatibility status, and the name/id/description chains the search reads.
import { t, tx } from './i18n.svelte'
import type { APICompatibility, Plugin, PluginPermissions, PluginRepo, PluginRepoEntry, PluginUpdate, StoreFile } from './types'

/** one table row: an installed plugin, a catalog entry, or both */
export interface PluginRow {
  key: string
  name: string
  version: string
  description: string
  author: string
  /** empty for a catalog entry that is not installed: the index does not carry it */
  license: string
  iconUrl: string
  subsystems: string[]
  /** what the plugin holds now, or requests when not installed; null when its file failed to load */
  permissions: PluginPermissions | null
  plugin: Plugin | null
  file: StoreFile | null
  /** set only while a compatible update is available */
  update: PluginUpdate | null
  /** compatibility of the installed plugin with the current router */
  installedCompatibility: APICompatibility | null
  /** compatibility of the catalog file or upstream update with the current router */
  upstreamCompatibility: APICompatibility | null
  /** true when the installed plugin, or the catalog file of a plugin that is not installed, is incompatible */
  incompatible: boolean
  /** the failing compatibility record for tooltip and detail banners */
  incompatibleDetail: APICompatibility | null
  /** null for a manual upload or a repository that was removed */
  repo: PluginRepo | null
}

export interface PluginRows {
  catalog: PluginRow[]
  installed: PluginRow[]
  updates: PluginRow[]
}

function storeKey(repoId: string, path: string): string {
  return `${repoId}::${path}`
}

function hasStoreOrigin(p: Plugin): boolean {
  return !!p.origin && !p.origin.manual && !!p.origin.repo_id && !!p.origin.path
}

function failingCompatibility(compatibility: APICompatibility | null): APICompatibility | null {
  return compatibility && !compatibility.compatible ? compatibility : null
}

export function describeCompatibility(compat: APICompatibility): string {
  const pluginApi = compat.plugin_api_version || '?'
  const routerApi = compat.router_api_version || '?'
  switch (compat.reason) {
    case 'too_new':
      return tx('plugins.incompatible.too_new', { plugin_api: pluginApi, router_api: routerApi })
    case 'too_old':
      return tx('plugins.incompatible.too_old', { plugin_api: pluginApi, router_api: routerApi })
    case 'no_api_version':
      return t('plugins.incompatible.no_api_version')
    default:
      return tx('plugins.incompatible.invalid', { plugin_api: pluginApi })
  }
}

/** reports whether target is an older MAJOR.MINOR[.PATCH] version than current */
export function isVersionDowngrade(current: string, target: string): boolean {
  const parse = (value: string): [number, number, number] | null => {
    const parts = value.trim().split('.')
    if (parts.length < 2 || parts.length > 3) return null
    const numbers = [parts[0], parts[1], parts[2] ?? '0'].map((part) => (/^\d+$/.test(part) ? Number(part) : NaN))
    if (numbers.some(Number.isNaN)) return null
    return [numbers[0], numbers[1], numbers[2]]
  }
  const a = parse(current)
  const b = parse(target)
  if (!a || !b) return false
  for (let i = 0; i < 3; i++) {
    if (b[i] !== a[i]) return b[i] < a[i]
  }
  return false
}

/** the version step of an update: of the plugin, or of its shared libraries */
export function describeUpdate(update: PluginUpdate): string {
  if (update.libraries.length === 0) return `v${update.current} -> v${update.latest}`
  return update.libraries.map((library) => `${library.id} v${library.current} -> v${library.latest}`).join(', ')
}

function installedRow(
  plugin: Plugin,
  file: StoreFile | null,
  updateEntry: PluginUpdate | null,
  repo: PluginRepo | null,
): PluginRow {
  const installedCompatibility = plugin.compatibility ?? null
  const upstreamCompatibility = updateEntry?.compatibility ?? file?.compatibility ?? null
  const compatibleUpdate =
    updateEntry && updateEntry.update_available && updateEntry.new_permissions && (updateEntry.compatibility?.compatible ?? true)
      ? updateEntry
      : null
  // A newer upstream version that does not fit the router leaves the installed copy working.
  const incompatibleDetail = failingCompatibility(installedCompatibility)
  return {
    key: file ? storeKey(file.repo_id, file.path) : `plugin::${plugin.id}`,
    name: plugin.display_name,
    version: plugin.version,
    description: plugin.description,
    author: plugin.author,
    license: plugin.license,
    iconUrl: plugin.icon_url,
    subsystems: plugin.subsystems,
    permissions: plugin.permissions,
    plugin,
    file,
    update: compatibleUpdate,
    installedCompatibility,
    upstreamCompatibility,
    incompatible: incompatibleDetail !== null,
    incompatibleDetail,
    repo,
  }
}

function catalogRow(file: StoreFile, repo: PluginRepo | null): PluginRow {
  const upstreamCompatibility = file.compatibility ?? null
  const incompatibleDetail = failingCompatibility(upstreamCompatibility)
  return {
    key: storeKey(file.repo_id, file.path),
    name: file.display_name || file.path,
    version: file.version,
    description: file.description,
    author: file.author,
    license: '',
    iconUrl: file.icon_url,
    subsystems: file.subsystems,
    permissions: file.permissions,
    plugin: null,
    file,
    update: null,
    installedCompatibility: null,
    upstreamCompatibility,
    incompatible: incompatibleDetail !== null || file.permissions === null,
    incompatibleDetail,
    repo,
  }
}

/**
 * Joins the installed plugins with the catalog files they came from. A catalog file that is
 * installed shares its row with the installed list; a manual upload has no catalog row.
 */
export function buildPluginRows(plugins: Plugin[], repos: PluginRepoEntry[], updates: PluginUpdate[]): PluginRows {
  const repoById = new Map(repos.map((entry) => [entry.repo.id, entry.repo]))
  const updateEntryByPlugin = new Map(updates.map((u) => [u.plugin_id, u]))
  const files = new Map<string, StoreFile>()
  for (const entry of repos) {
    for (const file of entry.files) files.set(storeKey(file.repo_id, file.path), file)
  }

  const installed = plugins.map((plugin) => {
    const file = hasStoreOrigin(plugin) ? files.get(storeKey(plugin.origin.repo_id, plugin.origin.path)) ?? null : null
    return installedRow(plugin, file, updateEntryByPlugin.get(plugin.id) ?? null, repoById.get(plugin.origin.repo_id) ?? null)
  })
  const installedByFile = new Map(installed.filter((row) => row.file).map((row) => [row.key, row]))

  const catalog = repos.flatMap((entry) =>
    entry.files.map((file) => installedByFile.get(storeKey(file.repo_id, file.path)) ?? catalogRow(file, entry.repo)),
  )

  return { catalog, installed, updates: installed.filter((row) => row.update !== null) }
}

export function matchesRow(row: PluginRow, query: string): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return true
  const fields = [row.name, row.description, row.file?.path ?? '', ...(row.plugin ? [row.plugin.id, ...row.plugin.type_keys] : [])]
  return fields.some((field) => field.toLowerCase().includes(q))
}
