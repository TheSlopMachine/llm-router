package dashboard

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/TheSlopMachine/llm-router/internal/credentialcipher"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/datamanagement"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/services/token"
)

const archivePluginSource = `local plugin = require("plugin")
local ui = require("ui")

plugin.manifest { id = "tester/archive-test", name = "Archive Test", version = "1.2.3", api = "3.0", hosts = { "example.com" } }

plugin.provider("archive-type", {
  credentials = { ui.raw_json_form },
  chat = function(ctx, request, reply) reply:finish("stop") end,
})
`

// wiredDataMux builds the full server-equivalent handler and its mux.
func wiredDataMux(test *testing.T) (*Handler, *http.ServeMux) {
	test.Helper()
	handler, err := New(buildWiredParams(test))
	if err != nil {
		test.Fatalf("New with wired params: %v", err)
	}
	mux := http.NewServeMux()
	handler.Register(mux)
	return handler, mux
}

func serveData(test *testing.T, mux *http.ServeMux, method, target, contentType string, body []byte) *httptest.ResponseRecorder {
	test.Helper()
	request := httptest.NewRequest(method, target, bytes.NewReader(body))
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	request = request.WithContext(requestsource.ContextWithSource(request.Context(), requestsource.RequestSourcePrivate))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder
}

// exportBackup posts export options and returns the archive.
func exportBackup(test *testing.T, mux *http.ServeMux, options datamanagement.ExportOptions) []byte {
	test.Helper()
	body, err := json.Marshal(options)
	if err != nil {
		test.Fatalf("encode export options: %v", err)
	}
	response := serveData(test, mux, http.MethodPost, "/api/llm-router/dashboard/data/export", "application/json", body)
	if response.Code != http.StatusOK {
		test.Fatalf("export: got %d (%s)", response.Code, response.Body.String())
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "application/zip" {
		test.Fatalf("export content type: got %q", contentType)
	}
	return response.Body.Bytes()
}

// uploadBackup posts an archive to the preview or import route.
func uploadBackup(test *testing.T, mux *http.ServeMux, route string, archive []byte, password string, options datamanagement.ImportOptions) *httptest.ResponseRecorder {
	test.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("file", "backup.zip")
	if err != nil {
		test.Fatalf("create form file: %v", err)
	}
	if _, err := file.Write(archive); err != nil {
		test.Fatalf("write form file: %v", err)
	}
	encoded, err := json.Marshal(options)
	if err != nil {
		test.Fatalf("encode import options: %v", err)
	}
	if err := writer.WriteField("options", string(encoded)); err != nil {
		test.Fatalf("write options: %v", err)
	}
	if err := writer.WriteField("password", password); err != nil {
		test.Fatalf("write password: %v", err)
	}
	if err := writer.Close(); err != nil {
		test.Fatalf("close form: %v", err)
	}
	return serveData(test, mux, http.MethodPost, "/api/llm-router/dashboard/data/"+route, writer.FormDataContentType(), body.Bytes())
}

func previewBackup(test *testing.T, mux *http.ServeMux, archive []byte, password string, options datamanagement.ImportOptions) datamanagement.ImportPreview {
	test.Helper()
	response := uploadBackup(test, mux, "import/preview", archive, password, options)
	if response.Code != http.StatusOK {
		test.Fatalf("preview: got %d (%s)", response.Code, response.Body.String())
	}
	var preview datamanagement.ImportPreview
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil {
		test.Fatalf("decode preview: %v", err)
	}
	return preview
}

func importBackup(test *testing.T, mux *http.ServeMux, archive []byte, password string, options datamanagement.ImportOptions) datamanagement.ImportResult {
	test.Helper()
	response := uploadBackup(test, mux, "import", archive, password, options)
	if response.Code != http.StatusOK {
		test.Fatalf("import: got %d (%s)", response.Code, response.Body.String())
	}
	var result datamanagement.ImportResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		test.Fatalf("decode import result: %v", err)
	}
	if result.Failure != nil {
		test.Fatalf("import stopped: %+v", *result.Failure)
	}
	return result
}

// countOf sums one action over every kind of every section.
func countOf(sections []datamanagement.SectionCounts, pick func(datamanagement.ItemCounts) int) int {
	total := 0
	for _, section := range sections {
		for _, item := range section.Items {
			total += pick(item)
		}
	}
	return total
}

