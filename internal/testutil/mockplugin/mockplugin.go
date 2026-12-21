// Package mockplugin owns deterministic Lua plugin fixtures for Go tests.
//
// Each builder returns one small source with a distinct type key, one model
// card per capability, and no network use. Tests install a fixture with
// Install, create a provider instance for its type key, and route by
// provider ID plus Fixture.Models entry.
package mockplugin

import "strings"

// Fixture is one deterministic Lua plugin source: its type key, the bare
// model names its catalog declares, the handlers it implements, and the
// source itself.
type Fixture struct {
	PluginName string
	TypeKey    string
	Models     []string
	Handlers   []string
	Source     string
}

// ModelID builds the provider/model id for the fixture's first model.
func (fixture Fixture) ModelID(providerID string) string {
	return providerID + "/" + fixture.Models[0]
}

const preamble = `local plugin = require("plugin")
local ui = require("ui")
local errors = require("errors")
`

const commonFields = `
  credentials = { ui.raw_json_form },

  test_credential = function(ctx, credential)
    return "healthy"
  end,

  test_model = function(ctx, model)
    return "healthy", nil, "mockplugin ok"
  end,
`

const chatHandler = `
  chat = function(ctx, request, reply)
    reply:text("mockplugin ok")
    reply:usage { input_tokens = 2, output_tokens = 2 }
    reply:finish("stop")
  end,
`

func assemble(pluginName, typeKey string, models, handlers []string, cards, bodies string) Fixture {
	id := "llm-router/" + strings.TrimPrefix(typeKey, "mockplugin-") + "-mock"
	return Fixture{
		PluginName: pluginName,
		TypeKey:    typeKey,
		Models:     models,
		Handlers:   handlers,
		Source: preamble + `
plugin.manifest {
  id = "` + id + `",
  name = "` + pluginName + `",
  version = "1.0.0",
  api = "3.0",
  description = "Deterministic ` + pluginName + ` fixture for Go tests. No network use.",
  hosts = { "example.com" },
}

plugin.provider("` + typeKey + `", {` + commonFields + `
  models = { ` + cards + ` },
` + bodies + `})
`,
	}
}

// Chat serves one chat model with a fixed answer.
func Chat() Fixture {
	return assemble("MockPlugin Chat", "mockplugin-chat",
		[]string{"chat"}, []string{"chat"},
		`{ name = "chat", display_name = "MockPlugin Chat" }`,
		chatHandler)
}

// Tools serves one chat model calling the first requested tool.
func Tools() Fixture {
	return assemble("MockPlugin Tools", "mockplugin-tools",
		[]string{"tools"}, []string{"chat"},
		`{ name = "tools", display_name = "MockPlugin Tools" }`,
		`
  chat = function(ctx, request, reply)
    local name = "get_weather"
    local first = request.tools and request.tools[1]
    if type(first) == "table" and type(first.name) == "string" then
      name = first.name
    end
    reply:tool_call { id = "call_mockplugin", name = name, arguments = "{}" }
    reply:usage { input_tokens = 2, output_tokens = 2 }
    reply:finish("tool_calls")
  end,
`)
}

// Limited serves one chat model reporting quota exhaustion on every call.
func Limited() Fixture {
	return assemble("MockPlugin Limited", "mockplugin-limited",
		[]string{"limited"}, []string{"chat"},
		`{ name = "limited", display_name = "MockPlugin Limited" }`,
		`
  chat = function(ctx, request, reply)
    error(errors.quota("mockplugin quota"))
  end,
`)
}

// Denied serves one chat model reporting an authentication failure.
func Denied() Fixture {
	return assemble("MockPlugin Denied", "mockplugin-denied",
		[]string{"denied"}, []string{"chat"},
		`{ name = "denied", display_name = "MockPlugin Denied" }`,
		`
  chat = function(ctx, request, reply)
    error(errors.authentication("mockplugin denied"))
  end,
`)
}

// Stream serves one chat model writing the answer in two parts.
func Stream() Fixture {
	return assemble("MockPlugin Stream", "mockplugin-stream",
		[]string{"stream"}, []string{"chat"},
		`{ name = "stream", display_name = "MockPlugin Stream" }`,
		`
  chat = function(ctx, request, reply)
    reply:text("mockplugin ")
    reply:text("ok")
    reply:usage { input_tokens = 2, output_tokens = 2 }
    reply:finish("stop")
  end,
`)
}

