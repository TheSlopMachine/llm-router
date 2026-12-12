package network

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"net/http"

	apierrors "github.com/TheSlopMachine/llm-router/internal/errors"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
)

// ShareHeader names the share a peer request targets on the executing node.
// It selects the rules and the concurrency limit; the peer is authenticated
// by its link, never by this header.
const ShareHeader = "X-LLM-Router-Share"

// servePeerHTTP runs one request a member sent, or one the local node sent
// to its own offer, under the grant of the named share.
func (rt *runtime) servePeerHTTP(w http.ResponseWriter, r *http.Request) {
	peerID := peerFromContext(r.Context())
	if peerID != rt.identity.NodeID {
		if _, ok := rt.memberKey(peerID); !ok {
			writePeerError(w, http.StatusForbidden, "network_not_member", "The sender is not a member of this network.")
			return
		}
	}
	handler := rt.service.peerHandler()
	if handler == nil {
		writePeerError(w, http.StatusServiceUnavailable, apierrors.CodeServerError, "The peer API is not ready.")
		return
	}
	stored, err := rt.service.store.share(r.Context(), rt.id, r.Header.Get(ShareHeader))
	if err != nil {
		if errors.Is(err, apierrors.ErrNotFound) {
			writePeerError(w, http.StatusForbidden, apierrors.CodeProviderNotAllowed, "This node does not share that provider.")
			return
		}
		writePeerError(w, http.StatusInternalServerError, apierrors.CodeServerError, "The share cannot be read.")
		return
	}
	rt.mutex.Lock()
	if stored.MaxConcurrent > 0 && rt.inFlight[stored.ID] >= stored.MaxConcurrent {
		rt.mutex.Unlock()
		w.Header().Set("Retry-After", "1")
		writePeerError(w, http.StatusTooManyRequests, apierrors.CodeNetworkBusy, "The share is at its concurrent request limit.")
		return
	}
	rt.inFlight[stored.ID]++
	rt.shareServed[stored.ID]++
	rt.mutex.Unlock()
	defer func() {
		rt.mutex.Lock()
		rt.inFlight[stored.ID]--
		rt.mutex.Unlock()
	}()
	recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	ctx := requestsource.ContextWithPeerGrant(r.Context(), shareGrant(rt.id, stored))
	handler.ServeHTTP(recorder, r.WithContext(ctx))
	rt.countTraffic(peerID, true, false, recorder.status >= http.StatusBadRequest)
}

// statusRecorder keeps the response status and passes flushes on, so SSE
// streams reach the origin as they are written.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (recorder *statusRecorder) WriteHeader(status int) {
	if !recorder.wroteHeader {
		recorder.status = status
		recorder.wroteHeader = true
	}
	recorder.ResponseWriter.WriteHeader(status)
}

func (recorder *statusRecorder) Write(body []byte) (int, error) {
	recorder.wroteHeader = true
	return recorder.ResponseWriter.Write(body)
}

// Flush passes a flush to the underlying writer.
func (recorder *statusRecorder) Flush() {
	if flusher, ok := recorder.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Hijack is unsupported on peer streams.
func (recorder *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, http.ErrNotSupported
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (recorder *statusRecorder) Unwrap() http.ResponseWriter {
	return recorder.ResponseWriter
}

func writePeerError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]any{"error": map[string]any{"message": message, "type": apierrors.ErrorTypeForCode(code), "code": code}}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		return
	}
}
