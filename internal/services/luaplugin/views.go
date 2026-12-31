package luaplugin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// View limits.
const (
	maxViewState       = pluginspec.ViewStateBytes
	maxViewNodes       = pluginspec.ViewNodes
	maxViewDepth       = pluginspec.ViewDepth
	maxViewTimers      = pluginspec.ViewTimers
	maxSessionsByLogin = pluginspec.ViewSessionsPerLogin
	maxLoaderWindow    = pluginspec.ViewLoaderRows
	maxBoundText       = 4096
	maxBoundFile       = 1 << 20
	maxUploadBytes     = pluginspec.ViewUploadBytes
	uploadTimeout      = 24 * time.Hour
	streamGracePeriod  = 30 * time.Second
	sessionIdleTimeout = 10 * time.Minute
	viewJanitorTick    = 10 * time.Second
	subscriberBuffer   = 32
	// maxRowWindows bounds the loaded windows whose row actions stay valid.
	maxRowWindows = 64
)

// View slots.
const (
	SlotCredential   = "credential"
	SlotSettings     = "settings"
	SlotSettingsPage = "settings_page"
	SlotProxy        = "proxy"
	SlotPage         = "page"
	SlotPluginPage   = "plugin_page"
)

// Errors of view calls the dashboard branches on.
var (
	ErrViewSessionMissing = errors.New("the view session does not exist")
	ErrViewStale          = errors.New("the event names a handle of an older render")
	ErrViewBusy           = errors.New("the session runs another action")
	ErrViewRejected       = errors.New("the event writes a value the view does not bind")
	ErrViewSlot           = errors.New("the view does not belong to this slot")
	ErrViewSessionLimit   = errors.New("this login has too many open views")
)

// ViewOpen opens a session.
type ViewOpen struct {
	Login      string
	Slot       string
	ProviderID string
	PluginID   string
	View       string
	Page       string
	// Params are the path parameters of a settings page.
	Params map[string]string
	// CredentialID is the credential of a reauth method.
	CredentialID string
	Locale       string
}

// ViewEffect is a host effect of an action.
type ViewEffect struct {
	Kind   string            `json:"kind"`
	Text   string            `json:"text,omitempty"`
	Tint   string            `json:"tint,omitempty"`
	URL    string            `json:"url,omitempty"`
	Table  string            `json:"table,omitempty"`
	Page   string            `json:"page,omitempty"`
	Params map[string]string `json:"params,omitempty"`
}

// ViewRender is one rendered state of a session.
type ViewRender struct {
	Session  string       `json:"session"`
	Revision int          `json:"revision"`
	Tree     []any        `json:"tree"`
	Effects  []ViewEffect `json:"effects"`
	Error    string       `json:"error,omitempty"`
	Crashed  bool         `json:"crashed,omitempty"`
}

// ViewQuery is one window request of a loaded table.
type ViewQuery struct {
	Key       string `json:"key"`
	Offset    int    `json:"offset"`
	Limit     int    `json:"limit"`
	Sort      string `json:"sort"`
	Direction string `json:"direction"`
	Search    string `json:"search"`
}

// ViewRows is one window of a loaded table.
type ViewRows struct {
	Total int   `json:"total"`
	Rows  []any `json:"rows"`
}

// ViewMessage is one server-sent message of a session stream.
type ViewMessage struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

// viewAction is what a handle stands for.
type viewAction struct {
	name string
	args map[string]any
	// skippable marks intervals and subscriptions: they do not wait for a
	// running action.
	skippable bool
}

// viewBinding is one bound input of the last render.
type viewBinding struct {
	kind      string
	options   []any
	min, max  *float64
	maxLength int
	maxSize   int64
	secret    bool
	upload    *uploadBinding
}

// uploadBinding is the container target of one ui.upload widget.
type uploadBinding struct {
	container        string
	port             int
	path             string
	complete         string
	multiple         bool
	accept           []string
	authorization    string
	authorizationEnv string
}

// viewSession is one open view.
type viewSession struct {
	id          string
	login       string
	slot        string
	pluginID    string
	providerID  string
	providerKey string
	viewID      string
	locale      string
	props       map[string]any
	credential  string
	hostLabel   string
	// action serializes the actions of the session.
	action sync.Mutex

	mutex             sync.Mutex
	state             []byte
	revision          int
	renderSequence    uint64
	broadcastSequence uint64
	tree              []any
	handles           map[string]viewAction
	previous          map[string]viewAction
	actionTimeouts    map[string]time.Duration
	bindings          map[string]viewBinding
	loaders           map[string]string
	// rowHandles are the actions of loaded rows per table key, one map per
	// loaded window. They stay valid while the table is rendered.
	rowHandles    map[string][]map[string]viewAction
	listeners     map[int]chan ViewMessage
	nextID        int
	lastActive    time.Time
	uploads       int
	streamGone    time.Time
	subscriptions []viewSubscription
	unsubscribe   func()
	closed        bool
	schedule      ViewSchedule
	wake          *time.Timer
	ticking       bool
	// effects and pending collect the work of the running action.
	effects []ViewEffect
	reloads []string
	closing bool
}

// viewManager owns every open session.
type viewManager struct {
	mutex    sync.Mutex
	sessions map[string]*viewSession
	once     sync.Once
}

func newViewManager() *viewManager {
	return &viewManager{sessions: map[string]*viewSession{}}
}

func randomID(prefix string) string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(buffer)
}

func (manager *viewManager) get(login, id string) (*viewSession, error) {
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	session, ok := manager.sessions[id]
	if !ok || session.login != login {
		return nil, ErrViewSessionMissing
	}
	return session, nil
}

// ViewActionName returns the action name a handle of the current render
// stands for, for the plugin test runner's view driver.
func (s *Service) ViewActionName(login, sessionID, handle string) (string, error) {
	session, err := s.views.get(login, sessionID)
	if err != nil {
		return "", err
	}
	session.mutex.Lock()
	defer session.mutex.Unlock()
	action, ok := session.lookup(handle)
	if !ok {
		return "", ErrViewStale
	}
	return action.name, nil
}

// expired reports whether the janitor should close the session. An upload
// in flight keeps the session alive.
func (session *viewSession) expired(now time.Time) bool {
	session.mutex.Lock()
	defer session.mutex.Unlock()
	if session.uploads > 0 {
		return false
	}
	gone := len(session.listeners) == 0 && !session.streamGone.IsZero() && now.Sub(session.streamGone) > streamGracePeriod
	idle := now.Sub(session.lastActive) > sessionIdleTimeout
	return gone || idle
}

// lookup finds the action of a handle: the current and the previous
// render, then the loaded rows. The caller holds the mutex.
func (session *viewSession) lookup(handle string) (viewAction, bool) {
	for _, handles := range []map[string]viewAction{session.handles, session.previous} {
		if action, ok := handles[handle]; ok {
			return action, true
		}
	}
	for _, windows := range session.rowHandles {
		for _, handles := range windows {
			if action, ok := handles[handle]; ok {
				return action, true
			}
		}
	}
	return viewAction{}, false
}

func (manager *viewManager) add(session *viewSession) error {
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	count := 0
	for _, existing := range manager.sessions {
		if existing.login == session.login {
			count++
		}
	}
	if count >= maxSessionsByLogin {
		return ErrViewSessionLimit
	}
	manager.sessions[session.id] = session
	return nil
}

func (manager *viewManager) remove(id string) *viewSession {
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	session := manager.sessions[id]
	delete(manager.sessions, id)
	return session
}

// startJanitor closes sessions whose stream dropped or that went idle.
func (s *Service) startViewJanitor() {
	s.views.once.Do(func() {
		s.background.Add(1)
		go func() {
			defer s.background.Done()
			ticker := time.NewTicker(viewJanitorTick)
			defer ticker.Stop()
			ctx := s.backgroundContext()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
				now := time.Now()
				s.views.mutex.Lock()
				var expired []*viewSession
				for _, session := range s.views.sessions {
					if session.expired(now) {
						expired = append(expired, session)
					}
				}
				s.views.mutex.Unlock()
				for _, session := range expired {
					s.closeSession(ctx, session)
				}
			}
		}()
	})
}

