package main

import (
	"fmt"
	"slices"
	"time"
)

type modelPool struct {
	pluginType string
	report     *report
	client     *httpClient
	budget     time.Duration
	byEndpoint map[string][]string
	vision     []string
	tools      []string
	// nonStreaming holds chat models whose card says they cannot stream:
	// stream checks pass them over. messageCaps holds chat models whose card
	// caps the messages of a request. The general chat checks send system
	// prompts and history, so capped models only run the check of the cap.
	nonStreaming []string
	messageCaps  map[string]int64
	exhausted    map[string]bool
	// timedOut holds models that used up a scenario budget. Their later
	// checks skip at once, so one hanging model cannot hold up the run.
	timedOut map[string]bool
	// timeouts counts timed out checks. Models of one provider often share an
	// account or page, so after maxProviderTimeouts the whole provider stops.
	timeouts int
	proven   map[string]string
}

func newModelPool(pluginType, providerID string, models []modelView, r *report, client *httpClient, budget time.Duration) *modelPool {
	pool := &modelPool{
		pluginType:  pluginType,
		report:      r,
		client:      client,
		budget:      budget,
		byEndpoint:  map[string][]string{},
		messageCaps: map[string]int64{},
		exhausted:   map[string]bool{},
		timedOut:    map[string]bool{},
		proven:      map[string]string{},
	}
	endpoints := []string{
		"chat/completions", "audio/transcriptions", "audio/speech",
		"images/generations", "embeddings", "videos", "moderations",
	}
	for _, view := range models {
		if view.Disabled {
			continue
		}
		fullID := providerID + "/" + view.Name
		chat := view.serves("chat/completions")
		capped := chat && view.MaxMessages > 0
		if capped {
			pool.messageCaps[fullID] = view.MaxMessages
		}
		if chat && view.Streaming != nil && !*view.Streaming {
			pool.nonStreaming = append(pool.nonStreaming, fullID)
		}
		for _, endpoint := range endpoints {
			if endpoint == "chat/completions" && capped {
				continue
			}
			if view.serves(endpoint) {
				pool.byEndpoint[endpoint] = append(pool.byEndpoint[endpoint], fullID)
			}
		}
		if chat && !capped {
			if slices.Contains(view.Capabilities, "vision") || slices.Contains(view.InputModalities, "image") {
				pool.vision = append(pool.vision, fullID)
			}
			if slices.Contains(view.Capabilities, "tools") {
				pool.tools = append(pool.tools, fullID)
			}
		}
	}
	return pool
}

// modelsFor lists every model that can run a capability, usable or not.
func (p *modelPool) modelsFor(capability string) []string {
	var raw []string
	switch capability {
	// Only models that take images or tools: a model without them rejects
	// the request by design, which says nothing about the router.
	case "vision":
		raw = p.vision
	case "tools":
		raw = p.tools
	case "non-streaming chat":
		raw = p.nonStreaming
	case "capped chat":
		for model := range p.messageCaps {
			raw = append(raw, model)
		}
		slices.Sort(raw)
	case "moderations":
		if len(p.byEndpoint["moderations"]) > 0 {
			raw = p.byEndpoint["moderations"]
		} else {
			raw = p.byEndpoint["chat/completions"]
		}
	default:
		raw = p.byEndpoint[capability]
	}
	return raw
}

// maxProviderTimeouts is how many timed out checks stop a provider.
const maxProviderTimeouts = 2

// usable reports whether a model may still run checks.
func (p *modelPool) usable(model string) bool {
	return p.timeouts < maxProviderTimeouts && !p.exhausted[model] && !p.timedOut[model]
}

func (p *modelPool) candidatesFor(capability string) []string {
	raw := p.modelsFor(capability)
	var ordered []string
	if preferred := p.proven[capability]; preferred != "" && p.usable(preferred) && slices.Contains(raw, preferred) {
		ordered = append(ordered, preferred)
	}
	for _, candidate := range raw {
		if candidate != p.proven[capability] && p.usable(candidate) {
			ordered = append(ordered, candidate)
		}
	}
	return ordered
}

// markTimedOut records a check that used up its budget on model.
func (p *modelPool) markTimedOut(model string) {
	p.timedOut[model] = true
	p.timeouts++
}

func (p *modelPool) run(target, capability string, check func(model string) error) string {
	return p.execute(target, capability, statusPass, false, check)
}

func (p *modelPool) runExpectedReject(target, capability string, check func(model string) error) string {
	return p.execute(target, capability, statusExpectedReject, false, check)
}

func (p *modelPool) execute(target, capability, okStatus string, stream bool, check func(model string) error) string {
	candidates := p.candidatesFor(capability)
	served := capability
	if stream {
		candidates = slices.DeleteFunc(candidates, func(model string) bool { return slices.Contains(p.nonStreaming, model) })
		served += " streams"
	}
	if len(candidates) == 0 {
		reason := "no available model serves " + served
		if p.timeouts >= maxProviderTimeouts {
			reason = fmt.Sprintf("provider stopped after %d timed out checks", p.timeouts)
		}
		for _, model := range p.modelsFor(capability) {
			if p.timeouts >= maxProviderTimeouts {
				break
			}
			if p.timedOut[model] {
				reason = model + " timed out in an earlier check"
				break
			}
		}
		p.report.add(p.pluginType, "-", target, statusSkip, reason, 0)
		return ""
	}
	// One budget covers the whole scenario: every candidate model and every
	// retry. A scenario that outlives it fails instead of holding up the run.
	deadline := p.client.startBudget(p.budget)
	defer p.client.endBudget()
	reason := "no models to try"
	lastTried := ""
	for _, model := range candidates {
		start := time.Now()
		if !start.Before(deadline) {
			p.markTimedOut(lastTried)
			p.report.add(p.pluginType, lastTried, target, statusFail, fmt.Sprintf("timed out: the scenario used its %s budget (%s)", p.budget, reason), time.Since(start))
			return ""
		}
		lastTried = model
		skipReason, err := classifyRetryEmpty(deadline, func() error { return check(model) })
		if err != nil {
			if !time.Now().Before(deadline) {
				p.markTimedOut(model)
				err = fmt.Errorf("timed out: the scenario used its %s budget: %w", p.budget, err)
			}
			p.report.add(p.pluginType, model, target, statusFail, err.Error(), time.Since(start))
			return ""
		}
		if skipReason != "" {
			if isExhaustedCode(skipReason) {
				p.exhausted[model] = true
			}
			reason = skipReason + " on " + model
			continue
		}
		p.proven[capability] = model
		p.report.add(p.pluginType, model, target, okStatus, "", time.Since(start))
		return model
	}
	p.report.add(p.pluginType, "-", target, statusSkip, reason, 0)
	return ""
}

func (p *modelPool) runStream(target, baseTarget, capability string, check func(model string) error) {
	if reason, skipped := p.report.skipReason(p.pluginType, baseTarget); skipped {
		p.report.add(p.pluginType, "-", target, statusSkip, "unary skipped: "+reason, 0)
		return
	}
	p.execute(target, capability, statusPass, true, check)
}

// messageCap returns the message cap of a capped chat model, 0 when none.
func (p *modelPool) messageCap(model string) int64 {
	return p.messageCaps[model]
}