func archiveEntries(test *testing.T, archive []byte) map[string][]byte {
	test.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		test.Fatalf("open archive: %v", err)
	}
	entries := map[string][]byte{}
	for _, file := range reader.File {
		opened, err := file.Open()
		if err != nil {
			test.Fatalf("open %s: %v", file.Name, err)
		}
		content, err := io.ReadAll(opened)
		opened.Close()
		if err != nil {
			test.Fatalf("read %s: %v", file.Name, err)
		}
		entries[file.Name] = content
	}
	return entries
}

// seededRouter holds what seedRouter created.
type seededRouter struct {
	pluginID       string
	customID       string
	credentialID   string
	tokenID        string
	tokenSecret    string
	virtualModelID string
}

// seedRouter installs the archive plugin with a configured default provider
// and a credential, a custom provider with a credential, a virtual model over
// the custom provider and a token pinned to the custom credential.
func seedRouter(test *testing.T, handler *Handler) seededRouter {
	test.Helper()
	ctx := context.Background()
	pluginID := seedConfiguredPluginProvider(test, handler)
	custom, err := handler.gormProviderService.Create(ctx, provider.CreateOptions{Name: "Backup Custom", TypeKey: "custom", Config: customProviderConfig()})
	if err != nil {
		test.Fatalf("create provider: %v", err)
	}
	added, err := handler.gormCredentialService.Add(ctx, credential.AddOptions{ProviderID: custom.ID, Label: "custom key", Data: map[string]any{"api_key": "custom-secret"}})
	if err != nil {
		test.Fatalf("add credential: %v", err)
	}
	virtualModel := &models.VirtualModel{Name: "Backup Virtual", Models: []models.VirtualModelEntry{{ModelID: models.ModelId(custom.ID + "/some-model")}}}
	if err := handler.gormVirtualService.Create(ctx, virtualModel); err != nil {
		test.Fatalf("create virtual model: %v", err)
	}
	minted, err := handler.gormTokenService.Create(ctx, token.CreateOptions{Name: "client", Rules: models.AccessRules{
		AllowAllModels:   true,
		CredentialScopes: []models.CredentialScope{{ProviderID: custom.ID, CredentialIDs: []string{added.ID}}},
	}})
	if err != nil {
		test.Fatalf("create token: %v", err)
	}
	return seededRouter{pluginID: pluginID, customID: custom.ID, credentialID: added.ID, tokenID: minted.ID, tokenSecret: minted.Token, virtualModelID: virtualModel.ID}
}

func clearEverything(test *testing.T, handler *Handler) {
	test.Helper()
	ctx := context.Background()
	plugins, err := handler.luaService.ListSQLite(ctx)
	if err != nil {
		test.Fatalf("list plugins: %v", err)
	}
	for _, plugin := range plugins {
		if err := handler.luaService.DeleteSQLite(ctx, plugin.ID); err != nil {
			test.Fatalf("delete plugin %s: %v", plugin.ID, err)
		}
	}
	repositories, err := handler.repositoryService.List()
	if err != nil {
		test.Fatalf("list repositories: %v", err)
	}
	for _, repository := range repositories {
		if repository.Builtin {
			continue
		}
		if err := handler.repositoryService.Remove(repository.ID); err != nil {
			test.Fatalf("remove repository %s: %v", repository.ID, err)
		}
	}
	providers, err := handler.gormProviderService.List(ctx)
	if err != nil {
		test.Fatalf("list providers: %v", err)
	}
	for _, instance := range providers {
		if err := handler.gormProviderService.Delete(ctx, instance.ID); err != nil {
			test.Fatalf("delete provider %s: %v", instance.ID, err)
		}
	}
	if err := handler.gormProviderService.SyncDefaultProviders(ctx); err != nil {
		test.Fatalf("sync default providers: %v", err)
	}
	orphans, err := handler.gormCredentialService.ListOrphans(ctx)
	if err != nil {
		test.Fatalf("list orphan credentials: %v", err)
	}
	for _, orphan := range orphans {
		if err := handler.gormCredentialService.DeleteOrphan(ctx, orphan.ID); err != nil {
			test.Fatalf("delete orphan credential %s: %v", orphan.ID, err)
		}
	}
	virtualModels, err := handler.gormVirtualService.List(ctx)
	if err != nil {
		test.Fatalf("list virtual models: %v", err)
	}
	for _, virtualModel := range virtualModels {
		if err := handler.gormVirtualService.Delete(ctx, virtualModel.ID); err != nil {
			test.Fatalf("delete virtual model %s: %v", virtualModel.ID, err)
		}
	}
	tokens, err := handler.gormTokenService.List(ctx)
	if err != nil {
		test.Fatalf("list tokens: %v", err)
	}
	for _, tokenRecord := range tokens {
		if err := handler.gormTokenService.Delete(ctx, tokenRecord.ID); err != nil {
			test.Fatalf("delete token %s: %v", tokenRecord.ID, err)
		}
	}
	if err := handler.proxyService.ClearPools(ctx); err != nil {
		test.Fatalf("clear proxy pools: %v", err)
	}
}

