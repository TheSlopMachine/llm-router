package plugintest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// caseObject is the t of one case.
type caseObject struct {
	L   *lua.LState
	env *environment
}

func newCaseObject(L *lua.LState, env *environment) *lua.LTable {
	object := &caseObject{L: L, env: env}
	table := L.NewTable()
	methods := map[string]lua.LGFunction{
		"credentials":     object.credentials,
		"credential":      object.credential,
		"settings":        object.settings,
		"switches":        object.switches,
		"router_settings": object.routerSettings,
		"chat":            object.chat,
		"responses":       object.responses,
		"embeddings":      object.embeddings,
		"images":          object.images,
		"speech":          object.speech,
		"transcriptions":  object.transcriptions,
		"moderations":     object.moderations,
		"videos":          object.videos,
		"models":          object.models,
		"fetch_proxies":   object.fetchProxies,
		"test_credential": object.testCredential,
		"test_model":      object.testModel,
		"run_job":         object.runJob,
		"lifecycle":       object.lifecycle,
		"migrate":         object.migrate,
		"meter":           object.meter,
		"request_record":  object.requestRecord,
		"open_view":       object.openView,
		"advance":         object.advance,
		"equal":           assertEqual,
		"contains":        assertContains,
		"truthy":          assertTruthy,
		"raises":          assertRaises,
	}
	for name, function := range methods {
		table.RawSetString(name, L.NewFunction(function))
	}
	table.RawSetString("http", env.http.value(L))
	return table
}

// raise turns a failed call into a Lua error: typed plugin errors keep
// their code for t:raises.
func raise(L *lua.LState, err error) {
	var pluginError *luaplugin.PluginError
	if errors.As(err, &pluginError) {
		luaerror.Raise(L, pluginError.Err)
	}
	if typed, ok := luaerror.FromAPIError(err); ok {
		luaerror.Raise(L, typed)
	}
	L.RaiseError("%s", err.Error())
}

func (object *caseObject) check(err error) {
	if err != nil {
		raise(object.L, err)
	}
}

// decodeInto reads a Lua value into a Go value through JSON.
func decodeInto(value lua.LValue, target any) error {
	encoded, err := luavalue.Encode(value, luavalue.EncodeOptions{})
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, target)
}

// push turns a Go value into a Lua value through JSON.
func (object *caseObject) push(value any) int {
	encoded, err := json.Marshal(value)
	object.check(err)
	decoded, err := luavalue.Decode(object.L, encoded)
	object.check(err)
	object.L.Push(decoded)
	return 1
}

// optionalString reads an optional string argument.
func optionalString(L *lua.LState, index int) string {
	if value, ok := L.Get(index).(lua.LString); ok {
		return string(value)
	}
	return ""
}

func (object *caseObject) credentials(L *lua.LState) int {
	var entries []fixture
	if err := decodeInto(L.CheckTable(2), &entries); err != nil {
		L.RaiseError("t:credentials: %s", err.Error())
	}
	for _, entry := range entries {
		object.check(object.env.addCredential(entry))
	}
	return 0
}

// credential returns a snapshot of a credential: id, label, data,
// billing, disabled, blocks and status, with blocked(model) for the first
// block, of any model when none is given.
func (object *caseObject) credential(L *lua.LState) int {
	env := object.env
	id, err := env.credentialID(L.CheckString(2))
	object.check(err)
	stored, err := env.store.Get(env.ctx, id)
	object.check(err)
	status, err := env.store.Status(env.ctx, id)
	object.check(err)
	owner, err := env.providers.Get(env.ctx, stored.ProviderID)
	object.check(err)
	snapshot := map[string]any{
		"id": env.credentialName(id), "label": stored.Label, "data": stored.Data,
		"billing":  env.runtime.CredentialBilling(owner.TypeKey, stored),
		"disabled": stored.Disabled, "disabled_reason": stored.DisabledReason,
	}
	if stored.ExpiresAt != nil {
		snapshot["expires_at"] = stored.ExpiresAt.Unix()
	}
	if status != nil {
		snapshot["status"] = status
	}
	blocks := env.meters.Blocks(stored.ProviderID, id)
	snapshot["blocks"] = blocks
	object.push(snapshot)
	table := L.Get(-1).(*lua.LTable)
	table.RawSetString("blocked", L.NewFunction(func(L *lua.LState) int {
		model := optionalString(L, 2)
		for _, block := range blocks {
			if model == "" || block.Model == model {
				return object.push(block)
			}
		}
		L.Push(lua.LNil)
		return 1
	}))
	return 1
}

