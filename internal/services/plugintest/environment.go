package plugintest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/exchangerates"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/meters"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
)

// databaseNames are the three database files of one case.
var databaseNames = [3]string{"plugin-test.sqlite3", "plugin-test.cache.sqlite3", "plugin-test.events.sqlite3"}

// databaseTemplate holds the files of one migrated, empty database set.
// Each case starts from a copy, which is faster than migrating again.
type databaseTemplate struct {
	files [3][]byte
}

func newDatabaseTemplate(ctx context.Context, directory string) (*databaseTemplate, error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	paths := databasePaths(directory)
	database, err := db.OpenSQLite(ctx, paths[0], paths[1], paths[2])
	if err != nil {
		return nil, fmt.Errorf("prepare the test database: %w", err)
	}
	if err := database.Close(); err != nil {
		return nil, fmt.Errorf("close the test database: %w", err)
	}
	template := &databaseTemplate{}
	for index, path := range paths {
		contents, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		template.files[index] = contents
	}
	return template, nil
}

func databasePaths(directory string) [3]string {
	var paths [3]string
	for index, name := range databaseNames {
		paths[index] = filepath.Join(directory, name)
	}
	return paths
}

// environment is the router of one case: real plugin, provider,
// credential and meter services over a fresh database, with mocked HTTP
// and a frozen clock.
type environment struct {
	ctx         context.Context
	directory   string
	database    *db.Database
	runtime     *luaplugin.Service
	providers   *provider.GormService
	credentials *credential.GormService
	store       *credential.RuntimeStore
	meters      *meters.Service
	clock       *frozenClock
	http        *mockHTTP
	docker      *fakeDocker
	plugin      *luaplugin.PluginRecord

	instances map[string]*models.ProviderInstance
	settings  map[string]map[string]any
	switches  map[string]map[string]any
	// fixtures maps test credential ids to stored ids, and names back.
	fixtures map[string]string
	names    map[string]string
	record   *luaplugin.ReplyRecord
	views    []*viewDriver
}

