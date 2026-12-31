import { api } from '$lib/api'
import { confirmAt, modal, toast } from '@fuckyouryan/fui'
import DockerWizard from '../../../components/domain/DockerWizard.svelte'
import DockerRequiredModal from './DockerRequiredModal.svelte'
import { getErrorMessage } from '$lib/errors'
import { t, tx } from '$lib/i18n.svelte'
import type { PluginRow } from '$lib/plugin-search'
import type { Plugin, PluginUpdate, PluginVersion } from '$lib/types'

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

  async function ensureDockerForInstall(row: PluginRow, onReady?: () => void): Promise<boolean> {
    if (!row.permissions?.docker) return true
    if (installingKeys.includes(row.key)) return false
    installingKeys = [...installingKeys, row.key]
    try {
      if (!(await ensureDockerConfigured())) {
        openDockerRequired(row.name, () => {
          if (onReady) onReady()
          else void install(row)
        })
        return false
      }
      return true
    } catch (e) {
      toast.error(getErrorMessage(e))
      return false
    } finally {
      installingKeys = installingKeys.filter((key) => key !== row.key)
    }
  }

  async function install(row: PluginRow): Promise<boolean> {
    const file = row.file
    if (!file || installingKeys.includes(row.key)) return false
    installingKeys = [...installingKeys, row.key]
    try {
      options.onPluginSaved(await api.plugins.installFromRepo(file.repo_id, file.path, file.commit))
      await options.onUpdatesRefresh()
      return true
    } catch (e) {
      toast.error(getErrorMessage(e))
      return false
    } finally {
      installingKeys = installingKeys.filter((key) => key !== row.key)
    }
  }

  async function updatePlugin(row: PluginRow): Promise<boolean> {
    const { plugin, update } = row
    if (!plugin || !update || updatingKeys.includes(row.key)) return false
    updatingKeys = [...updatingKeys, row.key]
    try {
      const rec = await api.plugins.installFromRepo(update.repo_id, update.path, update.commit)
      toast.success(
        update.libraries.length > 0
          ? tx('plugins.toast.libraries_updated', { name: plugin.display_name })
          : tx('plugins.toast.updated', { name: plugin.display_name, version: update.latest }),
      )
      options.onPluginSaved(rec)
      await options.onUpdatesRefresh()
      return true
    } catch (e) {
      toast.error(getErrorMessage(e))
      return false
    } finally {
      updatingKeys = updatingKeys.filter((key) => key !== row.key)
    }
  }

  async function updateAll(rows: PluginRow[]): Promise<void> {
    if (updatingAll) return
    const items = rows.filter(
      (row): row is PluginRow & { plugin: Plugin; update: PluginUpdate } =>
        Boolean(row.plugin && row.update && row.update.update_available && row.update.compatibility?.compatible !== false),
    )
    if (items.length === 0) return
    updatingAll = true
    const failures: string[] = []
    let succeeded = 0
    try {
      for (const { plugin, update } of items) {
        try {
          const rec = await api.plugins.installFromRepo(update.repo_id, update.path, update.commit)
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

  async function installUploadedFile(source: string, target: Plugin | null): Promise<boolean> {
    if (installingFile) return false
    installingFile = true
    try {
      const rec = await api.plugins.installFile(source)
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

  /** reads an uploaded file, checks Docker availability if needed, and installs it */
  async function reviewFile(file: File, target: Plugin | null): Promise<void> {
    try {
      const source = await file.text()
      const preview = await api.plugins.previewFile(source)
      const current = options.findPlugin(preview.id)
      if (!current && preview.permissions.docker && !(await ensureDockerConfigured())) {
        openDockerRequired(preview.display_name, () => void installUploadedFile(source, target))
        return
      }
      await installUploadedFile(source, target)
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
    plugin: Plugin | null,
    force: boolean,
  ): Promise<boolean> {
    const key = `${repoId}:${path}:${version.commit}`
    if (updatingKeys.includes(key)) return false
    updatingKeys = [...updatingKeys, key]
    try {
      const rec = await api.plugins.installFromRepo(repoId, path, version.commit, { force })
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

  return {
    ensureDockerForInstall,
    install,
    updatePlugin,
    installVersion,
    updateAll: (rows: PluginRow[]) => void updateAll(rows),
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