func (object *caseObject) configure(L *lua.LState, target map[string]map[string]any) int {
	values, err := luavalue.ToMap(L.CheckTable(2))
	if err != nil {
		L.RaiseError("%s", err.Error())
	}
	key, err := object.env.providerKey(optionalString(L, 3))
	object.check(err)
	target[key] = values
	object.check(object.env.reconfigure(key))
	return 0
}

func (object *caseObject) settings(L *lua.LState) int {
	return object.configure(L, object.env.settings)
}

func (object *caseObject) switches(L *lua.LState) int {
	return object.configure(L, object.env.switches)
}

func (object *caseObject) routerSettings(L *lua.LState) int {
	options := luavalue.CheckOptions(L, L.CheckTable(2), "t:router_settings", "fetch_remote_urls", "max_upload_bytes")
	if options.Has("fetch_remote_urls") {
		object.env.fetchRemoteURLs = options.Bool("fetch_remote_urls", false)
	}
	if options.Has("max_upload_bytes") {
		object.env.maxUploadBytes = options.Size("max_upload_bytes", object.env.maxUploadBytes, 1, 1<<30)
	}
	return 0
}

// meta builds the identity of a call to a provider's model.
func (object *caseObject) meta(key, model string) (luaplugin.HandlerMeta, *models.ProviderInstance) {
	instance, err := object.env.fresh(key)
	object.check(err)
	return luaplugin.HandlerMeta{
		ProviderID: instance.ID, TypeKey: instance.TypeKey, Model: models.ModelId(instance.ID + "/" + model),
		ProviderConfig: instance.Config, Traffic: true,
		Record: func(record luaplugin.RequestRecord) { object.env.record = &record.ReplyRecord },
	}, instance
}

// streamOption reads { stream = true } at index.
func streamOption(L *lua.LState, index int) bool {
	options, ok := L.Get(index).(*lua.LTable)
	return ok && lua.LVAsBool(options.RawGetString("stream"))
}

func (object *caseObject) chat(L *lua.LState) int {
	key := L.CheckString(2)
	var request models.ChatCompletionRequest
	if err := decodeInto(L.CheckTable(3), &request); err != nil {
		L.RaiseError("t:chat: %s", err.Error())
	}
	meta, _ := object.meta(key, string(request.Model))
	request.Model = meta.Model
	if streamOption(L, 4) {
		request.Stream = true
		var buffer bytes.Buffer
		object.check(object.env.runtime.CompleteStream(object.env.ctx, meta, &request, &buffer))
		L.Push(object.chunks(buffer.Bytes()))
		return 1
	}
	response, err := object.env.runtime.Complete(object.env.ctx, meta, &request)
	object.check(err)
	return object.push(response)
}

// chunks parses a server-sent chat stream into its data objects.
func (object *caseObject) chunks(body []byte) *lua.LTable {
	L := object.L
	list := L.NewTable()
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64<<10), 16<<20)
	var data []string
	flush := func() {
		text := strings.Join(data, "\n")
		data = nil
		if text == "" || text == "[DONE]" {
			return
		}
		decoded, err := luavalue.Decode(L, []byte(text))
		if err != nil {
			decoded = lua.LString(text)
		}
		list.Append(decoded)
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	flush()
	return list
}

func (object *caseObject) responses(L *lua.LState) int {
	key := L.CheckString(2)
	var request models.ResponseRequest
	if err := decodeInto(L.CheckTable(3), &request); err != nil {
		L.RaiseError("t:responses: %s", err.Error())
	}
	meta, _ := object.meta(key, string(request.Model))
	request.Model = meta.Model
	request.Stream = streamOption(L, 4)
	answer, err := object.env.runtime.Respond(object.env.ctx, meta, &request)
	object.check(err)
	response := models.ResponseObjectFromChat(models.NewResponseID(), &request, answer)
	if !request.Stream {
		return object.push(response)
	}
	events := []map[string]any{}
	for _, event := range models.ResponseStreamEvents(response) {
		events = append(events, map[string]any{"event": event.Name, "data": event.Data})
	}
	return object.push(events)
}