// stopAllViews shuts every open session so its timers cannot fire after
// Close starts waiting for background work.
func (s *Service) stopAllViews() {
	s.views.mutex.Lock()
	sessions := make([]*viewSession, 0, len(s.views.sessions))
	for _, session := range s.views.sessions {
		sessions = append(sessions, session)
	}
	s.views.mutex.Unlock()
	for _, session := range sessions {
		s.views.remove(session.id)
		session.shutdown()
	}
}

// closePluginViews closes every session of a plugin, on update, disable
// and removal.
func (s *Service) closePluginViews(pluginID string) {
	s.views.mutex.Lock()
	var sessions []*viewSession
	for _, session := range s.views.sessions {
		if session.pluginID == pluginID {
			sessions = append(sessions, session)
		}
	}
	s.views.mutex.Unlock()
	for _, session := range sessions {
		s.views.remove(session.id)
		session.shutdown()
	}
}

func (session *viewSession) shutdown() {
	session.mutex.Lock()
	defer session.mutex.Unlock()
	if session.closed {
		return
	}
	session.closed = true
	if session.wake != nil {
		session.wake.Stop()
		session.wake = nil
	}
	if session.unsubscribe != nil {
		session.unsubscribe()
		session.unsubscribe = nil
	}
	session.subscriptions = nil
	for id, listener := range session.listeners {
		select {
		case listener <- ViewMessage{Event: "closed", Data: map[string]any{}}:
		default:
		}
		close(listener)
		delete(session.listeners, id)
	}
}

// nextRenderSequence assigns a monotonic sequence so broadcasts sent after
// releasing session.action cannot deliver an older render over a newer one.
// The caller holds session.mutex.
func (session *viewSession) nextRenderSequence() uint64 {
	session.renderSequence++
	return session.renderSequence
}

func (session *viewSession) broadcastRender(render *ViewRender, sequence uint64) {
	session.mutex.Lock()
	defer session.mutex.Unlock()
	if sequence <= session.broadcastSequence {
		return
	}
	session.broadcastSequence = sequence
	message := ViewMessage{Event: "render", Data: render}
	for _, listener := range session.listeners {
		select {
		case listener <- message:
		default:
		}
	}
}

// resolveSlot finds the plugin, provider and view a session opens, and
// checks that the view belongs to the slot.
func (s *Service) resolveSlot(ctx context.Context, open ViewOpen) (*PluginRecord, *models.ProviderInstance, string, error) {
	if open.Slot == SlotPluginPage {
		pluginRecord, err := s.GetSQLite(ctx, open.PluginID)
		if err != nil {
			return nil, nil, "", err
		}
		if pluginRecord.Descriptor == nil || pluginRecord.Disabled {
			return nil, nil, "", fmt.Errorf("plugin %q is not active: %w", open.PluginID, ErrPluginDisabled)
		}
		for _, page := range pluginRecord.Descriptor.Pages {
			if page.ID == open.Page && page.View == open.View {
				return pluginRecord, nil, page.View, nil
			}
		}
		return nil, nil, "", ErrViewSlot
	}
	_, _, providers, _ := s.wiring()
	if providers == nil {
		return nil, nil, "", errors.New("the provider directory is not available")
	}
	instance, err := providers.Get(ctx, open.ProviderID)
	if err != nil {
		return nil, nil, "", err
	}
	pluginRecord, provider, err := s.ProviderDescriptor(instance.TypeKey)
	if err != nil {
		return nil, nil, "", err
	}
	allowed := []string{}
	switch open.Slot {
	case SlotCredential:
		if provider.Credentials != nil {
			for _, method := range provider.Credentials.Methods {
				if open.CredentialID == "" || method.Reauth {
					allowed = append(allowed, method.View)
				}
			}
		}
	case SlotSettings:
		if provider.Settings != nil && provider.Settings.View != "" {
			allowed = append(allowed, provider.Settings.View)
		}
	case SlotSettingsPage:
		if provider.Settings != nil {
			for _, page := range provider.Settings.Pages {
				if page.ID == open.Page {
					allowed = append(allowed, page.View)
				}
			}
		}
	case SlotProxy:
		if provider.Proxy != nil && provider.Proxy.View != "" {
			allowed = append(allowed, provider.Proxy.View)
		}
	case SlotPage:
		for _, page := range provider.Pages {
			if page.ID == open.Page {
				allowed = append(allowed, page.View)
			}
		}
	default:
		return nil, nil, "", fmt.Errorf("unknown view slot %q: %w", open.Slot, ErrViewSlot)
	}
	if !slices.Contains(allowed, open.View) {
		return nil, nil, "", ErrViewSlot
	}
	return pluginRecord, instance, open.View, nil
}

// OpenView opens a session and renders it.
func (s *Service) OpenView(ctx context.Context, open ViewOpen) (*ViewRender, error) {
	s.startViewJanitor()
	pluginRecord, instance, viewID, err := s.resolveSlot(ctx, open)
	if err != nil {
		return nil, err
	}
	session := &viewSession{
		id: randomID("view_"), login: open.Login, slot: open.Slot, pluginID: pluginRecord.ID,
		viewID: viewID, locale: NormalizeLocale(open.Locale), credential: open.CredentialID,
		listeners: map[int]chan ViewMessage{}, lastActive: time.Now(), streamGone: time.Now(),
	}
	props := map[string]any{}
	if instance != nil {
		session.providerID, session.providerKey = instance.ID, instance.TypeKey
		props["provider"] = map[string]any{"id": instance.ID, "key": instance.TypeKey, "name": instance.Name}
		if open.Slot == SlotSettings || open.Slot == SlotSettingsPage || open.Slot == SlotProxy {
			settings, err := s.mergedSettings(pluginRecord.Provider(instance.TypeKey), instance)
			if err != nil {
				return nil, err
			}
			props["settings"] = settings
		}
		if open.Slot == SlotPage {
			props["page"] = map[string]any{"id": open.Page}
		}
		if open.Slot == SlotSettingsPage {
			page, err := settingsPageOf(pluginRecord.Provider(instance.TypeKey), open.Page)
			if err != nil {
				return nil, err
			}
			params, err := settingsPageParams(page, open.Params)
			if err != nil {
				return nil, err
			}
			props["page"] = map[string]any{"id": open.Page, "params": params}
			for name, value := range params {
				props[name] = value
			}
		}
		if open.CredentialID != "" {
			_, store, _, _ := s.wiring()
			if store == nil {
				return nil, errors.New("credential storage is not available")
			}
			credential, err := store.Get(ctx, open.CredentialID)
			if err != nil || credential.ProviderID != instance.ID {
				return nil, fmt.Errorf("credential %q does not belong to provider %q", open.CredentialID, instance.ID)
			}
			props["credential"] = map[string]any{"id": credential.ID, "label": credential.Label}
		}
	} else {
		props["plugin"] = map[string]any{"id": pluginRecord.ID, "version": pluginRecord.Version}
		props["page"] = map[string]any{"id": open.Page}
	}
	session.props = props
	if err := s.views.add(session); err != nil {
		return nil, err
	}
	session.action.Lock()
	unlock := sync.OnceFunc(session.action.Unlock)
	defer unlock()
	render, err := s.viewCall(ctx, session, instance, viewTimeout, unlock, func(inv *invocation, view *lua.LTable) error {
		return inv.initView(view, session.viewID, nil)
	})
	if err != nil {
		s.views.remove(session.id)
		session.shutdown()
		return nil, err
	}
	return render, nil
}

