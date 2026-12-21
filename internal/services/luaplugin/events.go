package luaplugin

import (
	"sync"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// Event limits.
const (
	maxTopicBytes   = 64
	maxEventPayload = 16 << 10
)

// Router topics.
const (
	TopicCredentials = "credentials"
	TopicModels      = "models"
	TopicSettings    = "settings"
	TopicMeters      = "meters"
	TopicDocker      = "docker"
)

// topicEvent is one published event. Payload is encoded JSON.
type topicEvent struct {
	PluginID   string
	ProviderID string
	Topic      string
	Payload    []byte
}

// topicHub delivers events to the view sessions that subscribe. Topics are
// scoped per plugin and per provider: a subscriber with a provider sees the
// events of that provider and the plugin-wide ones.
type topicHub struct {
	mutex       sync.Mutex
	next        int
	subscribers map[int]topicSubscriber
}

type topicSubscriber struct {
	pluginID   string
	providerID string
	deliver    func(event topicEvent)
}

func newTopicHub() *topicHub {
	return &topicHub{subscribers: map[int]topicSubscriber{}}
}

// subscribe registers deliver and returns the cancel function. deliver must
// not block.
func (hub *topicHub) subscribe(pluginID, providerID string, deliver func(event topicEvent)) func() {
	hub.mutex.Lock()
	defer hub.mutex.Unlock()
	hub.next++
	id := hub.next
	hub.subscribers[id] = topicSubscriber{pluginID: pluginID, providerID: providerID, deliver: deliver}
	return func() {
		hub.mutex.Lock()
		delete(hub.subscribers, id)
		hub.mutex.Unlock()
	}
}

func (hub *topicHub) publish(event topicEvent) {
	hub.mutex.Lock()
	targets := make([]func(topicEvent), 0)
	for _, subscriber := range hub.subscribers {
		if subscriber.pluginID != event.PluginID {
			continue
		}
		if event.ProviderID != "" && subscriber.providerID != "" && subscriber.providerID != event.ProviderID {
			continue
		}
		targets = append(targets, subscriber.deliver)
	}
	hub.mutex.Unlock()
	for _, deliver := range targets {
		deliver(event)
	}
}

// Publish sends a router event to the views of a provider's plugin.
func (s *Service) Publish(typeKey, providerID, topic string, payload []byte) {
	record, err := s.Lookup(typeKey)
	if err != nil {
		return
	}
	if payload == nil {
		payload = []byte("{}")
	}
	s.topics.publish(topicEvent{PluginID: record.ID, ProviderID: providerID, Topic: topic, Payload: payload})
}

// eventsValue builds ctx.events.
func (inv *invocation) eventsValue() lua.LValue {
	L := inv.sb.L
	table := L.NewTable()
	table.RawSetString("publish", L.NewFunction(func(L *lua.LState) int {
		topic := L.CheckString(2)
		if topic == "" || len(topic) > maxTopicBytes {
			L.ArgError(2, "a topic must be 1 to 64 bytes")
		}
		payload := []byte("{}")
		if value := L.Get(3); value != lua.LNil {
			encoded, err := luavalue.Encode(value, luavalue.EncodeOptions{})
			if err != nil {
				L.ArgError(3, "the payload is not JSON-compatible: "+err.Error())
			}
			payload = encoded
		}
		if len(payload) > maxEventPayload {
			L.ArgError(3, "the payload is larger than 16 KiB")
		}
		inv.service.topics.publish(topicEvent{PluginID: inv.record.ID, ProviderID: inv.providerID(), Topic: topic, Payload: payload})
		return 0
	}))
	return luavalue.Freeze(L, table, "ctx.events")
}

var statusTints = map[string]bool{"neutral": true, "info": true, "success": true, "warning": true, "danger": true}

const maxStatusText = pluginspec.StatusTextBytes

// readStatus reads a { text, tint, detail } table, or nil to clear.
func (sb *sandbox) readStatus(L *lua.LState, value lua.LValue, caller string) *Status {
	if value == lua.LNil {
		return nil
	}
	options := luavalue.CheckOptions(L, value, caller, "text", "tint", "detail")
	status := &Status{Tint: options.String("tint", "neutral"), Detail: options.String("detail", "")}
	if !statusTints[status.Tint] {
		options.Fail("tint", "must be neutral, info, success, warning or danger")
	}
	status.Text = sb.readText(L, options.Get("text"), caller+": text", true)
	if len(status.Text.Plain) > maxStatusText {
		options.Fail("text", "is longer than 200 bytes")
	}
	if len(status.Detail) > maxStatusText {
		options.Fail("detail", "is longer than 200 bytes")
	}
	return status
}

// luaProviderStatus serves ctx:status.
func (inv *invocation) luaProviderStatus(L *lua.LState) int {
	status := inv.sb.readStatus(L, L.Get(2), "ctx:status")
	_, _, providers, _ := inv.service.wiring()
	if providers == nil || inv.instance == nil {
		L.RaiseError("ctx:status: the provider directory is not available")
	}
	if err := providers.SetStatus(inv.ctx, inv.instance.ID, status); err != nil {
		if inv.ctx.Err() != nil {
			luaerror.Raise(L, luaerror.Cancelled())
		}
		L.RaiseError("ctx:status: %s", err.Error())
	}
	return 0
}
