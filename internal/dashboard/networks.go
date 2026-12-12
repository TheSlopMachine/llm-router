package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/models"
)

// Dashboard error codes of router networks. The UI branches on them.
const (
	errorCodeInviteInvalid            = "invite_invalid"
	errorCodeInviteExpired            = "invite_expired"
	errorCodeInviteUsed               = "invite_used"
	errorCodeInviteUnreachable        = "invite_unreachable"
	errorCodeInviteIssuerOffline      = "invite_issuer_offline"
	errorCodeNetworkProtocolMismatch  = "network_protocol_mismatch"
	errorCodeNetworkAlreadyJoined     = "network_already_joined"
	errorCodeNetworkNodeRemoved       = "network_node_removed"
	errorCodeNetworkNoReachableMember = "network_no_reachable_member"
	errorCodeProviderUnshareable      = "provider_unshareable"
)

// networkErrorCodes maps network sentinels to their status and UI code.
var networkErrorCodes = []struct {
	sentinel error
	status   int
	code     string
}{
	{apierrors.ErrInviteInvalid, http.StatusBadRequest, errorCodeInviteInvalid},
	{apierrors.ErrInviteExpired, http.StatusGone, errorCodeInviteExpired},
	{apierrors.ErrInviteUsed, http.StatusGone, errorCodeInviteUsed},
	{apierrors.ErrInviteUnreachable, http.StatusBadGateway, errorCodeInviteUnreachable},
	{apierrors.ErrInviteIssuerOffline, http.StatusBadGateway, errorCodeInviteIssuerOffline},
	{apierrors.ErrNetworkProtocolMismatch, http.StatusConflict, errorCodeNetworkProtocolMismatch},
	{apierrors.ErrNetworkAlreadyJoined, http.StatusConflict, errorCodeNetworkAlreadyJoined},
	{apierrors.ErrNetworkNodeRemoved, http.StatusConflict, errorCodeNetworkNodeRemoved},
	{apierrors.ErrNetworkNoReachableMember, http.StatusConflict, errorCodeNetworkNoReachableMember},
	{apierrors.ErrProviderUnshareable, http.StatusBadRequest, errorCodeProviderUnshareable},
}

