package main

import (
	"slices"
	"time"
)

type modelPool struct {
	pluginType string
	report     *report
	byEndpoint map[string][]string
	vision     []string
	tools      []string
	exhausted  map[string]bool
	proven     map[string]string
}

func newModelPool(pluginType, providerID string, models []modelView, r *report) *modelPool {
	pool := &modelPool{
		pluginType: pluginType,
		report:     r,
		byEndpoint: map[string][]string{},
		exhausted:  map[string]bool{},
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
			if slices.Contains(view.Capabilities, "vision") {
				pool.vision = append(pool.vision, fullID)
			}
			if slices.Contains(view.Capabilities, "tools") {
				pool.tools = append(pool.tools, fullID)
			}
		}
	}
	return pool
}

func (p *modelPool) candidatesFor(capability string) []string {
	var raw []string
	switch capability {
	case "vision":
		if len(p.vision) > 0 {
			raw = p.vision
		} else {
			raw = p.byEndpoint["chat/completions"]
		}
	case "tools":
		if len(p.tools) > 0 {
			raw = p.tools
		} else {
			raw = p.byEndpoint["chat/completions"]
		}
	case "moderations":
		if len(p.byEndpoint["moderations"]) > 0 {
			raw = p.byEndpoint["moderations"]
		} else {
			raw = p.byEndpoint["chat/completions"]
		}
	default:
		raw = p.byEndpoint[capability]
	}

	var ordered []string
	if preferred := p.proven[capability]; preferred != "" && !p.exhausted[preferred] && slices.Contains(raw, preferred) {
		ordered = append(ordered, preferred)
	}
	for _, candidate := range raw {
		if candidate != p.proven[capability] && !p.exhausted[candidate] {
			ordered = append(ordered, candidate)
		}
	}
	return ordered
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
		p.report.add(p.pluginType, "-", target, statusSkip, "no available model serves "+capability, 0)
		return ""
	}
	reason := "no models to try"
	for _, model := range candidates {
		start := time.Now()
		skipReason, err := classifyRetryEmpty(func() error { return check(model) })
		if err != nil {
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
