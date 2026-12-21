package plugintest

import (
	"fmt"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// viewLogin is the dashboard login of every view a test opens.
const viewLogin = "test"

// viewTimer is an interval or timeout of the current render.
type viewTimer struct {
	handle string
	due    time.Time
}

// viewDriver plays the dashboard for one view session: it keeps the
// bound values, sends clicks and timer fires, and collects effects.
type viewDriver struct {
	object     *caseObject
	session    string
	revision   int
	providerID string
	tree       []any
	values     map[string]any
	toasts     []string
	effects    []luaplugin.ViewEffect
	failure    string
	saved      map[string]any
	known      map[string]bool
	timers     []viewTimer
	closed     bool
}

// openViewDriver opens a view of a provider. The slot follows from where
// the provider declares the view: a credential method, the settings, the
// proxy section, a page, or a plugin page. props.credential opens a
// reauth method for that credential; props.locale sets the locale.
func openViewDriver(object *caseObject, key, viewID string, props *lua.LTable) (*viewDriver, error) {
	env := object.env
	instance, err := env.fresh(key)
	if err != nil {
		return nil, err
	}
	options := luavalue.CheckOptions(object.L, props, "t:open_view", "credential", "locale")
	open := luaplugin.ViewOpen{Login: viewLogin, ProviderID: instance.ID, PluginID: env.plugin.ID, View: viewID, Locale: options.String("locale", "en")}
	if credential := options.String("credential", ""); credential != "" {
		open.CredentialID, err = env.credentialID(credential)
		if err != nil {
			return nil, err
		}
	}
	_, descriptor, err := env.runtime.ProviderDescriptor(instance.TypeKey)
	if err != nil {
		return nil, err
	}
	switch {
	case descriptor.Credentials != nil && hasMethodView(descriptor.Credentials.Methods, viewID):
		open.Slot = luaplugin.SlotCredential
	case descriptor.Settings != nil && descriptor.Settings.View == viewID:
		open.Slot = luaplugin.SlotSettings
	case descriptor.Proxy != nil && descriptor.Proxy.View == viewID:
		open.Slot = luaplugin.SlotProxy
	default:
		if page, ok := pageOf(descriptor.Pages, viewID); ok {
			open.Slot, open.Page = luaplugin.SlotPage, page
		} else if page, ok := pageOf(env.plugin.Descriptor.Pages, viewID); ok {
			open.Slot, open.Page, open.ProviderID = luaplugin.SlotPluginPage, page, ""
		} else {
			return nil, fmt.Errorf("provider %s shows no view %q", instance.TypeKey, viewID)
		}
	}
	driver := &viewDriver{object: object, providerID: instance.ID, values: map[string]any{}, known: map[string]bool{}}
	if err := driver.noteCredentials(false); err != nil {
		return nil, err
	}
	render, err := env.runtime.OpenView(env.ctx, open)
	if err != nil {
		return nil, err
	}
	return driver, driver.apply(render)
}

func hasMethodView(methods []luaplugin.CredentialMethod, viewID string) bool {
	for _, method := range methods {
		if method.View == viewID {
			return true
		}
	}
	return false
}

func pageOf(pages []luaplugin.PageDescriptor, viewID string) (string, bool) {
	for _, page := range pages {
		if page.View == viewID {
			return page.ID, true
		}
	}
	return "", false
}

// noteCredentials records the credentials of the provider. With report,
// a credential that was not there before becomes saved_credential.
func (driver *viewDriver) noteCredentials(report bool) error {
	env := driver.object.env
	credentials, err := env.store.List(env.ctx, driver.providerID)
	if err != nil {
		return err
	}
	for _, credential := range credentials {
		if driver.known[credential.ID] {
			continue
		}
		driver.known[credential.ID] = true
		if report {
			driver.saved = credential.Data
		}
	}
	return nil
}

// apply takes a new render: tree, effects, default values and timers.
func (driver *viewDriver) apply(render *luaplugin.ViewRender) error {
	if render.Crashed {
		return fmt.Errorf("the view crashed: %s", render.Error)
	}
	driver.session = render.Session
	driver.revision = render.Revision
	driver.failure = render.Error
	if render.Tree != nil {
		driver.tree = render.Tree
	}
	for _, effect := range render.Effects {
		driver.effects = append(driver.effects, effect)
		if effect.Kind == "toast" {
			driver.toasts = append(driver.toasts, effect.Text)
		}
		if effect.Kind == "close" {
			driver.closed = true
		}
	}
	now := driver.object.env.clock.Now()
	driver.timers = nil
	// Like a form, the values cover the inputs of the current render: an
	// input keeps what was typed while it stays, a new one starts from its
	// value.
	previous := driver.values
	driver.values = map[string]any{}
	walkNodes(driver.tree, func(node map[string]any) bool {
		if bind, ok := node["bind"].(string); ok && bind != "" {
			if value, typed := previous[bind]; typed {
				driver.values[bind] = value
			} else if value, ok := node["value"]; ok {
				driver.values[bind] = value
			}
		}
		switch node["type"] {
		case "interval":
			if handle, ok := node["on_tick"].(string); ok {
				every, _ := node["every_ms"].(int64)
				driver.timers = append(driver.timers, viewTimer{handle: handle, due: now.Add(time.Duration(every) * time.Millisecond)})
			}
		case "timeout":
			if handle, ok := node["on_fire"].(string); ok {
				due := now
				if after, ok := node["after_ms"].(int64); ok {
					due = now.Add(time.Duration(after) * time.Millisecond)
				} else if at, ok := node["at"].(float64); ok {
					due = time.Unix(int64(at), 0)
				}
				driver.timers = append(driver.timers, viewTimer{handle: handle, due: due})
			}
		}
		return true
	})
	return driver.noteCredentials(true)
}

// walkNodes visits the nodes of a tree depth first until visit returns
// false.
func walkNodes(nodes []any, visit func(map[string]any) bool) bool {
	for _, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if !visit(node) {
			return false
		}
		if children, ok := node["children"].([]any); ok && !walkNodes(children, visit) {
			return false
		}
	}
	return true
}