// TestBackupRoundTripRestoresEverything exports everything encrypted with the
// router key, clears the router and imports the file into it: plugins,
// providers, credentials, virtual models and tokens come back under their
// identifiers, and the token keeps its secret.
func TestBackupRoundTripRestoresEverything(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	seeded := seedRouter(test, handler)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsRouterKey})
	entries := archiveEntries(test, archive)
	if strings.Contains(string(entries["data.json"]), "custom-secret") {
		test.Fatal("an encrypted backup carries the credential in plain text")
	}
	if got := string(entries["plugins/"+datamanagement.PluginSourceFileName(seeded.pluginID)]); got != archivePluginSource {
		test.Fatalf("archived plugin source: got %q", got)
	}

	clearEverything(test, handler)
	importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})

	plugin, err := handler.luaService.GetSQLite(ctx, seeded.pluginID)
	if err != nil || plugin.Version != "1.2.3" {
		test.Fatalf("restored plugin: %+v, %v", plugin, err)
	}
	pluginProvider, err := handler.gormProviderService.Get(ctx, "archive-type")
	if err != nil || pluginProvider.Config["region"] != "eu" {
		test.Fatalf("restored plugin provider: %+v, %v", pluginProvider, err)
	}
	restoredCredential, err := handler.gormCredentialService.Get(ctx, seeded.credentialID)
	if err != nil || restoredCredential.Data["api_key"] != "custom-secret" || restoredCredential.ProviderID != seeded.customID {
		test.Fatalf("restored credential: %+v, %v", restoredCredential, err)
	}
	if _, err := handler.gormVirtualService.Get(ctx, seeded.virtualModelID); err != nil {
		test.Fatalf("restored virtual model: %v", err)
	}
	validated, err := handler.gormTokenService.Validate(ctx, seeded.tokenSecret)
	if err != nil || validated.ID != seeded.tokenID {
		test.Fatalf("restored token with the old secret: %+v, %v", validated, err)
	}
	scopes := validated.Rules.CredentialScopes
	if len(scopes) != 1 || len(scopes[0].CredentialIDs) != 1 || scopes[0].CredentialIDs[0] != seeded.credentialID {
		test.Fatalf("restored token scopes: %+v", scopes)
	}
}

// TestBackupReimportChangesNothing imports the same file twice: the second
// preview reports nothing to create or update, and no credential doubles.
func TestBackupReimportChangesNothing(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	seedRouter(test, handler)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsPlain})
	before, err := handler.gormCredentialService.ListAll(ctx)
	if err != nil {
		test.Fatalf("list credentials: %v", err)
	}
	for attempt := range 2 {
		preview := previewBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
		created := countOf(preview.Sections, func(item datamanagement.ItemCounts) int { return item.Created })
		updated := countOf(preview.Sections, func(item datamanagement.ItemCounts) int { return item.Updated })
		if created != 0 || updated != 0 {
			test.Fatalf("attempt %d: preview of the router's own backup: %d created, %d updated: %+v", attempt, created, updated, preview.Sections)
		}
		importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
	}
	after, err := handler.gormCredentialService.ListAll(ctx)
	if err != nil {
		test.Fatalf("list credentials: %v", err)
	}
	if len(after) != len(before) {
		test.Fatalf("credentials after two imports: got %d, want %d", len(after), len(before))
	}
}