// ViewEvent runs the action of a handle with the bound values the browser
// sent.
func (s *Service) ViewEvent(ctx context.Context, login, sessionID string, revision int, handle string, values map[string]any, event map[string]any, label string) (*ViewRender, error) {
	session, err := s.views.get(login, sessionID)
	if err != nil {
		return nil, err
	}
	session.mutex.Lock()
	action, current := session.lookup(handle)
	bindings := session.bindings
	session.lastActive = time.Now()
	session.mutex.Unlock()
	if !current && handle != "" {
		return nil, ErrViewStale
	}
	coerced, err := coerceValues(bindings, values)
	if err != nil {
		return nil, err
	}
	instance, err := s.sessionInstance(ctx, session)
	if err != nil {
		return nil, err
	}
	if !action.skippable {
		session.action.Lock()
	} else if !session.action.TryLock() {
		return nil, ErrViewBusy
	}
	unlock := sync.OnceFunc(session.action.Unlock)
	defer unlock()
	session.mutex.Lock()
	if session.closed || session.closing {
		session.mutex.Unlock()
		return nil, ErrViewSessionMissing
	}
	if label != "" {
		session.hostLabel = label
	}
	session.mutex.Unlock()
	return s.viewCall(ctx, session, instance, session.actionTimeout(action.name), unlock, func(inv *invocation, view *lua.LTable) error {
		state, _ := view.RawGetString("state").(*lua.LTable)
		for path, value := range coerced {
			setPath(inv.sb.L, state, path, value)
		}
		if handle == "" {
			return nil
		}
		return inv.runViewAction(view, action, event)
	})
}

// ViewData loads one window of a table whose rows come from a loader.
func (s *Service) ViewData(ctx context.Context, login, sessionID string, query ViewQuery) (*ViewRows, error) {
	session, err := s.views.get(login, sessionID)
	if err != nil {
		return nil, err
	}
	session.mutex.Lock()
	loader, ok := session.loaders[query.Key]
	session.lastActive = time.Now()
	session.mutex.Unlock()
	if !ok {
		return nil, fmt.Errorf("the view has no loaded table %q: %w", query.Key, ErrViewRejected)
	}
	if query.Limit <= 0 || query.Limit > maxLoaderWindow {
		query.Limit = maxLoaderWindow
	}
	if query.Offset < 0 {
		query.Offset = 0
	}
	if query.Direction != "" && query.Direction != "asc" && query.Direction != "desc" {
		return nil, fmt.Errorf("direction must be asc or desc: %w", ErrViewRejected)
	}
	instance, err := s.sessionInstance(ctx, session)
	if err != nil {
		return nil, err
	}
	session.action.Lock()
	defer session.action.Unlock()
	var rows *ViewRows
	message := ""
	err = s.runView(ctx, session, instance, viewTimeout, func(inv *invocation, view *lua.LTable) error {
		loaded, err := inv.loadRows(view, loader, query)
		if err != nil {
			message, err = raisedMessage(err)
		}
		rows = loaded
		return err
	})
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New(message)
	}
	return rows, nil
}

// CloseView ends a session and runs its close function.
func (s *Service) CloseView(ctx context.Context, login, sessionID string) error {
	session, err := s.views.get(login, sessionID)
	if err != nil {
		return err
	}
	s.closeSession(ctx, session)
	return nil
}

func (s *Service) closeSession(ctx context.Context, session *viewSession) {
	if s.views.remove(session.id) == nil {
		return
	}
	instance, err := s.sessionInstance(ctx, session)
	if err == nil {
		session.action.Lock()
		defer session.action.Unlock()
		_ = s.runView(ctx, session, instance, viewTimeout, func(inv *invocation, view *lua.LTable) error {
			definition := inv.sb.declared.views[session.viewID]
			if definition == nil || definition.close == nil {
				return nil
			}
			_, err := inv.callFunction(definition.close, 0, view, inv.ctxValue())
			return err
		})
	}
	session.shutdown()
}

// ViewStream subscribes to the messages of a session.
func (s *Service) ViewStream(login, sessionID string) (<-chan ViewMessage, func(), error) {
	session, err := s.views.get(login, sessionID)
	if err != nil {
		return nil, nil, err
	}
	defer s.armViewTimer(session)
	session.mutex.Lock()
	defer session.mutex.Unlock()
	if session.closed || session.closing {
		return nil, nil, ErrViewSessionMissing
	}
	listener := make(chan ViewMessage, subscriberBuffer)
	session.nextID++
	id := session.nextID
	session.listeners[id] = listener
	session.streamGone = time.Time{}
	// A browser that comes back has missed the renders in between.
	if session.tree != nil {
		listener <- ViewMessage{Event: "render", Data: &ViewRender{Session: session.id, Revision: session.revision, Tree: session.tree, Effects: []ViewEffect{}}}
	}
	return listener, func() {
		session.mutex.Lock()
		defer session.mutex.Unlock()
		if existing, ok := session.listeners[id]; ok {
			delete(session.listeners, id)
			close(existing)
		}
		if len(session.listeners) == 0 {
			session.streamGone = time.Now()
		}
	}, nil
}

func (s *Service) sessionInstance(ctx context.Context, session *viewSession) (*models.ProviderInstance, error) {
	if session.providerID == "" {
		return nil, nil
	}
	_, _, providers, _ := s.wiring()
	if providers == nil {
		return nil, errors.New("the provider directory is not available")
	}
	return providers.Get(ctx, session.providerID)
}

func (session *viewSession) actionTimeout(name string) time.Duration {
	if name == "" {
		return viewTimeout
	}
	session.mutex.Lock()
	timeout := session.actionTimeouts[name]
	session.mutex.Unlock()
	if timeout <= 0 {
		return viewTimeout
	}
	return timeout
}

func (session *viewSession) storeActionTimeouts(definition *viewDefinition) {
	if definition == nil {
		return
	}
	copied := make(map[string]time.Duration, len(definition.actionTimeouts))
	for name, timeout := range definition.actionTimeouts {
		copied[name] = timeout
	}
	session.mutex.Lock()
	session.actionTimeouts = copied
	session.mutex.Unlock()
}

// runView runs body on a state of the session's plugin with the view
// object. The caller holds the action lock of the session.
func (s *Service) runView(ctx context.Context, session *viewSession, instance *models.ProviderInstance, timeout time.Duration, body func(inv *invocation, view *lua.LTable) error) error {
	pluginRecord, err := s.GetSQLite(ctx, session.pluginID)
	if err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = viewTimeout
	}
	return s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: session.providerKey, instance: instance, kind: kindView, timeout: timeout, locale: session.locale, view: session}, func(inv *invocation) error {
		session.storeActionTimeouts(inv.sb.declared.views[session.viewID])
		return body(inv, inv.viewObject(session))
	})
}

// raisedMessage returns the message of an error the plugin raised on
// purpose. Every other error comes back unchanged.
func raisedMessage(err error) (string, error) {
	var pluginError *PluginError
	var apiError *lua.ApiError
	if errors.As(err, &apiError) {
		if typed, ok := luaerror.From(apiError.Object); ok && typed.Code != luaerror.CodeCancelled {
			return typed.Message, nil
		}
	} else if errors.As(err, &pluginError) {
		return pluginError.Err.Message, nil
	}
	return "", err
}

