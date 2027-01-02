// Manual frontend types (fallback when generated is empty, keep compatible with backend)
/** Per-provider credential grant: all = every current and future key. */
export interface CredentialScope {
  provider_id: string
  all: boolean
  credential_ids?: string[]
}

export interface TokenRules {
  allowed_providers?: string[] | null
  allow_all_providers?: boolean
  allowed_models?: string[] | null
  allow_all_models?: boolean
  allowed_credentials?: string[] | null
  allow_all_credentials?: boolean
  credential_scopes?: CredentialScope[]
}

export interface Token {
  id: string
  name: string
  token?: string
  token_hash?: string
  rules: TokenRules
  created_at: string
}

export type TokenCreateResponse = Token

export interface Credential {
  id: string
  provider_id: string
  provider_name: string
  label: string
  is_expired: boolean
  disabled?: boolean
  // Who disabled the credential: admin action, health-check verdict,
  // plugin dead-key verdict, or legacy traffic auto-disable rows.
  disabled_by?: 'admin' | 'system' | 'healthcheck' | 'plugin' | null
  disabled_reason?: string | null
  disabled_at?: string | null
  /** terminal blocks closing the whole credential for a time */
  blocks: { model?: string; group?: string; reason?: string; code?: string; until: string }[]
  order?: number
  request_count?: number
  success_count?: number
  expires_at?: string
  updated_at: string
  status?: PluginStatus | null
  /** how requests on the credential are paid */
  billing: 'metered' | 'prepaid' | 'free' | 'subscription'
}

/** the list prices of a model, per 1M tokens unless named otherwise */
export interface ModelPricing {
  currency: string
  input?: number
  output?: number
  cached_input?: number
  cache_write?: number
  audio_input?: number
  audio_output?: number
  request?: number
  image_output?: number
  second?: number
  tiers?: { above: number; input?: number; output?: number; cached_input?: number; cache_write?: number }[]
}

/** who states the prices of a model */
export type PriceSource = 'provider' | 'catalog'

export interface Provider {
  id: string
  name: string
  type: string
  type_key: string
  qualifier: string
  config: Record<string, unknown>
  auth_type: string
  base_url: string
  icon_url: string
  is_ui_readonly: boolean
  is_ui_hidden: boolean
  disabled: boolean
  disabled_by?: 'admin' | 'system' | null
  disabled_reason?: string | null
  disabled_at?: string | null
  /** network nodes that offer this provider id */
  network_nodes: number
  /** set while data migrations run or after one failed */
  migrating: boolean
  migration_failure: string
}

export interface ModelOverride {
  provider_id: string
  name: string
  disabled?: boolean
  hidden?: boolean
  custom?: boolean
  display_name?: string
  capabilities?: string[]
  input_modalities?: string[]
  output_modalities?: string[]
}

export interface ModelReasoning {
  supported_efforts?: string[]
  default_effort?: string
  default_enabled?: boolean
  mandatory?: boolean
}

export type ModelStatusState = 'healthy' | 'limited' | 'unavailable' | 'failed' | 'skipped' | 'unchecked'

export interface ModelAccountStatus {
  state: ModelStatusState
  latency_ms?: number
  code?: string
  summary?: string
  error?: string
  checked_at?: string
  until?: string
  total_accounts?: number
  available_accounts?: number
  unavailable_accounts?: number
  limited_accounts?: number
}

export interface ProviderModel {
  name: string
  display_name: string
  rpm: number
  tpm: number
  rpd: number
  context_window?: number
  max_tokens?: number
  capabilities: string[]
  reasoning?: ModelReasoning
  input_modalities?: string[]
  output_modalities?: string[]
  endpoints?: string[]
  /** endpoint a model test uses */
  probe_endpoint: string
  disabled: boolean
  hidden: boolean
  custom: boolean
  /** place in the model ranking; absent when unranked */
  rank?: number
  /** this router serves the model with its own keys */
  local: boolean
  /** network nodes that offer the model under the same provider id */
  nodes: number
  /** both are absent when no price is known */
  pricing?: ModelPricing
  price_source?: PriceSource
  status: ModelAccountStatus
}

