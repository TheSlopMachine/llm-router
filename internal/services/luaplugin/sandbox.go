package luaplugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/gopher-lua/parse"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/stdlib"
)

// topLevelTimeout bounds the top-level run of a new state and a dry-run.
const topLevelTimeout = pluginspec.TopLevelTimeout

// loadMode says why a state runs the top level.
type loadMode int

const (
	// loadPooled builds a state for calls.
	loadPooled loadMode = iota
	// loadDryRun checks every declaration and never joins a pool.
	loadDryRun
	// loadManifest stops right after plugin.manifest.
	loadManifest
)

// errManifestRead stops a manifest-only run once the manifest is known.
var errManifestRead = errors.New("manifest read")

// Library is one library file of a bundle.
type Library struct {
	ID      string
	Version string
	Source  []byte
	// Origin names where the file came from, for the approval screen.
	Origin string
}

// compiledChunk is one compiled Lua file.
type compiledChunk struct {
	name  string
	key   string
	proto *lua.FunctionProto
}

var compileCache sync.Map

// SourceDigest identifies a plugin or library source. Installers compare it
// to tell a changed file from an installed one with the same version.
func SourceDigest(source []byte) string {
	sum := sha256.Sum256(source)
	return hex.EncodeToString(sum[:])
}

func compileCacheKey(name string, source []byte) string {
	return name + "\x00" + SourceDigest(source)
}

// compileSource parses and compiles a file once per content. The cache
// keeps a chunk only while a live program or an embedded @router script
// still names it.
func compileSource(name string, source []byte) (*compiledChunk, error) {
	return compileChunk(name, source, true)
}

// compileOnce compiles a file without leaving a cache entry. Manifest
// reads use it so a preview of unique source cannot pin the proto.
func compileOnce(name string, source []byte) (*compiledChunk, error) {
	return compileChunk(name, source, false)
}

