package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin"
)

// viewHeartbeat keeps proxies from closing an idle view stream.
const viewHeartbeat = 25 * time.Second

// uploadOverhead leaves room for multipart framing around one file.
const uploadOverhead = 1 << 20

// privateViewLogin is the login of views opened through the admin listener,
// which has no session cookie.
const privateViewLogin = "admin_listener"

// viewOpenRequest opens a plugin view in one slot.
type viewOpenRequest struct {
	Slot         string            `json:"slot"`
	ProviderID   string            `json:"provider_id"`
	PluginID     string            `json:"plugin_id"`
	View         string            `json:"view"`
	Page         string            `json:"page"`
	Params       map[string]string `json:"params"`
	CredentialID string            `json:"credential_id"`
}

// viewEventRequest runs the action of one handle.
type viewEventRequest struct {
	Revision int            `json:"revision"`
	Handle   string         `json:"handle"`
	Values   map[string]any `json:"values"`
	Event    map[string]any `json:"event"`
	Label    string         `json:"label"`
}

// viewLogin names the browser login a view belongs to. Sessions of one
// login are invisible to every other login.
func viewLogin(r *http.Request) (string, bool) {
	if requestsource.SourceFromContext(r.Context()) == requestsource.RequestSourcePrivate {
		return privateViewLogin, true
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return "", false
	}
	digest := sha256.Sum256([]byte(cookie.Value))
	return hex.EncodeToString(digest[:]), true
}

// viewErr answers a failed view call with the code the UI branches on.
func (h *Handler) viewErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, luaplugin.ErrViewSessionMissing):
		h.jsonErrCode(w, http.StatusNotFound, errorCodeViewSessionMissing, err.Error())
	case errors.Is(err, luaplugin.ErrViewStale):
		h.jsonErrCode(w, http.StatusConflict, errorCodeViewStale, err.Error())
	case errors.Is(err, luaplugin.ErrViewBusy):
		h.jsonErrCode(w, http.StatusConflict, errorCodeViewBusy, err.Error())
	case errors.Is(err, luaplugin.ErrViewRejected):
		h.jsonErrCode(w, http.StatusBadRequest, errorCodeViewRejected, err.Error())
	case errors.Is(err, luaplugin.ErrViewSlot):
		h.jsonErrCode(w, http.StatusBadRequest, errorCodeViewSlot, err.Error())
	case errors.Is(err, luaplugin.ErrViewSessionLimit):
		h.jsonErrCode(w, http.StatusTooManyRequests, errorCodeViewSessionLimit, err.Error())
	default:
		h.jsonErr(w, http.StatusBadRequest, err.Error())
	}
}

// apiViewOpen opens a plugin view session and returns its first render.
// @Summary      Open plugin view
// @Description  Opens a plugin view session in one slot and renders it.
// @Tags         Views
// @Accept       json
// @Produce      json
// @Param        body body viewOpenRequest true "View slot"
// @Param        locale query string false "Locale"
// @Success      200 {object} luaplugin.ViewRender
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      429 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/views [post]
func (h *Handler) apiViewOpen(w http.ResponseWriter, r *http.Request) {
	login, ok := viewLogin(r)
	if !ok {
		h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
		return
	}
	var body viewOpenRequest
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	if body.ProviderID != "" {
		if _, visible := h.loadVisibleProvider(r.Context(), body.ProviderID); !visible {
			h.jsonErr(w, http.StatusNotFound, "provider not found")
			return
		}
	}
	render, err := h.luaService.OpenView(r.Context(), luaplugin.ViewOpen{
		Login: login, Slot: body.Slot, ProviderID: body.ProviderID, PluginID: body.PluginID,
		View: body.View, Page: body.Page, Params: body.Params, CredentialID: body.CredentialID, Locale: requestLocale(r),
	})
	if err != nil {
		h.logWarn("Plugin view open fails", "provider_id", body.ProviderID, "plugin_id", body.PluginID, "error", err)
		h.viewErr(w, err)
		return
	}
	h.json(w, http.StatusOK, render)
}

// apiViewEvent runs the action of one handle with the bound values.
// @Summary      Send plugin view event
// @Description  Runs the action of a handle and returns the new render.
// @Tags         Views
// @Accept       json
// @Produce      json
// @Param        session path string true "View session"
// @Param        body body viewEventRequest true "Event"
// @Success      200 {object} luaplugin.ViewRender
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      409 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/views/{session}/events [post]
func (h *Handler) apiViewEvent(w http.ResponseWriter, r *http.Request) {
	login, ok := viewLogin(r)
	if !ok {
		h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
		return
	}
	var body viewEventRequest
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	render, err := h.luaService.ViewEvent(r.Context(), login, r.PathValue("session"), body.Revision, body.Handle, body.Values, body.Event, body.Label)
	if err != nil {
		h.viewErr(w, err)
		return
	}
	h.json(w, http.StatusOK, render)
}

// apiViewData loads one window of a table whose rows come from a loader.
// @Summary      Load plugin view rows
// @Description  Returns one window of a loaded table of a view session.
// @Tags         Views
// @Accept       json
// @Produce      json
// @Param        session path string true "View session"
// @Param        body body luaplugin.ViewQuery true "Window"
// @Success      200 {object} luaplugin.ViewRows
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/views/{session}/data [post]
func (h *Handler) apiViewData(w http.ResponseWriter, r *http.Request) {
	login, ok := viewLogin(r)
	if !ok {
		h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
		return
	}
	var body luaplugin.ViewQuery
	if !h.decodeJSONBody(w, r, &body, maxDashboardJSONBytes, "invalid request body") {
		return
	}
	rows, err := h.luaService.ViewData(r.Context(), login, r.PathValue("session"), body)
	if err != nil {
		h.viewErr(w, err)
		return
	}
	h.json(w, http.StatusOK, rows)
}