/** One model import: the merged list, the tests of the new models, and the models it disabled. */
export interface ModelImport {
  models: ProviderModel[]
  checks: Record<string, TestResult>
  disabled: string[]
}

export interface ProviderVMGroup {
  endpoint: string
  label: string
  models: string[]
  virtual?: VirtualModel | null
}

export interface TestResult {
  ok: boolean
  latency_ms: number
  error?: string
  response?: string
  quota_exceeded?: boolean
  code?: string
  summary?: string
  proxy?: string
  disabled?: boolean
}

// Discriminated success/error result. New code prefers this over the flat
// TestResult; TestResult stays for existing call sites.
export type ProbeResult =
  | { ok: true; latency_ms: number; response?: string; proxy?: string }
  | { ok: false; latency_ms: number; error: string; code?: string; quota_exceeded?: boolean }

export interface Proxy {
  id: string
  url: string
  location: string
  latency: number
  score: number
  last_checked: string
}

export interface ProxyNetStatus {
  state: string
  rtt_ms: number
  updated_at?: string
}

export interface ProxySourceStat {
  source: string
  alive: number
  suspect: number
  banned: number
  queued: number
  ban_reasons: Record<string, number>
}

export interface ProxyLaneStat {
  lane: string
  inflight: number
  queued: number
}

export interface ProxyStatus {
  mode: string
  net: ProxyNetStatus
  limit: number
  inflight: number
  total: number
  alive: number
  suspect: number
  banned: number
  queued: number
  lanes: ProxyLaneStat[]
  sources: ProxySourceStat[]
  ban_reasons: Record<string, number>
  last_ingest_at?: string
  last_error?: string
  forced_foreground: boolean
  enabled: boolean
  pool_enabled: boolean
}

export interface ProxyPool {
  id: string
  name: string
  entries: Array<{ url: string; country?: string }>
}

export interface ProxySourceInfo {
  key: string
  name: string
  total: number
  unsupported: number
  last_fetch_at?: string
  last_error?: string
}

export interface ModelInfo {
  name: string
  display_name?: string
  context_window?: number
  max_tokens?: number
}

export interface EventKeyValue {
  key: string
  value: string | null
}

export interface EventEntry {
  id: number
  timestamp: string
  severity: number
  message: string
  keys: EventKeyValue[]
}

// An empty value matches the key's presence only (a bare `filter.<key>` on the wire).
export interface EventKeyFilter {
  key: string
  value: string
  exclude: boolean
}

export interface EventsQuery {
  severity?: number
  start?: string
  end?: string
  limit?: number
  filters: EventKeyFilter[]
}

export interface MetricsCounters {
  requests: number
  errors: number
  tokens_input: number
  tokens_output: number
  /** parts of tokens_input */
  tokens_cached_input: number
  tokens_cache_write: number
  /** a part of tokens_output */
  tokens_reasoning: number
  /** the list price of the requests */
  value_usd: number
  /** what the operator pays */
  charge_usd: number
  /** the part of the charge beyond a plan allowance */
  overage_usd: number
  /** the requests the amounts cover: reported by the upstream, or estimated by the router */
  priced_requests: number
  estimated_requests: number
  reported_requests: number
}

export interface MetricsModelUsage extends MetricsCounters {
  model: string
}

export interface MetricsUsageBin {
  start: string
  /** the exact time of these requests inside the period is unknown */
  approximate: boolean
  models: MetricsModelUsage[]
}

export type PeriodName = 'hour' | 'day' | 'week' | 'month' | 'year'

/** one calendar period or custom range in the router time zone */
export interface MetricsPeriod {
  period: PeriodName | 'custom'
  /** 0 is the current period, -1 the one before */
  offset: number
  from: string
  /** the first moment after the period */
  to: string
  now: string
  bin_width: '1m' | '1h' | '4h' | '1d'
  /** IANA name, or "Local" when the router host does not know its name */
  time_zone: string
  utc_offset_seconds: number
  week_start: string
}