// TestBackupMatchesCredentialsByData imports a credential the router already
// holds under another identifier: it lands on the stored row, and the token
// that names it follows to that row.
func TestBackupMatchesCredentialsByData(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	seeded := seedRouter(test, handler)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsPlain})
	if err := handler.gormCredentialService.Delete(ctx, seeded.credentialID); err != nil {
		test.Fatalf("delete credential: %v", err)
	}
	again, err := handler.gormCredentialService.Add(ctx, credential.AddOptions{ProviderID: seeded.customID, Label: "pasted again", Data: map[string]any{"api_key": "custom-secret"}})
	if err != nil {
		test.Fatalf("add credential: %v", err)
	}
	importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
	credentials, err := handler.gormCredentialService.ListByProvider(ctx, seeded.customID)
	if err != nil || len(credentials) != 1 || credentials[0].ID != again.ID || credentials[0].Label != "custom key" {
		test.Fatalf("credentials after import: %+v, %v", credentials, err)
	}
	validated, err := handler.gormTokenService.Validate(ctx, seeded.tokenSecret)
	if err != nil || validated.Rules.CredentialScopes[0].CredentialIDs[0] != again.ID {
		test.Fatalf("token after import: %+v, %v", validated, err)
	}
}

// TestBackupRestoreRemovesWhatTheFileLacks restores a file: a provider
// created after the export goes, a merge keeps it.
func TestBackupRestoreRemovesWhatTheFileLacks(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	seedRouter(test, handler)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsRouterKey})
	extra, err := handler.gormProviderService.Create(ctx, provider.CreateOptions{Name: "Added Later", TypeKey: "custom", Config: customProviderConfig()})
	if err != nil {
		test.Fatalf("create provider: %v", err)
	}
	importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
	if _, err := handler.gormProviderService.Get(ctx, extra.ID); err != nil {
		test.Fatalf("merge removed a provider: %v", err)
	}
	preview := previewBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportRestore})
	if removed := countOf(preview.Sections, func(item datamanagement.ItemCounts) int { return item.Removed }); removed != 1 {
		test.Fatalf("restore preview removes %d items, want 1: %+v", removed, preview.Sections)
	}
	importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportRestore})
	if _, err := handler.gormProviderService.Get(ctx, extra.ID); err == nil {
		test.Fatal("restore kept a provider the backup lacks")
	}
}

// TestBackupWithoutSecretsKeepsStoredSecrets exports without secrets: the
// file carries no credentials and no tokens, and even a restore keeps the
// stored ones.
func TestBackupWithoutSecretsKeepsStoredSecrets(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	seeded := seedRouter(test, handler)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsNone})
	data := string(archiveEntries(test, archive)["data.json"])
	if strings.Contains(data, "custom-secret") || strings.Contains(data, `"tokens"`) {
		test.Fatalf("a backup without secrets carries secrets: %s", data)
	}
	importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportRestore})
	if _, err := handler.gormCredentialService.Get(ctx, seeded.credentialID); err != nil {
		test.Fatalf("restore without secrets removed a credential: %v", err)
	}
	if _, err := handler.gormTokenService.Validate(ctx, seeded.tokenSecret); err != nil {
		test.Fatalf("restore without secrets removed a token: %v", err)
	}
}

// TestBackupPasswordProtectsSecrets exports with a password: the import asks
// for it, refuses a wrong one and opens with the right one.
func TestBackupPasswordProtectsSecrets(test *testing.T) {
	handler, mux := wiredDataMux(test)
	seedRouter(test, handler)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsPassword, Password: "correct horse"})
	options := datamanagement.ImportOptions{Mode: datamanagement.ImportMerge}
	for password, code := range map[string]string{"": errorCodeBackupPasswordRequired, "wrong": errorCodeBackupPasswordWrong} {
		response := uploadBackup(test, mux, "import/preview", archive, password, options)
		var body models.ErrorResponse
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusUnprocessableEntity || body.Code != code {
			test.Fatalf("password %q: got %d %+v, want %s", password, response.Code, body, code)
		}
	}
	preview := previewBackup(test, mux, archive, "correct horse", options)
	if preview.Backup.Secrets != datamanagement.SecretsPassword {
		test.Fatalf("preview secrets mode: got %q", preview.Backup.Secrets)
	}
}

