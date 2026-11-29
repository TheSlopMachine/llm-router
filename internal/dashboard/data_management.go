package dashboard

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/services/datamanagement"
)

// Error codes of a backup the import cannot read.
const (
	errorCodeBackupInvalid          = "backup_invalid"
	errorCodeBackupPasswordRequired = "backup_password_required"
	errorCodeBackupPasswordWrong    = "backup_password_wrong"
	errorCodeBackupKeyMismatch      = "backup_key_mismatch"
)

// apiDataStats returns the record count of every section.
// @Summary      Get section record counts
// @Tags         Data
// @Produce      json
// @Success      200 {array} datamanagement.SectionStats
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/data/stats [get]
func (h *Handler) apiDataStats(w http.ResponseWriter, r *http.Request) {
	statistics, err := h.dataGormService.Stats(r.Context())
	if err != nil {
		h.logError("Failed to read section statistics", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.json(w, http.StatusOK, statistics)
}

// apiBackupExport builds a backup archive.
// @Summary      Export a backup
// @Description  Returns a zip archive: manifest.json, data.json and one plugins/<plugin id>.lua per plugin. provider_ids limits the providers and the plugins and proxy pools they need.
// @Tags         Data
// @Accept       json
// @Produce      application/zip
// @Param        payload body datamanagement.ExportOptions true "Export options"
// @Success      200 {file} file
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/data/export [post]
func (h *Handler) apiBackupExport(w http.ResponseWriter, r *http.Request) {
	var options datamanagement.ExportOptions
	if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
		h.jsonErr(w, http.StatusBadRequest, "invalid export options")
		return
	}
	archive, fileName, err := h.dataGormService.Export(r.Context(), options)
	if err != nil {
		h.logError("Failed to export backup", "error", err)
		h.serviceErr(w, http.StatusBadRequest, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName+`"`)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(archive); err != nil {
		h.logError("Failed to write backup archive", "error", err)
	}
}

// backupUpload is a multipart import request: the archive in "file", the
// password in "password" and the ImportOptions JSON in "options".
type backupUpload struct {
	archive  []byte
	password string
	options  datamanagement.ImportOptions
}

// readBackupUpload reads a multipart import request. A failure answers the
// request and returns false.
func (h *Handler) readBackupUpload(w http.ResponseWriter, r *http.Request) (backupUpload, bool) {
	var upload backupUpload
	r.Body = http.MaxBytesReader(w, r.Body, datamanagement.MaxBackupBytes+1<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		h.jsonErr(w, http.StatusBadRequest, "read backup upload: "+err.Error())
		return upload, false
	}
	defer r.MultipartForm.RemoveAll()
	file, _, err := r.FormFile("file")
	if err != nil {
		h.jsonErr(w, http.StatusBadRequest, "backup file is missing")
		return upload, false
	}
	defer file.Close()
	if upload.archive, err = io.ReadAll(io.LimitReader(file, datamanagement.MaxBackupBytes+1)); err != nil {
		h.jsonErr(w, http.StatusBadRequest, "read backup file: "+err.Error())
		return upload, false
	}
	if len(upload.archive) > datamanagement.MaxBackupBytes {
		h.jsonErr(w, http.StatusRequestEntityTooLarge, "backup file is too large")
		return upload, false
	}
	upload.password = r.FormValue("password")
	if err := json.NewDecoder(strings.NewReader(r.FormValue("options"))).Decode(&upload.options); err != nil {
		h.jsonErr(w, http.StatusBadRequest, "invalid import options")
		return upload, false
	}
	return upload, true
}

// backupErr answers a backup the import cannot read with its error code.
func (h *Handler) backupErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, datamanagement.ErrBackupPasswordRequired):
		h.jsonErrCode(w, http.StatusUnprocessableEntity, errorCodeBackupPasswordRequired, err.Error())
	case errors.Is(err, datamanagement.ErrBackupPasswordWrong):
		h.jsonErrCode(w, http.StatusUnprocessableEntity, errorCodeBackupPasswordWrong, err.Error())
	case errors.Is(err, datamanagement.ErrBackupKeyMismatch):
		h.jsonErrCode(w, http.StatusUnprocessableEntity, errorCodeBackupKeyMismatch, err.Error())
	case errors.Is(err, datamanagement.ErrBackupInvalid):
		h.jsonErrCode(w, http.StatusUnprocessableEntity, errorCodeBackupInvalid, err.Error())
	default:
		h.logError("Failed to read backup", "error", err)
		h.serviceErr(w, http.StatusBadRequest, err)
	}
}

