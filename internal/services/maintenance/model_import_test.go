package maintenance

import (
	"context"
	"sort"
	"sync"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/router"
)

// stubProber answers scripted verdicts per model id and logs each probe.
type stubProber struct {
	mutex    sync.Mutex
	verdicts map[string]router.TestResult
	probed   []string
}

func (s *stubProber) TestModel(_ context.Context, modelID models.ModelId, endpoint string) router.TestResult {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.probed = append(s.probed, modelID.String()+"@"+endpoint)
	if verdict, ok := s.verdicts[modelID.String()]; ok {
		return verdict
	}
	return router.TestResult{OK: true}
}

func (s *stubProber) probedModels() []string {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	probed := append([]string(nil), s.probed...)
	sort.Strings(probed)
	return probed
}

func modelView(name, probeEndpoint string) modelinfo.ModelView {
	return modelinfo.ModelView{ModelInfo: models.ModelInfo{Name: name}, ProbeEndpoint: probeEndpoint, Local: true}
}

// importStack builds a maintenance service over one provider with the given
// config, views and already imported models.
func importStack(t *testing.T, config map[string]any, views []modelinfo.ModelView, imported ...string) (*GormService, *stubModelInfo, *stubProber) {
	t.Helper()
	providers := &stubProviderSource{providers: map[string]*models.ProviderInstance{
		"groq": {ID: "groq", TypeKey: "groq", Config: config},
	}}
	catalog := &stubModelInfo{views: map[string][]modelinfo.ModelView{"groq": views}}
	if err := catalog.RecordImports(context.Background(), "groq", imported); err != nil {
		t.Fatalf("seed imports: %v", err)
	}
	prober := &stubProber{verdicts: map[string]router.TestResult{
		"groq/broken": {Code: "model_unavailable"},
		"groq/busy":   {Code: "quota_exceeded", QuotaExceeded: true},
	}}
	service := NewGormService(&stubJobBackend{}, providers, nil)
	service.SetModelInfoService(catalog)
	service.SetModelProber(prober)
	return service, catalog, prober
}

func allAutomation() map[string]any {
	return map[string]any{"models_auto_sync": true, "test_imported_models": true, "disable_failed_models": true}
}

func TestImportModelsProbesOnlyNewModels(t *testing.T) {
	views := []modelinfo.ModelView{
		modelView("known", models.ProbeChat),
		modelView("fresh", models.ProbeChat),
		modelView("broken", models.ProbeChat),
		modelView("busy", models.ProbeChat),
		modelView("painter", models.ProbeImage),
		modelView("director", models.ProbeVideo),
		{ModelInfo: models.ModelInfo{Name: "custom"}, Custom: true, ProbeEndpoint: models.ProbeChat, Local: true},
		{ModelInfo: models.ModelInfo{Name: "off"}, Disabled: true, ProbeEndpoint: models.ProbeChat, Local: true},
		{ModelInfo: models.ModelInfo{Name: "peer-only"}, ProbeEndpoint: models.ProbeChat, Nodes: 2},
	}
	service, catalog, prober := importStack(t, allAutomation(), views, "known")

	result, err := service.ImportModels(context.Background(), "groq")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	want := []string{"groq/broken@chat", "groq/busy@chat", "groq/fresh@chat"}
	if probed := prober.probedModels(); len(probed) != len(want) || probed[0] != want[0] || probed[1] != want[1] || probed[2] != want[2] {
		t.Fatalf("probed = %v, want %v", probed, want)
	}
	if len(result.Checks) != 3 {
		t.Fatalf("checks = %v, want three", result.Checks)
	}
	if len(result.Disabled) != 1 || result.Disabled[0] != "broken" || len(catalog.disabled) != 1 {
		t.Fatalf("disabled = %v (catalog %v), want only the unavailable model", result.Disabled, catalog.disabled)
	}
	imported, _ := catalog.ImportedModels(context.Background(), "groq")
	for _, name := range []string{"fresh", "broken", "busy", "painter", "director", "off"} {
		if !imported[name] {
			t.Errorf("model %s not recorded as imported", name)
		}
	}
	if imported["custom"] {
		t.Error("custom model recorded as imported")
	}

	if _, err := service.ImportModels(context.Background(), "groq"); err != nil {
		t.Fatalf("second import: %v", err)
	}
	if probed := prober.probedModels(); len(probed) != 3 {
		t.Fatalf("second import probed again: %v", probed)
	}
}

func TestImportModelsKeepsFailuresWhenDisableIsOff(t *testing.T) {
	config := allAutomation()
	config["disable_failed_models"] = false
	service, catalog, _ := importStack(t, config, []modelinfo.ModelView{modelView("broken", models.ProbeChat)})

	result, err := service.ImportModels(context.Background(), "groq")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if result.Checks["broken"].Code != "model_unavailable" {
		t.Fatalf("checks = %v, want the failed probe", result.Checks)
	}
	if len(result.Disabled) != 0 || len(catalog.disabled) != 0 {
		t.Fatalf("disabled = %v, want none with the switch off", result.Disabled)
	}
}

func TestImportModelsRecordsWithoutProbingWhenTestIsOff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config map[string]any
	}{
		{name: "explicit false", config: map[string]any{"models_auto_sync": true, "test_imported_models": false, "disable_failed_models": true}},
		{name: "absent", config: map[string]any{"models_auto_sync": true, "disable_failed_models": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, catalog, prober := importStack(t, tc.config, []modelinfo.ModelView{modelView("broken", models.ProbeChat)})

			result, err := service.ImportModels(context.Background(), "groq")
			if err != nil {
				t.Fatalf("import: %v", err)
			}
			if probed := prober.probedModels(); len(probed) != 0 || len(result.Checks) != 0 {
				t.Fatalf("probed = %v, want none with the switch off", probed)
			}
			if imported, _ := catalog.ImportedModels(context.Background(), "groq"); !imported["broken"] {
				t.Fatal("model not recorded as imported")
			}
		})
	}
}

func TestSyncProviderModelsProbesNewModels(t *testing.T) {
	service, catalog, prober := importStack(t, allAutomation(), []modelinfo.ModelView{modelView("broken", models.ProbeChat)})

	service.syncProviderModels(context.Background())

	if probed := prober.probedModels(); len(probed) != 1 {
		t.Fatalf("probed = %v, want the new model", probed)
	}
	if len(catalog.disabled) != 1 || catalog.disabled[0] != "broken" {
		t.Fatalf("disabled = %v, want the unavailable model", catalog.disabled)
	}
}
