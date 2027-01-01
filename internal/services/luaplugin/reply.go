package luaplugin

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// finishReasons are the reasons reply:finish takes.
var finishReasons = map[string]bool{"stop": true, "length": true, "tool_calls": true, "content_filter": true}

// ReportedCost is a charge the upstream reported for one request.
type ReportedCost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// ReplyRecord is what a text handler reported besides the answer.
type ReplyRecord struct {
	Usage       *models.ChatCompletionUsage `json:"usage,omitempty"`
	Cost        *ReportedCost               `json:"cost,omitempty"`
	Consumption []MeterConsumption          `json:"consumption,omitempty"`
	// UpstreamResponseID is the upstream Responses id, for providers that
	// keep conversation state themselves.
	UpstreamResponseID string `json:"upstream_response_id,omitempty"`
}

// RequestRecord is what the router accounts for one served request.
type RequestRecord struct {
	ReplyRecord
	// CredentialID is the credential that served the request, or "".
	CredentialID string
	// Billing is the billing kind of that credential, or of a keyless
	// provider. Empty reads as metered.
	Billing string
	// Exit is the scope key of the address the request left from.
	Exit string
	// Group is the meter group of the model.
	Group string
	// Images and Seconds count generated images and seconds of audio.
	Images  int
	Seconds float64
	// Observed lists the meter scopes read while the request ran.
	Observed []MeterScope
}

// requestRecord completes a reply record with what the call used.
func (inv *invocation) requestRecord(reply ReplyRecord) RequestRecord {
	result := inv.media
	result.ReplyRecord = reply
	result.Observed = inv.observed
	result.Exit = directExit
	if inv.provider != nil {
		result.Billing = inv.provider.Billing
	}
	if count := len(inv.attempts); count > 0 {
		last := inv.attempts[count-1]
		if last.credential != nil {
			result.CredentialID, result.Billing = last.credential.ID, inv.provider.billingOf(last.credential)
		}
		if last.exitURL != "" {
			result.Exit = exitID(last.exitURL)
		}
	} else if len(inv.used) == 1 {
		for id, credential := range inv.used {
			result.CredentialID, result.Billing = id, inv.provider.billingOf(credential)
		}
	}
	if kind, ok := inv.billing[result.CredentialID]; ok {
		result.Billing = kind
	}
	result.Group = inv.service.ModelGroup(inv.providerID(), inv.requestModel())
	return result
}

// replyChoice accumulates one choice of the answer.
type replyChoice struct {
	index       int
	text        strings.Builder
	reasoning   strings.Builder
	signature   string
	refusal     strings.Builder
	hasRefusal  bool
	toolCalls   []models.ChatToolCall
	annotations []models.ChatAnnotation
	images      []models.ChatImage
	audio       *models.ChatAudio
	logprobs    []any
	finish      string
	roleSent    bool
	finished    bool
}

// replyWriter is the Go side of the reply object of chat and responses.
type replyWriter struct {
	handler string
	out     io.Writer
	flush   func()
	id      string
	model   string
	created int64
	choices []*replyChoice
	usage   *models.ChatCompletionUsage
	cost    *ReportedCost
	consume []MeterConsumption
	wrote   bool
	err     error
	// upstreamID is the response id of a responses upstream.
	upstreamID string
	// convert turns a reported cost into USD, when the usage engine can.
	convert func(amount float64, from string) (float64, bool)
}

func newReplyWriter(handler, id, model string, out io.Writer, now time.Time) *replyWriter {
	writer := &replyWriter{handler: handler, out: out, id: id, model: model, created: now.Unix()}
	if flusher, ok := out.(interface{ Flush() }); ok {
		writer.flush = flusher.Flush
	}
	return writer
}

func (w *replyWriter) started() bool { return w.wrote }

// discard drops an answer that never reached the client, so the next
// attempt starts clean. A unary reply only accumulates, and a failed attempt
// must not leave its partial text in front of the next one.
func (w *replyWriter) discard() {
	if w.wrote {
		return
	}
	w.choices, w.usage, w.cost, w.consume, w.upstreamID = nil, nil, nil, nil, ""
}

func (w *replyWriter) choice(index int) *replyChoice {
	for len(w.choices) <= index {
		w.choices = append(w.choices, &replyChoice{index: len(w.choices)})
	}
	return w.choices[index]
}

// emit writes one stream chunk. Unary replies only accumulate.
func (w *replyWriter) emit(choice *replyChoice, delta models.ChatMessage, finish *string, logprobs any) error {
	if w.out == nil {
		return nil
	}
	if !choice.roleSent {
		delta.Role = "assistant"
		choice.roleSent = true
	}
	chunk := models.StreamChunk{
		ID: w.id, Object: "chat.completion.chunk", Created: w.created, Model: w.model,
		Choices: []models.StreamChunkChoice{{Index: choice.index, Delta: delta, FinishReason: finish, Logprobs: logprobs}},
	}
	return w.writeChunk(chunk)
}