// unary runs a handler that takes a JSON request with a model.
func unary[Request any, Response any](object *caseObject, name string, setModel func(*Request) *models.ModelId, call func(luaplugin.HandlerMeta, *Request) (Response, error)) int {
	L := object.L
	key := L.CheckString(2)
	var request Request
	if err := decodeInto(L.CheckTable(3), &request); err != nil {
		L.RaiseError("t:%s: %s", name, err.Error())
	}
	model := setModel(&request)
	meta, _ := object.meta(key, string(*model))
	*model = meta.Model
	response, err := call(meta, &request)
	object.check(err)
	return object.push(response)
}

func (object *caseObject) embeddings(L *lua.LState) int {
	return unary(object, "embeddings", func(request *models.EmbeddingsRequest) *models.ModelId { return &request.Model },
		func(meta luaplugin.HandlerMeta, request *models.EmbeddingsRequest) (*models.EmbeddingsResponse, error) {
			return object.env.runtime.Embed(object.env.ctx, meta, request)
		})
}

func (object *caseObject) images(L *lua.LState) int {
	return unary(object, "images", func(request *models.ImageGenerationRequest) *models.ModelId { return &request.Model },
		func(meta luaplugin.HandlerMeta, request *models.ImageGenerationRequest) (*models.ImageGenerationResponse, error) {
			return object.env.runtime.GenerateImage(object.env.ctx, meta, request)
		})
}

// speech returns { audio, format }: audio is the raw answer as a string.
func (object *caseObject) speech(L *lua.LState) int {
	var request models.SpeechRequest
	if err := decodeInto(L.CheckTable(3), &request); err != nil {
		L.RaiseError("t:speech: %s", err.Error())
	}
	meta, _ := object.meta(L.CheckString(2), string(request.Model))
	request.Model = meta.Model
	response, err := object.env.runtime.Speech(object.env.ctx, meta, &request)
	object.check(err)
	audio := response.Audio
	if response.Body != nil {
		audio, err = io.ReadAll(response.Body)
		object.check(errors.Join(err, response.Body.Close()))
	}
	result := L.NewTable()
	result.RawSetString("audio", lua.LString(audio))
	result.RawSetString("format", lua.LString(response.Format))
	L.Push(result)
	return 1
}

func (object *caseObject) moderations(L *lua.LState) int {
	return unary(object, "moderations", func(request *models.ModerationRequest) *models.ModelId { return &request.Model },
		func(meta luaplugin.HandlerMeta, request *models.ModerationRequest) (*models.ModerationResponse, error) {
			return object.env.runtime.Moderate(object.env.ctx, meta, request)
		})
}

func (object *caseObject) videos(L *lua.LState) int {
	key := L.CheckString(2)
	action := L.CheckString(3)
	table := L.CheckTable(4)
	switch action {
	case "create":
		var request models.VideoGenerationRequest
		if err := decodeInto(table, &request); err != nil {
			L.RaiseError("t:videos(create): %s", err.Error())
		}
		meta, _ := object.meta(key, string(request.Model))
		request.Model = meta.Model
		job, err := object.env.runtime.SubmitVideo(object.env.ctx, meta, &request)
		object.check(err)
		return object.push(job)
	case "poll":
		options := luavalue.CheckOptions(L, table, "t:videos(poll)", "model", "job_id")
		meta, _ := object.meta(key, options.String("model", ""))
		job, err := object.env.runtime.PollVideo(object.env.ctx, meta, meta.Model, options.String("job_id", ""))
		object.check(err)
		return object.push(job)
	case "content":
		options := luavalue.CheckOptions(L, table, "t:videos(content)", "model", "job_id", "index")
		meta, _ := object.meta(key, options.String("model", ""))
		content, err := object.env.runtime.VideoContent(object.env.ctx, meta, meta.Model, options.String("job_id", ""), options.Integer("index", 0, 0, 100))
		object.check(err)
		data := content.Video
		if content.Body != nil {
			var readErr error
			data, readErr = io.ReadAll(content.Body)
			object.check(errors.Join(readErr, content.Body.Close()))
		}
		result := L.NewTable()
		result.RawSetString("data", lua.LString(data))
		result.RawSetString("content_type", lua.LString(content.ContentType))
		L.Push(result)
		return 1
	default:
		L.ArgError(3, "action must be \"create\", \"poll\" or \"content\"")
		return 0
	}
}