// viewCall runs body with runView, then saves the state and renders. A
// raising action keeps the last state and render and reports the error.
// The caller holds session.action and passes unlock so broadcasts happen
// only after session.action is released.
func (s *Service) viewCall(ctx context.Context, session *viewSession, instance *models.ProviderInstance, timeout time.Duration, unlock func(), body func(inv *invocation, view *lua.LTable) error) (*ViewRender, error) {
	session.mutex.Lock()
	session.effects, session.reloads, session.closing = nil, nil, false
	session.mutex.Unlock()
	var render *ViewRender
	var sequence uint64
	actionError := ""
	callError := s.runView(ctx, session, instance, timeout, func(inv *invocation, view *lua.LTable) error {
		if err := body(inv, view); err != nil {
			message, err := raisedMessage(err)
			if err != nil {
				return err
			}
			actionError = message
		} else if err := inv.saveViewState(view, session); err != nil {
			return err
		}
		rendered, renderedSequence, err := inv.renderView(session)
		if err != nil {
			return err
		}
		render, sequence = rendered, renderedSequence
		return nil
	})
	if callError != nil {
		var internal *models.PluginInternalError
		if errors.As(callError, &internal) {
			session.mutex.Lock()
			// A crash keeps the last valid tree; a session that never rendered has none.
			tree := session.tree
			if tree == nil {
				tree = []any{}
			}
			render = &ViewRender{Session: session.id, Revision: session.revision, Tree: tree, Crashed: true, Error: internal.Cause, Effects: []ViewEffect{}}
			sequence = session.nextRenderSequence()
			session.mutex.Unlock()
			unlock()
			session.broadcastRender(render, sequence)
			return render, nil
		}
		return nil, callError
	}
	session.mutex.Lock()
	render.Effects = append([]ViewEffect{}, session.effects...)
	for _, table := range session.reloads {
		render.Effects = append(render.Effects, ViewEffect{Kind: "reload", Table: table})
	}
	closing := session.closing
	if closing {
		render.Effects = append(render.Effects, ViewEffect{Kind: "close"})
	}
	session.mutex.Unlock()
	render.Error = actionError
	if closing {
		s.views.remove(session.id)
	}
	unlock()
	session.broadcastRender(render, sequence)
	if closing {
		session.shutdown()
	}
	return render, nil
}

// viewObject builds the view table of one call.
func (inv *invocation) viewObject(session *viewSession) *lua.LTable {
	L := inv.sb.L
	view := L.NewTable()
	state := lua.LValue(L.NewTable())
	session.mutex.Lock()
	saved := session.state
	session.mutex.Unlock()
	if len(saved) > 0 {
		decoded, err := luavalue.Decode(L, saved)
		if err == nil {
			state = decoded
		}
	}
	view.RawSetString("state", state)
	view.RawSetString("props", luavalue.Freeze(L, luavalue.FromGo(L, session.props).(*lua.LTable), "view.props"))
	view.RawSetString("locale", lua.LString(session.locale))
	method := func(name string, function lua.LGFunction) {
		view.RawSetString(name, L.NewFunction(function))
	}
	method("t", func(L *lua.LState) int {
		L.Push(lua.LString(inv.sb.translate(L.CheckString(2), L.Get(3), session.locale)))
		return 1
	})
	method("reset", func(L *lua.LState) int {
		patch := L.Get(2)
		if err := inv.initView(view, session.viewID, patch); err != nil {
			panic(err)
		}
		return 0
	})
	method("open_page", func(L *lua.LState) int {
		id := L.CheckString(2)
		params := map[string]string{}
		if table, ok := L.Get(3).(*lua.LTable); ok {
			converted, err := luavalue.ToMap(table)
			if err != nil {
				L.ArgError(3, err.Error())
			}
			for key, value := range converted {
				text, ok := value.(string)
				if !ok {
					L.ArgError(3, "params must be strings")
				}
				params[key] = text
			}
		} else if L.Get(3) != lua.LNil {
			L.ArgError(3, "params must be a table")
		}
		if err := inv.checkOpenPage(session, id, params); err != nil {
			L.RaiseError("view:open_page: %s", err.Error())
		}
		session.mutex.Lock()
		session.effects = append(session.effects, ViewEffect{Kind: "navigate", Page: id, Params: params})
		session.mutex.Unlock()
		return 0
	})
	method("go", func(L *lua.LState) int {
		target := inv.sb.viewTarget(L, L.Get(2), "view:go")
		if props, ok := L.Get(3).(*lua.LTable); ok {
			converted, err := luavalue.ToMap(props)
			if err != nil {
				L.ArgError(3, err.Error())
			}
			for key, value := range session.props {
				if _, exists := converted[key]; !exists {
					converted[key] = value
				}
			}
			session.props = converted
			view.RawSetString("props", luavalue.Freeze(L, luavalue.FromGo(L, converted).(*lua.LTable), "view.props"))
		}
		session.viewID = target
		if err := inv.initView(view, target, nil); err != nil {
			panic(err)
		}
		return 0
	})
	method("commit", func(L *lua.LState) int {
		if err := inv.saveViewState(view, session); err != nil {
			L.RaiseError("view:commit: %s", err.Error())
		}
		render, sequence, err := inv.renderView(session)
		if err != nil {
			panic(err)
		}
		session.broadcastRender(render, sequence)
		return 0
	})
	method("reload", func(L *lua.LState) int {
		key := L.CheckString(2)
		session.mutex.Lock()
		session.reloads = append(session.reloads, key)
		session.mutex.Unlock()
		return 0
	})
	method("toast", func(L *lua.LState) int {
		text := inv.renderText(L, L.Get(2), session.locale)
		tint := L.OptString(3, "info")
		if !statusTints[tint] && tint != "accent" {
			L.ArgError(3, "tint must be neutral, accent, info, success, warning or danger")
		}
		session.mutex.Lock()
		session.effects = append(session.effects, ViewEffect{Kind: "toast", Text: text, Tint: tint})
		session.mutex.Unlock()
		return 0
	})
	method("open", func(L *lua.LState) int {
		target := L.CheckString(2)
		parsed, err := url.Parse(target)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http" && parsed.Scheme != "mailto") {
			L.ArgError(2, "the url must be https, http or mailto")
		}
		session.mutex.Lock()
		session.effects = append(session.effects, ViewEffect{Kind: "open", URL: target})
		session.mutex.Unlock()
		return 0
	})
	method("close", func(L *lua.LState) int {
		session.mutex.Lock()
		session.closing = true
		session.mutex.Unlock()
		return 0
	})
	method("save_credential", func(L *lua.LState) int {
		if session.slot != SlotCredential {
			L.RaiseError("view:save_credential works in the credential slot only")
		}
		data, err := luavalue.ToMap(L.CheckTable(2))
		if err != nil {
			L.ArgError(2, err.Error())
		}
		options := luavalue.CheckOptions(L, L.Get(3), "view:save_credential", "label", "expires_at")
		label := options.String("label", session.hostLabel)
		var expiresAt *time.Time
		if options.Has("expires_at") {
			at := time.Unix(int64(options.Number("expires_at", 0, 1, 1e12)), 0)
			expiresAt = &at
		}
		if session.credential != "" {
			_, store, _, _ := inv.service.wiring()
			existing, err := store.Get(inv.ctx, session.credential)
			if err != nil {
				inv.fail(L, "view:save_credential", err)
			}
			merged := map[string]any{}
			for key, value := range existing.Data {
				merged[key] = value
			}
			for key, value := range data {
				merged[key] = value
			}
			if _, err := inv.saveCredentialData(existing, merged, expiresAt); err != nil {
				inv.raiseGo(L, "view:save_credential", err)
			}
			if label != "" && label != existing.Label {
				if err := store.UpdateLabel(inv.ctx, existing.ID, label); err != nil {
					inv.fail(L, "view:save_credential", err)
				}
			}
		} else if _, err := inv.createCredential(data, label, expiresAt); err != nil {
			inv.raiseGo(L, "view:save_credential", err)
		}
		session.mutex.Lock()
		session.closing = true
		session.mutex.Unlock()
		return 0
	})
	method("save_settings", func(L *lua.LState) int {
		if session.slot != SlotSettings && session.slot != SlotSettingsPage && session.slot != SlotProxy {
			L.RaiseError("view:save_settings works in the settings slot only")
		}
		values, err := luavalue.ToMap(L.CheckTable(2))
		if err != nil {
			L.ArgError(2, err.Error())
		}
		if err := inv.saveSettings(values); err != nil {
			inv.raiseGo(L, "view:save_settings", err)
		}
		return 0
	})
	return view
}

