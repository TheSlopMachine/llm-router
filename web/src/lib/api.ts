import { apiCall as _apiCall, requestError } from './api-client'
import { locale } from './i18n/index'
import { eventsQueryParams } from './events'
import type { BackendTokenRules } from './token-rules'
import type { Credential, CredentialScope } from './types'
import type { EventEntry, EventsQuery, Provider, Token, ProviderStats, TokenUsageInfo, MetricsFilters, MetricsLastActivity, MetricsMeters, MetricsPeriod, MetricsSpend, MetricsUsage, PeriodRangeQuery, Budget, BudgetInput, ProviderMeter, RouterConfiguration, AvailableModel, ProviderSurface, ViewOpenRequest, ViewRender, ViewQuery, ViewRows, Plugin, PluginPreview, PluginRepo, PluginRepoEntry, StoreFile, PluginUpdate, ProviderModel, ModelImport, ProviderVMGroup, TestResult, Proxy, ProxyStatus, ProxySourceInfo, ProxyPool, SectionStats, ClearCategory, ClearStats, OrphanCredential, BackupExportOptions, BackupImportOptions, BackupPreview, BackupImportResult, DockerConnection, DockerConnectionUpdate, DockerConnectionTest, DockerRegistry, DockerTestResult, WSLDistribution, WSLDockerStatus, LocalDocker, LocalDockerSocket, ProviderDocker, DockerLogResult, DockerLogsQuery, DockerPluginLimits, DockerPluginLimitsUpdate, PerformanceSnapshot, DatasetStatus, UpdateStarted, UpdateStatus, Network, NetworkInviteCreated, NetworkInvitePreview, NetworkReachability, NetworkShare, NetworkShareInput } from './types'

const apiCall = _apiCall

function withLocale(path: string): string {
  const separator = path.includes('?') ? '&' : '?'
  return `${path}${separator}locale=${encodeURIComponent(locale())}`
}

function toProvider(raw: Record<string, unknown>): Provider {
  const r = raw as Record<string, unknown>
  const typeKey = (r.type_key as string) ?? (r.type as string) ?? ''
  return {
    id: (r.id as string) ?? '',
    name: (r.name as string) ?? '',
    type: (r.type as string) ?? typeKey,
    type_key: typeKey,
    qualifier: (r.qualifier as string) ?? '',
    config: (r.config as Record<string, unknown>) ?? {},
    auth_type: (r.auth_type as string) ?? '',
    base_url: (r.base_url as string) ?? '',
    icon_url: (r.icon_url as string) ?? '',
    is_ui_readonly: (r.is_ui_readonly as boolean) ?? false,
    is_ui_hidden: (r.is_ui_hidden as boolean) ?? false,
    migrating: (r.migrating as boolean) ?? false,
    migration_failure: (r.migration_failure as string) ?? '',
    disabled: (r.disabled as boolean) ?? false,
    network_nodes: r.network_nodes as number,
  }
}

function toProviderStats(raw: Record<string, unknown>): ProviderStats {
  const r = raw as Record<string, unknown>
  return {
    enabled_model_count: (r.enabled_model_count as number) ?? 0,
    credential_count: (r.credential_count as number) ?? 0,
  }
}

function toEventEntry(raw: Record<string, unknown>): EventEntry {
  const keys = (raw.keys as Array<Record<string, unknown>> | null | undefined) ?? []
  return {
    id: (raw.id as number) ?? 0,
    timestamp: (raw.timestamp as string) ?? '',
    severity: (raw.severity as number) ?? 0,
    message: (raw.message as string) ?? '',
    keys: keys.map((entry) => ({
      key: (entry.key as string) ?? '',
      value: (entry.value as string | null | undefined) ?? null,
    })),
  }
}

function toToken(raw: Record<string, unknown>): Token {
  const r = raw as Record<string, unknown>
  const rules = (r.rules as Record<string, unknown>) ?? {}
  return {
    id: (r.id as string) ?? '',
    name: (r.name as string) ?? '',
    token: r.token as string | undefined,
    token_hash: r.token_hash as string | undefined,
    rules: {
      allowed_providers: (rules.allowed_providers as string[] | null) ?? null,
      allow_all_providers: (rules.allow_all_providers as boolean) ?? false,
      allowed_models: (rules.allowed_models as string[] | null) ?? null,
      allow_all_models: (rules.allow_all_models as boolean) ?? false,
      allowed_credentials: (rules.allowed_credentials as string[] | null) ?? null,
      allow_all_credentials: (rules.allow_all_credentials as boolean) ?? false,
      credential_scopes: (rules.credential_scopes as CredentialScope[] | undefined) ?? [],
    },
    created_at: (r.created_at as string) ?? '',
  }
}