// TestBackupOfAnotherRouterIsRefused reads a backup sealed with another key.
func TestBackupOfAnotherRouterIsRefused(test *testing.T) {
	_, mux := wiredDataMux(test)
	foreign, err := credentialcipher.New(bytes.Repeat([]byte{0x77}, credentialcipher.KeySize))
	if err != nil {
		test.Fatalf("build cipher: %v", err)
	}
	check, err := foreign.Seal([]byte(`"llm-router-backup"`))
	if err != nil {
		test.Fatalf("seal check: %v", err)
	}
	manifest, err := json.Marshal(map[string]any{
		"format": "llm-router-backup", "version": 1, "sections": []string{},
		"secrets": map[string]any{"mode": "router_key", "check": check},
	})
	if err != nil {
		test.Fatalf("encode manifest: %v", err)
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for name, content := range map[string][]byte{"manifest.json": manifest, "data.json": []byte(`{}`)} {
		entry, err := writer.Create(name)
		if err != nil {
			test.Fatalf("create %s: %v", name, err)
		}
		if _, err := entry.Write(content); err != nil {
			test.Fatalf("write %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		test.Fatalf("close archive: %v", err)
	}
	response := uploadBackup(test, mux, "import/preview", archive.Bytes(), "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
	var body models.ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusUnprocessableEntity || body.Code != errorCodeBackupKeyMismatch {
		test.Fatalf("foreign backup: got %d %s", response.Code, response.Body.String())
	}
}

// TestBackupOfOneProviderCarriesItsPlugin exports one provider: the file holds
// that provider, the plugin serving it and no other provider.
func TestBackupOfOneProviderCarriesItsPlugin(test *testing.T) {
	handler, mux := wiredDataMux(test)
	seeded := seedRouter(test, handler)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{ProviderIDs: []string{"archive-type"}, Secrets: datamanagement.SecretsRouterKey})
	preview := previewBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
	sections := preview.Backup.Sections
	if len(sections) != 3 || sections[0] != datamanagement.SectionPlugins || sections[2] != datamanagement.SectionProviders {
		test.Fatalf("sections of a provider backup: %v", sections)
	}
	data := string(archiveEntries(test, archive)["data.json"])
	if strings.Contains(data, "Backup Custom") || !strings.Contains(data, seeded.pluginID) {
		test.Fatalf("provider backup content: %s", data)
	}
}

// TestBackupRestoreRemovesAPluginWithItsProviders restores a file made before
// a plugin was installed. Removing the plugin deletes its provider, and the
// import counts that provider as removed instead of failing to delete it again.
func TestBackupRestoreRemovesAPluginWithItsProviders(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsRouterKey})
	pluginID := seedConfiguredPluginProvider(test, handler)
	preview := previewBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportRestore})
	if removed := countOf(preview.Sections, func(item datamanagement.ItemCounts) int { return item.Removed }); removed != 2 {
		test.Fatalf("restore preview removes %d items, want the plugin and its provider: %+v", removed, preview.Sections)
	}
	importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportRestore})
	if _, err := handler.luaService.GetSQLite(ctx, pluginID); err == nil {
		test.Fatal("restore kept a plugin the backup lacks")
	}
	if _, err := handler.gormProviderService.Get(ctx, "archive-type"); err == nil {
		test.Fatal("restore kept the provider of a removed plugin")
	}
}

// fakeStore serves a plugin store with the archive plugin. source is what the
// store serves now.
type fakeStore struct {
	server *httptest.Server
	source string
}

const fakeStorePluginPath = "llm-router-plugins/archive.lua"

func newFakeStore(test *testing.T) *fakeStore {
	test.Helper()
	store := &fakeStore{source: archivePluginSource}
	store.server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/index.json":
			_, _ = writer.Write([]byte(`{"title":"Fake","plugins":["archive.lua"]}`))
		case "/archive.lua":
			_, _ = writer.Write([]byte(store.source))
		default:
			http.NotFound(writer, request)
		}
	}))
	test.Cleanup(store.server.Close)
	return store
}

// installFromStore adds the fake store and installs its plugin with a
// configured default provider. It returns the repository ID.
func installFromStore(test *testing.T, handler *Handler, store *fakeStore) string {
	test.Helper()
	handler.repositoryService.SetHTTPClient(store.server.Client())
	ctx := context.Background()
	repository, err := handler.repositoryService.AddRepo(ctx, store.server.URL+"/index.json")
	if err != nil {
		test.Fatalf("add repository: %v", err)
	}
	source, err := handler.repositoryService.FetchFile(ctx, repository.ID, fakeStorePluginPath)
	if err != nil {
		test.Fatalf("fetch plugin: %v", err)
	}
	if _, err := handler.luaService.InstallSQLite(ctx, source, luaplugin.PluginOrigin{RepoID: repository.ID, Path: fakeStorePluginPath}); err != nil {
		test.Fatalf("install: %v", err)
	}
	if err := handler.gormProviderService.SyncDefaultProviders(ctx); err != nil {
		test.Fatalf("seed plugin provider: %v", err)
	}
	if _, err := handler.gormProviderService.Update(ctx, "archive-type", provider.UpdateOptions{Name: "Archive Test", Config: map[string]any{"region": "eu"}}); err != nil {
		test.Fatalf("configure plugin provider: %v", err)
	}
	return repository.ID
}