// saveSettings lays values over the provider settings and stores the
// result.
func (inv *invocation) saveSettings(values map[string]any) error {
	merged, err := inv.service.mergedSettings(inv.provider, inv.instance)
	if err != nil {
		return err
	}
	maps.Copy(merged, values)
	return inv.replaceSettings(merged)
}

// replaceSettings validates and stores the provider settings, then runs
// on_change.
func (inv *invocation) replaceSettings(merged map[string]any) error {
	_, _, providers, _ := inv.service.wiring()
	if providers == nil || inv.instance == nil {
		return errors.New("the provider directory is not available")
	}
	previous, err := inv.service.mergedSettings(inv.provider, inv.instance)
	if err != nil {
		return err
	}
	if inv.functions.settingsCheck != nil {
		results, err := inv.callFunction(inv.functions.settingsCheck, 1, inv.ctxValue(), inv.push(merged))
		if err != nil {
			return inv.typedError(err)
		}
		validated, err := luavalue.ToMap(results[0])
		if err != nil {
			return fmt.Errorf("settings.validate returns invalid values: %w", err)
		}
		merged = validated
	}
	sealed, err := sealSettings(inv.provider, merged)
	if err != nil {
		return err
	}
	if err := providers.SaveSettings(inv.ctx, inv.instance.ID, sealed); err != nil {
		return err
	}
	inv.settings = merged
	inv.rememberSettingSecrets()
	inv.service.topics.publish(topicEvent{PluginID: inv.record.ID, ProviderID: inv.instance.ID, Topic: TopicSettings, Payload: []byte("{}")})
	if inv.functions.settingsChange != nil {
		if _, err := inv.callFunction(inv.functions.settingsChange, 0, inv.ctxValue(), inv.push(merged), inv.push(previous)); err != nil {
			return inv.typedError(err)
		}
	}
	return nil
}

// SaveSettings validates and stores settings sent through the API.
func (s *Service) SaveSettings(ctx context.Context, instance *models.ProviderInstance, values map[string]any) error {
	pluginRecord, _, err := s.ProviderDescriptor(instance.TypeKey)
	if err != nil {
		return err
	}
	return s.run(callSpec{ctx: ctx, record: pluginRecord, providerKey: instance.TypeKey, instance: instance, kind: kindView, timeout: viewTimeout}, func(inv *invocation) error {
		return inv.saveSettings(values)
	})
}

// initView runs init of a view and lays patch over the result.
func (inv *invocation) initView(view *lua.LTable, viewID string, patch lua.LValue) error {
	definition := inv.sb.declared.views[viewID]
	if definition == nil {
		return fmt.Errorf("the plugin declares no view %q", viewID)
	}
	state := lua.LValue(inv.sb.L.NewTable())
	if definition.init != nil {
		results, err := inv.callFunction(definition.init, 1, inv.ctxValue(), view.RawGetString("props"))
		if err != nil {
			return err
		}
		if table, ok := results[0].(*lua.LTable); ok {
			state = table
		}
	}
	if table, ok := patch.(*lua.LTable); ok {
		target := state.(*lua.LTable)
		table.ForEach(func(key, value lua.LValue) { target.RawSet(key, value) })
	}
	view.RawSetString("state", state)
	return nil
}

func (inv *invocation) runViewAction(view *lua.LTable, action viewAction, event map[string]any) error {
	definition := inv.sb.declared.views[inv.view.viewID]
	if definition == nil {
		return fmt.Errorf("the plugin declares no view %q", inv.view.viewID)
	}
	function := definition.actions[action.name]
	if function == nil {
		return fmt.Errorf("view %q declares no action %q", inv.view.viewID, action.name)
	}
	args := action.args
	if args == nil {
		args = map[string]any{}
	}
	if payload, ok := event["payload"]; ok {
		args["payload"] = payload
		delete(event, "payload")
	}
	if key, ok := event["key"]; ok {
		args["key"] = key
		delete(event, "key")
	}
	if event == nil {
		event = map[string]any{}
	}
	_, err := inv.callFunction(function, 0, view, inv.ctxValue(), inv.push(args), inv.push(event))
	return err
}

func (inv *invocation) saveViewState(view *lua.LTable, session *viewSession) error {
	encoded, err := luavalue.Encode(view.RawGetString("state"), luavalue.EncodeOptions{})
	if err != nil {
		return fmt.Errorf("view.state is not JSON-compatible: %w", err)
	}
	if len(encoded) > maxViewState {
		return fmt.Errorf("view.state is %d bytes, more than 256 KiB", len(encoded))
	}
	session.mutex.Lock()
	session.state = encoded
	session.mutex.Unlock()
	return nil
}

// renderView calls render and turns the tree into its wire form.
func (inv *invocation) renderView(session *viewSession) (*ViewRender, uint64, error) {
	definition := inv.sb.declared.views[session.viewID]
	if definition == nil {
		return nil, 0, fmt.Errorf("the plugin declares no view %q", session.viewID)
	}
	L := inv.sb.L
	view := inv.viewObject(session)
	results, err := inv.callFunction(definition.render, 1, view)
	if err != nil {
		return nil, 0, err
	}
	state, _ := view.RawGetString("state").(*lua.LTable)
	session.mutex.Lock()
	reuseHandles := make(map[string]string, len(session.handles))
	for id, action := range session.handles {
		if key, ok := canonicalActionKey(action); ok {
			if existing, exists := reuseHandles[key]; !exists || id < existing {
				reuseHandles[key] = id
			}
		}
	}
	session.mutex.Unlock()
	renderer := &treeRenderer{
		inv:          inv,
		L:            L,
		locale:       session.locale,
		slot:         session.slot,
		state:        state,
		handles:      map[string]viewAction{},
		reuseHandles: reuseHandles,
		bindings:     map[string]viewBinding{},
		loaders:      map[string]string{},
	}
	children := L.NewTable()
	appendChildren(L, children, results[0], false, 0)
	tree := make([]any, 0, children.Len())
	for i := 1; i <= children.Len(); i++ {
		node, err := renderer.node(children.RawGetInt(i), 1)
		if err != nil {
			return nil, 0, &crashError{cause: "render: " + err.Error()}
		}
		tree = append(tree, node)
	}
	if renderer.timers > maxViewTimers {
		return nil, 0, &crashError{cause: fmt.Sprintf("render: a view has at most %d timers and subscriptions", maxViewTimers)}
	}
	if err := renderer.checkTree(tree); err != nil {
		return nil, 0, &crashError{cause: "render: " + err.Error()}
	}
	session.mutex.Lock()
	session.revision++
	session.previous = session.handles
	session.handles = renderer.handles
	session.bindings = renderer.bindings
	session.loaders = renderer.loaders
	session.tree = tree
	for key := range session.rowHandles {
		if _, shown := renderer.loaders[key]; !shown {
			delete(session.rowHandles, key)
		}
	}
	session.schedule.Sync(tree, time.Now())
	// Keep one hub subscription across renders so topic events cannot fall
	// through a cancel-and-resubscribe gap. hub.mutex is a leaf lock.
	if !session.closed && !session.closing {
		session.subscriptions = renderer.subscriptions
		if len(renderer.subscriptions) > 0 && session.unsubscribe == nil {
			session.unsubscribe = inv.service.topics.subscribe(session.pluginID, session.providerID, func(event topicEvent) {
				inv.service.deliverViewEvent(session, event)
			})
		} else if len(renderer.subscriptions) == 0 && session.unsubscribe != nil {
			session.unsubscribe()
			session.unsubscribe = nil
		}
	}
	revision := session.revision
	sequence := session.nextRenderSequence()
	session.mutex.Unlock()
	inv.service.armViewTimer(session)
	return &ViewRender{Session: session.id, Revision: revision, Tree: tree, Effects: []ViewEffect{}}, sequence, nil
}

type viewSubscription struct {
	topic  string
	handle string
}

