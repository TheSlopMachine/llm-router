package luaplugin

import (
	_ "embed"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

//go:embed lua/ui.lua
var uiPrelude []byte

// Widget kinds of the catalog.
var (
	containerWidgets = spec.WidgetNames(spec.ContainerWidget)
	leafWidgets      = spec.WidgetNames(spec.LeafWidget)
	inputWidgets     = spec.WidgetNames(spec.InputWidget)
)

// message is the value of ui.t: a key translated at render.
type message struct {
	key       string
	variables lua.LValue
}

// viewReference is the value ui.view returns.
type viewReference struct {
	id string
}

// viewDefinition is one ui.view declaration in one state.
type viewDefinition struct {
	id             string
	init           *lua.LFunction
	render         *lua.LFunction
	actions        map[string]*lua.LFunction
	actionTimeouts map[string]time.Duration
	data           map[string]*lua.LFunction
	close          *lua.LFunction
	// secrets lists bound secret paths known from the declaration.
	secrets []string
}

const (
	messageMetatableKey = "luaplugin.message"
	viewMetatableKey    = "luaplugin.view"
)

func (sb *sandbox) messageValue(L *lua.LState, key string, variables lua.LValue) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = &message{key: key, variables: variables}
	metatable, ok := L.G.Registry.RawGetString(messageMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		metatable.RawSetString("__tostring", L.NewFunction(func(L *lua.LState) int {
			value := L.CheckUserData(1).Value.(*message)
			L.Push(lua.LString(sb.translate(value.key, value.variables, sb.locale())))
			return 1
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(messageMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func messageFrom(value lua.LValue) (*message, bool) {
	userdata, ok := value.(*lua.LUserData)
	if !ok {
		return nil, false
	}
	typed, ok := userdata.Value.(*message)
	return typed, ok
}

// readText reads a declaration string or message.
func (sb *sandbox) readText(L *lua.LState, value lua.LValue, label string, required bool) Text {
	switch typed := value.(type) {
	case *lua.LNilType:
		if required {
			L.RaiseError("%s is required", label)
		}
		return Text{}
	case lua.LString:
		if required && typed == "" {
			L.RaiseError("%s must not be empty", label)
		}
		return Text{Plain: string(typed)}
	}
	if typed, ok := messageFrom(value); ok {
		text := Text{Key: typed.key}
		if typed.variables != lua.LNil {
			variables, err := luavalue.ToMap(typed.variables)
			if err != nil {
				L.RaiseError("%s: variables: %s", label, err.Error())
			}
			text.Variables = variables
		}
		return text
	}
	L.RaiseError("%s must be a string or a ui.t message, got a %s", label, value.Type().String())
	return Text{}
}

// viewReference reads a view handle from ui.view.
func (sb *sandbox) viewReference(L *lua.LState, value lua.LValue, label string) string {
	userdata, ok := value.(*lua.LUserData)
	if ok {
		if reference, ok := userdata.Value.(*viewReference); ok {
			return reference.id
		}
	}
	L.RaiseError("%s must be a view from ui.view, got a %s", label, value.Type().String())
	return ""
}

// viewTarget reads a view handle or a declared view id.
func (sb *sandbox) viewTarget(L *lua.LState, value lua.LValue, label string) string {
	if text, ok := value.(lua.LString); ok {
		id := string(text)
		if id == "" || sb.declared.views[id] == nil {
			L.RaiseError("%s: no view %s", label, id)
		}
		return id
	}
	return sb.viewReference(L, value, label)
}

func (sb *sandbox) viewValue(L *lua.LState, id string) lua.LValue {
	userdata := L.NewUserData()
	userdata.Value = &viewReference{id: id}
	metatable, ok := L.G.Registry.RawGetString(viewMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
			reference := L.CheckUserData(1).Value.(*viewReference)
			if L.CheckString(2) == "id" {
				L.Push(lua.LString(reference.id))
				return 1
			}
			L.Push(lua.LNil)
			return 1
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(viewMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

// buildNode copies the builder argument into a node of kind.
func buildNode(L *lua.LState, kind string, argument lua.LValue, container, input bool) *lua.LTable {
	node := L.NewTable()
	node.RawSetString("type", lua.LString(kind))
	textProp := "text"
	if input {
		textProp = "label"
	}
	switch typed := argument.(type) {
	case *lua.LNilType:
		return node
	case lua.LString:
		node.RawSetString(textProp, typed)
		return node
	case *lua.LUserData:
		if _, ok := typed.Value.(*message); ok {
			node.RawSetString(textProp, typed)
			return node
		}
		L.RaiseError("ui.%s: expected a table, a string or a message", kind)
	case *lua.LTable:
		typed.ForEach(func(key, value lua.LValue) {
			if name, ok := key.(lua.LString); ok {
				if name == "type" || name == "children" {
					L.RaiseError("ui.%s: %q is not a prop", kind, string(name))
				}
				node.RawSetString(string(name), value)
			}
		})
		count := typed.Len()
		if container || kind == "menu" {
			children := L.NewTable()
			for i := 1; i <= count; i++ {
				appendChildren(L, children, typed.RawGetInt(i), kind == "menu", 0)
			}
			node.RawSetString("children", children)
			return node
		}
		if count >= 1 {
			node.RawSetString(textProp, typed.RawGetInt(1))
		}
		if count > 1 {
			L.RaiseError("ui.%s takes no children", kind)
		}
		return node
	default:
		L.RaiseError("ui.%s: expected a table, a string or a message", kind)
	}
	return node
}

// appendChildren flattens nested arrays, skips false and turns strings into
// text nodes.
func appendChildren(L *lua.LState, children *lua.LTable, value lua.LValue, menu bool, depth int) {
	if depth > 16 {
		L.RaiseError("ui: children nest too deep")
	}
	switch typed := value.(type) {
	case *lua.LNilType:
	case lua.LBool:
		if typed {
			L.RaiseError("ui: true is not a node")
		}
	case lua.LString:
		text := L.NewTable()
		text.RawSetString("type", lua.LString("text"))
		text.RawSetString("text", typed)
		children.Append(text)
	case *lua.LUserData:
		if _, ok := typed.Value.(*message); ok {
			text := L.NewTable()
			text.RawSetString("type", lua.LString("text"))
			text.RawSetString("text", typed)
			children.Append(text)
			return
		}
		L.RaiseError("ui: a userdata is not a node")
	case *lua.LTable:
		if typed.RawGetString("type") != lua.LNil || menu {
			children.Append(typed)
			return
		}
		for i := 1; i <= typed.Len(); i++ {
			appendChildren(L, children, typed.RawGetInt(i), menu, depth+1)
		}
	default:
		L.RaiseError("ui: a %s is not a node", value.Type().String())
	}
}

func (sb *sandbox) openUI() lua.LValue {
	L := sb.L
	module := L.NewTable()
	builder := func(kind string, container, input bool) {
		module.RawSetString(kind, L.NewFunction(func(L *lua.LState) int {
			L.Push(buildNode(L, kind, L.Get(1), container, input))
			return 1
		}))
	}
	for _, kind := range containerWidgets {
		builder(kind, true, false)
	}
	for _, kind := range leafWidgets {
		builder(kind, false, false)
	}
	for _, kind := range inputWidgets {
		builder(kind, false, true)
	}
	module.RawSetString("t", L.NewFunction(func(L *lua.LState) int {
		key := L.CheckString(1)
		if len(key) == 0 || len(key) > localeKeyMaximum {
			L.ArgError(1, "key must be 1 to 128 bytes")
		}
		if sb.call == nil {
			sb.declared.usedKeys[key] = true
		}
		L.Push(sb.messageValue(L, key, L.Get(2)))
		return 1
	}))
	module.RawSetString("when", L.NewFunction(func(L *lua.LState) int {
		if lua.LVAsBool(L.Get(1)) {
			L.Push(L.Get(2))
		} else {
			L.Push(lua.LFalse)
		}
		return 1
	}))
	module.RawSetString("each", L.NewFunction(func(L *lua.LState) int {
		list := L.CheckTable(1)
		mapper := L.CheckFunction(2)
		result := L.NewTable()
		for i := 1; i <= list.Len(); i++ {
			L.Push(mapper)
			L.Push(list.RawGetInt(i))
			L.Push(lua.LNumber(i))
			sb.runtime.RouterCall(L, 2, 1)
			value := L.Get(-1)
			L.Pop(1)
			if value == lua.LNil {
				value = lua.LFalse
			}
			result.RawSetInt(i, value)
		}
		L.Push(result)
		return 1
	}))
	module.RawSetString("view", L.NewFunction(func(L *lua.LState) int {
		id := L.CheckString(1)
		if !viewIDPattern.MatchString(id) {
			L.ArgError(1, "view id must match "+viewIDPattern.String())
		}
		if _, exists := sb.declared.views[id]; exists {
			L.RaiseError("ui.view: view %q is declared twice", id)
		}
		options := luavalue.CheckOptions(L, L.Get(2), "ui.view("+id+")", spec.View.Names()...)
		definition := &viewDefinition{
			id:             id,
			init:           options.Function("init"),
			render:         options.Function("render"),
			close:          options.Function("close"),
			actions:        map[string]*lua.LFunction{},
			actionTimeouts: map[string]time.Duration{},
			data:           map[string]*lua.LFunction{},
			secrets:        options.StringList("secrets"),
		}
		if definition.render == nil {
			options.Fail("render", "is required")
		}
		for _, field := range []string{"actions", "data"} {
			table := options.TableField(field)
			if table == nil {
				continue
			}
			target := definition.actions
			if field == "data" {
				target = definition.data
			}
			table.ForEach(func(key, value lua.LValue) {
				name, ok := key.(lua.LString)
				if !ok {
					options.Fail(field, "maps names to functions")
				}
				if function, isFunction := value.(*lua.LFunction); isFunction {
					target[string(name)] = function
					return
				}
				if field != "actions" {
					options.Fail(field, "maps names to functions")
				}
				actionTable, isTable := value.(*lua.LTable)
				if !isTable {
					options.Fail(field, "maps names to functions or { timeout, run } tables")
				}
				actionOptions := luavalue.CheckOptions(L, actionTable, "ui.view("+id+").actions."+string(name), "run", "timeout")
				function := actionOptions.Function("run")
				if function == nil {
					actionOptions.Fail("run", "is required")
				}
				target[string(name)] = function
				definition.actionTimeouts[string(name)] = actionOptions.Duration("timeout", viewTimeout, spec.ViewActionTimeoutMinimum, spec.ViewActionTimeoutMaximum)
			})
		}
		sb.declared.views[id] = definition
		sb.declared.viewOrder = append(sb.declared.viewOrder, id)
		L.Push(sb.viewValue(L, id))
		return 1
	}))
	prelude := sb.runEmbedded("ui", uiPrelude)
	function, ok := prelude.(*lua.LFunction)
	if !ok {
		L.RaiseError("embedded ui prelude must return a function")
	}
	L.Push(function)
	L.Push(module)
	L.Call(1, 0)
	return module
}

// translate renders a message key in locale, falling back to en and then
// to the key itself.
func (sb *sandbox) translate(key string, variables lua.LValue, locale string) string {
	text := sb.service.translateKey(sb.program, key, locale)
	if variables == nil || variables == lua.LNil {
		return text
	}
	table, ok := variables.(*lua.LTable)
	if !ok {
		return text
	}
	return fillVariables(text, func(name string) (string, bool) {
		value := table.RawGetString(name)
		if value == lua.LNil {
			return "", false
		}
		if typed, ok := messageFrom(value); ok {
			return sb.translate(typed.key, typed.variables, locale), true
		}
		return lua.LVAsString(value), true
	})
}

// fillVariables replaces {name} placeholders.
func fillVariables(text string, lookup func(name string) (string, bool)) string {
	output := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			output = append(output, text[i])
			continue
		}
		end := -1
		for j := i + 1; j < len(text); j++ {
			if text[j] == '}' {
				end = j
				break
			}
		}
		if end < 0 {
			output = append(output, text[i:]...)
			break
		}
		if value, ok := lookup(text[i+1 : end]); ok {
			output = append(output, value...)
		} else {
			output = append(output, text[i:end+1]...)
		}
		i = end
	}
	return string(output)
}

func (sb *sandbox) locale() string {
	if sb.call != nil && sb.call.locale != "" {
		return sb.call.locale
	}
	return "en"
}