/** per-model usage over a period, in bins covering the whole period */
export interface MetricsUsage extends MetricsPeriod {
  total: MetricsCounters
  bins: MetricsUsageBin[]
}

export interface PeriodRangeQuery {
  period?: PeriodName
  offset?: number
  /** YYYY-MM-DD in router zone or RFC3339 */
  from?: string
  /** YYYY-MM-DD inclusive in router zone or RFC3339 exclusive */
  to?: string
}

export interface MetricsFilters extends PeriodRangeQuery {
  provider_id: string
}

/** what a budget counts: what the operator pays, or the list price */
export type SpendMeasure = 'charge' | 'value'

/** the settings of a spend limit */
export interface BudgetInput {
  name: string
  amount_usd: number
  period: 'day' | 'week' | 'month' | 'year' | 'none'
  /** empty: every provider */
  provider_id: string
  /** empty: every router token */
  token_id: string
  measure: SpendMeasure
  /** remaining shares, in percent, that log a warning */
  alerts: number[]
  /** rejects requests of the router token once the budget is spent */
  enforce: boolean
}

/** a spend limit with its state in the current calendar period */
export interface Budget extends BudgetInput {
  id: string
  created_at: string
  updated_at: string
  spent_usd: number
  /** negative once overspent */
  remaining_usd: number
  /** null for a budget without a period */
  period_start: string | null
  period_end: string | null
}

export interface MetricsSpendBin {
  start: string
  /** at the end of the bin; null before the budget exists and after now */
  remaining_usd: number | null
  spent_usd: number
  /** what a new budget period added at the start of the bin */
  refill_usd: number
  /** empty for a router token: history keeps no model per token */
  models: { model: string; amount_usd: number }[]
  approximate: boolean
}

/** the spend of a budget over a period */
export interface MetricsSpend extends MetricsPeriod {
  budget: Budget
  measure: SpendMeasure
  spent_usd: number
  bins: MetricsSpendBin[]
}

/** the current state of a meter for one credential, model, group or exit */
export interface MeterScopeState {
  scope_key: string
  credential_id?: string
  model?: string
  group?: string
  exit?: string
  used?: number
  limit?: number
  remaining?: number
  /** the share left, 0 to 1 */
  fraction?: number
  resets_at?: string
  observed_at: string
  exhausted: boolean
  /** set while the scope stays out of routing */
  closed_until?: string
}

/** a limit or balance a provider declares */
export interface ProviderMeter extends SurfaceMeter {
  provider_id: string
  /** "skip": an empty meter leaves routing until its reset */
  exhaust: 'skip' | 'report'
  scopes: MeterScopeState[]
}

export interface MeterPoint {
  start: string
  /** at the end of the bin; null before the first reading and after now */
  remaining: number | null
  limit: number | null
  fraction: number | null
  /** by model; an empty model is use outside this router */
  consumed: { model: string; amount: number; attributed: boolean }[]
  /** what a reset or a top-up added in the bin */
  refill: number
  exhausted: boolean
}

/** the history of one meter over a period, all its scopes together */
export interface MetricsMeters extends MetricsPeriod {
  points: MeterPoint[]
}

/** the newest request and the shortest period that holds it */
export interface MetricsLastActivity {
  at: string | null
  period: PeriodName
  offset: number
}

export type Stats = Record<string, unknown>
export type Status = Record<string, unknown>
export type ErrorResponse = { error: string }
export type ProviderStats = { enabled_model_count: number; credential_count: number }

export interface ProviderRetry {
  mode: 'fail_fast' | 'next_proxy'
  max_attempts: number
}

export interface AvailableModel {
  full_model_id: string
  provider_id: string
  provider_name: string
  provider_type: string
  model_name: string
  display_name: string
  description?: string
  context_window?: number
  max_tokens?: number
  capabilities?: string[]
  input_modalities?: string[]
  output_modalities?: string[]
  reasoning?: ProviderModel['reasoning']
  supported_parameters?: string[]
  /** listed only when the request includes disabled models */
  disabled: boolean
  /** omitted from API model listings while remaining routable */
  hidden: boolean
  custom: boolean
  /** endpoint a model test uses */
  probe_endpoint: string
  /** place in the model ranking; absent when unranked */
  rank?: number
  /** this router serves the model with its own keys */
  local: boolean
  /** network nodes that offer the model under the same provider id */
  nodes: number
  /** both are absent when no price is known */
  pricing?: ModelPricing
  price_source?: PriceSource
  status: ModelAccountStatus
}