function toProviderModel(r: Record<string, unknown>): ProviderModel {
  return {
    name: (r.name as string) ?? '',
    display_name: (r.display_name as string) ?? '',
    rpm: (r.rpm as number) ?? 0,
    tpm: (r.tpm as number) ?? 0,
    rpd: (r.rpd as number) ?? 0,
    context_window: r.context_window as number | undefined,
    max_tokens: r.max_tokens as number | undefined,
    capabilities: (r.capabilities as string[] | undefined) ?? [],
    reasoning: r.reasoning as ProviderModel['reasoning'],
    input_modalities: r.input_modalities as string[] | undefined,
    output_modalities: r.output_modalities as string[] | undefined,
    endpoints: r.endpoints as string[] | undefined,
    probe_endpoint: r.probe_endpoint as string,
    disabled: (r.disabled as boolean) ?? false,
    custom: (r.custom as boolean) ?? false,
    local: r.local as boolean,
    nodes: r.nodes as number,
    pricing: r.pricing as ProviderModel['pricing'],
    price_source: r.price_source as ProviderModel['price_source'],
    status: r.status as ProviderModel['status'],
  }
}

export const api = {
  // System
  status: async () => {
    const raw = (await apiCall('get', '/api/llm-router/status')) as unknown as Record<string, unknown>
    return {
      authenticated: (raw?.authenticated as boolean) ?? false,
      version: (raw?.version as string | undefined) ?? '',
      stats: raw?.stats as { providers?: number; tokens?: number; credentials?: number } | undefined,
    }
  },

  login: (password: string, rememberMe: boolean) =>
    apiCall('post', '/api/llm-router/login', { body: { password, remember_me: rememberMe } }),

  logout: () =>
    apiCall('post', '/api/llm-router/logout'),

  // Self-update
  update: {
    status: () => apiCall('get', '/api/llm-router/dashboard/update') as unknown as Promise<UpdateStatus>,
    start: () => apiCall('post', '/api/llm-router/dashboard/update') as unknown as Promise<UpdateStarted>,
  },

  // Providers
  providers: {
    list: async (): Promise<Provider[]> => {
      const raw = (await fetch(withLocale('/api/llm-router/dashboard/providers')).then(assertOk)) as unknown
      const records = Array.isArray(raw) ? (raw as Record<string, unknown>[]) : []
      return records.map(toProvider)
    },

    createInstance: (payload: { name: string; type_key: string; config?: Record<string, unknown>; icon_url?: string }) =>
      apiCall('post', '/api/llm-router/dashboard/providers', { body: payload as unknown as never }),

    updateInstance: (id: string, payload: { name: string; config?: Record<string, unknown>; icon_url?: string; disabled?: boolean }) =>
      apiCall('put', `/api/llm-router/dashboard/providers/${id}` as '/api/llm-router/dashboard/providers/{id}', { body: payload as unknown as never } as never),

    delete: (id: string) =>
      apiCall('delete', `/api/llm-router/dashboard/providers/${id}` as '/api/llm-router/dashboard/providers/{id}'),

    virtualModels: async (id: string): Promise<ProviderVMGroup[]> => {
      const response = await fetch(`/api/llm-router/dashboard/providers/${id}/virtual-models`)
      const raw = (await assertOk(response)) as unknown
      return Array.isArray(raw) ? (raw as ProviderVMGroup[]) : []
    },

    syncVirtualModels: async (id: string): Promise<ProviderVMGroup[]> => {
      const raw = await postJson(`/api/llm-router/dashboard/providers/${id}/virtual-models/sync`, {})
      return Array.isArray(raw) ? (raw as ProviderVMGroup[]) : []
    },

    /** whether the provider's managed virtual models are on */
    virtualModelsEnabled: async (id: string): Promise<boolean> => {
      const response = await fetch(`/api/llm-router/dashboard/providers/${id}/virtual-models/settings`)
      const raw = (await assertOk(response)) as { enabled: boolean }
      return raw.enabled
    },

    /** switches the provider's managed virtual models; returns the endpoint groups */
    setVirtualModelsEnabled: async (id: string, enabled: boolean): Promise<ProviderVMGroup[]> => {
      const raw = await putJson(`/api/llm-router/dashboard/providers/${id}/virtual-models/settings`, { enabled })
      return Array.isArray(raw) ? (raw as ProviderVMGroup[]) : []
    },

    stats: async (): Promise<Record<string, ProviderStats>> => {
      const raw = (await apiCall('get', '/api/llm-router/dashboard/providers/stats')) as unknown as Record<string, Record<string, unknown>>
      const out: Record<string, ProviderStats> = {}
      if (raw && typeof raw === 'object') {
        for (const [k, v] of Object.entries(raw)) out[k] = toProviderStats(v as Record<string, unknown>)
      }
      return out
    },

    surface: (id: string): Promise<ProviderSurface> =>
      fetch(withLocale(`/api/llm-router/dashboard/providers/${encodeURIComponent(id)}/surface`)).then(assertOk),

    retryMigration: (id: string): Promise<{ ok: boolean }> =>
      postJson(`/api/llm-router/dashboard/providers/${encodeURIComponent(id)}/migration/retry`, {}),

    runJob: (id: string, job: string): Promise<{ ok: boolean }> =>
      postJson(`/api/llm-router/dashboard/providers/${encodeURIComponent(id)}/jobs/${encodeURIComponent(job)}`, {}),
  },

  // Plugin views (3.0)
  views: {
    open: (payload: ViewOpenRequest): Promise<ViewRender> =>
      postJson(withLocale('/api/llm-router/dashboard/views'), payload),

    event: (session: string, payload: { revision: number; handle: string; values: Record<string, unknown>; event?: Record<string, unknown>; label?: string }): Promise<ViewRender> =>
      postJson(`/api/llm-router/dashboard/views/${encodeURIComponent(session)}/events`, payload),

    data: (session: string, query: ViewQuery): Promise<ViewRows> =>
      postJson(`/api/llm-router/dashboard/views/${encodeURIComponent(session)}/data`, query),

    close: (session: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/views/${encodeURIComponent(session)}`, { method: 'DELETE' }).then(assertOkVoid),

    streamUrl: (session: string): string =>
      `/api/llm-router/dashboard/views/${encodeURIComponent(session)}/stream`,

    upload: (
      session: string,
      bind: string,
      revision: number,
      file: File,
      onProgress?: (ratio: number) => void,
    ): { promise: Promise<ViewRender>; abort: () => void } => {
      const request = new XMLHttpRequest()
      const promise = new Promise<ViewRender>((resolve, reject) => {
        const body = new FormData()
        body.append('file', file)
        request.open('POST', `/api/llm-router/dashboard/views/${encodeURIComponent(session)}/uploads?bind=${encodeURIComponent(bind)}&revision=${encodeURIComponent(String(revision))}`)
        request.upload.onprogress = (event) => {
          if (event.lengthComputable && event.total > 0 && onProgress) {
            onProgress(Math.min(1, Math.max(0, event.loaded / event.total)))
          }
        }
        request.onload = () => {
          if (request.status >= 200 && request.status < 300) {
            try {
              resolve(JSON.parse(request.responseText) as ViewRender)
            } catch (parseError) {
              reject(parseError)
            }
            return
          }
          if (request.status >= 200 && request.status <= 599) {
            void requestError(new Response(request.responseText, { status: request.status })).then(reject, reject)
            return
          }
          reject(new Error('upload failed'))
        }
        request.onerror = () => reject(new Error('upload failed'))
        request.onabort = () => reject(new DOMException('The upload was cancelled.', 'AbortError'))
        request.send(body)
      })
      return { promise, abort: () => request.abort() }
    },
  },

  // Installed plugins
  plugins: {
    list: (): Promise<Plugin[]> =>
      fetch('/api/llm-router/dashboard/plugins').then(assertOk),

    get: (id: string): Promise<Plugin> =>
      fetch(`/api/llm-router/dashboard/plugins/${encodeURIComponent(id)}`).then(assertOk),

    /** the identity and permissions of an uploaded source, without installing it */
    previewFile: (source: string): Promise<PluginPreview> =>
      fetch('/api/llm-router/dashboard/plugins/preview-file', {
        method: 'POST',
        headers: { 'Content-Type': 'text/plain' },
        body: source,
      }).then(assertOk),

    /** installs an uploaded plugin source */
    installFile: (source: string): Promise<Plugin> =>
      fetch('/api/llm-router/dashboard/plugins/install-file', {
        method: 'POST',
        headers: { 'Content-Type': 'text/plain' },
        body: source,
      }).then(assertOk),

    /** installs a plugin file from a repository */
    installFromRepo: (repo_id: string, path: string, commit?: string, options?: { force?: boolean }): Promise<Plugin> =>
      postJson(
        `/api/llm-router/dashboard/plugins/install-from-repo${options?.force ? '?force=true' : ''}`,
        { repo_id, path, commit },
      ),

    remove: (id: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/plugins/${encodeURIComponent(id)}`, { method: 'DELETE' }).then(assertOkVoid),

    update: (id: string, payload: { disabled: boolean }): Promise<Plugin> =>
      putJson(`/api/llm-router/dashboard/plugins/${encodeURIComponent(id)}`, payload),


    logs: (id: string): Promise<Array<{ at: string; severity: number; message: string; keys: Record<string, string> }>> =>
      fetch(`/api/llm-router/dashboard/plugins/${encodeURIComponent(id)}/logs`).then(assertOk),

    crashes: (id: string): Promise<Array<{ at: string; type_key: string; cause: string }>> =>
      fetch(`/api/llm-router/dashboard/plugins/${encodeURIComponent(id)}/crashes`).then(assertOk),
  },

  // Plugin store
  repos: {
    list: (): Promise<PluginRepo[]> =>
      fetch('/api/llm-router/dashboard/plugin-repos').then(assertOk),

    addRepo: (url: string): Promise<PluginRepo> =>
      postJson('/api/llm-router/dashboard/plugin-repos', { url }),

    remove: (id: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/plugin-repos/${encodeURIComponent(id)}`, { method: 'DELETE' }).then(assertOkVoid),

    files: (id: string): Promise<StoreFile[]> =>
      fetch(`/api/llm-router/dashboard/plugin-repos/${encodeURIComponent(id)}/files`).then(assertOk),

    sync: (id: string): Promise<void> =>
      postJson(`/api/llm-router/dashboard/plugin-repos/${encodeURIComponent(id)}/sync`, {}).then(() => undefined),

    versions: (id: string, path: string): Promise<import('./types').PluginVersionsResponse> =>
      fetch(`/api/llm-router/dashboard/plugin-repos/${encodeURIComponent(id)}/versions?path=${encodeURIComponent(path)}`).then(assertOk),
  },

  store: {
    search: (): Promise<{ repos: PluginRepoEntry[] }> =>
      fetch('/api/llm-router/dashboard/plugin-store/search').then(assertOk),

    updates: (): Promise<{ updates: PluginUpdate[] }> =>
      fetch('/api/llm-router/dashboard/plugin-store/updates').then(assertOk),

    refresh: (): Promise<{ results: Array<{ repo_id: string; error?: string }> }> =>
      postJson('/api/llm-router/dashboard/plugin-store/refresh', {}),
  },

  // Tokens
  tokens: {
    list: async (): Promise<Token[]> => {
      const raw = (await apiCall('get', '/api/llm-router/dashboard/tokens')) as unknown
      const records = Array.isArray(raw) ? (raw as Record<string, unknown>[]) : []
      return records.map(toToken)
    },

    create: (payload: { name: string; rules: BackendTokenRules }) =>
      apiCall('post', '/api/llm-router/dashboard/tokens', { body: payload as unknown as never }),

    update: (id: string, payload: { name: string; rules: BackendTokenRules }) =>
      apiCall('put', `/api/llm-router/dashboard/tokens/${id}` as '/api/llm-router/dashboard/tokens/{id}', { body: payload as unknown as never } as never),

    delete: (id: string) =>
      apiCall('delete', `/api/llm-router/dashboard/tokens/${id}` as '/api/llm-router/dashboard/tokens/{id}'),

    regenerate: async (id: string): Promise<Token> => {
      const raw = (await apiCall('post', `/api/llm-router/dashboard/tokens/${id}/regenerate` as '/api/llm-router/dashboard/tokens/{id}/regenerate')) as unknown
      return toToken((raw as Record<string, unknown>) ?? {})
    },

    usage: async (): Promise<Record<string, TokenUsageInfo>> => {
      const raw = (await apiCall('get', '/api/llm-router/dashboard/tokens/usage')) as unknown as Record<string, unknown>
      const out: Record<string, TokenUsageInfo> = {}
      if (raw && typeof raw === 'object') {
        for (const [k, v] of Object.entries(raw)) {
          if (typeof v === 'number') out[k] = { requests: v }
          else if (v && typeof v === 'object') {
            const rec = v as Record<string, unknown>
            out[k] = { requests: (rec.requests as number) ?? 0, last_used: rec.last_used as string | undefined }
          }
        }
      }
      return out
    },
  },

  // Credentials
  credentials: {
    list: (): Promise<Credential[]> =>
      fetch(withLocale('/api/llm-router/dashboard/credentials')).then(assertOk),

    create: (payload: { provider_id: string; label?: string; data: Record<string, unknown> }) =>
      postJson('/api/llm-router/dashboard/credentials', payload),

    update: (id: string, payload: { label?: string; disabled?: boolean; data?: Record<string, unknown> }) =>
      putJson(`/api/llm-router/dashboard/credentials/${id}`, payload),

    test: (id: string, model?: string): Promise<TestResult> =>
      postJson(`/api/llm-router/dashboard/credentials/${id}/test`, model ? { model } : {}),

    delete: (id: string) =>
      apiCall('delete', `/api/llm-router/dashboard/credentials/${id}` as '/api/llm-router/dashboard/credentials/{id}'),
  },

  // Models
  models: {
    list: (providerIds: string[]) =>
      apiCall('get', '/api/llm-router/dashboard/models', { query: { provider_ids: providerIds } as unknown as never }),

    // Merged view for one provider: upstream models + admin overrides + status.
    forProvider: async (providerId: string, options: { credentialId?: string; peek?: boolean } = {}): Promise<ProviderModel[]> => {
      const params = new URLSearchParams()
      if (options.credentialId) params.set('credential_id', options.credentialId)
      if (options.peek) params.set('peek', 'true')
      const suffix = params.size > 0 ? `?${params.toString()}` : ''
      const response = await fetch(`/api/llm-router/dashboard/providers/${providerId}/models${suffix}`)
      const raw = (await assertOk(response)) as unknown
      const records = Array.isArray(raw) ? (raw as Record<string, unknown>[]) : []
      return records.map(toProviderModel)
    },

    setOverride: (providerId: string, model: string, payload: { disabled?: boolean; custom?: boolean; display_name?: string; capabilities?: string[]; input_modalities?: string[]; output_modalities?: string[] }) =>
      putJson(`/api/llm-router/dashboard/providers/${providerId}/models/${model}`, payload),

    deleteOverride: (providerId: string, model: string) =>
      fetch(`/api/llm-router/dashboard/providers/${providerId}/models/${model}`, { method: 'DELETE' }).then(assertOkVoid),

    // Imports the model list again and tests the new models.
    import: async (providerId: string): Promise<ModelImport> => {
      const raw = (await postJson(`/api/llm-router/dashboard/providers/${providerId}/models/refresh`, {})) as Omit<ModelImport, 'models'> & { models: Record<string, unknown>[] }
      return { ...raw, models: raw.models.map(toProviderModel) }
    },

    test: (modelId: string, endpoint?: string, credentialId?: string): Promise<TestResult> =>
      postJson('/api/llm-router/dashboard/models/test', {
        model_id: modelId,
        endpoint,
        ...(credentialId ? { credential_id: credentialId } : {}),
      }),

    /** models of enabled providers; disabled models too (marked `disabled`) with includeDisabled */
    available: async (options: { includeDisabled?: boolean } = {}): Promise<AvailableModel[]> => {
      const query = options.includeDisabled ? { include_disabled: true } : undefined
      const raw = (await apiCall('get', '/api/llm-router/dashboard/models/available', { query })) as unknown
      const records = Array.isArray(raw) ? (raw as Record<string, unknown>[]) : []
      return records.map((r) => ({
        full_model_id: (r.full_model_id as string) ?? '',
        provider_id: (r.provider_id as string) ?? '',
        provider_name: (r.provider_name as string) ?? '',
        provider_type: (r.provider_type as string) ?? '',
        model_name: (r.model_name as string) ?? '',
        display_name: (r.display_name as string) ?? (r.model_name as string) ?? '',
        description: r.description as string | undefined,
        context_window: r.context_window as number | undefined,
        max_tokens: r.max_tokens as number | undefined,
        capabilities: r.capabilities as string[] | undefined,
        input_modalities: r.input_modalities as string[] | undefined,
        output_modalities: r.output_modalities as string[] | undefined,
        reasoning: r.reasoning as AvailableModel['reasoning'],
        supported_parameters: r.supported_parameters as string[] | undefined,
        disabled: r.disabled === true,
        custom: r.custom === true,
        probe_endpoint: r.probe_endpoint as string,
        rank: r.rank as number | undefined,
        local: r.local as boolean,
        nodes: r.nodes as number,
        pricing: r.pricing as AvailableModel['pricing'],
        price_source: r.price_source as AvailableModel['price_source'],
        status: r.status as AvailableModel['status'],
      }))
    },

    /** the model ranking that orders models */
    ranking: () => apiCall('get', '/api/llm-router/dashboard/ranking') as unknown as Promise<DatasetStatus>,
  },

  // Proxies
  proxies: {
    list: async (): Promise<Proxy[]> => {
      const response = await fetch('/api/llm-router/dashboard/proxies')
      const raw = (await assertOk(response)) as unknown
      return Array.isArray(raw) ? (raw as Proxy[]) : []
    },
    sources: async (): Promise<ProxySourceInfo[]> => {
      const response = await fetch('/api/llm-router/dashboard/proxy-sources')
      const raw = (await assertOk(response)) as unknown
      return Array.isArray(raw) ? (raw as ProxySourceInfo[]) : []
    },
    refresh: (): Promise<{ started: boolean; reason?: string }> =>
      postJson('/api/llm-router/dashboard/proxies/refresh', {}),
    status: async (): Promise<ProxyStatus> => {
      const response = await fetch('/api/llm-router/dashboard/proxy/status')
      return (await assertOk(response)) as ProxyStatus
    },
    recheckBanned: (payload: { reason?: string; source?: string }): Promise<{ queued: number }> =>
      postJson('/api/llm-router/dashboard/proxy/recheck-banned', payload),
    forceForeground: (): Promise<{ started: boolean; queued: number }> =>
      postJson('/api/llm-router/dashboard/proxy/force-foreground', {}),
    pools: {
      list: async (): Promise<ProxyPool[]> => {
        const response = await fetch('/api/llm-router/dashboard/proxy-pools')
        const raw = (await assertOk(response)) as unknown
        return Array.isArray(raw) ? (raw as ProxyPool[]) : []
      },
      save: (pool: { id?: string; name: string; entries: Array<{ url: string; country?: string }> }): Promise<ProxyPool> =>
        postJson('/api/llm-router/dashboard/proxy-pools', pool),
      remove: (id: string): Promise<void> =>
        fetch(`/api/llm-router/dashboard/proxy-pools/${encodeURIComponent(id)}`, { method: 'DELETE' }).then(assertOkVoid),
    },
  },

  // Virtual models
  virtualModels: {
    list: () =>
      apiCall('get', '/api/llm-router/dashboard/virtual-models'),

    create: (payload: unknown) =>
      apiCall('post', '/api/llm-router/dashboard/virtual-models', { body: payload as unknown as never }),

    get: (id: string) =>
      apiCall('get', `/api/llm-router/dashboard/virtual-models/${id}` as '/api/llm-router/dashboard/virtual-models/{id}'),

    update: (id: string, payload: unknown) =>
      apiCall('put', `/api/llm-router/dashboard/virtual-models/${id}` as '/api/llm-router/dashboard/virtual-models/{id}', { body: payload as unknown as never } as never),

    delete: (id: string) =>
      apiCall('delete', `/api/llm-router/dashboard/virtual-models/${id}` as '/api/llm-router/dashboard/virtual-models/{id}'),
  },

  // Events (log records), newest first. The key predicates travel as filter.<key> and
  // exclude.<key>, which the generated query type cannot express.
  events: {
    list: async (query: EventsQuery): Promise<EventEntry[]> => {
      const raw = (await apiCall('get', '/api/events', { query: eventsQueryParams(query) as unknown as never })) as unknown as Array<Record<string, unknown>> | null
      return (raw ?? []).map(toEventEntry)
    },
  },

  // Metrics
  metrics: {
    /** per-model usage over one calendar period or custom range, in bins */
    usage: (filters: MetricsFilters) =>
      apiCall('get', '/api/llm-router/dashboard/metrics/usage', { query: filters }) as unknown as Promise<MetricsUsage>,

    /** the bounds of one calendar period or custom range */
    period: (query: PeriodRangeQuery) =>
      apiCall('get', '/api/llm-router/dashboard/metrics/period', { query }) as unknown as Promise<MetricsPeriod>,

    /** the newest request and the shortest period that holds it */
    lastActivity: (provider_id: string) =>
      apiCall('get', '/api/llm-router/dashboard/metrics/last-activity', { query: { provider_id } }) as unknown as Promise<MetricsLastActivity>,

    /** what a budget had left over one calendar period or custom range, in bins */
    spend: (budget_id: string, range: PeriodRangeQuery) =>
      apiCall('get', '/api/llm-router/dashboard/metrics/spend', { query: { budget_id, ...range } }) as unknown as Promise<MetricsSpend>,

    /** what a meter had left over one calendar period or custom range, in bins */
    meters: (query: { provider_id: string; meter: string } & PeriodRangeQuery) =>
      apiCall('get', '/api/llm-router/dashboard/metrics/meters', { query }) as unknown as Promise<MetricsMeters>,

    /** resource use of the router host, a remote Docker host and the router containers */
    performance: () =>
      apiCall('get', '/api/llm-router/dashboard/metrics/performance') as unknown as Promise<PerformanceSnapshot>,
  },

  // Limits and balances the providers declare, with their current state
  meters: {
    /** of one provider, or of all */
    list: (providerId = ''): Promise<ProviderMeter[]> =>
      fetch(withLocale(`/api/llm-router/dashboard/meters?provider_id=${encodeURIComponent(providerId)}`)).then(assertOk),
  },

  // Spend budgets
  budgets: {
    list: () => apiCall('get', '/api/llm-router/dashboard/budgets') as unknown as Promise<Budget[]>,

    create: (payload: BudgetInput): Promise<Budget> =>
      postJson('/api/llm-router/dashboard/budgets', payload),

    update: (id: string, payload: BudgetInput): Promise<Budget> =>
      putJson(`/api/llm-router/dashboard/budgets/${encodeURIComponent(id)}`, payload),

    delete: (id: string) =>
      apiCall('delete', `/api/llm-router/dashboard/budgets/${encodeURIComponent(id)}` as '/api/llm-router/dashboard/budgets/{id}'),
  },

  // Router configuration (instance-wide, RouterConfiguration bucket)
  config: {
    get: () => apiCall('get', '/api/llm-router/dashboard/config') as unknown as Promise<RouterConfiguration>,
    update: (payload: RouterConfiguration) =>
      apiCall('put', '/api/llm-router/dashboard/config', { body: payload as unknown as never }),
  },

  // Router networks this router belongs to
  networks: {
    list: (): Promise<Network[]> =>
      fetch('/api/llm-router/dashboard/networks').then(assertOk),
    create: (payload: { name: string }): Promise<Network> =>
      postJson('/api/llm-router/dashboard/networks', payload),
    preview: (invite: string): Promise<NetworkInvitePreview> =>
      postJson('/api/llm-router/dashboard/networks/preview', { invite }),
    join: (payload: { invite: string }): Promise<Network> =>
      postJson('/api/llm-router/dashboard/networks/join', payload),
    /** omitted fields keep their value */
    update: (id: string, payload: { node_name?: string; public_address?: string }): Promise<Network> =>
      sendJson('PATCH', `/api/llm-router/dashboard/networks/${encodeURIComponent(id)}`, payload),
    leave: (id: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}`, { method: 'DELETE' }).then(assertOkVoid),
    checkReachability: (id: string): Promise<NetworkReachability> =>
      postJson(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}/reachability`, {}),
    invite: (id: string): Promise<NetworkInviteCreated> =>
      postJson(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}/invites`, {}),
    revokeInvite: (id: string, inviteId: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}/invites/${encodeURIComponent(inviteId)}`, { method: 'DELETE' }).then(assertOkVoid),
    removeMember: (id: string, nodeId: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}/members/${encodeURIComponent(nodeId)}`, { method: 'DELETE' }).then(assertOkVoid),
    share: (id: string, payload: NetworkShareInput): Promise<NetworkShare> =>
      postJson(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}/shares`, payload),
    updateShare: (id: string, shareId: string, payload: NetworkShareInput): Promise<NetworkShare> =>
      putJson(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}/shares/${encodeURIComponent(shareId)}`, payload),
    deleteShare: (id: string, shareId: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/networks/${encodeURIComponent(id)}/shares/${encodeURIComponent(shareId)}`, { method: 'DELETE' }).then(assertOkVoid),
  },

  // Docker host and plugin containers
  docker: {
    connection: (): Promise<DockerConnection> =>
      fetch('/api/llm-router/dashboard/docker/connection').then(assertOk),

    /** leaveHostObjects keeps the objects on a host the connection leaves; by default they are removed first */
    saveConnection: (payload: DockerConnectionUpdate, leaveHostObjects = false): Promise<DockerConnection> =>
      putJson(`/api/llm-router/dashboard/docker/connection${leaveHostObjects ? '?leave_host_objects=true' : ''}`, payload),

    testConnection: async (): Promise<DockerTestResult> => {
      const response = await fetch('/api/llm-router/dashboard/docker/connection/test', { method: 'POST' })
      const body = await response.json().catch(() => null)
      if (response.ok) return { ok: true, result: body as DockerConnectionTest }
      return { ok: false, error: typeof body?.error === 'string' ? body.error : `HTTP ${response.status}`, stage: body?.stage || undefined }
    },

    scanHostKey: (endpoint: string): Promise<{ host_key: string; fingerprint: string }> =>
      postJson('/api/llm-router/dashboard/docker/host-key', { endpoint }),

    wslDistributions: (): Promise<WSLDistribution[]> =>
      fetch('/api/llm-router/dashboard/docker/wsl/distributions').then(assertOk),

    wslStatus: (name: string): Promise<WSLDockerStatus> =>
      fetch(`/api/llm-router/dashboard/docker/wsl/distributions/${encodeURIComponent(name)}`).then(assertOk),

    wslSetUp: (name: string): Promise<WSLDockerStatus> =>
      postJson(`/api/llm-router/dashboard/docker/wsl/distributions/${encodeURIComponent(name)}/setup`, {}),

    localDocker: (): Promise<LocalDocker> =>
      fetch('/api/llm-router/dashboard/docker/local').then(assertOk),

    probeLocalSocket: (path: string): Promise<LocalDockerSocket> =>
      postJson('/api/llm-router/dashboard/docker/local/probe', { path }),

    registries: (): Promise<DockerRegistry[]> =>
      fetch('/api/llm-router/dashboard/docker/registries').then(assertOk),

    saveRegistry: (host: string, username: string, secret: string): Promise<DockerRegistry> =>
      putJson(`/api/llm-router/dashboard/docker/registries/${encodeURIComponent(host)}`, { username, secret }),

    deleteRegistry: (host: string): Promise<void> =>
      fetch(`/api/llm-router/dashboard/docker/registries/${encodeURIComponent(host)}`, { method: 'DELETE' }).then(assertOkVoid),

    provider: (providerId: string): Promise<ProviderDocker> =>
      fetch(`/api/llm-router/dashboard/providers/${encodeURIComponent(providerId)}/docker`).then(assertOk),

    saveLimits: (pluginId: string, payload: DockerPluginLimitsUpdate): Promise<DockerPluginLimits> =>
      putJson(`/api/llm-router/dashboard/plugins/${encodeURIComponent(pluginId)}/docker/limits`, payload),

    action: (pluginId: string, action: 'start' | 'stop' | 'remove', target: string): Promise<void> =>
      postJson(`/api/llm-router/dashboard/plugins/${encodeURIComponent(pluginId)}/docker/containers/${action}?target=${encodeURIComponent(target)}`, {}),

    logs: (pluginId: string, target: string, query: DockerLogsQuery = {}): Promise<DockerLogResult> => {
      const params = new URLSearchParams({ target })
      if (query.tail !== undefined) params.set('tail', String(query.tail))
      if (query.since) params.set('since', query.since)
      if (query.until) params.set('until', query.until)
      return fetch(`/api/llm-router/dashboard/plugins/${encodeURIComponent(pluginId)}/docker/logs?${params.toString()}`).then(assertOk)
    },
  },

  // Chat (dashboard session -> router proxy, no token)
  chat: {
    completions: (payload: { model: string; messages: Array<{ role: string; content: string }>; stream?: boolean }) =>
      apiCall('post', '/api/llm-router/dashboard/chat/completions', { body: payload as unknown as never } as never),
  },

  // Admin Account & Security
  admin: {
    changePassword: (currentPassword: string, newPassword: string): Promise<{ ok: boolean }> =>
      postJson('/api/llm-router/dashboard/admin/password', { current_password: currentPassword, new_password: newPassword }),
  },

  // Backups and data management
  data: {
    stats: (): Promise<SectionStats[]> =>
      fetch('/api/llm-router/dashboard/data/stats').then(assertOk),

    clearStats: (): Promise<ClearStats[]> =>
      fetch('/api/llm-router/dashboard/data/clear').then(assertOk),

    clearCategory: (category: ClearCategory): Promise<{ ok: boolean }> =>
      postJson(`/api/llm-router/dashboard/data/${encodeURIComponent(category)}/clear`, {}),

    /** the backup zip with the file name the server gave it */
    exportBackup: async (options: BackupExportOptions): Promise<{ blob: Blob; fileName: string }> => {
      const response = await fetch('/api/llm-router/dashboard/data/export', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(options),
      })
      const blob = await assertOkBlob(response)
      const fileName = /filename="([^"]+)"/.exec(response.headers.get('Content-Disposition') ?? '')?.[1] ?? 'llm-router-backup.zip'
      return { blob, fileName }
    },

    /** what an import of the file would do; writes nothing */
    previewImport: (file: File, password: string, options: BackupImportOptions): Promise<BackupPreview> =>
      postBackup('/api/llm-router/dashboard/data/import/preview', file, password, options),

    importBackup: (file: File, password: string, options: BackupImportOptions): Promise<BackupImportResult> =>
      postBackup('/api/llm-router/dashboard/data/import', file, password, options),

    listOrphanCredentials: (): Promise<OrphanCredential[]> =>
      fetch('/api/llm-router/dashboard/data/orphans/credentials').then(assertOk),

    deleteOrphanCredential: (id: string): Promise<{ ok: boolean }> =>
      fetch(`/api/llm-router/dashboard/data/orphans/credentials/${encodeURIComponent(id)}`, { method: 'DELETE' }).then(assertOk),

    clearCache: (): Promise<{ ok: boolean }> =>
      postJson('/api/llm-router/dashboard/data/cache/clear', {}),
  },
}

async function assertOk(response: Response): Promise<any> {
  if (!response.ok) throw await requestError(response)
  // 204/empty bodies are valid answers; response.json() on them throws.
  const text = await response.text()
  return text ? JSON.parse(text) : undefined
}

async function assertOkBlob(response: Response): Promise<Blob> {
  if (!response.ok) throw await requestError(response)
  return response.blob()
}

async function assertOkVoid(response: Response): Promise<void> {
  if (!response.ok) throw await requestError(response)
}

/** a backup upload: the archive, its password and the import options as one multipart form */
async function postBackup(path: string, file: File, password: string, options: BackupImportOptions): Promise<any> {
  const form = new FormData()
  form.append('file', file)
  form.append('password', password)
  form.append('options', JSON.stringify(options))
  return assertOk(await fetch(path, { method: 'POST', body: form }))
}

async function postJson(path: string, payload: unknown, signal?: AbortSignal): Promise<any> {
  const response = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
    signal: signal ?? null,
  })
  return assertOk(response)
}

async function putJson(path: string, payload: unknown): Promise<any> {
  return sendJson('PUT', path, payload)
}

async function sendJson(method: 'PUT' | 'PATCH', path: string, payload: unknown): Promise<any> {
  const response = await fetch(path, {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
  return assertOk(response)
}