// deliverViewEvent runs matching subscription actions when a topic fires. A
// delivery while another action runs is skipped.
func (s *Service) deliverViewEvent(session *viewSession, event topicEvent) {
	session.mutex.Lock()
	if session.closed || session.closing {
		session.mutex.Unlock()
		return
	}
	var handles []string
	for _, subscription := range session.subscriptions {
		if subscription.topic == event.Topic {
			handles = append(handles, subscription.handle)
		}
	}
	session.mutex.Unlock()
	if len(handles) == 0 {
		return
	}
	var payload any
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return
	}
	s.background.Add(1)
	go func() {
		defer s.background.Done()
		for _, handle := range handles {
			session.mutex.Lock()
			action, _ := session.lookup(handle)
			session.mutex.Unlock()
			ctx, done := context.WithTimeout(s.backgroundContext(), session.actionTimeout(action.name))
			_, err := s.ViewEvent(ctx, session.login, session.id, 0, handle, nil, map[string]any{"payload": payload}, "")
			done()
			if err != nil && !errors.Is(err, ErrViewBusy) && !errors.Is(err, ErrViewStale) && !errors.Is(err, ErrViewSessionMissing) {
				s.getLogger().Warn("View subscription action fails", "plugin", session.pluginID, "event", event.Topic, "error", err.Error())
			}
		}
	}()
}

// renderText turns a string or message into display text.
func (inv *invocation) renderText(L *lua.LState, value lua.LValue, locale string) string {
	if typed, ok := messageFrom(value); ok {
		return inv.sb.translate(typed.key, typed.variables, locale)
	}
	return lualibString(L, value)
}

func lualibString(L *lua.LState, value lua.LValue) string {
	switch typed := value.(type) {
	case lua.LString:
		return string(typed)
	case *lua.LNilType:
		return ""
	}
	return value.String()
}

// treeRenderer turns one Lua tree into its wire form.
type treeRenderer struct {
	inv           *invocation
	L             *lua.LState
	locale        string
	slot          string
	state         *lua.LTable
	handles       map[string]viewAction
	reuseHandles  map[string]string
	bindings      map[string]viewBinding
	loaders       map[string]string
	subscriptions []viewSubscription
	nodes         int
	timers        int
}

var actionProps = map[string]bool{"on_click": true, "on_change": true, "on_select": true, "on_tick": true, "on_fire": true, "on_event": true, "on_complete": true, "on_close": true}

var knownWidgets = func() map[string]bool {
	known := map[string]bool{}
	for _, list := range [][]string{containerWidgets, leafWidgets, inputWidgets} {
		for _, kind := range list {
			known[kind] = true
		}
	}
	return known
}()

func canonicalActionKey(action viewAction) (string, bool) {
	encoded, err := json.Marshal(struct {
		Name      string         `json:"name"`
		Args      map[string]any `json:"args,omitempty"`
		Skippable bool           `json:"skippable,omitempty"`
	}{Name: action.name, Args: action.args, Skippable: action.skippable})
	if err != nil {
		return "", false
	}
	return string(encoded), true
}

func (renderer *treeRenderer) handle(value lua.LValue, skippable bool) (string, error) {
	action := viewAction{skippable: skippable}
	switch typed := value.(type) {
	case lua.LString:
		action.name = string(typed)
	case *lua.LTable:
		name, ok := typed.RawGetInt(1).(lua.LString)
		if !ok {
			return "", errors.New("an action table starts with the action name")
		}
		action.name = string(name)
		args := map[string]any{}
		var failure error
		typed.ForEach(func(key, item lua.LValue) {
			if text, ok := key.(lua.LString); ok {
				converted, err := luavalue.ToGo(item)
				if err != nil {
					failure = err
					return
				}
				args[string(text)] = converted
			}
		})
		if failure != nil {
			return "", failure
		}
		action.args = args
	default:
		return "", errors.New("an action is a name or { name, args... }")
	}
	definition := renderer.inv.sb.declared.views[renderer.inv.view.viewID]
	if definition == nil || definition.actions[action.name] == nil {
		return "", fmt.Errorf("the view declares no action %q", action.name)
	}
	if renderer.reuseHandles != nil {
		if key, ok := canonicalActionKey(action); ok {
			if id, exists := renderer.reuseHandles[key]; exists {
				renderer.handles[id] = action
				return id, nil
			}
			id := randomID("h")[:17]
			renderer.reuseHandles[key] = id
			renderer.handles[id] = action
			return id, nil
		}
	}
	id := randomID("h")[:17]
	renderer.handles[id] = action
	return id, nil
}

func (renderer *treeRenderer) value(value lua.LValue, depth int) (any, error) {
	switch typed := value.(type) {
	case *lua.LUserData:
		if message, ok := typed.Value.(*message); ok {
			return renderer.inv.sb.translate(message.key, message.variables, renderer.locale), nil
		}
		if reference, ok := typed.Value.(*viewReference); ok {
			return reference.id, nil
		}
		return nil, errors.New("a prop holds an unknown userdata")
	case *lua.LTable:
		if kind, ok := typed.RawGetString("type").(lua.LString); ok && knownWidgets[string(kind)] {
			return renderer.node(typed, depth+1)
		}
		if typed.Len() > 0 {
			items := make([]any, 0, typed.Len())
			for i := 1; i <= typed.Len(); i++ {
				item, err := renderer.value(typed.RawGetInt(i), depth+1)
				if err != nil {
					return nil, err
				}
				items = append(items, item)
			}
			return items, nil
		}
		object := map[string]any{}
		var failure error
		typed.ForEach(func(key, item lua.LValue) {
			if failure != nil {
				return
			}
			name, ok := key.(lua.LString)
			if !ok {
				return
			}
			if actionProps[string(name)] {
				handle, err := renderer.handle(item, false)
				if err != nil {
					failure = err
					return
				}
				object[string(name)] = handle
				return
			}
			converted, err := renderer.value(item, depth+1)
			if err != nil {
				failure = err
				return
			}
			object[string(name)] = converted
		})
		return object, failure
	}
	return luavalue.ToGo(value)
}

// menuItem renders one item of ui.menu: a node such as ui.divider, or
// { text, icon, on_click, tint, confirm } whose text may be the leading string.
func (renderer *treeRenderer) menuItem(value lua.LValue, depth int) (any, error) {
	table, ok := value.(*lua.LTable)
	if !ok {
		return nil, fmt.Errorf("a menu item must be a table, got a %s", value.Type().String())
	}
	if table.RawGetString("type") != lua.LNil {
		return renderer.node(table, depth+1)
	}
	if table.Len() > 1 {
		return nil, errors.New("a menu item takes one leading text")
	}
	item := map[string]any{}
	if leading := table.RawGetInt(1); leading != lua.LNil {
		text, err := renderer.value(leading, depth+1)
		if err != nil {
			return nil, err
		}
		item["text"] = text
	}
	var failure error
	table.ForEach(func(key, field lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok || failure != nil {
			return
		}
		if actionProps[string(name)] {
			handle, err := renderer.handle(field, false)
			if err != nil {
				failure = err
				return
			}
			item[string(name)] = handle
			return
		}
		converted, err := renderer.value(field, depth+1)
		if err != nil {
			failure = err
			return
		}
		item[string(name)] = converted
	})
	return item, failure
}

