package provider

import (
	"context"
	"log/slog"
	"reflect"
	"testing"

	stdErrors "errors"

	"gorm.io/gorm/clause"

	"github.com/TheSlopMachine/llm-router/internal/db"
	"github.com/TheSlopMachine/llm-router/internal/db/query"
	"github.com/TheSlopMachine/llm-router/internal/db/record"
	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/util"
)

func setupGormProvider(t *testing.T) (*GormService, *db.Database, context.Context) {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	return NewGorm(database), database, context.Background()
}

func seedProxyPool(t *testing.T, ctx context.Context, database *db.Database, identifier string) {
	t.Helper()
	now := util.Now()
	row := record.ProxyPool{ID: identifier, Name: identifier, CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, database.Handle, &row, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		t.Fatalf("seed pool %q: %v", identifier, err)
	}
}

func TestSplitComposeRoundTrip(t *testing.T) {
	fixtures := []map[string]any{
		{},
		{"base_url": "https://api.example.com/v1"},
		{"proxy": map[string]any{"pool": "auto"}},
		{"disable_failed_credentials": true},
		{"disable_failed_credentials": false},
		{
			"base_url":                   "https://api.example.com/v1",
			"proxy":                      map[string]any{"pool": "custom-pool", "countries": []string{"US", "DE"}, "fallback": "direct", "sticky_ttl_seconds": 120},
			"disable_failed_credentials": true,
			"api_version":                "2024-01",
			"timeout_ms":                 float64(3000),
		},
		{"plugin_key": "value", "nested": map[string]any{"inner": "data"}},
	}
	composeFrom := func(baseURL *string, proxy models.ProviderProxyConfig, disableFailed bool, settings map[string]any) map[string]any {
		var poolID *string
		if proxy.Pool != "" {
			poolID = &proxy.Pool
		}
		return composeProviderConfig(baseURL, poolID, proxy.Countries, proxy.Fallback, proxy.StickyTTLSeconds, disableFailed, settings)
	}
	for index, configuration := range fixtures {
		baseURL, proxy, disableFailed, settings := splitProviderConfig(configuration)
		composed := composeFrom(baseURL, proxy, disableFailed, settings)
		secondBase, secondProxy, secondDisable, secondSettings := splitProviderConfig(composed)
		recomposed := composeFrom(secondBase, secondProxy, secondDisable, secondSettings)
		if !reflect.DeepEqual(composed, recomposed) {
			t.Errorf("fixture %d: compose not idempotent: first %+v second %+v", index, composed, recomposed)
		}
		if _, ok := settings[providerConfigBaseURLKey]; ok {
			t.Errorf("fixture %d: settings holds reserved base_url", index)
		}
		if _, ok := settings[providerConfigProxyKey]; ok {
			t.Errorf("fixture %d: settings holds reserved proxy", index)
		}
		if _, ok := settings[providerConfigDisableFailedKey]; ok {
			t.Errorf("fixture %d: settings holds reserved disable key", index)
		}
	}
}

func TestComposeShape(t *testing.T) {
	base := "https://api.example.com/v1"
	pool := "auto"
	composed := composeProviderConfig(&base, &pool, []string{"US"}, "fail", 60, true, map[string]any{"api_version": "v1"})
	if composed["base_url"] != base {
		t.Errorf("base_url: got %+v", composed["base_url"])
	}
	proxy, ok := composed["proxy"].(map[string]any)
	if !ok || proxy["pool"] != pool || proxy["fallback"] != "fail" || proxy["sticky_ttl_seconds"] != 60 {
		t.Errorf("proxy: got %+v", composed["proxy"])
	}
	if composed["disable_failed_credentials"] != true {
		t.Errorf("disable switch: got %+v", composed["disable_failed_credentials"])
	}
	if composed["api_version"] != "v1" {
		t.Errorf("plugin key: got %+v", composed["api_version"])
	}

	empty := composeProviderConfig(nil, nil, nil, "", 0, false, map[string]any{})
	if _, ok := empty["base_url"]; ok {
		t.Error("empty base_url must stay absent")
	}
	if _, ok := empty["proxy"]; ok {
		t.Error("empty proxy must stay absent")
	}
	if empty["disable_failed_credentials"] != false {
		t.Errorf("disable switch must read stored false, got %+v", empty["disable_failed_credentials"])
	}

	blankPool := "   "
	withBlank := composeProviderConfig(nil, &blankPool, nil, "", 0, false, map[string]any{})
	if _, ok := withBlank["proxy"]; ok {
		t.Error("blank pool must stay absent")
	}
}

