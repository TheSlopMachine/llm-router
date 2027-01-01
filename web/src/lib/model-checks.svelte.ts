// Model tests shared by the provider's model list and the global one: the probe runner,
// live in-flight state, and toasts. Persisted check outcomes live on the backend per
// (provider, model, credential).
import { toast } from '@fuckyouryan/fui'
import { api } from './api'
import { hasModalities } from './capabilities'
import { getErrorMessage } from './errors'
import { t, tb, tx } from './i18n.svelte'
import type { ModelAccountStatus, TestResult } from './types'

/** what a model test needs; both lists map their rows to it */
export interface CheckTarget {
  providerId: string
  name: string
  probeEndpoint: string
  /** this router serves the model; a model only network nodes offer is theirs to check */
  local: boolean
  disabled: boolean
  inputModalities?: string[]
  outputModalities?: string[]
  status: ModelAccountStatus
}

type Modalities = { input_modalities: string[]; output_modalities: string[] }

export interface ProbeOutcome {
  result: TestResult
  /** modalities stored on the model by this probe */
  verified?: Modalities
  /** the modalities write failed; the model itself works */
  writeError?: string
}

export interface RunOutcome {
  tested: number
  failedCount: number
  skippedCount: number
  /** models whose failure proves them missing or unavailable */
  failing: CheckTarget[]
  /** models already disabled by the backend during single-account probing */
  disabledCount: number
  cancelled: boolean
}

export type BatchRetestMode = 'new_or_failed' | 'all'

export interface BatchPlan {
  mode: BatchRetestMode
  targets: CheckTarget[]
}

/** Batch re-tests skip non-local, disabled, and billed media models. */
export function isBatchCheckEligible(target: CheckTarget): boolean {
  return target.local && !target.disabled && target.probeEndpoint !== 'video' && target.probeEndpoint !== 'image'
}

const VERIFIED_MODALITIES: Record<string, { in: string[]; out: string[] }> = {
  chat: { in: ['text'], out: ['text'] },
  vision: { in: ['text', 'image'], out: ['text'] },
  speech: { in: ['text'], out: ['audio'] },
  transcription: { in: ['audio'], out: ['text'] },
  image: { in: ['text'], out: ['image'] },
  embeddings: { in: ['text'], out: ['embedding'] },
  video: { in: ['text'], out: ['video'] },
}

function union(a: string[] | undefined, b: string[]): string[] {
  return [...new Set([...(a ?? []), ...b])]
}

/** the summary names the verdict; the error carries the upstream's own words */
export function failureReason(result: TestResult): string {
  const summary = result.summary ? tb(result.summary) : t('credentials.probe_failed')
  if (!result.error || result.error === result.summary) return summary
  return tx('models.test.reason', { summary, reason: result.error })
}

/** Only model failures disable a model. Credential, provider, and transport errors never do. */
export function isFailingModel(result: TestResult): boolean {
  return result.code === 'model_unavailable' || result.code === 'not_found'
}

/** Skipped probes (no probe for the model family or provider) never count as errors. */
export function isSkippedResult(result: TestResult): boolean {
  return result.code === 'skipped' || result.code === 'unsupported'
}

/** sort key of the status column: healthy, limited, failed, unavailable, skipped, unchecked */
export function statusOrder(status: ModelAccountStatus): number {
  switch (status.state) {
    case 'healthy': return 0
    case 'limited': return 1
    case 'failed': return 2
    case 'unavailable': return 3
    case 'skipped': return 4
    case 'unchecked': return 5
  }
}

/** one toast for one model test */
export function reportTest(name: string, result: TestResult, disabled = 0): void {
  if (result.ok) {
    toast.success(tx('models.test.ok', { name, ms: result.latency_ms }))
    return
  }
  if (isSkippedResult(result)) {
    toast.info(tx('models.test.skipped', { name, reason: failureReason(result) }))
    return
  }
  let text = tx('models.test.failed', { name, reason: failureReason(result) })
  if (disabled > 0) text += ' ' + tx('models.test.disabled', { count: disabled })
  toast.error(text)
}

/** one toast per check of several models: the picked ones or all of them */
export function reportCheck(tested: number, failed: number, disabled: number, skipped = 0): void {
  if (tested === 0) return
  if (failed === 0 && skipped === 0) {
    toast.success(tx('models.test.batch_ok', { count: tested }))
    return
  }
  if (failed === 0) {
    toast.info(tx('models.test.batch_skipped', { count: tested, ok: tested - skipped, skipped }))
    return
  }
  let text = tx('models.test.batch_failed', { count: tested, ok: tested - failed - skipped, failed })
  if (skipped > 0) text += ' ' + tx('models.test.skipped_count', { count: skipped })
  if (disabled > 0) text += ' ' + tx('models.test.disabled', { count: disabled })
  toast.error(text)
}