func (w *replyWriter) writeChunk(chunk models.StreamChunk) error {
	if w.err != nil {
		return w.err
	}
	encoded, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w.out, "data: %s\n\n", encoded); err != nil {
		w.err = err
		return err
	}
	w.wrote = true
	if w.flush != nil {
		w.flush()
	}
	return nil
}

func (w *replyWriter) checkOpen(choice *replyChoice) error {
	if choice.finished {
		return errors.New("reply: the choice is already finished")
	}
	return nil
}

func (w *replyWriter) addText(choice *replyChoice, text string) error {
	if err := w.checkOpen(choice); err != nil || text == "" {
		return err
	}
	choice.text.WriteString(text)
	return w.emit(choice, models.ChatMessage{Content: text}, nil, nil)
}

func (w *replyWriter) addReasoning(choice *replyChoice, text, signature string) error {
	if err := w.checkOpen(choice); err != nil {
		return err
	}
	if text == "" && signature == "" {
		return nil
	}
	choice.reasoning.WriteString(text)
	if signature != "" {
		choice.signature = signature
	}
	return w.emit(choice, models.ChatMessage{ReasoningContent: text, ReasoningSignature: signature}, nil, nil)
}

func (w *replyWriter) addRefusal(choice *replyChoice, text string) error {
	if err := w.checkOpen(choice); err != nil || text == "" {
		return err
	}
	choice.refusal.WriteString(text)
	choice.hasRefusal = true
	return w.emit(choice, models.ChatMessage{Refusal: &text}, nil, nil)
}

// startToolCall begins a tool call and returns its index.
func (w *replyWriter) startToolCall(choice *replyChoice, id, name, arguments string) (int, error) {
	if err := w.checkOpen(choice); err != nil {
		return 0, err
	}
	if name == "" {
		return 0, errors.New("reply:tool_call: name is required")
	}
	index := len(choice.toolCalls)
	if id == "" {
		id = fmt.Sprintf("call_%s_%d_%d", strings.TrimPrefix(w.id, "chatcmpl-"), choice.index, index)
	}
	choice.toolCalls = append(choice.toolCalls, models.ChatToolCall{ID: id, Type: "function", Function: models.ChatToolFunction{Name: name, Arguments: arguments}})
	position := index
	return index, w.emit(choice, models.ChatMessage{ToolCalls: []models.ChatToolCall{{
		Index: &position, ID: id, Type: "function", Function: models.ChatToolFunction{Name: name, Arguments: arguments},
	}}}, nil, nil)
}

func (w *replyWriter) addToolArguments(choice *replyChoice, index int, text string) error {
	if err := w.checkOpen(choice); err != nil {
		return err
	}
	if index < 0 || index >= len(choice.toolCalls) {
		return fmt.Errorf("reply:tool_arguments: no tool call with index %d", index)
	}
	if text == "" {
		return nil
	}
	choice.toolCalls[index].Function.Arguments += text
	position := index
	return w.emit(choice, models.ChatMessage{ToolCalls: []models.ChatToolCall{{Index: &position, Function: models.ChatToolFunction{Arguments: text}}}}, nil, nil)
}

func (w *replyWriter) addAnnotation(choice *replyChoice, annotation models.ChatAnnotation) error {
	if err := w.checkOpen(choice); err != nil {
		return err
	}
	choice.annotations = append(choice.annotations, annotation)
	return w.emit(choice, models.ChatMessage{Annotations: []models.ChatAnnotation{annotation}}, nil, nil)
}

func (w *replyWriter) addImage(choice *replyChoice, image models.ChatImage) error {
	if err := w.checkOpen(choice); err != nil {
		return err
	}
	choice.images = append(choice.images, image)
	return w.emit(choice, models.ChatMessage{Images: []models.ChatImage{image}}, nil, nil)
}

func (w *replyWriter) addAudio(choice *replyChoice, audio models.ChatAudio) error {
	if err := w.checkOpen(choice); err != nil {
		return err
	}
	if choice.audio == nil {
		copied := audio
		choice.audio = &copied
	} else {
		existing, err := base64.StdEncoding.DecodeString(choice.audio.Data)
		if err != nil {
			return err
		}
		added, err := base64.StdEncoding.DecodeString(audio.Data)
		if err != nil {
			return err
		}
		choice.audio.Data = base64.StdEncoding.EncodeToString(append(existing, added...))
		choice.audio.Transcript += audio.Transcript
		if audio.ID != "" {
			choice.audio.ID = audio.ID
		}
		if audio.Format != "" {
			choice.audio.Format = audio.Format
		}
	}
	return w.emit(choice, models.ChatMessage{Audio: &audio}, nil, nil)
}