// transcriptions takes { model, file, file_name, content_type, language,
// prompt, task }: file is the raw audio as a string.
func (object *caseObject) transcriptions(L *lua.LState) int {
	key := L.CheckString(2)
	options := luavalue.CheckOptions(L, L.CheckTable(3), "t:transcriptions", "model", "file", "file_name", "content_type", "language", "prompt", "task", "response_format")
	meta, _ := object.meta(key, options.String("model", ""))
	request := &models.TranscriptionRequest{
		Task: options.String("task", "transcribe"), Model: meta.Model, File: []byte(options.String("file", "")),
		FileName: options.String("file_name", "audio.wav"), ContentType: options.String("content_type", "audio/wav"),
		Language: options.String("language", ""), Prompt: options.String("prompt", ""),
		ResponseFormat: options.String("response_format", "json"),
	}
	response, err := object.env.runtime.Transcribe(object.env.ctx, meta, request)
	object.check(err)
	return object.push(response)
}

func (object *caseObject) models(L *lua.LState) int {
	instance, err := object.env.fresh(optionalString(L, 2))
	object.check(err)
	list, err := object.env.runtime.GetModelInfos(object.env.ctx, instance.ID, instance.TypeKey, instance.Config)
	object.check(err)
	return object.push(list)
}

// fetchProxies runs a proxy source's fetch and returns { url, country }
// rows.
func (object *caseObject) fetchProxies(L *lua.LState) int {
	name := L.CheckString(2)
	sourceKey := ""
	for _, key := range object.env.plugin.ProxySourceKeys() {
		qualified := luaplugin.QualifiedSourceKey(object.env.plugin.ID, key)
		if key == name || qualified == name {
			sourceKey = qualified
		}
	}
	if sourceKey == "" {
		L.RaiseError("the plugin has no proxy source %q", name)
	}
	candidates, err := object.env.runtime.FetchProxies(object.env.ctx, sourceKey)
	object.check(err)
	rows := make([]map[string]string, 0, len(candidates))
	for _, candidate := range candidates {
		row := map[string]string{"url": candidate.URL}
		if candidate.Country != "" {
			row["country"] = candidate.Country
		}
		rows = append(rows, row)
	}
	return object.push(rows)
}

func pushTestResult(object *caseObject, result luaplugin.TestResult) int {
	value := map[string]any{"status": result.Status, "message": result.Message, "sample": result.Sample}
	if result.RetryAfter > 0 {
		value["retry_after"] = result.RetryAfter.Seconds()
	}
	return object.push(value)
}

func (object *caseObject) testCredential(L *lua.LState) int {
	env := object.env
	id, err := env.credentialID(L.CheckString(2))
	object.check(err)
	stored, err := env.store.Get(env.ctx, id)
	object.check(err)
	instance, err := env.providers.Get(env.ctx, stored.ProviderID)
	object.check(err)
	result, err := env.runtime.TestCredential(env.ctx, instance.ID, instance.TypeKey, stored)
	object.check(err)
	return pushTestResult(object, result)
}

// testModel runs test_model for a provider's model; family defaults to
// chat and input to text.
func (object *caseObject) testModel(L *lua.LState) int {
	meta, _ := object.meta(L.CheckString(2), L.CheckString(3))
	family := optionalString(L, 4)
	if family == "" {
		family = "chat"
	}
	result, err := object.env.runtime.TestModel(object.env.ctx, meta, family, optionalString(L, 5))
	object.check(err)
	return pushTestResult(object, result)
}

func (object *caseObject) runJob(L *lua.LState) int {
	instance, err := object.env.fresh(L.CheckString(2))
	object.check(err)
	reason := optionalString(L, 4)
	if reason == "" {
		reason = "manual"
	}
	object.check(object.env.runtime.RunJob(object.env.ctx, instance.TypeKey, L.CheckString(3), reason, instance.ID, instance.Config))
	return 0
}