export interface VirtualModel {
  id: string
  name: string
  description: string
  models: VirtualModelEntry[]
  instruction: string
  managed_by?: string
  disabled?: boolean
  hidden?: boolean
  /** members follow the model ranking, best first */
  auto_sort: boolean
  version: number
  created_at: string
  updated_at: string
}

export interface VirtualModelEntry {
  model_id: string
}

export type AuthType = 'api_key' | 'oauth2' | 'custom'

export interface ProviderModels {
  provider_id: string
  provider_name: string
  provider_type: string
  models: string[]
  model_info?: ModelInfo[]
  error?: string
}

export interface ModelsResponse {
  providers: ProviderModels[]
}

export interface TokenUsageInfo {
  requests: number
  last_used?: string
}

export interface RouterConfiguration {
  disable_telemetry: boolean
  models_filter?: string
  proxy_max_checks?: number
  proxy_enabled?: boolean
  proxy_pool_enabled?: boolean
  /** lets connections without a proxy use IPv6 */
  direct_ipv6?: boolean
  /** maximum size in bytes of one uploaded or inline attachment */
  max_upload_bytes?: number
  /** lets plugins download public http(s) attachment URLs */
  fetch_remote_urls?: boolean
  /** installs compatible repository plugin updates automatically when permissions do not widen */
  plugins_auto_update?: boolean
  /** IANA zone of the calendar periods; empty follows the router host */
  time_zone?: string
  /** first day of the week, in lower case */
  week_start?: string
  /** persisted log level override; empty follows LLM_ROUTER_LOG_LEVEL */
  log_level?: string
  /** active minimum log level of the running server (read-only) */
  effective_log_level?: string
}

export interface SurfaceMethod {
  id: string
  label: string
  view: string
  reauth: boolean
}

export interface SurfacePage {
  id: string
  title: string
  icon: string
  view: string
}

export interface SurfaceSettingsPage {
  id: string
  title: string
  view: string
  params: string[]
}

export interface SurfaceMeter {
  key: string
  title: string
  description: string
  /** "requests", "tokens", "percent" and the like; a currency code for a balance */
  unit: string
  unit_title: string
  scope: string
  window: string
  hidden: boolean
  /** the price per unit beyond the limit; the meter list has none while the provider may not use it */
  overage: { amount: number; currency: string } | null
}

/** The status line a plugin set for a credential. */
export interface PluginStatus {
  text: string
  tint: string
  detail: string
}

export interface ProviderSurface {
  credentials_enabled: boolean
  credential_methods: SurfaceMethod[]
  settings_view: string
  settings_pages: SurfaceSettingsPage[]
  proxies_enabled: boolean
  allow_auto_pool: boolean
  proxy_view: string
  pages: SurfacePage[]
  meters: SurfaceMeter[]
  migrating: boolean
  migration_failure: string
  pending_delete_hooks: number
}