func (renderer *treeRenderer) node(value lua.LValue, depth int) (map[string]any, error) {
	if depth > maxViewDepth {
		return nil, fmt.Errorf("the tree is deeper than %d", maxViewDepth)
	}
	renderer.nodes++
	if renderer.nodes > maxViewNodes {
		return nil, fmt.Errorf("the tree has more than %d nodes", maxViewNodes)
	}
	table, ok := value.(*lua.LTable)
	if !ok {
		return nil, fmt.Errorf("a node must be a table, got a %s", value.Type().String())
	}
	kind, _ := table.RawGetString("type").(lua.LString)
	if !knownWidgets[string(kind)] {
		return nil, fmt.Errorf("unknown widget %q", string(kind))
	}
	node := map[string]any{}
	var failure error
	timer := kind == "interval" || kind == "timeout" || kind == "subscribe"
	table.ForEach(func(key, item lua.LValue) {
		if failure != nil {
			return
		}
		name, ok := key.(lua.LString)
		if !ok {
			return
		}
		switch {
		case name == "children":
			children, ok := item.(*lua.LTable)
			if !ok {
				failure = errors.New("children must be an array")
				return
			}
			list := make([]any, 0, children.Len())
			for i := 1; i <= children.Len(); i++ {
				child := children.RawGetInt(i)
				if kind == "menu" {
					converted, err := renderer.menuItem(child, depth)
					if err != nil {
						failure = err
						return
					}
					list = append(list, converted)
					continue
				}
				converted, err := renderer.node(child, depth+1)
				if err != nil {
					failure = err
					return
				}
				list = append(list, converted)
			}
			node["children"] = list
		case actionProps[string(name)]:
			handle, err := renderer.handle(item, kind == "interval" || kind == "subscribe")
			if err != nil {
				failure = err
				return
			}
			node[string(name)] = handle
		case name == "rows" && kind != "" && (kind == "table" || kind == "list"):
			if loader, ok := item.(lua.LString); ok {
				key, _ := table.RawGetString("key").(lua.LString)
				if key == "" {
					failure = errors.New("a table with a loader needs a key")
					return
				}
				definition := renderer.inv.sb.declared.views[renderer.inv.view.viewID]
				if definition == nil || definition.data[string(loader)] == nil {
					failure = fmt.Errorf("the view declares no data loader %q", string(loader))
					return
				}
				renderer.loaders[string(key)] = string(loader)
				node["loader"] = true
				return
			}
			converted, err := renderer.value(item, depth)
			if err != nil {
				failure = err
				return
			}
			node["rows"] = converted
		default:
			converted, err := renderer.value(item, depth)
			if err != nil {
				failure = err
				return
			}
			node[string(name)] = converted
		}
	})
	if failure != nil {
		return nil, failure
	}
	if timer {
		renderer.timers++
		if kind == "subscribe" {
			topic, _ := node["topic"].(string)
			handle, _ := node["on_event"].(string)
			if topic == "" || handle == "" {
				return nil, errors.New("ui.subscribe needs topic and on_event")
			}
			renderer.subscriptions = append(renderer.subscriptions, viewSubscription{topic: topic, handle: handle})
		}
		if kind == "interval" {
			every, err := luavalue.DurationValue(table.RawGetString("every"))
			if err != nil || every < time.Second {
				return nil, errors.New("ui.interval needs every of at least 1s")
			}
			node["every_ms"] = every.Milliseconds()
		}
		if kind == "timeout" {
			if after := table.RawGetString("after"); after != lua.LNil {
				wait, err := luavalue.DurationValue(after)
				if err != nil {
					return nil, errors.New("ui.timeout after must be a duration")
				}
				node["after_ms"] = wait.Milliseconds()
			}
		}
	}
	var upload *uploadBinding
	if kind == "upload" {
		// Always parse upload nodes so authorization is stripped and invalid
		// targets fail even when bind is missing.
		var err error
		upload, err = readUploadBinding(node, renderer)
		if err != nil {
			return nil, err
		}
	}
	if bind, ok := node["bind"].(string); ok && bind != "" {
		binding := viewBinding{kind: string(kind), secret: kind == "secret", maxLength: maxBoundText}
		if length, ok := node["max_length"].(float64); ok && length > 0 && length <= 1<<20 {
			binding.maxLength = int(length)
		}
		if minimum, ok := node["min"].(float64); ok {
			binding.min = &minimum
		}
		if maximum, ok := node["max"].(float64); ok {
			binding.max = &maximum
		}
		if options, ok := node["options"].([]any); ok {
			binding.options = optionValues(options)
		}
		if kind == "file" {
			binding.maxSize = maxBoundFile
			if size, ok := node["max_size"].(string); ok {
				if parsed, err := luavalue.ParseSize(size); err == nil && parsed < maxBoundFile {
					binding.maxSize = parsed
				}
			}
		}
		if kind == "upload" {
			binding.upload = upload
			binding.maxSize = uploadMaxSize(node)
		}
		renderer.bindings[bind] = binding
		if !binding.secret {
			if current := getPath(renderer.state, bind); current != lua.LNil {
				converted, err := luavalue.ToGo(current)
				if err == nil {
					node["value"] = converted
				}
			}
		}
		if kind == "tabs" {
			delete(node, "value")
			if current := getPath(renderer.state, bind); current != lua.LNil {
				node["value"] = lualibString(renderer.L, current)
			}
		}
	}
	if err := renderer.checkNode(node); err != nil {
		return nil, err
	}
	return node, nil
}

func (renderer *treeRenderer) checkNode(node map[string]any) error {
	kind, _ := node["type"].(string)
	if kind == "button" {
		icon, _ := node["icon"].(string)
		text, _ := node["text"].(string)
		tooltip, _ := node["tooltip"].(string)
		if icon != "" && strings.TrimSpace(text) == "" && strings.TrimSpace(tooltip) == "" {
			return errors.New("an icon-only button needs a tooltip or text")
		}
	}
	if kind == "modal" {
		title, _ := node["title"].(string)
		if title == "" {
			return errors.New("ui.modal needs a title")
		}
		if _, ok := node["on_close"].(string); !ok {
			return errors.New("ui.modal needs on_close")
		}
		if size, ok := node["size"].(string); ok && size != "" && size != "sm" && size != "md" && size != "lg" && size != "xl" {
			return errors.New("ui.modal size must be sm, md, lg or xl")
		}
		if raw, exists := node["stepper"]; exists && raw != nil {
			stepper, ok := raw.(map[string]any)
			if !ok {
				return errors.New("ui.modal stepper must be a table")
			}
			labels, ok := stepper["labels"].([]any)
			if !ok || len(labels) == 0 {
				return errors.New("ui.modal stepper needs non-empty labels")
			}
			for _, label := range labels {
				text, ok := label.(string)
				if !ok || text == "" {
					return errors.New("ui.modal stepper labels must be non-empty strings")
				}
			}
			current, ok := stepper["current"].(float64)
			if !ok || current != float64(int(current)) || int(current) < 1 || int(current) > len(labels) {
				return errors.New("ui.modal stepper current must be a valid step index")
			}
		}
	}
	if kind == "upload" {
		if style, ok := node["style"].(string); ok && style != "" && style != "button" && style != "dropzone" {
			return errors.New("ui.upload style must be button or dropzone")
		}
	}
	if kind == "header" {
		title, _ := node["title"].(string)
		if title == "" {
			return errors.New("ui.header needs a title")
		}
	}
	return nil
}

func (renderer *treeRenderer) checkTree(tree []any) error {
	modals, headers := 0, 0
	var walk func([]any)
	walk = func(nodes []any) {
		for _, item := range nodes {
			node, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch node["type"] {
			case "modal":
				modals++
			case "header":
				headers++
			}
			if children, ok := node["children"].([]any); ok {
				walk(children)
			}
			if actions, ok := node["actions"].([]any); ok {
				walk(actions)
			}
		}
	}
	walk(tree)
	if modals > 1 {
		return errors.New("a view has at most one ui.modal")
	}
	if headers > 1 {
		return errors.New("a view has at most one ui.header")
	}
	if modals > 0 && renderer.slot == SlotCredential {
		return errors.New("a credential view cannot open ui.modal")
	}
	if headers > 0 && renderer.slot != SlotSettingsPage && renderer.slot != SlotPluginPage {
		return errors.New("ui.header belongs on a plugin page")
	}
	return nil
}