func (w *replyWriter) addLogprobs(choice *replyChoice, entries []any) error {
	if err := w.checkOpen(choice); err != nil || len(entries) == 0 {
		return err
	}
	choice.logprobs = append(choice.logprobs, entries...)
	return w.emit(choice, models.ChatMessage{}, nil, map[string]any{"content": entries})
}

func (w *replyWriter) setFinish(choice *replyChoice, reason string) error {
	if !finishReasons[reason] {
		return fmt.Errorf("reply:finish: unknown reason %q", reason)
	}
	if choice.finished {
		return nil
	}
	choice.finish = reason
	choice.finished = true
	return w.emit(choice, models.ChatMessage{}, &reason, nil)
}

func defaultFinish(choice *replyChoice) string {
	if len(choice.toolCalls) > 0 {
		return "tool_calls"
	}
	return "stop"
}

// close ends the stream: finish reasons the handler left out, the usage
// chunk and the terminator.
func (w *replyWriter) close() error {
	if len(w.choices) == 0 {
		w.choice(0)
	}
	for _, choice := range w.choices {
		if !choice.finished {
			if err := w.setFinish(choice, defaultFinish(choice)); err != nil {
				return err
			}
		}
	}
	if w.out == nil {
		return nil
	}
	if w.usage != nil {
		if err := w.writeChunk(models.StreamChunk{ID: w.id, Object: "chat.completion.chunk", Created: w.created, Model: w.model, Choices: []models.StreamChunkChoice{}, Usage: w.usage}); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(w.out, "data: [DONE]\n\n"); err != nil {
		return err
	}
	if w.flush != nil {
		w.flush()
	}
	return nil
}

// response builds the unary answer.
func (w *replyWriter) response() (*models.ChatCompletionResponse, error) {
	if len(w.choices) == 0 {
		return nil, errors.New("the handler wrote no answer")
	}
	result := &models.ChatCompletionResponse{ID: w.id, Object: "chat.completion", Created: w.created, Model: w.model}
	empty := true
	for _, choice := range w.choices {
		message := models.ChatMessage{
			Role: "assistant", Content: choice.text.String(), ReasoningContent: choice.reasoning.String(),
			ReasoningSignature: choice.signature, ToolCalls: choice.toolCalls, Annotations: choice.annotations,
			Images: choice.images, Audio: choice.audio,
		}
		if choice.hasRefusal {
			refusal := choice.refusal.String()
			message.Refusal = &refusal
		}
		// A content filter stop is a whole answer without content, and so is
		// a length stop: hidden reasoning can spend the whole budget.
		if message.Content != "" || message.ReasoningContent != "" || len(message.ToolCalls) > 0 || message.Refusal != nil || len(message.Images) > 0 || message.Audio != nil || choice.finish == "content_filter" || choice.finish == "length" {
			empty = false
		}
		finish := choice.finish
		if finish == "" {
			finish = defaultFinish(choice)
		}
		entry := models.ChatCompletionChoice{Index: choice.index, Message: message, FinishReason: finish}
		if len(choice.logprobs) > 0 {
			entry.Logprobs = map[string]any{"content": choice.logprobs}
		}
		result.Choices = append(result.Choices, entry)
	}
	if empty {
		return nil, errors.New("the handler wrote an empty answer")
	}
	if w.usage != nil {
		result.Usage = *w.usage
	}
	return result, nil
}

func (w *replyWriter) record() ReplyRecord {
	return ReplyRecord{Usage: w.usage, Cost: w.cost, Consumption: w.consume, UpstreamResponseID: w.upstreamID}
}

// applyMessage writes a whole OpenAI message, from reply:response.
func (w *replyWriter) applyMessage(choice *replyChoice, message models.ChatMessage, finish string) error {
	if err := w.addReasoning(choice, message.ReasoningContent, message.ReasoningSignature); err != nil {
		return err
	}
	text := message.Content
	if text == "" && len(message.ContentParts) > 0 {
		text = message.TextContent()
	}
	if err := w.addText(choice, text); err != nil {
		return err
	}
	if message.Refusal != nil {
		if err := w.addRefusal(choice, *message.Refusal); err != nil {
			return err
		}
	}
	for _, call := range message.ToolCalls {
		if _, err := w.startToolCall(choice, call.ID, call.Function.Name, call.Function.Arguments); err != nil {
			return err
		}
	}
	for _, annotation := range message.Annotations {
		if err := w.addAnnotation(choice, annotation); err != nil {
			return err
		}
	}
	for _, image := range message.Images {
		if err := w.addImage(choice, image); err != nil {
			return err
		}
	}
	if message.Audio != nil {
		if err := w.addAudio(choice, *message.Audio); err != nil {
			return err
		}
	}
	if finish != "" {
		return w.setFinish(choice, normalizeFinish(finish))
	}
	return nil
}

// normalizeFinish maps upstream finish reasons onto the four the writer
// carries.
func normalizeFinish(reason string) string {
	switch reason {
	case "stop", "length", "tool_calls", "content_filter":
		return reason
	case "function_call":
		return "tool_calls"
	case "max_tokens", "max_output_tokens":
		return "length"
	}
	return "stop"
}

// applyChunk writes one raw OpenAI stream chunk.
func (w *replyWriter) applyChunk(chunk models.StreamChunk) error {
	if chunk.Usage != nil {
		w.setUsage(chunk.Usage)
	}
	for _, entry := range chunk.Choices {
		if entry.Index < 0 || entry.Index > 127 {
			return fmt.Errorf("reply:chunk: choice index %d is out of range", entry.Index)
		}
		choice := w.choice(entry.Index)
		delta := entry.Delta
		if err := w.addReasoning(choice, delta.ReasoningContent, delta.ReasoningSignature); err != nil {
			return err
		}
		if err := w.addText(choice, delta.Content); err != nil {
			return err
		}
		if delta.Refusal != nil {
			if err := w.addRefusal(choice, *delta.Refusal); err != nil {
				return err
			}
		}
		for _, call := range delta.ToolCalls {
			index := len(choice.toolCalls)
			if call.Index != nil {
				index = *call.Index
			}
			if index < len(choice.toolCalls) && call.Function.Name == "" {
				if err := w.addToolArguments(choice, index, call.Function.Arguments); err != nil {
					return err
				}
				continue
			}
			if _, err := w.startToolCall(choice, call.ID, call.Function.Name, call.Function.Arguments); err != nil {
				return err
			}
		}
		for _, annotation := range delta.Annotations {
			if err := w.addAnnotation(choice, annotation); err != nil {
				return err
			}
		}
		for _, image := range delta.Images {
			if err := w.addImage(choice, image); err != nil {
				return err
			}
		}
		if delta.Audio != nil {
			if err := w.addAudio(choice, *delta.Audio); err != nil {
				return err
			}
		}
		if logprobs, ok := entry.Logprobs.(map[string]any); ok {
			if content, ok := logprobs["content"].([]any); ok {
				if err := w.addLogprobs(choice, content); err != nil {
					return err
				}
			}
		}
		if entry.FinishReason != nil && *entry.FinishReason != "" {
			if err := w.setFinish(choice, normalizeFinish(*entry.FinishReason)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *replyWriter) setUsage(usage *models.ChatCompletionUsage) {
	copied := *usage
	if copied.TotalTokens == 0 {
		copied.TotalTokens = copied.PromptTokens + copied.CompletionTokens
	}
	if copied.Cost != nil {
		amount := *copied.Cost
		w.cost = &ReportedCost{Amount: amount, Currency: "USD"}
	}
	w.usage = &copied
}

// parseUsageTable reads a usage table (from reply:usage or test_model).
func parseUsageTable(L *lua.LState, value lua.LValue, caller string) (*models.ChatCompletionUsage, *ReportedCost) {
	options := luavalue.CheckOptions(L, value, caller,
		"input_tokens", "output_tokens", "cached_tokens", "cache_write_tokens",
		"reasoning_tokens", "audio_input_tokens", "audio_output_tokens",
		"image_input_tokens", "video_input_tokens", "file_input_tokens", "image_output_tokens", "cost")
	count := func(field string) int { return int(options.Int64(field, 0, 0, min(int64(1<<50), int64(math.MaxInt)))) }
	usage := &models.ChatCompletionUsage{PromptTokens: count("input_tokens"), CompletionTokens: count("output_tokens")}
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	cached, written, audioIn, imageIn, videoIn, fileIn := count("cached_tokens"), count("cache_write_tokens"), count("audio_input_tokens"), count("image_input_tokens"), count("video_input_tokens"), count("file_input_tokens")
	if cached+written+audioIn+imageIn+videoIn+fileIn > 0 {
		usage.PromptTokensDetails = &models.PromptTokensDetails{
			CachedTokens:     cached,
			CacheWriteTokens: written,
			AudioTokens:      audioIn,
			ImageTokens:      imageIn,
			VideoTokens:      videoIn,
			FileTokens:       fileIn,
		}
	}
	reasoning, audioOut, imageOut := count("reasoning_tokens"), count("audio_output_tokens"), count("image_output_tokens")
	if reasoning+audioOut+imageOut > 0 {
		usage.CompletionTokensDetails = &models.CompletionTokensDetails{
			ReasoningTokens: reasoning,
			AudioTokens:     audioOut,
			ImageTokens:     imageOut,
		}
	}
	var reported *ReportedCost
	switch cost := options.Get("cost").(type) {
	case *lua.LNilType:
	case lua.LNumber:
		if cost < 0 {
			options.Fail("cost", "must not be negative")
		}
		reported = &ReportedCost{Amount: float64(cost), Currency: "USD"}
	case *lua.LTable:
		costOptions := luavalue.CheckOptions(L, cost, caller+": cost", "amount", "currency")
		reported = &ReportedCost{Amount: costOptions.Number("amount", 0, 0, 1e9), Currency: strings.ToUpper(costOptions.String("currency", "USD"))}
		if !currencyPattern.MatchString(reported.Currency) {
			costOptions.Fail("currency", "must be an ISO 4217 code")
		}
	default:
		options.Fail("cost", "must be a number in USD or { amount, currency }")
	}
	return usage, reported
}

// readUsage reads a reply:usage table.
func (w *replyWriter) readUsage(L *lua.LState, value lua.LValue) {
	usage, reported := parseUsageTable(L, value, "reply:usage")
	w.cost = reported
	if w.cost != nil {
		if w.cost.Currency == "USD" {
			amount := w.cost.Amount
			usage.Cost = &amount
		} else if w.convert != nil {
			if amount, ok := w.convert(w.cost.Amount, w.cost.Currency); ok {
				usage.Cost = &amount
			}
		}
	}
	w.usage = usage
}

const replyMetatableKey = "luaplugin.reply"

// replyHandle is one reply object: the whole reply, or one choice of it.
type replyHandle struct {
	writer *replyWriter
	index  int
	inv    *invocation
}

func checkReply(L *lua.LState) *replyHandle {
	if userdata, ok := L.Get(1).(*lua.LUserData); ok {
		if handle, ok := userdata.Value.(*replyHandle); ok {
			return handle
		}
	}
	L.RaiseError("a reply method needs the reply: call it with ':'")
	return nil
}

func (handle *replyHandle) value(L *lua.LState) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = handle
	metatable, ok := L.G.Registry.RawGetString(replyMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		methods := replyMethods(L)
		metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
			handle := checkReply(L)
			name := L.CheckString(2)
			if name == "started" {
				L.Push(lua.LBool(handle.writer.started()))
				return 1
			}
			L.Push(methods.RawGetString(name))
			return 1
		}))
		metatable.RawSetString("__newindex", L.NewFunction(func(L *lua.LState) int {
			L.RaiseError("the reply is read-only: use its methods")
			return 0
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(replyMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func (handle *replyHandle) check(L *lua.LState, err error) {
	if err != nil {
		if handle.inv.ctx.Err() != nil {
			luaerror.Raise(L, luaerror.Cancelled())
		}
		L.RaiseError("%s", err.Error())
	}
}

func replyMethods(L *lua.LState) *lua.LTable {
	methods := L.NewTable()
	set := func(name string, function func(handle *replyHandle, choice *replyChoice, L *lua.LState) int) {
		methods.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			handle := checkReply(L)
			return function(handle, handle.writer.choice(handle.index), L)
		}))
	}
	textArgument := func(L *lua.LState, index int, caller string) string {
		value := L.Get(index)
		text, ok := value.(lua.LString)
		if !ok {
			L.ArgError(index, caller+" takes a string")
		}
		if !utf8.ValidString(string(text)) {
			L.ArgError(index, caller+" takes UTF-8 text")
		}
		return string(text)
	}
	chatOnly := func(handle *replyHandle, L *lua.LState, caller string) {
		if handle.writer.handler != HandlerChat {
			L.RaiseError("%s is for chat handlers: a responses handler uses reply:event and reply:result", caller)
		}
	}
	responsesOnly := func(handle *replyHandle, L *lua.LState, caller string) {
		if handle.writer.handler != HandlerResponses {
			L.RaiseError("%s is for responses handlers: a chat handler uses reply:chunk and reply:response", caller)
		}
	}
	set("text", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		handle.check(L, handle.writer.addText(choice, textArgument(L, 2, "reply:text")))
		return 0
	})
	set("reasoning", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		text := textArgument(L, 2, "reply:reasoning")
		options := luavalue.CheckOptions(L, L.Get(3), "reply:reasoning", "signature")
		handle.check(L, handle.writer.addReasoning(choice, text, options.String("signature", "")))
		return 0
	})
	set("refusal", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		handle.check(L, handle.writer.addRefusal(choice, textArgument(L, 2, "reply:refusal")))
		return 0
	})
	set("tool_call", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.Get(2), "reply:tool_call", "id", "name", "arguments")
		arguments := ""
		switch value := options.Get("arguments").(type) {
		case *lua.LNilType:
		case lua.LString:
			arguments = string(value)
		case *lua.LTable:
			encoded, err := luavalue.Encode(value, luavalue.EncodeOptions{})
			if err != nil {
				options.Fail("arguments", "%s", err.Error())
			}
			arguments = string(encoded)
		default:
			options.Fail("arguments", "must be a string or a table")
		}
		index, err := handle.writer.startToolCall(choice, options.String("id", ""), options.String("name", ""), arguments)
		handle.check(L, err)
		L.Push(lua.LNumber(index))
		return 1
	})
	set("tool_arguments", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		handle.check(L, handle.writer.addToolArguments(choice, L.CheckInt(2), textArgument(L, 3, "reply:tool_arguments")))
		return 0
	})
	set("annotation", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.Get(2), "reply:annotation", "type", "url", "title", "start", "stop")
		if kind := options.String("type", "url_citation"); kind != "url_citation" {
			options.Fail("type", "must be \"url_citation\"")
		}
		url := options.String("url", "")
		if url == "" {
			options.Fail("url", "is required")
		}
		length := utf8.RuneCountInString(choice.text.String())
		citation := &models.ChatURLCitation{
			URL: url, Title: options.String("title", ""),
			StartIndex: options.Integer("start", 0, 0, length),
			EndIndex:   options.Integer("stop", length, 0, length),
		}
		handle.check(L, handle.writer.addAnnotation(choice, models.ChatAnnotation{Type: "url_citation", URLCitation: citation}))
		return 0
	})
	set("image", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.Get(2), "reply:image", "data", "url", "content_type", "revised_prompt")
		image := models.ChatImage{Type: "image_url", RevisedPrompt: options.String("revised_prompt", "")}
		switch {
		case options.Has("data") && options.Has("url"):
			L.RaiseError("reply:image: pass data or url, not both")
		case options.Has("data"):
			image.ImageURL.URL = "data:" + options.String("content_type", "image/png") + ";base64," + base64.StdEncoding.EncodeToString([]byte(options.String("data", "")))
		case options.Has("url"):
			image.ImageURL.URL = options.String("url", "")
		default:
			L.RaiseError("reply:image: data or url is required")
		}
		handle.check(L, handle.writer.addImage(choice, image))
		return 0
	})
	set("audio", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.Get(2), "reply:audio", "data", "format", "transcript", "id", "expires_at")
		audio := models.ChatAudio{
			ID: options.String("id", ""), Format: options.String("format", ""), Transcript: options.String("transcript", ""),
			Data:      base64.StdEncoding.EncodeToString([]byte(options.String("data", ""))),
			ExpiresAt: int64(options.Number("expires_at", 0, 0, 1e12)),
		}
		handle.check(L, handle.writer.addAudio(choice, audio))
		return 0
	})
	set("logprobs", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		entries := L.CheckTable(2)
		converted := make([]any, 0, entries.Len())
		for i := 1; i <= entries.Len(); i++ {
			entry := luavalue.CheckOptions(L, entries.RawGetInt(i), fmt.Sprintf("reply:logprobs[%d]", i), "token", "logprob", "bytes", "top")
			item := map[string]any{"token": entry.String("token", ""), "logprob": entry.Number("logprob", 0, -1e9, 0)}
			if bytes := entry.TableField("bytes"); bytes != nil {
				values, err := luavalue.ToGo(bytes)
				if err != nil {
					entry.Fail("bytes", "%s", err.Error())
				}
				item["bytes"] = values
			}
			top := []any{}
			if alternatives := entry.TableField("top"); alternatives != nil {
				for j := 1; j <= alternatives.Len(); j++ {
					alternative := luavalue.CheckOptions(L, alternatives.RawGetInt(j), "reply:logprobs: top", "token", "logprob", "bytes")
					top = append(top, map[string]any{"token": alternative.String("token", ""), "logprob": alternative.Number("logprob", 0, -1e9, 0)})
				}
			}
			item["top_logprobs"] = top
			converted = append(converted, item)
		}
		handle.check(L, handle.writer.addLogprobs(choice, converted))
		return 0
	})
	set("usage", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		handle.writer.readUsage(L, L.Get(2))
		return 0
	})
	set("consume", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		meter := L.CheckString(2)
		handle.inv.meterDeclaration(L, meter, "reply:consume")
		amount := float64(L.CheckNumber(3))
		if amount < 0 {
			L.ArgError(3, "amount must not be negative")
		}
		options := luavalue.CheckOptions(L, L.Get(4), "reply:consume", "model", "group")
		handle.writer.consume = append(handle.writer.consume, MeterConsumption{Meter: meter, Amount: amount, Model: options.String("model", ""), Group: options.String("group", "")})
		return 0
	})
	set("finish", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		handle.check(L, handle.writer.setFinish(choice, L.OptString(2, defaultFinish(choice))))
		return 0
	})
	set("chunk", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		chatOnly(handle, L, "reply:chunk")
		var chunk models.StreamChunk
		handle.check(L, decodeLuaJSON(L.Get(2), &chunk))
		handle.check(L, handle.writer.applyChunk(chunk))
		return 0
	})
	set("response", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		chatOnly(handle, L, "reply:response")
		var body models.ChatCompletionResponse
		handle.check(L, decodeLuaJSON(L.Get(2), &body))
		if len(body.Choices) == 0 {
			L.RaiseError("reply:response: the response has no choices")
		}
		for _, entry := range body.Choices {
			handle.check(L, handle.writer.applyMessage(handle.writer.choice(entry.Index), entry.Message, entry.FinishReason))
		}
		if body.Usage.PromptTokens+body.Usage.CompletionTokens > 0 || body.Usage.Cost != nil {
			handle.writer.setUsage(&body.Usage)
		}
		return 0
	})
	set("event", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		responsesOnly(handle, L, "reply:event")
		var event map[string]any
		handle.check(L, decodeLuaJSON(L.Get(2), &event))
		handle.check(L, handle.writer.applyResponsesEvent(event))
		return 0
	})
	set("result", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		responsesOnly(handle, L, "reply:result")
		var body map[string]any
		handle.check(L, decodeLuaJSON(L.Get(2), &body))
		handle.check(L, handle.writer.applyResponsesResult(body))
		return 0
	})
	set("choice", func(handle *replyHandle, choice *replyChoice, L *lua.LState) int {
		chatOnly(handle, L, "reply:choice")
		index := L.CheckInt(2)
		if index < 0 || index > 127 {
			L.ArgError(2, "choice index must be 0 to 127")
		}
		L.Push((&replyHandle{writer: handle.writer, index: index, inv: handle.inv}).value(L))
		return 1
	})
	return methods
}

