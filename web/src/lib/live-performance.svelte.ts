// The latest performance sample. The dashboard reads it on every page, not only on the Performance
// tab: the reads keep the backend sampler running, so the tab always opens on current numbers.
import { api } from './api'
import { getErrorMessage } from './errors'
import type { PerformanceSnapshot } from './types'

// The backend samples at the same interval and answers with its latest sample.
const INTERVAL = 5000
// A stale sample is the last one before the backend stopped sampling: the fresh one follows within seconds.
const STALE_RETRY = 1000

class LivePerformance {
  snapshot = $state.raw<PerformanceSnapshot | null>(null)
  error = $state('')

  /** reads until the returned function runs; a hidden browser tab pauses, a shown one reads at once */
  start(): () => void {
    let stopped = false
    let pending = false
    let retryTimer: number | undefined

    const load = async (): Promise<void> => {
      if (pending || stopped || document.hidden) return
      pending = true
      clearTimeout(retryTimer)
      try {
        const snapshot = await api.metrics.performance()
        if (stopped) return
        this.snapshot = snapshot
        this.error = ''
        if (snapshot.stale) retryTimer = window.setTimeout(() => void load(), STALE_RETRY)
      } catch (failure) {
        if (!stopped) this.error = getErrorMessage(failure)
      } finally {
        pending = false
      }
    }
    const resume = (): void => void load()

    void load()
    const timer = window.setInterval(resume, INTERVAL)
    document.addEventListener('visibilitychange', resume)
    return () => {
      stopped = true
      clearInterval(timer)
      clearTimeout(retryTimer)
      document.removeEventListener('visibilitychange', resume)
      this.snapshot = null
      this.error = ''
    }
  }
}

export const livePerformance = new LivePerformance()