// apiBackupPreview reports what an import would do.
// @Summary      Preview a backup import
// @Description  Multipart form: file (the backup archive), password (for a password backup), options (ImportOptions JSON). Writes nothing.
// @Tags         Data
// @Accept       mpfd
// @Produce      json
// @Param        file formData file true "Backup archive"
// @Param        password formData string false "Backup password"
// @Param        options formData string true "ImportOptions JSON"
// @Success      200 {object} datamanagement.ImportPreview
// @Failure      422 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/data/import/preview [post]
func (h *Handler) apiBackupPreview(w http.ResponseWriter, r *http.Request) {
	upload, ok := h.readBackupUpload(w, r)
	if !ok {
		return
	}
	preview, err := h.dataGormService.Preview(r.Context(), upload.archive, upload.password, upload.options)
	if err != nil {
		h.backupErr(w, err)
		return
	}
	h.json(w, http.StatusOK, preview)
}

// apiBackupImport applies a backup.
// @Summary      Import a backup
// @Description  Multipart form like the preview. A step that fails stops the import; the result names it and counts the steps done before it.
// @Tags         Data
// @Accept       mpfd
// @Produce      json
// @Param        file formData file true "Backup archive"
// @Param        password formData string false "Backup password"
// @Param        options formData string true "ImportOptions JSON"
// @Success      200 {object} datamanagement.ImportResult
// @Failure      422 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/data/import [post]
func (h *Handler) apiBackupImport(w http.ResponseWriter, r *http.Request) {
	upload, ok := h.readBackupUpload(w, r)
	if !ok {
		return
	}
	result, err := h.dataGormService.Import(r.Context(), upload.archive, upload.password, upload.options)
	if err != nil {
		h.backupErr(w, err)
		return
	}
	h.json(w, http.StatusOK, result)
}

// apiDataClear deletes every record of a section.
// @Summary      Clear a section
// @Tags         Data
// @Produce      json
// @Param        section path string true "Section (plugins, proxy, providers, virtual_models, tokens, discovered_proxies)"
// @Success      200 {object} object{ok=bool}
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/data/{section}/clear [post]
func (h *Handler) apiDataClear(w http.ResponseWriter, r *http.Request) {
	section := datamanagement.Section(r.PathValue("section"))
	if err := h.dataGormService.Clear(r.Context(), section); err != nil {
		h.logError("Failed to clear section", "subsystem", string(section), "error", err)
		status := http.StatusInternalServerError
		if errors.Is(err, apierrors.ErrInvalidInput) {
			status = http.StatusBadRequest
		}
		h.jsonErr(w, status, err.Error())
		return
	}
	h.logInfo("Section cleared", "subsystem", string(section))
	h.json(w, http.StatusOK, map[string]any{"ok": true})
}

// apiProviderPurge removes all data of a provider. A plugin-backed provider
// stays with default settings; a custom provider is removed.
// @Summary      Purge provider data
// @Description  Removes the settings, credentials, model overrides, model cache and managed virtual models of a provider. A plugin-backed provider stays with default settings; a custom provider is removed.
// @Tags         Data
// @Produce      json
// @Param        id path string true "Provider ID"
// @Success      200 {object} object{ok=bool}
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/purge [delete]
func (h *Handler) apiProviderPurge(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.dataGormService.PurgeProvider(r.Context(), id); err != nil {
		h.logError("Failed to purge provider", "provider_id", id, "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.logInfo("Provider purged", "provider_id", id)
	h.json(w, http.StatusOK, map[string]any{"ok": true})
}
