import { api } from '$lib/api'
import { confirmAt, modal, toast } from '@fuckyouryan/fui'
import DockerWizard from '../../../components/domain/DockerWizard.svelte'
import DockerRequiredModal from './DockerRequiredModal.svelte'
import PluginPermissionsModal from './PluginPermissionsModal.svelte'
import BatchUpdateModal, { type BatchPermissionChangeItem, type BatchUnchangedItem } from './BatchUpdateModal.svelte'
import { errorCode, getErrorMessage } from '$lib/errors'
import { t, tx } from '$lib/i18n.svelte'
import { diffPermissions, permissionsChanged } from '$lib/plugin-permissions'
import { describeCompatibility, describeUpdate, isVersionDowngrade, type PluginRow } from '$lib/plugin-search'
import type { Plugin, PluginPreview, PluginUpdate, PluginVersion } from '$lib/types'

/**
 * Plugin actions for the Plugins page: install, update, toggle, delete and file upload.
 * Mutations report back through onPluginSaved/onPluginRemoved; no full reload.
 */
export function createPluginState(options: {
  onPluginSaved: (plugin: Plugin) => void
  onPluginRemoved: (id: string) => void
  onUpdatesRefresh: () => Promise<void>
  onDockerConfigured: (configured: boolean) => void
  findPlugin: (id: string) => Plugin | null
  findUpdate: (id: string) => PluginUpdate | null
}) {
  let installingFile = $state(false)
  let togglingIds = $state<string[]>([])
  let installingKeys = $state<string[]>([])
  let updatingKeys = $state<string[]>([])
  let updatingAll = $state(false)

  function isToggling(id: string): boolean {
    return togglingIds.includes(id)
  }

  function isInstalling(key: string): boolean {
    return installingKeys.includes(key)
  }

  function isUpdating(key: string): boolean {
    return updatingKeys.includes(key)
  }

  async function ensureDockerConfigured(): Promise<boolean> {
    const configured = Boolean((await api.docker.connection()).endpoint)
    options.onDockerConfigured(configured)
    return configured
  }

  /** applies the switch; false when the plugin keeps its state */
  async function togglePlugin(plugin: Plugin, enabled: boolean): Promise<boolean> {
    if (togglingIds.includes(plugin.id)) return false
    togglingIds = [...togglingIds, plugin.id]
    try {
      if (enabled && plugin.permissions.docker && !(await ensureDockerConfigured())) {
        openDockerSetup(() => void togglePlugin(plugin, true))
        return false
      }
      const rec = await api.plugins.update(plugin.id, { disabled: !enabled })
      options.onPluginSaved(rec)
      return true
    } catch (e) {
      toast.error(getErrorMessage(e))
      return false
    } finally {
      togglingIds = togglingIds.filter((id) => id !== plugin.id)
    }
  }

  /** opens the Docker setup wizard and runs onComplete once a host is configured */
  function openDockerSetup(onComplete: () => void): void {
    modal.open({
      title: t('settings.docker.wizard.title'),
      content: DockerWizard,
      size: 'md',
      severity: 'medium',
      props: {
        onComplete: () => {
          options.onDockerConfigured(true)
          onComplete()
        },
      },
    })
  }

  function openDockerRequired(pluginName: string, onReady: () => void): void {
    modal.open({
      title: t('plugins.docker.required.title'),
      subtitle: pluginName,
      size: 'sm',
      severity: 'medium',
      content: DockerRequiredModal,
      props: {
        pluginName,
        onSetup: () => openDockerSetup(onReady),
      },
    })
  }

  async function deletePlugin(plugin: Plugin, anchor: HTMLElement): Promise<void> {
    try {
      const deleted = await confirmAt(anchor, {
        title: t('plugins.delete'),
        body: `${t('common.actions.delete')} "${plugin.display_name}"? ${t('plugins.delete_warning')}`,
        busyLabel: t('common.actions.deleting'),
        run: () => api.plugins.remove(plugin.id),
      })
      if (deleted) options.onPluginRemoved(plugin.id)
    } catch (e) {
      toast.error(getErrorMessage(e))
    }
  }

  /** installs a catalog file when it requests the approved permissions */
  async function install(row: PluginRow, approvedDigest: string): Promise<boolean> {
    const file = row.file
    if (!file || installingKeys.includes(row.key)) return false
    installingKeys = [...installingKeys, row.key]
    try {
      options.onPluginSaved(await api.plugins.installFromRepo(file.repo_id, file.path, approvedDigest, file.commit))
      await options.onUpdatesRefresh()
      return true
    } catch (e) {
      toast.error(getErrorMessage(e))
      return false
    } finally {
      installingKeys = installingKeys.filter((key) => key !== row.key)
    }
  }

  /** installs the store version when it requests the approved permissions */
  async function updatePlugin(row: PluginRow, approvedDigest: string): Promise<boolean> {
    const { plugin, update } = row
    if (!plugin || !update || updatingKeys.includes(row.key)) return false
    updatingKeys = [...updatingKeys, row.key]
    try {
      const rec = await api.plugins.installFromRepo(update.repo_id, update.path, approvedDigest, update.commit)
      toast.success(
        update.libraries.length > 0
          ? tx('plugins.toast.libraries_updated', { name: plugin.display_name })
          : tx('plugins.toast.updated', { name: plugin.display_name, version: update.latest }),
      )
      options.onPluginSaved(rec)
      await options.onUpdatesRefresh()
      return true
    } catch (e) {
      if (errorCode(e) === 'permissions_changed') {
        await options.onUpdatesRefresh()
        const refreshed = options.findUpdate(plugin.id)
        const latestPlugin = options.findPlugin(plugin.id)
        if (latestPlugin && refreshed?.new_permissions) {
          openUpdateReview(
            { ...row, plugin: latestPlugin, update: refreshed },
            latestPlugin,
            refreshed,
          )
          return false
        }
      }
      toast.error(getErrorMessage(e))
      return false
    } finally {
      updatingKeys = updatingKeys.filter((key) => key !== row.key)
    }
  }

  function rowSource(row: PluginRow): string {
    if (row.repo) return row.repo.title || row.repo.id
    return row.plugin?.origin.manual ? t('plugins.installed_manually') : ''
  }

  function rowModalProps(row: PluginRow) {
    return {
      description: row.description,
      author: row.author,
      license: row.license,
      source: rowSource(row),
      sourceUrl: row.repo?.url,
      iconUrl: row.iconUrl,
      subsystems: row.subsystems,
    }
  }

  function openDetails(row: PluginRow): void {
    const error = row.incompatible && row.incompatibleDetail
      ? describeCompatibility(row.incompatibleDetail)
      : row.file?.error || undefined
    modal.open({
      title: row.name,
      subtitle: row.version ? `v${row.version}` : undefined,
      size: 'md',
      severity: 'low',
      content: PluginPermissionsModal,
      props: {
        ...rowModalProps(row),
        permissions: row.permissions,
        error,
        pages: row.plugin ? row.plugin.pages : [],
        pluginId: row.plugin?.id,
      },
    })
  }

  function showInstallPermissions(row: PluginRow): void {
    const permissions = row.permissions
    if (!row.file || !permissions || row.incompatible) return
    modal.open({
      title: row.name,
      subtitle: row.version ? `v${row.version}` : undefined,
      size: 'md',
      severity: 'medium',
      content: PluginPermissionsModal,
      props: {
        ...rowModalProps(row),
        permissions,
        diff: null,
        confirmLabel: t('plugins.install'),
        onConfirm: () => install(row, permissions.digest),
      },
    })
  }

  async function startInstallReview(row: PluginRow): Promise<void> {
    const permissions = row.permissions
    if (!row.file || !permissions || row.incompatible) return
    if (!permissions.docker) {
      showInstallPermissions(row)
      return
    }
    if (installingKeys.includes(row.key)) return
    installingKeys = [...installingKeys, row.key]
    try {
      if (!(await ensureDockerConfigured())) {
        openDockerRequired(row.name, () => showInstallPermissions(row))
        return
      }
      showInstallPermissions(row)
    } catch (e) {
      toast.error(getErrorMessage(e))
    } finally {
      installingKeys = installingKeys.filter((key) => key !== row.key)
    }
  }

  function openUpdateReview(row: PluginRow, plugin: Plugin, update: PluginUpdate): void {
    const nextPermissions = update.new_permissions
    if (!nextPermissions) return
    modal.open({
      title: plugin.display_name,
      subtitle: describeUpdate(update),
      size: 'md',
      severity: 'medium',
      content: PluginPermissionsModal,
      props: {
        ...rowModalProps(row),
        permissions: nextPermissions,
        diff: diffPermissions(plugin.permissions, nextPermissions),
        confirmLabel: t('common.actions.update'),
        onConfirm: () => updatePlugin(row, nextPermissions.digest),
      },
    })
  }

  /** starts an install or update: unchanged update permissions run immediately, changes open a modal */
  function reviewOrApply(row: PluginRow): void {
    if (!row.plugin) {
      void startInstallReview(row)
      return
    }
    const { plugin, update } = row
    if (!update || !update.new_permissions) return
    if (permissionsChanged(plugin.permissions, update.new_permissions)) {
      openUpdateReview(row, plugin, update)
      return
    }
    void updatePlugin(row, plugin.permissions.digest)
  }

  async function applyBatchUpdates(items: Array<{ plugin: Plugin; update: PluginUpdate; digest: string }>): Promise<void> {
    if (updatingAll || items.length === 0) return
    updatingAll = true
    const failures: string[] = []
    let succeeded = 0
    try {
      for (const { plugin, update, digest } of items) {
        try {
          const rec = await api.plugins.installFromRepo(update.repo_id, update.path, digest, update.commit)
          options.onPluginSaved(rec)
          succeeded++
        } catch (e) {
          failures.push(`${plugin.display_name}: ${getErrorMessage(e)}`)
        }
      }
      await options.onUpdatesRefresh()
      if (succeeded > 0) {
        toast.success(tx('plugins.toast.updated_many', { count: succeeded }))
      }
      if (failures.length > 0) {
        toast.error(failures.join('; '))
      }
    } finally {
      updatingAll = false
    }
  }

  function updateAll(rows: PluginRow[]): void {
    if (updatingAll) return
    const unchanged: BatchUnchangedItem[] = []
    const changed: BatchPermissionChangeItem[] = []
    for (const { plugin, update } of rows) {
      if (!plugin || !update || !update.update_available || !update.new_permissions) continue
      if (update.compatibility && !update.compatibility.compatible) continue
      if (permissionsChanged(plugin.permissions, update.new_permissions)) {
        changed.push({
          plugin,
          update,
          permissions: update.new_permissions,
          diff: diffPermissions(plugin.permissions, update.new_permissions),
        })
      } else {
        unchanged.push({ plugin, update })
      }
    }
    if (unchanged.length === 0 && changed.length === 0) return
    if (changed.length === 0) {
      void applyBatchUpdates(
        unchanged.map((item) => ({
          plugin: item.plugin,
          update: item.update,
          digest: item.plugin.permissions.digest,
        })),
      )
      return
    }
    modal.open({
      title: t('plugins.update_all.review.title'),
      size: 'md',
      severity: 'medium',
      content: BatchUpdateModal,
      props: {
        unchanged,
        changed,
        onApply: (approvedChanged: BatchPermissionChangeItem[]) =>
          applyBatchUpdates([
            ...unchanged.map((item) => ({
              plugin: item.plugin,
              update: item.update,
              digest: item.plugin.permissions.digest,
            })),
            ...approvedChanged.map((item) => ({
              plugin: item.plugin,
              update: item.update,
              digest: item.permissions.digest,
            })),
          ]),
      },
    })
  }

  async function installReviewedFile(source: string, preview: PluginPreview, target: Plugin | null): Promise<boolean> {
    if (installingFile) return false
    installingFile = true
    try {
      const rec = await api.plugins.installFile(source, preview.permissions.digest)
      if (target && rec.id !== target.id) {
        toast.success(tx('plugins.toast.installed_separately', { name: rec.display_name, version: rec.version }))
      } else if (target) {
        toast.success(tx('plugins.toast.updated', { name: rec.display_name, version: rec.version }))
      }
      options.onPluginSaved(rec)
      return true
    } catch (e) {
      toast.error(getErrorMessage(e))
      return false
    } finally {
      installingFile = false
    }
  }

  function showFilePermissions(source: string, preview: PluginPreview, current: Plugin | null, target: Plugin | null): void {
    modal.open({
      title: preview.display_name,
      subtitle: current ? `v${current.version} -> v${preview.version}` : `v${preview.version}`,
      size: 'md',
      severity: 'medium',
      content: PluginPermissionsModal,
      props: {
        permissions: preview.permissions,
        diff: current ? diffPermissions(current.permissions, preview.permissions) : null,
        confirmLabel: current ? t('common.actions.update') : t('plugins.install'),
        onConfirm: () => installReviewedFile(source, preview, target),
      },
    })
  }

  /** reads an uploaded file and asks the operator to approve its permissions */
  async function reviewFile(file: File, target: Plugin | null): Promise<void> {
    try {
      const source = await file.text()
      const preview = await api.plugins.previewFile(source)
      const current = options.findPlugin(preview.id)
      if (!current && preview.permissions.docker && !(await ensureDockerConfigured())) {
        openDockerRequired(preview.display_name, () => showFilePermissions(source, preview, current, target))
        return
      }
      showFilePermissions(source, preview, current, target)
    } catch (e) {
      toast.error(getErrorMessage(e))
    }
  }

  function updateFromFile(plugin: Plugin): void {
    const input = document.createElement('input')
    input.type = 'file'
    input.accept = '.lua'
    input.onchange = () => {
      const file = input.files?.[0]
      if (file) void reviewFile(file, plugin)
    }
    input.click()
  }

  function handleAction(plugin: Plugin, id: string, anchor: HTMLElement): void {
    switch (id) {
      case 'update_file':
        updateFromFile(plugin)
        break
      case 'delete':
        void deletePlugin(plugin, anchor)
        break
    }
  }

  async function installVersion(
    repoId: string,
    path: string,
    version: PluginVersion,
    approvedDigest: string,
    plugin: Plugin | null,
    force: boolean,
  ): Promise<boolean> {
    const key = `${repoId}:${path}:${version.commit}`
    if (updatingKeys.includes(key)) return false
    updatingKeys = [...updatingKeys, key]
    try {
      const rec = await api.plugins.installFromRepo(repoId, path, approvedDigest, version.commit, { force })
      toast.success(tx('plugins.toast.updated', { name: plugin?.display_name ?? rec.display_name, version: version.version }))
      options.onPluginSaved(rec)
      await options.onUpdatesRefresh()
      return true
    } catch (e) {
      toast.error(getErrorMessage(e))
      return false
    } finally {
      updatingKeys = updatingKeys.filter((item) => item !== key)
    }
  }

  function reviewOrInstallVersion(
    row: PluginRow,
    repoId: string,
    path: string,
    version: PluginVersion,
    plugin: Plugin | null,
  ): void {
    const permissions = version.permissions
    if (!permissions || version.compatibility?.compatible === false) return
    const downgrade = Boolean(plugin && plugin.compatibility.compatible && isVersionDowngrade(plugin.version, version.version))
    const confirmLabel = !plugin ? t('plugins.install') : downgrade ? t('plugins.rollback') : t('common.actions.update')
    if (!plugin || downgrade || permissionsChanged(plugin.permissions, permissions)) {
      modal.open({
        title: plugin?.display_name ?? path,
        subtitle: plugin ? `v${plugin.version} -> v${version.version}` : `v${version.version}`,
        size: 'md',
        severity: 'medium',
        content: PluginPermissionsModal,
        props: {
          ...rowModalProps(row),
          permissions,
          diff: plugin ? diffPermissions(plugin.permissions, permissions) : null,
          warning: downgrade ? t('plugins.downgrade.warning') : undefined,
          confirmLabel,
          onConfirm: () => installVersion(repoId, path, version, permissions.digest, plugin, downgrade),
        },
      })
      return
    }
    void installVersion(repoId, path, version, plugin.permissions.digest, plugin, false)
  }

  return {
    openDetails,
    reviewOrApply,
    reviewOrInstallVersion,
    updateAll,
    togglePlugin,
    isToggling,
    isInstalling,
    isUpdating,
    handleAction,
    reviewFile,
    get updatingAll(): boolean {
      return updatingAll
    },
    get installingFile(): boolean {
      return installingFile
    },
  }
}