func compileChunk(name string, source []byte, store bool) (*compiledChunk, error) {
	key := compileCacheKey(name, source)
	if cached, ok := compileCache.Load(key); ok {
		return cached.(*compiledChunk), nil
	}
	chunk, err := parse.Parse(strings.NewReader(string(source)), name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	proto, err := lua.Compile(chunk, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	compiled := &compiledChunk{name: name, key: key, proto: proto}
	if store {
		compileCache.Store(key, compiled)
	}
	return compiled, nil
}

// pruneCompileCache drops cached chunks that no live program holds.
// Embedded @router scripts stay: every state loads the same files.
func pruneCompileCache(programs map[string]*program) {
	keep := map[string]struct{}{}
	for _, compiled := range programs {
		if compiled == nil {
			continue
		}
		if compiled.chunk != nil && compiled.chunk.key != "" {
			keep[compiled.chunk.key] = struct{}{}
		}
		for _, library := range compiled.libraries {
			if library != nil && library.key != "" {
				keep[library.key] = struct{}{}
			}
		}
	}
	compileCache.Range(func(key, _ any) bool {
		text, _ := key.(string)
		if strings.HasPrefix(text, "@router/") {
			return true
		}
		if _, held := keep[text]; !held {
			compileCache.Delete(key)
		}
		return true
	})
}

func compileCacheLen() int {
	count := 0
	compileCache.Range(func(_, _ any) bool {
		count++
		return true
	})
	return count
}

// pruneCompileCache drops chunks no remaining program of this service holds.
func (s *Service) pruneCompileCache() {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pruneCompileCache(s.programs)
}

// program is one plugin version with its locked libraries, compiled.
type program struct {
	pluginID   string
	chunk      *compiledChunk
	libraries  map[string]*compiledChunk
	descriptor *Descriptor
}

func newProgram(pluginID string, source []byte, libraries []Library) (*program, error) {
	chunk, err := compileSource(pluginID+".lua", source)
	if err != nil {
		return nil, err
	}
	compiledLibraries := map[string]*compiledChunk{}
	for _, library := range libraries {
		compiled, err := compileSource(library.ID+"@"+library.Version+".lua", library.Source)
		if err != nil {
			return nil, err
		}
		compiledLibraries[library.ID] = compiled
	}
	return &program{pluginID: pluginID, chunk: chunk, libraries: compiledLibraries}, nil
}

// sandbox is one Lua state of a plugin with its loaded declarations.
type sandbox struct {
	L        *lua.LState
	runtime  *lualib.Runtime
	program  *program
	service  *Service
	mode     loadMode
	env      *lua.LTable
	modules  map[string]lua.LValue
	loading  map[string]bool
	declared *declarations
	// call is the invocation running on this state, nil when idle. Only
	// the goroutine that owns the state reads or writes it.
	call *invocation
	// clock is the time source of the stdlib modules.
	clock stdlib.Clock
	// createdAt and lastUsed drive the idle rules of the pool.
	createdAt time.Time
}

// builtinModules are the router modules require serves.
var builtinModules = []string{
	"plugin", "library", "ui", "errors", "attempt", "http", "oauth",
	"json", "text", "bit", "regex", "time", "encoding", "crypto", "jwt", "aws",
	"openai", "anthropic", "gemini",
}

func openStandardLibrary(L *lua.LState, name string, function lua.LGFunction) {
	L.Push(L.NewFunction(function))
	L.Push(lua.LString(name))
	L.Call(1, 0)
}

// newSandbox builds a state and runs the plugin top level in it.
func (s *Service) newSandbox(program *program, mode loadMode) (*sandbox, error) {
	L := lua.NewState(lualib.StateOptions(s.limits().StateMemory))
	sb := &sandbox{
		L:         L,
		program:   program,
		service:   s,
		mode:      mode,
		modules:   map[string]lua.LValue{},
		loading:   map[string]bool{},
		declared:  newDeclarations(),
		clock:     s.clock(),
		createdAt: time.Now(),
	}
	if err := sb.prepare(); err != nil {
		L.Close()
		return nil, err
	}
	if err := sb.runTopLevel(); err != nil {
		L.Close()
		return nil, err
	}
	return sb, nil
}

func (sb *sandbox) prepare() (err error) {
	L := sb.L
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("prepare state: %v", recovered)
		}
	}()
	openStandardLibrary(L, lua.BaseLibName, lua.OpenBase)
	openStandardLibrary(L, lua.TabLibName, lua.OpenTable)
	openStandardLibrary(L, lua.StringLibName, lua.OpenString)
	openStandardLibrary(L, lua.MathLibName, lua.OpenMath)
	openStandardLibrary(L, lua.CoroutineLibName, lua.OpenCoroutine)
	globals := L.G.Global
	for _, name := range []string{
		"dofile", "loadfile", "load", "loadstring", "collectgarbage", "getfenv", "setfenv",
		"newproxy", "rawlen", "module", "require", "print", "gcinfo",
	} {
		globals.RawSetString(name, lua.LNil)
	}
	for _, name := range []string{"io", "os", "debug", "package", "channel"} {
		globals.RawSetString(name, lua.LNil)
	}
	sb.runtime = lualib.Install(L)
	sb.runtime.Cancelled = func(L *lua.LState) { luaerror.Raise(L, luaerror.Cancelled()) }
	luavalue.InstallFrozenIteration(L)
	globals.RawSetString("require", L.NewFunction(sb.require))
	globals.RawSetString("print", L.NewFunction(sb.print))
	for _, name := range []string{"string", "table", "math", "coroutine"} {
		if table, ok := globals.RawGetString(name).(*lua.LTable); ok {
			globals.RawSetString(name, luavalue.Freeze(L, table, name))
		}
	}
	if metatable, ok := L.GetMetatable(lua.LString("")).(*lua.LTable); ok {
		metatable.RawSetString("__metatable", lua.LFalse)
	}
	sb.env = luavalue.Freeze(L, globals, "the global table")
	globals.RawSetString("_G", sb.env)
	return nil
}

// runTopLevel runs the compiled plugin file once.
func (sb *sandbox) runTopLevel() error {
	ctx, cancel := context.WithTimeout(context.Background(), topLevelTimeout)
	defer cancel()
	sb.L.SetContext(ctx)
	defer sb.L.RemoveContext()
	function := sb.L.NewFunctionFromProto(sb.program.chunk.proto)
	function.Env = sb.env
	sb.L.Push(function)
	err := sb.L.PCall(0, 0, nil)
	sb.L.SetTop(0)
	if err != nil {
		if sb.mode == loadManifest && errors.Is(err, errManifestRead) {
			return nil
		}
		return describeLoadError(err)
	}
	if !sb.declared.manifestSeen {
		return errors.New("the plugin never calls plugin.manifest")
	}
	if len(sb.declared.providerOrder) == 0 && len(sb.declared.proxySourceOrder) == 0 {
		return errors.New("the plugin declares no provider and no proxy source")
	}
	return sb.declared.finish(sb)
}

