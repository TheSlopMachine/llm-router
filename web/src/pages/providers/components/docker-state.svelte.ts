// Provider Docker status and polling. Lives on ProviderDetailPage so container readiness
// stays current and retriggers model discovery even when another tab is open.
import { api } from '$lib/api'
import { getErrorMessage } from '$lib/errors'
import { containerTarget, describeWait, dockerBusy, dockerRows, type DockerRow } from '$lib/docker'
import type { DockerContainerStatus, DockerPluginView } from '$lib/types'

export type DockerProviderData = Awaited<ReturnType<typeof api.docker.provider>>

const FAST_POLL_MS = 2000
const SLOW_POLL_EVERY = 8

export class ProviderDockerState {
  readonly providerId: string
  private readonly onReady: () => void
  private wasBusy = false

  pluginId = $state('')
  usesDocker = $state(false)
  view = $state.raw<DockerPluginView | null>(null)
  error = $state('')
  acting = $state(false)

  busy = $derived(dockerBusy(this.view))
  configured = $derived(Boolean(this.view?.connection.endpoint))
  rows = $derived<DockerRow[]>(this.view ? dockerRows(this.view) : [])
  waitText = $derived(this.busy ? describeWait(this.view) : '')

  constructor(providerId: string, onReady: () => void) {
    this.providerId = providerId
    this.onReady = onReady
  }

  apply(data: DockerProviderData | null): void {
    if (!data) return
    this.pluginId = data.plugin_id
    this.usesDocker = data.uses_docker
    this.view = data.view ?? null
    this.error = ''
    this.notify()
  }

  private notify(): void {
    const nowBusy = dockerBusy(this.view)
    if (this.wasBusy && !nowBusy) this.onReady()
    this.wasBusy = nowBusy
  }

  async load(): Promise<void> {
    try {
      const answer = await api.docker.provider(this.providerId)
      this.pluginId = answer.plugin_id
      this.usesDocker = answer.uses_docker
      this.view = answer.view ?? null
      this.error = ''
    } catch (e) {
      this.error = getErrorMessage(e)
    }
    this.notify()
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
      if (!this.usesDocker || document.hidden) return
      ticks++
      if (this.busy || ticks % SLOW_POLL_EVERY === 0) void this.load()
    }, FAST_POLL_MS)
    return () => window.clearInterval(timer)
  }
}