func TestComposeModelAutomationDefaults(t *testing.T) {
	absent := composeProviderConfig(nil, nil, nil, "", 0, false, map[string]any{})
	for _, key := range ModelAutomationKeys {
		if absent[key] != true {
			t.Errorf("%s must read true while absent, got %+v", key, absent[key])
		}
	}
	switchedOff := map[string]any{}
	for _, key := range ModelAutomationKeys {
		switchedOff[key] = false
	}
	stored := composeProviderConfig(nil, nil, nil, "", 0, false, switchedOff)
	for _, key := range ModelAutomationKeys {
		if stored[key] != false {
			t.Errorf("%s must keep a stored false, got %+v", key, stored[key])
		}
	}
}

func TestSplitReads(t *testing.T) {
	baseURL, proxyCfg, disableFailed, settings := splitProviderConfig(map[string]any{
		"base_url":                   "https://api.example.com/v1",
		"proxy":                      map[string]any{"pool": " auto ", "countries": []string{"us", "de"}, "fallback": "direct", "sticky_ttl_seconds": 30},
		"disable_failed_credentials": true,
		"custom":                     "kept",
	})
	if baseURL == nil || *baseURL != "https://api.example.com/v1" {
		t.Errorf("base split: got %+v", baseURL)
	}
	if proxyCfg.Pool != "auto" || proxyCfg.Fallback != "direct" || proxyCfg.StickyTTLSeconds != 30 || len(proxyCfg.Countries) != 2 {
		t.Errorf("proxy split: got %+v", proxyCfg)
	}
	if !disableFailed {
		t.Error("disable split must read true")
	}
	if settings["custom"] != "kept" || len(settings) != 1 {
		t.Errorf("settings: got %+v", settings)
	}

	_, proxyMissing, disableMissing, _ := splitProviderConfig(map[string]any{"proxy": "not-a-map"})
	if proxyMissing.Pool != "" {
		t.Errorf("non-map proxy must read direct, got %+v", proxyMissing)
	}
	if disableMissing {
		t.Error("absent switch must read false")
	}
	_, _, disableNonBool, _ := splitProviderConfig(map[string]any{"disable_failed_credentials": "yes"})
	if disableNonBool {
		t.Error("non-boolean switch must read false")
	}
}