export interface ViewNode {
  type: string
  key?: string
  visible?: boolean
  disabled?: boolean
  tooltip?: string
  text?: string
  label?: string
  title?: string
  subtitle?: string
  hint?: string
  placeholder?: string
  style?: string
  tint?: string
  icon?: string
  filled?: boolean
  url?: string
  src?: string
  alt?: string
  value?: unknown
  bind?: string
  required?: boolean
  multiline?: boolean
  /** Text rows of a multiline input, or the static rows of ui.table and ui.list. */
  rows?: number | ViewRow[]
  min?: number | string
  max?: number | string
  step?: number
  unit?: string
  copy?: boolean
  wrap?: boolean
  language?: string
  gap?: string
  padding?: string
  size?: string
  stepper?: { current: number; labels: string[] }
  align?: string
  grow?: boolean
  columns?: number | ViewColumn[]
  input?: string[]
  output?: string[]
  options?: (string | [string, string] | { value: string; label: string; hint?: string; disabled?: boolean })[]
  on_click?: string
  on_change?: string
  on_select?: string
  on_close?: string
  on_tick?: string
  on_fire?: string
  on_event?: string
  immediate?: boolean
  at?: number
  confirm?: string
  busy?: boolean
  external?: boolean
  kind?: string
  /** Children of containers; ui.menu holds ViewMenuItem objects and dividers here. */
  children?: (ViewNode | ViewMenuItem)[]
  actions?: ViewNode[]
  badge?: string
  trend?: string
  width?: number | string
  height?: number | string
  /** True when ui.table or ui.list loads its rows from a data loader. */
  loader?: boolean
  row_key?: string
  search?: boolean
  empty?: string
  searchable?: boolean
  accept?: string | string[]
  multiple?: boolean
  target?: { container: string; port: number; path: string }
  on_complete?: string
  max_size?: string | number
}

export interface ViewColumn {
  key: string
  title?: string
  align?: string
  width?: string
  min_width?: string
  priority?: 1 | 2 | 3
  sortable?: boolean
}

export interface ViewMenuItem {
  text?: string
  icon?: string
  on_click?: string
  tint?: string
  confirm?: string
}

export interface ViewEffect {
  kind: string
  text?: string
  tint?: string
  url?: string
  table?: string
  page?: string
  params?: Record<string, string>
}

export interface ViewRender {
  session: string
  revision: number
  tree: ViewNode[]
  effects: ViewEffect[]
  error?: string
  crashed?: boolean
}

export interface ViewOpenRequest {
  slot: 'credential' | 'settings' | 'settings_page' | 'proxy' | 'page' | 'plugin_page'
  provider_id?: string
  plugin_id?: string
  view: string
  page?: string
  params?: Record<string, string>
  credential_id?: string
}

export interface ViewQuery {
  key: string
  offset: number
  limit: number
  sort?: string
  direction?: string
  search?: string
}

/** One row of a table: cells are strings, numbers or nodes. */
export type ViewRow = Record<string, unknown>

export interface ViewRows {
  total: number
  rows: ViewRow[]
}

export type APICompatibilityReason = 'too_new' | 'too_old' | 'no_api_version' | 'invalid'

export interface APICompatibility {
  compatible: boolean
  reason?: APICompatibilityReason
  plugin_api_version?: string
  router_api_version: string
}

export interface Plugin {
  id: string
  display_name: string
  author: string
  version: string
  plugin_api_version: string
  compatibility: APICompatibility
  description: string
  license: string
  permissions: PluginPermissions
  disabled: boolean
  type_keys: string[]
  subsystems: string[]
  icon_url: string
  origin: { repo_id: string; path: string; commit?: string; manual: boolean }
  /** plugin.page views. */
  pages: SurfacePage[]
  installed_at: string
  updated_at: string
}

export interface DockerDirectives {
  images: string[]
  builds: Record<string, { url: string; dockerfile: string }>
  memory_limit_mb: number
  cpu_limit: number
  pids_limit: number
  container_limit: number
  gpu_limit: number
  shm_limit_mb: number
}

/** Docker needs of a plugin manifest: image names to pinned references, builds and container limits. */
export interface PluginDockerManifest {
  images: Record<string, string>
  builds: Record<string, { url: string; dockerfile: string }>
  limits: PluginDockerLimits
}

export interface PluginDockerLimits {
  memory_bytes: number
  cpu: number
  pids: number
  containers: number
  gpus: number
  shm_bytes: number
  /** opt-in plugins treat memory and CPU as a floor the operator may raise */
  configurable?: boolean
}

/** what the operator approves on install; docker is null when the plugin needs no Docker */
export interface PluginPermissions {
  hosts: string[]
  unsafe: boolean
  docker: PluginDockerManifest | null
  /** library id to the version range the plugin requires */
  libraries: Record<string, string>
  digest: string
}

