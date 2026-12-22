package provider

import (
	"context"
	"errors"
	"slices"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// AllowOverageKey is the provider config switch that lets a plan charge for
// use beyond its limits. It is off by default.
const AllowOverageKey = "allow_overage"

// Meters returns the meters a provider declares. Providers without an enabled
// plugin have none. Without the overage switch the meters carry no overage, so they
// stop routing at their limit.
func (s *GormService) Meters(ctx context.Context, providerID string) ([]luaplugin.MeterDescriptor, error) {
	instance, err := s.Get(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if _, builtIn := s.GoAdapterFor(instance.TypeKey); builtIn || s.luaService == nil {
		return nil, nil
	}
	_, descriptor, err := s.luaService.ProviderDescriptor(instance.TypeKey)
	if errors.Is(err, luaplugin.ErrPluginDisabled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if allowed, _ := instance.Config[AllowOverageKey].(bool); allowed {
		return descriptor.Meters, nil
	}
	declared := slices.Clone(descriptor.Meters)
	for index := range declared {
		declared[index].Overage = nil
	}
	return declared, nil
}
