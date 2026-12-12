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
	exhausted  map[string]bool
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
		pluginType: pluginType,
		report:     r,
		client:     client,
		budget:     budget,
		byEndpoint: map[string][]string{},
		exhausted:  map[string]bool{},
		timedOut:   map[string]bool{},
		proven:     map[string]string{},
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
		for _, endpoint := range endpoints {
			if view.serves(endpoint) {
				pool.byEndpoint[endpoint] = append(pool.byEndpoint[endpoint], fullID)
			}
		}
		if view.serves("chat/completions") {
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
	return p.execute(target, capability, statusPass, check)
}

func (p *modelPool) runExpectedReject(target, capability string, check func(model string) error) string {
	return p.execute(target, capability, statusExpectedReject, check)
}

func (p *modelPool) execute(target, capability, okStatus string, check func(model string) error) string {
	candidates := p.candidatesFor(capability)
	if len(candidates) == 0 {
		reason := "no available model serves " + capability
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
	p.run(target, capability, check)
}