// apiViewUpload streams one ui.upload file into the plugin container.
// @Summary      Upload a plugin view file
// @Description  Streams one file of a ui.upload widget into the plugin container and returns the new render.
// @Tags         Views
// @Accept       multipart/form-data
// @Produce      json
// @Param        session path string true "View session"
// @Param        bind query string true "Bound upload path"
// @Param        revision query int true "Render revision"
// @Param        file formData file true "File"
// @Success      200 {object} luaplugin.ViewRender
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      409 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/views/{session}/uploads [post]
func (h *Handler) apiViewUpload(w http.ResponseWriter, r *http.Request) {
	login, ok := viewLogin(r)
	if !ok {
		h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
		return
	}
	bind := r.URL.Query().Get("bind")
	if bind == "" {
		h.jsonErr(w, http.StatusBadRequest, "bind is required")
		return
	}
	revision, err := strconv.Atoi(r.URL.Query().Get("revision"))
	if err != nil || revision < 1 {
		h.jsonErr(w, http.StatusBadRequest, "revision is required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, luaplugin.MaxViewUploadBytes()+uploadOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		h.jsonErr(w, http.StatusBadRequest, "invalid upload body")
		return
	}
	var render *luaplugin.ViewRender
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			h.jsonErr(w, http.StatusBadRequest, "invalid upload body")
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			h.jsonErr(w, http.StatusBadRequest, "only the file field is supported")
			return
		}
		render, err = h.luaService.ViewUpload(r.Context(), login, r.PathValue("session"), revision, bind, uploadPartName(part.Header.Get("Content-Disposition")), part.Header.Get("Content-Type"), r.ContentLength, part)
		_ = part.Close()
		if err != nil {
			h.viewErr(w, err)
			return
		}
		break
	}
	if render == nil {
		h.jsonErr(w, http.StatusBadRequest, "file is required")
		return
	}
	h.json(w, http.StatusOK, render)
}

// uploadPartName reads the raw multipart filename. Part.FileName applies
// filepath.Base, which would hide a path the contract rejects.
func uploadPartName(disposition string) string {
	_, params, err := mime.ParseMediaType(disposition)
	if err != nil {
		return ""
	}
	if name := params["filename"]; name != "" {
		return name
	}
	return params["filename*"]
}

// apiViewClose ends a view session.
// @Summary      Close plugin view
// @Description  Ends a view session and runs its close function.
// @Tags         Views
// @Param        session path string true "View session"
// @Success      200 {object} object{ok=bool}
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/views/{session} [delete]
func (h *Handler) apiViewClose(w http.ResponseWriter, r *http.Request) {
	login, ok := viewLogin(r)
	if !ok {
		h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
		return
	}
	if err := h.luaService.CloseView(r.Context(), login, r.PathValue("session")); err != nil {
		h.viewErr(w, err)
		return
	}
	h.json(w, http.StatusOK, map[string]any{"ok": true})
}

// apiViewStream sends every render of a session as server-sent events:
// first the current one, then those of actions, timers and subscriptions.
// @Summary      Stream plugin view
// @Description  Server-sent events of a view session: render and closed.
// @Tags         Views
// @Produce      text/event-stream
// @Param        session path string true "View session"
// @Success      200 {string} string
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/views/{session}/stream [get]
func (h *Handler) apiViewStream(w http.ResponseWriter, r *http.Request) {
	login, ok := viewLogin(r)
	if !ok {
		h.jsonErrCode(w, http.StatusUnauthorized, errorCodeUnauthenticated, "unauthenticated")
		return
	}
	messages, unsubscribe, err := h.luaService.ViewStream(login, r.PathValue("session"))
	if err != nil {
		h.viewErr(w, err)
		return
	}
	defer unsubscribe()
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := controller.Flush(); err != nil {
		h.logWarn("Plugin view stream flush fails", "error", err)
		return
	}
	heartbeat := time.NewTicker(viewHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
		case message, open := <-messages:
			if !open {
				return
			}
			encoded, err := json.Marshal(message.Data)
			if err != nil {
				h.logError("Plugin view message encode fails", "error", err)
				return
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", message.Event, encoded); err != nil {
				return
			}
		}
		if err := controller.Flush(); err != nil {
			return
		}
	}
}

// apiProviderMigrationRetry runs the data migrations of a provider again
// after one failed.
// @Summary      Retry provider migration
// @Description  Runs the pending data migrations of a provider instance again.
// @Tags         Providers
// @Param        id path string true "Provider ID"
// @Success      200 {object} object{ok=bool}
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/providers/{id}/migration/retry [post]
func (h *Handler) apiProviderMigrationRetry(w http.ResponseWriter, r *http.Request) {
	instance, ok := h.loadVisibleProvider(r.Context(), r.PathValue("id"))
	if !ok {
		h.jsonErr(w, http.StatusNotFound, "provider not found")
		return
	}
	if err := h.luaService.RetryMigration(r.Context(), instance); err != nil {
		h.logWarn("Provider migration retry fails", "provider_id", instance.ID, "error", err)
		h.jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.logInfo("Provider migration completed", "provider_id", instance.ID)
	h.json(w, http.StatusOK, map[string]any{"ok": true})
}