func (h *Handler) registerNetworkRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/llm-router/dashboard/networks", h.requireAuth(h.apiNetworksList))
	mux.HandleFunc("POST /api/llm-router/dashboard/networks", h.requireAuth(h.apiNetworksCreate))
	mux.HandleFunc("POST /api/llm-router/dashboard/networks/join", h.requireAuth(h.apiNetworksJoin))
	mux.HandleFunc("POST /api/llm-router/dashboard/networks/preview", h.requireAuth(h.apiNetworksPreview))
	mux.HandleFunc("GET /api/llm-router/dashboard/networks/{id}", h.requireAuth(h.apiNetworksGet))
	mux.HandleFunc("PATCH /api/llm-router/dashboard/networks/{id}", h.requireAuth(h.apiNetworksUpdate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/networks/{id}", h.requireAuth(h.apiNetworksLeave))
	mux.HandleFunc("POST /api/llm-router/dashboard/networks/{id}/reachability", h.requireAuth(h.apiNetworksReachability))
	mux.HandleFunc("POST /api/llm-router/dashboard/networks/{id}/invites", h.requireAuth(h.apiNetworksInviteCreate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/networks/{id}/invites/{inviteId}", h.requireAuth(h.apiNetworksInviteRevoke))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/networks/{id}/members/{nodeId}", h.requireAuth(h.apiNetworksMemberRemove))
	mux.HandleFunc("POST /api/llm-router/dashboard/networks/{id}/shares", h.requireAuth(h.apiNetworksShareCreate))
	mux.HandleFunc("PUT /api/llm-router/dashboard/networks/{id}/shares/{shareId}", h.requireAuth(h.apiNetworksShareUpdate))
	mux.HandleFunc("DELETE /api/llm-router/dashboard/networks/{id}/shares/{shareId}", h.requireAuth(h.apiNetworksShareDelete))
}

// networkReady answers 503 when the network service is missing.
func (h *Handler) networkReady(w http.ResponseWriter) bool {
	if h.networkService == nil {
		h.jsonErr(w, http.StatusServiceUnavailable, "network service is not configured")
		return false
	}
	return true
}

// networkFailure renders a network service error with its UI code.
func (h *Handler) networkFailure(w http.ResponseWriter, operation string, err error) {
	for _, mapping := range networkErrorCodes {
		if errors.Is(err, mapping.sentinel) {
			h.logFailure(mapping.status, "Network operation fails", "operation", operation, "code", mapping.code, "error", err)
			h.jsonErrCode(w, mapping.status, mapping.code, err.Error())
			return
		}
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, apierrors.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, apierrors.ErrInvalidInput):
		status = http.StatusBadRequest
	case errors.Is(err, apierrors.ErrAlreadyExists):
		status = http.StatusConflict
	}
	h.logFailure(status, "Network operation fails", "operation", operation, "error", err)
	h.serviceErr(w, status, err)
}

func decodeNetworkBody(w http.ResponseWriter, r *http.Request, h *Handler, target any) bool {
	if err := json.NewDecoder(r.Body).Decode(target); err != nil {
		h.jsonErr(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// apiNetworksList lists the networks of this router
// @Summary      List networks
// @Description  Returns every router network this router belongs to, with members, shares and open invites.
// @Tags         Networks
// @Produce      json
// @Success      200 {array} models.NetworkView
// @Failure      401 {object} models.ErrorResponse
// @Failure      500 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks [get]
func (h *Handler) apiNetworksList(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	views, err := h.networkService.List(r.Context())
	if err != nil {
		h.networkFailure(w, "list", err)
		return
	}
	h.json(w, http.StatusOK, views)
}

// apiNetworksCreate founds a network
// @Summary      Create network
// @Description  Creates a router network with this router as its only member.
// @Tags         Networks
// @Accept       json
// @Produce      json
// @Param        network body models.NetworkCreateInput true "Network name and node name"
// @Success      201 {object} models.NetworkView
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks [post]
func (h *Handler) apiNetworksCreate(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	var input models.NetworkCreateInput
	if !decodeNetworkBody(w, r, h, &input) {
		return
	}
	view, err := h.networkService.Create(r.Context(), input)
	if err != nil {
		h.networkFailure(w, "create", err)
		return
	}
	h.json(w, http.StatusCreated, view)
}

// apiNetworksPreview reads an invite code
// @Summary      Preview invite
// @Description  Returns what a pasted invite code says before joining.
// @Tags         Networks
// @Accept       json
// @Produce      json
// @Param        invite body models.NetworkJoinInput true "Invite code"
// @Success      200 {object} models.NetworkInvitePreview
// @Failure      400 {object} models.ErrorResponse "code invite_invalid"
// @Failure      401 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/preview [post]
func (h *Handler) apiNetworksPreview(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	var input models.NetworkJoinInput
	if !decodeNetworkBody(w, r, h, &input) {
		return
	}
	preview, err := h.networkService.PreviewInvite(input.Invite)
	if err != nil {
		h.networkFailure(w, "preview", err)
		return
	}
	h.json(w, http.StatusOK, preview)
}

// apiNetworksJoin joins a network with an invite code
// @Summary      Join network
// @Description  Joins a router network with an invite code.
// @Tags         Networks
// @Accept       json
// @Produce      json
// @Param        invite body models.NetworkJoinInput true "Invite code and node name"
// @Success      201 {object} models.NetworkView
// @Failure      400 {object} models.ErrorResponse "code invite_invalid"
// @Failure      401 {object} models.ErrorResponse
// @Failure      409 {object} models.ErrorResponse "code network_already_joined or network_protocol_mismatch"
// @Failure      410 {object} models.ErrorResponse "code invite_expired or invite_used"
// @Failure      502 {object} models.ErrorResponse "code invite_unreachable or invite_issuer_offline"
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/join [post]
func (h *Handler) apiNetworksJoin(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	var input models.NetworkJoinInput
	if !decodeNetworkBody(w, r, h, &input) {
		return
	}
	view, err := h.networkService.Join(r.Context(), input)
	if err != nil {
		h.networkFailure(w, "join", err)
		return
	}
	h.json(w, http.StatusCreated, view)
}

// apiNetworksGet returns one network
// @Summary      Get network
// @Description  Returns one router network with members, shares and open invites.
// @Tags         Networks
// @Produce      json
// @Param        id path string true "Network ID"
// @Success      200 {object} models.NetworkView
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id} [get]
func (h *Handler) apiNetworksGet(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	view, err := h.networkService.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		h.networkFailure(w, "get", err)
		return
	}
	h.json(w, http.StatusOK, view)
}

// apiNetworksUpdate changes this node in a network
// @Summary      Update network node
// @Description  Renames this node or changes its public address. Omitted fields keep their value.
// @Tags         Networks
// @Accept       json
// @Produce      json
// @Param        id path string true "Network ID"
// @Param        node body models.NetworkUpdateInput true "Node name or public address"
// @Success      200 {object} models.NetworkView
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id} [patch]
func (h *Handler) apiNetworksUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	var input models.NetworkUpdateInput
	if !decodeNetworkBody(w, r, h, &input) {
		return
	}
	view, err := h.networkService.Update(r.Context(), r.PathValue("id"), input)
	if err != nil {
		h.networkFailure(w, "update", err)
		return
	}
	h.json(w, http.StatusOK, view)
}