func (object *caseObject) lifecycle(L *lua.LState) int {
	instance, err := object.env.fresh(L.CheckString(2))
	object.check(err)
	object.check(object.env.runtime.RunLifecycleHook(object.env.ctx, instance, L.CheckString(3), optionalString(L, 4)))
	return 0
}

// migrate marks every provider and credential as migrated to
// from_version, then runs the data migrations up to the plugin version.
func (object *caseObject) migrate(L *lua.LState) int {
	env := object.env
	from := L.CheckString(2)
	if len(env.instances) == 0 {
		_, err := env.instance("")
		object.check(err)
	}
	object.check(env.runtime.MarkStorageMigrated(env.ctx, env.plugin.ID, from))
	directory := env.providers.Directory()
	for key, instance := range env.instances {
		object.check(directory.SetMigratedVersion(env.ctx, instance.ID, from))
		credentials, err := env.store.List(env.ctx, instance.ID)
		object.check(err)
		for _, stored := range credentials {
			object.check(env.store.SetMigratedVersion(env.ctx, stored.ID, from))
		}
		current, err := env.fresh(key)
		object.check(err)
		object.check(env.runtime.RetryMigration(env.ctx, current))
	}
	return 0
}

// meter returns the projected state of a meter, or nil without readings.
// The scope names a provider, credential, model, group and exit.
func (object *caseObject) meter(L *lua.LState) int {
	env := object.env
	name := L.CheckString(2)
	options := luavalue.CheckOptions(L, L.OptTable(3, L.NewTable()), "t:meter", "provider", "credential", "model", "group", "exit")
	instance, err := env.fresh(options.String("provider", ""))
	object.check(err)
	scope := luaplugin.MeterScope{ProviderID: instance.ID, Meter: name, Model: options.String("model", ""), Group: options.String("group", ""), Exit: options.String("exit", "")}
	if credential := options.String("credential", ""); credential != "" {
		scope.CredentialID, err = env.credentialID(credential)
		object.check(err)
	}
	state, err := env.meters.Meter(env.ctx, scope)
	object.check(err)
	if state == nil {
		L.Push(lua.LNil)
		return 1
	}
	L.Push(luaplugin.MeterStateValue(L, state))
	return 1
}

func (object *caseObject) requestRecord(L *lua.LState) int {
	if object.env.record == nil {
		L.Push(lua.LNil)
		return 1
	}
	return object.push(object.env.record)
}

// advance moves the clock and fires the view timers that came due.
func (object *caseObject) advance(L *lua.LState) int {
	duration, err := luavalue.DurationValue(L.Get(2))
	if err != nil {
		L.RaiseError("t:advance: %s", err.Error())
	}
	if duration <= 0 {
		L.RaiseError("t:advance: the duration must be positive")
	}
	target := object.env.clock.Now().Add(duration)
	for step := 0; step < maxTimerFires; step++ {
		view, due := object.nextTimer(target)
		if view == nil {
			break
		}
		object.env.clock.advance(due.Sub(object.env.clock.Now()))
		view.fireTimer(L)
	}
	object.env.clock.advance(target.Sub(object.env.clock.Now()))
	return 0
}

// maxTimerFires bounds the timers one t:advance fires.
const maxTimerFires = 10000

func (object *caseObject) nextTimer(target time.Time) (*viewDriver, time.Time) {
	var first *viewDriver
	var firstDue time.Time
	for _, view := range object.env.views {
		due, ok := view.nextDue()
		if !ok || due.After(target) {
			continue
		}
		if first == nil || due.Before(firstDue) {
			first, firstDue = view, due
		}
	}
	return first, firstDue
}

func (object *caseObject) openView(L *lua.LState) int {
	view, err := openViewDriver(object, L.CheckString(2), L.CheckString(3), L.OptTable(4, L.NewTable()))
	if err != nil {
		raise(L, fmt.Errorf("t:open_view: %w", err))
	}
	object.env.views = append(object.env.views, view)
	L.Push(view.value(L))
	return 1
}