func TestGormCreateGetRoundTrip(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	created, err := service.Create(ctx, CreateOptions{
		Name:    "My LLM",
		TypeKey: TypeCustom,
		Config:  map[string]any{"base_url": "https://api.example.com/v1/"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID != "custom:my-llm" {
		t.Fatalf("identifier: got %q want custom:my-llm", created.ID)
	}
	if created.BaseURL() != "https://api.example.com/v1" {
		t.Fatalf("base_url normalized: got %q", created.BaseURL())
	}
	if created.Config["disable_failed_credentials"] != false {
		t.Fatalf("disable switch stored: got %+v", created.Config["disable_failed_credentials"])
	}
	fetched, err := service.Get(ctx, "custom:my-llm")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if fetched.TypeKey != TypeCustom || fetched.Name != "My LLM" {
		t.Fatalf("fetched: %+v", fetched)
	}
	if fetched.BaseURL() != "https://api.example.com/v1" {
		t.Fatalf("fetched base_url: got %q", fetched.BaseURL())
	}
	if fetched.CreatedAt.IsZero() || fetched.UpdatedAt.IsZero() {
		t.Fatal("timestamps must stamp")
	}
}

func TestGormCreateValidation(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	if _, err := service.Create(ctx, CreateOptions{Name: "", TypeKey: TypeCustom}); err == nil {
		t.Error("empty name must fail")
	}
	if _, err := service.Create(ctx, CreateOptions{Name: "Test"}); err == nil {
		t.Error("empty type_key must fail")
	}
	if _, err := service.Create(ctx, CreateOptions{Name: "Test", TypeKey: "bad/type"}); err == nil {
		t.Error("slash type_key must fail")
	}
	if _, err := service.Create(ctx, CreateOptions{Name: "Test", TypeKey: "bad:type"}); err == nil {
		t.Error("colon type_key must fail")
	}
	if _, err := service.Create(ctx, CreateOptions{Name: "Test", TypeKey: TypeCustom}); err == nil {
		t.Error("custom without base_url must fail")
	}
	if _, err := service.Create(ctx, CreateOptions{Name: "Test", TypeKey: TypeCustom, Config: map[string]any{"base_url": "not-a-url"}}); err == nil {
		t.Error("invalid base_url must fail")
	}
	long := make([]byte, 101)
	for index := range long {
		long[index] = 'a'
	}
	if _, err := service.Create(ctx, CreateOptions{Name: string(long), TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}}); err == nil {
		t.Error("long name must fail")
	}
}

func TestGormCreateSingletonReuse(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	first, err := service.Create(ctx, CreateOptions{Name: "Groq", TypeKey: "groq"})
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := service.Create(ctx, CreateOptions{Name: "Groq Again", TypeKey: "groq"})
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("singleton reuse: got %q then %q", first.ID, second.ID)
	}
	qualified, err := service.Create(ctx, CreateOptions{Name: "Groq Work", TypeKey: "groq", Qualifier: "work"})
	if err != nil {
		t.Fatalf("qualified: %v", err)
	}
	if qualified.ID == first.ID {
		t.Fatal("qualified row must not reuse singleton")
	}
}

func TestGormCreateQualifiedSlug(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	created, err := service.Create(ctx, CreateOptions{Name: "West", TypeKey: "q-type", Qualifier: "EU West"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID != "q-type:eu-west" {
		t.Fatalf("identifier: got %q want q-type:eu-west", created.ID)
	}
	fetched, err := service.GetByTypeAndQualifier(ctx, "q-type", "EU West")
	if err != nil || fetched.ID != created.ID {
		t.Fatalf("slugified lookup: %+v %v", fetched, err)
	}
}

func TestGormUniqueIDDedup(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	first, err := service.Create(ctx, CreateOptions{Name: "Same", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}})
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := service.Create(ctx, CreateOptions{Name: "Same", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}})
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if second.ID == first.ID || second.ID != "custom:same-2" {
		t.Fatalf("dedup: first %q second %q", first.ID, second.ID)
	}
}

func TestGormListGetByType(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	if _, err := service.Create(ctx, CreateOptions{Name: "B", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://b.example.com/v1"}}); err != nil {
		t.Fatalf("create b: %v", err)
	}
	if _, err := service.Create(ctx, CreateOptions{Name: "A", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://a.example.com/v1"}}); err != nil {
		t.Fatalf("create a: %v", err)
	}
	if _, err := service.Create(ctx, CreateOptions{Name: "Zen", TypeKey: "zen-type"}); err != nil {
		t.Fatalf("create zen: %v", err)
	}
	listed, err := service.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed) != 3 || listed[0].ID > listed[1].ID || listed[1].ID > listed[2].ID {
		t.Fatalf("list sorted by id: %+v", listed)
	}
	byType, err := service.GetByType(ctx, "zen-type")
	if err != nil {
		t.Fatalf("by type: %v", err)
	}
	if len(byType) != 1 || byType[0].ID != "zen-type" {
		t.Fatalf("by type rows: %+v", byType)
	}
}

func TestGormAnyEnabled(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	created, err := service.Create(ctx, CreateOptions{Name: "My LLM", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1/"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	check := func(want bool, typeKeys ...string) {
		t.Helper()
		enabled, err := service.AnyEnabled(ctx, typeKeys)
		if err != nil || enabled != want {
			t.Fatalf("AnyEnabled(%v) = %v, %v, want %v", typeKeys, enabled, err, want)
		}
	}
	check(true, "other", TypeCustom)
	check(false, "other")
	disabled := true
	if _, err := service.Update(ctx, created.ID, UpdateOptions{Name: created.Name, Disabled: &disabled}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	check(false, TypeCustom)
}

func TestGormUpdate(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	created, err := service.Create(ctx, CreateOptions{Name: "My LLM", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1/"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	disabled := true
	updated, err := service.Update(ctx, created.ID, UpdateOptions{
		Name:     "My LLM Updated",
		Config:   map[string]any{"base_url": "https://new.example.com/v1/", "disable_failed_credentials": true},
		IconURL:  "https://example.com/icon.svg",
		Disabled: &disabled,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Name != "My LLM Updated" || updated.BaseURL() != "https://new.example.com/v1" {
		t.Fatalf("updated fields: %+v", updated)
	}
	if !updated.Disabled || updated.DisabledBy != models.DisabledByAdmin || updated.DisabledAt == nil {
		t.Fatalf("disabled state: %+v", updated)
	}
	if !models.CredentialAutomationOn(updated.Config) {
		t.Fatal("automation switch must read on")
	}
	enabled := false
	reenabled, err := service.Update(ctx, created.ID, UpdateOptions{Name: "My LLM Updated", Disabled: &enabled})
	if err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if reenabled.Disabled || reenabled.DisabledBy != "" || reenabled.DisabledReason != "" || reenabled.DisabledAt != nil {
		t.Fatalf("re-enable must clear: %+v", reenabled)
	}
}

func TestUpdateKeepsPluginSettings(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	stale := map[string]any{"base_url": "https://api.example.com/v1", "settings": map[string]any{"mode": "old"}}
	created, err := service.Create(ctx, CreateOptions{Name: "Settings", TypeKey: TypeCustom, Config: stale})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Directory().SaveSettings(ctx, created.ID, map[string]any{"mode": "new"}); err != nil {
		t.Fatal(err)
	}
	for _, config := range []map[string]any{stale, {"base_url": "https://api.example.com/v1"}} {
		updated, err := service.Update(ctx, created.ID, UpdateOptions{Name: "Settings", Config: config})
		if err != nil {
			t.Fatal(err)
		}
		if settings := luaplugin.ProviderSettings(updated.Config); settings["mode"] != "new" {
			t.Fatalf("a provider form must not change plugin settings: %+v", settings)
		}
	}
}

func TestGormUpdateMissReturnsNotFound(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	if _, err := service.Update(ctx, "missing", UpdateOptions{Name: "Name"}); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("update miss: got %v want not found", err)
	}
	if _, err := service.Get(ctx, "missing"); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("get miss: got %v want not found", err)
	}
}

func TestGormDeleteCascadesCredentials(t *testing.T) {
	service, database, ctx := setupGormProvider(t)
	created, err := service.Create(ctx, CreateOptions{Name: "Mock", TypeKey: "mock"})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	now := util.Now()
	credentialRow := record.Credential{ID: "credential-one", ProviderID: created.ID, Label: "test", Data: map[string]any{"api_key": "key"}, CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, database.Handle, &credentialRow, clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	healthRow := record.CredentialHealth{CredentialID: "credential-one", LastCheckAt: now, LastStatus: "healthy"}
	if err := query.Create(ctx, database.Cache, &healthRow, clause.OnConflict{Columns: []clause.Column{{Name: "credential_id"}}, UpdateAll: true}); err != nil {
		t.Fatalf("seed health: %v", err)
	}
	if err := service.Delete(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := query.First[record.Credential](ctx, database.Handle, clause.Eq{Column: "id", Value: "credential-one"}); !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
		t.Fatalf("credential must cascade, got %v", err)
	}
	if _, err := query.First[record.CredentialHealth](ctx, database.Cache, clause.Eq{Column: "credential_id", Value: "credential-one"}); !stdErrors.Is(db.Translate(err), apierrors.ErrNotFound) {
		t.Fatalf("health must clear on provider delete, got %v", err)
	}
	if _, err := service.Get(ctx, created.ID); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("provider get after delete: got %v", err)
	}
}

func TestGormDeleteMissReturnsNotFound(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	if err := service.Delete(ctx, "missing"); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("delete miss: got %v want not found", err)
	}
}

func TestGormProxyPoolForeignKey(t *testing.T) {
	service, database, ctx := setupGormProvider(t)
	seedProxyPool(t, ctx, database, "pool-one")
	created, err := service.Create(ctx, CreateOptions{
		Name:    "Pooled",
		TypeKey: "pooled-type",
		Config:  map[string]any{"proxy": map[string]any{"pool": "pool-one"}},
	})
	if err != nil {
		t.Fatalf("create with pool: %v", err)
	}
	fetched, err := service.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	reference, err := models.ParseProxyPoolRef(fetched.Config)
	if err != nil || reference.Pool != "pool-one" {
		t.Fatalf("proxy ref: %+v %v", reference, err)
	}
	if _, err := service.Create(ctx, CreateOptions{
		Name:    "Dangling",
		TypeKey: "dangling-type",
		Config:  map[string]any{"proxy": map[string]any{"pool": "missing-pool"}},
	}); !stdErrors.Is(err, apierrors.ErrInvalidInput) {
		t.Fatalf("dangling pool: got %v want invalid input", err)
	}
	if _, err := query.Delete[record.ProxyPool](ctx, database.Handle, clause.Eq{Column: "id", Value: "pool-one"}); !stdErrors.Is(db.Translate(err), apierrors.ErrInvalidInput) {
		t.Fatalf("referenced pool delete: got %v want invalid input", err)
	}
	if err := service.Delete(ctx, created.ID); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	if _, err := query.Delete[record.ProxyPool](ctx, database.Handle, clause.Eq{Column: "id", Value: "pool-one"}); err != nil {
		t.Fatalf("unreferenced pool delete: %v", err)
	}
}

func TestGormQualifierDerivesFromIdentifier(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	custom, err := service.Create(ctx, CreateOptions{Name: "C", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}})
	if err != nil {
		t.Fatalf("create custom: %v", err)
	}
	if custom.Qualifier != "" {
		t.Fatalf("custom qualifier: got %q want empty", custom.Qualifier)
	}
	singleton, err := service.Create(ctx, CreateOptions{Name: "Single", TypeKey: "single-type"})
	if err != nil {
		t.Fatalf("create singleton: %v", err)
	}
	if singleton.Qualifier != "" {
		t.Fatalf("singleton qualifier: got %q want empty", singleton.Qualifier)
	}
	qualified, err := service.Create(ctx, CreateOptions{Name: "Q", TypeKey: "single-type", Qualifier: "eu"})
	if err != nil {
		t.Fatalf("create qualified: %v", err)
	}
	fetched, err := service.Get(ctx, qualified.ID)
	if err != nil {
		t.Fatalf("get qualified: %v", err)
	}
	if fetched.Qualifier != "eu" {
		t.Fatalf("qualified qualifier: got %q want eu", fetched.Qualifier)
	}
}

func TestGormProviderRecordRoundTrip(t *testing.T) {
	now := util.Now()
	disabledAt := now
	original := &models.ProviderInstance{
		ID:             "round-type:eu",
		Name:           "Round",
		TypeKey:        "round-type",
		Qualifier:      "eu",
		Config:         map[string]any{"base_url": "https://api.example.com/v1", "proxy": map[string]any{"pool": "auto"}, "disable_failed_credentials": true, "plugin_key": "kept"},
		IconURL:        "https://example.com/icon.svg",
		IsUIReadonly:   true,
		Disabled:       true,
		DisabledBy:     models.DisabledByAdmin,
		DisabledReason: "reason",
		DisabledAt:     &disabledAt,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	row := providerRecordFromModel(original)
	if row.BaseURL == nil || *row.BaseURL != "https://api.example.com/v1" {
		t.Fatalf("base column: %+v", row.BaseURL)
	}
	if row.ProxyPoolID == nil || *row.ProxyPoolID != "auto" {
		t.Fatalf("pool column: %+v", row.ProxyPoolID)
	}
	if !row.DisableFailedCredentials {
		t.Fatal("disable column must read true")
	}
	if _, ok := row.Settings["base_url"]; ok {
		t.Fatal("settings must not hold base_url")
	}
	rebuilt := providerModelFromRecord(row)
	if rebuilt.BaseURL() != "https://api.example.com/v1" {
		t.Fatalf("base roundtrip: got %q", rebuilt.BaseURL())
	}
	if !models.CredentialAutomationOn(rebuilt.Config) {
		t.Fatal("automation must read on")
	}
	reference, err := models.ParseProxyPoolRef(rebuilt.Config)
	if err != nil || reference.Pool != "auto" {
		t.Fatalf("proxy roundtrip: %+v %v", reference, err)
	}
	if rebuilt.Config["plugin_key"] != "kept" {
		t.Fatalf("plugin key roundtrip: %+v", rebuilt.Config)
	}
}

func TestGormMethodsFailClosedWithoutHandle(t *testing.T) {
	service := NewGorm(nil)
	ctx := context.Background()
	if _, err := service.Create(ctx, CreateOptions{Name: "N", TypeKey: "t"}); err == nil {
		t.Error("create without handle must fail")
	}
	if _, err := service.Get(ctx, "id"); err == nil {
		t.Error("get without handle must fail")
	}
	if _, err := service.List(ctx); err == nil {
		t.Error("list without handle must fail")
	}
	if err := service.Delete(ctx, "id"); err == nil {
		t.Error("delete without handle must fail")
	}
}

func TestGormEnsureSeededCreatesVirtualRow(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	if err := service.EnsureSeeded(ctx); err != nil {
		t.Fatalf("ensure seeded: %v", err)
	}
	row, err := service.Get(ctx, TypeVirtual)
	if err != nil {
		t.Fatalf("seeded virtual row must read back: %v", err)
	}
	if !row.IsUIReadonly || !row.IsUIHidden {
		t.Errorf("seeded virtual row must be readonly and hidden: %+v", row)
	}
	if err := service.SyncDefaultProviders(ctx); err != nil {
		t.Fatalf("sync default providers: %v", err)
	}
	listed, err := service.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed) != 1 {
		t.Errorf("reseed must stay idempotent, got %d rows", len(listed))
	}
}

func TestBuiltInProviderCapabilities(t *testing.T) {
	service, _, _ := setupGormProvider(t)
	cases := map[string]bool{TypeCustom: true, TypeVirtual: false, TypeNetwork: false}
	for typeKey, enabled := range cases {
		if service.CredentialsEnabled(typeKey) != enabled || service.ProxiesEnabled(typeKey) != enabled {
			t.Fatalf("%s: credentials %v, proxies %v, want %v", typeKey, service.CredentialsEnabled(typeKey), service.ProxiesEnabled(typeKey), enabled)
		}
	}
}

func TestDirectoryKeepsPluginStateApartFromConfig(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	created, err := service.Create(ctx, CreateOptions{Name: "Pool", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://example.com/v1"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	directory := service.Directory()
	if err := directory.SaveSettings(ctx, created.ID, map[string]any{"region": "eu"}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	if err := directory.SetStatus(ctx, created.ID, &luaplugin.Status{Text: luaplugin.Text{Plain: "ok"}, Tint: "success"}); err != nil {
		t.Fatalf("set status: %v", err)
	}
	if err := directory.SetMigrating(ctx, created.ID, true, "step failed"); err != nil {
		t.Fatalf("set migrating: %v", err)
	}
	if err := directory.SetMigratedVersion(ctx, created.ID, "1.2.0"); err != nil {
		t.Fatalf("set migrated version: %v", err)
	}
	row, err := service.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if luaplugin.ProviderSettings(row.Config)["region"] != "eu" || row.Config["base_url"] != "https://example.com/v1" {
		t.Fatalf("config = %+v", row.Config)
	}
	if !row.Migrating || row.MigrationFailure != "step failed" || row.MigratedVersion != "1.2.0" || row.StatusJSON == "" {
		t.Fatalf("plugin state = %+v", row)
	}
	if err := directory.SetStatus(ctx, created.ID, nil); err != nil {
		t.Fatalf("clear status: %v", err)
	}
	if row, err = service.Get(ctx, created.ID); err != nil || row.StatusJSON != "" {
		t.Fatalf("status must clear: %+v %v", row, err)
	}
}

func TestEnsureNetworkBackedAndPinSettings(t *testing.T) {
	service, _, ctx := setupGormProvider(t)
	service.SetLogger(slog.Default())

	pinned := PinNetworkSettings(map[string]any{"test_imported_models": true, "disable_failed_models": true, ModelsAutoSyncKey: true, "other": "kept"})
	if pinned["test_imported_models"] != false || pinned["disable_failed_models"] != false || pinned[ModelsAutoSyncKey] != false || pinned["other"] != "kept" {
		t.Fatalf("PinNetworkSettings = %+v", pinned)
	}

	if err := service.EnsureNetworkBacked(ctx, "kiro", "Kiro"); err != nil {
		t.Fatalf("EnsureNetworkBacked: %v", err)
	}
	if err := service.EnsureNetworkBacked(ctx, "kiro", "Kiro again"); err != nil {
		t.Fatalf("second EnsureNetworkBacked: %v", err)
	}
	row, err := service.Get(ctx, "kiro")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !row.IsUIReadonly || row.TypeKey != TypeNetwork || row.Name != "Kiro" {
		t.Fatalf("row = %+v", row)
	}
	if row.Config["test_imported_models"] != false || row.Config["disable_failed_models"] != false || row.Config[ModelsAutoSyncKey] != false {
		t.Fatalf("row config not pinned: %+v", row.Config)
	}
}

// Creating a provider whose id a network-backed row holds turns that row
// into the new provider in place, so rules that reference it stay.
func TestCreateAdoptsNetworkBackedRow(t *testing.T) {
	service, database, ctx := setupGormProvider(t)
	if err := service.EnsureNetworkBacked(ctx, "custom:pool", "pool"); err != nil {
		t.Fatalf("EnsureNetworkBacked: %v", err)
	}
	override := record.ModelOverride{ProviderID: "custom:pool", ModelName: "m1", Disabled: true}
	if err := query.Create(ctx, database.Handle, &override); err != nil {
		t.Fatalf("override: %v", err)
	}
	created, err := service.Create(ctx, CreateOptions{Name: "Pool", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID != "custom:pool" || created.TypeKey != TypeCustom || created.IsUIReadonly {
		t.Fatalf("created = %+v, want the adopted custom row", created)
	}
	overrides, err := query.Count[record.ModelOverride](ctx, database.Handle, clause.Eq{Column: "provider_id", Value: "custom:pool"})
	if err != nil || overrides != 1 {
		t.Fatalf("overrides after adopt = %d, err=%v, want 1", overrides, err)
	}
}

// Deleting a provider a peer still offers keeps the row network-backed; a
// network-backed row a peer offers refuses the delete.
func TestDeleteReleasesOfferedProvider(t *testing.T) {
	service, database, ctx := setupGormProvider(t)
	offered := true
	service.SetNetworkOffers(func(providerID string) bool { return offered && providerID == "custom:pool" })
	created, err := service.Create(ctx, CreateOptions{Name: "Pool", TypeKey: TypeCustom, Config: map[string]any{"base_url": "https://api.example.com/v1"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	now := util.Now()
	key := record.Credential{ID: "key-1", ProviderID: created.ID, Label: "key", Data: map[string]any{"api_key": "x"}, CreatedAt: now, UpdatedAt: now}
	if err := query.Create(ctx, database.Handle, &key); err != nil {
		t.Fatalf("credential: %v", err)
	}
	if err := service.Delete(ctx, created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	row, err := service.Get(ctx, created.ID)
	if err != nil || row.TypeKey != TypeNetwork || !row.IsUIReadonly {
		t.Fatalf("released row = %+v, err=%v, want network-backed", row, err)
	}
	keys, err := query.Count[record.Credential](ctx, database.Handle, clause.Eq{Column: "provider_id", Value: created.ID})
	if err != nil || keys != 0 {
		t.Fatalf("keys after release = %d, err=%v, want 0", keys, err)
	}
	if err := service.Delete(ctx, created.ID); !stdErrors.Is(err, apierrors.ErrProviderOfferedByNetwork) {
		t.Fatalf("Delete offered network-backed row = %v, want refused", err)
	}
	offered = false
	if err := service.Delete(ctx, created.ID); err != nil {
		t.Fatalf("Delete unoffered network-backed row: %v", err)
	}
	if _, err := service.Get(ctx, created.ID); !stdErrors.Is(err, apierrors.ErrNotFound) {
		t.Fatalf("Get after delete = %v, want not found", err)
	}
}

func TestRouterManaged(t *testing.T) {
	if !RouterManaged(TypeVirtual) || !RouterManaged(TypeNetwork) {
		t.Fatal("TypeVirtual and TypeNetwork must be RouterManaged")
	}
	if RouterManaged(TypeCustom) || RouterManaged("openai") {
		t.Fatal("TypeCustom and plugin types must not be RouterManaged")
	}
}

func TestAutoProxyPoolRejectedOnCreateAndUpdate(t *testing.T) {
	service, database, ctx := setupGormProvider(t)
	luaService, err := luaplugin.New(database, nil)
	if err != nil {
		t.Fatalf("new luaplugin: %v", err)
	}
	service.SetLuaService(luaService)

	const src = `local plugin = require("plugin")

plugin.manifest { id = "test/noauto", name = "No Auto Provider", version = "1.0.0", api = "3.0", hosts = { "example.com" } }

plugin.provider("noauto", {
  proxy = { auto_pool = false },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`
	if _, err := luaService.InstallSQLite(ctx, []byte(src), luaplugin.PluginOrigin{Manual: true}); err != nil {
		t.Fatalf("install plugin: %v", err)
	}

	if _, err := service.Create(ctx, CreateOptions{
		Name:    "No Auto",
		TypeKey: "noauto",
		Config:  map[string]any{"proxy": map[string]any{"pool": "auto"}},
	}); !stdErrors.Is(err, apierrors.ErrAutoProxyPoolRejected) {
		t.Fatalf("Create with auto pool: got %v, want ErrAutoProxyPoolRejected", err)
	}

	created, err := service.Create(ctx, CreateOptions{
		Name:    "No Auto",
		TypeKey: "noauto",
	})
	if err != nil {
		t.Fatalf("Create direct: %v", err)
	}

	if _, err := service.Update(ctx, created.ID, UpdateOptions{
		Name:   created.Name,
		Config: map[string]any{"proxy": map[string]any{"pool": "AUTO"}},
	}); !stdErrors.Is(err, apierrors.ErrAutoProxyPoolRejected) {
		t.Fatalf("Update with auto pool: got %v, want ErrAutoProxyPoolRejected", err)
	}

	seedProxyPool(t, ctx, database, "team")
	if _, err := service.Update(ctx, created.ID, UpdateOptions{
		Name:   created.Name,
		Config: map[string]any{"proxy": map[string]any{"pool": "team"}},
	}); err != nil {
		t.Fatalf("Update with custom pool: %v", err)
	}

	seedProxyPool(t, ctx, database, "auto")
	if err := service.Restore(ctx, &models.ProviderInstance{
		ID:      "restored-noauto",
		Name:    "Restored No Auto",
		TypeKey: "noauto",
		Config:  map[string]any{"proxy": map[string]any{"pool": "auto"}},
	}); err != nil {
		t.Fatalf("Restore legacy backup with auto pool: %v", err)
	}
}

func TestOnChangedDiscoveryFlag(t *testing.T) {
	service, database, ctx := setupGormProvider(t)
	seedProxyPool(t, ctx, database, "pool-one")

	var events []Change
	service.SetOnChanged(func(change Change) {
		events = append(events, change)
	})

	created, err := service.Create(ctx, CreateOptions{
		Name:    "Custom",
		TypeKey: TypeCustom,
		Config:  map[string]any{"base_url": "https://api.example.com/v1"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(events) != 1 || events[0].ProviderID != created.ID || events[0].DiscoveryChanged {
		t.Fatalf("create event = %+v, want DiscoveryChanged=false", events)
	}

	assertUpdate := func(label string, options UpdateOptions, wantDiscovery bool) {
		t.Helper()
		events = nil
		if _, err := service.Update(ctx, created.ID, options); err != nil {
			t.Fatalf("%s update: %v", label, err)
		}
		if len(events) != 1 || events[0].ProviderID != created.ID || events[0].DiscoveryChanged != wantDiscovery {
			t.Fatalf("%s event = %+v, want DiscoveryChanged=%v", label, events, wantDiscovery)
		}
	}

	baseConfig := map[string]any{"base_url": "https://api.example.com/v1"}
	assertUpdate("automation off", UpdateOptions{
		Name:   "Custom",
		Config: map[string]any{"base_url": "https://api.example.com/v1", ModelsAutoSyncKey: false, SortModelsKey: false, "disable_failed_models": false, "test_imported_models": false},
	}, false)
	assertUpdate("disable_failed_credentials", UpdateOptions{
		Name:   "Custom",
		Config: map[string]any{"base_url": "https://api.example.com/v1", ModelsAutoSyncKey: false, "disable_failed_credentials": true},
	}, false)
	assertUpdate("proxy", UpdateOptions{
		Name:   "Custom",
		Config: map[string]any{"base_url": "https://api.example.com/v1", ModelsAutoSyncKey: false, "proxy": map[string]any{"pool": "pool-one"}},
	}, false)
	disabled := true
	assertUpdate("disabled", UpdateOptions{
		Name:     "Custom",
		Config:   baseConfig,
		Disabled: &disabled,
	}, false)
	assertUpdate("name", UpdateOptions{
		Name:   "Custom Renamed",
		Config: baseConfig,
	}, false)
	assertUpdate("custom setting", UpdateOptions{
		Name:   "Custom Renamed",
		Config: map[string]any{"base_url": "https://api.example.com/v1", "region": "eu"},
	}, true)
	assertUpdate("base_url", UpdateOptions{
		Name:   "Custom Renamed",
		Config: map[string]any{"base_url": "https://other.example.com/v1", "region": "eu"},
	}, true)

	events = nil
	if err := service.Delete(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(events) != 1 || events[0].ProviderID != created.ID || !events[0].DiscoveryChanged {
		t.Fatalf("delete event = %+v, want DiscoveryChanged=true", events)
	}
}