// TestBackupStorePluginInstallsFromItsStore exports a store plugin: the file
// names the plugin and its store without the source, and an import into an
// empty router adds the store and installs the plugin from it.
func TestBackupStorePluginInstallsFromItsStore(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	store := newFakeStore(test)
	repositoryID := installFromStore(test, handler, store)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsRouterKey})
	entries := archiveEntries(test, archive)
	if len(entries) != 2 {
		test.Fatalf("a store plugin travels with its source: %d entries", len(entries))
	}
	if !strings.Contains(string(entries["data.json"]), store.server.URL) {
		test.Fatalf("the backup lacks the store: %s", entries["data.json"])
	}

	clearEverything(test, handler)
	importBackup(test, mux, archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
	plugins, err := handler.luaService.ListSQLite(ctx)
	if err != nil || len(plugins) != 1 || plugins[0].Origin.RepoID != repositoryID || plugins[0].Origin.Path != fakeStorePluginPath {
		test.Fatalf("plugins after import: %+v, %v", plugins, err)
	}
	pluginProvider, err := handler.gormProviderService.Get(ctx, "archive-type")
	if err != nil || pluginProvider.Config["region"] != "eu" {
		test.Fatalf("restored plugin provider: %+v, %v", pluginProvider, err)
	}
}

// TestBackupStorePluginAllowsChangedPermissions imports a store plugin whose
// store version asks for another host: permissions are informational, so the
// import succeeds and installs the plugin.
func TestBackupStorePluginAllowsChangedPermissions(test *testing.T) {
	handler, mux := wiredDataMux(test)
	store := newFakeStore(test)
	installFromStore(test, handler, store)
	archive := exportBackup(test, mux, datamanagement.ExportOptions{Secrets: datamanagement.SecretsRouterKey})
	clearEverything(test, handler)
	store.source = strings.Replace(archivePluginSource, `hosts = { "example.com" }`, `hosts = { "example.com", "other.example.com" }`, 1)
	response := uploadBackup(test, mux, "import", archive, "", datamanagement.ImportOptions{Mode: datamanagement.ImportMerge})
	var result datamanagement.ImportResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Failure != nil {
		test.Fatalf("import with changed permissions: %d %s", response.Code, response.Body.String())
	}
	if plugins, err := handler.luaService.ListSQLite(context.Background()); err != nil || len(plugins) != 1 {
		test.Fatalf("plugins after import: %+v, %v", plugins, err)
	}
}

// TestOrphanCredentialsEndpoints verifies that uninstalling a plugin leaves
// its credentials as orphans that can be listed and deleted through the
// data endpoints, while active credentials cannot be deleted there.
func TestOrphanCredentialsEndpoints(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	seeded := seedRouter(test, handler)

	if err := handler.luaService.DeleteSQLite(ctx, seeded.pluginID); err != nil {
		test.Fatalf("delete plugin: %v", err)
	}

	listed := serveData(test, mux, http.MethodGet, "/api/llm-router/dashboard/data/orphans/credentials", "", nil)
	if listed.Code != http.StatusOK {
		test.Fatalf("list orphans: got %d (%s)", listed.Code, listed.Body.String())
	}
	var orphans []models.OrphanCredential
	if err := json.Unmarshal(listed.Body.Bytes(), &orphans); err != nil {
		test.Fatalf("decode orphans: %v", err)
	}
	if len(orphans) != 1 || orphans[0].ProviderID != "archive-type" || orphans[0].Label != "key" {
		test.Fatalf("orphans = %+v, want 1 orphan for archive-type", orphans)
	}

	// Active credential cannot be deleted via orphan endpoint.
	if got := serveData(test, mux, http.MethodDelete, "/api/llm-router/dashboard/data/orphans/credentials/"+url.PathEscape(seeded.credentialID), "", nil); got.Code != http.StatusBadRequest {
		test.Fatalf("delete active credential as orphan: got %d, want 400", got.Code)
	}
	// Missing credential returns 404.
	if got := serveData(test, mux, http.MethodDelete, "/api/llm-router/dashboard/data/orphans/credentials/missing", "", nil); got.Code != http.StatusNotFound {
		test.Fatalf("delete missing orphan: got %d, want 404", got.Code)
	}
	// Deleting the orphan succeeds.
	if got := serveData(test, mux, http.MethodDelete, "/api/llm-router/dashboard/data/orphans/credentials/"+url.PathEscape(orphans[0].ID), "", nil); got.Code != http.StatusOK {
		test.Fatalf("delete orphan: got %d (%s)", got.Code, got.Body.String())
	}
	after := serveData(test, mux, http.MethodGet, "/api/llm-router/dashboard/data/orphans/credentials", "", nil)
	var remaining []models.OrphanCredential
	if err := json.Unmarshal(after.Body.Bytes(), &remaining); err != nil || len(remaining) != 0 {
		test.Fatalf("orphans after delete: %+v (%v)", remaining, err)
	}
}