/** what an uploaded file would install as */
export interface PluginPreview {
  id: string
  display_name: string
  version: string
  permissions: PluginPermissions
}

export interface DockerConnection {
  endpoint: string
  namespace: string
  dial_mode: 'auto' | 'route' | 'relay'
  gateway_image: string
  ssh_host_key: string
  ssh_host_key_fingerprint: string
  has_tls_ca: boolean
  has_tls_certificate: boolean
  has_tls_key: boolean
  has_ssh_private_key: boolean
  has_ssh_passphrase: boolean
  /** the WSL distro the router keeps running, empty outside WSL setups */
  wsl_distribution: string
  /** the ways this router reaches Docker: wsl only on Windows, unix only on Linux and macOS */
  connection_kinds: Array<'ssh' | 'unix' | 'tcp' | 'wsl'>
}

/** a null secret keeps the stored value, an empty string clears it */
export interface DockerConnectionUpdate {
  endpoint: string
  namespace: string
  dial_mode: string
  gateway_image: string
  ssh_host_key: string
  wsl_distribution: string
  tls_ca: string | null
  tls_certificate: string | null
  tls_key: string | null
  ssh_private_key: string | null
  ssh_passphrase: string | null
}

export interface DockerConnectionTest {
  server_version: string
  api_version: string
  operating_system: string
  architecture: string
  rootless: boolean
  gpu: boolean
  transparent_proxy: boolean
  dial_mode: string
  gateway_image: string
}

export interface DockerRegistry {
  host: string
  username: string
  updated_at: string
}

export interface WSLDistribution {
  name: string
  version: number
  default: boolean
}

export interface WSLDockerStatus {
  distribution: string
  state: 'ready' | 'needs_setup' | 'systemd_off' | 'docker_missing'
  /** the script the setup runs as root */
  commands: string
}

export interface LocalDockerSocket {
  path: string
  source: 'docker_host' | 'context' | 'system' | 'rootless' | 'podman' | 'podman_rootless' | 'custom'
  /** the Docker context name, empty for other sources */
  context: string
  state: 'ready' | 'permission_denied' | 'not_running' | 'missing' | 'unreachable'
  /** why an unreachable socket failed */
  error: string
  /** shell commands that fix the state, empty when the router knows none */
  commands: string
}

export interface LocalDocker {
  /** the account the router runs as */
  user: string
  sockets: LocalDockerSocket[]
  /** shell commands that start Docker when no socket exists */
  commands: string
}

export interface DockerContainerStatus {
  key: string
  service?: string
  state: string
  health: string
  exit_code: number
  started_at?: string
  image?: string
}

/** CPU in percent of the host, memory and storage in bytes; total minus the parts is free */
export interface PerformanceBreakdown {
  total: number
  router: number
  docker: number
  other: number
}

export interface PerformanceHost {
  role: 'router' | 'docker'
  /** Docker runs on this machine */
  has_docker: boolean
  cpu: PerformanceBreakdown
  memory: PerformanceBreakdown
  storage: PerformanceBreakdown
}

export interface PerformanceContainer extends DockerContainerStatus {
  plugin_id: string
  plugin_name: string
  role: 'container' | 'service' | 'gateway'
  service: string
  cpu_percent: number
  memory_bytes: number
  storage_bytes: number
}

/** A public data file in use, such as the model ranking: downloaded, embedded at build, or none. */
export interface DatasetStatus {
  source: 'download' | 'snapshot' | 'none'
  /** models or currencies in the file */
  entries: number
  downloaded_at?: string
  error?: string
}

/** Why the router cannot update itself. Empty when it can. */
export type UpdateBlock = '' | 'container' | 'development' | 'no_command' | 'updater_missing' | 'foreground' | 'needs_root'

/** How the last requested update ended. */
export interface UpdateResult {
  outcome: 'updated' | 'current' | 'failed'
  from: string
  to?: string
  error?: string
  finished: string
}

/** A started update: done once the last result finished at or after `requested`. */
export interface UpdateStarted {
  requested: string
  /** when the dashboard stops waiting for the result */
  deadline: string
}