func settingsPageOf(provider *ProviderDescriptor, id string) (SettingsPageDescriptor, error) {
	if provider == nil || provider.Settings == nil {
		return SettingsPageDescriptor{}, ErrViewSlot
	}
	for _, page := range provider.Settings.Pages {
		if page.ID == id {
			return page, nil
		}
	}
	return SettingsPageDescriptor{}, ErrViewSlot
}

func settingsPageParams(page SettingsPageDescriptor, given map[string]string) (map[string]string, error) {
	params := map[string]string{}
	if given == nil {
		given = map[string]string{}
	}
	if len(given) != len(page.Params) {
		return nil, fmt.Errorf("settings page %q needs params %v: %w", page.ID, page.Params, ErrViewSlot)
	}
	for _, name := range page.Params {
		value, ok := given[name]
		if !ok || value == "" {
			return nil, fmt.Errorf("settings page %q needs param %q: %w", page.ID, name, ErrViewSlot)
		}
		params[name] = value
	}
	return params, nil
}

func (inv *invocation) checkOpenPage(session *viewSession, id string, params map[string]string) error {
	pluginRecord, err := inv.service.GetSQLite(inv.ctx, session.pluginID)
	if err != nil {
		return err
	}
	switch session.slot {
	case SlotSettings, SlotSettingsPage:
		page, err := settingsPageOf(pluginRecord.Provider(session.providerKey), id)
		if err != nil {
			return fmt.Errorf("unknown page %q", id)
		}
		if _, err := settingsPageParams(page, params); err != nil {
			return err
		}
		return nil
	case SlotPluginPage:
		for _, page := range pluginRecord.Descriptor.Pages {
			if page.ID == id {
				if len(params) > 0 {
					return fmt.Errorf("plugin page %q takes no params", id)
				}
				return nil
			}
		}
		return fmt.Errorf("unknown page %q", id)
	default:
		return errors.New("this slot cannot open a page")
	}
}

// optionValues reads the values of { value, label } pairs or strings.
func optionValues(options []any) []any {
	values := make([]any, 0, len(options))
	for _, option := range options {
		switch typed := option.(type) {
		case []any:
			if len(typed) > 0 {
				values = append(values, typed[0])
			}
		case map[string]any:
			values = append(values, typed["value"])
		default:
			values = append(values, typed)
		}
	}
	return values
}

func getPath(state *lua.LTable, path string) lua.LValue {
	if state == nil {
		return lua.LNil
	}
	current := lua.LValue(state)
	for _, part := range strings.Split(path, ".") {
		table, ok := current.(*lua.LTable)
		if !ok {
			return lua.LNil
		}
		current = table.RawGetString(part)
	}
	return current
}

func setPath(L *lua.LState, state *lua.LTable, path string, value any) {
	if state == nil {
		return
	}
	parts := strings.Split(path, ".")
	current := state
	for _, part := range parts[:len(parts)-1] {
		next, ok := current.RawGetString(part).(*lua.LTable)
		if !ok {
			next = L.NewTable()
			current.RawSetString(part, next)
		}
		current = next
	}
	current.RawSetString(parts[len(parts)-1], luavalue.FromGo(L, value))
}

// coerceValues checks bound values against the bindings of the last
// render. Any other path rejects the event.
func coerceValues(bindings map[string]viewBinding, values map[string]any) (map[string]any, error) {
	result := map[string]any{}
	for path, value := range values {
		binding, ok := bindings[path]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrViewRejected, path)
		}
		coerced, err := coerceValue(binding, value)
		if err != nil {
			return nil, fmt.Errorf("%w: %q %s", ErrViewRejected, path, err.Error())
		}
		result[path] = coerced
	}
	return result, nil
}

func coerceValue(binding viewBinding, value any) (any, error) {
	switch binding.kind {
	case "switch", "checkbox":
		flag, ok := value.(bool)
		if !ok {
			return nil, errors.New("must be a boolean")
		}
		return flag, nil
	case "number", "slider":
		number, ok := value.(float64)
		if !ok {
			return nil, errors.New("must be a number")
		}
		if (binding.min != nil && number < *binding.min) || (binding.max != nil && number > *binding.max) {
			return nil, errors.New("is out of range")
		}
		return number, nil
	case "select", "segmented", "radio":
		if !slices.ContainsFunc(binding.options, func(option any) bool { return option == value }) {
			return nil, errors.New("is not one of the options")
		}
		return value, nil
	case "multiselect":
		list, ok := value.([]any)
		if !ok {
			return nil, errors.New("must be an array")
		}
		for _, item := range list {
			if !slices.ContainsFunc(binding.options, func(option any) bool { return option == item }) {
				return nil, errors.New("holds a value that is not an option")
			}
		}
		if binding.max != nil && float64(len(list)) > *binding.max {
			return nil, errors.New("holds too many values")
		}
		return list, nil
	case "file":
		object, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("must be { name, type, data }")
		}
		data, _ := object["data"].(string)
		if int64(len(data)) > binding.maxSize*4/3+4 {
			return nil, errors.New("is larger than max_size")
		}
		return object, nil
	case "upload":
		return nil, errors.New("uploads travel on the upload route, not in view events")
	case "date":
		switch value.(type) {
		case string, float64:
			return value, nil
		}
		return nil, errors.New("must be a date")
	case "tabs":
		text, ok := value.(string)
		if !ok {
			return nil, errors.New("must be a tab title")
		}
		return text, nil
	default:
		text, ok := value.(string)
		if !ok {
			return nil, errors.New("must be text")
		}
		if len(text) > binding.maxLength {
			return nil, errors.New("is longer than max_length")
		}
		return text, nil
	}
}

// loadRows calls a data loader and renders its window.
func (inv *invocation) loadRows(view *lua.LTable, loader string, query ViewQuery) (*ViewRows, error) {
	definition := inv.sb.declared.views[inv.view.viewID]
	if definition == nil || definition.data[loader] == nil {
		return nil, fmt.Errorf("the view declares no data loader %q", loader)
	}
	queryValue := map[string]any{"offset": float64(query.Offset), "limit": float64(query.Limit)}
	if query.Sort != "" {
		queryValue["sort"] = query.Sort
	}
	if query.Direction != "" {
		queryValue["direction"] = query.Direction
	}
	if query.Search != "" {
		queryValue["search"] = query.Search
	}
	results, err := inv.callFunction(definition.data[loader], 1, view, inv.ctxValue(), inv.push(queryValue))
	if err != nil {
		return nil, err
	}
	options := luavalue.CheckOptions(inv.sb.L, results[0], "data loader "+loader, "total", "rows")
	rows := options.TableField("rows")
	renderer := &treeRenderer{inv: inv, L: inv.sb.L, locale: inv.view.locale, handles: map[string]viewAction{}, bindings: map[string]viewBinding{}, loaders: map[string]string{}}
	result := &ViewRows{Total: int(options.Int64("total", 0, 0, min(int64(1<<40), int64(math.MaxInt)))), Rows: []any{}}
	if rows != nil {
		if rows.Len() > maxLoaderWindow {
			return nil, &crashError{cause: fmt.Sprintf("data loader %s returns more than %d rows", loader, maxLoaderWindow)}
		}
		for i := 1; i <= rows.Len(); i++ {
			row, err := renderer.value(rows.RawGetInt(i), 1)
			if err != nil {
				return nil, &crashError{cause: "data loader " + loader + ": " + err.Error()}
			}
			result.Rows = append(result.Rows, row)
		}
	}
	session := inv.view
	session.mutex.Lock()
	if len(renderer.handles) > 0 {
		if session.rowHandles == nil {
			session.rowHandles = map[string][]map[string]viewAction{}
		}
		windows := append(session.rowHandles[query.Key], renderer.handles)
		if len(windows) > maxRowWindows {
			windows = windows[len(windows)-maxRowWindows:]
		}
		session.rowHandles[query.Key] = windows
	}
	session.mutex.Unlock()
	return result, nil
}