// decodeLuaJSON converts a Lua table into a Go value through JSON.
func decodeLuaJSON(value lua.LValue, target any) error {
	encoded, err := luavalue.Encode(value, luavalue.EncodeOptions{})
	if err != nil {
		return err
	}
	return json.Unmarshal(encoded, target)
}

func stringField(values map[string]any, key string) string {
	text, _ := values[key].(string)
	return text
}

func numberField(values map[string]any, key string) int {
	number, _ := values[key].(float64)
	return int(number)
}

// applyResponsesEvent maps one Responses stream event onto the writer.
func (w *replyWriter) applyResponsesEvent(event map[string]any) error {
	choice := w.choice(0)
	switch stringField(event, "type") {
	case "response.created", "response.in_progress":
		if response, ok := event["response"].(map[string]any); ok {
			w.upstreamID = stringField(response, "id")
		}
	case "response.output_text.delta":
		return w.addText(choice, stringField(event, "delta"))
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
		return w.addReasoning(choice, stringField(event, "delta"), "")
	case "response.refusal.delta":
		return w.addRefusal(choice, stringField(event, "delta"))
	case "response.output_item.added":
		item, _ := event["item"].(map[string]any)
		if stringField(item, "type") == "function_call" {
			_, err := w.startToolCall(choice, stringField(item, "call_id"), stringField(item, "name"), stringField(item, "arguments"))
			return err
		}
	case "response.output_item.done":
		item, _ := event["item"].(map[string]any)
		if stringField(item, "type") == "reasoning" {
			if signature := stringField(item, "encrypted_content"); signature != "" {
				return w.addReasoning(choice, "", signature)
			}
		}
	case "response.function_call_arguments.delta":
		if len(choice.toolCalls) == 0 {
			return errors.New("reply:event: arguments arrive before their function call")
		}
		return w.addToolArguments(choice, len(choice.toolCalls)-1, stringField(event, "delta"))
	case "response.output_text.annotation.added":
		annotation, _ := event["annotation"].(map[string]any)
		if stringField(annotation, "type") == "url_citation" {
			return w.addAnnotation(choice, models.ChatAnnotation{Type: "url_citation", URLCitation: &models.ChatURLCitation{
				URL: stringField(annotation, "url"), Title: stringField(annotation, "title"),
				StartIndex: numberField(annotation, "start_index"), EndIndex: numberField(annotation, "end_index"),
			}})
		}
	case "response.completed", "response.incomplete":
		response, _ := event["response"].(map[string]any)
		return w.finishResponses(choice, response)
	case "response.failed", "error":
		return errors.New("reply:event: the upstream response failed")
	}
	return nil
}