export class ModelChecks {
  /** a check run is going; starting another one cancels it */
  testing = $state(false)
  /** the list shows only the models of the running check; its own filters wait until it ends */
  batchShown = $state(false)
  /** "provider/model" keys of the running check */
  #batch = $state.raw<ReadonlySet<string>>(new Set())
  #cancelled = false
  #running = $state<Record<string, true>>({})

  isRunning(providerId: string, name: string): boolean {
    return this.#running[`${providerId}/${name}`] === true
  }

  get batchSize(): number {
    return this.#batch.size
  }

  inBatch(providerId: string, name: string): boolean {
    return this.#batch.has(`${providerId}/${name}`)
  }

  /**
   * Plans the next batch test: never checked and non-healthy models come first.
   * Without any, it takes all eligible models.
   */
  batchPlan(targets: CheckTarget[]): BatchPlan {
    const newOrFailed: CheckTarget[] = []
    const eligible: CheckTarget[] = []
    for (const target of targets) {
      if (!isBatchCheckEligible(target)) continue
      eligible.push(target)
      if (target.status.state !== 'healthy' && target.status.state !== 'skipped') newOrFailed.push(target)
    }
    if (newOrFailed.length > 0) return { mode: 'new_or_failed', targets: newOrFailed }
    return { mode: 'all', targets: eligible }
  }

  /** Stops a run whose page closed: no one is left to see its results or cancel it. */
  cancel(): void {
    if (this.testing) this.#cancelled = true
  }

  async probe(target: CheckTarget, credentialId?: string): Promise<ProbeOutcome> {
    const key = `${target.providerId}/${target.name}`
    this.#running = { ...this.#running, [key]: true }
    const outcome: ProbeOutcome = { result: { ok: false, latency_ms: 0 } }
    try {
      outcome.result = await api.models.test(key, target.probeEndpoint, credentialId)
      if (outcome.result.ok && !hasModalities(target)) {
        // Rows with plugin-declared modalities skip this: the probe only proves liveness, and a
        // redundant write would mask model_specs.
        const verified = VERIFIED_MODALITIES[target.probeEndpoint] ?? VERIFIED_MODALITIES.chat
        const modalities = {
          input_modalities: union(target.inputModalities, verified.in),
          output_modalities: union(target.outputModalities, verified.out),
        }
        try {
          await api.models.setOverride(target.providerId, target.name, modalities)
          outcome.verified = modalities
        } catch (e) {
          outcome.writeError = getErrorMessage(e)
        }
      }
    } catch (e) {
      outcome.result = { ok: false, latency_ms: 0, error: getErrorMessage(e) }
    }
    const rest = { ...this.#running }
    delete rest[key]
    this.#running = rest
    return outcome
  }

  /**
   * Probes the targets one after another. A second call while a run is going cancels it and
   * returns undefined. A picked list is probed whole; an unpicked one skips disabled models and
   * the priced media generations (each video job bills on render, each image bills per image).
   */
  async run(
    targets: CheckTarget[],
    options: { picked: boolean; credentialId?: string; onProbed?: (target: CheckTarget, outcome: ProbeOutcome) => void },
  ): Promise<RunOutcome | undefined> {
    if (this.testing) {
      this.#cancelled = true
      return undefined
    }
    const outcome: RunOutcome = { tested: 0, failedCount: 0, skippedCount: 0, failing: [], disabledCount: 0, cancelled: false }
    const batch = targets.filter((target) =>
      options.picked ? target.local : isBatchCheckEligible(target),
    )
    if (batch.length === 0) return outcome
    this.testing = true
    this.#cancelled = false
    this.#batch = new Set(batch.map((target) => `${target.providerId}/${target.name}`))
    this.batchShown = true
    try {
      for (const target of batch) {
        if (this.#cancelled) break
        const probed = await this.probe(target, options.credentialId)
        options.onProbed?.(target, probed)
        outcome.tested++
        if (probed.result.disabled) outcome.disabledCount++
        if (!probed.result.ok) {
          if (isSkippedResult(probed.result)) {
            outcome.skippedCount++
          } else {
            outcome.failedCount++
            if (isFailingModel(probed.result)) outcome.failing.push(target)
          }
        }
      }
      outcome.cancelled = this.#cancelled
    } finally {
      this.testing = false
      this.#cancelled = false
      this.batchShown = false
      this.#batch = new Set()
    }
    return outcome
  }
}