// TestCacheClearEndpoint clears rebuildable caches without failing.
func TestCacheClearEndpoint(test *testing.T) {
	_, mux := wiredDataMux(test)
	if got := serveData(test, mux, http.MethodPost, "/api/llm-router/dashboard/data/cache/clear", "", nil); got.Code != http.StatusOK {
		test.Fatalf("clear cache: got %d (%s)", got.Code, got.Body.String())
	}
}

func TestPluginSourceDownload(test *testing.T) {
	handler, mux := wiredDataMux(test)
	record, err := handler.luaService.InstallSQLite(context.Background(), []byte(archivePluginSource), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		test.Fatalf("install: %v", err)
	}
	got := serveData(test, mux, http.MethodGet, "/api/llm-router/dashboard/plugins/"+url.PathEscape(record.ID)+"/source", "", nil)
	if got.Code != http.StatusOK {
		test.Fatalf("source: got %d (%s)", got.Code, got.Body.String())
	}
	if got.Body.String() != archivePluginSource {
		test.Fatalf("source body: got %q", got.Body.String())
	}
	if missing := serveData(test, mux, http.MethodGet, "/api/llm-router/dashboard/plugins/"+url.PathEscape("tester/none")+"/source", "", nil); missing.Code != http.StatusNotFound {
		test.Fatalf("missing source: got %d", missing.Code)
	}
}

// seedConfiguredPluginProvider installs the archive plugin, seeds its
// default row, and gives the row a setting and a credential. It returns the
// plugin ID.
func seedConfiguredPluginProvider(test *testing.T, handler *Handler) string {
	test.Helper()
	ctx := context.Background()
	installed, err := handler.luaService.InstallSQLite(ctx, []byte(archivePluginSource), luaplugin.PluginOrigin{Manual: true})
	if err != nil {
		test.Fatalf("install: %v", err)
	}
	if err := handler.gormProviderService.SyncDefaultProviders(ctx); err != nil {
		test.Fatalf("seed plugin provider: %v", err)
	}
	if _, err := handler.gormProviderService.Update(ctx, "archive-type", provider.UpdateOptions{Name: "Archive Test", Config: map[string]any{"region": "eu"}}); err != nil {
		test.Fatalf("configure plugin provider: %v", err)
	}
	if _, err := handler.gormCredentialService.Add(ctx, credential.AddOptions{ProviderID: "archive-type", Label: "key", Data: map[string]any{"api_key": "value"}}); err != nil {
		test.Fatalf("add credential: %v", err)
	}
	return installed.ID
}