func (w *replyWriter) finishResponses(choice *replyChoice, response map[string]any) error {
	if response == nil {
		return w.setFinish(choice, defaultFinish(choice))
	}
	if id := stringField(response, "id"); id != "" {
		w.upstreamID = id
	}
	if usage, ok := response["usage"].(map[string]any); ok {
		w.setUsage(responsesUsage(usage))
	}
	reason := defaultFinish(choice)
	if stringField(response, "status") == "incomplete" {
		if details, ok := response["incomplete_details"].(map[string]any); ok && stringField(details, "reason") == "content_filter" {
			reason = "content_filter"
		} else {
			reason = "length"
		}
	}
	return w.setFinish(choice, reason)
}

func responsesUsage(usage map[string]any) *models.ChatCompletionUsage {
	result := &models.ChatCompletionUsage{PromptTokens: numberField(usage, "input_tokens"), CompletionTokens: numberField(usage, "output_tokens")}
	result.TotalTokens = result.PromptTokens + result.CompletionTokens
	if details, ok := usage["input_tokens_details"].(map[string]any); ok {
		cached := numberField(details, "cached_tokens")
		written := numberField(details, "cache_write_tokens")
		audio := numberField(details, "audio_tokens")
		image := numberField(details, "image_tokens")
		video := numberField(details, "video_tokens")
		file := numberField(details, "file_tokens")
		if cached+written+audio+image+video+file > 0 {
			result.PromptTokensDetails = &models.PromptTokensDetails{
				CachedTokens: cached, CacheWriteTokens: written, AudioTokens: audio,
				ImageTokens: image, VideoTokens: video, FileTokens: file,
			}
		}
	}
	if details, ok := usage["output_tokens_details"].(map[string]any); ok {
		reasoning := numberField(details, "reasoning_tokens")
		audio := numberField(details, "audio_tokens")
		image := numberField(details, "image_tokens")
		if reasoning+audio+image > 0 {
			result.CompletionTokensDetails = &models.CompletionTokensDetails{
				ReasoningTokens: reasoning, AudioTokens: audio, ImageTokens: image,
			}
		}
	}
	if cost, ok := usage["cost"].(float64); ok {
		result.Cost = &cost
	}
	return result
}

