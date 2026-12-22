// State and loading of the metrics overview: the filters, the usage they select, and the budget or
// limit the Cost and Usage charts follow. Every refresh replaces the data in place; a new filter
// clears it first, so the page never shows numbers of another period.
import { api } from '$lib/api'
import { getErrorMessage } from '$lib/errors'
import { t } from '$lib/i18n.svelte'
import type { Budget, Credential, MetricsFilters, MetricsMeters, MetricsPeriod, MetricsSpend, MetricsUsage, Provider, ProviderMeter, SpendMeasure } from '$lib/types'

export type UsageView = 'requests' | 'tokens' | 'cost' | 'usage'

/** the cost source without a budget or a balance */
export const SPEND_ONLY = 'spend'

/** what a level chart follows */
export type LevelSource =
  | { key: string; kind: 'budget'; budget: Budget }
  | { key: string; kind: 'meter'; meter: ProviderMeter }

/** the loaded history of a source, named by the source and the way it was loaded */
type LevelHistory = { key: string } & ({ spend: MetricsSpend } | { meters: MetricsMeters })

const CURRENCY = /^[A-Z]{3}$/
export const isBalance = (meter: ProviderMeter): boolean => CURRENCY.test(meter.unit)

const meterKey = (meter: ProviderMeter): string => `meter:${meter.provider_id}/${meter.key}`

/** the lowest share left over the scopes of a meter, null when no scope reports one */
function lowestShare(meter: ProviderMeter): number | null {
  const shares = meter.scopes.flatMap((scope) => (scope.fraction === undefined ? [] : [scope.fraction]))
  return shares.length === 0 ? null : Math.min(...shares)
}

export class Overview {
  filters = $state.raw<MetricsFilters>({ provider_id: '', period: 'hour', offset: 0 })
  view = $state<UsageView>('requests')
  /** what "Spend only" adds up */
  measure = $state<SpendMeasure>('charge')
  /** one line per scope of a meter, instead of all of them together */
  each = $state(false)
  /** null while the first load for the filters runs */
  usage = $state.raw<MetricsUsage | null>(null)
  /** the bounds of the last loaded period; they stay while another one loads */
  bounds = $state.raw<MetricsPeriod | null>(null)
  providers = $state.raw<Provider[]>([])
  credentials = $state.raw<Credential[]>([])
  error = $state('')

  #budgets = $state.raw<Budget[] | null>(null)
  #meters = $state.raw<ProviderMeter[] | null>(null)
  #history = $state.raw<LevelHistory | null>(null)
  #pickedCost = $state('')
  #pickedMeter = $state('')

  #latestRequest = 0
  #pending = 0
  #namesLoaded = false
  // A period the user picked stays. Until then every provider opens on the shortest period that
  // holds its last request.
  #periodPicked = false
  #periodKnown = false

  readonly #inScope = (providerId: string): boolean => this.filters.provider_id === '' || providerId === this.filters.provider_id