func (driver *viewDriver) nextDue() (time.Time, bool) {
	if driver.closed || len(driver.timers) == 0 {
		return time.Time{}, false
	}
	first := driver.timers[0].due
	for _, timer := range driver.timers[1:] {
		if timer.due.Before(first) {
			first = timer.due
		}
	}
	return first, true
}

func (driver *viewDriver) fireTimer(L *lua.LState, due time.Time) {
	for _, timer := range driver.timers {
		if !timer.due.After(due) {
			driver.send(L, timer.handle, nil)
			return
		}
	}
}

// send runs the action of a handle with the bound values.
func (driver *viewDriver) send(L *lua.LState, handle string, event map[string]any) {
	env := driver.object.env
	if event == nil {
		event = map[string]any{}
	}
	render, err := env.runtime.ViewEvent(env.ctx, viewLogin, driver.session, driver.revision, handle, driver.values, event, "")
	if err != nil {
		raise(L, err)
	}
	if err := driver.apply(render); err != nil {
		raise(L, err)
	}
}

// nodeText is the visible text of a node.
func nodeText(node map[string]any) string {
	for _, name := range []string{"text", "label", "title"} {
		if text, ok := node[name].(string); ok && text != "" {
			return text
		}
	}
	return ""
}

// find returns the handle of the first node with an action prop whose
// text or action name is target.
func (driver *viewDriver) find(L *lua.LState, prop, target string) string {
	env := driver.object.env
	found := ""
	walkNodes(driver.tree, func(node map[string]any) bool {
		handle, ok := node[prop].(string)
		if !ok {
			return true
		}
		if nodeText(node) == target {
			found = handle
			return false
		}
		name, err := env.runtime.ViewActionName(viewLogin, driver.session, handle)
		if err == nil && name == target {
			found = handle
			return false
		}
		return true
	})
	if found == "" {
		L.RaiseError("the view shows nothing to %s named %q", strings.TrimPrefix(prop, "on_"), target)
	}
	return found
}

func (driver *viewDriver) close() {
	if driver.session == "" {
		return
	}
	env := driver.object.env
	_ = env.runtime.CloseView(env.ctx, viewLogin, driver.session)
}

// value builds the Lua view object: click, set, text, tree, rows, and
// the fields saved_credential, toasts, effects and error.
func (driver *viewDriver) value(L *lua.LState) *lua.LTable {
	object := driver.object
	table := L.NewTable()
	table.RawSetString("click", L.NewFunction(func(L *lua.LState) int {
		driver.send(L, driver.find(L, "on_click", L.CheckString(2)), nil)
		return 0
	}))
	table.RawSetString("set", L.NewFunction(func(L *lua.LState) int {
		bind := L.CheckString(2)
		value, err := luavalue.ToGo(L.Get(3))
		if err != nil {
			L.RaiseError("view:set: %s", err.Error())
		}
		driver.values[bind] = value
		handle := ""
		walkNodes(driver.tree, func(node map[string]any) bool {
			if node["bind"] == bind {
				handle, _ = node["on_change"].(string)
				return false
			}
			return true
		})
		// Without on_change the dashboard still sends the value, so the
		// view renders again with it.
		driver.send(L, handle, map[string]any{"value": value})
		return 0
	}))
	table.RawSetString("text", L.NewFunction(func(L *lua.LState) int {
		var parts []string
		walkNodes(driver.tree, func(node map[string]any) bool {
			if text := nodeText(node); text != "" {
				parts = append(parts, text)
			}
			return true
		})
		L.Push(lua.LString(strings.Join(parts, "\n")))
		return 1
	}))
	table.RawSetString("tree", L.NewFunction(func(L *lua.LState) int {
		return object.push(driver.tree)
	}))
	table.RawSetString("rows", L.NewFunction(func(L *lua.LState) int {
		env := object.env
		rows, err := env.runtime.ViewData(env.ctx, viewLogin, driver.session, luaplugin.ViewQuery{Key: L.CheckString(2), Limit: 1000})
		object.check(err)
		return object.push(rows.Rows)
	}))
	metatable := L.NewTable()
	metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
		switch L.CheckString(2) {
		case "saved_credential":
			if driver.saved == nil {
				L.Push(lua.LNil)
				return 1
			}
			return object.push(driver.saved)
		case "toasts":
			return object.push(append([]string{}, driver.toasts...))
		case "effects":
			return object.push(append([]luaplugin.ViewEffect{}, driver.effects...))
		case "error":
			if driver.failure == "" {
				L.Push(lua.LNil)
				return 1
			}
			L.Push(lua.LString(driver.failure))
			return 1
		case "closed":
			L.Push(lua.LBool(driver.closed))
			return 1
		}
		L.Push(lua.LNil)
		return 1
	}))
	L.SetMetatable(table, metatable)
	return table
}