export interface UpdateStatus {
  current: string
  /** empty when the check failed */
  latest: string
  /** why the check for the latest version failed */
  latest_error?: string
  available: boolean
  /** the package manager of a package install, empty otherwise */
  manager: string
  blocked: UpdateBlock
  pending: boolean
  last?: UpdateResult
}

export interface PerformanceSnapshot {
  stale: boolean
  sampled_at: string
  hosts: PerformanceHost[]
  containers: PerformanceContainer[]
  docker_configured: boolean
  docker_error: string
  docker_host_error: string
}

export interface DockerPluginView {
  policy: {
    plugin_id: string
    allow_hosts: string[]
    directives: DockerDirectives
  }
  images: DockerImageStatus[]
  containers: DockerContainerStatus[]
  error?: string
  error_stage?: DockerStage
  connection: DockerConnection
}

export type DockerStage = 'connect' | 'handshake' | 'host_key' | 'authenticate' | 'socket' | 'local_socket' | 'tls' | 'daemon'

export interface DockerImageProgress {
  phase: 'download_context' | 'pull' | 'build'
  step?: number
  steps?: number
  detail?: string
  bytes_done?: number
  bytes_total?: number
  started_at: string
}

export interface DockerImageStatus {
  reference: string
  build?: string
  state: 'ready' | 'preparing' | 'failed' | 'absent'
  progress?: DockerImageProgress
  error?: string
}

export interface DockerResourceBudget {
  cpu: number
  memory_bytes: number
}

/** plugin container budget on the provider Docker payload */
export interface DockerPluginLimits {
  configurable: boolean
  minimum: DockerResourceBudget
  allocated: DockerResourceBudget
  maximum: DockerResourceBudget
  shared: boolean
}

export interface DockerPluginLimitsUpdate {
  cpu: number
  memory_bytes: number
}

export interface DockerLogEntry {
  timestamp?: string
  text: string
}

export interface DockerLogResult {
  entries: DockerLogEntry[]
  truncated: boolean
}

export interface DockerLogsQuery {
  tail?: number
  since?: string
  until?: string
}

export interface ProviderDocker {
  plugin_id: string
  uses_docker: boolean
  view?: DockerPluginView
  limits?: DockerPluginLimits
}

/** a test answer: the daemon facts, or the failure with the stage that broke */
export type DockerTestResult =
  | { ok: true; result: DockerConnectionTest }
  | { ok: false; error: string; stage?: DockerStage }

export interface PluginRepo {
  id: string
  kind: 'git' | 'index'
  url: string
  title: string
  description: string
  builtin: boolean
  synced_at?: string
}

export interface PluginVersion {
  commit: string
  version: string
  committed_at: string
  commit_message: string
  compatibility?: APICompatibility
  permissions: PluginPermissions | null
  installed: boolean
  error?: string
}

export interface PluginVersionsResponse {
  repo_id: string
  path: string
  history_supported: boolean
  versions: PluginVersion[]
}

export interface StoreFile {
  repo_id: string
  path: string
  commit?: string
  display_name: string
  author: string
  version: string
  description: string
  /** null when the file failed to load */
  permissions: PluginPermissions | null
  compatibility?: APICompatibility
  subsystems: string[]
  icon_url: string
  installed: boolean
  installed_version: string
  update_available: boolean
  error?: string
}

/** one repository with the files its index lists; error is set when the index failed to load */
export interface PluginRepoEntry {
  repo: PluginRepo
  files: StoreFile[]
  error: string
}

export interface PluginUpdate {
  plugin_id: string
  current: string
  latest: string
  commit?: string
  repo_id: string
  path: string
  /** null when the upstream file failed to load */
  new_permissions: PluginPermissions | null
  compatibility?: APICompatibility
  update_available: boolean
  /** newer shared libraries for the installed version; empty when the plugin itself has a newer version */
  libraries: LibraryUpdate[]
  error?: string
}

export interface LibraryUpdate {
  id: string
  current: string
  latest: string
}

