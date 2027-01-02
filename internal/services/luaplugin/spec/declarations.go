package spec

// The declaration tables a plugin writes.
var (
	Manifest = Declaration{Name: "Manifest", Parent: "", Fields: []Field{
		{Name: "id", Type: "string", Doc: "Required. `<owner>/<name>`, each part `^[a-z0-9][a-z0-9-]{0,63}$`. The identity: an install with the same id replaces the plugin."},
		{Name: "name", Type: "string", Doc: "Required display name, 1 to 80 bytes."},
		{Name: "version", Type: "string", Doc: "Required `MAJOR.MINOR[.PATCH]`. Missing patch means `.0`."},
		{Name: "api", Type: "string", Doc: "Required `MAJOR.MINOR[.PATCH]`. See versions below."},
		{Name: "hosts", Type: "string[]", Doc: "Required, at least one. Bare hostnames or `*.domain` (at least two labels, covers names below the domain, not the domain itself). `\"*\"` alone marks the plugin unsafe and the dashboard says so at install."},
		{Name: "description", Type: "string", Doc: "One sentence about the plugin."},
		{Name: "license", Type: "string", Doc: "License name, such as MIT."},
		{Name: "homepage", Type: "string", Doc: "Link to the project page."},
		{Name: "icon", Type: "string", Doc: "Optional `https://` URL or `data:image/` URI, at most 64 KiB and 256x256 pixels. Providers may override it."},
		{Name: "docker", Type: "DockerManifest", Doc: "Optional. Its presence grants Docker access."},
		{Name: "libraries", Type: "table<string, string>", Doc: "Optional. Library id to version range."},
	}}
	LibraryManifest = Declaration{Name: "Library manifest", Parent: "", Fields: []Field{
		{Name: "id", Type: "string", Doc: "Library id. Plugins require it by this name."},
		{Name: "version", Type: "string", Doc: "Library version, semver."},
		{Name: "api", Type: "string", Doc: "Plugin API range the library supports."},
		{Name: "description", Type: "string", Doc: "One sentence about the library."},
		{Name: "license", Type: "string", Doc: "License name, such as MIT."},
		{Name: "homepage", Type: "string", Doc: "Link to the project page."},
		{Name: "libraries", Type: "table<string, string>", Doc: "Other libraries it needs."},
	}}
	Provider = Declaration{Name: "Provider", Parent: "", Fields: []Field{
		{Name: "icon", Type: "string", Doc: "Icon shown for the provider type."},
		{Name: "credentials", Type: "Credentials", Doc: "How accounts are added and checked. Leave out for keyless providers."},
		{Name: "settings", Type: "Settings", Doc: "Settings of one provider."},
		{Name: "proxy", Type: "ProxySurface", Doc: "What the provider needs from proxies."},
		{Name: "pages", Type: "Page[]", Doc: "Dashboard pages of the provider."},
		{Name: "models", Type: "ModelCard[]|fun(ctx: Context, credential?: Credential): ModelCard[]", Doc: "Model cards, or a function that lists them."},
		{Name: "models_per_credential", Type: "boolean", Doc: "Lists models once per credential. Needs credentials and a models function."},
		{Name: "model_overrides", Type: "table<string, ModelCard>", Doc: "Changes to listed model cards."},
		{Name: "meters", Type: "table<string, Meter>", Doc: "Quotas and balances the provider reports."},
		{Name: "chat", Type: "fun(ctx: Context, request: table, reply: Reply)", Doc: "Serves chat requests."},
		{Name: "responses", Type: "fun(ctx: Context, request: table, reply: Reply)", Doc: "Serves Responses API requests."},
		{Name: "embeddings", Type: "fun(ctx: Context, request: table): table", Doc: "Serves embedding requests."},
		{Name: "images", Type: "fun(ctx: Context, request: table): table", Doc: "Serves image generation requests."},
		{Name: "speech", Type: "fun(ctx: Context, request: table): table", Doc: "Serves text to speech requests."},
		{Name: "transcriptions", Type: "fun(ctx: Context, request: table): table", Doc: "Serves transcription requests."},
		{Name: "moderations", Type: "fun(ctx: Context, request: table): table", Doc: "Serves moderation requests."},
		{Name: "videos", Type: "Videos", Doc: "Serves video generation. All three functions are required."},
		{Name: "test_credential", Type: "fun(ctx: Context, credential: Credential): string, string?, any", Doc: "Checks one credential. Returns status, message and retry_after."},
		{Name: "test_model", Type: "fun(ctx: Context, model: ModelCard): string, string?, any, table?", Doc: "Checks one model. Returns status, message, sample and optional usage."},
		{Name: "test_cooldown", Type: "string", Doc: "Pause between checks, from 1m to 24h."},
		{Name: "jobs", Type: "table<string, Job>", Doc: "Background jobs by name."},
		{Name: "lifecycle", Type: "Lifecycle", Doc: "Hooks for install, update, uninstall, start and stop."},
		{Name: "billing", Type: "\"metered\"|\"prepaid\"|\"free\"|\"subscription\"", Doc: "How a keyless provider is paid for."},
		{Name: "responses_state", Type: "\"router\"|\"upstream\"", Doc: "Who stores Responses API state. Default router."},
		{Name: "media", Type: "\"inline\"|\"handles\"", Doc: "Pass inline/multipart attachments as blob handles outside Lua memory. Default inline."},
	}}
	Videos = Declaration{Name: "Videos", Parent: "Provider", Fields: []Field{
		{Name: "create", Type: "fun(ctx: Context, request: table): table", Doc: "Starts a video job. Returns the job."},
		{Name: "poll", Type: "fun(ctx: Context, request: table): table", Doc: "Reads the state of a video job. Returns the job."},
		{Name: "content", Type: "fun(ctx: Context, request: table): table", Doc: "Returns the finished video as { data, content_type } or { response, content_type }."},
	}}
	Page = Declaration{Name: "Page", Parent: "Provider", Fields: []Field{
		{Name: "id", Type: "string", Doc: "Page id, unique in the plugin."},
		{Name: "title", Type: "Text", Doc: "Page title."},
		{Name: "icon", Type: "string", Doc: "Page icon."},
		{Name: "view", Type: "View", Doc: "View shown on the page."},
	}}
	Credentials = Declaration{Name: "Credentials", Parent: "", Items: "CredentialMethod", Fields: []Field{
		{Name: "validate", Type: "fun(ctx: Context, values: table): table?", Doc: "Checks submitted values before they are saved."},
		{Name: "refresh", Type: "fun(ctx: Context, credential: Credential): table?", Doc: "Renews a credential that expires."},
		{Name: "label", Type: "fun(data: table): string?", Doc: "Names a credential in the dashboard."},
		{Name: "concurrency", Type: "integer|fun(credential: Credential): integer", Doc: "Requests one credential serves at once, from 1 to 1024."},
		{Name: "queue", Type: "string", Doc: "How long a request waits for a free credential, up to 10m."},
		{Name: "billing", Type: "\"metered\"|\"prepaid\"|\"free\"|\"subscription\"", Doc: "How credentials are paid for. Default metered."},
		{Name: "on_create", Type: "fun(ctx: Context, credential: Credential)", Doc: "Runs after validate and before the first use. Raising undoes the creation."},
		{Name: "on_update", Type: "fun(ctx: Context, credential: Credential, previous: Credential)", Doc: "Runs after a credential changes."},
		{Name: "on_delete", Type: "fun(ctx: Context, credential: Credential)", Doc: "Runs after a credential is deleted."},
	}}
	CredentialMethod = Declaration{Name: "Credential method", Parent: "Credentials", Fields: []Field{
		{Name: "id", Type: "string", Doc: "Method id, unique in the provider."},
		{Name: "label", Type: "Text", Doc: "Name of the method in the dashboard."},
		{Name: "view", Type: "View", Doc: "View that collects the credential."},
		{Name: "reauth", Type: "boolean", Doc: "The method can sign in an existing credential again."},
	}}
	Settings = Declaration{Name: "Settings", Parent: "", Fields: []Field{
		{Name: "view", Type: "View", Doc: "The settings view. Without it, settings exist only as `defaults`."},
		{Name: "pages", Type: "SettingsPage[]", Doc: "Hash-routed pages opened from the settings view."},
		{Name: "defaults", Type: "table", Doc: "Values every provider starts with. `ctx.provider.settings` is `defaults` merged with the saved values, so handlers never see a missing key."},
		{Name: "validate", Type: "fun(ctx: Context, values: table): table", Doc: "Runs before every save, from the view or the API. It returns the values to store, or raises `errors.invalid_request`."},
		{Name: "on_change", Type: "fun(ctx: Context, values: table, previous: table)", Doc: "Optional. Runs after a save, for example to restart a container with new options."},
	}}
	SettingsPage = Declaration{Name: "Settings page", Parent: "Settings", Fields: []Field{
		{Name: "id", Type: "string", Doc: "Page id, unique in the settings pages."},
		{Name: "title", Type: "Text", Doc: "Page title."},
		{Name: "view", Type: "View", Doc: "View shown on the page."},
		{Name: "params", Type: "string[]", Doc: "Path parameter names, in URL order."},
	}}
	Meter = Declaration{Name: "Meter", Parent: "", Fields: []Field{
		{Name: "title", Type: "Text", Doc: "Dashboard text."},
		{Name: "description", Type: "Text", Doc: "Dashboard text."},
		{Name: "unit", Type: "string", Doc: "`\"requests\"`, `\"tokens\"`, `\"input_tokens\"`, `\"output_tokens\"`, `\"credits\"`, `\"percent\"`, or a currency code (`\"USD\"`, `\"CNY\"`, ...) for balances. `unit_title` names a custom unit, for example `t\"kiro.unit.credits\"`."},
		{Name: "unit_title", Type: "Text", Doc: "Name of the unit in the dashboard."},
		{Name: "scope", Type: "string", Doc: "What one reading belongs to: `\"provider\"` (one shared limit), `\"credential\"`, `\"model\"` (per model, all credentials), `\"credential_model\"`, `\"group\"` (per credential and the card's `meter_group`), or `\"exit\"` (per proxy exit or direct address, for keyless upstreams that limit by IP)."},
		{Name: "groups", Type: "string[]", Doc: "Meter groups this meter covers, for `scope = \"group\"`. Omitted covers every group."},
		{Name: "window", Type: "string", Doc: "`\"none\"` (a balance or lifetime allowance), a rolling duration (`\"1m\"`, `\"5h\"`, `\"1d\"`, `\"7d\"`), or `\"day\"`, `\"week\"`, `\"month\"` (calendar windows the upstream resets). Readings may carry the exact reset time."},
		{Name: "hidden", Type: "boolean", Doc: "Tracked and enforced, but not charted. For fast rate limits. Default false."},
		{Name: "exhaust", Type: "\"skip\"|\"report\"", Doc: "What `remaining = 0` means: `\"skip\"` (default: requests avoid the scope until reset) or `\"report\"` (only shown, never enforced). A meter with `overage` keeps serving past zero, see Overage."},
		{Name: "overage", Type: "Overage", Doc: "`{ amount, currency }`: the price per unit used beyond the limit, for plans that bill extra use. Absent means the plan has no overage."},
	}}
	Overage = Declaration{Name: "Overage", Parent: "Meter", Fields: []Field{
		{Name: "amount", Type: "number", Doc: "Price of one unit past the limit."},
		{Name: "currency", Type: "string", Doc: "ISO 4217 code. Default USD."},
	}}
	MeterObservation = Declaration{Name: "Meter observation", Parent: "", Fields: []Field{
		{Name: "used", Type: "number", Doc: "Amount used."},
		{Name: "limit", Type: "number", Doc: "Most that can be used."},
		{Name: "remaining", Type: "number", Doc: "Amount left."},
		{Name: "fraction", Type: "number", Doc: "Remaining share, from 0 to 1."},
		{Name: "resets_at", Type: "string|number", Doc: "Time of the next reset."},
		{Name: "resets_in", Type: "string|number", Doc: "Time until the next reset."},
		{Name: "model", Type: "string", Doc: "Model the value belongs to."},
		{Name: "group", Type: "string", Doc: "Meter group the value belongs to."},
		{Name: "exit", Type: "string", Doc: "Proxy exit the value belongs to."},
		{Name: "exhausted", Type: "boolean", Doc: "Nothing is left."},
		{Name: "clear", Type: "boolean", Doc: "Drops the stored reading and exhaustion state for this scope."},
	}}
	Pricing = Declaration{Name: "Pricing", Parent: "", Fields: []Field{
		{Name: "currency", Type: "string", Doc: "ISO 4217 code. Default USD."},
		{Name: "input", Type: "number", Doc: "Price of input tokens."},
		{Name: "output", Type: "number", Doc: "Price of output tokens."},
		{Name: "cached_input", Type: "number", Doc: "Price of input tokens read from cache."},
		{Name: "cache_write", Type: "number", Doc: "Price of input tokens written to cache."},
		{Name: "audio_input", Type: "number", Doc: "Price of audio input tokens."},
		{Name: "audio_output", Type: "number", Doc: "Price of audio output tokens."},
		{Name: "request", Type: "number", Doc: "Price of one request."},
		{Name: "image_output", Type: "number", Doc: "Price of image output."},
		{Name: "second", Type: "number", Doc: "Price of one second of media."},
		{Name: "tiers", Type: "PriceTier[]", Doc: "Prices for larger inputs."},
	}}
	PriceTier = Declaration{Name: "Price tier", Parent: "Pricing", Fields: []Field{
		{Name: "above", Type: "integer", Doc: "Input tokens above which the tier applies."},
		{Name: "input", Type: "number", Doc: "Price of input tokens."},
		{Name: "output", Type: "number", Doc: "Price of output tokens."},
		{Name: "cached_input", Type: "number", Doc: "Price of input tokens read from cache."},
		{Name: "cache_write", Type: "number", Doc: "Price of input tokens written to cache."},
	}}
	Migration = Declaration{Name: "Migration step", Parent: "", Fields: []Field{
		{Name: "version", Type: "string", Doc: "Required. The plugin version that introduced the change. Steps run in version order."},
		{Name: "description", Type: "string", Doc: "Optional text for logs and the dashboard."},
		{Name: "credentials", Type: "fun(ctx: Context, data: table, credential: Credential): table?", Doc: "Runs once per credential of every provider. Returning nil keeps the data."},
		{Name: "settings", Type: "fun(ctx: Context, settings: table): table", Doc: "Once per provider with saved settings."},
		{Name: "storage", Type: "fun(ctx: Context)", Doc: "Once per plugin."},
		{Name: "run", Type: "fun(ctx: Context)", Doc: "Once per provider, after the other fields of the step."},
	}}
	ProxySurface = Declaration{Name: "Proxy surface", Parent: "", Fields: []Field{
		{Name: "countries", Type: "string[]", Doc: "Country codes the provider works from."},
		{Name: "direct_fallback", Type: "boolean", Doc: "Goes direct when no proxy is left. Default true."},
		{Name: "auto_pool", Type: "boolean", Doc: "Recommends the shared proxy pool; false only advises against it. Default true."},
		{Name: "view", Type: "View", Doc: "View shown with the proxy settings."},
	}}
	ProxySource = Declaration{Name: "Proxy source", Parent: "", Fields: []Field{
		{Name: "icon", Type: "string", Doc: "Icon of the source."},
		{Name: "every", Type: "string", Doc: "How often the list is fetched, from 5m to 24h."},
		{Name: "fetch", Type: "fun(ctx: Context): table[]", Doc: "Returns the proxy list."},
	}}
	Job = Declaration{Name: "Job", Parent: "", Fields: []Field{
		{Name: "every", Type: "string", Doc: "Required, `\"1m\"` to `\"1d\"`."},
		{Name: "on_start", Type: "boolean", Doc: "Run once after router start. Default false."},
		{Name: "timeout", Type: "string", Doc: "`\"1s\"` to `\"15m\"`, default `\"1m\"`."},
		{Name: "run", Type: "fun(ctx: Context)", Doc: "`ctx.event` is `{ job, reason }`, `reason` one of `\"tick\"`, `\"start\"`, `\"manual\"`. Raise to mark failure."},
	}}
	Lifecycle = Declaration{Name: "Lifecycle", Parent: "", Fields: []Field{
		{Name: "install", Type: "fun(ctx: Context)", Doc: "Runs once per plugin, on the first install."},
		{Name: "update", Type: "fun(ctx: Context)", Doc: "Runs once after the data migrations. ctx.event.from_version is the old version."},
		{Name: "uninstall", Type: "fun(ctx: Context)", Doc: "Runs after the providers and credentials of the plugin are deleted."},
		{Name: "start", Type: "fun(ctx: Context)", Doc: "Runs per provider when it becomes active. ctx.event.reason is boot, install, update or enable."},
		{Name: "stop", Type: "fun(ctx: Context)", Doc: "Runs per provider when it becomes inactive. ctx.event.reason is shutdown, update, disable or uninstall."},
	}}
	View = Declaration{Name: "View", Parent: "", Fields: []Field{
		{Name: "init", Type: "fun(ctx: Context, props: table): table", Doc: "Returns the first state. `props` come from the slot."},
		{Name: "render", Type: "fun(view: ViewObject): table", Doc: "Returns one node or an array of nodes. It must depend only on `view.state`, `view.props` and `view.locale`. It has no `ctx` and no services."},
		{Name: "actions", Type: "table<string, function|table>", Doc: "Name to `function(view, ctx, args, event)` or `{ timeout, run }`."},
		{Name: "data", Type: "table<string, function>", Doc: "Name to `function(view, ctx, query)`."},
		{Name: "close", Type: "fun(view: ViewObject, ctx: Context)", Doc: "Optional. Runs when the session ends."},
		{Name: "secrets", Type: "string[]", Doc: "State fields that hold secrets."},
	}}
	ModelCard = Declaration{Name: "Model card", Parent: "", Fields: []Field{
		{Name: "name", Type: "string", Doc: "Model name in requests."},
		{Name: "display_name", Type: "string", Doc: "Name shown in the dashboard."},
		{Name: "description", Type: "string", Doc: "One sentence about the model."},
		{Name: "serves", Type: "string[]", Doc: "Request kinds the model serves: chat, embeddings, images, speech, transcriptions, translations, moderations or videos. Default: chat."},
		{Name: "context_window", Type: "integer", Doc: "Largest context in tokens."},
		{Name: "max_output_tokens", Type: "integer", Doc: "Largest reply in tokens."},
		{Name: "limits", Type: "CardLimits", Doc: "Rate limits of the model."},
		{Name: "input_modalities", Type: "string[]", Doc: "Inputs the model reads."},
		{Name: "output_modalities", Type: "string[]", Doc: "Outputs the model writes."},
		{Name: "parameters", Type: "string[]", Doc: "Request parameters the model accepts."},
		{Name: "reasoning", Type: "CardReasoning", Doc: "Reasoning support."},
		{Name: "stream", Type: "boolean", Doc: "The model can stream. Default true."},
		{Name: "max_messages", Type: "integer", Doc: "Most messages in one request."},
		{Name: "rank", Type: "CardRank", Doc: "Place in the model ranking."},
		{Name: "pricing", Type: "Pricing", Doc: "Prices of the model."},
		{Name: "meter_group", Type: "string", Doc: "Meter group the model counts against."},
	}}
	CardLimits = Declaration{Name: "Card limits", Parent: "Model card", Fields: []Field{
		{Name: "rpm", Type: "integer", Doc: "Requests per minute."},
		{Name: "tpm", Type: "integer", Doc: "Tokens per minute."},
		{Name: "rpd", Type: "integer", Doc: "Requests per day."},
	}}
	CardReasoning = Declaration{Name: "Card reasoning", Parent: "Model card", Fields: []Field{
		{Name: "efforts", Type: "string[]", Doc: "Effort levels the model accepts."},
		{Name: "default_effort", Type: "string", Doc: "Effort used when a request names none."},
		{Name: "enabled_by_default", Type: "boolean", Doc: "Reasons unless told not to. Default false."},
		{Name: "mandatory", Type: "boolean", Doc: "Reasoning cannot be turned off. Default false."},
		{Name: "budget_tokens", Type: "boolean", Doc: "Accepts a token budget. Default false."},
		{Name: "max_budget_tokens", Type: "integer", Doc: "Largest thinking token budget the model accepts."},
	}}
	CardRank = Declaration{Name: "Card rank", Parent: "Model card", Fields: []Field{
		{Name: "like", Type: "string", Doc: "Ranks the same as this model."},
		{Name: "before", Type: "string", Doc: "Ranks just above this model."},
		{Name: "after", Type: "string", Doc: "Ranks just below this model."},
	}}
	DockerManifest = Declaration{Name: "Docker manifest", Parent: "", Fields: []Field{
		{Name: "images", Type: "table<string, string>", Doc: "Image references by name."},
		{Name: "builds", Type: "table<string, DockerBuild>", Doc: "Images built from source, by name."},
		{Name: "limits", Type: "DockerLimits", Doc: "Most the plugin may use. Required."},
		{Name: "allocation", Type: "table<string, DockerAllocation>", Doc: "How an opt-in plugin splits the operator budget across containers. Required with limits.configurable."},
	}}
	DockerBuild = Declaration{Name: "Docker build", Parent: "Docker manifest", Fields: []Field{
		{Name: "url", Type: "string", Doc: "https address of the source."},
		{Name: "dockerfile", Type: "string", Doc: "Path of the Dockerfile. Default Dockerfile."},
	}}
	DockerLimits = Declaration{Name: "Docker limits", Parent: "Docker manifest", Fields: []Field{
		{Name: "memory", Type: "string", Doc: "Memory of all containers, from 16 MiB to 64 GiB. Required."},
		{Name: "cpu", Type: "number", Doc: "CPU cores, from 0.1 to 64. Required."},
		{Name: "pids", Type: "integer", Doc: "Processes, from 16 to 8192. Default 256."},
		{Name: "containers", Type: "integer", Doc: "Containers, from 1 to 32. Default 4."},
		{Name: "gpus", Type: "integer", Doc: "GPUs, up to 16. Default 0."},
		{Name: "shm", Type: "string", Doc: "Shared memory, from 1 MiB to 64 GiB. Default 64 MiB."},
		{Name: "configurable", Type: "boolean", Doc: "The operator may raise the CPU and memory budget up to the Docker host. Default false."},
	}}
	DockerAllocation = Declaration{Name: "Docker allocation", Parent: "Docker manifest", Fields: []Field{
		{Name: "memory", Type: "DockerMemoryShare", Doc: "Memory claim of a standalone container."},
		{Name: "cpu", Type: "DockerCPUShare", Doc: "CPU claim of a standalone container."},
		{Name: "services", Type: "table<string, DockerAllocation>", Doc: "Compose services of this project key."},
	}}
	DockerMemoryShare = Declaration{Name: "Docker memory share", Parent: "Docker allocation", Fields: []Field{
		{Name: "minimum", Type: "string", Doc: "Least memory the container receives. Required."},
		{Name: "share", Type: "string", Doc: "Percent of the remainder after fixed minima, such as 50%. Omit for a fixed container."},
	}}
	DockerCPUShare = Declaration{Name: "Docker CPU share", Parent: "Docker allocation", Fields: []Field{
		{Name: "minimum", Type: "number", Doc: "Least CPU cores the container receives. Required."},
		{Name: "share", Type: "string", Doc: "Percent of the remainder after fixed minima, such as 50%. Omit for a fixed container."},
	}}
	ContainerSpec = Declaration{Name: "Container spec", Parent: "", Fields: []Field{
		{Name: "image", Type: "string", Doc: "Name from docker.images. Use this or build."},
		{Name: "build", Type: "string", Doc: "Name from docker.builds. Use this or image."},
		{Name: "command", Type: "string[]", Doc: "String arrays, at most 256 entries."},
		{Name: "entrypoint", Type: "string[]", Doc: "String arrays, at most 256 entries."},
		{Name: "environment", Type: "table<string, string>", Doc: "String to string, at most 256. `LLMR_*` and proxy variables are reserved."},
		{Name: "working_directory", Type: "string", Doc: "Directory the command runs in."},
		{Name: "user", Type: "string", Doc: "User the command runs as."},
		{Name: "ports", Type: "integer[]", Doc: "TCP ports reachable through `http` and `wait`, at most 16. Nothing is published on the host."},
		{Name: "volumes", Type: "table<string, string|{ path: string, read_only?: boolean }>", Doc: "Name to path, or name to `{ path, read_only }`. Router-owned named volumes only."},
		{Name: "files", Type: "table<string, string>", Doc: "Path to text, written before the first start, 1 MiB in total."},
		{Name: "health", Type: "ContainerHealth", Doc: "`{ command, interval, timeout, start_period, retries }`. `command` runs without a shell."},
		{Name: "restart", Type: "\"no\"|\"on_failure\"", Doc: "`\"no\"` (default) or `\"on_failure\"` (up to 5 restarts)."},
		{Name: "memory", Type: "string", Doc: "Memory, such as 512 MiB."},
		{Name: "cpu", Type: "number", Doc: "CPU cores."},
		{Name: "gpus", Type: "integer", Doc: "Number of GPUs."},
		{Name: "shm", Type: "string", Doc: "Shared memory size."},
		{Name: "read_only", Type: "boolean", Doc: "Read-only root filesystem."},
		{Name: "proxy_provider", Type: "string", Doc: "Provider whose proxy configuration governs the container egress. Default: the provider of the call."},
		{Name: "depends_on", Type: "string[]|table<string, \"started\"|\"healthy\">", Doc: "Services that start first. Compose services only."},
	}}
	ContainerHealth = Declaration{Name: "Container health", Parent: "Container spec", Fields: []Field{
		{Name: "command", Type: "string[]", Doc: "Command that checks the container. Required."},
		{Name: "interval", Type: "string", Doc: "Time between checks. Default 10s."},
		{Name: "timeout", Type: "string", Doc: "Longest one check may take. Default 5s."},
		{Name: "start_period", Type: "string", Doc: "Grace time after start. Default 0."},
		{Name: "retries", Type: "integer", Doc: "Failed checks before unhealthy. Default 3."},
	}}
	Compose = Declaration{Name: "Compose project", Parent: "Container spec", Fields: []Field{
		{Name: "services", Type: "table<string, ContainerSpec>", Doc: "Services by name. Use this or yaml."},
		{Name: "yaml", Type: "string", Doc: "Compose file text. Use this or services."},
		{Name: "variables", Type: "table<string, string>", Doc: "Values for variables in the yaml."},
	}}
)

// Declarations lists every declaration table.
var Declarations = []Declaration{
	Manifest,
	LibraryManifest,
	Provider,
	Videos,
	Page,
	Credentials,
	CredentialMethod,
	Settings,
	SettingsPage,
	Meter,
	Overage,
	MeterObservation,
	Pricing,
	PriceTier,
	Migration,
	ProxySurface,
	ProxySource,
	Job,
	Lifecycle,
	View,
	ModelCard,
	CardLimits,
	CardReasoning,
	CardRank,
	DockerManifest,
	DockerBuild,
	DockerLimits,
	DockerAllocation,
	DockerMemoryShare,
	DockerCPUShare,
	ContainerSpec,
	ContainerHealth,
	Compose,
}
