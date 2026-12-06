package dashboard

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/TheSlopMachine/lifecycle"
)

// Updater reports and starts self-updates of the running server.
// lifecycle.Updater implements it.
type Updater interface {
	Status(ctx context.Context) (lifecycle.UpdateStatus, error)
	Start() (time.Time, error)
}

// updateStarted answers a started update.
type updateStarted struct {
	// Requested is when the update started. The update is done once the
	// last result finished at or after it.
	Requested time.Time `json:"requested"`
	// Deadline is when a dashboard stops waiting for the result.
	Deadline time.Time `json:"deadline"`
}

// apiUpdateStatus reports whether the router can update itself
// @Summary      Get update status
// @Description  Reports the running and the latest version, why the router cannot update itself, a running update and the result of the last one.
// @Tags         Settings
// @Produce      json
// @Success      200 {object} lifecycle.UpdateStatus
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/update [get]
func (h *Handler) apiUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if h.updater == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "updater is not configured")
		return
	}
	status, err := h.updater.Status(r.Context())
	if err != nil {
		h.logFailure(http.StatusInternalServerError, "Update status fails", "operation", "update_status", "error", err)
		h.jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.json(w, http.StatusOK, status)
}

// apiUpdateStart starts an update of the router
// @Summary      Start an update
// @Description  Starts the update in the background. The update stops the router, replaces the binary and starts the router again.
// @Tags         Settings
// @Produce      json
// @Success      202 {object} updateStarted
// @Failure      401 {object} models.ErrorResponse
// @Failure      409 {object} models.ErrorResponse "the router cannot update itself, or an update is running"
// @Failure      500 {object} models.ErrorResponse
// @Failure      503 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/update [post]
func (h *Handler) apiUpdateStart(w http.ResponseWriter, _ *http.Request) {
	if h.updater == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "updater is not configured")
		return
	}
	requested, err := h.updater.Start()
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, lifecycle.ErrUpdateBlocked) || errors.Is(err, lifecycle.ErrUpdatePending) {
			status = http.StatusConflict
		}
		h.logFailure(status, "Update start fails", "operation", "update_start", "error", err)
		h.jsonErr(w, status, err.Error())
		return
	}
	h.logInfo("Update starts", "operation", "update_start")
	h.json(w, http.StatusAccepted, updateStarted{Requested: requested, Deadline: requested.Add(lifecycle.UpdatePendingLifetime)})
}
