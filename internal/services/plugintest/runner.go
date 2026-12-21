// Package plugintest runs the .test.lua file of a plugin offline: the
// plugin runs in the real runtime over a fresh database per case, HTTP goes
// to mocks and time is frozen. See "Testing plugins" in docs/PLUGIN-API.md.
package plugintest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/stdlib"
)

// testStateMemory bounds the state of the test file.
const testStateMemory = 256 << 20

// Options is one test run.
type Options struct {
	// Source is the plugin file, Tests its .test.lua file.
	Source []byte
	Tests  []byte
	// TestName names the test file in messages.
	TestName string
	// Libraries are the library files the plugin may lock.
	Libraries []luaplugin.Library
	// Filter runs only the cases whose name contains it.
	Filter string
}

// CaseResult is the outcome of one case.
type CaseResult struct {
	Name     string
	Failure  string
	Duration time.Duration
}

// Report lists the cases of a run in file order.
type Report struct {
	Cases []CaseResult
}

// Failed counts the failed cases.
func (report Report) Failed() int {
	count := 0
	for _, result := range report.Cases {
		if result.Failure != "" {
			count++
		}
	}
	return count
}

// ErrNoCases means the test file declares no case, or none matches the
// filter.
var ErrNoCases = errors.New("no test case to run")

type testCase struct {
	name string
	body *lua.LFunction
}

// Run runs every case of the test file.
func Run(ctx context.Context, options Options) (Report, error) {
	key := make([]byte, credentialcipher.KeySize)
	if _, err := rand.Read(key); err != nil {
		return Report{}, err
	}
	if err := credentialcipher.Install(key); err != nil {
		return Report{}, err
	}
	directory, err := os.MkdirTemp("", "llm-router-plugin-test-*")
	if err != nil {
		return Report{}, err
	}
	defer os.RemoveAll(directory)
	template, err := newDatabaseTemplate(ctx, filepath.Join(directory, "template"))
	if err != nil {
		return Report{}, err
	}
	clocks := &clockSwitch{}
	var cases []testCase
	L, err := newTestState(clocks, &cases)
	if err != nil {
		return Report{}, err
	}
	defer L.Close()
	name := options.TestName
	if name == "" {
		name = "plugin.test.lua"
	}
	chunk, err := L.Load(strings.NewReader(string(options.Tests)), "@"+name)
	if err != nil {
		return Report{}, err
	}
	L.Push(chunk)
	if err := L.PCall(0, 0, nil); err != nil {
		return Report{}, fmt.Errorf("%s: %s", name, failureText(err))
	}
	report := Report{}
	for index, item := range cases {
		if options.Filter != "" && !strings.Contains(item.name, options.Filter) {
			continue
		}
		started := time.Now()
		failure := runCase(ctx, L, item, filepath.Join(directory, "case-"+strconv.Itoa(index)), template, options, clocks)
		report.Cases = append(report.Cases, CaseResult{Name: item.name, Failure: failure, Duration: time.Since(started)})
	}
	if len(report.Cases) == 0 {
		return report, ErrNoCases
	}
	return report, nil
}

// runCase runs one case and returns its failure, or "".
func runCase(ctx context.Context, L *lua.LState, item testCase, directory string, template *databaseTemplate, options Options, clocks *clockSwitch) string {
	clock := newFrozenClock()
	clocks.set(clock)
	env, err := newEnvironment(ctx, directory, template, options, clock)
	if err != nil {
		return err.Error()
	}
	defer os.RemoveAll(directory)
	object := newCaseObject(L, env)
	L.Push(item.body)
	L.Push(object)
	callError := L.PCall(1, 0, nil)
	env.close()
	if unexpected := env.http.unexpectedCalls(); len(unexpected) > 0 {
		return "requests without a mock: " + strings.Join(unexpected, ", ")
	}
	if callError != nil {
		return failureText(callError)
	}
	return ""
}

// failureText renders a failed call of the test state.
func failureText(err error) string {
	var apiError *lua.ApiError
	if errors.As(err, &apiError) {
		if typed, ok := luaerror.From(apiError.Object); ok {
			return "uncaught error " + typed.Error()
		}
		return lua.LVAsString(apiError.Object)
	}
	return err.Error()
}

func openLibrary(L *lua.LState, name string, function lua.LGFunction) {
	L.Push(L.NewFunction(function))
	L.Push(lua.LString(name))
	L.Call(1, 0)
}

// newTestState builds the state of the test file: the safe base library,
// the router's standard modules, errors, and the test module.
func newTestState(clock stdlib.Clock, cases *[]testCase) (*lua.LState, error) {
	L := lua.NewState(lualib.StateOptions(testStateMemory))
	openLibrary(L, lua.BaseLibName, lua.OpenBase)
	openLibrary(L, lua.TabLibName, lua.OpenTable)
	openLibrary(L, lua.StringLibName, lua.OpenString)
	openLibrary(L, lua.MathLibName, lua.OpenMath)
	openLibrary(L, lua.CoroutineLibName, lua.OpenCoroutine)
	globals := L.G.Global
	for _, name := range []string{"dofile", "loadfile", "load", "loadstring", "module", "require", "io", "os", "debug", "package", "channel"} {
		globals.RawSetString(name, lua.LNil)
	}
	runtime := lualib.Install(L)
	runtime.Cancelled = func(L *lua.LState) { luaerror.Raise(L, luaerror.Cancelled()) }
	modules := stdlib.Modules(stdlib.Environment{Clock: clock, SleepAllowed: func(*lua.LState) bool { return true }})
	loaded := map[string]lua.LValue{}
	globals.RawSetString("require", L.NewFunction(func(L *lua.LState) int {
		name := L.CheckString(1)
		if value, ok := loaded[name]; ok {
			L.Push(value)
			return 1
		}
		var value lua.LValue
		switch name {
		case "test":
			value = testModule(L, cases)
		case "errors":
			value = luaerror.Open(L, clock.Now)
		default:
			opener, ok := modules[name]
			if !ok {
				L.RaiseError("module %q is not available in tests", name)
			}
			value = opener(L)
		}
		loaded[name] = value
		L.Push(value)
		return 1
	}))
	return L, nil
}

func testModule(L *lua.LState, cases *[]testCase) *lua.LTable {
	module := L.NewTable()
	module.RawSetString("case", L.NewFunction(func(L *lua.LState) int {
		name := L.CheckString(1)
		body := L.CheckFunction(2)
		for _, existing := range *cases {
			if existing.name == name {
				L.RaiseError("test.case %q is declared twice", name)
			}
		}
		*cases = append(*cases, testCase{name: name, body: body})
		return 0
	}))
	return module
}