  /** budgets, router-wide ones first, then balances */
  readonly costSources = $derived.by<LevelSource[]>(() => [
    ...(this.#budgets ?? [])
      .filter((budget) => this.#inScope(budget.provider_id))
      .sort((a, b) => Number(a.provider_id + a.token_id !== '') - Number(b.provider_id + b.token_id !== '') || a.name.localeCompare(b.name))
      .map((budget): LevelSource => ({ key: `budget:${budget.id}`, kind: 'budget', budget })),
    ...this.#scopedMeters
      .filter((meter) => isBalance(meter) && meter.scopes.some((scope) => scope.remaining !== undefined))
      .map((meter): LevelSource => ({ key: meterKey(meter), kind: 'meter', meter })),
  ])

  /** limits with a known share, the tightest first */
  readonly meterSources = $derived.by<LevelSource[]>(() =>
    this.#scopedMeters
      .flatMap((meter) => {
        const share = isBalance(meter) ? null : lowestShare(meter)
        return share === null ? [] : [{ meter, share }]
      })
      .sort((a, b) => a.share - b.share)
      .map(({ meter }): LevelSource => ({ key: meterKey(meter), kind: 'meter', meter })),
  )

  /** the source of the shown view; null for "Spend only" and for a view without one */
  readonly source = $derived.by<LevelSource | null>(() => {
    if (this.view === 'cost') {
      if (this.#pickedCost === SPEND_ONLY) return null
      return this.costSources.find((source) => source.key === this.#pickedCost) ?? this.costSources[0] ?? null
    }
    if (this.view === 'usage') return this.meterSources.find((source) => source.key === this.#pickedMeter) ?? this.meterSources[0] ?? null
    return null
  })

  /** the source has several scopes with a history of their own */
  readonly splittable = $derived(this.view === 'usage' && this.source?.kind === 'meter' && this.source.meter.scopes.length > 1)
  readonly split = $derived(this.splittable && this.each)

  /** the lists behind the pickers of the shown view are loaded */
  readonly sourcesLoaded = $derived(this.view === 'cost' ? this.#budgets !== null && this.#meters !== null : this.#meters !== null)

  /** the history of the shown source, null while it loads */
  readonly history = $derived(this.source !== null && this.#history?.key === this.#historyKey(this.source) ? this.#history : null)

  get #scopedMeters(): ProviderMeter[] {
    return (this.#meters ?? []).filter((meter) => !meter.hidden && this.#inScope(meter.provider_id))
  }

  #historyKey(source: LevelSource): string {
    const { period, offset } = this.filters
    return `${source.key}|${this.split ? 'each' : 'pooled'}|${period}|${offset}`
  }

  /** loads the data, for the first time or again; a tick of the live timer waits for the one before it */
  async refresh(options: { live?: boolean } = {}): Promise<void> {
    if (options.live && this.#pending > 0) return
    const request = ++this.#latestRequest
    const current = (): boolean => request === this.#latestRequest
    this.#pending++
    try {
      await this.#load(current)
      if (current()) this.error = ''
    } catch (failure) {
      if (current()) this.error = `${t('metrics.load_data.error')}: ${getErrorMessage(failure)}`
    } finally {
      this.#pending--
    }
  }

  async filter(change: Partial<MetricsFilters>): Promise<void> {
    this.filters = { ...this.filters, ...change }
    this.usage = null
    if (change.period !== undefined) this.#periodPicked = true
    this.#periodKnown = this.#periodPicked
    await this.refresh()
  }

  async show(view: UsageView): Promise<void> {
    this.view = view
    await this.refresh()
  }

  async pickSource(key: string): Promise<void> {
    if (this.view === 'cost') this.#pickedCost = key
    else this.#pickedMeter = key
    await this.refresh()
  }

  async splitScopes(each: boolean): Promise<void> {
    this.each = each
    await this.refresh()
  }

  /** A newer refresh takes over at every await: each step it repeats is still open. */
  async #load(current: () => boolean): Promise<void> {
    if (!this.#namesLoaded) {
      const [providers, credentials] = await Promise.all([api.providers.list(), api.credentials.list()])
      if (!current()) return
      this.providers = providers
      this.credentials = credentials
      this.#namesLoaded = true
    }
    if (!this.#periodKnown) {
      const { period, offset } = await api.metrics.lastActivity(this.filters.provider_id)
      if (!current()) return
      this.filters = { ...this.filters, period, offset }
      this.#periodKnown = true
    }
    const view = this.view
    const [usage, budgets, meters] = await Promise.all([
      api.metrics.usage(this.filters),
      view === 'cost' ? api.budgets.list() : this.#budgets,
      view === 'cost' || view === 'usage' ? api.meters.list() : this.#meters,
    ])
    if (!current()) return
    this.usage = usage
    this.bounds = usage
    this.#budgets = budgets
    this.#meters = meters

    const source = this.source
    if (source === null) return
    const key = this.#historyKey(source)
    const { period, offset } = this.filters
    const history: LevelHistory = source.kind === 'budget'
      ? { key, spend: await api.metrics.spend(source.budget.id, period, offset) }
      : {
          key,
          meters: await api.metrics.meters({
            provider_id: source.meter.provider_id, meter: source.meter.key, aggregate: this.split ? 'each' : 'pooled', period, offset,
          }),
        }
    if (current()) this.#history = history
  }
}