// requireDefaultPluginProvider asserts the archive plugin row is listed for
// the dashboard with default settings and no credentials.
func requireDefaultPluginProvider(test *testing.T, handler *Handler, mux *http.ServeMux) {
	test.Helper()
	ctx := context.Background()
	instance, err := handler.gormProviderService.Get(ctx, "archive-type")
	if err != nil {
		test.Fatalf("plugin provider row: %v", err)
	}
	if !instance.IsUIReadonly || instance.Config["region"] != nil {
		test.Fatalf("plugin provider row = readonly %v, config %v; want a default row", instance.IsUIReadonly, instance.Config)
	}
	credentials, err := handler.gormCredentialService.ListByProvider(ctx, "archive-type")
	if err != nil || len(credentials) != 0 {
		test.Fatalf("plugin provider credentials = %v, %v; want none", credentials, err)
	}
	listed := serveData(test, mux, http.MethodGet, "/api/llm-router/dashboard/providers", "", nil)
	if listed.Code != http.StatusOK {
		test.Fatalf("providers list: got %d (%s)", listed.Code, listed.Body.String())
	}
	var items []map[string]any
	if err := json.Unmarshal(listed.Body.Bytes(), &items); err != nil {
		test.Fatalf("decode providers list: %v (%s)", err, listed.Body.String())
	}
	for _, item := range items {
		if item["id"] == "archive-type" {
			return
		}
	}
	test.Fatalf("providers list %s misses archive-type", listed.Body.String())
}

// TestProviderPurgeKeepsPluginProvider purges a plugin-backed provider: its
// settings and credentials leave, the provider stays listed without a
// restart or a plugin reinstall.
func TestProviderPurgeKeepsPluginProvider(test *testing.T) {
	handler, mux := wiredDataMux(test)
	seedConfiguredPluginProvider(test, handler)
	if got := serveData(test, mux, http.MethodDelete, "/api/llm-router/dashboard/providers/archive-type/purge", "", nil); got.Code != http.StatusOK {
		test.Fatalf("purge: got %d (%s)", got.Code, got.Body.String())
	}
	requireDefaultPluginProvider(test, handler, mux)
}

// TestProviderPurgeRemovesCustomProvider purges a custom provider: it has no
// default row and leaves with its data.
func TestProviderPurgeRemovesCustomProvider(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	instance, err := handler.gormProviderService.Create(ctx, provider.CreateOptions{Name: "Purged Custom", TypeKey: "custom", Config: customProviderConfig()})
	if err != nil {
		test.Fatalf("create provider: %v", err)
	}
	if got := serveData(test, mux, http.MethodDelete, "/api/llm-router/dashboard/providers/"+url.PathEscape(instance.ID)+"/purge", "", nil); got.Code != http.StatusOK {
		test.Fatalf("purge: got %d (%s)", got.Code, got.Body.String())
	}
	if _, err := handler.gormProviderService.Get(ctx, instance.ID); err == nil {
		test.Fatal("custom provider after purge still present, want it removed")
	}
}

func customProviderConfig() map[string]any {
	return map[string]any{"base_url": "https://api.example.com/v1"}
}

func TestDataClearEndpoints(test *testing.T) {
	handler, mux := wiredDataMux(test)
	ctx := context.Background()
	if _, err := handler.gormTokenService.Create(ctx, token.CreateOptions{Name: "clear-me", Rules: models.AccessRules{AllowAllModels: true}}); err != nil {
		test.Fatalf("create token: %v", err)
	}
	listed := serveData(test, mux, http.MethodGet, "/api/llm-router/dashboard/data/clear", "", nil)
	if listed.Code != http.StatusOK {
		test.Fatalf("GET data/clear: got %d (%s)", listed.Code, listed.Body.String())
	}
	var stats []datamanagement.ClearStats
	if err := json.Unmarshal(listed.Body.Bytes(), &stats); err != nil {
		test.Fatalf("decode clear stats: %v", err)
	}
	foundTokens := false
	for _, entry := range stats {
		if entry.Category == datamanagement.ClearTokens {
			foundTokens = true
			if entry.Count != 1 {
				test.Fatalf("tokens clear count = %d, want 1", entry.Count)
			}
		}
	}
	if !foundTokens {
		test.Fatalf("clear stats missing tokens: %+v", stats)
	}
	if got := serveData(test, mux, http.MethodPost, "/api/llm-router/dashboard/data/unknown/clear", "", nil); got.Code != http.StatusBadRequest {
		test.Fatalf("POST unknown clear: got %d, want 400", got.Code)
	}
	if got := serveData(test, mux, http.MethodPost, "/api/llm-router/dashboard/data/tokens/clear", "", nil); got.Code != http.StatusOK {
		test.Fatalf("POST tokens clear: got %d (%s)", got.Code, got.Body.String())
	}
	if tokens, err := handler.gormTokenService.List(ctx); err != nil || len(tokens) != 0 {
		test.Fatalf("tokens after clear = %d, %v; want 0", len(tokens), err)
	}
}
