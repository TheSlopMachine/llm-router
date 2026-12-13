// Plugin table rows and their search. Single owner for the catalog / installed / updates row model
// and for the name/id/description chains the search reads.
import type { Plugin, PluginPermissions, PluginRepo, PluginRepoEntry, PluginUpdate, StoreFile } from './types'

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
  /** set only while an update is available */
  update: PluginUpdate | null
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

function installedRow(plugin: Plugin, file: StoreFile | null, update: PluginUpdate | null, repo: PluginRepo | null): PluginRow {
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
    update,
    repo,
  }
}

function catalogRow(file: StoreFile, repo: PluginRepo | null): PluginRow {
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
    repo,
  }
}

/**
 * Joins the installed plugins with the catalog files they came from. A catalog file that is
 * installed shares its row with the installed list; a manual upload has no catalog row.
 */
export function buildPluginRows(plugins: Plugin[], repos: PluginRepoEntry[], updates: PluginUpdate[]): PluginRows {
  const repoById = new Map(repos.map((entry) => [entry.repo.id, entry.repo]))
  const updateByPlugin = new Map(updates.filter((u) => u.update_available).map((u) => [u.plugin_id, u]))
  const files = new Map<string, StoreFile>()
  for (const entry of repos) {
    for (const file of entry.files) files.set(storeKey(file.repo_id, file.path), file)
  }

  const installed = plugins.map((plugin) => {
    const file = hasStoreOrigin(plugin) ? files.get(storeKey(plugin.origin.repo_id, plugin.origin.path)) ?? null : null
    return installedRow(plugin, file, updateByPlugin.get(plugin.id) ?? null, repoById.get(plugin.origin.repo_id) ?? null)
  })
  const installedByFile = new Map(installed.filter((row) => row.file).map((row) => [row.key, row]))

  const catalog = repos.flatMap((entry) =>
    entry.files.map((file) => installedByFile.get(storeKey(file.repo_id, file.path)) ?? catalogRow(file, entry.repo)),
  )

  return { catalog, installed, updates: installed.filter((row) => row.update) }
}

export function matchesRow(row: PluginRow, query: string): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return true
  const fields = [row.name, row.description, row.file?.path ?? '', ...(row.plugin ? [row.plugin.id, ...row.plugin.type_keys] : [])]
  return fields.some((field) => field.toLowerCase().includes(q))
}
