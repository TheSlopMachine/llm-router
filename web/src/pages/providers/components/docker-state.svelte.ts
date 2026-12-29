// Provider Docker status and polling. Lives on ProviderDetailPage so container readiness
// stays current and retriggers model discovery even when another tab is open.
import { api } from '$lib/api'
import { getErrorMessage } from '$lib/errors'
import { containerTarget, describeWait, dockerBusy, dockerRows, sameDockerLimits, type DockerRow } from '$lib/docker'
import type { DockerContainerStatus, DockerPluginLimits, DockerPluginLimitsUpdate, DockerPluginView } from '$lib/types'

export type DockerProviderData = Awaited<ReturnType<typeof api.docker.provider>>

const FAST_POLL_MS = 2000
const SLOW_POLL_EVERY = 8

export class ProviderDockerState {
  readonly providerId: string
  private readonly onReady: () => void
  private wasBusy = false
  private loadVersion = 0

  pluginId = $state('')
  usesDocker = $state(false)
  view = $state.raw<DockerPluginView | null>(null)
  limits = $state.raw<DockerPluginLimits | null>(null)
  error = $state('')
  acting = $state(false)
  savingLimits = $state(false)

  busy = $derived(dockerBusy(this.view))
  configured = $derived(Boolean(this.view?.connection.endpoint))
  rows = $derived<DockerRow[]>(this.view ? dockerRows(this.view) : [])
  waitText = $derived(this.busy ? describeWait(this.view) : '')
  limitsConfigurable = $derived(this.limits?.configurable === true)
  containerRunning = $derived(this.view?.containers.some((container) => container.state === 'running') === true)

  constructor(providerId: string, onReady: () => void) {
    this.providerId = providerId
    this.onReady = onReady
  }

  apply(data: DockerProviderData | null): void {
    if (!data) return
    this.pluginId = data.plugin_id
    this.usesDocker = data.uses_docker
    this.view = data.view ?? null
    this.setLimits(data.limits === undefined ? null : data.limits)
    this.error = ''
    this.notify()
  }

  private setLimits(next: DockerPluginLimits | null): void {
    if (!sameDockerLimits(this.limits, next)) this.limits = next
  }

  private notify(): void {
    const nowBusy = dockerBusy(this.view)
    if (this.wasBusy && !nowBusy) this.onReady()
    this.wasBusy = nowBusy
  }

  async load(): Promise<void> {
    if (this.savingLimits) return
    const version = ++this.loadVersion
    try {
      const answer = await api.docker.provider(this.providerId)
      if (this.savingLimits || version !== this.loadVersion) return
      this.pluginId = answer.plugin_id
      this.usesDocker = answer.uses_docker
      this.view = answer.view ?? null
      this.setLimits(answer.limits === undefined ? null : answer.limits)
      this.error = ''
    } catch (e) {
      if (this.savingLimits || version !== this.loadVersion) return
      this.error = getErrorMessage(e)
    }
    this.notify()
  }

  async saveLimits(payload: DockerPluginLimitsUpdate): Promise<void> {
    this.savingLimits = true
    this.loadVersion++
    try {
      const saved = await api.docker.saveLimits(this.pluginId, payload)
      this.setLimits(saved)
    } finally {
      this.savingLimits = false
    }
    await this.load()
  }

  async act(container: DockerContainerStatus, actions: Array<'start' | 'stop' | 'remove'>): Promise<void> {
    this.acting = true
    this.error = ''
    try {
      for (const action of actions) await api.docker.action(this.pluginId, action, containerTarget(container))
      await this.load()
    } catch (e) {
      this.error = getErrorMessage(e)
    } finally {
      this.acting = false
    }
  }

  startPolling(): () => void {
    let ticks = 0
    const timer = window.setInterval(() => {
      if (!this.usesDocker || document.hidden || this.savingLimits) return
      ticks++
      if (this.busy || ticks % SLOW_POLL_EVERY === 0) void this.load()
    }, FAST_POLL_MS)
    return () => window.clearInterval(timer)
  }
}