// Transcribe serves one transcription model with text plus segments.
func Transcribe() Fixture {
	return assemble("MockPlugin Transcribe", "mockplugin-transcribe",
		[]string{"transcribe"}, []string{"chat", "transcriptions"},
		`{ name = "transcribe", display_name = "MockPlugin Transcribe", serves = { "transcriptions" } }`,
		chatHandler+`
  transcriptions = function(ctx, request)
    return { text = "mockplugin transcript",
      segments = { { id = 0, start = 0.0, ["end"] = 1.0, text = "mockplugin transcript" } } }
  end,
`)
}

// Speech serves one speech model returning fixed WAV bytes.
func Speech() Fixture {
	return assemble("MockPlugin Speech", "mockplugin-speech",
		[]string{"speech"}, []string{"chat", "speech"},
		`{ name = "speech", display_name = "MockPlugin Speech", serves = { "speech" } }`,
		chatHandler+`
  speech = function(ctx, request)
    return { audio = "FAKEWAV", format = "wav" }
  end,
`)
}

// Image serves one image model returning one image by url.
func Image() Fixture {
	return assemble("MockPlugin Image", "mockplugin-image",
		[]string{"image"}, []string{"chat", "images"},
		`{ name = "image", display_name = "MockPlugin Image", serves = { "images" } }`,
		chatHandler+`
  images = function(ctx, request)
    return { images = { { data = "hi" } } }
  end,
`)
}

// Embeddings serves one embeddings model returning one vector per input.
func Embeddings() Fixture {
	return assemble("MockPlugin Embeddings", "mockplugin-embeddings",
		[]string{"embeddings"}, []string{"chat", "embeddings"},
		`{ name = "embeddings", display_name = "MockPlugin Embeddings", serves = { "embeddings" } }`,
		chatHandler+`
  embeddings = function(ctx, request)
    local vectors = {}
    for _ in ipairs(request.input) do
      vectors[#vectors + 1] = { 0.1, 0.2, 0.3 }
    end
    return { vectors = vectors, usage = { input_tokens = #request.input } }
  end,
`)
}

const videoHandlers = `
    poll = function(ctx, request)
      return { id = request.job_id, status = "completed", generation_id = request.job_id,
        urls = { "http://example.com/mockplugin.mp4" } }
    end,
    content = function(ctx, request)
      local function be32(n)
        return string.char(
          math.floor(n / 16777216) % 256,
          math.floor(n / 65536) % 256,
          math.floor(n / 256) % 256,
          n % 256)
      end
      local mp4 = be32(24) .. "ftyp" .. "isom" .. be32(0) .. "isom" .. "iso2"
        .. be32(16) .. "mdat" .. "MOCKPLUGINMP4"
      return { data = mp4, content_type = "video/mp4" }
    end,
`

// Video serves one video model completing the job at submit time.
func Video() Fixture {
	return assemble("MockPlugin Video", "mockplugin-video",
		[]string{"video"}, []string{"chat", "videos"},
		`{ name = "video", display_name = "MockPlugin Video", serves = { "videos" } }`,
		chatHandler+`
  videos = {
    create = function(ctx, request)
      local id = "up-mockplugin-completed"
      return { id = id, status = "completed", generation_id = id,
        urls = { "http://example.com/mockplugin.mp4" } }
    end,
`+videoHandlers+`  },
`)
}

// VideoPending serves one video model pending at submit, completed on poll.
func VideoPending() Fixture {
	return assemble("MockPlugin Video Pending", "mockplugin-video-pending",
		[]string{"video"}, []string{"chat", "videos"},
		`{ name = "video", display_name = "MockPlugin Video Pending", serves = { "videos" } }`,
		chatHandler+`
  videos = {
    create = function(ctx, request)
      local id = "up-mockplugin-pending"
      return { id = id, status = "pending", generation_id = id }
    end,
`+videoHandlers+`  },
`)
}

// ChatOnly serves one chat-only model with no other handlers.
func ChatOnly() Fixture {
	return assemble("MockPlugin Chat Only", "mockplugin-chat-only",
		[]string{"chat"}, []string{"chat"},
		`{ name = "chat", display_name = "MockPlugin Chat Only" }`,
		chatHandler)
}

// All returns every builder for install coverage.
func All() []Fixture {
	return []Fixture{
		Chat(), Tools(), Limited(), Denied(), Stream(),
		Transcribe(), Speech(), Image(), Embeddings(),
		Video(), VideoPending(), ChatOnly(),
	}
}
