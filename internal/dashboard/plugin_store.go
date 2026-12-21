package dashboard

import (
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
	"github.com/TheSlopMachine/llm-router/internal/services/pluginrepo"
)

// maxConcurrentStoreFetches bounds parallel repository and file fetches so
// large plugin catalogs cannot spawn unbounded goroutines or connections.
const maxConcurrentStoreFetches = 8

type repositoryView struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	URL         string     `json:"url"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Builtin     bool       `json:"builtin"`
	SyncedAt    *time.Time `json:"synced_at,omitempty"`
}

func toRepositoryView(record *pluginrepo.RepoRecord) repositoryView {
	url := record.SourceURL
	if url == "" {
		url = record.IndexURL
	}
	return repositoryView{
		ID:          record.ID,
		Kind:        record.Kind,
		URL:         url,
		Title:       record.Title,
		Description: record.Description,
		Builtin:     record.Builtin,
		SyncedAt:    record.SyncedAt,
	}
}

// apiReposList lists added plugin repositories.
// @Summary      List plugin repositories
// @Description  Returns all added plugin repositories.
// @Tags         PluginStore
// @Produce      json
// @Success      200 {array} object{id=string,url=string,title=string,description=string,builtin=bool}
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-repos [get]
func (h *Handler) apiReposList(w http.ResponseWriter, r *http.Request) {
	records, err := h.repositoryService.List()
	if err != nil {
		h.logError("Repository listing fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]repositoryView, 0, len(records))
	for _, record := range records {
		out = append(out, toRepositoryView(record))
	}
	h.json(w, http.StatusOK, out)
}

// apiReposAdd adds a repository from a repository or index URL.
// @Summary      Add plugin repository
// @Description  Adds a plugin repository from a repository or index URL.
// @Tags         PluginStore
// @Accept       json
// @Produce      json
// @Param        body body object{url=string} true "Repository or index URL"
// @Success      200 {object} object{id=string,url=string,title=string,description=string}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-repos [post]
func (h *Handler) apiReposAdd(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	ctx := r.Context()
	record, err := h.repositoryService.AddRepo(ctx, body.URL)
	if err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.logInfo("Repository added", "repository_id", record.ID)
	h.json(w, http.StatusOK, toRepositoryView(record))
}

// apiReposDelete removes a repository.
// @Summary      Remove plugin repository
// @Description  Removes a plugin repository.
// @Tags         PluginStore
// @Produce      json
// @Param        id path string true "Repository ID"
// @Success      200 {object} object{message=string}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      403 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-repos/{id} [delete]
func (h *Handler) apiReposDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.repositoryService.Remove(id); err != nil {
		if errors.Is(err, pluginrepo.ErrBuiltinRepoProtected) {
			h.jsonErr(w, http.StatusForbidden, err.Error())
			return
		}
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.logInfo("Repository removed", "repository_id", id)
	h.json(w, http.StatusOK, map[string]string{"message": "repository removed"})
}

// apiReposFiles lists plugin files with manifests for one repository.
// @Summary      List repository files
// @Description  Lists plugin files with manifests for one repository.
// @Tags         PluginStore
// @Produce      json
// @Param        id path string true "Repository ID"
// @Success      200 {array} object{repo_id=string,path=string,version=string,installed=bool}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-repos/{id}/files [get]
func (h *Handler) apiReposFiles(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	files, err := h.repositoryService.ListPluginFiles(r.Context(), id)
	if err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.json(w, http.StatusOK, h.describeFiles(r, id, files))
}

// apiStoreSearch aggregates plugin files across all repositories.
// @Summary      Search plugin store
// @Description  Aggregates plugin files across all repositories.
// @Tags         PluginStore
// @Produce      json
// @Success      200 {object} object{repos=array}
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-store/search [get]
func (h *Handler) apiStoreSearch(w http.ResponseWriter, r *http.Request) {
	repositories, err := h.repositoryService.List()
	if err != nil {
		h.logError("Plugin store search fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type repositoryResult struct {
		view  repositoryView
		files []storeFileView
		err   string
	}
	results := make([]repositoryResult, len(repositories))
	runBounded(len(repositories), maxConcurrentStoreFetches, func(index int) {
		record := repositories[index]
		indexDocument, err := h.repositoryService.GetIndex(r.Context(), record.ID)
		view := toRepositoryView(record)
		if err != nil {
			results[index] = repositoryResult{view: view, err: err.Error()}
			return
		}
		if indexDocument.Title != "" {
			view.Title = indexDocument.Title
		}
		if indexDocument.Description != "" {
			view.Description = indexDocument.Description
		}
		results[index] = repositoryResult{view: view, files: h.describeFiles(r, record.ID, indexDocument.Files)}
	})
	out := make([]map[string]any, 0, len(repositories))
	for _, result := range results {
		if result.files == nil {
			result.files = []storeFileView{}
		}
		out = append(out, map[string]any{
			"repo": result.view, "files": result.files, "error": result.err,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		a, _ := out[i]["repo"].(repositoryView)
		b, _ := out[j]["repo"].(repositoryView)
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.ID < b.ID
	})
	h.json(w, http.StatusOK, map[string]any{"repos": out})
}

type storeFileView struct {
	RepoID           string                      `json:"repo_id"`
	Path             string                      `json:"path"`
	DisplayName      string                      `json:"display_name"`
	Author           string                      `json:"author"`
	Version          string                      `json:"version"`
	Description      string                      `json:"description"`
	Permissions      *luaplugin.Permissions      `json:"permissions"`
	Compatibility    *luaplugin.APICompatibility `json:"compatibility,omitempty"`
	Subsystems       []string                    `json:"subsystems"`
	IconURL          string                      `json:"icon_url"`
	Installed        bool                        `json:"installed"`
	InstalledVersion string                      `json:"installed_version"`
	UpdateAvailable  bool                        `json:"update_available"`
	Error            string                      `json:"error,omitempty"`
}

func runBounded(count, limit int, work func(index int)) {
	if count <= 0 {
		return
	}
	workers := min(count, limit)
	if workers <= 1 {
		for index := range count {
			work(index)
		}
		return
	}
	jobs := make(chan int, count)
	for index := range count {
		jobs <- index
	}
	close(jobs)
	var waitGroup sync.WaitGroup
	waitGroup.Add(workers)
	for range workers {
		go func() {
			defer waitGroup.Done()
			for index := range jobs {
				work(index)
			}
		}()
	}
	waitGroup.Wait()
}

func (h *Handler) describeFiles(r *http.Request, repoID string, files []pluginrepo.RepoFile) []storeFileView {
	out := make([]storeFileView, len(files))
	runBounded(len(files), maxConcurrentStoreFetches, func(index int) {
		file := files[index]
		view := storeFileView{RepoID: repoID, Path: file.Path, Subsystems: []string{}}
		if cached, ok := h.repositoryService.HeadVersion(r.Context(), repoID, file.Path); ok {
			if cached.Error != "" {
				view.Error = cached.Error
				out[index] = view
				return
			}
			view.DisplayName = cached.DisplayName
			view.Author = cached.Author
			view.Version = cached.Version
			view.Description = cached.Description
			view.Compatibility = cached.Compatibility
			view.Permissions = cached.Permissions
			view.Subsystems = cached.Subsystems
			view.IconURL = cached.IconURL
			if cached.PluginID != "" {
				if existing, err := h.luaService.GetSQLite(r.Context(), cached.PluginID); err == nil && existing != nil {
					view.Installed = true
					view.InstalledVersion = existing.Version
					if cached.Compatibility != nil && cached.Compatibility.Compatible {
						if comparison, comparisonError := luaplugin.CompareVersions(cached.Version, existing.Version); comparisonError == nil && comparison > 0 {
							view.UpdateAvailable = true
						}
					}
				}
			}
			out[index] = view
			return
		}
		source, err := h.repositoryService.FetchFile(r.Context(), repoID, file.Path)
		if err != nil {
			view.Error = err.Error()
			out[index] = view
			return
		}
		manifest, err := luaplugin.ParseManifest(source)
		if err != nil {
			view.Error = "manifest: " + err.Error()
			out[index] = view
			return
		}
		view.DisplayName = manifest.Name
		view.Author = manifest.Author()
		view.Version = manifest.Version
		view.Description = manifest.Description
		view.Subsystems = []string{}
		compatibility := luaplugin.Compatibility(manifest.API)
		view.Compatibility = &compatibility
		permissions := manifest.Permissions(nil)
		view.Permissions = &permissions
		if compatibility.Compatible {
			libraries, libraryError := h.repositoryService.Libraries(r.Context(), repoID)
			if libraryError != nil {
				h.logDebug("Store libraries not read", "repository_id", repoID, "error", libraryError)
			}
			if description, err := h.luaService.Describe(r.Context(), source, luaplugin.PluginOrigin{RepoID: repoID, Path: file.Path}, libraries); err == nil {
				view.Subsystems = description.Subsystems
				view.IconURL = description.Icon
			} else {
				h.logDebug("Plugin description fails", "repository_id", repoID, "path", file.Path, "error", err)
			}
		}
		if manifest.ID != "" {
			if existing, err := h.luaService.GetSQLite(r.Context(), manifest.ID); err == nil && existing != nil {
				view.Installed = true
				view.InstalledVersion = existing.Version
				if compatibility.Compatible {
					if comparison, comparisonError := luaplugin.CompareVersions(manifest.Version, existing.Version); comparisonError == nil && comparison > 0 {
						view.UpdateAvailable = true
					}
				}
			}
		}
		out[index] = view
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// apiPluginsInstallFromRepo downloads a file and installs it.
// @Summary      Install plugin from repository
// @Description  Downloads a plugin file and installs it. With permissions_digest set, the file must request exactly the permissions the operator approved.
// @Tags         Plugins
// @Accept       json
// @Produce      json
// @Param        body body object{repo_id=string,path=string,permissions_digest=string} true "Plugin location and approved permissions"
// @Success      200 {object} object{id=string,version=string}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      409 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugins/install-from-repo [post]
func (h *Handler) apiPluginsInstallFromRepo(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RepoID            string `json:"repo_id"`
		Path              string `json:"path"`
		Commit            string `json:"commit"`
		PermissionsDigest string `json:"permissions_digest"`
	}
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	if body.RepoID == "" || body.Path == "" {
		h.jsonErr(w, http.StatusBadRequest, "repo_id and path are required")
		return
	}
	source, err := h.repositoryService.FetchFileAtCommit(r.Context(), body.RepoID, body.Path, body.Commit)
	if err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	resolvedCommit := body.Commit
	if resolvedCommit == "" {
		if head, ok := h.repositoryService.HeadVersion(r.Context(), body.RepoID, body.Path); ok && head.CommitHash != "" {
			resolvedCommit = head.CommitHash
		}
	}
	record, ok := h.installPlugin(w, r, luaplugin.InstallRequest{
		Source:         source,
		Origin:         luaplugin.PluginOrigin{RepoID: body.RepoID, Path: body.Path, Commit: resolvedCommit},
		ApprovedDigest: body.PermissionsDigest,
	})
	if !ok {
		return
	}
	h.logInfo("Plugin installed from repository", "plugin_id", record.ID, "repository_id", body.RepoID)
	h.writePluginView(w, r, record)
}

// apiStoreUpdates lists installed repo-backed plugins with newer upstream versions.
// @Summary      Check plugin updates
// @Description  Lists installed repository plugins with newer upstream versions.
// @Tags         PluginStore
// @Produce      json
// @Success      200 {object} object{updates=array}
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-store/updates [get]
func (h *Handler) apiStoreUpdates(w http.ResponseWriter, r *http.Request) {
	installed, err := h.luaService.ListSQLite(r.Context())
	if err != nil {
		h.logError("Plugin update check fails", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type updateView struct {
		PluginID        string                      `json:"plugin_id"`
		Current         string                      `json:"current"`
		Latest          string                      `json:"latest"`
		RepoID          string                      `json:"repo_id"`
		Path            string                      `json:"path"`
		NewPermissions  *luaplugin.Permissions      `json:"new_permissions"`
		Compatibility   *luaplugin.APICompatibility `json:"compatibility,omitempty"`
		UpdateAvailable bool                        `json:"update_available"`
		Error           string                      `json:"error,omitempty"`
	}
	var candidates []*luaplugin.PluginRecord
	for _, record := range installed {
		if record.Origin.Manual || record.Origin.RepoID == "" {
			continue
		}
		candidates = append(candidates, record)
	}
	out := make([]updateView, len(candidates))
	runBounded(len(candidates), maxConcurrentStoreFetches, func(index int) {
		record := candidates[index]
		view := updateView{PluginID: record.ID, Current: record.Version, RepoID: record.Origin.RepoID, Path: record.Origin.Path}
		if cached, ok := h.repositoryService.HeadVersion(r.Context(), record.Origin.RepoID, record.Origin.Path); ok {
			if cached.Error != "" {
				view.Error = cached.Error
				out[index] = view
				return
			}
			view.Latest = cached.Version
			view.Compatibility = cached.Compatibility
			view.NewPermissions = cached.Permissions
			if cached.Compatibility != nil && cached.Compatibility.Compatible {
				if comparison, comparisonError := luaplugin.CompareVersions(cached.Version, record.Version); comparisonError == nil && comparison > 0 {
					view.UpdateAvailable = true
				}
			}
			out[index] = view
			return
		}
		source, err := h.repositoryService.FetchFile(r.Context(), record.Origin.RepoID, record.Origin.Path)
		if err != nil {
			view.Error = err.Error()
			out[index] = view
			return
		}
		manifest, err := luaplugin.ParseManifest(source)
		if err != nil {
			view.Error = err.Error()
			out[index] = view
			return
		}
		view.Latest = manifest.Version
		compatibility := luaplugin.Compatibility(manifest.API)
		view.Compatibility = &compatibility
		permissions := manifest.Permissions(nil)
		view.NewPermissions = &permissions
		if compatibility.Compatible {
			if comparison, comparisonError := luaplugin.CompareVersions(manifest.Version, record.Version); comparisonError == nil && comparison > 0 {
				view.UpdateAvailable = true
			}
		}
		out[index] = view
	})
	sort.Slice(out, func(i, j int) bool { return out[i].PluginID < out[j].PluginID })
	h.json(w, http.StatusOK, map[string]any{"updates": out})
}

// apiStoreRefresh syncs all repositories into cache.db.
// @Summary      Refresh plugin store
// @Description  Fetches the latest commits or indexes for all configured plugin repositories into cache.
// @Tags         PluginStore
// @Produce      json
// @Success      200 {object} object{results=array}
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-store/refresh [post]
func (h *Handler) apiStoreRefresh(w http.ResponseWriter, r *http.Request) {
	syncErrors := h.repositoryService.SyncAll(r.Context())
	type syncResult struct {
		RepoID string `json:"repo_id"`
		Error  string `json:"error,omitempty"`
	}
	out := make([]syncResult, 0, len(syncErrors))
	for repoID, syncErr := range syncErrors {
		item := syncResult{RepoID: repoID}
		if syncErr != nil {
			item.Error = syncErr.Error()
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RepoID < out[j].RepoID })
	h.json(w, http.StatusOK, map[string]any{"results": out})
}

// apiRepoSync syncs a single repository into cache.db.
// @Summary      Sync plugin repository
// @Description  Fetches the latest commits or index for one plugin repository into cache.
// @Tags         PluginStore
// @Produce      json
// @Param        id path string true "Repository ID"
// @Success      200 {object} object{message=string}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-repos/{id}/sync [post]
func (h *Handler) apiRepoSync(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.repositoryService.Sync(r.Context(), id); err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.json(w, http.StatusOK, map[string]string{"message": "repository synced"})
}

type pluginVersionView struct {
	Commit        string                      `json:"commit"`
	Version       string                      `json:"version"`
	CommittedAt   time.Time                   `json:"committed_at"`
	CommitMessage string                      `json:"commit_message"`
	Compatibility *luaplugin.APICompatibility `json:"compatibility,omitempty"`
	Permissions   *luaplugin.Permissions      `json:"permissions"`
	Installed     bool                        `json:"installed"`
	Error         string                      `json:"error,omitempty"`
}

// apiRepoVersions lists cached version history for one plugin in a repository.
// @Summary      List plugin versions
// @Description  Lists cached commit versions for a plugin file in a repository.
// @Tags         PluginStore
// @Produce      json
// @Param        id path string true "Repository ID"
// @Param        path query string true "Plugin path in repository"
// @Success      200 {object} object{repo_id=string,path=string,history_supported=bool,versions=array}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/plugin-repos/{id}/versions [get]
func (h *Handler) apiRepoVersions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path := r.URL.Query().Get("path")
	if path == "" {
		h.jsonErr(w, http.StatusBadRequest, "path is required")
		return
	}
	versions, historySupported, err := h.repositoryService.ListCachedVersions(r.Context(), id, path)
	if err != nil {
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var installedPlugin *luaplugin.PluginRecord
	if installed, listErr := h.luaService.ListSQLite(r.Context()); listErr == nil {
		for _, candidate := range installed {
			if !candidate.Origin.Manual && candidate.Origin.RepoID == id && candidate.Origin.Path == path {
				installedPlugin = candidate
				break
			}
		}
	}
	out := make([]pluginVersionView, 0, len(versions))
	for _, ver := range versions {
		isInstalled := false
		if installedPlugin != nil {
			if installedPlugin.Origin.Commit != "" && ver.CommitHash != "" {
				isInstalled = installedPlugin.Origin.Commit == ver.CommitHash
			} else {
				isInstalled = installedPlugin.Version == ver.Version
			}
		}
		out = append(out, pluginVersionView{
			Commit:        ver.CommitHash,
			Version:       ver.Version,
			CommittedAt:   ver.CommittedAt,
			CommitMessage: ver.CommitMessage,
			Compatibility: ver.Compatibility,
			Permissions:   ver.Permissions,
			Installed:     isInstalled,
			Error:         ver.Error,
		})
	}
	h.json(w, http.StatusOK, map[string]any{
		"repo_id":           id,
		"path":              path,
		"history_supported": historySupported,
		"versions":          out,
	})
}