export type { ApiPath, ApiMethod, ApiResponse, ApiError, ApiRequestBody, ApiQueryParams } from './api-client'
export { apiCall } from './api-client'
export type { ModalButton, ModalMenu, ModalMenuAction } from '@fuckyouryan/fui'

/** A part of a router backup (internal/services/datamanagement/backup.go), in restore order. */
export type BackupSection = 'settings' | 'plugins' | 'proxy' | 'providers' | 'virtual_models' | 'tokens'
export type BackupSecrets = 'router_key' | 'password' | 'plain' | 'none'
export type BackupImportMode = 'merge' | 'restore'
export type BackupItemKind = 'settings' | 'repositories' | 'plugins' | 'proxy_settings' | 'proxy_pools' | 'providers' | 'credentials' | 'virtual_models' | 'tokens'
export type BackupWarningCode = 'missing_plugin' | 'missing_proxy_pool' | 'missing_provider' | 'missing_credential' | 'older_plugin' | 'plugin_type_taken' | 'incompatible_plugin' | 'store_plugin_unavailable'

export interface SectionStats {
  section: BackupSection
  count: number
  /** exported only with secrets */
  needs_secrets: boolean
}

export type ClearCategory = 'tokens' | 'credentials' | 'virtual_models' | 'providers' | 'plugins' | 'proxy' | 'budgets' | 'metrics' | 'events'

export interface ClearStats {
  category: ClearCategory
  count: number
}

export interface OrphanCredential {
  id: string
  provider_id: string
  label: string
  created_at: string
  last_used_at?: string
  request_count: number
}

export interface BackupExportOptions {
  provider_ids?: string[]
  secrets: BackupSecrets
  password?: string
}

export interface BackupImportOptions {
  mode: BackupImportMode
}

export interface BackupItemCounts {
  kind: BackupItemKind
  created: number
  updated: number
  unchanged: number
  removed: number
}

export interface BackupSectionCounts {
  section: BackupSection
  items: BackupItemCounts[]
}

export interface BackupWarning {
  section: BackupSection
  code: BackupWarningCode
  item: string
  target: string
}

export interface BackupPreview {
  backup: { router_version: string; created_at: string; secrets: BackupSecrets; sections: BackupSection[] }
  sections: BackupSectionCounts[]
  warnings: BackupWarning[]
}

export interface BackupImportResult {
  sections: BackupSectionCounts[]
  warnings: BackupWarning[]
  failure?: { section: BackupSection; kind: BackupItemKind; item: string; error: string }
}

/** How this node reaches a member: itself, a direct link, a relay or not at all. */
export type NetworkConnection = 'local' | 'direct' | 'relayed' | 'offline'

export interface NetworkMember {
  node_id: string
  name: string
  local: boolean
  connection: NetworkConnection
  relay?: string
  round_trip_millis: number
  address: string
  providers: number
  /** protocol_mismatch, conflicting_records or other_plugin:<catalog key> */
  problem?: string
  last_seen: string
}

export interface NetworkShare {
  id: string
  provider_id: string
  provider_name: string
  all_models: boolean
  models: string[]
  all_credentials: boolean
  credential_ids: string[]
  max_concurrent: number
  total_keys: number
  served: number
  created_at: string
}

export interface NetworkShareInput {
  provider_id: string
  all_models: boolean
  models: string[]
  all_credentials: boolean
  credential_ids: string[]
  max_concurrent: number
}

export interface NetworkInvite {
  id: string
  expires_at: string
  created_at: string
}

export interface NetworkInviteCreated {
  id: string
  code: string
  expires_at: string
  unverified: boolean
}

export interface NetworkInvitePreview {
  network_name: string
  issuer_name: string
  addresses: number
}

export interface NetworkReachability {
  reachable: boolean
  reason?: string
}

export interface Network {
  id: string
  name: string
  slug: string
  node_id: string
  node_name: string
  public_address: string
  model_count: number
  joined_at: string
  members: NetworkMember[]
  shares: NetworkShare[]
  invites: NetworkInvite[]
  removed_by?: string
}
