import { api } from '$lib/api'
import { confirmAt, modal, toast } from '@fuckyouryan/fui'
import DockerWizard from '../../../components/domain/DockerWizard.svelte'
import { getErrorMessage } from '$lib/errors'
import { t, tx } from '$lib/i18n.svelte'
import type { PluginRow } from '$lib/plugin-search'
import type { Plugin, PluginPreview } from '$lib/types'

/** an uploaded file waiting for the operator to approve its permissions */
export interface PendingFile {
  source: string
  preview: PluginPreview
  /** the installed plugin with the same id, compared against */
  current: Plugin | null
  /** the plugin the operator chose Update From File on */
  target: Plugin | null
  anchor?: HTMLElement
}

/**
 * Plugin actions for the Plugins page: install, update, toggle, delete and file upload.
 * Mutations report back through onPluginSaved/onPluginRemoved; no full reload.
 */
export function createPluginState(options: {
  onPluginSaved: (plugin: Plugin) => void
  onPluginRemoved: (id: string) => void
  onUpdatesRefresh: () => Promise<void>
  onError: (message: string) => void
  findPlugin: (id: string) => Plugin | null
}) {
  let pendingFile = $state<PendingFile | null>(null)
  let installingFile = $state(false)
  let togglingIds = $state<string[]>([])
  let installingKeys = $state<string[]>([])

  function isToggling(id: string): boolean {
    return togglingIds.includes(id)
  }

  function isInstalling(key: string): boolean {
    return installingKeys.includes(key)
  }

  /** applies the switch; false when the plugin keeps its state */
  async function togglePlugin(plugin: Plugin, enabled: boolean): Promise<boolean> {
    if (togglingIds.includes(plugin.id)) return false
    togglingIds = [...togglingIds, plugin.id]
    try {
      if (enabled && plugin.permissions.docker && !(await api.docker.connection()).endpoint) {
        openDockerSetup(plugin)
        return false
      }
      const rec = await api.plugins.update(plugin.id, { disabled: !enabled })
      options.onPluginSaved(rec)
      return true
    } catch (e) {
      options.onError(getErrorMessage(e))
      return false
    } finally {
      togglingIds = togglingIds.filter((id) => id !== plugin.id)
    }
  }

  /** a Docker plugin turns on once a Docker host is set up */
  function openDockerSetup(plugin: Plugin): void {
    modal.open({
      title: t('settings.docker.wizard.title'),
      content: DockerWizard,
      size: 'md',
      severity: 'medium',
      props: { onComplete: () => void togglePlugin(plugin, true) },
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
      options.onError(getErrorMessage(e))
    }
  }

  /** installs a catalog file when it requests the approved permissions */
  async function install(row: PluginRow, approvedDigest: string): Promise<void> {
    const file = row.file
    if (!file || installingKeys.includes(row.key)) return
    installingKeys = [...installingKeys, row.key]
    try {
      options.onPluginSaved(await api.plugins.installFromRepo(file.repo_id, file.path, approvedDigest))
      await options.onUpdatesRefresh()
    } catch (e) {
      options.onError(getErrorMessage(e))
    } finally {
      installingKeys = installingKeys.filter((key) => key !== row.key)
    }
  }

  /** installs the store version when it requests the approved permissions */
  async function updatePlugin(row: PluginRow, approvedDigest: string): Promise<void> {
    const { plugin, update } = row
    if (!plugin || !update) return
    try {
      const rec = await api.plugins.installFromRepo(update.repo_id, update.path, approvedDigest)
      toast.success(tx('plugins.toast.updated', { name: plugin.display_name, version: update.latest }))
      options.onPluginSaved(rec)
      await options.onUpdatesRefresh()
    } catch (e) {
      options.onError(getErrorMessage(e))
    }
  }

  let updatingAll = $state(false)

  async function updateAll(rows: PluginRow[]): Promise<void> {
    if (updatingAll) return
    const pending = rows.flatMap(({ plugin, update }) => (plugin && update ? [{ plugin, update }] : []))
    if (pending.length === 0) return
    updatingAll = true
    const failures: string[] = []
    let succeeded = 0
    try {
      for (const { plugin, update } of pending) {
        try {
          // Without a review only updates that keep the approved permissions install.
          const rec = await api.plugins.installFromRepo(update.repo_id, update.path, plugin.permissions.digest)
          options.onPluginSaved(rec)
          succeeded++
        } catch (e) {
          failures.push(`${plugin.display_name}: ${getErrorMessage(e)}`)
        }
      }
      await options.onUpdatesRefresh()
      if (failures.length === 0) {
        toast.success(tx('plugins.toast.updated_many', { count: succeeded }))
      } else {
        options.onError(failures.join('\n'))
      }
    } finally {
      updatingAll = false
    }
  }

  /** reads an uploaded file and asks the operator to approve its permissions */
  async function reviewFile(file: File, target: Plugin | null, anchor?: HTMLElement): Promise<void> {
    try {
      const source = await file.text()
      const preview = await api.plugins.previewFile(source)
      pendingFile = { source, preview, current: options.findPlugin(preview.id), target, anchor }
    } catch (e) {
      options.onError(getErrorMessage(e))
    }
  }

  async function installReviewedFile(): Promise<void> {
    const pending = pendingFile
    if (!pending || installingFile) return
    installingFile = true
    try {
      const rec = await api.plugins.installFile(pending.source, pending.preview.permissions.digest)
      pendingFile = null
      if (pending.target && rec.id !== pending.target.id) {
        toast.success(tx('plugins.toast.installed_separately', { name: rec.display_name, version: rec.version }))
      } else if (pending.target) {
        toast.success(tx('plugins.toast.updated', { name: rec.display_name, version: rec.version }))
      }
      options.onPluginSaved(rec)
    } catch (e) {
      options.onError(getErrorMessage(e))
    } finally {
      installingFile = false
    }
  }

  function updateFromFile(plugin: Plugin, anchor?: HTMLElement): void {
    const input = document.createElement('input')
    input.type = 'file'
    input.accept = '.lua'
    input.onchange = () => {
      const file = input.files?.[0]
      if (file) void reviewFile(file, plugin, anchor)
    }
    input.click()
  }

  function handleAction(plugin: Plugin, id: string, anchor: HTMLElement): void {
    switch (id) {
      case 'update_file':
        updateFromFile(plugin, anchor)
        break
      case 'delete':
        void deletePlugin(plugin, anchor)
        break
    }
  }

  return {
    install,
    updatePlugin,
    updateAll,
    togglePlugin,
    isToggling,
    isInstalling,
    handleAction,
    reviewFile,
    installReviewedFile,
    get updatingAll(): boolean {
      return updatingAll
    },
    get pendingFile(): PendingFile | null {
      return pendingFile
    },
    set pendingFile(v: PendingFile | null) {
      pendingFile = v
    },
    get installingFile(): boolean {
      return installingFile
    }
  }
}
