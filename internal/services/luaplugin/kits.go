package luaplugin

import (
	_ "embed"

	lua "github.com/TheSlopMachine/gopher-lua"
)

// Embedded Lua modules. They run in the plugin's state like a locked
// library, so they keep the plugin's hosts, memory limit and services.
var (
	//go:embed lua/oauth.lua
	oauthSource []byte
	//go:embed lua/openai.lua
	openaiSource []byte
	//go:embed lua/anthropic.lua
	anthropicSource []byte
	//go:embed lua/gemini.lua
	geminiSource []byte
)

var kitSources = map[string][]byte{
	"openai":    openaiSource,
	"anthropic": anthropicSource,
	"gemini":    geminiSource,
}

// openOAuth builds require("oauth").
func (sb *sandbox) openOAuth() lua.LValue {
	return sb.runEmbedded("oauth", oauthSource)
}

// openKit builds one protocol kit.
func (sb *sandbox) openKit(name string) lua.LValue {
	return sb.runEmbedded(name, kitSources[name])
}