func newEnvironment(ctx context.Context, directory string, template *databaseTemplate, options Options, clock *frozenClock) (*environment, error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	paths := databasePaths(directory)
	for index, path := range paths {
		if err := os.WriteFile(path, template.files[index], 0o600); err != nil {
			return nil, err
		}
	}
	database, err := db.OpenSQLite(ctx, paths[0], paths[1], paths[2])
	if err != nil {
		return nil, fmt.Errorf("open the test database: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runtime, err := luaplugin.New(database, logger)
	if err != nil {
		_ = database.Release()
		return nil, err
	}
	httpMock := &mockHTTP{}
	env := &environment{
		ctx: ctx, directory: directory, database: database, runtime: runtime, clock: clock, http: httpMock,
		docker:    newFakeDocker(httpMock, clock),
		instances: map[string]*models.ProviderInstance{}, settings: map[string]map[string]any{},
		switches: map[string]map[string]any{}, fixtures: map[string]string{}, names: map[string]string{},
	}
	runtime.SetClock(clock)
	runtime.SetMockTransport(env.http)
	runtime.SetDocker(env.docker)
	env.providers = provider.NewGorm(database)
	env.providers.SetLogger(logger)
	env.providers.SetLuaService(runtime)
	runtime.SetOnTypesRemoved(env.providers.DeleteByTypes)
	runtime.SetProvidersEnabled(env.providers.AnyEnabled)
	env.credentials = credential.NewGorm(database, env.providers)
	env.credentials.SetLogger(logger)
	env.store = env.credentials.RuntimeStore()
	env.meters = meters.New(database, func(ctx context.Context, providerID string) ([]luaplugin.MeterDescriptor, error) {
		instance, err := env.providers.Get(ctx, providerID)
		if err != nil {
			return nil, err
		}
		_, descriptor, err := runtime.ProviderDescriptor(instance.TypeKey)
		if err != nil {
			return nil, err
		}
		return descriptor.Meters, nil
		// Never loaded: rates of the day would change test results.
	}, exchangerates.New(database), logger)
	env.meters.SetClock(clock.Now)
	if err := env.meters.Load(ctx); err != nil {
		env.close()
		return nil, err
	}
	runtime.SetUsageRecorder(env.meters)
	env.plugin, err = runtime.Install(ctx, luaplugin.InstallRequest{Source: options.Source, Libraries: options.Libraries, Origin: luaplugin.PluginOrigin{Manual: true}})
	if err != nil {
		env.close()
		return nil, fmt.Errorf("install: %w", err)
	}
	return env, nil
}

func (env *environment) close() {
	for _, view := range env.views {
		view.close()
	}
	env.runtime.Close()
	_ = env.database.Release()
}

// providerKey resolves the provider key a call names. An empty key is the
// plugin's only provider.
func (env *environment) providerKey(key string) (string, error) {
	keys := env.plugin.TypeKeys()
	if key == "" {
		if len(keys) != 1 {
			return "", fmt.Errorf("the plugin has %d providers: name one", len(keys))
		}
		return keys[0], nil
	}
	for _, candidate := range keys {
		if candidate == key {
			return key, nil
		}
	}
	return "", fmt.Errorf("the plugin has no provider %q", key)
}

func (env *environment) config(key string) map[string]any {
	config := map[string]any{}
	for name, value := range env.switches[key] {
		config[name] = value
	}
	settings := map[string]any{}
	for name, value := range env.settings[key] {
		settings[name] = value
	}
	config["settings"] = settings
	return config
}

// instance returns the provider of a key, created on first use.
func (env *environment) instance(key string) (*models.ProviderInstance, error) {
	key, err := env.providerKey(key)
	if err != nil {
		return nil, err
	}
	if instance, ok := env.instances[key]; ok {
		return instance, nil
	}
	instance, err := env.providers.Create(env.ctx, provider.CreateOptions{Name: key, TypeKey: key, Config: env.config(key)})
	if err != nil {
		return nil, fmt.Errorf("create provider %s: %w", key, err)
	}
	env.instances[key] = instance
	return instance, nil
}

// reconfigure saves settings and switches of a provider that exists.
func (env *environment) reconfigure(key string) error {
	instance, ok := env.instances[key]
	if !ok {
		return nil
	}
	updated, err := env.providers.Update(env.ctx, instance.ID, provider.UpdateOptions{Name: instance.Name, Config: env.config(key)})
	if err != nil {
		return fmt.Errorf("update provider %s: %w", key, err)
	}
	env.instances[key] = updated
	return nil
}

// fresh reads a provider again, for its current config and versions.
func (env *environment) fresh(key string) (*models.ProviderInstance, error) {
	instance, err := env.instance(key)
	if err != nil {
		return nil, err
	}
	current, err := env.providers.Get(env.ctx, instance.ID)
	if err != nil {
		return nil, err
	}
	env.instances[current.TypeKey] = current
	return current, nil
}

// fixture is one entry of t:credentials.
type fixture struct {
	ID        string         `json:"id"`
	Provider  string         `json:"provider"`
	Label     string         `json:"label"`
	Data      map[string]any `json:"data"`
	Billing   string         `json:"billing"`
	ExpiresIn string         `json:"expires_in"`
}

func (env *environment) addCredential(entry fixture) error {
	if entry.ID == "" {
		return errors.New("a credential needs an id")
	}
	if _, ok := env.fixtures[entry.ID]; ok {
		return fmt.Errorf("credential %q exists already", entry.ID)
	}
	instance, err := env.instance(entry.Provider)
	if err != nil {
		return err
	}
	label := entry.Label
	if label == "" {
		label = entry.ID
	}
	var expiresAt *time.Time
	if entry.ExpiresIn != "" {
		duration, err := time.ParseDuration(entry.ExpiresIn)
		if err != nil {
			return fmt.Errorf("credential %q: expires_in: %w", entry.ID, err)
		}
		moment := env.clock.Now().Add(duration)
		expiresAt = &moment
	}
	data := entry.Data
	if data == nil {
		data = map[string]any{}
	}
	created, err := env.credentials.CreateRaw(env.ctx, instance.ID, label, data, expiresAt, entry.Billing)
	if err != nil {
		return fmt.Errorf("credential %q: %w", entry.ID, err)
	}
	env.fixtures[entry.ID] = created.ID
	env.names[created.ID] = entry.ID
	return nil
}

// credentialID resolves a test credential id.
func (env *environment) credentialID(name string) (string, error) {
	id, ok := env.fixtures[name]
	if !ok {
		return "", fmt.Errorf("no credential %q", name)
	}
	return id, nil
}

// credentialName names a stored credential for the test: its fixture id,
// or the stored id for credentials the plugin created.
func (env *environment) credentialName(id string) string {
	if name, ok := env.names[id]; ok {
		return name
	}
	return id
}
