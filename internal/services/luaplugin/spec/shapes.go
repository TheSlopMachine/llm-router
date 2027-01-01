package spec

// Shape is one table type the members and fields refer to. The API index
// does not list shapes: the sections of the contract describe them. Optional
// fields end with a question mark in their type.
type Shape struct {
	Name   string
	Doc    string
	Fields []Field
}

// Aliases names the simple types the members and fields refer to.
var Aliases = []Field{
	{Name: "Text", Type: "string|table", Doc: "Text, or a ui.t message."},
	{Name: "Duration", Type: "string|number", Doc: "A number of seconds, or text such as \"1m30s\"."},
	{Name: "Tint", Type: "\"neutral\"|\"info\"|\"success\"|\"warning\"|\"danger\"", Doc: "A color role of the dashboard."},
	{Name: "Child", Type: "Node|Text|false", Doc: "A child of a container widget. false renders nothing."},
}

// Shapes lists the table types the members and fields refer to.
var Shapes = []Shape{
	{Name: "ErrorObject", Doc: "A typed error, made by the errors module.", Fields: []Field{
		{Name: "code", Type: "string"},
		{Name: "message", Type: "string"},
		{Name: "status", Type: "integer"},
		{Name: "retry_after", Type: "number?"},
		{Name: "param", Type: "string?"},
		{Name: "detail", Type: "string?"},
		{Name: "source", Type: "string"},
		{Name: "reason", Type: "string?"},
		{Name: "proxy_fault", Type: "boolean"},
		{Name: "retryable", Type: "boolean"},
	}},
	{Name: "ErrorOptions", Doc: "Options of the errors constructors.", Fields: []Field{
		{Name: "status", Type: "integer?"},
		{Name: "retry_after", Type: "Duration?"},
		{Name: "param", Type: "string?"},
		{Name: "detail", Type: "string?"},
	}},
	{Name: "ResponseErrorOptions", Doc: "Options of errors.from_response.", Fields: []Field{
		{Name: "constructor", Type: "string?", Doc: "Name of an errors constructor, instead of the one the status picks."},
		{Name: "status", Type: "integer?"},
		{Name: "retry_after", Type: "Duration?"},
		{Name: "param", Type: "string?"},
		{Name: "detail", Type: "string?"},
	}},
	{Name: "AttemptOptions", Doc: "Options of ctx:attempt.", Fields: []Field{
		{Name: "send", Type: "fun(try: Try): Response"},
		{Name: "read", Type: "(fun(response: Response, try: Try): any)?"},
		{Name: "policy", Type: "table<integer|string, string|function>?"},
		{Name: "cooldown", Type: "\"credential\"|\"model\"|{ group: string }|nil"},
		{Name: "credentials", Type: "Credential[]|false|nil"},
		{Name: "proxies", Type: "integer?", Doc: "Exits to try for each credential."},
	}},
	{Name: "RequestOptions", Doc: "Options of an HTTP request.", Fields: []Field{
		{Name: "headers", Type: "table<string, string>?"},
		{Name: "query", Type: "table<string, any>?"},
		{Name: "json", Type: "any"},
		{Name: "form", Type: "table<string, any>?"},
		{Name: "multipart", Type: "{ name: string, value?: string, data?: string, blob?: Blob, filename?: string, content_type?: string }[]?"},
		{Name: "body", Type: "string|Blob?"},
		{Name: "bearer", Type: "string?"},
		{Name: "basic", Type: "{ user: string, password: string }?"},
		{Name: "base_url", Type: "string?"},
		{Name: "timeout", Type: "Duration?"},
		{Name: "stream", Type: "boolean?"},
		{Name: "redirects", Type: "integer?"},
		{Name: "cookies", Type: "CookieJar?"},
		{Name: "proxy", Type: "boolean|Exit|{ session?: string, countries?: string[], fallback?: \"direct\"|\"fail\" }|nil"},
		{Name: "decompress", Type: "boolean?"},
		{Name: "max_body", Type: "string|integer|nil"},
	}},
	{Name: "SocketOptions", Doc: "Options of client:websocket.", Fields: []Field{
		{Name: "headers", Type: "table<string, string>?"},
		{Name: "timeout", Type: "Duration?"},
		{Name: "bearer", Type: "string?"},
		{Name: "proxy", Type: "boolean|Exit|{ session?: string, countries?: string[], fallback?: \"direct\"|\"fail\" }|nil"},
		{Name: "cookies", Type: "CookieJar?"},
		{Name: "protocols", Type: "string[]?"},
	}},
	{Name: "Exit", Doc: "One proxy exit.", Fields: []Field{
		{Name: "id", Type: "string"},
		{Name: "country", Type: "string?"},
	}},
	{Name: "Status", Doc: "A status line in the dashboard.", Fields: []Field{
		{Name: "text", Type: "Text"},
		{Name: "tint", Type: "Tint?"},
		{Name: "detail", Type: "any"},
	}},
	{Name: "MeterScope", Doc: "Which reading of a meter to return.", Fields: []Field{
		{Name: "credential", Type: "any", Doc: "A credential or its id."},
		{Name: "model", Type: "string?"},
		{Name: "group", Type: "string?"},
		{Name: "exit", Type: "string?"},
	}},
	{Name: "MeterState", Doc: "The latest reading of a meter.", Fields: []Field{
		{Name: "used", Type: "number?"},
		{Name: "limit", Type: "number?"},
		{Name: "remaining", Type: "number?"},
		{Name: "fraction", Type: "number?"},
		{Name: "resets_at", Type: "number?"},
		{Name: "observed_at", Type: "number"},
		{Name: "exhausted", Type: "boolean"},
	}},
	{Name: "DockerAllocationStatus", Doc: "The live CPU and memory split of an opt-in plugin.", Fields: []Field{
		{Name: "gpu", Type: "boolean", Doc: "True when the Docker host has an NVIDIA runtime."},
		{Name: "containers", Type: "table<string, { cpu: number, memory_bytes: integer }>", Doc: "Allocation key to the CPU cores and memory bytes of that container."},
	}},
	{Name: "ContainerStatus", Doc: "The state of a container, or of a compose project with its services.", Fields: []Field{
		{Name: "key", Type: "string"},
		{Name: "service", Type: "string?"},
		{Name: "state", Type: "string"},
		{Name: "health", Type: "string?"},
		{Name: "exit_code", Type: "integer?"},
		{Name: "started_at", Type: "string?"},
		{Name: "image", Type: "string?"},
		{Name: "services", Type: "table<string, ContainerStatus>?"},
	}},
	{Name: "Compression", Doc: "One compression format.", Fields: []Field{
		{Name: "compress", Type: "fun(bytes: string, level?: integer): string"},
		{Name: "decompress", Type: "fun(bytes: string): string"},
	}},
	{Name: "URLParts", Doc: "The parts of a URL.", Fields: []Field{
		{Name: "scheme", Type: "string?"},
		{Name: "user", Type: "string?"},
		{Name: "password", Type: "string?"},
		{Name: "host", Type: "string?"},
		{Name: "port", Type: "integer?"},
		{Name: "path", Type: "string?"},
		{Name: "query", Type: "table<string, any>?"},
		{Name: "fragment", Type: "string?"},
	}},
	{Name: "PatternMatch", Doc: "One regex match.", Fields: []Field{
		{Name: "start", Type: "integer"},
		{Name: "stop", Type: "integer"},
		{Name: "text", Type: "string"},
		{Name: "groups", Type: "table<integer, string>"},
		{Name: "named", Type: "table<string, string>"},
	}},
	{Name: "DeviceLogin", Doc: "The props of ui.device_login.", Fields: []Field{
		{Name: "id", Type: "string"},
		{Name: "label", Type: "Text"},
		{Name: "start", Type: "fun(ctx: Context, state: table): table"},
		{Name: "poll", Type: "fun(ctx: Context, state: table): table?"},
		{Name: "interval", Type: "number?"},
	}},
	{Name: "Node", Doc: "One widget of a view. Every widget takes these keys.", Fields: []Field{
		{Name: "key", Type: "string?"},
		{Name: "visible", Type: "boolean?"},
		{Name: "disabled", Type: "boolean?"},
		{Name: "tooltip", Type: "any"},
	}},
	{Name: "HTTPMock", Doc: "The upstream of a test case.", Fields: []Field{
		{Name: "on", Type: "fun(self: HTTPMock, method: string, url: string): HTTPMockRoute"},
		{Name: "expect_done", Type: "fun(self: HTTPMock)"},
		{Name: "calls", Type: "{ method: string, url: string, headers: table<string, string>, body: string, json: any }[]"},
	}},
	{Name: "HTTPMockRoute", Doc: "One mocked request. Each call queues an answer.", Fields: []Field{
		{Name: "reply", Type: "fun(self: HTTPMockRoute, status: integer, answer?: { json?: any, body?: string, headers?: table<string, string>, events?: table[] }): HTTPMockRoute"},
		{Name: "fail", Type: "fun(self: HTTPMockRoute, reason: string): HTTPMockRoute"},
	}},
	{Name: "TestView", Doc: "A view opened by a test case.", Fields: []Field{
		{Name: "click", Type: "fun(self: TestView, target: string)"},
		{Name: "set", Type: "fun(self: TestView, bind: string, value: any)"},
		{Name: "text", Type: "fun(self: TestView): string"},
		{Name: "tree", Type: "fun(self: TestView): table[]"},
		{Name: "rows", Type: "fun(self: TestView, key: string): table[]"},
		{Name: "upload", Type: "fun(self: TestView, bind: string, file?: { name?: string, type?: string, data?: string })"},
		{Name: "close_modal", Type: "fun(self: TestView)"},
		{Name: "saved_credential", Type: "table?"},
		{Name: "toasts", Type: "string[]"},
		{Name: "effects", Type: "table[]"},
		{Name: "error", Type: "string?"},
		{Name: "closed", Type: "boolean"},
	}},
}
