// Model tests shared by the provider's model list and the global one: the probe, the check
// records kept in this browser, and the toasts. A model is addressed by its provider id and name,
// so a test from either page shows on both.
import { toast } from '@fuckyouryan/fui'
import { createSubscriber } from 'svelte/reactivity'
import { api } from './api'
import { hasModalities } from './capabilities'
import { getErrorMessage } from './errors'
import { t, tb, tx } from './i18n.svelte'
import { Persisted, persistedKeys, removePersisted } from './persisted.svelte'
import type { TestResult } from './types'

export type CheckRecord = { result: TestResult; at: string }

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
  /** models whose failure proves them missing or unavailable */
  failing: CheckTarget[]
  cancelled: boolean
}

export type BatchRetestMode = 'new_or_failed' | 'outdated'

export interface BatchPlan {
  mode: BatchRetestMode
  targets: CheckTarget[]
  hasEligible: boolean
}

export const MODEL_RETEST_COOLDOWN_MS = 15 * 60 * 1000

const STORE_PREFIX = 'llm-router:model-checks:'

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

/** one toast for one model test */
export function reportTest(name: string, result: TestResult, disabled = 0): void {
  if (result.ok) {
    toast.success(tx('models.test.ok', { name, ms: result.latency_ms }))
    return
  }
  let text = tx('models.test.failed', { name, reason: failureReason(result) })
  if (disabled > 0) text += ' ' + tx('models.test.disabled', { count: disabled })
  toast.error(text)
}