// describeLoadError turns a load failure into a readable error.
func describeLoadError(err error) error {
	var apiError *lua.ApiError
	if errors.As(err, &apiError) {
		if typed, ok := luaerror.From(apiError.Object); ok {
			return errors.New(typed.Message)
		}
		if lua.IsMemoryLimitError(err) {
			return fmt.Errorf("memory_limit: %w", err)
		}
		if errors.Is(apiError.Cause, errManifestRead) {
			return errManifestRead
		}
		return errors.New(lua.LVAsString(apiError.Object))
	}
	return err
}

func (sb *sandbox) print(L *lua.LState) int {
	parts := make([]string, 0, L.GetTop())
	for i := 1; i <= L.GetTop(); i++ {
		parts = append(parts, lualib.ToString(L, L.Get(i)))
	}
	sb.log(L, "debug", strings.Join(parts, "\t"), nil)
	return 0
}

// require resolves router modules and locked libraries.
func (sb *sandbox) require(L *lua.LState) int {
	name := L.CheckString(1)
	if value, ok := sb.modules[name]; ok {
		L.Push(value)
		return 1
	}
	if opener := sb.opener(name); opener != nil {
		value := opener()
		if table, ok := value.(*lua.LTable); ok && !luavalue.IsFrozen(L, table) {
			value = luavalue.Freeze(L, table, "module "+name)
		}
		sb.modules[name] = value
		L.Push(value)
		return 1
	}
	if ValidID(name) {
		L.Push(sb.requireLibrary(L, name))
		return 1
	}
	L.RaiseError("require: unknown module %q", name)
	return 0
}

func (sb *sandbox) requireLibrary(L *lua.LState, id string) lua.LValue {
	chunk, ok := sb.program.libraries[id]
	if !ok {
		if sb.mode == loadManifest {
			return sb.inertLibrary(L, id)
		}
		L.RaiseError("require: library %q is not declared in the manifest libraries", id)
	}
	if sb.loading[id] {
		L.RaiseError("require: library %q requires itself", id)
	}
	sb.loading[id] = true
	defer delete(sb.loading, id)
	previous := sb.declared.currentLibrary
	sb.declared.currentLibrary = &libraryDeclaration{id: id}
	defer func() { sb.declared.currentLibrary = previous }()
	function := L.NewFunctionFromProto(chunk.proto)
	function.Env = sb.env
	L.Push(function)
	L.Call(0, 1)
	value := L.Get(-1)
	L.Pop(1)
	if sb.mode == loadDryRun && !sb.declared.currentLibrary.manifestSeen {
		L.RaiseError("library %q never calls library.manifest", id)
	}
	if table, ok := value.(*lua.LTable); ok {
		value = luavalue.Freeze(L, table, "library "+id)
	}
	sb.modules[id] = value
	return value
}

// inertLibrary stands in for a library during a manifest-only run.
func (sb *sandbox) inertLibrary(L *lua.LState, id string) lua.LValue {
	table := L.NewTable()
	metatable := L.NewTable()
	metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
		L.RaiseError("library %q is not loaded while reading the manifest", id)
		return 0
	}))
	table.Metatable = metatable
	return table
}

// opener returns the builder of a router module, or nil.
func (sb *sandbox) opener(name string) func() lua.LValue {
	L := sb.L
	switch name {
	case "plugin":
		return func() lua.LValue { return sb.openPlugin() }
	case "library":
		return func() lua.LValue { return sb.openLibraryModule() }
	case "ui":
		return func() lua.LValue { return sb.openUI() }
	case "errors":
		return func() lua.LValue { return luaerror.Open(L, sb.clock.Now) }
	case "attempt":
		return func() lua.LValue { return sb.openAttempt() }
	case "http":
		return func() lua.LValue { return sb.openHTTPModule() }
	case "oauth":
		return func() lua.LValue { return sb.openOAuth() }
	case "openai", "anthropic", "gemini":
		return func() lua.LValue { return sb.openKit(name) }
	}
	modules := stdlib.Modules(stdlib.Environment{
		Clock: sb.clock,
		SleepAllowed: func(L *lua.LState) bool {
			return sb.call == nil || sb.call.kind != kindView
		},
	})
	if opener, ok := modules[name]; ok {
		return func() lua.LValue { return opener(L) }
	}
	return nil
}

// runEmbedded runs an embedded Lua module file and returns its value.
func (sb *sandbox) runEmbedded(name string, source []byte) lua.LValue {
	chunk, err := compileSource("@router/"+name+".lua", source)
	if err != nil {
		sb.L.RaiseError("embedded module %s: %s", name, err.Error())
	}
	function := sb.L.NewFunctionFromProto(chunk.proto)
	function.Env = sb.env
	sb.L.Push(function)
	sb.L.Call(0, 1)
	value := sb.L.Get(-1)
	sb.L.Pop(1)
	return value
}