// apiNetworksLeave leaves a network
// @Summary      Leave network
// @Description  Signs this node's removal, tells the members and deletes the membership.
// @Tags         Networks
// @Param        id path string true "Network ID"
// @Success      204
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id} [delete]
func (h *Handler) apiNetworksLeave(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	if err := h.networkService.Leave(r.Context(), r.PathValue("id")); err != nil {
		h.networkFailure(w, "leave", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiNetworksReachability checks the public address of this node
// @Summary      Check reachability
// @Description  Asks a connected member to dial this node's public address.
// @Tags         Networks
// @Produce      json
// @Param        id path string true "Network ID"
// @Success      200 {object} models.NetworkReachability
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id}/reachability [post]
func (h *Handler) apiNetworksReachability(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	verdict, err := h.networkService.CheckReachability(r.Context(), r.PathValue("id"))
	if err != nil {
		h.networkFailure(w, "reachability", err)
		return
	}
	h.json(w, http.StatusOK, verdict)
}

// apiNetworksInviteCreate issues an invite
// @Summary      Create invite
// @Description  Issues an invite code. The code is shown once.
// @Tags         Networks
// @Accept       json
// @Produce      json
// @Param        id path string true "Network ID"
// @Param        invite body models.NetworkInviteInput true "Invite options"
// @Success      201 {object} models.NetworkInviteCreated
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Failure      409 {object} models.ErrorResponse "code network_no_reachable_member"
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id}/invites [post]
func (h *Handler) apiNetworksInviteCreate(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	var input models.NetworkInviteInput
	if !decodeNetworkBody(w, r, h, &input) {
		return
	}
	created, err := h.networkService.CreateInvite(r.Context(), r.PathValue("id"), input)
	if err != nil {
		h.networkFailure(w, "invite", err)
		return
	}
	h.json(w, http.StatusCreated, created)
}

// apiNetworksInviteRevoke revokes an invite
// @Summary      Revoke invite
// @Description  Deletes an open invite this node issued.
// @Tags         Networks
// @Param        id path string true "Network ID"
// @Param        inviteId path string true "Invite ID"
// @Success      204
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id}/invites/{inviteId} [delete]
func (h *Handler) apiNetworksInviteRevoke(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	if err := h.networkService.RevokeInvite(r.Context(), r.PathValue("id"), r.PathValue("inviteId")); err != nil {
		h.networkFailure(w, "revoke_invite", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiNetworksMemberRemove removes a member
// @Summary      Remove member
// @Description  Ends another member's membership with a signed record.
// @Tags         Networks
// @Param        id path string true "Network ID"
// @Param        nodeId path string true "Node ID"
// @Success      204
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id}/members/{nodeId} [delete]
func (h *Handler) apiNetworksMemberRemove(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	if err := h.networkService.RemoveMember(r.Context(), r.PathValue("id"), r.PathValue("nodeId")); err != nil {
		h.networkFailure(w, "remove_member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiNetworksShareCreate shares a provider
// @Summary      Share provider
// @Description  Offers a local provider to a network: its models and keys, all or picked.
// @Tags         Networks
// @Accept       json
// @Produce      json
// @Param        id path string true "Network ID"
// @Param        share body models.NetworkShareInput true "Share"
// @Success      201 {object} models.NetworkShare
// @Failure      400 {object} models.ErrorResponse "code provider_unshareable"
// @Failure      401 {object} models.ErrorResponse
// @Failure      409 {object} models.ErrorResponse "code already_exists"
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id}/shares [post]
func (h *Handler) apiNetworksShareCreate(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	var input models.NetworkShareInput
	if !decodeNetworkBody(w, r, h, &input) {
		return
	}
	share, err := h.networkService.CreateShare(r.Context(), r.PathValue("id"), input)
	if err != nil {
		h.networkFailure(w, "share_create", err)
		return
	}
	h.json(w, http.StatusCreated, share)
}

// apiNetworksShareUpdate replaces a share
// @Summary      Update share
// @Description  Replaces the models, keys and limit of a share. The provider never changes.
// @Tags         Networks
// @Accept       json
// @Produce      json
// @Param        id path string true "Network ID"
// @Param        shareId path string true "Share ID"
// @Param        share body models.NetworkShareInput true "Share"
// @Success      200 {object} models.NetworkShare
// @Failure      400 {object} models.ErrorResponse
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id}/shares/{shareId} [put]
func (h *Handler) apiNetworksShareUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	var input models.NetworkShareInput
	if !decodeNetworkBody(w, r, h, &input) {
		return
	}
	share, err := h.networkService.UpdateShare(r.Context(), r.PathValue("id"), r.PathValue("shareId"), input)
	if err != nil {
		h.networkFailure(w, "share_update", err)
		return
	}
	h.json(w, http.StatusOK, share)
}

// apiNetworksShareDelete stops sharing a provider
// @Summary      Stop sharing
// @Description  Deletes a share.
// @Tags         Networks
// @Param        id path string true "Network ID"
// @Param        shareId path string true "Share ID"
// @Success      204
// @Failure      401 {object} models.ErrorResponse
// @Failure      404 {object} models.ErrorResponse
// @Security     SessionAuth
// @Router       /api/llm-router/dashboard/networks/{id}/shares/{shareId} [delete]
func (h *Handler) apiNetworksShareDelete(w http.ResponseWriter, r *http.Request) {
	if !h.networkReady(w) {
		return
	}
	if err := h.networkService.DeleteShare(r.Context(), r.PathValue("id"), r.PathValue("shareId")); err != nil {
		h.networkFailure(w, "share_delete", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