/** one toast per check of several models: the picked ones or all of them */
export function reportCheck(tested: number, failed: number, disabled: number): void {
  if (tested === 0) return
  let text = failed === 0
    ? tx('models.test.batch_ok', { count: tested })
    : tx('models.test.batch_failed', { count: tested, ok: tested - failed, failed })
  if (disabled > 0) text += ' ' + tx('models.test.disabled', { count: disabled })
  if (failed === 0) toast.success(text)
  else toast.error(text)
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
  // one store per provider, created when first needed; the key is the one the provider page used
  #stores = new Map<string, Persisted<Record<string, CheckRecord>>>()
  // Re-evaluates cooldown-dependent UI state while a page is mounted.
  #subscribeNow = createSubscriber((update) => {
    const timer = setInterval(update, 15_000)
    return () => clearInterval(timer)
  })

  #store(providerId: string): Persisted<Record<string, CheckRecord>> {
    let store = this.#stores.get(providerId)
    if (store === undefined) {
      store = new Persisted<Record<string, CheckRecord>>(`${STORE_PREFIX}${providerId}`, {}, {
        parse: (stored) => JSON.parse(stored) as Record<string, CheckRecord>,
        serialize: (value) => JSON.stringify(value),
      })
      this.#stores.set(providerId, store)
    }
    return store
  }

  record(providerId: string, name: string): CheckRecord | undefined {
    return this.#store(providerId).value[name]
  }

  /** sort key of the status column: working, failed, never checked */
  statusOrder(providerId: string, name: string): number {
    const record = this.record(providerId, name)
    if (!record) return 2
    return record.result.ok ? 0 : 1
  }

  isRunning(providerId: string, name: string): boolean {
    return this.#running[`${providerId}/${name}`] === true
  }

  get batchSize(): number {
    return this.#batch.size
  }

  inBatch(providerId: string, name: string): boolean {
    return this.#batch.has(`${providerId}/${name}`)
  }

  #isFreshPassing(target: CheckTarget, now: number): boolean {
    const record = this.record(target.providerId, target.name)
    if (!record || !record.result.ok) return false
    const checkedAt = Date.parse(record.at)
    return Number.isFinite(checkedAt) && now - checkedAt < MODEL_RETEST_COOLDOWN_MS
  }

  /**
   * Plans the next batch test: never checked and failed models come first, whatever their age.
   * Without any, it takes the outdated ones: passing, but checked before the cooldown.
   */
  batchPlan(targets: CheckTarget[]): BatchPlan {
    this.#subscribeNow()
    const now = Date.now()
    const newOrFailed: CheckTarget[] = []
    const outdated: CheckTarget[] = []
    let hasEligible = false
    for (const target of targets) {
      if (!isBatchCheckEligible(target)) continue
      hasEligible = true
      const record = this.record(target.providerId, target.name)
      if (!record || !record.result.ok) newOrFailed.push(target)
      else if (!this.#isFreshPassing(target, now)) outdated.push(target)
    }
    if (newOrFailed.length > 0) return { mode: 'new_or_failed', targets: newOrFailed, hasEligible }
    return { mode: 'outdated', targets: outdated, hasEligible }
  }

  #remember(providerId: string, name: string, result: TestResult): void {
    const store = this.#store(providerId)
    store.value = { ...store.value, [name]: { result, at: new Date().toISOString() } }
  }

  /**
   * Drops the records of models the provider no longer lists. Records are kept across visits, so
   * without this every model a provider ever listed would stay. An empty list keeps them: a failed
   * discovery is no proof the models are gone.
   */
  retainModels(providerId: string, names: string[]): void {
    if (names.length === 0) return
    const listed = new Set(names)
    const store = this.#store(providerId)
    const kept = Object.fromEntries(Object.entries(store.value).filter(([name]) => listed.has(name)))
    if (Object.keys(kept).length !== Object.keys(store.value).length) store.value = kept
  }

  /** Drops the records of providers that no longer exist. */
  retainProviders(providerIds: Set<string>): void {
    for (const key of persistedKeys(STORE_PREFIX)) {
      const providerId = key.slice(STORE_PREFIX.length)
      if (providerIds.has(providerId)) continue
      this.#stores.delete(providerId)
      removePersisted(key)
    }
  }

  /** Stops a run whose page closed: no one is left to see its results or cancel it. */
  cancel(): void {
    if (this.testing) this.#cancelled = true
  }

  /** keeps the checks of models a provider import tested */
  rememberAll(providerId: string, results: Record<string, TestResult>): void {
    for (const [name, result] of Object.entries(results)) this.#remember(providerId, name, result)
  }

  async probe(target: CheckTarget): Promise<ProbeOutcome> {
    const key = `${target.providerId}/${target.name}`
    this.#running = { ...this.#running, [key]: true }
    const outcome: ProbeOutcome = { result: { ok: false, latency_ms: 0 } }
    try {
      outcome.result = await api.models.test(key, target.probeEndpoint)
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
    this.#remember(target.providerId, target.name, outcome.result)
    return outcome
  }

  /**
   * Probes the targets one after another. A second call while a run is going cancels it and
   * returns undefined. A picked list is probed whole; an unpicked one skips disabled models and
   * the priced media generations (each video job bills on render, each image bills per image).
   */
  async run(targets: CheckTarget[], options: { picked: boolean; onProbed?: (target: CheckTarget, outcome: ProbeOutcome) => void }): Promise<RunOutcome | undefined> {
    if (this.testing) {
      this.#cancelled = true
      return undefined
    }
    const outcome: RunOutcome = { tested: 0, failedCount: 0, failing: [], cancelled: false }
    const startedAt = Date.now()
    const batch = targets.filter((target) =>
      options.picked ? target.local : isBatchCheckEligible(target) && !this.#isFreshPassing(target, startedAt),
    )
    if (batch.length === 0) return outcome
    this.testing = true
    this.#cancelled = false
    this.#batch = new Set(batch.map((target) => `${target.providerId}/${target.name}`))
    this.batchShown = true
    try {
      for (const target of batch) {
        if (this.#cancelled) break
        const probed = await this.probe(target)
        options.onProbed?.(target, probed)
        outcome.tested++
        if (!probed.result.ok) {
          outcome.failedCount++
          if (isFailingModel(probed.result)) outcome.failing.push(target)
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