// applyResponsesResult maps a whole Responses object onto the writer.
func (w *replyWriter) applyResponsesResult(body map[string]any) error {
	choice := w.choice(0)
	output, _ := body["output"].([]any)
	for _, raw := range output {
		item, _ := raw.(map[string]any)
		switch stringField(item, "type") {
		case "reasoning":
			summaries, _ := item["summary"].([]any)
			for _, summary := range summaries {
				if part, ok := summary.(map[string]any); ok {
					if err := w.addReasoning(choice, stringField(part, "text"), ""); err != nil {
						return err
					}
				}
			}
			contents, _ := item["content"].([]any)
			for _, content := range contents {
				if part, ok := content.(map[string]any); ok && stringField(part, "type") == "reasoning_text" {
					if err := w.addReasoning(choice, stringField(part, "text"), ""); err != nil {
						return err
					}
				}
			}
			if signature := stringField(item, "encrypted_content"); signature != "" {
				if err := w.addReasoning(choice, "", signature); err != nil {
					return err
				}
			}
		case "message":
			contents, _ := item["content"].([]any)
			for _, content := range contents {
				part, _ := content.(map[string]any)
				switch stringField(part, "type") {
				case "output_text":
					if err := w.addText(choice, stringField(part, "text")); err != nil {
						return err
					}
					annotations, _ := part["annotations"].([]any)
					for _, raw := range annotations {
						annotation, _ := raw.(map[string]any)
						if stringField(annotation, "type") != "url_citation" {
							continue
						}
						if err := w.addAnnotation(choice, models.ChatAnnotation{Type: "url_citation", URLCitation: &models.ChatURLCitation{
							URL: stringField(annotation, "url"), Title: stringField(annotation, "title"),
							StartIndex: numberField(annotation, "start_index"), EndIndex: numberField(annotation, "end_index"),
						}}); err != nil {
							return err
						}
					}
				case "refusal":
					if err := w.addRefusal(choice, stringField(part, "refusal")); err != nil {
						return err
					}
				}
			}
		case "function_call":
			if _, err := w.startToolCall(choice, stringField(item, "call_id"), stringField(item, "name"), stringField(item, "arguments")); err != nil {
				return err
			}
		}
	}
	return w.finishResponses(choice, body)
}
